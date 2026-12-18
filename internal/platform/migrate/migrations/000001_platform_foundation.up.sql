-- 000001 — platform foundation (RFC §4): outbox, idempotency, runtime config.
-- These are owned by the platform, not any one domain module. Forward-only.

-- Enable the gen_random_uuid() function (pgcrypto ships with managed Postgres).
CREATE EXTENSION IF NOT EXISTS pgcrypto;

-- ---------------------------------------------------------------------------
-- Transactional outbox (RFC §4h.i): a state change and its side effect stay
-- consistent — the event row is written in the SAME tx as the change; the
-- worker delivers it. Delivery is at-least-once, so consumers dedupe on id.
-- ---------------------------------------------------------------------------
CREATE TABLE outbox_events (
    id             BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_id       UUID        NOT NULL DEFAULT gen_random_uuid(),
    kind           TEXT        NOT NULL,                 -- e.g. 'order.created'
    business_id    UUID,                                  -- scope (nullable for platform events)
    branch_id      UUID,
    payload        JSONB       NOT NULL DEFAULT '{}'::jsonb,
    trace_id       TEXT        NOT NULL DEFAULT '',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    published_at   TIMESTAMPTZ,                           -- NULL = pending
    attempts       INT         NOT NULL DEFAULT 0,
    last_error     TEXT
);
-- the worker scans for unpublished events oldest-first
CREATE INDEX idx_outbox_pending ON outbox_events (created_at) WHERE published_at IS NULL;
CREATE UNIQUE INDEX uq_outbox_event_id ON outbox_events (event_id);

-- ---------------------------------------------------------------------------
-- Idempotency keys (RFC §4g): every money-moving POST carries an
-- Idempotency-Key. A replay with the same request fingerprint returns the
-- stored response; a different body under the same key → mismatch.
-- (Redis holds the short-TTL hot path; this table is the durable record.)
-- ---------------------------------------------------------------------------
CREATE TABLE idempotency_keys (
    id               BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    idem_key         TEXT        NOT NULL,
    scope            TEXT        NOT NULL,               -- route/operation the key is valid within
    request_hash     TEXT        NOT NULL,               -- sha256 of the canonical request body
    response_code    TEXT,                               -- the SV-… code of the stored outcome
    response_status  INT,
    response_body    JSONB,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT uq_idem UNIQUE (scope, idem_key)
);

-- ---------------------------------------------------------------------------
-- Runtime config store (RFC §4e): DB-backed, three scopes resolved
-- most-specific-first (global → business → branch). Redis caches reads; a
-- write busts the cache. Values are JSONB; business code reads typed.
-- ---------------------------------------------------------------------------
CREATE TABLE config_entries (
    id           BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    scope        TEXT        NOT NULL CHECK (scope IN ('global','business','branch')),
    scope_id     UUID,                                   -- NULL for global
    key          TEXT        NOT NULL,
    value        JSONB       NOT NULL,
    updated_by   UUID,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- NULLS NOT DISTINCT (PG 15+): two global rows (scope_id = NULL) collide on (scope,key),
    -- so ON CONFLICT upserts correctly instead of inserting a duplicate global row.
    CONSTRAINT uq_config UNIQUE NULLS NOT DISTINCT (scope, scope_id, key)
);
CREATE INDEX idx_config_key ON config_entries (key);

-- Seed the one provider-selection row the registry reads (global scope, 1g.ii).
-- Payment/vision start on the mock so the platform boots + demos without those vendors; email and
-- OTP default to the real email sender (Resend) since login depends on a code actually arriving.
-- (On a fresh DB this is the starting state; existing DBs are promoted from the old "mock" OTP seed
-- by migration 000014.)
INSERT INTO config_entries (scope, scope_id, key, value) VALUES
    ('global', NULL, 'provider.payment', '"mock"'::jsonb),
    ('global', NULL, 'provider.otp',     '"email"'::jsonb),
    ('global', NULL, 'provider.email',   '"resend"'::jsonb),
    ('global', NULL, 'provider.vision',  '"mock"'::jsonb);
