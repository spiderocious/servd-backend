// Package postgres is the thin Postgres connector (RFC §2f.i). Like the Mongo and Redis
// connectors it only CONNECTS to a database named by DATABASE_URL — it never creates, drops, or
// migrates one. Schema is owned by golang-migrate (run pre-start); this package just hands repos
// a connection pool.
//
// The pool is kept PgBouncer-transaction-mode-safe: we do not rely on session-pinned server
// state, and we disable implicit prepared-statement caching so a transaction-mode pooler can be
// placed in front later without breaking. Plain pool for now (PgBouncer deferred).
package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Client wraps a pgx connection pool.
type Client struct {
	pool *pgxpool.Pool
}

// Config carries the pool knobs the connector needs.
type Config struct {
	URL      string
	Timeout  time.Duration
	MaxConns int32
	MinConns int32
}

// Connect parses the DSN, builds a pool sized by cfg, and verifies reachability with a ping. A
// failure is returned so the caller exits non-zero rather than serving brokenly. It honours
// whatever the DSN specifies (sslmode, host, auth).
func Connect(ctx context.Context, cfg Config) (*Client, error) {
	poolCfg, err := pgxpool.ParseConfig(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("postgres parse url: %w", err)
	}
	if cfg.MaxConns > 0 {
		poolCfg.MaxConns = cfg.MaxConns
	}
	if cfg.MinConns > 0 {
		poolCfg.MinConns = cfg.MinConns
	}
	poolCfg.MaxConnIdleTime = 5 * time.Minute
	poolCfg.MaxConnLifetime = 60 * time.Minute
	// PgBouncer-transaction-mode safety: the thing that breaks under a transaction-mode pooler is
	// pgx's SERVER-SIDE prepared-statement CACHE (the default QueryExecModeCacheStatement), because
	// a cached statement may land on a different backend than the one that prepared it. QueryExecModeExec
	// sends an unnamed prepared statement per call — binary params, full type handling (so jsonb/uuid
	// encode correctly), NO server-side cache — which is safe through a transaction-mode bouncer.
	// (Simple protocol would also be pooler-safe but can't binary-encode jsonb params, so we don't use it.)
	poolCfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec

	dialCtx, cancel := context.WithTimeout(ctx, cfg.Timeout)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(dialCtx, poolCfg)
	if err != nil {
		return nil, fmt.Errorf("postgres connect: %w", err)
	}
	if err := pool.Ping(dialCtx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgres ping: %w", err)
	}
	return &Client{pool: pool}, nil
}

// Pool exposes the underlying pool for repos (and sqlc-generated code) to use.
func (c *Client) Pool() *pgxpool.Pool { return c.pool }

// Ping checks liveness (used by /healthz). Read-only.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return c.pool.Ping(ctx)
}

// Close shuts the pool down on exit.
func (c *Client) Close() { c.pool.Close() }
