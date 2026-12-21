package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// TestCORSPreflightAdvertisesEveryVerb guards FLAG-19: the CORS Access-Control-Allow-Methods header
// is a hardcoded literal, and PUT had been left off it, silently breaking every PUT route
// cross-origin (e.g. PUT /owner/business/settings, the admin PUT config/providers routes) for any
// browser client while curl/server-to-server never noticed. This asserts the preflight advertises
// every HTTP verb the API actually registers, so dropping one from the literal fails the build.
func TestCORSPreflightAdvertisesEveryVerb(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CORS([]string{"http://localhost:5173"}))

	req := httptest.NewRequest(http.MethodOptions, "/owner/business/settings", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	req.Header.Set("Access-Control-Request-Method", "PUT")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("preflight should 204, got %d", rec.Code)
	}
	methods := rec.Header().Get("Access-Control-Allow-Methods")
	// Every verb the backend registers on at least one route. If a new verb is added to the router,
	// add it here and to the CORS literal together — that is the whole point of this test.
	for _, verb := range []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		if !strings.Contains(methods, verb) {
			t.Errorf("CORS Access-Control-Allow-Methods %q is missing %q — cross-origin %s routes will "+
				"be blocked by the browser preflight (FLAG-19)", methods, verb, verb)
		}
	}
	// Every custom request header a browser client sends must be advertised, or the preflight blocks
	// the real request. X-Servd-App rides the cross-app handoff exchange (/auth/exchange, sprint
	// 011/013); without it in Allow-Headers the callback exchange fails CORS in the browser.
	headers := rec.Header().Get("Access-Control-Allow-Headers")
	for _, h := range []string{"Content-Type", "Authorization", "X-Request-Id", "Idempotency-Key", "X-Servd-App"} {
		if !strings.Contains(headers, h) {
			t.Errorf("CORS Access-Control-Allow-Headers %q is missing %q — cross-origin requests sending "+
				"that header will be blocked by the browser preflight", headers, h)
		}
	}
}

// TestCORSUnknownOriginGetsNoAllowHeaders confirms the allow-list still gates: an origin not on the
// list receives no CORS allow headers at all (the fix widened methods, it did not open the origin).
func TestCORSUnknownOriginGetsNoAllowHeaders(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(CORS([]string{"http://localhost:5173"}))

	req := httptest.NewRequest(http.MethodGet, "/owner/tables", nil)
	req.Header.Set("Origin", "https://evil.example.com")
	rec := httptest.NewRecorder()
	r.GET("/owner/tables", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.ServeHTTP(rec, req)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("unknown origin should get no Allow-Origin header, got %q", got)
	}
}
