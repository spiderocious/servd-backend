package shift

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
	u, err := uuid.Parse(userS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, uuid.UUID{}, false
	}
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

func (ct *controller) bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return false
	}
	return true
}

// --- owner schedule ---

func (ct *controller) schedule(c *gin.Context) {
	biz, _, ok := ct.principals(c)
	if !ok {
		return
	}
	var req ScheduleReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Schedule(c.Request.Context(), biz, req))
}

func (ct *controller) listSchedule(c *gin.Context) {
	biz, _, ok := ct.principals(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListSchedule(c.Request.Context(), biz, branchID, c.Query("from"), c.Query("to")))
}

func (ct *controller) updateSchedule(c *gin.Context) {
	biz, _, ok := ct.principals(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	var req ScheduleReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateSchedule(c.Request.Context(), biz, id, req))
}

func (ct *controller) deleteSchedule(c *gin.Context) {
	biz, _, ok := ct.principals(c)
	if !ok {
		return
	}
	id, ok := ct.idParam(c, "id")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.DeleteSchedule(c.Request.Context(), biz, id))
}

// --- waiter me ---

func (ct *controller) me(c *gin.Context) {
	_, user, ok := ct.principals(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Me(c.Request.Context(), user))
}

func (ct *controller) start(c *gin.Context) {
	biz, user, ok := ct.principals(c)
	if !ok {
		return
	}
	var req StartReq
	_ = c.ShouldBindJSON(&req)
	httpx.Result(ct.ru, c, ct.svc.Start(c.Request.Context(), biz, user, req))
}

func (ct *controller) breakShift(c *gin.Context) {
	biz, user, ok := ct.principals(c)
	if !ok {
		return
	}
	var req BreakReq
	_ = c.ShouldBindJSON(&req)
	httpx.Result(ct.ru, c, ct.svc.Break(c.Request.Context(), biz, user, req))
}

func (ct *controller) resume(c *gin.Context) {
	biz, user, ok := ct.principals(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Resume(c.Request.Context(), biz, user))
}

func (ct *controller) end(c *gin.Context) {
	biz, user, ok := ct.principals(c)
	if !ok {
		return
	}
	var req EndReq
	_ = c.ShouldBindJSON(&req) // body optional (no hand-off target is fine)
	httpx.Result(ct.ru, c, ct.svc.End(c.Request.Context(), biz, user, req))
}

func (ct *controller) roster(c *gin.Context) {
	biz, _, ok := ct.principals(c)
	if !ok {
		return
	}
	branchID, ok := ct.idParam(c, "branchId")
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Roster(c.Request.Context(), biz, branchID))
}
