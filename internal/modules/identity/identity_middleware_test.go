package identity

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"servd/backend/internal/platform/auth"
	"servd/backend/internal/platform/httpx"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// streamTestModule builds a Module with just the pieces the auth middleware touches (RU + Issuer).
// The repo/service are never reached by Authenticator/StreamAuthenticator, so a nil pool is fine.
func streamTestModule(t *testing.T) (*Module, *auth.Issuer) {
	t.Helper()
	iss := auth.NewIssuer("stream-test-secret", time.Minute, time.Hour)
	m := New(Deps{
		RU:     httpx.NewResponseUtil("en"),
		Issuer: iss,
	})
	return m, iss
}

func mintStreamToken(t *testing.T, iss *auth.Issuer, aud string) string {
	t.Helper()
	tok, _, err := iss.Mint(auth.Claims{
		UserID:     uuid.New(),
		BusinessID: uuid.New(),
		Perms:      []string{auth.PermTakeOrders},
		Audience:   aud,
		SessionID:  uuid.NewString(),
	})
	if err != nil {
		t.Fatalf("mint token: %v", err)
	}
	return tok
}

// runStream drives one request through StreamAuthenticator + a handler that 200s and records whether
// a principal was attached, returning the HTTP status and that flag.
func runStream(m *Module, req *http.Request) (int, bool) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	var sawPrincipal bool
	r.GET("/stream", m.StreamAuthenticator(), func(c *gin.Context) {
		_, sawPrincipal = CurrentPrincipal(c)
		c.Status(http.StatusOK)
	})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w.Code, sawPrincipal
}

// TestStreamAuthenticator is the FLAG-07 fix: native EventSource can't set an Authorization header,
// so /stream must also accept the access token via ?token=. Header still wins, admin audience and
// bad/missing tokens are still 401 — identical to the plain Authenticator otherwise.
func TestStreamAuthenticator(t *testing.T) {
	m, iss := streamTestModule(t)

	t.Run("header token authenticates", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/stream", nil)
		req.Header.Set("Authorization", "Bearer "+mintStreamToken(t, iss, auth.AudOwner))
		code, ok := runStream(m, req)
		if code != http.StatusOK || !ok {
			t.Fatalf("header token: status=%d principal=%v, want 200/true", code, ok)
		}
	})

	t.Run("query token authenticates (EventSource path)", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/stream?token="+mintStreamToken(t, iss, auth.AudStaff), nil)
		code, ok := runStream(m, req)
		if code != http.StatusOK || !ok {
			t.Fatalf("query token: status=%d principal=%v, want 200/true", code, ok)
		}
	})

	t.Run("no token is 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/stream", nil)
		code, ok := runStream(m, req)
		if code != http.StatusUnauthorized || ok {
			t.Fatalf("no token: status=%d principal=%v, want 401/false", code, ok)
		}
	})

	t.Run("garbage query token is 401", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/stream?token=not-a-jwt", nil)
		code, ok := runStream(m, req)
		if code != http.StatusUnauthorized || ok {
			t.Fatalf("bad token: status=%d principal=%v, want 401/false", code, ok)
		}
	})

	t.Run("admin-audience token is rejected (N-03)", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/stream?token="+mintStreamToken(t, iss, auth.AudAdmin), nil)
		code, ok := runStream(m, req)
		if code != http.StatusUnauthorized || ok {
			t.Fatalf("admin token: status=%d principal=%v, want 401/false", code, ok)
		}
	})
}
