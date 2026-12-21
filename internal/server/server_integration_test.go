//go:build integration

// Server integration tests boot the WHOLE engine through the real composition root
// (server.New) against live datastores. This is the tier that catches cross-module wiring faults
// that no per-module test can see — above all gin/httprouter route conflicts, which panic at
// Register time only when every module is mounted on one engine (e.g. `/staff/orders/:id` from
// the order module vs a differently-named wildcard at the same position from another module).
// A plain `go test ./...` never calls server.New, so without this a boot-time panic ships to prod.
// Behind the `integration` tag.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"servd/backend/internal/platform/config"
	"servd/backend/internal/platform/testinfra"
)

func testConfig() config.Config {
	return config.Config{
		Env:             "development",
		ProcessRole:     "api",
		Port:            "8080",
		Locale:          "en-NG",
		AllowOrigins:    []string{"http://localhost:3000"},
		RateLimitMax:    100,
		RateLimitWindow: time.Minute,
		ReadTimeout:     15 * time.Second,
		WriteTimeout:    15 * time.Second,
		ShutdownTimeout: 10 * time.Second,
		MongoTimeout:    10 * time.Second,
		RedisTimeout:    5 * time.Second,
		PostgresTimeout: 10 * time.Second,
		PGMaxConns:      5,
		PGMinConns:      1,
		JWTSecret:       "test-secret",
		AccessTTL:       15 * time.Minute,
		RefreshTTL:      24 * time.Hour,
		Currency:        "NGN",
		GuestBaseURL:    "https://getservd.test",
		// deliberately no AdminBootstrapEmail — EnsureBootstrap must be a clean no-op when empty.
	}
}

// TestServerBoots proves the entire engine assembles without panicking — every module's routes
// mounted on one gin engine, every Init run, the admin bootstrap no-op path exercised. This is the
// test that catches a route-wildcard conflict before a deploy does.
func TestServerBoots(t *testing.T) {
	h := testinfra.New(t)
	log := slog.New(slog.NewTextHandler(discard{}, nil))

	srv, err := New(context.Background(), testConfig(), h.PG, h.Mongo, h.Redis, log)
	if err != nil {
		t.Fatalf("server.New failed to boot the full engine: %v", err)
	}
	if srv == nil || srv.Engine == nil {
		t.Fatal("server.New returned a nil engine")
	}

	// a real request through the assembled engine — proves routing works end to end.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	srv.Engine.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/healthz should answer 200 (ok) or 503 (degraded), got %d", rec.Code)
	}

	// an unknown route must resolve to the NoRoute handler (the envelope's not-found), not a panic.
	rec2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/this/does/not/exist", nil)
	srv.Engine.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("unknown route should be 404, got %d", rec2.Code)
	}
}

// TestBuildWorkerProviders proves the worker's provider registry assembles too (same path the
// worker process takes), so a wiring fault there is caught in CI, not at worker start.
func TestBuildWorkerProviders(t *testing.T) {
	h := testinfra.New(t)
	log := slog.New(slog.NewTextHandler(discard{}, nil))
	reg := BuildWorkerProviders(h.Pool, h.Redis.Raw(), testConfig(), log)
	if reg == nil {
		t.Fatal("BuildWorkerProviders returned nil")
	}
	// the default selections must resolve to a registered impl (mock/mock/resend/mock).
	if _, err := reg.Payment(context.Background()); err != nil {
		t.Fatalf("payment provider must resolve: %v", err)
	}
	if _, err := reg.OTP(context.Background()); err != nil {
		t.Fatalf("otp provider must resolve: %v", err)
	}
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

// envelope is the minimal shape of the API response envelope the auth-intent test asserts on.
type envelope struct {
	OK   bool   `json:"ok"`
	Code string `json:"code"`
	Data struct {
		Challenge string `json:"challenge"`
		Channel   string `json:"channel"`
		ExpiresIn int    `json:"expiresInSeconds"`
	} `json:"data"`
}

// postJSON drives one request through the fully-assembled engine and decodes the envelope.
func postJSON(t *testing.T, srv *Server, path, body string) (int, envelope) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	srv.Engine.ServeHTTP(rec, req)
	var env envelope
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	return rec.Code, env
}

// TestAuthIntentDispatch_HTTP drives the auth-method-negotiation flow through the REAL engine +
// datastores: /auth/login and /auth/signup with just {email} must INITIATE (return the challenge
// descriptor, SV-AUTH-OK-0011), and a login-initiate for an unknown vs known email must be
// byte-identical at the wire (no enumeration). This is the end-to-end proof the dispatch and the
// response contract hold once every module is mounted and the config/provider wiring is live.
func TestAuthIntentDispatch_HTTP(t *testing.T) {
	h := testinfra.New(t)
	log := slog.New(slog.NewTextHandler(discard{}, nil))
	srv, err := New(context.Background(), testConfig(), h.PG, h.Mongo, h.Redis, log)
	if err != nil {
		t.Fatalf("boot: %v", err)
	}

	// 1) login-initiate for an unknown account → challenge issued, 200, no enumeration signal.
	code, env := postJSON(t, srv, "/api/v1/auth/login", `{"email":"ghost@shop.test"}`)
	if code != http.StatusOK {
		t.Fatalf("login initiate (unknown) status = %d, want 200", code)
	}
	if !env.OK || env.Code != "SV-AUTH-OK-0011" {
		t.Fatalf("login initiate should be SV-AUTH-OK-0011, got ok=%v code=%s", env.OK, env.Code)
	}
	if env.Data.Challenge != "otp" || env.Data.Channel != "email" || env.Data.ExpiresIn <= 0 {
		t.Fatalf("challenge descriptor wrong: %+v", env.Data)
	}

	// 2) signup-initiate → same challenge descriptor + code.
	code2, env2 := postJSON(t, srv, "/api/v1/auth/signup", `{"email":"brandnew@shop.test"}`)
	if code2 != http.StatusOK || env2.Code != "SV-AUTH-OK-0011" {
		t.Fatalf("signup initiate: status=%d code=%s", code2, env2.Code)
	}
	if env2.Data.Challenge != "otp" {
		t.Fatalf("signup challenge wrong: %+v", env2.Data)
	}

	// 3) no-enumeration at the wire: a DIFFERENT unknown email returns the identical envelope shape.
	//    (We can't easily seed a known account here without an OTP round-trip, so we assert the two
	//    unknown responses are identical to each other and to the documented shape — the service-level
	//    known-vs-unknown identity is covered by TestLoginInitiate_NoEnumeration in the identity pkg.)
	_, envB := postJSON(t, srv, "/api/v1/auth/login", `{"email":"another-ghost@shop.test"}`)
	if envB.Code != env.Code || envB.Data != env.Data {
		t.Fatalf("two unknown login-initiates must be identical: %+v vs %+v", env, envB)
	}

	// 4) a validation error still comes back as the envelope, not a panic (bad email).
	codeBad, envBad := postJSON(t, srv, "/api/v1/auth/login", `{"email":"not-an-email"}`)
	if codeBad != http.StatusUnprocessableEntity || envBad.Code != "SV-AUTH-ERR-0109" {
		t.Fatalf("bad email should be 422 SV-AUTH-ERR-0109, got status=%d code=%s", codeBad, envBad.Code)
	}
}
