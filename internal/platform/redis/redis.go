// Package redis is the thin Redis connector (RFC §2f.ii). Like the Mongo connector it only
// CONNECTS — it never flushes, never deletes keyspaces, and owns no destructive operation. The
// URL may be any form the client accepts: redis:// (plain) or rediss:// (TLS, for managed
// Redis / Upstash), with auth and db index in the URL. Redis here is ephemeral infrastructure
// (rate-limit counters) — never a source of truth.
package redis

import (
	"context"
	"fmt"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

// Client wraps the go-redis client.
type Client struct {
	rdb *goredis.Client
}

// Connect parses the URL (honouring TLS/auth/db from it), dials, and verifies with a ping so a
// dead Redis fails the boot rather than silently disabling rate limiting.
func Connect(ctx context.Context, url string, timeout time.Duration) (*Client, error) {
	opt, err := goredis.ParseURL(url)
	if err != nil {
		return nil, fmt.Errorf("redis parse url: %w", err)
	}
	opt.DialTimeout = timeout
	opt.ReadTimeout = timeout
	opt.WriteTimeout = timeout
	rdb := goredis.NewClient(opt)

	pingCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("redis ping: %w", err)
	}
	return &Client{rdb: rdb}, nil
}

// Raw exposes the underlying client for packages that need it (e.g. the limiter).
func (c *Client) Raw() *goredis.Client { return c.rdb }

// Ping checks liveness (used by /healthz). Read-only.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return c.rdb.Ping(ctx).Err()
}

// Close shuts the client down on exit.
func (c *Client) Close() error { return c.rdb.Close() }
