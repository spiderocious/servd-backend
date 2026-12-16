//go:build integration

// Package testinfra spins up real datastore connections for integration + e2e tests (RFC §13k:
// real-DB tests for invariant seams). It is behind the `integration` build tag so plain
// `go test ./...` stays fast and DB-free; run DB tests with `go test -tags=integration ./...`.
//
// It reads TEST_DATABASE_URL / TEST_MONGO_URI / TEST_MONGO_DB / TEST_REDIS_URL (falling back to
// the dev URLs), brings the schema to head via the embedded migrations, and offers Truncate to
// reset state between tests. It NEVER points at production and NEVER drops the dev DB implicitly.
package testinfra

import (
	"context"
	"os"
	"testing"
	"time"

	"servd/backend/internal/platform/migrate"
	"servd/backend/internal/platform/mongo"
	"servd/backend/internal/platform/postgres"
	"servd/backend/internal/platform/redis"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Harness holds live clients for a test.
type Harness struct {
	PG      *postgres.Client
	Pool    *pgxpool.Pool
	Mongo   *mongo.Client
	Redis   *redis.Client
	DBURL   string
	MongoDB string
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// New connects to the test stores and migrates the DB to head. Skips the test if a store is
// unreachable (so CI without stores doesn't fail — it just skips the integration tier).
func New(t *testing.T) *Harness {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	dbURL := env("TEST_DATABASE_URL", "postgres://feranmi@localhost:5432/servd_test?sslmode=disable")
	mongoURI := env("TEST_MONGO_URI", "mongodb://localhost:27017")
	mongoDB := env("TEST_MONGO_DB", "servd_test")
	redisURL := env("TEST_REDIS_URL", "redis://localhost:6379/1")

	if err := migrate.Up(dbURL); err != nil {
		t.Skipf("testinfra: cannot migrate test DB (%v) — set TEST_DATABASE_URL to a reachable Postgres", err)
	}

	pg, err := postgres.Connect(ctx, postgres.Config{URL: dbURL, Timeout: 10 * time.Second, MaxConns: 5, MinConns: 1})
	if err != nil {
		t.Skipf("testinfra: postgres unreachable: %v", err)
	}
	mc, err := mongo.Connect(ctx, mongoURI, mongoDB, 10*time.Second)
	if err != nil {
		pg.Close()
		t.Skipf("testinfra: mongo unreachable: %v", err)
	}
	rc, err := redis.Connect(ctx, redisURL, 5*time.Second)
	if err != nil {
		pg.Close()
		t.Skipf("testinfra: redis unreachable: %v", err)
	}

	h := &Harness{PG: pg, Pool: pg.Pool(), Mongo: mc, Redis: rc, DBURL: dbURL, MongoDB: mongoDB}
	t.Cleanup(func() {
		h.Truncate(t)
		pg.Close()
		_ = mc.Disconnect(context.Background())
		_ = rc.Close()
	})
	h.Truncate(t) // start clean
	return h
}

// Truncate wipes all domain data but keeps the schema + the global config seed. Fast reset
// between tests. Order-independent via CASCADE. Re-seeds the provider rows the registry needs.
func (h *Harness) Truncate(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	_, err := h.Pool.Exec(ctx, `
		TRUNCATE businesses, branches, areas, roles, users, credentials, sessions,
		         devices, table_tokens, business_settings,
		         outbox_events, idempotency_keys, config_entries
		RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("testinfra truncate: %v", err)
	}
	// Re-seed the provider selection the registry reads (mirrors migration 0001).
	_, err = h.Pool.Exec(ctx, `
		INSERT INTO config_entries (scope, scope_id, key, value) VALUES
		 ('global', NULL, 'provider.payment', '"mock"'::jsonb),
		 ('global', NULL, 'provider.otp',     '"mock"'::jsonb),
		 ('global', NULL, 'provider.email',   '"resend"'::jsonb),
		 ('global', NULL, 'provider.vision',  '"mock"'::jsonb)`)
	if err != nil {
		t.Fatalf("testinfra reseed: %v", err)
	}
	// Flush the test Redis db so cache + rate-limit keys don't bleed between tests.
	_ = h.Redis.Raw().FlushDB(ctx).Err()
}
