package providers

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"servd/backend/internal/platform/logging"
)

// payHTTP is a small shared HTTP client for the real payment providers (Payshiga, Paystack). It is
// deliberately thin: JSON in/out, a per-call timeout, one retry on a network error or 5xx (payment
// APIs are flaky and the money paths are idempotent on our reference, so a safe retry is fine), and
// it never logs a request/response body (they carry amounts + refs, and could carry PII). Each
// provider wraps it and maps vendor shapes/errors to our types — no vendor quirk leaks past this.
type payHTTP struct {
	base   string
	client *http.Client
	// auth applies the provider's auth to each request (api-key header vs Bearer). Set by the client.
	auth func(*http.Request)
	log  *slog.Logger
	name string
}

func newPayHTTP(name, base string, auth func(*http.Request), log *slog.Logger) *payHTTP {
	return &payHTTP{
		name:   name,
		base:   base,
		auth:   auth,
		log:    log,
		client: &http.Client{Timeout: 20 * time.Second},
	}
}

// do sends method+path with an optional JSON body and decodes a JSON response into out (may be nil).
// It returns a typed error carrying the HTTP status for the caller to map; the body is read but not
// returned verbatim to callers (and never logged) — callers map on status + our own parse of out.
func (h *payHTTP) do(ctx context.Context, method, path string, body any, out any) error {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(300 * time.Millisecond):
			}
		}
		status, raw, err := h.once(ctx, method, path, body)
		if err != nil {
			lastErr = err
			continue // network error — retry once
		}
		if status >= 500 {
			lastErr = fmt.Errorf("%s: upstream %d", h.name, status)
			continue // server error — retry once
		}
		if status >= 400 {
			// client error — do not retry; surface as a provider error. We extract ONLY the provider's
			// machine error code (a short enum like "EMAIL_NOT_DELIVERABLE"), never the free-text message
			// or any other body field (those can carry amounts/PII, which this client never surfaces or
			// logs). The code lets a caller map a specific, actionable 4xx (e.g. a bad email) to a clean
			// validation error instead of a generic provider-down.
			return &providerHTTPError{Provider: h.name, Status: status, Code: parseProviderErrorCode(raw)}
		}
		if out != nil && len(raw) > 0 {
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("%s: decode response: %w", h.name, err)
			}
		}
		return nil
	}
	logging.FromContext(ctx, h.log).Warn("payment provider call failed", "provider", h.name, "path", path, "err", lastErr.Error())
	return lastErr
}

func (h *payHTTP) once(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, rdr)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if h.auth != nil {
		h.auth(req)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	return resp.StatusCode, raw, nil
}

// providerHTTPError is a 4xx from a provider — carries the status (and, when present, the provider's
// short machine error code) for the caller to map to an SV-… code. It deliberately does NOT expose the
// response body or the provider's free-text message.
type providerHTTPError struct {
	Provider string
	Status   int
	Code     string // the provider's machine error code (enum), "" when none parseable
}

func (e *providerHTTPError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s: provider returned %d (%s)", e.Provider, e.Status, e.Code)
	}
	return fmt.Sprintf("%s: provider returned %d", e.Provider, e.Status)
}

// NewProviderErrorForTest builds a providerHTTPError carrying a status + machine code, so other
// packages' tests can exercise their ProviderErrorCode-based mapping without a live provider or the
// unexported concrete type.
func NewProviderErrorForTest(provider string, status int, code string) error {
	return &providerHTTPError{Provider: provider, Status: status, Code: code}
}

// ProviderErrorCode returns the provider's machine error code from an error if it is a
// providerHTTPError (e.g. "EMAIL_NOT_DELIVERABLE"), else "". A caller uses it to map a specific,
// actionable 4xx to a clean validation code.
// IsProviderClientError reports whether err is a 4xx the provider answered (a refusal), as opposed to a
// network failure, timeout or 5xx (an outage worth retrying).
func IsProviderClientError(err error) bool {
	var pe *providerHTTPError
	return errors.As(err, &pe) && pe.Status >= 400 && pe.Status < 500
}

func ProviderErrorCode(err error) string {
	var pe *providerHTTPError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

// parseProviderErrorCode pulls ONLY a short machine code out of a 4xx JSON body. It reads the common
// enum fields (error_code / code / type) and ignores everything else — never the message or other
// data. A non-JSON or code-less body yields "". Bounded so a hostile body can't become an oversized
// error string.
func parseProviderErrorCode(raw []byte) string {
	var b struct {
		ErrorCode string `json:"error_code"`
		Code      string `json:"code"`
		Type      string `json:"type"`
	}
	if json.Unmarshal(raw, &b) != nil {
		return ""
	}
	code := b.ErrorCode
	if code == "" {
		code = b.Code
	}
	if code == "" {
		code = b.Type
	}
	if len(code) > 64 { // an enum is short; guard against a field that isn't really a code
		return ""
	}
	return code
}

// isNotFoundAccountErr reports whether err is the provider answering "no such account / bad bank+number"
// (a 400/404/422 client error) rather than being unreachable. A name-enquiry maps that to "not
// resolved" so the owner sees "couldn't verify that account", not a 502 "provider down".
func isNotFoundAccountErr(err error) bool {
	var he *providerHTTPError
	if !errors.As(err, &he) {
		return false
	}
	return he.Status == 400 || he.Status == 404 || he.Status == 422
}

// verifyHMACSHA512 checks that sigHex is the hex HMAC-SHA512 of raw keyed with secret, in constant
// time. Both Payshiga (x-shiga-signature) and Paystack (x-paystack-signature) use this exact scheme
// over the RAW request body — one util, different header + key per provider. An empty secret or
// signature fails closed (we never treat an unverifiable webhook as verified).
func verifyHMACSHA512(secret string, raw []byte, sigHex string) bool {
	if secret == "" || sigHex == "" {
		return false
	}
	mac := hmac.New(sha512.New, []byte(secret))
	mac.Write(raw)
	expected := mac.Sum(nil)
	got, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	return hmac.Equal(expected, got)
}

// headerLookup pulls a header case-insensitively from the map the webhook controller builds (it
// copies each header with its original casing). Providers' docs disagree on casing, so we scan.
func headerLookup(headers map[string]string, name string) string {
	for k, v := range headers {
		if equalFold(k, name) {
			return v
		}
	}
	return ""
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
