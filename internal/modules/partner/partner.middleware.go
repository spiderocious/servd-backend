package partner

import (
	"github.com/google/uuid"
	"strings"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"

	"github.com/gin-gonic/gin"
)

const (
	partnerIDKey    = "servd.partner.id"
	partnerTokenKey = "servd.partner.token"
)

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
		// If session tracking is wired, a signed-out device's token is rejected even though the JWT is
		// still cryptographically valid — this is what makes "Sign out" on a device actually work. Every
		// login mints a session row, so a valid bearer always has one; a missing/revoked row (active ==
		// false) means the device was signed out. A DB error is non-fatal (fail open on infra blips, not
		// on an explicit sign-out). On success, bump last_used_at so the device list stays current.
		if m.sessions != nil {
			h := hashToken(raw)
			active, serr := m.sessions.SessionActive(c.Request.Context(), h)
			if serr == nil && !active {
				ru.FailCode(c, codes.Unauthorized)
				c.Abort()
				return
			}
			if serr == nil {
				_ = m.sessions.TouchSession(c.Request.Context(), h)
			}
		}
		c.Set(partnerIDKey, claims.UserID.String())
		c.Set(partnerTokenKey, raw) // for session matching (signed-in-devices "this device" + sign-out-others)
		c.Next()
	}
}

// currentToken reads the raw bearer token the authenticator stashed (to match the acting session).
func currentToken(c *gin.Context) string {
	if v, ok := c.Get(partnerTokenKey); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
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

// CurrentPartnerID reads the authenticated partner's id off the request (for the Cosmos subject).
func CurrentPartnerID(c *gin.Context) (uuid.UUID, bool) {
	v, ok := c.Get(partnerIDKey)
	if !ok {
		return uuid.UUID{}, false
	}
	s, _ := v.(string)
	id, err := uuid.Parse(s)
	return id, err == nil
}
