-- Admin console queries (RFC §7). Admin principals are platform operators, SEPARATE from business
-- users: their own table, their own roles. Admin auth reuses the JWT lib (aud:admin) + the OTP
-- challenge; there are no passwords. These queries back admin login and the businesses console.

-- name: GetAdminUserByEmail :one
-- Login lookup. Only an ACTIVE admin can authenticate; a deactivated row returns no match.
SELECT * FROM admin_users WHERE lower(email) = lower($1) AND active = true;

-- name: GetAdminUser :one
SELECT * FROM admin_users WHERE id = $1;

-- name: CreateAdminUser :one
-- Used by the bootstrap upsert at boot and by super_admin inviting another operator.
INSERT INTO admin_users (email, name, role, active)
VALUES (sqlc.arg(email), sqlc.arg(name), sqlc.arg(role), sqlc.arg(active))
RETURNING *;

-- name: UpsertBootstrapAdmin :one
-- Boot-time: ensure the env-provided super_admin exists and is active. Idempotent on email; never
-- downgrades an existing row's role (an operator may have been promoted in-console since).
INSERT INTO admin_users (email, name, role, active)
VALUES (lower(sqlc.arg(email)), sqlc.arg(name), 'super_admin', true)
ON CONFLICT (email) DO UPDATE
    SET active = true, name = COALESCE(NULLIF(admin_users.name, ''), EXCLUDED.name)
RETURNING *;

-- name: SetAdminRole :exec
UPDATE admin_users SET role = sqlc.arg(role) WHERE id = sqlc.arg(id);

-- name: SetAdminActive :exec
UPDATE admin_users SET active = sqlc.arg(active) WHERE id = sqlc.arg(id);

-- name: TouchAdminSeen :exec
UPDATE admin_users SET last_seen_at = now() WHERE id = $1;

-- name: ListAdminUsers :many
SELECT * FROM admin_users ORDER BY created_at ASC;

-- name: CountAdminUsers :one
SELECT count(*) FROM admin_users;

-- name: AdminListBusinesses :many
-- Businesses console: paged, newest first, optional text search over name/slug and status filter.
-- Left-joins the single subscription (one per business) for plan + billing status at a glance.
SELECT
    b.id,
    b.name,
    b.slug,
    b.status,
    b.currency,
    b.created_at,
    b.suspended_reason,
    b.suspended_at,
    s.status        AS sub_status,
    p.code          AS plan_code,
    p.name          AS plan_name
FROM businesses b
LEFT JOIN subscriptions s ON s.business_id = b.id
LEFT JOIN plans p         ON p.id = s.plan_id
WHERE (sqlc.narg(search)::text IS NULL
       OR b.name ILIKE '%' || sqlc.narg(search) || '%'
       OR b.slug ILIKE '%' || sqlc.narg(search) || '%')
  AND (sqlc.narg(status)::text IS NULL OR b.status = sqlc.narg(status))
ORDER BY b.created_at DESC
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(off);

-- name: AdminCountBusinesses :one
SELECT count(*)
FROM businesses b
WHERE (sqlc.narg(search)::text IS NULL
       OR b.name ILIKE '%' || sqlc.narg(search) || '%'
       OR b.slug ILIKE '%' || sqlc.narg(search) || '%')
  AND (sqlc.narg(status)::text IS NULL OR b.status = sqlc.narg(status));

-- name: AdminBusinessDetail :one
-- Single-business drill-in for the console: profile + subscription + plan.
SELECT
    b.id,
    b.name,
    b.slug,
    b.type,
    b.status,
    b.currency,
    b.timezone,
    b.created_at,
    b.suspended_reason,
    b.suspended_at,
    b.suspended_by,
    s.status             AS sub_status,
    s.cycle              AS sub_cycle,
    s.current_period_end AS sub_period_end,
    s.trial_ends_at      AS sub_trial_ends_at,
    p.code               AS plan_code,
    p.name               AS plan_name
FROM businesses b
LEFT JOIN subscriptions s ON s.business_id = b.id
LEFT JOIN plans p         ON p.id = s.plan_id
WHERE b.id = $1;

-- name: AdminPlatformCounts :one
-- Ops dashboard headline counts (RFC §7e). One round-trip.
SELECT
    (SELECT count(*) FROM businesses)                                   AS businesses_total,
    (SELECT count(*) FROM businesses WHERE status = 'active')           AS businesses_active,
    (SELECT count(*) FROM businesses WHERE status = 'suspended')        AS businesses_suspended,
    (SELECT count(*) FROM subscriptions WHERE status = 'trialing')      AS subs_trialing,
    (SELECT count(*) FROM subscriptions WHERE status = 'active')        AS subs_active,
    (SELECT count(*) FROM subscriptions WHERE status = 'past_due')      AS subs_past_due,
    (SELECT count(*) FROM payouts WHERE status = 'requested')           AS payouts_pending,
    (SELECT count(*) FROM payouts WHERE status = 'processing')          AS payouts_processing;

-- name: ListOperatorRoles :many
SELECT * FROM operator_roles ORDER BY builtin DESC, name;

-- name: GetOperatorRole :one
SELECT * FROM operator_roles WHERE key = $1;

-- name: UpsertOperatorRole :one
INSERT INTO operator_roles (key, name, permissions, builtin, template_version)
VALUES ($1, $2, $3, $4, sqlc.narg(template_version))
ON CONFLICT (key) DO UPDATE SET name = EXCLUDED.name, permissions = EXCLUDED.permissions, template_version = EXCLUDED.template_version, updated_at = now()
RETURNING *;

-- name: InsertOperatorRoleIfMissing :exec
INSERT INTO operator_roles (key, name, permissions, builtin, template_version)
VALUES ($1, $2, $3, TRUE, $4)
ON CONFLICT (key) DO NOTHING;

-- name: CountOperatorsWithRole :one
SELECT count(*) FROM admin_users WHERE role = $1;
