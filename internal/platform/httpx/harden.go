package httpx

import (
	"bytes"
	"io"
	"net/http"
	"net/url"
	"strings"

	"servd/backend/internal/platform/codes"

	"github.com/gin-gonic/gin"
)

// MaxBodyBytes is the default cap on a request body. Uploads go straight to object storage through presigned
// URLs, so API bodies are small; settings keep their own tighter cap.
const MaxBodyBytes = 2 << 20

// Harden is the first line of defence for every request (sprint 022 QA):
//   - a body over the cap is refused 413 instead of being read whole;
//   - a NUL character in the path, the query or a JSON body is refused 422 instead of reaching Postgres, which
//     cannot store it and used to answer 500;
//   - responses carry X-Content-Type-Options: nosniff, and anything answering a signed-in request is not cacheable.
func Harden(ru *ResponseUtil) gin.HandlerFunc {
	return func(c *gin.Context) {
		h := c.Writer.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if c.GetHeader("Authorization") != "" {
			h.Set("Cache-Control", "no-store")
		}
		if hasNUL(c.Request.URL.Path) || hasNUL(c.Request.URL.RawQuery) || hasNUL(c.Request.URL.RawPath) {
			ru.FailCode(c, codes.ReqUnstorable)
			c.Abort()
			return
		}
		if c.Request.Body != nil && c.Request.Body != http.NoBody && c.Request.ContentLength != 0 {
			if c.Request.ContentLength > MaxBodyBytes {
				ru.FailCode(c, codes.ReqTooLarge)
				c.Abort()
				return
			}
			limited := http.MaxBytesReader(c.Writer, c.Request.Body, MaxBodyBytes)
			b, err := io.ReadAll(limited)
			if err != nil {
				ru.FailCode(c, codes.ReqTooLarge)
				c.Abort()
				return
			}
			if bytes.IndexByte(b, 0) >= 0 || bytes.Contains(b, []byte(`\u0000`)) {
				ru.FailCode(c, codes.ReqUnstorable)
				c.Abort()
				return
			}
			c.Request.Body = io.NopCloser(bytes.NewReader(b))
		}
		c.Next()
	}
}

func hasNUL(s string) bool {
	if strings.IndexByte(s, 0) >= 0 || strings.Contains(strings.ToLower(s), "%00") {
		return true
	}
	if d, err := url.PathUnescape(s); err == nil && strings.IndexByte(d, 0) >= 0 {
		return true
	}
	return false
}
