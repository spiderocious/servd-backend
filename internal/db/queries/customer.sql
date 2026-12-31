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
  ((ARRAY_AGG(o.guest_name ORDER BY o.placed_at DESC)
     FILTER (WHERE o.guest_name IS NOT NULL AND o.guest_name <> ''))[1])::text AS name,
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
  ((ARRAY_AGG(o.guest_name ORDER BY o.placed_at DESC)
     FILTER (WHERE o.guest_name IS NOT NULL AND o.guest_name <> ''))[1])::text AS name,
  COUNT(*)::bigint                                           AS visits,
  COALESCE(SUM(o.total_minor), 0)::bigint                    AS total_spent_minor,
  MIN(o.placed_at)::timestamptz                              AS first_visit,
  MAX(o.placed_at)::timestamptz                              AS last_order
FROM orders o
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone = sqlc.arg(phone)
  AND o.status <> 'voided'
GROUP BY o.guest_phone;

-- name: ListCustomerOrders :many
-- One customer's order history (phone-scoped), newest first, paged. Table label resolved for display.
SELECT
  o.id, o.ref, o.placed_at, o.total_minor, o.payment_state, o.status,
  t.label AS table_label,
  (SELECT COALESCE(SUM(ol.qty), 0)::bigint FROM order_lines ol WHERE ol.order_id = o.id) AS items
FROM orders o
LEFT JOIN tables t ON t.id = o.table_id
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone = sqlc.arg(phone)
  AND o.status <> 'voided'
ORDER BY o.placed_at DESC
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(row_offset);

-- name: CountCustomerOrders :one
SELECT COUNT(*)::bigint FROM orders o
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone = sqlc.arg(phone)
  AND o.status <> 'voided';

-- name: ListCustomerUsualItems :many
-- "Usually orders": per-dish rollup for one customer — how many times each item was ordered, total
-- spend on it, and when last ordered. Top row (most ordered) is the "Top pick". item_name_snapshot
-- groups so renamed/removed menu items still read correctly from history.
SELECT
  ol.item_name_snapshot                       AS dish,
  COUNT(DISTINCT o.id)::bigint                 AS times_ordered,
  COALESCE(SUM(ol.line_total_minor), 0)::bigint AS spent_minor,
  MAX(o.placed_at)::timestamptz               AS last_ordered
FROM order_lines ol
JOIN orders o ON o.id = ol.order_id
WHERE o.business_id = sqlc.arg(business_id)
  AND o.guest_phone = sqlc.arg(phone)
  AND o.status <> 'voided'
GROUP BY ol.item_name_snapshot
ORDER BY times_ordered DESC, spent_minor DESC
LIMIT sqlc.arg(lim);

-- name: CustomerUsualTable :one
-- The table this customer sits at most often (+ how many of their visits were there), and their
-- takeaway visit count (orders with no table).
SELECT
  ((ARRAY_AGG(t.label ORDER BY cnt DESC))[1])::text         AS usual_table,
  ((ARRAY_AGG(cnt ORDER BY cnt DESC))[1])::bigint           AS usual_table_visits,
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
