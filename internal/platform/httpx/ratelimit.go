package httpx

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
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
	// TrustedProxyCount is how many trusted reverse-proxy hops sit in front of the app. The client
	// IP is taken from X-Forwarded-For counting this many entries from the RIGHT; a client-prepended
	// XFF cannot move it (F-SEC-RL). 0 = trust no header, use the socket peer.
	TrustedProxyCount int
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
	return rl.MiddlewareKeyedBy(nil)
}

// MiddlewareKeyedBy limits using a caller-supplied key suffix, so a limiter can scope its window to
// more than the IP — e.g. an authenticated upload endpoint throttles per user+IP, not just IP, so one
// tenant behind a shared NAT can't exhaust another's budget (and a single user can't mint unbounded
// write URLs by hopping IPs). keyFn returns the variable part of the key (already-safe segment, no
// colons needed); the client IP is always folded in, and keyFn's result is appended. A nil keyFn, or
// one returning "", falls back to IP-only — identical to Middleware(). Same fail-open + 429 behaviour.
func (rl *RateLimiter) MiddlewareKeyedBy(keyFn func(c *gin.Context) string) gin.HandlerFunc {
	return func(c *gin.Context) {
		ip := clientIP(c, rl.cfg.TrustedProxyCount)
		key := rl.cfg.Prefix + ":" + ip
		if keyFn != nil {
			if extra := keyFn(c); extra != "" {
				key += ":" + extra
			}
		}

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

// clientIP resolves the caller IP for rate limiting, counting trustedProxies hops from the RIGHT of
// X-Forwarded-For (F-SEC-RL). X-Forwarded-For is appended left→right as a request crosses proxies,
// so the RIGHTMOST entries are the ones written by infrastructure we control; the entry just to the
// left of our trusted hops is the real client. A client can only PREPEND entries on the left, which
// this ignores — so spoofing the header no longer rotates the per-IP window key.
//
//	trustedProxies = 0 → trust no header, use the socket peer (direct bind / local dev).
//	trustedProxies = n → client = XFF entry at index len-1-n; if the client sent fewer entries than
//	                     that (a short/absent header), fall back to the socket peer.
// ClientIP exposes the same spoof-resistant client-IP resolution the rate limiter uses (XFF counted
// from the right by trustedProxies hops), for other call sites that need the real caller IP — e.g.
// capturing the IP a login session was created from. Same rules as clientIP.
func ClientIP(c *gin.Context, trustedProxies int) string { return clientIP(c, trustedProxies) }

func clientIP(c *gin.Context, trustedProxies int) string {
	if trustedProxies <= 0 {
		return c.RemoteIP()
	}
	xff := c.GetHeader("X-Forwarded-For")
	if xff == "" {
		return c.RemoteIP()
	}
	parts := strings.Split(xff, ",")
	idx := len(parts) - 1 - trustedProxies
	if idx < 0 {
		// Fewer hops than expected — the chain is shorter than configured (misconfig or a request
		// that didn't traverse all proxies). Use the socket peer rather than a client-controlled
		// leftmost value, so the limit can't be bypassed by sending a short header.
		return c.RemoteIP()
	}
	if ip := strings.TrimSpace(parts[idx]); ip != "" {
		return ip
	}
	return c.RemoteIP()
}
