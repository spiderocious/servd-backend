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
	"context"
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
