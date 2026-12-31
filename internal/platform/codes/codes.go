// Package codes is the one Servd code space (RFC §4a): every success/failure has a
// stable SV-<DOMAIN>-<KIND>-<NNNN> identity, a message key, and a coarse severity band —
// all DISTINCT from the HTTP status. Clients branch on the SV-… identity, never the status.
//
// This is the small-scale seed of the registry: a code is registered once at init; a
// duplicate identity panics on boot. Per-module codes live in that module's codes file and
// register themselves here.
package codes

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
)

// Severity is the coarse band for dashboards/alerting (RFC §4a.ii). It answers
// "should this page someone?", not "what happened".
type Severity string

const (
	SevBodyValidation       Severity = "body-validation"
	SevSuspiciousValidation Severity = "suspicious-validation"
	SevAuth                 Severity = "auth"
	SevForbidden            Severity = "forbidden"
	SevNotFound             Severity = "not-found"
	SevConflict             Severity = "conflict"
	SevBusinessRule         Severity = "business-rule"
	SevRateLimited          Severity = "rate-limited"
	SevUpstream             Severity = "upstream"
	SevServerFault          Severity = "server-fault"
	SevOK                   Severity = "ok" // success band
)

// Code is a registered Servd outcome. Identity is the contract clients branch on;
// MessageKey resolves human text from the message registry; Severity is the band;
// HTTPStatus is the SEPARATE coarse transport status (many codes share one status).
type Code struct {
	Identity   string   // e.g. "SV-LEAD-OK-0001"
	MessageKey string   // e.g. "lead.created"
	Severity   Severity // e.g. SevOK
	HTTPStatus int      // e.g. 201 — distinct from Identity
}

// OK reports whether this code is a success code.
func (c Code) OK() bool { return c.Severity == SevOK }

// ServerFaulting reports whether this code is a server-side fault (5xx band). A caller that relays
// a code from a deeper layer uses this to tell a client-facing business-rule rejection (relay the
// real code) apart from an internal failure (relay a generic 500), without hard-coding status.
func (c Code) ServerFaulting() bool { return c.Severity == SevServerFault || c.Severity == SevUpstream }

// Error carries a registered Code across a seam that is typed as a plain `error` — e.g. a domain
// service exposed to another module as `func(...) error`. The deeper layer wraps its failing Code
// with NewError; the caller recovers it with AsError and can relay the real code (so a business-rule
// rejection stays a 4xx) instead of flattening every failure to a generic 500. Implements error.
type Error struct {
	Code       Code
	Diagnostic string
}

func (e *Error) Error() string {
	if e.Diagnostic != "" {
		return e.Code.Identity + ": " + e.Diagnostic
	}
	return e.Code.Identity
}

// NewError wraps a Code (and optional diagnostic) as an error for a plain-error seam. Returns nil
// for a success code, so `return NewError(res.SuccessCode(), "")` on an OK path is a no-op error.
func NewError(c Code, diag string) error {
	if c.OK() {
		return nil
	}
	return &Error{Code: c, Diagnostic: diag}
}

// AsError recovers the Code carried by an error produced with NewError, anywhere in its wrap chain.
// ok is false for a nil error or one that carries no Code (a raw infra error), so the caller falls
// back to its own generic fault code.
func AsError(err error) (Code, bool) {
	var e *Error
	if err != nil && errors.As(err, &e) {
		return e.Code, true
	}
	return Code{}, false
}

var (
	mu       sync.RWMutex
	registry = map[string]Code{}
)

// New registers a code once. A duplicate identity panics at boot (RFC §4a.v).
func New(identity, messageKey string, sev Severity, httpStatus int) Code {
	mu.Lock()
	defer mu.Unlock()
	if _, dup := registry[identity]; dup {
		panic(fmt.Sprintf("codes: duplicate code identity registered: %s", identity))
	}
	c := Code{Identity: identity, MessageKey: messageKey, Severity: sev, HTTPStatus: httpStatus}
	registry[identity] = c
	return c
}

// Lookup returns a registered code by identity (feeds the future admin trace-a-code tool).
func Lookup(identity string) (Code, bool) {
	mu.RLock()
	defer mu.RUnlock()
	c, ok := registry[identity]
	return c, ok
}

// All returns a snapshot of the registry (for a reference table / admin dashboard).
func All() []Code {
	mu.RLock()
	defer mu.RUnlock()
	out := make([]Code, 0, len(registry))
	for _, c := range registry {
		out = append(out, c)
	}
	return out
}

// ---- Shared, cross-cutting codes owned by the platform (not any one module) ----

var (
	// ReqMalformed — malformed JSON / unparseable body is a client 400, never a 500 (RFC §4a-env, §12f.iii).
	ReqMalformed = New("SV-REQ-ERR-0001", "request.malformed", SevBodyValidation, http.StatusBadRequest)
	// ReqValidation — a well-formed body that fails field validation.
	// ReqTooLarge — a request body over the cap (QA, sprint 022: a 12 MB JSON body used to be accepted whole).
	ReqTooLarge = New("SV-REQ-ERR-0013", "request.too_large", SevBodyValidation, http.StatusRequestEntityTooLarge)
	// ReqUnstorable — the request carries a NUL character, which no text column can store (it used to be a 500).
	ReqUnstorable = New("SV-REQ-ERR-0014", "request.unstorable", SevBodyValidation, http.StatusUnprocessableEntity)
	ReqValidation = New("SV-REQ-ERR-0002", "request.validation", SevBodyValidation, http.StatusUnprocessableEntity)
	// NotFound — generic route/resource not found.
	NotFound = New("SV-REQ-ERR-0404", "request.not_found", SevNotFound, http.StatusNotFound)
	// RateLimited — too many requests from this caller within the window (RFC §12f.i).
	RateLimited = New("SV-REQ-ERR-0429", "request.rate_limited", SevRateLimited, http.StatusTooManyRequests)
	// ServerFault — an unexpected server-side failure (last resort).
	ServerFault = New("SV-REQ-ERR-0500", "request.server_fault", SevServerFault, http.StatusInternalServerError)
	// Unauthorized — no/invalid credentials on a protected route (401).
	Unauthorized = New("SV-AUTH-ERR-0001", "request.unauthorized", SevAuth, http.StatusUnauthorized)
	// Forbidden — authenticated but lacks the permission, OR cross-tenant access (403, never 404; RFC §5e.iv).
	Forbidden = New("SV-AUTHZ-ERR-0001", "request.forbidden", SevForbidden, http.StatusForbidden)
	// FeatureLocked — the action needs a plan feature the business doesn't have (RFC §5e.iii).
	FeatureLocked = New("SV-PLAN-ERR-0001", "request.feature_locked", SevForbidden, http.StatusForbidden)
	// BusinessSuspended — the tenant is suspended; money-moving + payout routes are blocked even for
	// a still-valid access token minted before suspension (BUG-08). 403 with a distinct code so the
	// UI can tell "suspended" apart from an ordinary permission denial.
	BusinessSuspended = New("SV-AUTHZ-ERR-0009", "request.business_suspended", SevForbidden, http.StatusForbidden)
	// OKGeneric — a generic success when a module has no more specific OK code.
	OKGeneric = New("SV-REQ-OK-0001", "request.ok", SevOK, http.StatusOK)
)
