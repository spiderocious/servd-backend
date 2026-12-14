// Package httpx holds the HTTP boundary primitives shared by every module (RFC §2d, §4a, §4j):
// the ServiceResult a service returns (a typed success value OR a typed domain failure, never a
// thrown/panicked domain error), the wire envelope, and ResponseUtil — the ONE place HTTP
// bodies are shaped. Services never import gin; controllers translate a ServiceResult here.
package httpx

import "servd/backend/internal/platform/codes"

// Failure is a typed domain failure carried by a ServiceResult. It names the SV-… code and
// may carry per-field validation detail. It is NOT an error you panic — it is a value a
// service returns so the controller can render it at the HTTP boundary.
type Failure struct {
	Code   codes.Code
	Fields map[string]string // optional: validation detail (field -> reason)
	// Diagnostic is an internal hint (which check rejected) — logged, NEVER part of the client contract.
	Diagnostic string
}

func (f Failure) Error() string { return f.Code.Identity }

// NewFailure builds a Failure from a registered code.
func NewFailure(c codes.Code) Failure { return Failure{Code: c} }

// WithFields attaches validation detail.
func (f Failure) WithFields(fields map[string]string) Failure {
	f.Fields = fields
	return f
}

// WithDiagnostic attaches an internal-only hint.
func (f Failure) WithDiagnostic(d string) Failure {
	f.Diagnostic = d
	return f
}

// ServiceResult[T] is the return of a service method: exactly one of a success value or a
// Failure (RFC glossary, §2d.i). Construct with Ok/Err; read with IsOk.
type ServiceResult[T any] struct {
	value   T
	failure *Failure
	code    codes.Code // the success code when ok
}

// Ok builds a success result carrying its value and an SV-…-OK-… code.
func Ok[T any](value T, successCode codes.Code) ServiceResult[T] {
	return ServiceResult[T]{value: value, code: successCode}
}

// Err builds a failure result.
func Err[T any](f Failure) ServiceResult[T] {
	return ServiceResult[T]{failure: &f}
}

// IsOk reports success.
func (r ServiceResult[T]) IsOk() bool { return r.failure == nil }

// Value returns the success value (zero value if this is a failure).
func (r ServiceResult[T]) Value() T { return r.value }

// SuccessCode returns the success code (valid only when IsOk).
func (r ServiceResult[T]) SuccessCode() codes.Code { return r.code }

// Failure returns the typed failure (nil when IsOk).
func (r ServiceResult[T]) Failure() *Failure { return r.failure }
