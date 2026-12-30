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

// Truncate wipes all domain data but keeps the schema + reseeds the reference data migrations own.
// Fast reset between tests. Order-independent via CASCADE. Note: truncating `businesses` CASCADE
// also empties every table with an FK to it — which includes reference tables like `call_reasons`
// and `tax_rules` whose platform-default rows have a NULL business_id. So after the wipe we restore
// BOTH the provider config seed (migration 0001) AND the platform call-reason defaults (0003), so a
// test sees the same baseline a fresh migrate would produce.
func (h *Harness) Truncate(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	_, err := h.Pool.Exec(ctx, `
		TRUNCATE businesses, branches, areas, roles, users, credentials, sessions,
		         devices, table_tokens, table_scans, business_settings,
		         tables, menu_groups, menu_group_tables, categories, variation_sets, variations,
		         side_sets, sides, items, availability_states, tax_rules, call_reasons,
		         table_sessions, orders, order_lines, tickets, ticket_line_states,
		         calls, call_passes, shifts,
		         lines, journals, wallets, payments, payout_accounts, payouts,
		         subscriptions, invoices, admin_users,
		         outbox_events, idempotency_keys, config_entries
		RESTART IDENTITY CASCADE`)
	if err != nil {
		t.Fatalf("testinfra truncate: %v", err)
	}
	// Re-seed the provider selection the registry reads (mirrors migration 0001). ON CONFLICT DO
	// NOTHING keeps the reseed idempotent: when a whole-suite run shares servd_test, a global config
	// row another package's test left behind must not break the next package's reset (uq_config uses
	// NULLS NOT DISTINCT, so the NULL scope_id rows do collide).
	if _, err := h.Pool.Exec(ctx, `
		INSERT INTO config_entries (scope, scope_id, key, value) VALUES
		 ('global', NULL, 'provider.payment', '"mock"'::jsonb),
		 ('global', NULL, 'provider.otp',     '"mock"'::jsonb),
		 ('global', NULL, 'provider.email',   '"resend"'::jsonb),
		 ('global', NULL, 'provider.vision',  '"mock"'::jsonb)
		ON CONFLICT DO NOTHING`); err != nil {
		t.Fatalf("testinfra reseed config: %v", err)
	}
	// Re-seed the platform-default call reasons (mirrors migration 0003 §3j.i).
	if _, err := h.Pool.Exec(ctx, `
		INSERT INTO call_reasons (business_id, label, active, sort_order, is_system) VALUES
		 (NULL, 'Order more',     true, 1, true),
		 (NULL, 'Ask a question', true, 2, true),
		 (NULL, 'Extra plates',   true, 3, true),
		 (NULL, 'Something else', true, 4, true)`); err != nil {
		t.Fatalf("testinfra reseed call reasons: %v", err)
	}
	// Re-seed Servd's platform wallets (mirrors migration 000036). Truncating `wallets` wiped the
	// seeds, and the wallet posting engine reads them (fee_revenue/tax_held/subscription_revenue/
	// provider_clearing/payout_clearing/platform_funding/external). Account numbers match the migration
	// seeds exactly (asserted by wallet.TestSeedAccountNumbers_MatchMinter). ON CONFLICT keeps it safe
	// when a shared servd_test db already holds them.
	if _, err := h.Pool.Exec(ctx, `
		INSERT INTO wallets (owner_type, owner_id, kind, type, currency, servd_account_no, scheme) VALUES
		 ('platform', NULL, 'fee_revenue',          'income',    'NGN', '9000000019', '{}'::jsonb),
		 ('platform', NULL, 'tax_held',             'liability', 'NGN', '9000000027', '{}'::jsonb),
		 ('platform', NULL, 'subscription_revenue', 'income',    'NGN', '9000000035', '{}'::jsonb),
		 ('platform', NULL, 'provider_clearing',    'clearing',  'NGN', '9000000043', '{}'::jsonb),
		 ('platform', NULL, 'payout_clearing',      'clearing',  'NGN', '9000000050', '{}'::jsonb),
		 ('platform', NULL, 'platform_funding',     'income',    'NGN', '9000000068', '{"allow_negative":true}'::jsonb),
		 ('platform', NULL, 'external',             'external',   'NGN', '9000000076', '{"allow_negative":true}'::jsonb)
		ON CONFLICT DO NOTHING`); err != nil {
		t.Fatalf("testinfra reseed platform wallets: %v", err)
	}
	// Flush the test Redis db so cache + rate-limit keys don't bleed between tests.
	_ = h.Redis.Raw().FlushDB(ctx).Err()
}
