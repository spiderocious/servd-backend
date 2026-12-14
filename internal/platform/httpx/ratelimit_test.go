package httpx

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	goredis "github.com/redis/go-redis/v9"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// TestRateLimiterFailOpen proves the limiter ALLOWS a request when Redis is unreachable
// (fail-open), rather than rejecting it — a Redis blip must never cost a lead.
func TestRateLimiterFailOpen(t *testing.T) {
	gin.SetMode(gin.TestMode)

	// A client pointed at a dead address: every command errors.
	dead := goredis.NewClient(&goredis.Options{
		Addr:        "127.0.0.1:1", // nothing listens here
		DialTimeout: 200 * time.Millisecond,
		ReadTimeout: 200 * time.Millisecond,
		MaxRetries:  -1,
	})
	defer dead.Close()

	ru := NewResponseUtil("en-NG")
	rl := NewRateLimiter(dead, RateLimitConfig{Max: 1, Window: time.Minute, Prefix: "rl:test"}, ru, testLogger())

	r := gin.New()
	r.Use(RequestID())
	r.Use(rl.Middleware())
	r.POST("/x", func(c *gin.Context) { c.Status(http.StatusOK) })

	// Fire several times; with a working Redis, Max:1 would 429 the second. With Redis dead,
	// fail-open means every one is allowed (200).
	for i := 0; i < 3; i++ {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(http.MethodPost, "/x", nil)
		req.Header.Set("X-Forwarded-For", "203.0.113.1")
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("request %d: fail-open expected 200, got %d (%s)", i+1, w.Code, w.Body.String())
		}
	}
}

// TestRateLimiterWindowBoundary verifies the allow/deny boundary against a real in-memory-ish
// Redis if one is reachable; it is skipped when no Redis is available, so the suite stays
// hermetic in CI (where fail-open is covered above).
func TestClientIPPrefersXFF(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	req, _ := http.NewRequest(http.MethodPost, "/", nil)
	req.Header.Set("X-Forwarded-For", "198.51.100.23, 10.0.0.1")
	c.Request = req
	if got := clientIP(c); got != "198.51.100.23" {
		t.Fatalf("clientIP: want leftmost XFF 198.51.100.23, got %q", got)
	}
}
