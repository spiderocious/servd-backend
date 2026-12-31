-- Identity queries: users, roles, credentials, sessions, devices, table tokens.

-- name: CreateRole :one
INSERT INTO roles (business_id, name, kind, permissions, branch_only, description, apps)
VALUES ($1, $2, $3, $4, $5, sqlc.narg(description), sqlc.arg(apps)::text[])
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
    description = sqlc.narg(description),
    apps = sqlc.arg(apps)::text[]
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: DeleteRole :exec
DELETE FROM roles WHERE id = $1 AND business_id = $2 AND kind = 'custom';

-- name: CountCustomRoles :one
SELECT count(*) FROM roles WHERE business_id = $1 AND kind = 'custom';

-- === Identities (sprint 021): the global person — email + credentials — above memberships. ===

-- name: CreateIdentity :one
INSERT INTO identities (email, name, phone)
VALUES (lower(sqlc.arg(email)), sqlc.arg(name), sqlc.narg(phone))
RETURNING *;

-- name: GetIdentity :one
SELECT * FROM identities WHERE id = $1;

-- name: FindIdentityByEmail :one
-- The identity-level email lookup that replaces FindUserByEmailAnyBusiness for auth. One row max
-- (email is globally unique on identities).
SELECT * FROM identities WHERE lower(email) = lower($1);

-- name: UpdateIdentity :one
UPDATE identities
SET name = COALESCE(NULLIF(sqlc.arg(name)::text, ''), name),
    phone = COALESCE(sqlc.narg(phone), phone),
    updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: ListMembershipsForIdentity :many
-- The access-list feed (F3/F8): every membership this identity holds, with its business + role, so the
-- caller can flatten to accesses (owner-kind → owner app; staff → the role's apps). Ordered by business
-- then role so the picker groups cleanly. Excludes disabled users and suspended/deleted businesses.
SELECT
    u.id            AS user_id,
    u.business_id   AS business_id,
    b.name          AS business_name,
    b.slug          AS business_slug,
    b.status        AS business_status,
    u.role_id       AS role_id,
    r.name          AS role_name,
    r.kind          AS role_kind,
    r.apps          AS role_apps,
    u.home_branch_id AS home_branch_id,
    u.status        AS user_status
FROM users u
JOIN businesses b ON b.id = u.business_id
LEFT JOIN roles r ON r.id = u.role_id
WHERE u.identity_id = $1
  AND u.status = 'active'
  AND b.status = 'active'
ORDER BY b.name, r.kind, r.name;

-- name: CountMembershipsForIdentity :one
-- Fast "does this identity own/belong to anything?" check (F4/F6: zero-access → onboarding).
SELECT count(*) FROM users u
JOIN businesses b ON b.id = u.business_id
WHERE u.identity_id = $1 AND u.status = 'active' AND b.status = 'active';

-- name: FindMembership :one
-- Resolve a specific (identity, business) membership — the row an authorize/handoff keys on when a
-- picker chose this access. With D1 (multiple roles per business) a business may have >1 row for an
-- identity; when a specific role is meant, pass role_id too (see FindMembershipWithRole).
SELECT u.* FROM users u
WHERE u.identity_id = sqlc.arg(identity_id) AND u.business_id = sqlc.arg(business_id)
ORDER BY u.created_at
LIMIT 1;

-- name: FindMembershipWithRole :one
-- The precise access row: (identity, business, role). Used when the access picker names a role (D1).
SELECT u.* FROM users u
WHERE u.identity_id = sqlc.arg(identity_id)
  AND u.business_id = sqlc.arg(business_id)
  AND u.role_id = sqlc.arg(role_id);

-- name: CreateUser :one
INSERT INTO users (business_id, identity_id, name, email, phone, role_id, home_branch_id)
VALUES ($1, sqlc.arg(identity_id), $2, $3, $4, $5, $6)
RETURNING *;

-- === Onboarding wizard progress (sprint 021 F6) — the resumable gated flow. ===

-- name: CreateOnboardingProgress :one
INSERT INTO onboarding_progress (business_id, current_step, steps_done)
VALUES ($1, 'profile', '{}')
ON CONFLICT (business_id) DO NOTHING
RETURNING *;

-- name: GetOnboardingProgress :one
SELECT * FROM onboarding_progress WHERE business_id = $1;

-- name: SetOnboardingProgress :one
-- Advance the wizard: set the current step + the completed-steps set. The service owns the transition
-- rules (which steps are done, when checkout gates entry); this just persists the snapshot.
UPDATE onboarding_progress
SET current_step = sqlc.arg(current_step),
    steps_done   = sqlc.arg(steps_done)::text[],
    completed_at = sqlc.narg(completed_at),
    updated_at   = now()
WHERE business_id = sqlc.arg(business_id)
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

-- name: GetUserByID :one
-- Fetch a user (membership) by id alone — used to resolve a userID → its identity_id for the
-- credential shims (sprint 021). Not tenant-scoped on purpose: the caller already holds the authed uid.
SELECT * FROM users WHERE id = $1;

-- name: GetUserByEmail :one
SELECT * FROM users WHERE business_id = $1 AND lower(email) = lower($2) AND email IS NOT NULL;

-- name: FindUserByEmailAnyBusiness :one
SELECT * FROM users WHERE lower(email) = lower($1) AND email IS NOT NULL LIMIT 1;

-- name: ListUsers :many
SELECT * FROM users WHERE business_id = $1 ORDER BY created_at DESC;

-- name: TouchLastSeen :exec
-- #8: stamp a user's last activity (set on every token mint — login/refresh). The Staff screen's
-- "Last active" column reads this; a never-signed-in invited staffer keeps NULL.
UPDATE users SET last_seen_at = now() WHERE id = $1;

-- name: ClearUserBranches :exec
-- #11: wipe a staffer's branch set before rewriting it (set-replace semantics).
DELETE FROM user_branches WHERE user_id = $1;

-- name: AddUserBranch :exec
-- #11: add one branch to a staffer's set. ON CONFLICT keeps the write idempotent.
INSERT INTO user_branches (user_id, branch_id) VALUES ($1, $2)
ON CONFLICT (user_id, branch_id) DO NOTHING;

-- name: ListUserBranches :many
-- #11: the branch ids one staffer is scoped to, oldest-assigned first by branch creation.
SELECT ub.branch_id
FROM user_branches ub
JOIN branches b ON b.id = ub.branch_id
WHERE ub.user_id = $1
ORDER BY b.created_at;

-- name: CountBranchesInBusiness :one
-- #11: how many of the given branch ids actually belong to this business. The service compares the
-- count to the requested set to reject a cross-tenant or unknown branch id (403/422) BEFORE writing,
-- since the user_branches FK only proves a branch exists, not that it is this tenant's.
SELECT count(*) FROM branches
WHERE business_id = sqlc.arg(business_id)
  AND id = ANY(sqlc.arg(branch_ids)::text[]::uuid[]);

-- name: ListUserBranchesForUsers :many
-- #11: branch ids for a set of staffers in one round-trip (the roster). Returns (user_id, branch_id)
-- pairs the caller groups by user.
SELECT ub.user_id, ub.branch_id
FROM user_branches ub
JOIN branches b ON b.id = ub.branch_id
WHERE ub.user_id = ANY(sqlc.arg(user_ids)::text[]::uuid[])
ORDER BY ub.user_id, b.created_at;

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

-- === Identity-keyed credential access (sprint 021). Credentials belong to the PERSON, not the
-- membership. These are the readers auth swaps to; the user_id variants above stay until a later
-- migration drops credentials.user_id. ===

-- name: GetCredentialsByIdentity :one
SELECT * FROM credentials WHERE identity_id = sqlc.arg(identity_id)::uuid;

-- name: UpsertCredentialsByIdentity :one
INSERT INTO credentials (identity_id, password_hash, totp_secret, backup_codes, pin_hash)
VALUES (sqlc.arg(identity_id)::uuid, sqlc.narg(password_hash), sqlc.narg(totp_secret), sqlc.arg(backup_codes), sqlc.narg(pin_hash))
ON CONFLICT (identity_id) DO UPDATE SET
    password_hash = COALESCE(EXCLUDED.password_hash, credentials.password_hash),
    totp_secret   = COALESCE(EXCLUDED.totp_secret,   credentials.totp_secret),
    backup_codes  = EXCLUDED.backup_codes,
    pin_hash      = COALESCE(EXCLUDED.pin_hash,       credentials.pin_hash),
    updated_at    = now()
RETURNING *;

-- name: SetPasswordByIdentity :exec
INSERT INTO credentials (identity_id, password_hash)
VALUES (sqlc.arg(identity_id)::uuid, sqlc.arg(password_hash))
ON CONFLICT (identity_id) DO UPDATE SET password_hash = EXCLUDED.password_hash, updated_at = now();

-- name: StageTotpSecretByIdentity :exec
INSERT INTO credentials (identity_id, totp_secret, backup_codes)
VALUES (sqlc.arg(identity_id)::uuid, sqlc.arg(totp_secret), '{}')
ON CONFLICT (identity_id) DO UPDATE SET totp_secret = EXCLUDED.totp_secret, backup_codes = '{}', updated_at = now();

-- name: EnableTotpByIdentity :exec
UPDATE credentials SET backup_codes = sqlc.arg(backup_codes), updated_at = now() WHERE identity_id = sqlc.arg(identity_id)::uuid;

-- name: SetBackupCodesByIdentity :exec
UPDATE credentials SET backup_codes = sqlc.arg(backup_codes), updated_at = now() WHERE identity_id = sqlc.arg(identity_id)::uuid;

-- name: DisableTotpByIdentity :exec
UPDATE credentials SET totp_secret = NULL, backup_codes = '{}', updated_at = now() WHERE identity_id = sqlc.arg(identity_id)::uuid;

-- name: SetPinHashByIdentity :exec
UPDATE credentials SET pin_hash = sqlc.arg(pin_hash), pin_fails = 0, pin_locked = false, updated_at = now() WHERE identity_id = sqlc.arg(identity_id)::uuid;

-- name: BumpPinFailByIdentity :one
UPDATE credentials
SET pin_fails = pin_fails + 1,
    pin_locked = (pin_fails + 1 >= 3),
    updated_at = now()
WHERE identity_id = sqlc.arg(identity_id)::uuid
RETURNING pin_fails, pin_locked;

-- name: UnlockPinByIdentity :exec
UPDATE credentials SET pin_fails = 0, pin_locked = false, updated_at = now() WHERE identity_id = sqlc.arg(identity_id)::uuid;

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

-- #1 change password: upsert the password hash only (leaves totp/pin untouched). A credentials row
-- may not exist yet (owner/staff sign in by OTP, no password) — so ON CONFLICT upserts.
-- name: SetPassword :exec
INSERT INTO credentials (user_id, password_hash)
VALUES (sqlc.arg(user_id), sqlc.arg(password_hash))
ON CONFLICT (user_id) DO UPDATE SET password_hash = EXCLUDED.password_hash, updated_at = now();

-- #2 2FA (TOTP). Enrolment is two-phase: StageTotpSecret stores the pending secret (NOT yet active —
-- enabled only once the user proves a code), then EnableTotp writes the backup codes to mark it live.
-- We treat "totp_secret present AND backup_codes non-empty" as "2FA enabled" (a staged-but-unverified
-- secret has no backup codes yet). Disable clears both.
-- name: StageTotpSecret :exec
INSERT INTO credentials (user_id, totp_secret, backup_codes)
VALUES (sqlc.arg(user_id), sqlc.arg(totp_secret), '{}')
ON CONFLICT (user_id) DO UPDATE SET totp_secret = EXCLUDED.totp_secret, backup_codes = '{}', updated_at = now();

-- name: EnableTotp :exec
UPDATE credentials SET backup_codes = sqlc.arg(backup_codes), updated_at = now() WHERE user_id = $1;

-- name: SetBackupCodes :exec
UPDATE credentials SET backup_codes = sqlc.arg(backup_codes), updated_at = now() WHERE user_id = $1;

-- name: DisableTotp :exec
UPDATE credentials SET totp_secret = NULL, backup_codes = '{}', updated_at = now() WHERE user_id = $1;

-- name: CreateSession :one
INSERT INTO sessions (user_id, business_id, device_label, ip, location, refresh_hash, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetSessionByRefresh :one
SELECT * FROM sessions WHERE refresh_hash = $1 AND revoked_at IS NULL;

-- name: RotateSession :one
-- Compare-and-swap on the OLD hash: two parallel refreshes with the same token cannot both win, and the
-- replaced hash is kept in prev_refresh_hash so a later replay can be recognised as token reuse.
UPDATE sessions SET prev_refresh_hash = refresh_hash, refresh_hash = $2, last_used_at = now(), expires_at = $3
WHERE id = $1 AND revoked_at IS NULL AND refresh_hash = sqlc.arg(old_hash)
RETURNING *;

-- name: GetSessionByPrevRefresh :one
SELECT * FROM sessions WHERE prev_refresh_hash = $1 AND revoked_at IS NULL;

-- name: RevokeSessionByID :exec
UPDATE sessions SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL;

-- name: ListSessions :many
-- Owner gap d: the signed-in-devices list carries the acting user's display name alongside the
-- device context (label/ip/location), so the UI can render "MacBook Pro · Chrome / Lagos · Adaeze".
SELECT s.*, u.name AS user_name
FROM sessions s
JOIN users u ON u.id = s.user_id
WHERE s.user_id = $1 AND s.revoked_at IS NULL
ORDER BY s.last_used_at DESC;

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

-- name: IdentityHasDisabledMembership :one
-- F-001: lets the sign-in path answer "your access was paused" (not "no such user") when the only
-- memberships an identity has are disabled.
SELECT EXISTS (SELECT 1 FROM users WHERE identity_id = $1 AND status <> 'active') AS has_disabled;

-- ===== Cosmos (sprint 022): role sets, per-person extras/removals, status note =====

-- name: ListMembershipRoleIDs :many
SELECT role_id FROM membership_roles WHERE user_id = $1 ORDER BY role_id;

-- name: ClearMembershipRoles :exec
DELETE FROM membership_roles WHERE user_id = $1;

-- name: AddMembershipRole :exec
INSERT INTO membership_roles (user_id, role_id) VALUES ($1, $2) ON CONFLICT DO NOTHING;

-- name: ListMembershipGrants :many
SELECT user_id, permission, effect, granted_by, note, created_at FROM membership_grants WHERE user_id = $1 ORDER BY permission;

-- name: UpsertMembershipGrant :exec
INSERT INTO membership_grants (user_id, permission, effect, granted_by, note)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (user_id, permission) DO UPDATE SET effect = EXCLUDED.effect, granted_by = EXCLUDED.granted_by, note = EXCLUDED.note, created_at = now();

-- name: DeleteMembershipGrant :exec
DELETE FROM membership_grants WHERE user_id = $1 AND permission = $2;

-- name: SetUserStatusNote :exec
UPDATE users SET status_note = $2, updated_at = now() WHERE id = $1;

-- name: CountActiveMembersWithRoleSet :many
-- Seat counting input: every ACTIVE membership of a business with the roles it holds.
SELECT u.id AS user_id, COALESCE(array_agg(mr.role_id) FILTER (WHERE mr.role_id IS NOT NULL), '{}')::uuid[] AS role_ids
FROM users u LEFT JOIN membership_roles mr ON mr.user_id = u.id
WHERE u.business_id = $1 AND u.status = 'active'
GROUP BY u.id;

-- name: SetRoleTemplate :exec
-- Remember which built-in template a seeded role came from, so "Reset to default" can restore it (D22-14).
UPDATE roles SET template_key = $3, template_version = $4 WHERE id = $1 AND business_id = $2;

-- name: SetUserPrimaryRole :exec
-- Keep users.role_id (the primary role pointer) in step with membership_roles: the first role, or NULL.
UPDATE users SET role_id = sqlc.narg(role_id) WHERE id = sqlc.arg(id);
