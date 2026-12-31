package order

import (
	"encoding/json"
	"time"

	db "servd/backend/internal/db/gen"
	"servd/backend/internal/modules/tax"
	"servd/backend/internal/platform/money"

	"github.com/google/uuid"
)

// ============================ status machines ============================

// Order lifecycle (RFC §3d.i). A guest order starts incoming, auto-advances to preparing 30s
// after it's placed (the window the register can still edit/void cleanly), is marked ready by the
// kitchen, then served. voided is terminal and reachable from any non-terminal state.
const (
	StatusIncoming  = "incoming"
	StatusPreparing = "preparing"
	StatusReady     = "ready"
	StatusServed    = "served"
	StatusVoided    = "voided"
)

// Ticket lifecycle (RFC §3d.v). The kitchen screen drives it; "late" is derived at read time from
// placed_at + prep_target, never stored.
const (
	TicketNew       = "new"
	TicketPreparing = "preparing"
	TicketReady     = "ready"
)

// Payment (RFC §3d.i). Phase 2 builds the pay-after path end to end; the pay-before seam is a clean
// switch flipped in Phase 4 when a provider is wired.
const (
	PayUnpaid  = "unpaid"
	PayPaid    = "paid"
	PayRefund  = "refunded"
	PayPartial = "partial"

	ModePayAfter  = "after"  // bill settled when the guest leaves (dine-in default)
	ModePayBefore = "before" // prepaid (Phase 4)
)

// ============================ wire requests ============================

// PlaceOrderReq is the guest order body (POST /orders, RFC §10). The guest never sends prices —
// the server resolves every line against the live menu and prices it. The table token identifies
// the scope; it is taken from the path, not the body.
type PlaceOrderReq struct {
	Lines []PlaceLineReq `json:"lines"`
	Note  *string        `json:"note"`
	// GuestName is the name the guest gave when the table asks for one (tables.require_guest_name).
	// Optional; trimmed/validated in placeInScope. Staff-placed orders never carry one.
	GuestName *string `json:"guestName"`
	// GuestPhone is the phone the guest optionally gave when the table asks for details (sprint 019
	// F3). Optional; normalised/validated in placeInScope. It is the grouping key for the Customers
	// section — orders with the same normalised phone roll up into one customer.
	GuestPhone *string `json:"guestPhone"`
	// GuestEmail is the email a guest may optionally give at checkout to receive the receipt (email 17,
	// sprint 019 F4). Optional; trimmed/validated in placeInScope. NULL ⇒ no receipt email is sent.
	GuestEmail *string `json:"guestEmail"`
}

// StaffPlaceOrderReq is the body a waiter sends to place an order on behalf of a table ("add to
// order"): the target table plus the same lines/note shape as a guest order.
type StaffPlaceOrderReq struct {
	TableID string         `json:"tableId"`
	Lines   []PlaceLineReq `json:"lines"`
	Note    *string        `json:"note"`
}

// PlaceLineReq is one requested line. IDs only — labels and prices are snapshotted server-side.
type PlaceLineReq struct {
	ItemID      string   `json:"itemId"`
	VariationID *string  `json:"variationId"`
	SideIDs     []string `json:"sideIds"`
	Qty         int32    `json:"qty"`
	Note        *string  `json:"note"`
}

// BumpPrepReq extends the prep target ("+5 min") from the kitchen (RFC §3d.v).
type BumpPrepReq struct {
	AddMinutes int32 `json:"addMinutes"`
}

// OpenSessionReq opens a table session for batch settling (RFC §3e).
type OpenSessionReq struct {
	TableID     string `json:"tableId"`
	SeatedCount *int32 `json:"seatedCount"`
}

// AssignSessionReq sets or clears the waiter who owns a table (GAP 9). A nil/empty ownerUserId clears it.
type AssignSessionReq struct {
	OwnerUserID *string `json:"ownerUserId"`
}

// SetSeatedReq updates a table's guest count (GAP 9).
type SetSeatedReq struct {
	SeatedCount *int32 `json:"seatedCount"`
}

// StationInput is the create/update body for a kitchen station (GAP 7).
type StationInput struct {
	Name      string `json:"name"`
	SortOrder int32  `json:"sortOrder"`
}

// RouteTicketReq routes a ticket to a station, or clears it with a nil/empty stationId (GAP 7).
type RouteTicketReq struct {
	StationID *string `json:"stationId"`
}

// ============================ wire responses ============================

// OrderView is the full order as staff see it (money included).
type OrderView struct {
	ID             string          `json:"id"`
	Ref            string          `json:"ref"`
	BranchID       string          `json:"branchId"`
	TableID        *string         `json:"tableId"`
	SessionID      *string         `json:"sessionId"`
	Status         string          `json:"status"`
	PaymentState   string          `json:"paymentState"`
	PaymentMode    string          `json:"paymentMode"`
	Subtotal       money.Money     `json:"subtotal"`
	Discount       money.Money     `json:"discount"`
	ServiceCharge  money.Money     `json:"serviceCharge"`
	TaxTotal       money.Money     `json:"taxTotal"`
	Total          money.Money     `json:"total"`
	TaxLines       []tax.TaxLine   `json:"taxLines"`
	PrepTargetMins int32           `json:"prepTargetMinutes"`
	Note           *string         `json:"note"`
	GuestName      *string         `json:"guestName"`
	Lines          []OrderLineView `json:"lines"`
	PlacedAt       string          `json:"placedAt"`
	StartedAt      *string         `json:"startedAt"`
	ReadyAt        *string         `json:"readyAt"`
	ServedAt       *string         `json:"servedAt"`
	VoidedAt       *string         `json:"voidedAt"`
}

// ArchiveQuery is the owner sales-archive filter (FLAG-17). All filters optional; a nil cursor is
// the first page. BusinessID comes from the authenticated principal, never the request body.
type ArchiveQuery struct {
	BusinessID uuid.UUID
	BranchID   *uuid.UUID
	Status     *string
	From, To   *time.Time
	// C-03 filters. PaymentStates ⊆ {unpaid,paid,partial,refunded}; WantVoided adds cancelled (voided) orders.
	PaymentStates        []string
	WantVoided           bool
	AmountMin, AmountMax *int64
	TableIDs, ItemIDs    []string
	CursorPlacedAt       *time.Time
	CursorID             *uuid.UUID
	// Search matches the order ref or the table label (case-insensitive).
	Search *string
	// Offset is numbered paging (page-1)*size; used alongside Limit. Zero = first page.
	Offset int32
	Limit  int32
}

// ArchiveOrderView is a light order row for the owner sales history (FLAG-17) — header + money only,
// no per-line detail (the archive pages through many orders; lines are fetched on drill-in via
// GET /staff/orders/:id). Fields mirror OrderView's header so the UI can reuse its formatters.
// ArchiveFilter is the sales-history filter set (C-03). Zero value = no extra filtering.
type ArchiveFilter struct {
	BranchID             *uuid.UUID
	Status               string
	From, To             *time.Time
	States               []string // paid | unpaid | partial | refunded | cancelled
	AmountMin, AmountMax *int64   // minor units, on the order total
	TableIDs, ItemIDs    []string // uuid strings
	Search               string   // order ref or table label
	// Offset (numbered paging, rows to skip). When >0 or WithTotal, the response carries `total`.
	Offset    int32
	WithTotal bool
}

type ArchiveOrderView struct {
	ID           string      `json:"id"`
	Ref          string      `json:"ref"`
	BranchID     string      `json:"branchId"`
	TableID      *string     `json:"tableId"`
	Status       string      `json:"status"`
	PaymentState string      `json:"paymentState"`
	Total        money.Money `json:"total"`
	PlacedAt     string      `json:"placedAt"`
	GuestName    *string     `json:"guestName"`
	// C-03 columns: items = total quantity on the order; payment = the settling method (card|transfer|ussd|cash,
	// empty when unpaid); gross = menu subtotal; vat = tax total. Card last-4 is NOT stored by any provider yet,
	// so the UI falls back to the method name.
	Items         int64       `json:"items"`
	PaymentMethod string      `json:"paymentMethod"`
	Gross         money.Money `json:"gross"`
	Vat           money.Money `json:"vat"`
}

// ArchiveView is one page of the owner sales archive. NextCursor is an opaque token to pass back as
// ?cursor= for the next page; empty means this is the last page.
type ArchiveView struct {
	Orders     []ArchiveOrderView `json:"orders"`
	NextCursor string             `json:"nextCursor"`
	// Total = every row matching the filters (numbered paging); present only when requested via ?page=.
	Total *int64 `json:"total,omitempty"`
}

// ArchiveCounts are the sales-history tab totals under the active filters (except the state filter itself).
type ArchiveCounts struct {
	All       int64 `json:"all"`
	Paid      int64 `json:"paid"`
	Refunded  int64 `json:"refunded"`
	Partial   int64 `json:"partial"`
	Unpaid    int64 `json:"unpaid"`
	Cancelled int64 `json:"cancelled"`
}

// OrderLineView is a snapshotted order line (labels + prices frozen at order time).
type OrderLineView struct {
	ID             string      `json:"id"`
	ItemID         string      `json:"itemId"`
	ItemName       string      `json:"itemName"`
	VariationLabel *string     `json:"variationLabel"`
	SideLabels     []string    `json:"sideLabels"`
	Qty            int32       `json:"qty"`
	UnitPrice      money.Money `json:"unitPrice"`
	LineTotal      money.Money `json:"lineTotal"`
	Note           *string     `json:"note"`
}

// OrderTrackView is the guest-facing tracker (GET /orders/:ref/track, RFC §10). Money stays — the
// guest paid for it — but staff-only fields (session, mode) are dropped. Timers are rendered by the
// client from placedAt + prepTargetMinutes; the server is the clock.
type OrderTrackView struct {
	Ref            string          `json:"ref"`
	Status         string          `json:"status"`
	Subtotal       money.Money     `json:"subtotal"`
	TaxTotal       money.Money     `json:"taxTotal"`
	Total          money.Money     `json:"total"`
	PrepTargetMins int32           `json:"prepTargetMinutes"`
	Lines          []OrderLineView `json:"lines"`
	PlacedAt       string          `json:"placedAt"`
	ReadyAt        *string         `json:"readyAt"`
	// PaymentState (unpaid | paid) lets the guest app show "Pay now" vs "Paid" on a tracked order.
	PaymentState string `json:"paymentState"`
	// Preparing since (when the kitchen started it), for the guest's "time spent" timer; nil while incoming.
	StartedAt *string `json:"startedAt"`
}

// QuoteView is a read-only price preview for a basket: what placing these lines right now would charge.
// Nothing is persisted. The guest basket/checkout screens show Subtotal, Taxes and Total from it.
type QuoteView struct {
	Subtotal money.Money `json:"subtotal"`
	TaxTotal money.Money `json:"taxTotal"`
	Total    money.Money `json:"total"`
}

// TicketView is the kitchen display (GET kitchen tickets, RFC §3d.v). MONEY-FREE by design — the
// kitchen never sees prices. "late" is derived from the order's placedAt + prepTarget.
type TicketView struct {
	ID        string           `json:"id"`
	OrderID   string           `json:"orderId"`
	OrderRef  string           `json:"orderRef"`
	TableID   *string          `json:"tableId"`
	StationID *string          `json:"stationId"` // GAP 7: the kitchen station this ticket is routed to, if any
	Status    string           `json:"status"`
	Late      bool             `json:"late"`
	Note      *string          `json:"note"`
	GuestName *string          `json:"guestName"` // who ordered, when the table asks guests for a name
	Lines     []TicketLineView `json:"lines"`
	PlacedAt  string           `json:"placedAt"`
	TargetAt  string           `json:"targetAt"` // placedAt + prepTargetMinutes, server-computed
	StartedAt *string          `json:"startedAt"`
	ReadyAt   *string          `json:"readyAt"`
}

// TicketLineView is a kitchen line: what to make, how many, and whether it's ticked done. No money.
type TicketLineView struct {
	OrderLineID    string   `json:"orderLineId"`
	ItemName       string   `json:"itemName"`
	VariationLabel *string  `json:"variationLabel"`
	SideLabels     []string `json:"sideLabels"`
	Qty            int32    `json:"qty"`
	Note           *string  `json:"note"`
	Done           bool     `json:"done"`
	DoneAt         *string  `json:"doneAt"` // ISO; null until the line is ticked done (GAP 6: per-dish prep timing)
}

// SessionView is a table session (RFC §3e).
type SessionView struct {
	ID          string  `json:"id"`
	BranchID    string  `json:"branchId"`
	TableID     string  `json:"tableId"`
	SeatedCount *int32  `json:"seatedCount"`
	OwnerUserID *string `json:"ownerUserId"` // GAP 9: the waiter who owns this table, if assigned
	OpenedAt    string  `json:"openedAt"`
	ClosedAt    *string `json:"closedAt"`
}

// StationView is a kitchen station (GAP 7).
type StationView struct {
	ID        string `json:"id"`
	BranchID  string `json:"branchId"`
	Name      string `json:"name"`
	SortOrder int32  `json:"sortOrder"`
}

// FloorTableView is one occupied table on the waiter floor plan (GAP 9). A table appears here when
// it has an open session; occupancy/ownership/guest-count come from that session. "calling" state is
// overlaid by the client from the calls board (per-area), which it already consumes — the floor view
// stays within the order domain and doesn't reach into calls.
type FloorTableView struct {
	TableID     string  `json:"tableId"`
	SessionID   string  `json:"sessionId"`
	OwnerUserID *string `json:"ownerUserId"` // the waiter who owns it, if assigned
	SeatedCount *int32  `json:"seatedCount"`
	OpenedAt    string  `json:"openedAt"`
	OpenOrders  int     `json:"openOrders"` // count of this table's not-served/not-voided orders
}

// ============================ mappers (row → wire) ============================

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }
func isoPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

// toOrderView maps an order row + its lines + decoded tax lines to the staff view.
func toOrderView(o db.Order, lines []db.OrderLine) OrderView {
	cur := money.Currency(o.Currency)
	v := OrderView{
		ID:             o.ID.String(),
		Ref:            o.Ref,
		BranchID:       o.BranchID.String(),
		Status:         o.Status,
		PaymentState:   o.PaymentState,
		PaymentMode:    o.PaymentMode,
		Subtotal:       money.New(o.SubtotalMinor, cur),
		Discount:       money.New(o.DiscountMinor, cur),
		ServiceCharge:  money.New(o.ServiceChargeMinor, cur),
		TaxTotal:       money.New(o.TaxTotalMinor, cur),
		Total:          money.New(o.TotalMinor, cur),
		TaxLines:       decodeTaxLines(o.TaxLines),
		PrepTargetMins: o.PrepTargetMinutes,
		Note:           o.Note,
		GuestName:      o.GuestName,
		Lines:          make([]OrderLineView, 0, len(lines)),
		PlacedAt:       iso(o.PlacedAt),
		StartedAt:      isoPtr(o.StartedAt),
		ReadyAt:        isoPtr(o.ReadyAt),
		ServedAt:       isoPtr(o.ServedAt),
		VoidedAt:       isoPtr(o.VoidedAt),
	}
	if o.TableID.Valid {
		s := uuid.UUID(o.TableID.Bytes).String()
		v.TableID = &s
	}
	if o.SessionID.Valid {
		s := uuid.UUID(o.SessionID.Bytes).String()
		v.SessionID = &s
	}
	for _, l := range lines {
		v.Lines = append(v.Lines, toLineView(l, cur))
	}
	return v
}

func toArchiveOrderView(o db.Order) ArchiveOrderView {
	v := ArchiveOrderView{
		ID: o.ID.String(), Ref: o.Ref, BranchID: o.BranchID.String(),
		Status: o.Status, PaymentState: o.PaymentState,
		Total:    money.New(o.TotalMinor, money.Currency(o.Currency)),
		PlacedAt: iso(o.PlacedAt), GuestName: o.GuestName,
		Gross: money.New(o.SubtotalMinor, money.Currency(o.Currency)),
		Vat:   money.New(o.TaxTotalMinor, money.Currency(o.Currency)),
	}
	if o.TableID.Valid {
		s := uuid.UUID(o.TableID.Bytes).String()
		v.TableID = &s
	}
	return v
}

func toLineView(l db.OrderLine, cur money.Currency) OrderLineView {
	return OrderLineView{
		ID:             l.ID.String(),
		ItemID:         l.ItemID.String(),
		ItemName:       l.ItemNameSnapshot,
		VariationLabel: l.VariationLabelSnapshot,
		SideLabels:     nonNilStrings(l.SideLabelsSnapshot),
		Qty:            l.Qty,
		UnitPrice:      money.New(l.UnitPriceMinor, cur),
		LineTotal:      money.New(l.LineTotalMinor, cur),
		Note:           l.Note,
	}
}

func toTrackView(o db.Order, lines []db.OrderLine) OrderTrackView {
	cur := money.Currency(o.Currency)
	v := OrderTrackView{
		Ref:            o.Ref,
		Status:         o.Status,
		Subtotal:       money.New(o.SubtotalMinor, cur),
		TaxTotal:       money.New(o.TaxTotalMinor, cur),
		Total:          money.New(o.TotalMinor, cur),
		PrepTargetMins: o.PrepTargetMinutes,
		Lines:          make([]OrderLineView, 0, len(lines)),
		PlacedAt:       iso(o.PlacedAt),
		ReadyAt:        isoPtr(o.ReadyAt),
		PaymentState:   o.PaymentState,
		StartedAt:      isoPtr(o.StartedAt),
	}
	for _, l := range lines {
		v.Lines = append(v.Lines, toLineView(l, cur))
	}
	return v
}

// toTicketView maps a ticket + its order (for ref/placed/target) + line states to the kitchen view.
func toTicketView(t db.Ticket, o db.Order, lines []db.OrderLine, states map[uuid.UUID]db.TicketLineState) TicketView {
	target := o.PlacedAt.Add(time.Duration(o.PrepTargetMinutes) * time.Minute)
	v := TicketView{
		ID:        t.ID.String(),
		OrderID:   t.OrderID.String(),
		OrderRef:  o.Ref,
		Status:    t.Status,
		Late:      t.Status != TicketReady && time.Now().After(target),
		Note:      t.Note,
		GuestName: o.GuestName,
		Lines:     make([]TicketLineView, 0, len(lines)),
		PlacedAt:  iso(o.PlacedAt),
		TargetAt:  iso(target),
		StartedAt: isoPtr(t.StartedAt),
		ReadyAt:   isoPtr(t.ReadyAt),
	}
	if o.TableID.Valid {
		s := uuid.UUID(o.TableID.Bytes).String()
		v.TableID = &s
	}
	if t.StationID.Valid {
		s := uuid.UUID(t.StationID.Bytes).String()
		v.StationID = &s
	}
	for _, l := range lines {
		st := states[l.ID]
		v.Lines = append(v.Lines, TicketLineView{
			OrderLineID:    l.ID.String(),
			ItemName:       l.ItemNameSnapshot,
			VariationLabel: l.VariationLabelSnapshot,
			SideLabels:     nonNilStrings(l.SideLabelsSnapshot),
			Qty:            l.Qty,
			Note:           l.Note,
			Done:           st.Done,
			DoneAt:         isoPtr(st.DoneAt), // GAP 6: when the line was ticked done, for per-dish prep timing
		})
	}
	return v
}

func toSessionView(s db.TableSession) SessionView {
	v := SessionView{
		ID:          s.ID.String(),
		BranchID:    s.BranchID.String(),
		TableID:     s.TableID.String(),
		SeatedCount: s.SeatedCount,
		OpenedAt:    iso(s.OpenedAt),
		ClosedAt:    isoPtr(s.ClosedAt),
	}
	if s.OwnerUserID.Valid {
		id := uuid.UUID(s.OwnerUserID.Bytes).String()
		v.OwnerUserID = &id
	}
	return v
}

func toStationView(s db.Station) StationView {
	return StationView{ID: s.ID.String(), BranchID: s.BranchID.String(), Name: s.Name, SortOrder: s.SortOrder}
}

// decodeTaxLines parses the frozen jsonb tax_lines back to typed lines for the wire. A bad/empty
// column yields an empty slice — never a nil that marshals to null.
func decodeTaxLines(raw string) []tax.TaxLine {
	out := []tax.TaxLine{}
	if raw == "" || raw == "null" {
		return out
	}
	_ = json.Unmarshal([]byte(raw), &out)
	if out == nil {
		out = []tax.TaxLine{}
	}
	return out
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
