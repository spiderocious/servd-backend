package httpx

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/logging"

	"github.com/gin-gonic/gin"
	goredis "github.com/redis/go-redis/v9"
)

// Rate limiting (RFC §12f.i): a public endpoint is spam-rate-limited in Redis. This is a
// fixed-window counter — INCR a per-key counter, set a TTL on first hit, reject past the max
// within the window. It is FAIL-OPEN: if Redis errors at request time we allow the request and
// log a warning (losing a lead to a Redis blip is worse than briefly not limiting; Mongo still
// guards dedupe + double-booking). Redis is required at BOOT, so this only trips on a mid-run
// outage.

// RateLimitConfig controls one limiter instance.
type RateLimitConfig struct {
	Max    int           // max requests per window per key
	Window time.Duration // the window length
	Prefix string        // redis key prefix, e.g. "rl:demo"
}

// RateLimiter is a per-key fixed-window limiter backed by Redis.
type RateLimiter struct {
	rdb *goredis.Client
	cfg RateLimitConfig
	log *slog.Logger
	ru  *ResponseUtil
}

// NewRateLimiter builds a limiter. rdb may be nil only if the caller guarantees the middleware
// is never mounted without Redis; in this app Redis is required at boot so rdb is always set.
func NewRateLimiter(rdb *goredis.Client, cfg RateLimitConfig, ru *ResponseUtil, log *slog.Logger) *RateLimiter {
	if cfg.Max <= 0 {
		cfg.Max = 5
	}
	if cfg.Window <= 0 {
		cfg.Window = 10 * time.Minute
	}
	if cfg.Prefix == "" {
		cfg.Prefix = "rl"
	}
	return &RateLimiter{rdb: rdb, cfg: cfg, ru: ru, log: log}
}

// Middleware limits by client IP. On limit it responds 429 with Retry-After; on a Redis error
// it allows the request (fail-open) and logs.
func (rl *RateLimiter) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		ip := clientIP(c)
		key := rl.cfg.Prefix + ":" + ip

		allowed, retryAfter, err := rl.take(c.Request.Context(), key)
		if err != nil {
			// FAIL-OPEN: Redis hiccuped — let the request through, but make it visible.
			logging.FromContext(c.Request.Context(), rl.log).Warn("rate-limit fail-open (redis error)",
				"err", err.Error(), "key", key)
			c.Next()
			return
		}
		if !allowed {
			secs := int(retryAfter.Seconds())
			if secs < 1 {
				secs = 1
			}
			c.Header("Retry-After", strconv.Itoa(secs))
			rl.ru.FailCode(c, codes.RateLimited)
			c.Abort()
			return
		}
		c.Next()
	}
}

// take increments the window counter and reports whether the request is allowed, plus the time
// until the window resets (for Retry-After). Fixed window: first hit sets the TTL.
func (rl *RateLimiter) take(ctx context.Context, key string) (allowed bool, retryAfter time.Duration, err error) {
	// INCR then, if this is the first hit, set the expiry to the window.
	n, err := rl.rdb.Incr(ctx, key).Result()
	if err != nil {
		return false, 0, err
	}
	if n == 1 {
		if err := rl.rdb.Expire(ctx, key, rl.cfg.Window).Err(); err != nil {
			return false, 0, err
		}
	}
	if n > int64(rl.cfg.Max) {
		ttl, terr := rl.rdb.TTL(ctx, key).Result()
		if terr != nil || ttl < 0 {
			ttl = rl.cfg.Window
		}
		return false, ttl, nil
	}
	return true, 0, nil
}

// clientIP resolves the caller IP, trusting the leftmost X-Forwarded-For entry when present
// (Brimble/edge sets it) and falling back to gin's ClientIP.
func clientIP(c *gin.Context) string {
	if xff := c.GetHeader("X-Forwarded-For"); xff != "" {
		// leftmost is the original client
		if i := indexByte(xff, ','); i >= 0 {
			return trimSpace(xff[:i])
		}
		return trimSpace(xff)
	}
	return c.ClientIP()
}

// tiny local helpers to avoid pulling strings for two calls on a hot path
func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}
func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && (s[start] == ' ' || s[start] == '\t') {
		start++
	}
	for end > start && (s[end-1] == ' ' || s[end-1] == '\t') {
		end--
	}
	return s[start:end]
}
