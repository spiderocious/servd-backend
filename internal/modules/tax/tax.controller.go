package tax

import (
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// controller is the HTTP boundary (RFC §2d). Owner tax-rule CRUD + a tax preview; the order module
// uses the Service seam directly (no HTTP).
type controller struct {
	svc       *service
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

// PrincipalFunc pulls the tenant business id + branch scope off the gin context.
type PrincipalFunc func(c *gin.Context) (businessID, branchScope string, ok bool)

func newController(svc *service, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, ru: ru, principal: pf}
}

func (ct *controller) scope(c *gin.Context) (uuid.UUID, *uuid.UUID, bool) {
	bizS, branchS, ok := ct.principal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, nil, false
	}
	biz, err := uuid.Parse(bizS)
	if err != nil {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, nil, false
	}
	var branch *uuid.UUID
	if branchS != "" {
		if b, err := uuid.Parse(branchS); err == nil {
			branch = &b
		}
	}
	return biz, branch, true
}

func (ct *controller) bindJSON(c *gin.Context, dst any) bool {
	if err := c.ShouldBindJSON(dst); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return false
	}
	return true
}

func (ct *controller) listRules(c *gin.Context) {
	biz, _, ok := ct.scope(c)
	if !ok {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.ListRules(c.Request.Context(), biz))
}

func (ct *controller) createRule(c *gin.Context) {
	biz, _, ok := ct.scope(c)
	if !ok {
		return
	}
	var in RuleInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateRule(c.Request.Context(), biz, in))
}

func (ct *controller) updateRule(c *gin.Context) {
	biz, _, ok := ct.scope(c)
	if !ok {
		return
	}
	id, parsed := uuid.Parse(c.Param("id"))
	if parsed != nil {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	var in RuleInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateRule(c.Request.Context(), biz, id, in))
}

func (ct *controller) removeRule(c *gin.Context) {
	biz, _, ok := ct.scope(c)
	if !ok {
		return
	}
	id, parsed := uuid.Parse(c.Param("id"))
	if parsed != nil {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RemoveRule(c.Request.Context(), biz, id))
}

func (ct *controller) preview(c *gin.Context) {
	biz, branch, ok := ct.scope(c)
	if !ok {
		return
	}
	var in PreviewInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Preview(c.Request.Context(), biz, branch, in))
}
