package httpx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

// A replayed Idempotency-Key must return the stored response WITHOUT panicking. It used to call a logger
// built from a nil base after the replay was already written, so every replay logged "panic recovered"
// (found by the real-Bachs QA run, 2026-12-31). No Recovery middleware here: a panic fails the test.
func TestIdempotencyReplayDoesNotPanic(t *testing.T) {
	rdb := goredis.NewClient(&goredis.Options{Addr: "localhost:6379", DB: 14})
	if err := rdb.Ping(context.Background()).Err(); err != nil {
		t.Skip("redis not reachable on localhost:6379: ", err)
	}
	defer rdb.Close()
	gin.SetMode(gin.TestMode)
	calls := 0
	r := gin.New()
	r.POST("/x", Idempotency(rdb, nil, "test:"+uuid.NewString(), true, time.Minute), func(c *gin.Context) {
		calls++
		c.JSON(http.StatusCreated, gin.H{"n": calls})
	})
	do := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{"a":1}`))
		req.Header.Set("Idempotency-Key", "k1")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	first, second := do(), do()
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("codes %d %d", first.Code, second.Code)
	}
	if calls != 1 {
		t.Fatalf("handler ran %d times, want 1", calls)
	}
	if first.Body.String() != second.Body.String() {
		t.Fatalf("replay differs: %q vs %q", first.Body.String(), second.Body.String())
	}
}

// With the idempotency store unreachable, a money endpoint (require=true) must fail CLOSED with 503, and an
// optional one (require=false) must still run. Needs no infrastructure: the client points at a dead port.
func TestIdempotencyFailsClosedWhenRedisIsDown(t *testing.T) {
	rdb := goredis.NewClient(&goredis.Options{Addr: "127.0.0.1:1", DialTimeout: 200 * time.Millisecond, MaxRetries: -1})
	defer rdb.Close()
	gin.SetMode(gin.TestMode)
	ru := NewResponseUtil("en")
	ran := 0
	r := gin.New()
	r.POST("/money", Idempotency(rdb, ru, "t:m", true, time.Minute), func(c *gin.Context) { ran++; c.Status(http.StatusCreated) })
	r.POST("/soft", Idempotency(rdb, ru, "t:s", false, time.Minute), func(c *gin.Context) { ran++; c.Status(http.StatusCreated) })
	call := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{}`))
		req.Header.Set("Idempotency-Key", "k")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	if w := call("/money"); w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "SV-REQ-ERR-0012") || ran != 0 {
		t.Fatalf("money endpoint: code %d ran %d body %s", w.Code, ran, w.Body.String())
	}
	if w := call("/soft"); w.Code != http.StatusCreated || ran != 1 {
		t.Fatalf("optional endpoint must still run: code %d ran %d", w.Code, ran)
	}
}
