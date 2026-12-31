package identity

import (
	"strings"

	"servd/backend/internal/cosmos/access"
	"servd/backend/internal/cosmos/catalogue"
	"servd/backend/internal/cosmos/templates"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Principal is the authenticated caller, derived from a verified access token and stashed on the
// gin context. Controllers read it via CurrentPrincipal — they never parse the token themselves.
type Principal struct {
	UserID      uuid.UUID
	BusinessID  uuid.UUID
	RoleID      string
	Perms       []string
	Set         access.Set // the Cosmos permission set decoded from the token (sprint 022)
	BranchScope string     // "" = all branches
	Audience    string     // owner | staff | admin
	SessionID   string
}

// HasPerm reports whether the principal holds a permission.
// A new-style key (catalogue) is checked against the decoded set; an old-style name (take-orders, ...)
// is held when ANY of the keys it expanded into is held (transition only: routes are moved to cosmos guards).
func (p Principal) HasPerm(perm string) bool {
	if _, ok := catalogue.Get(catalogue.Perm(perm)); ok {
		return p.Set.Has(catalogue.Perm(perm))
	}
	if ks, ok := templates.Legacy(perm); ok {
		for _, k := range ks {
			if p.Set.Has(k) {
				return true
			}
		}
	}
	return auth.HasPerm(p.Perms, perm)
}

// Holds reports whether the principal holds a catalogue permission.
func (p Principal) Holds(k catalogue.Perm) bool { return p.Set.Has(k) }

// principalFromClaims builds the Principal from verified claims: the bitset when present (new tokens),
// else the legacy permission strings (tokens minted before sprint 022, valid for at most 15 minutes).
func principalFromClaims(cl *auth.Claims) Principal {
	p := Principal{
		UserID: cl.UserID, BusinessID: cl.BusinessID, RoleID: cl.RoleID, Perms: cl.Perms,
		BranchScope: cl.BranchScope, Audience: cl.Audience, SessionID: cl.SessionID,
	}
	if cl.PermBits != "" {
		if set, err := access.Decode(cl.PermBits); err == nil {
			p.Set = set
			for _, k := range set.Perms() {
				p.Perms = append(p.Perms, string(k))
			}
		}
	} else {
		for _, old := range cl.Perms { // pre-022 token: expand the old names so the set is complete
			if ks, ok := templates.Legacy(old); ok {
				for _, k := range ks {
					p.Set.Add(k)
				}
			}
		}
	}
	return p
}

const principalKey = "servd.principal"
const guestKey = "servd.guest"

// Authenticator builds the middleware that verifies the bearer access token and attaches a
// Principal. A missing/invalid/expired token is a clean 401 (SV-AUTH-ERR-0001) — never a 500,
// never a leaked reason. The token is self-contained (perms travel in it), so this does no DB
// read on the hot path (RFC §5a.iii).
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
		if err != nil {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		// Reject an ADMIN-audience token on business routes (N-03): admin tokens are minted by the
		// same issuer/secret, so they verify here, but an admin principal has no business identity
		// (biz=nil) and no business perms. Keeping the audiences disjoint is tidier than relying on
		// downstream handlers to tolerate a nil biz.
		if claims.Audience == auth.AudAdmin || claims.Audience == auth.AudPartner {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		c.Set(principalKey, principalFromClaims(claims))
		c.Next()
	}
}

// StreamAuthenticator is Authenticator for the SSE endpoint (FLAG-07). The browser's native
// EventSource can only open a plain URL — it cannot set an Authorization header — so this variant
// also accepts the access token from a `?token=` query param as a fallback to the header. It is
// deliberately NOT the default Authenticator: a token in a URL can land in access logs and
// Referer headers, a tradeoff only worth making for SSE, where EventSource leaves no alternative.
// A header, when present, still wins. Everything else (admin-audience rejection, the principal it
// attaches, the 401 shape) is identical to Authenticator.
func (m *Module) StreamAuthenticator() gin.HandlerFunc {
	ru := m.ru
	issuer := m.issuer
	return func(c *gin.Context) {
		raw := bearer(c)
		if raw == "" {
			raw = strings.TrimSpace(c.Query("token"))
		}
		if raw == "" {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		claims, err := issuer.Verify(raw)
		if err != nil {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		if claims.Audience == auth.AudAdmin || claims.Audience == auth.AudPartner {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		c.Set(principalKey, principalFromClaims(claims))
		c.Next()
	}
}

// OptionalAuthenticator attaches a Principal when a valid bearer token is present, but never
// rejects: a missing or invalid token simply means no principal on the context. Used by endpoints
// that serve both guests and signed-in staff (e.g. /ref/call-reasons), where an authenticated
// business should see its own data but an anonymous caller still gets a public default.
func (m *Module) OptionalAuthenticator() gin.HandlerFunc {
	issuer := m.issuer
	return func(c *gin.Context) {
		raw := bearer(c)
		if raw == "" {
			c.Next()
			return
		}
		claims, err := issuer.Verify(raw)
		if err != nil {
			c.Next()
			return
		}
		// Admin tokens don't resolve a business principal here (N-03) — treat as anonymous.
		if claims.Audience == auth.AudAdmin || claims.Audience == auth.AudPartner {
			c.Next()
			return
		}
		c.Set(principalKey, principalFromClaims(claims))
		c.Next()
	}
}

// RequirePerm gates a route on a permission. Authenticated-but-unauthorized is 403
// (SV-AUTHZ-ERR-0001), distinct from the 401 of no token. Must run after Authenticator.
func (m *Module) RequirePerm(perm string) gin.HandlerFunc {
	ru := m.ru
	return func(c *gin.Context) {
		p, ok := CurrentPrincipal(c)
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

// RequireOwner gates a route on owner audience (owner-only screens: billing, roles, branches).
func (m *Module) RequireOwner() gin.HandlerFunc {
	ru := m.ru
	return func(c *gin.Context) {
		p, ok := CurrentPrincipal(c)
		if !ok {
			ru.FailCode(c, codes.Unauthorized)
			c.Abort()
			return
		}
		if p.Audience != auth.AudOwner {
			ru.FailCode(c, codes.Forbidden)
			c.Abort()
			return
		}
		c.Next()
	}
}

// GuestResolver resolves a table token (from the X-Table-Token header or :token path param) into
// a GuestScope and attaches it. A bad/inactive token is 403 — a guest URL that no longer maps to a
// live table is forbidden, not "not found" (no table enumeration; RFC §5a.i, §5e.iv).
func (m *Module) GuestResolver(fromPath bool) gin.HandlerFunc {
	ru := m.ru
	svc := m.Service
	return func(c *gin.Context) {
		token := c.GetHeader("X-Table-Token")
		if fromPath {
			token = c.Param("token")
		}
		res := svc.ResolveTableToken(c.Request.Context(), token)
		if !res.IsOk() {
			ru.FailCode(c, codes.Forbidden)
			c.Abort()
			return
		}
		c.Set(guestKey, res.Value())
		c.Next()
	}
}

// CurrentPrincipal reads the authenticated principal off the context.
func CurrentPrincipal(c *gin.Context) (Principal, bool) {
	v, ok := c.Get(principalKey)
	if !ok {
		return Principal{}, false
	}
	p, ok := v.(Principal)
	return p, ok
}

// CurrentGuest reads the resolved guest scope off the context.
func CurrentGuest(c *gin.Context) (GuestScope, bool) {
	v, ok := c.Get(guestKey)
	if !ok {
		return GuestScope{}, false
	}
	g, ok := v.(GuestScope)
	return g, ok
}

// bearer extracts the token from an Authorization: Bearer header.
func bearer(c *gin.Context) string {
	h := c.GetHeader("Authorization")
	const p = "Bearer "
	if len(h) > len(p) && strings.EqualFold(h[:len(p)], p) {
		return strings.TrimSpace(h[len(p):])
	}
	return ""
}

// ensure Failure stays referenced (used indirectly via ru.FailCode) — keeps the import honest if
// the file is edited down later.
var _ = httpx.Failure{}
