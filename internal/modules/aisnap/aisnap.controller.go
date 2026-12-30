package aisnap

import (
	"strconv"
	"strings"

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

func (ct *controller) create(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req CreateJobReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateJob(c.Request.Context(), biz, req))
}

func (ct *controller) get(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.GetJob(c.Request.Context(), biz, id))
}

func (ct *controller) list(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListJobs(c.Request.Context(), biz))
}

func (ct *controller) publish(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	var req PublishReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Publish(c.Request.Context(), biz, id, req))
}

func (ct *controller) retry(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RetryJob(c.Request.Context(), biz, c.Param("id")))
}

func (ct *controller) createDraft(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req DraftReq
	_ = c.ShouldBindJSON(&req) // an empty body is a valid "start a session"
	httpx.Result(ct.ru, c, ct.svc.CreateDraft(c.Request.Context(), biz, req))
}

func (ct *controller) addPage(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req AddPageReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.AddPage(c.Request.Context(), biz, c.Param("id"), req))
}

func (ct *controller) removePage(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	idx, err := strconv.Atoi(c.Param("index"))
	if err != nil {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RemovePage(c.Request.Context(), biz, c.Param("id"), idx))
}

func (ct *controller) reorderPages(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req ReorderReq
	if !ct.bindJSON(c, &req) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ReorderPages(c.Request.Context(), biz, c.Param("id"), req))
}

func (ct *controller) submitDraft(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var req SubmitReq
	_ = c.ShouldBindJSON(&req)
	httpx.Result(ct.ru, c, ct.svc.SubmitDraft(c.Request.Context(), biz, c.Param("id"), req))
}

func (ct *controller) discardDraft(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.DiscardDraft(c.Request.Context(), biz, c.Param("id")))
}
