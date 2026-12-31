package order

import (
	"context"
	"log/slog"
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"

	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Deps are injected by the composition root. The order module depends on narrow seams, never on
// identity/menu/tax directly: Pricer (price+snapshot a line), Taxer (freeze tax), Tokens (guest
// scope). The permission middlewares gate staff routes; the guest limiter protects the public
// order + track paths from a hostile QR scanner.
type Deps struct {
	Pool      *pgxpool.Pool
	RU        *httpx.ResponseUtil
	Currency  string
	Log       *slog.Logger
	Pricer    Pricer
	Taxer     Taxer
	Tokens    TokenResolver
	Principal PrincipalFunc
	Auth      gin.HandlerFunc

	// permission gates (RFC §3d.v RBAC)
	RequireTakeOrders   gin.HandlerFunc // take-orders  — read/list orders + sessions, kitchen
	RequireMarkServed   gin.HandlerFunc // mark-served  — serve an order
	RequireCancel       gin.HandlerFunc // cancel-orders — void an order
	RequireManageTables gin.HandlerFunc // manage-tables — open/close table sessions
	RequireViewReports  gin.HandlerFunc // view-reports — owner sales archive (FLAG-17)

	GuestLimiter gin.HandlerFunc // per-IP rate limit for the public guest order + track
}

// Module is the assembled order feature. Its Service is the worker's auto-advance seam.
type Module struct {
	Service    Service
	controller *controller
	repo       Repository
	extras     *staffExtras // sprint 022: edit a live order's note/guest, printable bill

	auth                gin.HandlerFunc
	requireTakeOrders   gin.HandlerFunc
	requireMarkServed   gin.HandlerFunc
	requireCancel       gin.HandlerFunc
	requireManageTables gin.HandlerFunc
	requireViewReports  gin.HandlerFunc
	guestLimiter        gin.HandlerFunc
}

func New(d Deps) *Module {
	repo := NewRepo(d.Pool)
	svc := NewService(repo, d.Pricer, d.Taxer, d.Tokens, d.Currency, d.Log)
	return &Module{
		Service:             svc,
		controller:          newController(svc, d.RU, d.Principal),
		repo:                repo,
		extras:              newStaffExtras(d.Pool, repo, d.RU),
		auth:                d.Auth,
		requireTakeOrders:   d.RequireTakeOrders,
		requireMarkServed:   d.RequireMarkServed,
		requireCancel:       d.RequireCancel,
		requireManageTables: d.RequireManageTables,
		requireViewReports:  d.RequireViewReports,
		guestLimiter:        d.GuestLimiter,
	}
}

func (m *Module) Init(ctx context.Context) error {
	return messages.MustHave(requiredMessageKeys()...)
}

// WireTables injects the table resolver used by the staff order-placement path. Called from the
// composition root AFTER the table module is built (order is constructed before table), so it is a
// post-construction wire rather than a Dep. A no-op if the service isn't the concrete type.
func (m *Module) WireTables(t TableResolver) {
	if s, ok := m.Service.(*service); ok {
		s.WithTables(t)
	}
}

// WirePrefs injects the business-preferences reader (#30 auto-accept + target prep). Post-construction
// wire like WireTables. A no-op if the service isn't the concrete type.
func (m *Module) WirePrefs(p PrefsReader) {
	if s, ok := m.Service.(*service); ok {
		s.WithPrefs(p)
	}
}

// WireStatus injects the business-status reader (AD2-F1 suspension gate) so a suspended business can't
// take new orders. Post-construction wire like WirePrefs. A no-op if the service isn't the concrete
// type. If never called the service fails OPEN (never blocks placement) — see WithStatus.
func (m *Module) WireStatus(r StatusReader) {
	if s, ok := m.Service.(*service); ok {
		s.WithStatus(r)
	}
}

// Register mounts the order + ticket + table-session routes (RFC §10).
func (m *Module) Register(r *gin.RouterGroup) {
	// ---- guest (public, rate-limited) ----
	guest := r.Group("/orders")
	if m.guestLimiter != nil {
		guest.Use(m.guestLimiter)
	}
	guest.POST("/:tableToken", cosmos.Capability("table-token"), m.controller.place)       // place an order for a table token
	guest.POST("/:tableToken/quote", cosmos.Capability("table-token"), m.controller.quote) // price a basket (taxes + total) without placing it
	guest.GET("/ref/:ref/track", cosmos.Capability("order-ref"), m.controller.track)       // guest tracker by order ref

	// ---- staff: orders ----
	staff := r.Group("/staff/orders")
	staff.Use(m.auth)
	{
		staff.GET("/:id", cosmos.Require(catalogue.PermOrderView), m.requireTakeOrders, m.controller.getOrder)
		staff.POST("/:id/serve", cosmos.Require(catalogue.PermOrderServe), m.requireMarkServed, m.controller.serve)
		staff.POST("/:id/void", cosmos.Require(catalogue.PermOrderCancel), m.requireCancel, m.controller.void)
		staff.PATCH("/:id", cosmos.Require(catalogue.PermOrderEdit), m.editOrder)
		staff.GET("/:id/bill", cosmos.Require(catalogue.PermPaymentBillPrint), m.billOrder)
		staff.POST("/:id/bump-prep", cosmos.Require(catalogue.PermOrderBumpPrep), m.requireTakeOrders, m.controller.bumpPrep)
	}

	// ---- staff: per-branch boards ----
	branch := r.Group("/staff/branches/:branchId")
	branch.Use(m.auth)
	{
		branch.GET("/orders", cosmos.Require(catalogue.PermOrderBoardView), m.requireTakeOrders, m.controller.listOrders) // register board
		// "Add to order": a waiter places an order on behalf of a table. take-orders (waiters/managers).
		branch.POST("/orders", cosmos.Require(catalogue.PermOrderPlaceStaff), m.requireTakeOrders, m.controller.placeStaffOrder)
		branch.GET("/tickets", cosmos.Require(catalogue.PermTicketList), m.requireTakeOrders, m.controller.listTickets) // kitchen display
		branch.POST("/sessions", cosmos.Require(catalogue.PermSessionOpen), m.requireManageTables, m.controller.openSession)
		// GAP 9: the waiter floor plan — occupancy/ownership of the branch's open tables. take-orders
		// (waiters + managers + kitchen) rather than manage-tables (owner-only), since the floor is
		// run by staff, not the owner.
		branch.GET("/floor", cosmos.Require(catalogue.PermTableFloorView), m.requireTakeOrders, m.controller.floor)
		// GAP 7: kitchen stations for the branch — list + create. take-orders gates the kitchen board,
		// so the same staff that run tickets can see/define stations.
		branch.GET("/stations", cosmos.Require(catalogue.PermStationList), m.requireTakeOrders, m.controller.listStations)
		branch.POST("/stations", cosmos.Require(catalogue.PermStationCreate), m.requireTakeOrders, m.controller.createStation)
	}

	// ---- staff: kitchen tickets ----
	tickets := r.Group("/staff/tickets")
	tickets.Use(m.auth, m.requireTakeOrders)
	{
		tickets.GET("/:ticketId", cosmos.Require(catalogue.PermTicketView), m.controller.getTicket)
		tickets.POST("/:ticketId/start", cosmos.Require(catalogue.PermTicketStart), m.controller.startTicket)
		tickets.POST("/:ticketId/ready", cosmos.Require(catalogue.PermTicketReady), m.controller.readyTicket)
		tickets.POST("/:ticketId/lines/:lineId/done", cosmos.Require(catalogue.PermTicketLineDone), m.controller.lineDone)
		tickets.POST("/:ticketId/station", cosmos.Require(catalogue.PermTicketRouteStation), m.controller.routeTicket) // GAP 7: route a ticket to a station
	}

	// ---- staff: kitchen stations (GAP 7) — update/delete by id ----
	stations := r.Group("/staff/stations")
	stations.Use(m.auth, m.requireTakeOrders)
	{
		stations.PATCH("/:stationId", cosmos.Require(catalogue.PermStationUpdate), m.controller.updateStation)
		stations.DELETE("/:stationId", cosmos.Require(catalogue.PermStationDelete), m.controller.deleteStation)
	}

	// ---- staff: table sessions ----
	sessions := r.Group("/staff/sessions")
	sessions.Use(m.auth)
	{
		sessions.GET("/:sessionId", cosmos.Require(catalogue.PermSessionView), m.requireManageTables, m.controller.getSession)
		sessions.POST("/:sessionId/close", cosmos.Require(catalogue.PermSessionClose), m.requireManageTables, m.controller.closeSession)
		// GAP 9: floor actions a waiter performs — assign/clear the owning waiter, set the guest count.
		// take-orders (waiters) not manage-tables (owner-only).
		sessions.POST("/:sessionId/assign", cosmos.Require(catalogue.PermSessionAssign), m.requireTakeOrders, m.controller.assignSession)
		sessions.POST("/:sessionId/seated", cosmos.Require(catalogue.PermSessionMarkSeated), m.requireTakeOrders, m.controller.setSeated)
	}

	// ---- owner: cross-branch sales archive (FLAG-17) ----
	owner := r.Group("/owner/orders")
	owner.Use(m.auth, m.requireViewReports)
	{
		owner.GET("", cosmos.Require(catalogue.PermOrderArchiveList), m.controller.ownerArchive)
		owner.GET("/counts", cosmos.Require(catalogue.PermOrderArchiveList), m.controller.ownerArchiveCounts)
	}
}

func (m *Module) editOrder(c *gin.Context) {
	biz, ok := m.controller.biz(c)
	if !ok {
		return
	}
	id, ok := m.controller.idParam(c, "id")
	if !ok {
		return
	}
	var req EditOrderReq
	if !m.controller.bindJSON(c, &req) {
		return
	}
	m.extras.edit(c, biz, id, req)
}

func (m *Module) billOrder(c *gin.Context) {
	biz, ok := m.controller.biz(c)
	if !ok {
		return
	}
	id, ok := m.controller.idParam(c, "id")
	if !ok {
		return
	}
	m.extras.bill(c, biz, id)
}
