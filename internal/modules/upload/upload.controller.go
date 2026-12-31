package upload

import (
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"strings"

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
	// Sprint 022: each upload kind needs its own permission (menu photo, logo, avatar, AI-Snap, support).
	if perm, known := uploadKindPerm[strings.TrimSpace(in.Kind)]; known && !cosmos.Allowed(c, perm) {
		cosmos.Refuse(c, perm)
		return
	}
	httpx.Result(ct.ru, c, ct.svc.Presign(c.Request.Context(), bizScope, in))
}

// uploadKindPerm maps an upload kind to the permission that allows it.
var uploadKindPerm = map[string]catalogue.Perm{
	"menu-photo": catalogue.PermUploadMenuPhoto,
	"logo":       catalogue.PermUploadLogo,
	"avatar":     catalogue.PermUploadAvatar,
	"aisnap":     catalogue.PermUploadAisnap,
	"support":    catalogue.PermUploadSupport,
}
