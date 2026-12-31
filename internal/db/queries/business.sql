-- Business + tenancy queries (identity/business modules). sqlc generates type-safe Go from these.

-- name: CreateBusiness :one
INSERT INTO businesses (name, slug, type, timezone, currency)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: CreateBusinessCopy :one
-- Add-a-branch copy-over (sprint 021 D6/R.4): a new business that copies profile fields from a SOURCE
-- business (type, cuisine, currency, timezone, logo) with a fresh name + slug. Staff, menu, tables,
-- orders, payout accounts and subscription are NEVER copied here.
INSERT INTO businesses (name, slug, type, cuisine, timezone, currency, logo_url)
SELECT sqlc.arg(name), sqlc.arg(slug), src.type, src.cuisine, src.timezone, src.currency, src.logo_url
FROM businesses src
WHERE src.id = sqlc.arg(source_id)
RETURNING *;

-- name: GetBusiness :one
SELECT * FROM businesses WHERE id = $1;

-- name: GetBusinessBySlug :one
SELECT * FROM businesses WHERE slug = $1;

-- name: GetBusinessStatus :one
-- Cheap status probe for the money-route suspension gate (BUG-08). Not on the general hot path —
-- only the low-RPS money/payout routes read it (optionally cached), so a suspended tenant can't
-- settle cash or withdraw within the ≤15m access-token window after suspension.
SELECT status FROM businesses WHERE id = $1;

-- name: SoftDeleteBusiness :execrows
-- Owner gap (c): soft-delete. Marks the business 'deleted' + records when/why; NO row purge. Only an
-- active or suspended business can be deleted (a second delete is a no-op → 0 rows affected, which
-- the service maps to already-deleted). The money-path suspension gate then locks it out (status !=
-- active); the service also revokes the tenant's sessions so it bites immediately.
UPDATE businesses
SET status = 'deleted', deleted_at = now(), deleted_reason = sqlc.narg(reason), updated_at = now()
WHERE id = $1 AND status <> 'deleted';

-- name: UpdateBusinessProfile :one
-- The Profile tab submits the whole object, so the optional business fields (#6) are set to the
-- value sent (NULL clears) rather than COALESCE'd — name/timezone remain required (arg, not narg).
UPDATE businesses
SET name = sqlc.arg(name), type = sqlc.narg(type), cuisine = sqlc.narg(cuisine),
    timezone = sqlc.arg(timezone),
    legal_name = sqlc.narg(legal_name), email = sqlc.narg(email), phone = sqlc.narg(phone),
    cac_number = sqlc.narg(cac_number), tax_id = sqlc.narg(tax_id), logo_url = sqlc.narg(logo_url),
    updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SuspendBusiness :exec
-- Admin console suspend (RFC §7d.i). Records who/why/when; businesses.status stays source of truth.
UPDATE businesses
SET status = 'suspended',
    suspended_reason = sqlc.narg(reason),
    suspended_at = now(),
    suspended_by = sqlc.narg(suspended_by),
    updated_at = now()
WHERE id = sqlc.arg(id);

-- name: ReactivateBusiness :exec
-- Admin console reactivate — clears the suspension metadata.
UPDATE businesses
SET status = 'active',
    suspended_reason = NULL,
    suspended_at = NULL,
    suspended_by = NULL,
    updated_at = now()
WHERE id = $1;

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

-- name: UpdateBranch :one
UPDATE branches
SET name = sqlc.arg(name), address = sqlc.narg(address), state = sqlc.narg(state), lga = sqlc.narg(lga), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: SetBranchStatus :exec
UPDATE branches SET status = sqlc.arg(status), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: CreateArea :one
INSERT INTO areas (business_id, branch_id, name, sort_order)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ListAreas :many
SELECT * FROM areas WHERE branch_id = $1 ORDER BY sort_order ASC, name ASC;

-- name: GetArea :one
SELECT * FROM areas WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: UpsertBusinessSettings :one
INSERT INTO business_settings (business_id, settings)
VALUES (sqlc.arg(business_id), sqlc.arg(settings)::jsonb)
ON CONFLICT (business_id) DO UPDATE SET settings = EXCLUDED.settings, updated_at = now()
RETURNING *;

-- name: GetBusinessSettings :one
SELECT * FROM business_settings WHERE business_id = $1;

-- #28 onboarding / setup-progress ---------------------------------------------------------------

-- name: GetOnboarding :one
SELECT * FROM onboarding WHERE business_id = $1;

-- name: DismissOnboarding :one
-- Upsert: mark the setup card dismissed (created lazily on first dismiss).
INSERT INTO onboarding (business_id, dismissed, dismissed_at)
VALUES (sqlc.arg(business_id), true, now())
ON CONFLICT (business_id) DO UPDATE SET dismissed = true, dismissed_at = now(), updated_at = now()
RETURNING *;

-- name: CountMenuGroups :one
SELECT count(*) FROM menu_groups WHERE business_id = $1;

-- name: CountTables :one
SELECT count(*) FROM tables WHERE business_id = $1;

-- name: CountStaff :one
-- Non-owner users only — the owner always exists, so "has staff" means at least one invited member.
SELECT count(*) FROM users u
LEFT JOIN roles r ON r.id = u.role_id
WHERE u.business_id = $1 AND (r.kind IS NULL OR r.kind <> 'owner');
