// Package mongo is the thin Mongo connector (RFC §2f.iii). It CONNECTS to a database named by
// a URI — it never creates or drops one. The URI may be any form the official driver accepts:
// mongodb:// (standalone), mongodb+srv:// (Atlas / SRV), a replica set, with or without TLS.
// Collections and indexes used by a module are ensured by that module, additively and
// idempotently; nothing here is destructive.
package mongo

import (
	"context"
	"fmt"
	"time"

	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/mongo/readpref"
)

// Client wraps the driver client + the resolved database handle.
type Client struct {
	client *mongo.Client
	db     *mongo.Database
}

// Connect dials the given URI and verifies reachability with a ping. It honours whatever the
// URI specifies (SRV, replica set, TLS, auth) — no assumptions about topology. A failure to
// connect or ping is returned so the caller exits non-zero rather than serving brokenly.
func Connect(ctx context.Context, uri, dbName string, timeout time.Duration) (*Client, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	opts := options.Client().
		ApplyURI(uri). // parses any accepted URI form; sets TLS/SRV/replicaSet from it
		SetServerSelectionTimeout(timeout).
		SetAppName("servd-backend")

	client, err := mongo.Connect(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("mongo connect: %w", err)
	}
	// Verify we can actually reach it before declaring success (feeds a real /healthz).
	if err := client.Ping(ctx, readpref.Primary()); err != nil {
		_ = client.Disconnect(context.Background())
		return nil, fmt.Errorf("mongo ping: %w", err)
	}
	return &Client{client: client, db: client.Database(dbName)}, nil
}

// DB returns the database handle for repos to use.
func (c *Client) DB() *mongo.Database { return c.db }

// Collection returns a named collection handle.
func (c *Client) Collection(name string) *mongo.Collection { return c.db.Collection(name) }

// Ping checks liveness (used by /healthz). Read-only.
func (c *Client) Ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return c.client.Ping(ctx, readpref.Primary())
}

// Disconnect closes the client on shutdown.
func (c *Client) Disconnect(ctx context.Context) error {
	return c.client.Disconnect(ctx)
}
