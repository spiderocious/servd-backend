package httpx

import (
	"log/slog"
	"net/http"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
)

// Envelope is the one wire shape for every response (RFC §4a-env). Success and failure share
// it; the client branches on Code (the SV-… identity), never the HTTP status.
type Envelope struct {
	OK       bool              `json:"ok"`
	Code     string            `json:"code"`               // SV-… identity
	Message  string            `json:"message"`            // resolved from the message registry
	Data     any               `json:"data,omitempty"`     // success payload
	Severity string            `json:"severity,omitempty"` // failure only
	Fields   map[string]string `json:"fields,omitempty"`   // validation failures only
	TraceID  string            `json:"trace_id"`
}

// ResponseUtil is the ONLY place controllers turn outcomes into HTTP bodies (RFC §4j).
// It enforces the envelope, stamps trace_id + SV-… code, and resolves the message key.
// Changing the wire shape is a one-file change.
type ResponseUtil struct {
	locale string
	log    *slog.Logger // optional; when set, failure Diagnostics are logged (never sent to clients)
}

func NewResponseUtil(locale string) *ResponseUtil {
	if locale == "" {
		locale = messages.DefaultLocale
	}
	return &ResponseUtil{locale: locale}
}

// WithLogger attaches a base logger so failures that carry an internal Diagnostic get logged with
// their trace_id and SV-code. The diagnostic is operator-only — it is NEVER put in the envelope.
func (ru *ResponseUtil) WithLogger(log *slog.Logger) *ResponseUtil {
	ru.log = log
	return ru
}

// OK renders a success envelope with the given success code and data.
func (ru *ResponseUtil) OK(c *gin.Context, code codes.Code, data any) {
	status := code.HTTPStatus
	if status == 0 {
		status = http.StatusOK
	}
	c.JSON(status, Envelope{
		OK:      true,
		Code:    code.Identity,
		Message: messages.Get(ru.locale, code.MessageKey),
		Data:    data,
		TraceID: logging.TraceFrom(c.Request.Context()),
	})
}

// Fail renders a failure envelope from a typed Failure.
func (ru *ResponseUtil) Fail(c *gin.Context, f Failure) {
	status := f.Code.HTTPStatus
	if status == 0 {
		status = http.StatusInternalServerError
	}
	// Log the internal diagnostic (operator-only) so a server-fault never vanishes silently. The
	// diagnostic is deliberately omitted from the envelope below — clients only ever see the code.
	if ru.log != nil && f.Diagnostic != "" {
		logging.FromContext(c.Request.Context(), ru.log).Error("request failed",
			"code", f.Code.Identity, "severity", string(f.Code.Severity), "diagnostic", f.Diagnostic)
	}
	c.JSON(status, Envelope{
		OK:       false,
		Code:     f.Code.Identity,
		Message:  messages.Get(ru.locale, f.Code.MessageKey),
		Severity: string(f.Code.Severity),
		Fields:   f.Fields,
		TraceID:  logging.TraceFrom(c.Request.Context()),
	})
}

// FailCode is a convenience for failing with a bare code (no field detail).
func (ru *ResponseUtil) FailCode(c *gin.Context, code codes.Code) {
	ru.Fail(c, NewFailure(code))
}

// Result renders a ServiceResult[T] directly: success → OK, failure → Fail.
func Result[T any](ru *ResponseUtil, c *gin.Context, r ServiceResult[T]) {
	if r.IsOk() {
		ru.OK(c, r.SuccessCode(), r.Value())
		return
	}
	ru.Fail(c, *r.Failure())
}

// Compile-time nudge that the generic lives with the util.
var _ = codes.OKGeneric
