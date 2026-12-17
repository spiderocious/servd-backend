package order

import (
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

func (ct *controller) track(c *gin.Context) {
	httpx.Result(ct.ru, c, ct.svc.TrackOrder(c.Request.Context(), c.Param("ref")))
}

// --- staff: orders ---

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
	httpx.Result(ct.ru, c, ct.svc.ListOrders(c.Request.Context(), biz, branchID, c.Query("status")))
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
	httpx.Result(ct.ru, c, ct.svc.ListTickets(c.Request.Context(), biz, branchID))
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
