package order

import (
	"strconv"
	"strings"
	"time"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// controller is the HTTP boundary (RFC §2d). The guest paths are public (token/ref in the path);
// staff paths resolve the tenant from the principal. *gin.Context stops here — the service takes
// typed input and returns a ServiceResult.
type controller struct {
	svc       controllerService
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

// PrincipalFunc pulls (businessID, branchScope, userID) off the gin context. Same shape as menu's.
type PrincipalFunc func(c *gin.Context) (businessID, branchScope, userID string, ok bool)

func newController(svc controllerService, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, ru: ru, principal: pf}
}

func (ct *controller) biz(c *gin.Context) (uuid.UUID, bool) {
	bizS, _, _, authed := ct.principal(c)
	if !authed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, false
	}
	b, err := uuid.Parse(bizS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, false
	}
	return b, true
}

func (ct *controller) bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return false
	}
	return true
}

func (ct *controller) idParam(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		ct.ru.FailCode(c, codes.ReqValidation)
		return uuid.UUID{}, false
	}
	return id, true
}

// --- guest (public) ---

func (ct *controller) place(c *gin.Context) {
	var req PlaceOrderReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.PlaceOrder(c.Request.Context(), c.Param("tableToken"), req))
}

// quote prices a basket (no persistence) so the guest can see taxes + total before sending the order.
func (ct *controller) quote(c *gin.Context) {
	var req PlaceOrderReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.QuoteOrder(c.Request.Context(), c.Param("tableToken"), req))
}

func (ct *controller) track(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.TrackOrder(c.Request.Context(), c.Param("ref")))
}

// --- staff: orders ---

// placeStaffOrder lets a waiter enter an order for a table ("add to order"). business from the
// principal, branch from the path, tableId from the body.
func (ct *controller) placeStaffOrder(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	var req StaffPlaceOrderReq
	if !ct.bindJSON(c, &req) {
		return
	}
	tableID, err := uuid.Parse(strings.TrimSpace(req.TableID))
	if err != nil {
		ct.ru.FailCode(c, CodeValidation)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.PlaceStaffOrder(c.Request.Context(), biz, branchID, tableID,
		PlaceOrderReq{Lines: req.Lines, Note: req.Note}))
}

func (ct *controller) getOrder(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetOrder(c.Request.Context(), biz, id))
}

func (ct *controller) listOrders(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	// Optional placed_at window (FLAG-24): ?from=&to= (RFC3339 or YYYY-MM-DD). Absent ⇒ live board.
	from := optTime(c.Query("from"))
	to := optTime(c.Query("to"))
	httpx.Result(ct.ru, c, ct.svc.ListOrders(c.Request.Context(), biz, branchID, c.Query("status"), from, to))
}

// ownerArchive backs the owner Finance sales history (FLAG-17): cross-branch, date-filterable,
// keyset-paginated. ?branch= (optional), ?status=, ?from=&to=, ?cursor=, ?limit=.
func (ct *controller) ownerArchive(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var branch *uuid.UUID
	if b := strings.TrimSpace(c.Query("branch")); b != "" {
		id, err := uuid.Parse(b)
		if err != nil {
			ct.ru.FailCode(c, codes.ReqValidation)
			return
		}
		branch = &id
	}
	var limit int32
	if l := strings.TrimSpace(c.Query("limit")); l != "" {
		if n, err := strconv.Atoi(l); err == nil && n > 0 {
			limit = int32(n)
		}
	}
	f := ArchiveFilter{
		BranchID: branch, Status: c.Query("status"), From: optTime(c.Query("from")), To: optTime(c.Query("to")),
		Search: escapeLike(strings.TrimSpace(c.Query("q"))), States: queryList(c, "state"), TableIDs: queryList(c, "table"), ItemIDs: queryList(c, "item"),
		AmountMin: optInt64(c.Query("amountMin")), AmountMax: optInt64(c.Query("amountMax")),
	}
	// Numbered paging: ?page=N (1-based) with ?limit=size → offset + total.
	if pg := strings.TrimSpace(c.Query("page")); pg != "" {
		if n, err := strconv.Atoi(pg); err == nil && n > 0 {
			if limit <= 0 {
				limit = 8
			}
			f.Offset = int32(n-1) * limit
			f.WithTotal = true
		}
	}
	httpx.Result(ct.ru, c, ct.svc.ArchiveOrdersFiltered(c.Request.Context(), biz, f, c.Query("cursor"), limit))
}

// ownerArchiveCounts backs the sales-history tab totals: same filters as the table, minus the tab itself.
func (ct *controller) ownerArchiveCounts(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var branch *uuid.UUID
	if b := strings.TrimSpace(c.Query("branch")); b != "" {
		id, err := uuid.Parse(b)
		if err != nil {
			ct.ru.FailCode(c, codes.ReqValidation)
			return
		}
		branch = &id
	}
	f := ArchiveFilter{
		BranchID: branch, Status: c.Query("status"), From: optTime(c.Query("from")), To: optTime(c.Query("to")),
		Search: escapeLike(strings.TrimSpace(c.Query("q"))), TableIDs: queryList(c, "table"), ItemIDs: queryList(c, "item"),
		AmountMin: optInt64(c.Query("amountMin")), AmountMax: optInt64(c.Query("amountMax")),
	}
	httpx.Result(ct.ru, c, ct.svc.ArchiveCounts(c.Request.Context(), biz, f))
}

// queryList reads a repeatable or comma-separated query param (?state=paid&state=refunded or ?state=paid,refunded).
func queryList(c *gin.Context, key string) []string {
	var out []string
	for _, raw := range c.QueryArray(key) {
		for _, part := range strings.Split(raw, ",") {
			if v := strings.TrimSpace(part); v != "" {
				out = append(out, v)
			}
		}
	}
	return out
}

// optInt64 parses an optional integer query value; absent or unparseable ⇒ nil (no bound).
func optInt64(s string) *int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return nil
	}
	return &n
}

// optTime parses an optional ?from=/?to= query value (RFC3339 or date-only). Returns nil when absent
// or unparseable — an unparseable bound is treated as "no bound on that side", never an error.
func optTime(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		u := t.UTC()
		return &u
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		u := t.UTC()
		return &u
	}
	return nil
}

func (ct *controller) serve(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ServeOrder(c.Request.Context(), biz, id))
}

func (ct *controller) void(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.VoidOrder(c.Request.Context(), biz, id))
}

func (ct *controller) bumpPrep(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	var req BumpPrepReq
	_ = c.ShouldBindJSON(&req) // body optional; defaults to +5 in the service
	httpx.Result(ct.ru, c, ct.svc.BumpPrep(c.Request.Context(), biz, id, req.AddMinutes))
}

// --- staff: kitchen tickets ---

func (ct *controller) listTickets(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListTickets(c.Request.Context(), biz, branchID, c.Query("status")))
}

func (ct *controller) getTicket(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "ticketId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetTicket(c.Request.Context(), biz, id))
}

func (ct *controller) startTicket(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "ticketId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.StartTicket(c.Request.Context(), biz, id))
}

func (ct *controller) readyTicket(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "ticketId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ReadyTicket(c.Request.Context(), biz, id))
}

func (ct *controller) lineDone(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	ticketID, ok := ct.idParam(c, "ticketId")
	if !ok {
		return
	}
	lineID, ok := ct.idParam(c, "lineId")
	if !ok {
		return
	}
	done := c.Query("done") != "false" // default true: tap marks done; ?done=false unticks
	httpx.Result(ct.ru, c, ct.svc.SetLineDone(c.Request.Context(), biz, ticketID, lineID, done))
}

// --- staff: table sessions ---

func (ct *controller) openSession(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	var req OpenSessionReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.OpenSession(c.Request.Context(), biz, branchID, req))
}

// --- floor / occupancy (GAP 9) ---

func (ct *controller) floor(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Floor(c.Request.Context(), biz, branchID))
}

func (ct *controller) assignSession(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	sessionID, ok := ct.idParam(c, "sessionId")
	if !ok {
		return
	}
	var req AssignSessionReq
	if !ct.bindJSON(c, &req) {
		return
	}
	var owner *uuid.UUID
	if req.OwnerUserID != nil && strings.TrimSpace(*req.OwnerUserID) != "" {
		id, err := uuid.Parse(strings.TrimSpace(*req.OwnerUserID))
		if err != nil {
			ct.ru.FailCode(c, CodeValidation)
			return
		}
		owner = &id
	}
	httpx.Result(ct.ru, c, ct.svc.AssignSession(c.Request.Context(), biz, sessionID, owner))
}

func (ct *controller) setSeated(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	sessionID, ok := ct.idParam(c, "sessionId")
	if !ok {
		return
	}
	var req SetSeatedReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.SetSeatedCount(c.Request.Context(), biz, sessionID, req.SeatedCount))
}

// --- stations (GAP 7) ---

func (ct *controller) listStations(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListStations(c.Request.Context(), biz, branchID))
}

func (ct *controller) createStation(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	var req StationInput
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateStation(c.Request.Context(), biz, branchID, req.Name, req.SortOrder))
}

func (ct *controller) updateStation(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	stationID, ok := ct.idParam(c, "stationId")
	if !ok {
		return
	}
	var req StationInput
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateStation(c.Request.Context(), biz, stationID, req.Name, req.SortOrder))
}

func (ct *controller) deleteStation(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	stationID, ok := ct.idParam(c, "stationId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.DeleteStation(c.Request.Context(), biz, stationID))
}

func (ct *controller) routeTicket(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	ticketID, ok := ct.idParam(c, "ticketId")
	if !ok {
		return
	}
	var req RouteTicketReq
	if !ct.bindJSON(c, &req) {
		return
	}
	var station *uuid.UUID
	if req.StationID != nil && strings.TrimSpace(*req.StationID) != "" {
		id, err := uuid.Parse(strings.TrimSpace(*req.StationID))
		if err != nil {
			ct.ru.FailCode(c, CodeValidation)
			return
		}
		station = &id
	}
	httpx.Result(ct.ru, c, ct.svc.RouteTicket(c.Request.Context(), biz, ticketID, station))
}

func (ct *controller) getSession(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "sessionId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetSession(c.Request.Context(), biz, id))
}

func (ct *controller) closeSession(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "sessionId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CloseSession(c.Request.Context(), biz, id))
}
