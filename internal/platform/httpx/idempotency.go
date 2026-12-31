package httpx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"servd/backend/internal/platform/codes"

	"github.com/gin-gonic/gin"
	goredis "github.com/redis/go-redis/v9"
)

// Idempotency-Key handling (RFC §4g). Every money-moving POST should carry an `Idempotency-Key`
// header. The FIRST request runs normally and its response (status + body) is stored in Redis
// under (scope, key). A REPLAY with the same key + same body returns the stored response without
// re-running the handler. A replay with the same key but a DIFFERENT body is rejected as a
// mismatch (SV-REQ-ERR-0010) — the client reused a key for a different operation.
//
// Redis is the hot path (short TTL); the durable idempotency_keys table records money operations
// for audit/reconciliation (written by the money handlers themselves, not here).

// IdemMismatch — a replayed Idempotency-Key with a different request body.
var IdemMismatch = codes.New("SV-REQ-ERR-0010", "request.idempotency_mismatch", codes.SevBodyValidation, http.StatusUnprocessableEntity)

// IdemMissing — a money endpoint was called without the required Idempotency-Key header.
var IdemMissing = codes.New("SV-REQ-ERR-0011", "request.idempotency_missing", codes.SevBodyValidation, http.StatusBadRequest)

// IdemUnavailable — the idempotency store (Redis) is unreachable, so a money endpoint cannot guarantee a retry
// will not repeat the action. Such endpoints fail CLOSED (503) instead of running unprotected. QA 2026-12-31.
var IdemUnavailable = codes.New("SV-REQ-ERR-0012", "request.idempotency_unavailable", codes.SevUpstream, http.StatusServiceUnavailable)

type storedResponse struct {
	Status      int             `json:"status"`
	Body        json.RawMessage `json:"body"`
	RequestHash string          `json:"request_hash"`
}

type idemResponseWriter struct {
	gin.ResponseWriter
	buf *bytes.Buffer
}

func (w idemResponseWriter) Write(b []byte) (int, error) {
	w.buf.Write(b)
	return w.ResponseWriter.Write(b)
}

// Idempotency returns middleware enforcing idempotent replays for a named scope (e.g. the route).
// require=true rejects a missing key (use on money endpoints); require=false makes it optional.
func Idempotency(rdb *goredis.Client, ru *ResponseUtil, scope string, require bool, ttl time.Duration) gin.HandlerFunc {
	if ttl <= 0 {
		ttl = 24 * time.Hour
	}
	return func(c *gin.Context) {
		key := c.GetHeader("Idempotency-Key")
		if key == "" {
			if require {
				ru.FailCode(c, IdemMissing)
				c.Abort()
			} else {
				c.Next()
			}
			return
		}

		// read + restore the body so we can hash it and the handler can still read it
		raw, _ := io.ReadAll(c.Request.Body)
		_ = c.Request.Body.Close()
		c.Request.Body = io.NopCloser(bytes.NewReader(raw))
		reqHash := sha256hex(raw)

		redisKey := "idem:" + scope + ":" + key
		ctx := c.Request.Context()

		existing, gerr := rdb.Get(ctx, redisKey).Bytes()
		if gerr != nil && !errors.Is(gerr, goredis.Nil) && require {
			ru.FailCode(c, IdemUnavailable)
			c.Abort()
			return
		}
		if err := gerr; err == nil {
			var sr storedResponse
			if json.Unmarshal(existing, &sr) == nil {
				if sr.RequestHash != reqHash {
					ru.FailCode(c, IdemMismatch)
					c.Abort()
					return
				}
				// replay the stored response verbatim
				c.Data(sr.Status, "application/json; charset=utf-8", sr.Body)
				c.Abort()
				slog.Default().Debug("idempotent replay", "scope", scope) // was logging.FromContext(ctx, nil): nil logger => panic after the replay was already written
				return
			}
		}

		// first time: capture the response, then store it
		buf := &bytes.Buffer{}
		c.Writer = idemResponseWriter{ResponseWriter: c.Writer, buf: buf}
		c.Next()

		// only store successful-ish responses (not 5xx — let those be retried fresh)
		if c.Writer.Status() < 500 {
			sr := storedResponse{Status: c.Writer.Status(), Body: buf.Bytes(), RequestHash: reqHash}
			if b, err := json.Marshal(sr); err == nil {
				_ = rdb.Set(ctx, redisKey, b, ttl).Err()
			}
		}
	}
}

func sha256hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ensure context import stays used (Idempotency uses request ctx)
var _ = context.Background
