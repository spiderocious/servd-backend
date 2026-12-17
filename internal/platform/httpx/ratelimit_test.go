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

// TestClientIPCountsTrustedProxiesFromRight verifies the hardened IP resolution (F-SEC-RL): with
// one trusted proxy hop, the client is the X-Forwarded-For entry JUST LEFT of the rightmost, and a
// client-prepended spoof entry does NOT shift it. 0 trusted proxies ignores the header entirely.
func TestClientIPCountsTrustedProxiesFromRight(t *testing.T) {
	gin.SetMode(gin.TestMode)

	newCtx := func(xff string) *gin.Context {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		req, _ := http.NewRequest(http.MethodPost, "/", nil)
		req.RemoteAddr = "203.0.113.9:4444" // the socket peer (the trusted proxy, in prod)
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		c.Request = req
		return c
	}

	// One trusted proxy: real client is the entry left of the rightmost (the proxy-written hop).
	if got := clientIP(newCtx("198.51.100.23, 10.0.0.1"), 1); got != "198.51.100.23" {
		t.Fatalf("one trusted proxy: want client 198.51.100.23, got %q", got)
	}

	// A spoofed leftmost entry must NOT become the key: with one trusted proxy the client is still
	// the second-from-right. "evil" prepended by the client is ignored.
	if got := clientIP(newCtx("evil, 198.51.100.23, 10.0.0.1"), 1); got != "198.51.100.23" {
		t.Fatalf("spoofed XFF: want real client 198.51.100.23, got %q (spoof bypassed the limiter)", got)
	}

	// Too few hops for the configured trust → fall back to the socket peer, not a client value.
	if got := clientIP(newCtx("just-one"), 1); got != "203.0.113.9" {
		t.Fatalf("short header: want socket peer 203.0.113.9, got %q", got)
	}

	// Zero trusted proxies → ignore the header, use the socket peer.
	if got := clientIP(newCtx("198.51.100.23, 10.0.0.1"), 0); got != "203.0.113.9" {
		t.Fatalf("no trusted proxy: want socket peer 203.0.113.9, got %q", got)
	}
}
