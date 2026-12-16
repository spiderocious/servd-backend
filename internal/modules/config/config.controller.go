package config

import (
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// controller is the HTTP boundary (RFC §2d). Public endpoints (rates/public/ref) need no tenant;
// call-reason reads + admin writes resolve the business from the principal via the injected func.
type controller struct {
	svc       *service
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

// PrincipalFunc pulls the tenant business id off the gin context (wired to identity.CurrentPrincipal).
type PrincipalFunc func(c *gin.Context) (businessID string, ok bool)

func newController(svc *service, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, ru: ru, principal: pf}
}

func (ct *controller) biz(c *gin.Context) (uuid.UUID, bool) {
	s, ok := ct.principal(c)
	if !ok {
		ct.ru.FailCode(c, codes.Unauthorized)
		return uuid.UUID{}, false
	}
	id, parsed := parseID(s)
	if !parsed {
		ct.ru.FailCode(c, codes.Unauthorized)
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

// --- public ---

func (ct *controller) rates(c *gin.Context)   { httpx.Result(ct.ru, c, ct.svc.Rates(c.Request.Context())) }
func (ct *controller) public(c *gin.Context)  { httpx.Result(ct.ru, c, ct.svc.Public(c.Request.Context())) }
func (ct *controller) refData(c *gin.Context) { httpx.Result(ct.ru, c, ct.svc.RefData(c.Request.Context())) }

// callReasonsPublic serves the active reason set. When a tenant is present (authenticated staff/
// owner) it returns that business's set; otherwise the platform defaults (guest pre-scope is rare —
// the guest sheet usually comes through the table-token composition, but this keeps /ref usable).
func (ct *controller) callReasons(c *gin.Context) {
	if s, ok := ct.principal(c); ok {
		if id, parsed := parseID(s); parsed {
			httpx.Result(ct.ru, c, ct.svc.GetCallReasons(c.Request.Context(), id))
			return
		}
	}
	// no tenant → platform defaults via the nil-UUID cache bucket
	httpx.Result(ct.ru, c, ct.svc.GetCallReasons(c.Request.Context(), uuid.UUID{}))
}

// --- owner/admin call-reason CRUD ---

func (ct *controller) createReason(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	var in ReasonInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.CreateCallReason(c.Request.Context(), biz, in))
}

func (ct *controller) updateReason(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, parsed := parseID(c.Param("id"))
	if !parsed {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	var in ReasonInput
	if !ct.bindJSON(c, &in) {
		return
	}
	httpx.Result(ct.ru, c, ct.svc.UpdateCallReason(c.Request.Context(), biz, id, in))
}

func (ct *controller) removeReason(c *gin.Context) {
	biz, ok := ct.biz(c)
	if !ok {
		return
	}
	id, parsed := parseID(c.Param("id"))
	if !parsed {
		ct.ru.FailCode(c, codes.ReqValidation)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.RemoveCallReason(c.Request.Context(), biz, id))
}
