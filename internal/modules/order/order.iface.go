package order

import (
	"context"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

// Service is the order module's cross-module seam. Only the worker (for auto-advance) reaches in;
// everything else is driven by the controllers. Kept small on purpose.
type Service interface {
	// AutoAdvanceDue advances every order still incoming past its 30s window to preparing, emitting
	// order.status_changed for each. Called by the worker on a tick (RFC §3d.iv). Returns how many
	// it advanced so the worker can log/meter it.
	AutoAdvanceDue(ctx context.Context) (int, error)

	// LookupForPayment returns the payment-relevant facts about an order (total, currency, branch,
	// payment state). The payment module depends on this narrow read, never on the order module's
	// wider surface. ok=false means no such order in this business.
	LookupForPayment(ctx context.Context, businessID, orderID uuid.UUID) (PaymentLookup, bool, error)

	// ResolveGuestOrder resolves a guest's (tableToken, order ref) to the same payment facts, with the
	// order guarded to belong to the token's business AND table (FLAG-23). ok=false means a bad token
	// or an order that isn't this table's. Lets the payment module initiate a guest charge without the
	// guest holding a businessID/orderID — the guest only ever has their token + ref.
	ResolveGuestOrder(ctx context.Context, token, ref string) (PaymentLookup, bool, error)

	// OpenSessionsForBusiness returns the live occupancy of the business's tables: one TableOccupancy
	// per table with an open session, keyed by table id, across every branch. The table module depends
	// on this narrow read so the owner Tables list (business-wide) can show which tables are occupied
	// (and hide the "open for walk-in" action) without importing order. A table absent from the map is
	// unoccupied.
	OpenSessionsForBusiness(ctx context.Context, businessID uuid.UUID) (map[uuid.UUID]TableOccupancy, error)
}

// TableOccupancy is the live-occupancy slice of a table session another module needs (the owner
// Tables list), through a one-way seam adapted at the composition root. A table in the map has an
// open session; its absence means unoccupied.
type TableOccupancy struct {
	SessionID   uuid.UUID
	SeatedCount *int32
	OpenedAt    time.Time
}

// PaymentLookup is the slice of an order the payment module needs (mirror of payment.OrderInfo
// through a one-way seam adapted at the composition root).
type PaymentLookup struct {
	ID           uuid.UUID
	BusinessID   uuid.UUID
	BranchID     uuid.UUID
	TotalMinor   int64
	Currency     string
	PaymentState string
	Status       string // incoming | preparing | ready | served | voided
}

// GuestScope is the resolved table-token scope an order is placed into. Same shape the menu module
// uses; the composition root adapts identity.Service.ResolveTableToken to this seam.
type GuestScope struct {
	BusinessID uuid.UUID
	BranchID   uuid.UUID
	TableID    uuid.UUID
	// RequireGuestName: the table asks guests for a name, so a guest order without one is refused here
	// (not just in the app). Staff-placed orders never set it.
	RequireGuestName bool
}

// TokenResolver resolves a guest's table token to its scope. ok=false means a bad/inactive token.
type TokenResolver interface {
	Resolve(ctx context.Context, token string) (GuestScope, bool)
}

// TableResolver resolves a table id to its business+branch so the staff order-placement path can
// verify a waiter's chosen table belongs to their own business (and name its branch) before placing
// — the staff path has no guest token to carry scope. ok=false means no such table in that business
// (tenant-scoped: a table in another business is simply not found here). The composition root adapts
// the table module's scoped Get to this seam (one-way, order never imports table).
type TableResolver interface {
	ResolveTable(ctx context.Context, businessID, tableID uuid.UUID) (branchID uuid.UUID, ok bool)
}

// PrefsReader is the one-way seam onto the business module's typed preferences (#30): the order
// module reads only the two fields that change placement — whether to auto-accept, and the target
// prep minutes — never the whole settings object, and never imports the business package. The
// composition root adapts business.Service.Preferences to this. A nil reader (unwired) means "no
// auto-accept, default prep", so placement degrades safely.
type PrefsReader interface {
	OrderPrefs(ctx context.Context, businessID uuid.UUID) (autoAccept bool, targetPrepMinutes int)
}

// StatusReader is the one-way seam onto a business's tenancy status (AD2-F1): placement reads only
// the status string ("active" = may take orders; anything else — "suspended", "deleted" — is
// blocked) and never imports the business package. The composition root adapts the business status
// query (db.GetBusinessStatus) to this, mirroring PrefsReader. A nil reader (unwired) OR a read
// error means placement does NOT block — see service.placeInScope for the deliberate fail-OPEN
// rationale (a status-read blip must not take down healthy guest ordering; suspension is still
// enforced on the money path regardless).
type StatusReader interface {
	// ActiveStatus returns the business's current tenancy status. status=="active" means the business
	// may take orders; err non-nil means the read failed (placement treats it as fail-open).
	ActiveStatus(ctx context.Context, businessID uuid.UUID) (status string, err error)
}

// Repository is the Postgres persistence seam for the order domain. Write paths that must be atomic
// (place an order + its lines + its ticket + the outbox event) run inside Tx; Enqueue is only valid
// inside Tx so the event is durable exactly when the rows commit.
type Repository interface {
	// transaction + outbox
	Tx(ctx context.Context, fn func(Repository) error) error
	Enqueue(ctx context.Context, kind string, businessID, branchID *uuid.UUID, payload any) error

	// orders
	CreateOrder(ctx context.Context, p db.CreateOrderParams) (db.Order, error)
	CreateOrderLine(ctx context.Context, p db.CreateOrderLineParams) (db.OrderLine, error)
	GetOrder(ctx context.Context, businessID, orderID uuid.UUID) (db.Order, bool, error)
	GetOrderByRef(ctx context.Context, ref string) (db.Order, bool, error)
	ListOrderLines(ctx context.Context, orderID uuid.UUID) ([]db.OrderLine, error)
	ListOrdersForBranch(ctx context.Context, businessID, branchID uuid.UUID, status *string, from, to *time.Time, limit int32) ([]db.Order, error)
	ListOrdersArchive(ctx context.Context, q ArchiveQuery) ([]db.Order, error)
	CountOrdersArchive(ctx context.Context, q ArchiveQuery) (int64, error)
	CountOrdersArchiveByState(ctx context.Context, q ArchiveQuery) (map[string]int64, error)
	// ArchiveEnrichment returns item quantity and settling payment method per order id for one archive page.
	ArchiveEnrichment(ctx context.Context, businessID uuid.UUID, ids []uuid.UUID) (items map[uuid.UUID]int64, methods map[uuid.UUID]string, err error)
	ListOrdersForSession(ctx context.Context, sessionID uuid.UUID) ([]db.Order, error)
	SetOrderStatus(ctx context.Context, p db.SetOrderStatusParams) (db.Order, error)
	BumpPrepTarget(ctx context.Context, businessID, orderID uuid.UUID, minutes int32) (db.Order, error)

	// auto-advance
	AutoAdvanceCandidates(ctx context.Context, olderThan time.Duration) ([]db.CountAutoAdvanceCandidatesRow, error)

	// tickets
	CreateTicket(ctx context.Context, orderID, businessID, branchID uuid.UUID, note *string) (db.Ticket, error)
	CreateTicketLineState(ctx context.Context, ticketID, orderLineID uuid.UUID) error
	GetTicket(ctx context.Context, businessID, ticketID uuid.UUID) (db.Ticket, bool, error)
	GetTicketByOrder(ctx context.Context, orderID uuid.UUID) (db.Ticket, bool, error)
	ListTicketsForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Ticket, error)
	ListReadyTicketsForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Ticket, error)
	SetTicketStatus(ctx context.Context, businessID, ticketID uuid.UUID, status string, started, ready bool) (db.Ticket, error)
	ListTicketLineStates(ctx context.Context, ticketID uuid.UUID) ([]db.TicketLineState, error)
	SetTicketLineDone(ctx context.Context, ticketID, orderLineID uuid.UUID, done bool) error

	// table sessions
	OpenTableSession(ctx context.Context, businessID, branchID, tableID uuid.UUID, seated *int32) (db.TableSession, error)
	GetTableSession(ctx context.Context, businessID, sessionID uuid.UUID) (db.TableSession, bool, error)
	// TableInBranch: the table belongs to this restaurant AND this branch (QA: a staffer must not open a session
	// at another restaurant's table).
	TableInBranch(ctx context.Context, businessID, branchID, tableID uuid.UUID) (bool, error)
	// UserInBusiness: the user is a member of this restaurant (a table must never be assigned to another restaurant's staff).
	UserInBusiness(ctx context.Context, businessID, userID uuid.UUID) (bool, error)
	GetOpenSessionForTable(ctx context.Context, tableID uuid.UUID) (db.TableSession, bool, error)
	TablePayTiming(ctx context.Context, businessID, tableID uuid.UUID) (string, error)
	// TableStatus is the table's status (active | paused | inactive); a missing table reports "".
	TableStatus(ctx context.Context, businessID, tableID uuid.UUID) (string, error)
	CloseTableSession(ctx context.Context, businessID, sessionID uuid.UUID) (db.TableSession, error)
	ListOpenSessionsForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.TableSession, error)
	ListOpenSessionsForBusiness(ctx context.Context, businessID uuid.UUID) ([]db.TableSession, error)
	SetSessionSeatedCount(ctx context.Context, businessID, sessionID uuid.UUID, seated *int32) error
	SetSessionOwner(ctx context.Context, businessID, sessionID uuid.UUID, ownerUserID *uuid.UUID) error

	// stations (GAP 7)
	CreateStation(ctx context.Context, businessID, branchID uuid.UUID, name string, sort int32) (db.Station, error)
	ListStationsForBranch(ctx context.Context, businessID, branchID uuid.UUID) ([]db.Station, error)
	GetStation(ctx context.Context, businessID, stationID uuid.UUID) (db.Station, bool, error)
	UpdateStation(ctx context.Context, businessID, stationID uuid.UUID, name string, sort int32) (db.Station, bool, error)
	DeleteStation(ctx context.Context, businessID, stationID uuid.UUID) error
	SetTicketStation(ctx context.Context, businessID, ticketID uuid.UUID, stationID *uuid.UUID) error
}

// Pricer is the slice of menu.Service the order module needs: resolve + price + snapshot a line.
// Adapted from menu.Service in the composition root so the order module doesn't import menu's whole
// surface (dependency stays one-way and narrow).
type Pricer interface {
	Price(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, tableID *uuid.UUID, itemID uuid.UUID, variationID *uuid.UUID, sideIDs []uuid.UUID) (PricedLine, error)
}

// PricedLine is a resolved, snapshotted line price (mirror of menu.PricedLine through the seam).
type PricedLine struct {
	ItemName       string
	VariationLabel *string
	SideLabels     []string
	UnitPriceMinor int64
	Available      bool
	Reason         string // "item" | "variation" | "side" when unavailable
}

// Taxer is the slice of tax.Service the order module needs: compute frozen tax lines for a subtotal.
type Taxer interface {
	Compute(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, subtotalMinor int64, currency string, orderType string) (TaxResult, error)
}

// TaxResult is the frozen tax computation (mirror of tax.Computation through the seam). RawLines is
// the JSON the order freezes into order.tax_lines verbatim.
type TaxResult struct {
	TaxTotalMinor int64
	RawLines      string // json array of tax.TaxLine, stored in order.tax_lines
}

// controllerService is the full in-process surface the controllers call. It is not exported — other
// modules depend only on Service above.
type controllerService interface {
	Service

	PlaceOrder(ctx context.Context, token string, req PlaceOrderReq) httpx.ServiceResult[OrderView]
	QuoteOrder(ctx context.Context, token string, req PlaceOrderReq) httpx.ServiceResult[QuoteView]
	PlaceStaffOrder(ctx context.Context, businessID, branchID, tableID uuid.UUID, req PlaceOrderReq) httpx.ServiceResult[OrderView]
	TrackOrder(ctx context.Context, ref string) httpx.ServiceResult[OrderTrackView]
	GetOrder(ctx context.Context, businessID, orderID uuid.UUID) httpx.ServiceResult[OrderView]
	ListOrders(ctx context.Context, businessID, branchID uuid.UUID, status string, from, to *time.Time) httpx.ServiceResult[[]OrderView]
	ArchiveOrdersFiltered(ctx context.Context, businessID uuid.UUID, f ArchiveFilter, cursor string, limit int32) httpx.ServiceResult[ArchiveView]
	ArchiveCounts(ctx context.Context, businessID uuid.UUID, f ArchiveFilter) httpx.ServiceResult[ArchiveCounts]
	ArchiveOrders(ctx context.Context, businessID uuid.UUID, branchID *uuid.UUID, status string, from, to *time.Time, cursor string, limit int32) httpx.ServiceResult[ArchiveView]
	ServeOrder(ctx context.Context, businessID, orderID uuid.UUID) httpx.ServiceResult[OrderView]
	VoidOrder(ctx context.Context, businessID, orderID uuid.UUID) httpx.ServiceResult[OrderView]
	BumpPrep(ctx context.Context, businessID, orderID uuid.UUID, addMinutes int32) httpx.ServiceResult[OrderView]

	ListTickets(ctx context.Context, businessID, branchID uuid.UUID, status string) httpx.ServiceResult[[]TicketView]
	GetTicket(ctx context.Context, businessID, ticketID uuid.UUID) httpx.ServiceResult[TicketView]
	StartTicket(ctx context.Context, businessID, ticketID uuid.UUID) httpx.ServiceResult[TicketView]
	ReadyTicket(ctx context.Context, businessID, ticketID uuid.UUID) httpx.ServiceResult[TicketView]
	SetLineDone(ctx context.Context, businessID, ticketID, orderLineID uuid.UUID, done bool) httpx.ServiceResult[TicketView]

	OpenSession(ctx context.Context, businessID, branchID uuid.UUID, req OpenSessionReq) httpx.ServiceResult[SessionView]
	GetSession(ctx context.Context, businessID, sessionID uuid.UUID) httpx.ServiceResult[SessionView]
	CloseSession(ctx context.Context, businessID, sessionID uuid.UUID) httpx.ServiceResult[SessionView]

	// GAP 9: floor / occupancy
	Floor(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]FloorTableView]
	AssignSession(ctx context.Context, businessID, sessionID uuid.UUID, ownerUserID *uuid.UUID) httpx.ServiceResult[SessionView]
	SetSeatedCount(ctx context.Context, businessID, sessionID uuid.UUID, seated *int32) httpx.ServiceResult[SessionView]

	// GAP 7: stations
	ListStations(ctx context.Context, businessID, branchID uuid.UUID) httpx.ServiceResult[[]StationView]
	CreateStation(ctx context.Context, businessID, branchID uuid.UUID, name string, sort int32) httpx.ServiceResult[StationView]
	UpdateStation(ctx context.Context, businessID, stationID uuid.UUID, name string, sort int32) httpx.ServiceResult[StationView]
	DeleteStation(ctx context.Context, businessID, stationID uuid.UUID) httpx.ServiceResult[struct{}]
	RouteTicket(ctx context.Context, businessID, ticketID uuid.UUID, stationID *uuid.UUID) httpx.ServiceResult[TicketView]
}
