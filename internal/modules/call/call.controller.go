package call

import (
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type controller struct {
	svc       controllerService
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

// PrincipalFunc pulls (businessID, branchScope, userID) off the gin context.
type PrincipalFunc func(c *gin.Context) (businessID, branchScope, userID string, ok bool)

func newController(svc controllerService, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, ru: ru, principal: pf}
}

func (ct *controller) principals(c *gin.Context) (biz, user uuid.UUID, ok bool) {
	bizS, _, userS, authed := ct.principal(c)
	if !authed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, uuid.UUID{}, false
	}
	b, err := uuid.Parse(bizS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, uuid.UUID{}, false
	}
	u, _ := uuid.Parse(userS)
	return b, u, true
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

func (ct *controller) createGuest(c *gin.Context) {
	var req CreateCallReq
	if err := c.ShouldBindJSON(&req); err != nil {
		// body is optional (reason + note) — a missing body is fine, treat as empty.
		req = CreateCallReq{}
	}
	httpx.Result(ct.ru, c, ct.svc.CreateGuestCall(c.Request.Context(), c.Param("tableToken"), req))
}

func (ct *controller) trackGuest(c *gin.Context) {
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.TrackCall(c.Request.Context(), id))
}

func (ct *controller) cancelGuest(c *gin.Context) {
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CancelGuestCall(c.Request.Context(), id))
}

// --- staff ---

func (ct *controller) list(c *gin.Context) {
	biz, userID, ok := ct.principals(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListCalls(c.Request.Context(), biz, branchID, userID, c.Query("status")))
}

func (ct *controller) get(c *gin.Context) {
	biz, _, ok := ct.principals(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetCall(c.Request.Context(), biz, id))
}

func (ct *controller) accept(c *gin.Context) {
	biz, user, ok := ct.principals(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.AcceptCall(c.Request.Context(), biz, user, id))
}

func (ct *controller) pass(c *gin.Context) {
	biz, user, ok := ct.principals(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	var req PassCallReq
	_ = c.ShouldBindJSON(&req)
	httpx.Result(ct.ru, c, ct.svc.PassCall(c.Request.Context(), biz, user, id, req.Reason))
}

func (ct *controller) done(c *gin.Context) {
	biz, _, ok := ct.principals(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.DoneCall(c.Request.Context(), biz, id))
}

func (ct *controller) cancel(c *gin.Context) {
	biz, _, ok := ct.principals(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CancelCall(c.Request.Context(), biz, id))
}
