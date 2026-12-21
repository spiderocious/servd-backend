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
			// client error — do not retry; surface as a provider error (status in the message, no body).
			return &providerHTTPError{Provider: h.name, Status: status}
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

// providerHTTPError is a 4xx from a provider — carries the status for the caller to map to an
// SV-PAY-… code. It deliberately does not expose the response body.
type providerHTTPError struct {
	Provider string
	Status   int
}

func (e *providerHTTPError) Error() string {
	return fmt.Sprintf("%s: provider returned %d", e.Provider, e.Status)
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
