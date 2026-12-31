-- Customers section (sprint 019 F3). A "customer" is the roll-up of all a business's orders that
-- carry the SAME guest_phone. Phone is the grouping key; name is the most-recent non-empty name seen
-- for that phone. All money is minor units (int64), summed in SQL, wrapped as money.Money in Go.
-- Only orders with a non-null guest_phone participate. Voided orders are excluded from money + counts
-- (status <> 'voided') so totals match the owner's real takings.

-- name: ListCustomers :many
-- Business-scoped customer roll-up with optional name/phone search and OFFSET paging ("Showing N of
-- total"). status New = exactly 1 visit, Returning = >1 (computed in Go from visits). Latest name via
-- a correlated max(placed_at) pick. Ordered by last_order desc so the most recent guests lead.
SELECT
  o.guest_phone::text                                        AS phone,
  COALESCE((ARRAY_AGG(o.guest_name ORDER BY o.placed_at DESC)
     FILTER (WHERE o.guest_name IS NOT NULL AND o.guest_name <> ''))[1], '')::text AS name,
  COUNT(*)::bigint                                           AS visits,
  COALESCE(SUM(o.total_minor), 0)::bigint                    AS total_spent_minor,
  MIN(o.placed_at)::timestamptz                              AS first_visit,
  MAX(o.placed_at)::timestamptz                              AS last_order
FROM orders o
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone IS NOT NULL
  AND o.status <> 'voided'
  AND (sqlc.narg(search)::text IS NULL
       OR o.guest_phone ILIKE '%' || sqlc.narg(search)::text || '%'
       OR o.guest_name ILIKE '%' || sqlc.narg(search)::text || '%')
GROUP BY o.guest_phone
ORDER BY MAX(o.placed_at) DESC
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(row_offset);

-- name: CountCustomers :one
-- Total distinct customers (phones) under the SAME filter as ListCustomers — for "Showing 6 of 48".
SELECT COUNT(DISTINCT o.guest_phone)::bigint
FROM orders o
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone IS NOT NULL
  AND o.status <> 'voided'
  AND (sqlc.narg(search)::text IS NULL
       OR o.guest_phone ILIKE '%' || sqlc.narg(search)::text || '%'
       OR o.guest_name ILIKE '%' || sqlc.narg(search)::text || '%');

-- name: GetCustomerHeader :one
-- One customer's header stats (name, visits, total, average, first visit, last order) by phone.
SELECT
  o.guest_phone::text                                        AS phone,
  COALESCE((ARRAY_AGG(o.guest_name ORDER BY o.placed_at DESC)
     FILTER (WHERE o.guest_name IS NOT NULL AND o.guest_name <> ''))[1], '')::text AS name,
  COUNT(*)::bigint                                           AS visits,
  COALESCE(SUM(o.total_minor), 0)::bigint                    AS total_spent_minor,
  MIN(o.placed_at)::timestamptz                              AS first_visit,
  MAX(o.placed_at)::timestamptz                              AS last_order,
  -- the table of the guest's earliest order (for "First visit · <date> at <table>"); NULL if takeaway.
  (
    SELECT t.label
    FROM orders fo
    LEFT JOIN tables t ON t.id = fo.table_id
    WHERE fo.business_id = o.business_id
      AND fo.guest_phone = o.guest_phone
      AND fo.status <> 'voided'
    ORDER BY fo.placed_at ASC
    LIMIT 1
  )                                                          AS first_visit_table,
  -- distinct dishes this guest has ordered (the "Usually orders" tab count).
  (
    SELECT COUNT(DISTINCT ul.item_name_snapshot)
    FROM order_lines ul
    JOIN orders uo ON uo.id = ul.order_id
    WHERE uo.business_id = o.business_id AND uo.guest_phone = o.guest_phone AND uo.status <> 'voided'
  )::bigint                                                  AS usual_count,
  -- orders on which this guest left a non-empty kitchen note (the "Notes" tab count).
  (
    SELECT COUNT(*)
    FROM orders no
    WHERE no.business_id = o.business_id AND no.guest_phone = o.guest_phone AND no.status <> 'voided'
      AND no.note IS NOT NULL AND no.note <> ''
  )::bigint                                                  AS notes_count
FROM orders o
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone = sqlc.arg(phone)
  AND o.status <> 'voided'
GROUP BY o.guest_phone, o.business_id;

-- name: ListCustomerOrders :many
-- One customer's order history (phone-scoped), newest first, paged. Optional filters (all narg, a NULL
-- no-ops): search (order ref or a dish name on the order), a since/until date window on placed_at,
-- a specific table, and a payment state. Table label resolved for display.
SELECT
  o.id, o.ref, o.placed_at, o.total_minor, o.payment_state, o.status,
  t.label AS table_label,
  (SELECT COALESCE(SUM(ol.qty), 0)::bigint FROM order_lines ol WHERE ol.order_id = o.id) AS items
FROM orders o
LEFT JOIN tables t ON t.id = o.table_id
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone = sqlc.arg(phone)
  AND o.status <> 'voided'
  AND (sqlc.narg(search)::text IS NULL
       OR o.ref ILIKE '%' || sqlc.narg(search)::text || '%'
       OR EXISTS (SELECT 1 FROM order_lines ol WHERE ol.order_id = o.id
                  AND ol.item_name_snapshot ILIKE '%' || sqlc.narg(search)::text || '%'))
  AND (sqlc.narg(since)::timestamptz IS NULL OR o.placed_at >= sqlc.narg(since)::timestamptz)
  AND (sqlc.narg(until)::timestamptz IS NULL OR o.placed_at <= sqlc.narg(until)::timestamptz)
  AND (sqlc.narg(table_id)::uuid IS NULL OR o.table_id = sqlc.narg(table_id)::uuid)
  AND (sqlc.narg(payment_state)::text IS NULL OR o.payment_state = sqlc.narg(payment_state)::text)
ORDER BY o.placed_at DESC
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(row_offset);

-- name: CountCustomerOrders :one
-- Count under the SAME filters as ListCustomerOrders (for "Showing N of M").
SELECT COUNT(*)::bigint FROM orders o
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone = sqlc.arg(phone)
  AND o.status <> 'voided'
  AND (sqlc.narg(search)::text IS NULL
       OR o.ref ILIKE '%' || sqlc.narg(search)::text || '%'
       OR EXISTS (SELECT 1 FROM order_lines ol WHERE ol.order_id = o.id
                  AND ol.item_name_snapshot ILIKE '%' || sqlc.narg(search)::text || '%'))
  AND (sqlc.narg(since)::timestamptz IS NULL OR o.placed_at >= sqlc.narg(since)::timestamptz)
  AND (sqlc.narg(until)::timestamptz IS NULL OR o.placed_at <= sqlc.narg(until)::timestamptz)
  AND (sqlc.narg(table_id)::uuid IS NULL OR o.table_id = sqlc.narg(table_id)::uuid)
  AND (sqlc.narg(payment_state)::text IS NULL OR o.payment_state = sqlc.narg(payment_state)::text);

-- name: ListCustomerUsualItems :many
-- "Usually orders": per-dish rollup for one customer — how many times each item was ordered, total
-- spend on it, when last ordered, and the "usual choice" (the dish's most-frequent variation/modifier
-- across this guest's orders, e.g. "Beef · extra yaji"). Top row (most ordered) is the "Top pick".
-- item_name_snapshot groups so renamed/removed menu items still read correctly from history.
SELECT
  ol.item_name_snapshot                       AS dish,
  COUNT(DISTINCT o.id)::bigint                 AS times_ordered,
  COALESCE(SUM(ol.line_total_minor), 0)::bigint AS spent_minor,
  MAX(o.placed_at)::timestamptz               AS last_ordered,
  (
    -- modal variation label for this dish: the most common non-empty variation_label_snapshot,
    -- breaking ties by the label itself for determinism. NULL when the guest never picked one.
    SELECT v.variation_label_snapshot
    FROM order_lines v
    JOIN orders vo ON vo.id = v.order_id
    WHERE vo.business_id = o.business_id
      AND vo.guest_phone = o.guest_phone
      AND vo.status <> 'voided'
      AND v.item_name_snapshot = ol.item_name_snapshot
      AND v.variation_label_snapshot IS NOT NULL
      AND v.variation_label_snapshot <> ''
    GROUP BY v.variation_label_snapshot
    ORDER BY COUNT(*) DESC, v.variation_label_snapshot ASC
    LIMIT 1
  )                                           AS usual_choice
FROM order_lines ol
JOIN orders o ON o.id = ol.order_id
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone = sqlc.arg(phone)
  AND o.status <> 'voided'
GROUP BY ol.item_name_snapshot, o.business_id, o.guest_phone
ORDER BY times_ordered DESC, spent_minor DESC
LIMIT sqlc.arg(lim);

-- name: CustomerUsualTable :one
-- The table this customer sits at most often (+ how many of their visits were there), and their
-- takeaway visit count (orders with no table).
SELECT
  (COALESCE(((ARRAY_AGG(t.label ORDER BY cnt DESC))[1])::text, ''))::text   AS usual_table,
  (COALESCE(((ARRAY_AGG(cnt ORDER BY cnt DESC))[1])::bigint, 0))::bigint     AS usual_table_visits,
  COALESCE(SUM(CASE WHEN t.label IS NULL THEN cnt ELSE 0 END), 0)::bigint AS takeaway_visits
FROM (
  SELECT o.table_id, t.label, COUNT(*)::bigint AS cnt
  FROM orders o
  LEFT JOIN tables t ON t.id = o.table_id
  WHERE o.business_id = sqlc.arg(business_id)
    AND o.guest_phone = sqlc.arg(phone)
    AND o.status <> 'voided'
  GROUP BY o.table_id, t.label
) t;

-- name: ListCustomerNotes :many
-- The "Note for kitchen" text this customer left across orders — only orders that actually carry a
-- note. Newest first.
SELECT o.ref, o.placed_at, o.note, t.label AS table_label
FROM orders o
LEFT JOIN tables t ON t.id = o.table_id
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone = sqlc.arg(phone)
  AND o.status <> 'voided'
  AND o.note IS NOT NULL AND o.note <> ''
ORDER BY o.placed_at DESC
LIMIT sqlc.arg(lim);

-- name: DeleteCustomerPII :execrows
-- "Delete customer": strip the name + phone from every order under this phone so the customer
-- disappears from the Customers section, but the orders stay in reports (anonymised). Business-scoped.
UPDATE orders
SET guest_name = NULL, guest_phone = NULL, updated_at = now()
WHERE business_id = sqlc.arg(business_id) AND guest_phone = sqlc.arg(phone);

-- name: ListCustomerOrderTables :many
-- The distinct tables this customer has ordered from (for the order-filter "Table" dropdown). Excludes
-- takeaway (NULL table). Newest-used first by a simple label sort.
SELECT DISTINCT o.table_id AS table_id, t.label AS label
FROM orders o
JOIN tables t ON t.id = o.table_id
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone = sqlc.arg(phone)
  AND o.status <> 'voided'
  AND o.table_id IS NOT NULL
ORDER BY t.label;

-- name: ListCustomerStaffNotes :many
-- The "Staff notes" thread on the customer sidebar (sprint 019 F3): team notes a staff member wrote
-- about this guest, newest first, with the author's display name resolved from users.name.
SELECT n.id, n.body, n.created_at, COALESCE(u.name, '')::text AS author_name
FROM customer_staff_notes n
LEFT JOIN users u ON u.id = n.author_user_id
WHERE n.business_id = sqlc.arg(business_id)
  AND n.guest_phone = sqlc.arg(phone)
ORDER BY n.created_at DESC
LIMIT sqlc.arg(lim);

-- name: CreateCustomerStaffNote :one
-- Add a staff note to a customer's thread. Author is the signed-in staff member.
INSERT INTO customer_staff_notes (business_id, guest_phone, author_user_id, body)
VALUES (sqlc.arg(business_id), sqlc.arg(phone), sqlc.arg(author_user_id), sqlc.arg(body))
RETURNING id, body, created_at;

-- name: DeleteCustomerStaffNotes :execrows
-- Remove a customer's staff notes when their PII is deleted (the customer disappears entirely).
DELETE FROM customer_staff_notes
WHERE business_id = sqlc.arg(business_id) AND guest_phone = sqlc.arg(phone);
