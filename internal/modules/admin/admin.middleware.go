package admin

import (
	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/cosmos/templates"
	"strings"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Principal is the authenticated admin operator, derived from a verified aud:admin token. Distinct
// type from the business Principal — admin perms are a separate namespace (RFC §7a.i) and an admin
// token carries no business scope.
type Principal struct {
	AdminID uuid.UUID
	Role    string
	Perms   []string
	Set     access.Set // Cosmos: what this operator's role holds (platform template)
}

func (p Principal) HasPerm(perm string) bool { return auth.HasPerm(p.Perms, perm) }

const adminPrincipalKey = "servd.admin.principal"

// Authenticator verifies the bearer token AND that it is an aud:admin token. A business token
// (aud:owner/staff) on an admin route is a clean 401 — the admin console is a separate audience,
// not a permission the business side could ever hold. No DB read on the hot path (perms travel in
// the token); the admin row is re-read only on /me.
func (m *Module) Authenticator() gin.HandlerFunc {
	ru := m.ru
	issuer := m.issuer
	return func(c *gin.Context) {
		raw := bearer(c)
		if raw == "" {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		claims, err := issuer.Verify(raw)
		if err != nil || claims.Audience != auth.AudAdmin {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		c.Set(adminPrincipalKey, Principal{
			AdminID: claims.UserID,
			Role:    claims.RoleID,
			Perms:   claims.Perms,
			Set:     m.roleSets.get(c.Request.Context(), claims.RoleID),
		})
		c.Next()
	}
}

// RequirePerm gates an admin route on an admin permission (admin:config, admin:money, …).
// Authenticated-but-unauthorized is 403, distinct from the 401 of no/invalid token.
func (m *Module) RequirePerm(perm string) gin.HandlerFunc {
	ru := m.ru
	return func(c *gin.Context) {
		p, ok := CurrentAdmin(c)
		if !ok {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		if !p.HasPerm(perm) {
			ru.FailCode(c, codes.Forbidden)
			c.Abort()
			return
		}
		c.Next()
	}
}

// CurrentAdmin reads the authenticated admin principal off the context.
func CurrentAdmin(c *gin.Context) (Principal, bool) {
	v, ok := c.Get(adminPrincipalKey)
	if !ok {
		return Principal{}, false
	}
	p, ok := v.(Principal)
	return p, ok
}

func bearer(c *gin.Context) string {
	h := c.GetHeader("Authorization")
	const p = "Bearer "
	if len(h) > len(p) && strings.EqualFold(h[:len(p)], p) {
		return strings.TrimSpace(h[len(p):])
	}
	return ""
}

var _ = httpx.Failure{}

// operatorSet is what an operator role holds: its platform template (super_admin, support, finance_ops,
// read_only) plus the baseline every active person has. Operators cannot enter a restaurant (D22-18).
func operatorSet(role string) access.Set {
	t, ok := templates.Platform(role)
	if !ok {
		return access.Resolve(access.Assignment{}, access.ResolveOpts{})
	}
	return access.Resolve(access.Assignment{Roles: [][]catalogue.Perm{t.Permissions}}, access.ResolveOpts{})
}

// OperatorSet exposes the operator's Cosmos set from a request (for the composition root's Subject).
func OperatorSet(p Principal) access.Set { return p.Set }
