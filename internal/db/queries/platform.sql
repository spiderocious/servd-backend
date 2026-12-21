-- Platform queries: outbox, idempotency keys, runtime config store.

-- name: EnqueueOutbox :one
INSERT INTO outbox_events (kind, business_id, branch_id, payload, trace_id)
VALUES (sqlc.arg(kind), sqlc.narg(business_id), sqlc.narg(branch_id), sqlc.arg(payload)::jsonb, sqlc.arg(trace_id))
RETURNING *;

-- name: FetchPendingOutbox :many
SELECT * FROM outbox_events
WHERE published_at IS NULL AND next_attempt_at <= now()
ORDER BY created_at ASC
LIMIT $1;

-- name: MarkOutboxPublished :exec
UPDATE outbox_events SET published_at = now() WHERE id = $1;

-- name: MarkOutboxFailed :exec
-- Exponential backoff: 1s, 2s, 4s … capped at 60s (attempts is the pre-increment value here).
UPDATE outbox_events
SET attempts = attempts + 1,
    last_error = $2,
    next_attempt_at = now() + make_interval(secs => LEAST(60::float8, power(2, attempts)))
WHERE id = $1;

-- name: GetIdempotency :one
SELECT * FROM idempotency_keys WHERE scope = $1 AND idem_key = $2;

-- name: SaveIdempotency :one
INSERT INTO idempotency_keys (idem_key, scope, request_hash, response_code, response_status, response_body)
VALUES (sqlc.arg(idem_key), sqlc.arg(scope), sqlc.arg(request_hash), sqlc.narg(response_code), sqlc.narg(response_status), sqlc.narg(response_body)::jsonb)
ON CONFLICT (scope, idem_key) DO NOTHING
RETURNING *;

-- name: GetConfigEntry :one
SELECT * FROM config_entries WHERE scope = $1 AND scope_id IS NOT DISTINCT FROM $2 AND key = $3;

-- name: ListConfigByKey :many
SELECT * FROM config_entries WHERE key = $1 ORDER BY scope;

-- name: UpsertConfigEntry :one
INSERT INTO config_entries (scope, scope_id, key, value, updated_by)
VALUES (sqlc.arg(scope), sqlc.narg(scope_id), sqlc.arg(key), sqlc.arg(value)::jsonb, sqlc.narg(updated_by))
ON CONFLICT (scope, scope_id, key) DO UPDATE SET value = EXCLUDED.value, updated_by = EXCLUDED.updated_by, updated_at = now()
RETURNING *;

-- name: GetGlobalConfig :one
SELECT * FROM config_entries WHERE scope = 'global' AND scope_id IS NULL AND key = $1;
