// Package configstore is the DB-backed runtime config + feature-flag store (RFC §4e). Values
// live in the config_entries table at three scopes resolved most-specific-first
// (global → business → branch), are cached in Redis, and are hot-reloaded: a write busts the
// cache key. Business code reads typed via Get[T]; it never does a stringly-typed lookup.
//
// This is distinct from package config (boot-time env). configstore is the thing admin changes
// at runtime without a deploy.
package configstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	db "servd/backend/internal/db/gen"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	goredis "github.com/redis/go-redis/v9"
)

// Scope identifies how specific a config value is.
type Scope string

const (
	ScopeGlobal   Scope = "global"
	ScopeBusiness Scope = "business"
	ScopeBranch   Scope = "branch"
)

// Store reads/writes config with a Redis cache in front of Postgres.
type Store struct {
	q     *db.Queries
	rdb   *goredis.Client
	ttl   time.Duration
	trace func(context.Context) string
}

// New builds a Store. cacheTTL bounds staleness even if a bust is missed (defence in depth).
func New(pool db.DBTX, rdb *goredis.Client, cacheTTL time.Duration) *Store {
	if cacheTTL <= 0 {
		cacheTTL = 60 * time.Second
	}
	return &Store{q: db.New(pool), rdb: rdb, ttl: cacheTTL}
}

// Get resolves a key's raw JSON value, most-specific-first: branch (if branchID set) → business
// (if businessID set) → global. Returns (raw, true) on a hit, (nil, false) if unset at every
// applicable scope. Reads are cached per resolved (scope,scopeID,key).
func (s *Store) Get(ctx context.Context, key string, businessID, branchID *uuid.UUID) (json.RawMessage, bool) {
	if branchID != nil {
		if v, ok := s.getOne(ctx, ScopeBranch, branchID, key); ok {
			return v, true
		}
	}
	if businessID != nil {
		if v, ok := s.getOne(ctx, ScopeBusiness, businessID, key); ok {
			return v, true
		}
	}
	if v, ok := s.getOne(ctx, ScopeGlobal, nil, key); ok {
		return v, true
	}
	return nil, false
}

// GetGlobal is the common case: a global-scope value (e.g. provider selection, 1g.ii).
func (s *Store) GetGlobal(ctx context.Context, key string) (json.RawMessage, bool) {
	return s.getOne(ctx, ScopeGlobal, nil, key)
}

// GetString resolves a key as a JSON string, with a default when unset or malformed.
func (s *Store) GetString(ctx context.Context, key, def string, businessID, branchID *uuid.UUID) string {
	raw, ok := s.Get(ctx, key, businessID, branchID)
	if !ok {
		return def
	}
	var out string
	if err := json.Unmarshal(raw, &out); err != nil {
		return def
	}
	return out
}

// Decode resolves a key and unmarshals it into dst. Returns false if unset.
func Decode[T any](ctx context.Context, s *Store, key string, businessID, branchID *uuid.UUID, dst *T) bool {
	raw, ok := s.Get(ctx, key, businessID, branchID)
	if !ok {
		return false
	}
	return json.Unmarshal(raw, dst) == nil
}

func (s *Store) getOne(ctx context.Context, scope Scope, scopeID *uuid.UUID, key string) (json.RawMessage, bool) {
	ck := s.cacheKey(scope, scopeID, key)
	// cache hit?
	if s.rdb != nil {
		if b, err := s.rdb.Get(ctx, ck).Bytes(); err == nil {
			if string(b) == tombstone {
				return nil, false
			}
			return json.RawMessage(b), true
		}
	}
	// miss → Postgres
	row, err := s.q.GetConfigEntry(ctx, db.GetConfigEntryParams{
		Scope:   string(scope),
		ScopeID: toPgUUID(scopeID),
		Key:     key,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			s.cacheSet(ctx, ck, []byte(tombstone))
			return nil, false
		}
		return nil, false // a DB blip: treat as unset for this read (callers have defaults)
	}
	s.cacheSet(ctx, ck, []byte(row.Value))
	return json.RawMessage(row.Value), true
}

// Set writes a value and busts its cache key (hot reload, RFC §4e.i).
func (s *Store) Set(ctx context.Context, scope Scope, scopeID *uuid.UUID, key string, value any, updatedBy *uuid.UUID) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("configstore: marshal value: %w", err)
	}
	_, err = s.q.UpsertConfigEntry(ctx, db.UpsertConfigEntryParams{
		Scope:     string(scope),
		ScopeID:   toPgUUID(scopeID),
		Key:       key,
		Value:     string(raw),
		UpdatedBy: toPgUUID(updatedBy),
	})
	if err != nil {
		return fmt.Errorf("configstore: upsert: %w", err)
	}
	s.bust(ctx, s.cacheKey(scope, scopeID, key))
	return nil
}

const tombstone = "\x00__unset__"

func (s *Store) cacheKey(scope Scope, scopeID *uuid.UUID, key string) string {
	id := "nil"
	if scopeID != nil {
		id = scopeID.String()
	}
	return fmt.Sprintf("cfg:%s:%s:%s", scope, id, key)
}

func (s *Store) cacheSet(ctx context.Context, k string, v []byte) {
	if s.rdb == nil {
		return
	}
	_ = s.rdb.Set(ctx, k, v, s.ttl).Err()
}

func (s *Store) bust(ctx context.Context, k string) {
	if s.rdb == nil {
		return
	}
	_ = s.rdb.Del(ctx, k).Err()
}

func toPgUUID(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{Valid: false}
	}
	return pgtype.UUID{Bytes: *id, Valid: true}
}
