-- Business + tenancy queries (identity/business modules). sqlc generates type-safe Go from these.

-- name: CreateBusiness :one
INSERT INTO businesses (name, slug, type, timezone, currency)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetBusiness :one
SELECT * FROM businesses WHERE id = $1;

-- name: GetBusinessBySlug :one
SELECT * FROM businesses WHERE slug = $1;

-- name: SuspendBusiness :exec
UPDATE businesses SET status = 'suspended', updated_at = now() WHERE id = $1;

-- name: ReactivateBusiness :exec
UPDATE businesses SET status = 'active', updated_at = now() WHERE id = $1;

-- name: CreateBranch :one
INSERT INTO branches (business_id, name, address, state, lga, is_default)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: GetBranch :one
SELECT * FROM branches WHERE id = $1 AND business_id = $2;

-- name: ListBranches :many
SELECT * FROM branches WHERE business_id = $1 ORDER BY is_default DESC, name ASC;

-- name: GetDefaultBranch :one
SELECT * FROM branches WHERE business_id = $1 AND is_default = true LIMIT 1;

-- name: CreateArea :one
INSERT INTO areas (business_id, branch_id, name, sort_order)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ListAreas :many
SELECT * FROM areas WHERE branch_id = $1 ORDER BY sort_order ASC, name ASC;

-- name: UpsertBusinessSettings :one
INSERT INTO business_settings (business_id, settings)
VALUES (sqlc.arg(business_id), sqlc.arg(settings)::jsonb)
ON CONFLICT (business_id) DO UPDATE SET settings = EXCLUDED.settings, updated_at = now()
RETURNING *;

-- name: GetBusinessSettings :one
SELECT * FROM business_settings WHERE business_id = $1;
