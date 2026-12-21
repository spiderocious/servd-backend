package httpx

import (
	"log/slog"
	"net/http"
	"time"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/logging"

	"github.com/gin-gonic/gin"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// The middleware chain is a trimmed version of the RFC's full chain (§2a):
//   requestID → logger → CORS → recovery → (future: auth → authz → flags → ratelimit → …)
// Auth/ratelimit/idempotency are deliberately absent in this slice: the lead endpoint is a
// public submission and there is no Redis yet. The order is kept deliberate so the rest slot
// in without reshuffling.

// RequestID assigns a trace_id (ULID-ish via Mongo ObjectID hex — no extra dep) and puts it
// on the context + response header so every log line and the envelope carry it (RFC §4d.i).
func RequestID() gin.HandlerFunc {
	return func(c *gin.Context) {
		tid := c.GetHeader("X-Request-Id")
		if tid == "" {
			tid = primitive.NewObjectID().Hex()
		}
		ctx := logging.WithTrace(c.Request.Context(), tid)
		c.Request = c.Request.WithContext(ctx)
		c.Header("X-Request-Id", tid)
		c.Next()
	}
}

// AccessLog emits one structured HTTP access line per request with the path TEMPLATE (not the
// raw path — avoids PII/cardinality, RFC §4d.ii) and the trace_id.
func AccessLog(base *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		tpl := c.FullPath() // the route template, e.g. /api/v1/leads
		if tpl == "" {
			tpl = "unmatched"
		}
		logging.FromContext(c.Request.Context(), base).Info("http",
			"method", c.Request.Method,
			"route", tpl,
			"status", c.Writer.Status(),
			"latency_ms", time.Since(start).Milliseconds(),
		)
	}
}

// CORS applies a runtime allow-list of origins with credentials. The list is config-driven
// (RFC §7f) — here from env; later from the config store so admin can add an origin live.
func CORS(allow []string) gin.HandlerFunc {
	allowed := map[string]bool{}
	for _, o := range allow {
		allowed[o] = true
	}
	return func(c *gin.Context) {
		origin := c.GetHeader("Origin")
		if origin != "" && allowed[origin] {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Vary", "Origin")
			c.Header("Access-Control-Allow-Credentials", "true")
			c.Header("Access-Control-Allow-Methods", "GET,POST,PUT,PATCH,DELETE,OPTIONS")
			// X-Servd-App is the cross-app handoff header (/auth/exchange, sprint 011/013): the target
			// app's slug the backend audience-binds the one-time code to. The browser will not send a
			// non-simple header on a cross-origin request unless the preflight advertises it, so the
			// exchange would fail CORS without this entry.
			c.Header("Access-Control-Allow-Headers", "Content-Type,Authorization,X-Request-Id,Idempotency-Key,X-Servd-App")
		}
		if c.Request.Method == http.MethodOptions {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}

// Recovery turns a panic into a clean SV-REQ-ERR-0500 envelope (never a leaked stack / blank 500).
func Recovery(ru *ResponseUtil, base *slog.Logger) gin.HandlerFunc {
	return func(c *gin.Context) {
		defer func() {
			if rec := recover(); rec != nil {
				logging.FromContext(c.Request.Context(), base).Error("panic recovered",
					"panic", rec, "route", c.FullPath())
				if !c.Writer.Written() {
					ru.FailCode(c, codes.ServerFault)
				}
				c.Abort()
			}
		}()
		c.Next()
	}
}
