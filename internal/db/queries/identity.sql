-- Identity queries: users, roles, credentials, sessions, devices, table tokens.

-- name: CreateRole :one
INSERT INTO roles (business_id, name, kind, permissions, branch_only, description)
VALUES ($1, $2, $3, $4, $5, sqlc.narg(description))
RETURNING *;

-- name: GetRole :one
SELECT * FROM roles WHERE id = $1 AND business_id = $2;

-- name: ListRoles :many
SELECT * FROM roles WHERE business_id = $1 ORDER BY kind, name;

-- name: UpdateRolePermissions :one
UPDATE roles SET permissions = $3 WHERE id = $1 AND business_id = $2 RETURNING *;

-- name: UpdateRole :one
-- Full role update (FLAG-20): permissions AND name/branch_only. name is only applied when non-empty
-- (NULLIF), so a caller that sends just permissions doesn't blank the name. The owner role is guarded
-- in the service, not here.
UPDATE roles
SET permissions = sqlc.arg(permissions),
    name = COALESCE(NULLIF(sqlc.arg(name)::text, ''), name),
    branch_only = sqlc.arg(branch_only),
    description = sqlc.narg(description)
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: DeleteRole :exec
DELETE FROM roles WHERE id = $1 AND business_id = $2 AND kind = 'custom';

-- name: CountCustomRoles :one
SELECT count(*) FROM roles WHERE business_id = $1 AND kind = 'custom';

-- name: CreateUser :one
INSERT INTO users (business_id, name, email, phone, role_id, home_branch_id)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: UpdateStaff :one
-- Partial staff update (GAP 12): name/phone/role_id/home_branch_id, each applied only when a value
-- is supplied so a caller that sends just one field doesn't blank the rest. name uses NULLIF (blank
-- ⇒ unchanged); phone/role_id/home_branch_id use COALESCE on a nullable arg (NULL ⇒ unchanged). The
-- owner guard and "role belongs to this business / isn't the owner role" checks live in the service.
-- Email is intentionally not updatable here (identity is keyed on it; changing it is a separate flow).
UPDATE users
SET name           = COALESCE(NULLIF(sqlc.arg(name)::text, ''), name),
    phone          = COALESCE(sqlc.narg(phone), phone),
    role_id        = COALESCE(sqlc.narg(role_id), role_id),
    home_branch_id = COALESCE(sqlc.narg(home_branch_id), home_branch_id),
    status         = COALESCE(sqlc.narg(status), status),
    updated_at     = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: DeleteStaff :execrows
-- Hard-delete a staff user, tenant-scoped. Returns the affected-row count so the service can tell a
-- real delete (1) from "no such user in this business" (0) → 404. The owner guard lives in the
-- service (the owner is never a deletable staff row). Credentials/sessions cascade (FK ON DELETE).
DELETE FROM users WHERE id = $1 AND business_id = $2;

-- name: GetUser :one
SELECT * FROM users WHERE id = $1 AND business_id = $2;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE business_id = $1 AND lower(email) = lower($2) AND email IS NOT NULL;

-- name: FindUserByEmailAnyBusiness :one
SELECT * FROM users WHERE lower(email) = lower($1) AND email IS NOT NULL LIMIT 1;

-- name: ListUsers :many
SELECT * FROM users WHERE business_id = $1 ORDER BY created_at DESC;

-- name: DisableUser :exec
UPDATE users SET status = 'disabled', updated_at = now() WHERE id = $1 AND business_id = $2;

-- name: UpsertCredentials :one
INSERT INTO credentials (user_id, password_hash, totp_secret, backup_codes, pin_hash)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id) DO UPDATE SET
    password_hash = COALESCE(EXCLUDED.password_hash, credentials.password_hash),
    totp_secret   = COALESCE(EXCLUDED.totp_secret,   credentials.totp_secret),
    backup_codes  = EXCLUDED.backup_codes,
    pin_hash      = COALESCE(EXCLUDED.pin_hash,       credentials.pin_hash),
    updated_at    = now()
RETURNING *;

-- name: GetCredentials :one
SELECT * FROM credentials WHERE user_id = $1;

-- name: SetPinHash :exec
UPDATE credentials SET pin_hash = $2, pin_fails = 0, pin_locked = false, updated_at = now() WHERE user_id = $1;

-- name: BumpPinFail :one
UPDATE credentials
SET pin_fails = pin_fails + 1,
    pin_locked = (pin_fails + 1 >= 3),
    updated_at = now()
WHERE user_id = $1
RETURNING pin_fails, pin_locked;

-- name: UnlockPin :exec
UPDATE credentials SET pin_fails = 0, pin_locked = false, updated_at = now() WHERE user_id = $1;

-- name: CreateSession :one
INSERT INTO sessions (user_id, business_id, device_label, refresh_hash, expires_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: GetSessionByRefresh :one
SELECT * FROM sessions WHERE refresh_hash = $1 AND revoked_at IS NULL;

-- name: RotateSession :one
UPDATE sessions SET refresh_hash = $2, last_used_at = now(), expires_at = $3
WHERE id = $1 AND revoked_at IS NULL
RETURNING *;

-- name: ListSessions :many
SELECT * FROM sessions WHERE user_id = $1 AND revoked_at IS NULL ORDER BY last_used_at DESC;

-- name: RevokeSession :exec
UPDATE sessions SET revoked_at = now() WHERE id = $1 AND user_id = $2;

-- name: RevokeOtherSessions :exec
UPDATE sessions SET revoked_at = now() WHERE user_id = $1 AND id <> $2 AND revoked_at IS NULL;

-- name: RevokeBusinessSessions :exec
-- Revoke EVERY live session for a business (BUG-08): on admin suspend, this stops the suspended
-- tenant renewing access via refresh for the next 30 days. Access tokens already minted still
-- validate until they expire (≤15m, no revocation in v1) — the money-route suspension gate covers
-- that window.
UPDATE sessions SET revoked_at = now() WHERE business_id = $1 AND revoked_at IS NULL;

-- name: CreateDevice :one
INSERT INTO devices (business_id, branch_id, kind, label)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ListDevices :many
SELECT * FROM devices WHERE branch_id = $1 ORDER BY kind, label;

-- name: GetDevice :one
SELECT * FROM devices WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: SetDeviceLocked :exec
UPDATE devices SET locked = $2, last_seen_at = now() WHERE id = $1;

-- name: CreateTableToken :one
INSERT INTO table_tokens (token, table_id, branch_id, business_id)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: ResolveTableToken :one
SELECT * FROM table_tokens WHERE token = $1 AND active = true;

-- name: DeactivateTableToken :exec
UPDATE table_tokens SET active = false WHERE token = $1;
