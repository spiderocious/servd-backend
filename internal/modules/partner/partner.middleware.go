package partner

import (
	"strings"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"

	"github.com/gin-gonic/gin"
)

const partnerIDKey = "servd.partner.id"

// authenticator verifies the bearer token AND that it is an aud:partner token, then stashes the
// partner id. A business/admin token on a partner route is a clean 401 — partner is a separate
// audience. Perms travel in the token; no DB read on the hot path.
func (m *Module) authenticator() gin.HandlerFunc {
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
		if err != nil || claims.Audience != auth.AudPartner {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		c.Set(partnerIDKey, claims.UserID.String())
		c.Next()
	}
}

// currentPartnerID reads the partner id the authenticator stashed (the controller's PrincipalFunc).
func currentPartnerID(c *gin.Context) (string, bool) {
	v, ok := c.Get(partnerIDKey)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok && s != ""
}

func bearer(c *gin.Context) string {
	h := c.GetHeader("Authorization")
	const p = "Bearer "
	if strings.HasPrefix(h, p) {
		return strings.TrimSpace(h[len(p):])
	}
	return ""
}
