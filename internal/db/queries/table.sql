-- Table + QR queries for the owner tables module (RFC §10h, ui-detail §4.5). Table create/list/get/
-- status already exist (menu.sql); these add update/delete, QR token management, menu-group
-- assignment, and scan analytics. Tenant-scoped on business_id throughout.

-- ===== tables (owner management) =====

-- name: UpdateTable :one
UPDATE tables
SET label = sqlc.arg(label), seats = sqlc.arg(seats), area_id = sqlc.narg(area_id),
    tag = sqlc.narg(tag), note = sqlc.narg(note),
    -- slug / qr_style / require_guest_name: a NULL arg leaves the column unchanged (set_* flags let the
    -- caller also CLEAR the slug, which a bare COALESCE can't express).
    slug = CASE WHEN sqlc.arg(set_slug)::boolean THEN sqlc.narg(slug) ELSE slug END,
    qr_style = COALESCE(sqlc.narg(qr_style)::text::jsonb, qr_style),
    require_guest_name = COALESCE(sqlc.narg(require_guest_name)::boolean, require_guest_name),
    pay_timing = COALESCE(sqlc.narg(pay_timing)::text, pay_timing),
    updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: GetTablePayTiming :one
-- The table's pay-before/after setting (sprint 019 S1), read at guest order placement to set the
-- order's payment_mode. Scoped by business for safety.
SELECT pay_timing FROM tables WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: DeleteTable :exec
DELETE FROM tables WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: ListTablesForBusiness :many
-- Owner tables list, tenant-scoped on business_id (rule §6). Optional owner-facing filters (note-2
-- #30): NULL status ⇒ any status, NULL area_id ⇒ any area, so the unfiltered list and a
-- status/area-filtered list both run through this one query.
SELECT * FROM tables
WHERE business_id = sqlc.arg(business_id)
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
  AND (sqlc.narg(area_id)::uuid IS NULL OR area_id = sqlc.narg(area_id))
ORDER BY label;

-- name: ListTablesPage :many
-- C-02 server-side paging: the same status/area filters as the full list plus a search over the table label
-- or its area name. Tenant-scoped on business_id.
SELECT t.* FROM tables t
WHERE t.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(status)::text IS NULL OR t.status = sqlc.narg(status))
  AND (sqlc.narg(area_id)::uuid IS NULL OR t.area_id = sqlc.narg(area_id))
  AND (sqlc.narg(search)::text IS NULL OR t.label ILIKE '%' || sqlc.narg(search)::text || '%'
       OR EXISTS (SELECT 1 FROM areas a WHERE a.id = t.area_id AND a.name ILIKE '%' || sqlc.narg(search)::text || '%'))
ORDER BY t.label
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(row_offset);

-- name: CountTablesPage :one
SELECT count(*)::bigint FROM tables t
WHERE t.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(status)::text IS NULL OR t.status = sqlc.narg(status))
  AND (sqlc.narg(area_id)::uuid IS NULL OR t.area_id = sqlc.narg(area_id))
  AND (sqlc.narg(search)::text IS NULL OR t.label ILIKE '%' || sqlc.narg(search)::text || '%'
       OR EXISTS (SELECT 1 FROM areas a WHERE a.id = t.area_id AND a.name ILIKE '%' || sqlc.narg(search)::text || '%'));

-- name: ListTableIDsMatching :many
-- The ids behind "Select all N tables": the same filters as the page, re-evaluated at execution time.
SELECT t.id FROM tables t
WHERE t.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(status)::text IS NULL OR t.status = sqlc.narg(status))
  AND (sqlc.narg(area_id)::uuid IS NULL OR t.area_id = sqlc.narg(area_id))
  AND (sqlc.narg(search)::text IS NULL OR t.label ILIKE '%' || sqlc.narg(search)::text || '%'
       OR EXISTS (SELECT 1 FROM areas a WHERE a.id = t.area_id AND a.name ILIKE '%' || sqlc.narg(search)::text || '%'))
ORDER BY t.label
LIMIT sqlc.arg(lim);

-- name: MenuGroupLinksForTables :many
SELECT table_id, menu_group_id FROM menu_group_tables WHERE table_id = ANY(sqlc.arg(table_ids)::text[]::uuid[]);

-- name: ScansTodayForTables :many
SELECT table_id, count(*)::bigint AS n FROM table_scans
WHERE business_id = sqlc.arg(business_id) AND table_id = ANY(sqlc.arg(table_ids)::text[]::uuid[])
  AND scanned_at >= sqlc.arg(since)
GROUP BY table_id;

-- name: AreaInBusiness :one
SELECT EXISTS (SELECT 1 FROM areas WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id));

-- name: ListTablesForBranch :many
-- GAP 3: the floor staff (kitchen/waiter) need table labels/areas/seats for their branch, which the
-- owner-only ListTablesForBusiness didn't give them. Branch-scoped so a staff token sees only its
-- own branch's tables.
SELECT * FROM tables
WHERE business_id = sqlc.arg(business_id) AND branch_id = sqlc.arg(branch_id)
ORDER BY label;

-- ===== custom slug (the readable short-link code) =====

-- name: TableSlugTaken :one
-- True when ANOTHER table (any business — the slug is the path of a shared public URL) already uses
-- this slug, case-insensitively. exclude_id lets a table keep its own slug.
SELECT EXISTS (
  SELECT 1 FROM tables
  WHERE lower(slug) = lower(sqlc.arg(slug)) AND id <> sqlc.arg(exclude_id)
) AS taken;

-- name: TokenCodeTaken :one
-- True when the string is already a QR token, so a slug can never shadow a printed code.
SELECT EXISTS (SELECT 1 FROM table_tokens WHERE token = sqlc.arg(token)) AS taken;

-- name: ResolveTableSlug :one
-- The guest-side fallback of identity.ResolveTableToken: a slug identifies its table exactly like a
-- token does (business + branch + table).
SELECT id, business_id, branch_id FROM tables WHERE lower(slug) = lower(sqlc.arg(slug));

-- ===== QR tokens (one active token per table, baked into the QR) =====

-- name: GetActiveTokenForTable :one
SELECT * FROM table_tokens WHERE table_id = sqlc.arg(table_id) AND active = true LIMIT 1;

-- name: ListActiveTokensForBusiness :many
-- One active token per table: the owner list builds every row's QR link from this in ONE query (no N+1).
SELECT table_id, token FROM table_tokens WHERE business_id = sqlc.arg(business_id) AND active = true;

-- name: DeactivateTokensForTable :exec
UPDATE table_tokens SET active = false WHERE table_id = sqlc.arg(table_id);

-- ===== menu-group assignment (which menu groups a table shows) =====

-- name: ClearTableMenuGroups :exec
DELETE FROM menu_group_tables WHERE table_id = sqlc.arg(table_id);

-- name: AssignTableMenuGroup :exec
INSERT INTO menu_group_tables (menu_group_id, table_id)
VALUES (sqlc.arg(menu_group_id), sqlc.arg(table_id))
ON CONFLICT DO NOTHING;

-- name: ListTableMenuGroups :many
-- The menu-group ids a table currently shows (FLAG-13), so the owner's "change menu groups" editor
-- can pre-fill the current selection. Ordered by the group's own z_order for a stable UI.
SELECT mgt.menu_group_id
FROM menu_group_tables mgt
JOIN menu_groups mg ON mg.id = mgt.menu_group_id
WHERE mgt.table_id = sqlc.arg(table_id)
ORDER BY mg.z_order, mgt.menu_group_id;

-- ===== scans (analytics) =====

-- name: RecordTableScan :exec
INSERT INTO table_scans (business_id, branch_id, table_id, ua_class)
VALUES (sqlc.arg(business_id), sqlc.arg(branch_id), sqlc.arg(table_id), sqlc.arg(ua_class));

-- name: CountTableScansSince :one
SELECT count(*) FROM table_scans
WHERE table_id = sqlc.arg(table_id) AND scanned_at >= sqlc.arg(since);

-- name: CountBusinessScansSince :one
SELECT count(*) FROM table_scans
WHERE business_id = sqlc.arg(business_id) AND scanned_at >= sqlc.arg(since);

-- name: BranchInBusiness :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1 AND business_id = $2);

-- name: MenuGroupInBusiness :one
SELECT EXISTS (SELECT 1 FROM menu_groups WHERE id = $1 AND business_id = $2);
