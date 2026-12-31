-- Menu domain queries (RFC §3c). The guest read composes a live menu group's categories/items with
-- their variation/side sets and the availability overlay. Owner authoring is CRUD on the same rows.

-- ===== menu groups =====

-- name: ListMenuGroups :many
SELECT * FROM menu_groups WHERE business_id = $1 ORDER BY z_order, name;

-- name: GetMenuGroup :one
SELECT * FROM menu_groups WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: CreateMenuGroup :one
INSERT INTO menu_groups (business_id, branch_id, name, color, z_order, live, schedule)
VALUES (sqlc.arg(business_id), sqlc.narg(branch_id), sqlc.arg(name), sqlc.narg(color), sqlc.arg(z_order), sqlc.arg(live), sqlc.arg(schedule)::jsonb)
RETURNING *;

-- name: UpdateMenuGroup :one
UPDATE menu_groups
SET name = sqlc.arg(name), color = sqlc.narg(color), z_order = sqlc.arg(z_order),
    live = sqlc.arg(live), schedule = sqlc.arg(schedule)::jsonb, updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: DeleteMenuGroup :exec
DELETE FROM menu_groups WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: ListLiveMenuGroupsForBranch :many
-- Candidate live groups for a branch (all-branch groups + this branch's groups), ordered.
SELECT * FROM menu_groups
WHERE business_id = sqlc.arg(business_id) AND live
  AND (branch_id IS NULL OR branch_id = sqlc.narg(branch_id))
ORDER BY z_order, name;

-- name: ListMenuGroupIDsForTable :many
SELECT menu_group_id FROM menu_group_tables WHERE table_id = $1;

-- ===== categories =====

-- name: ListCategories :many
SELECT * FROM categories WHERE menu_group_id = $1 ORDER BY sort_order, name;

-- name: ListVisibleCategories :many
SELECT * FROM categories WHERE menu_group_id = $1 AND visible ORDER BY sort_order, name;

-- name: CreateCategory :one
INSERT INTO categories (menu_group_id, business_id, name, visible, sort_order)
VALUES (sqlc.arg(menu_group_id), sqlc.arg(business_id), sqlc.arg(name), sqlc.arg(visible), sqlc.arg(sort_order))
RETURNING *;

-- name: UpdateCategory :one
UPDATE categories SET name = sqlc.arg(name), visible = sqlc.arg(visible), sort_order = sqlc.arg(sort_order)
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- ===== variation sets + variations =====

-- name: ListVariationSets :many
SELECT * FROM variation_sets WHERE menu_group_id = $1 ORDER BY name;

-- name: CreateVariationSet :one
INSERT INTO variation_sets (menu_group_id, business_id, name)
VALUES (sqlc.arg(menu_group_id), sqlc.arg(business_id), sqlc.arg(name))
RETURNING *;

-- name: ListVariations :many
SELECT * FROM variations WHERE variation_set_id = $1 ORDER BY sort_order, label;

-- name: ListVariationsForGroup :many
SELECT v.* FROM variations v
JOIN variation_sets vs ON vs.id = v.variation_set_id
WHERE vs.menu_group_id = $1
ORDER BY v.variation_set_id, v.sort_order, v.label;

-- name: CreateVariation :one
INSERT INTO variations (variation_set_id, label, price_minor, sort_order)
VALUES (sqlc.arg(variation_set_id), sqlc.arg(label), sqlc.narg(price_minor), sqlc.arg(sort_order))
RETURNING *;

-- name: GetVariation :one
SELECT * FROM variations WHERE id = $1;

-- ===== side sets + sides =====

-- name: ListSideSets :many
SELECT * FROM side_sets WHERE menu_group_id = $1 ORDER BY name;

-- name: CreateSideSet :one
INSERT INTO side_sets (menu_group_id, business_id, name)
VALUES (sqlc.arg(menu_group_id), sqlc.arg(business_id), sqlc.arg(name))
RETURNING *;

-- name: ListSides :many
SELECT * FROM sides WHERE side_set_id = $1 ORDER BY sort_order, label;

-- name: ListSidesForGroup :many
SELECT s.* FROM sides s
JOIN side_sets ss ON ss.id = s.side_set_id
WHERE ss.menu_group_id = $1
ORDER BY s.side_set_id, s.sort_order, s.label;

-- name: CreateSide :one
INSERT INTO sides (side_set_id, label, price_minor, sort_order)
VALUES (sqlc.arg(side_set_id), sqlc.arg(label), sqlc.arg(price_minor), sqlc.arg(sort_order))
RETURNING *;

-- name: GetSide :one
SELECT * FROM sides WHERE id = $1;

-- ===== items =====

-- name: ListItems :many
SELECT * FROM items WHERE menu_group_id = $1 ORDER BY sort_order, name;

-- name: ListItemsForGuest :many
-- Items for the guest: not hidden, in a visible category, within the live group.
SELECT i.* FROM items i
JOIN categories c ON c.id = i.category_id
WHERE i.menu_group_id = $1 AND i.status <> 'hidden' AND c.visible
ORDER BY i.category_id, i.sort_order, i.name;

-- name: GetItem :one
SELECT * FROM items WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: CreateItem :one
INSERT INTO items (menu_group_id, category_id, business_id, name, tag, description, photo_url,
                   prep_minutes, popular, status, base_price_minor, variation_set_id, side_set_id, sort_order)
VALUES (sqlc.arg(menu_group_id), sqlc.arg(category_id), sqlc.arg(business_id), sqlc.arg(name),
        sqlc.narg(tag), sqlc.narg(description), sqlc.narg(photo_url), sqlc.narg(prep_minutes),
        sqlc.arg(popular), sqlc.arg(status), sqlc.narg(base_price_minor),
        sqlc.narg(variation_set_id), sqlc.narg(side_set_id), sqlc.arg(sort_order))
RETURNING *;

-- name: UpdateItem :one
UPDATE items
SET name = sqlc.arg(name), tag = sqlc.narg(tag), description = sqlc.narg(description),
    photo_url = sqlc.narg(photo_url), prep_minutes = sqlc.narg(prep_minutes), popular = sqlc.arg(popular),
    status = sqlc.arg(status), base_price_minor = sqlc.narg(base_price_minor),
    category_id = sqlc.arg(category_id), variation_set_id = sqlc.narg(variation_set_id),
    side_set_id = sqlc.narg(side_set_id), sort_order = sqlc.arg(sort_order), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: SetItemStatus :exec
UPDATE items SET status = sqlc.arg(status), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: DeleteItem :exec
DELETE FROM items WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- ===== availability (the 86-board) =====

-- name: ListAvailabilityForBranch :many
-- Current availability overlay for a branch scope (branch-specific + all-branch states).
SELECT * FROM availability_states
WHERE business_id = sqlc.arg(business_id)
  AND (branch_id IS NULL OR branch_id = sqlc.narg(branch_id));

-- name: UpsertAvailability :one
INSERT INTO availability_states (business_id, branch_id, target_kind, target_id, state, until, set_by)
VALUES (sqlc.arg(business_id), sqlc.narg(branch_id), sqlc.arg(target_kind), sqlc.arg(target_id),
        sqlc.arg(state), sqlc.narg(until), sqlc.narg(set_by))
ON CONFLICT (business_id, target_kind, target_id, COALESCE(branch_id, '00000000-0000-0000-0000-000000000000'::uuid))
DO UPDATE SET state = EXCLUDED.state, until = EXCLUDED.until, set_by = EXCLUDED.set_by, set_at = now()
RETURNING *;

-- name: ClearExpiredAvailability :many
-- Worker auto-return: any state whose `until` has passed flips back to available (returns ids).
UPDATE availability_states SET state = 'available', until = NULL, set_at = now()
WHERE until IS NOT NULL AND until <= now() AND state <> 'available'
RETURNING id, business_id, branch_id, target_kind, target_id;

-- ===== tables (for QR + menu-group assignment) =====

-- name: ListTables :many
SELECT * FROM tables WHERE branch_id = $1 ORDER BY label;

-- name: GetTable :one
SELECT * FROM tables WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: CreateTable :one
INSERT INTO tables (business_id, branch_id, area_id, label, seats, tag, note, slug, qr_style, require_guest_name, pay_timing)
VALUES (sqlc.arg(business_id), sqlc.arg(branch_id), sqlc.narg(area_id), sqlc.arg(label),
        sqlc.arg(seats), sqlc.narg(tag), sqlc.narg(note), sqlc.narg(slug), sqlc.arg(qr_style)::jsonb,
        sqlc.arg(require_guest_name), sqlc.arg(pay_timing))
RETURNING *;

-- name: SetTableStatus :exec
UPDATE tables SET status = sqlc.arg(status), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: ItemRefsInGroup :one
-- QA (sprint 022): the category, variation set and side set an item points at must all belong to the SAME
-- restaurant AND the same menu group as the item. NULL ids are skipped.
SELECT
  (sqlc.narg(category_id)::uuid IS NULL OR EXISTS (SELECT 1 FROM categories c WHERE c.id = sqlc.narg(category_id) AND c.menu_group_id = sqlc.arg(group_id) AND c.business_id = sqlc.arg(business_id))) AS category_ok,
  (sqlc.narg(variation_set_id)::uuid IS NULL OR EXISTS (SELECT 1 FROM variation_sets v WHERE v.id = sqlc.narg(variation_set_id) AND v.menu_group_id = sqlc.arg(group_id) AND v.business_id = sqlc.arg(business_id))) AS variation_ok,
  (sqlc.narg(side_set_id)::uuid IS NULL OR EXISTS (SELECT 1 FROM side_sets s WHERE s.id = sqlc.narg(side_set_id) AND s.menu_group_id = sqlc.arg(group_id) AND s.business_id = sqlc.arg(business_id))) AS side_ok;

-- name: MenuBranchInBusiness :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1 AND business_id = $2);
