package upload

import (
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
)

type controller struct {
	svc       *service
	ru        *httpx.ResponseUtil
	principal PrincipalFunc
}

// PrincipalFunc pulls (businessID, branchScope, userID) off the gin context (same shape the other
// owner modules use).
type PrincipalFunc func(c *gin.Context) (businessID, branchScope, userID string, ok bool)

func newController(svc *service, ru *httpx.ResponseUtil, pf PrincipalFunc) *controller {
	return &controller{svc: svc, ru: ru, principal: pf}
}

// scope returns the caller's business id as the object-key scope. Any AUTHENTICATED caller is allowed
// (§4A: the generalized endpoint is auth-only, not edit-menus-gated); an authenticated audience with
// no business (e.g. a platform admin) yields an empty scope, which the service maps to a neutral
// "platform" prefix. Only a missing/invalid principal is rejected (401).
func (ct *controller) scope(c *gin.Context) (string, bool) {
	bizS, _, _, authed := ct.principal(c)
	if !authed {
		ct.ru.FailCode(c, codes.Unauthorized)
		return "", false
	}
	return bizS, true
}

func (ct *controller) presign(c *gin.Context) {
	bizScope, ok := ct.scope(c)
	if !ok {
		return
	}
	var in PresignReq
	if err := c.ShouldBindJSON(&in); err != nil {
		ct.ru.FailCode(c, codes.ReqMalformed)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Presign(c.Request.Context(), bizScope, in))
}
