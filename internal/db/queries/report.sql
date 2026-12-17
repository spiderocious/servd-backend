-- Report aggregation queries (RFC §10i, ui-detail §4.6). Read-only roll-ups over orders, payments,
-- and calls, windowed by business (+optional branch) and a [from,to) time range. Money stays in
-- minor units; no floats. Finance figures that must tie to the money invariant read the ledger
-- (BusinessBalancesByKind) — these order/payment roll-ups are operational views, not the books.

-- name: ReportOrderSummary :one
-- Orders placed in the window: count, gross (sum of totals), tax, service charge, discount, and how
-- many are paid vs voided. branch is optional (NULL = all branches).
SELECT
    count(*)                                         AS orders,
    count(*) FILTER (WHERE payment_state = 'paid')   AS paid_orders,
    count(*) FILTER (WHERE status = 'voided')        AS voided_orders,
    coalesce(sum(total_minor), 0)::bigint            AS gross_minor,
    coalesce(sum(tax_total_minor), 0)::bigint        AS tax_minor,
    coalesce(sum(service_charge_minor), 0)::bigint   AS service_minor,
    coalesce(sum(discount_minor), 0)::bigint         AS discount_minor,
    coalesce(sum(total_minor) FILTER (WHERE payment_state = 'paid'), 0)::bigint AS paid_gross_minor
FROM orders
WHERE business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR branch_id = sqlc.narg(branch_id))
  AND placed_at >= sqlc.arg(from_ts) AND placed_at < sqlc.arg(to_ts);

-- name: ReportSalesByDay :many
-- Daily paid-order totals for the sales chart.
SELECT
    date_trunc('day', placed_at)::timestamptz        AS day,
    count(*)                                          AS orders,
    coalesce(sum(total_minor), 0)::bigint             AS gross_minor
FROM orders
WHERE business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR branch_id = sqlc.narg(branch_id))
  AND payment_state = 'paid'
  AND placed_at >= sqlc.arg(from_ts) AND placed_at < sqlc.arg(to_ts)
GROUP BY 1
ORDER BY 1;

-- name: ReportPaymentsByMethod :many
-- Payment mix (card/transfer/cash) over the window — successful payments only.
SELECT
    method,
    count(*)                               AS payments,
    coalesce(sum(amount_minor), 0)::bigint AS amount_minor,
    coalesce(sum(fee_minor), 0)::bigint    AS fee_minor
FROM payments
WHERE business_id = sqlc.arg(business_id)
  AND status = 'successful'
  AND created_at >= sqlc.arg(from_ts) AND created_at < sqlc.arg(to_ts)
GROUP BY method
ORDER BY method;

-- name: ReportWaiterCalls :one
-- Waiter-call service metrics (RFC §10i waiter-calls: volume, response/arrival, within-2min). A
-- call's response time is accepted_at - created_at (seconds); within-2min is the 120s SLA.
SELECT
    count(*)                                                                      AS calls,
    count(*) FILTER (WHERE status = 'done')                                       AS completed,
    count(*) FILTER (WHERE status = 'cancelled')                                  AS cancelled,
    coalesce(avg(EXTRACT(EPOCH FROM (accepted_at - created_at)))
             FILTER (WHERE accepted_at IS NOT NULL), 0)::float8                   AS avg_response_seconds,
    count(*) FILTER (WHERE accepted_at IS NOT NULL
             AND accepted_at - created_at <= interval '2 minutes')                AS within_two_min
FROM calls
WHERE business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR branch_id = sqlc.narg(branch_id))
  AND created_at >= sqlc.arg(from_ts) AND created_at < sqlc.arg(to_ts);

-- name: ReportSalesByItem :many
-- Per-item sales breakdown (FLAG-21: top/lowest-selling items). Groups paid orders' lines by the
-- item, using the name SNAPSHOT (so a renamed/deleted item still reads correctly). qty is units
-- sold; gross is the summed line totals (minor units). Ordered best-selling first by revenue; the
-- caller slices the head for "top" and the tail for "lowest". Scoped via the parent order so branch
-- + window + paid-state all live on orders, matching the other roll-ups.
SELECT
    ol.item_id                                   AS item_id,
    ol.item_name_snapshot                        AS item_name,
    coalesce(sum(ol.qty), 0)::bigint             AS qty,
    count(DISTINCT ol.order_id)                  AS orders,
    coalesce(sum(ol.line_total_minor), 0)::bigint AS gross_minor
FROM order_lines ol
JOIN orders o ON o.id = ol.order_id
WHERE o.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR o.branch_id = sqlc.narg(branch_id))
  AND o.payment_state = 'paid'
  AND o.placed_at >= sqlc.arg(from_ts) AND o.placed_at < sqlc.arg(to_ts)
GROUP BY ol.item_id, ol.item_name_snapshot
ORDER BY gross_minor DESC, qty DESC, item_name;

-- name: ReportWaiterCallsByWaiter :many
-- Per-waiter call breakdown (FLAG-21). Only calls that were accepted have a waiter; unaccepted calls
-- have no accepted_by and are excluded here (they still count in the headline ReportWaiterCalls).
-- avg_response_seconds is per waiter. Ordered by volume handled.
SELECT
    c.accepted_by                                                                 AS waiter_id,
    coalesce(u.name, '')                                                          AS waiter_name,
    count(*)                                                                      AS calls,
    count(*) FILTER (WHERE c.status = 'done')                                     AS completed,
    coalesce(avg(EXTRACT(EPOCH FROM (c.accepted_at - c.created_at))), 0)::float8   AS avg_response_seconds
FROM calls c
LEFT JOIN users u ON u.id = c.accepted_by
WHERE c.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR c.branch_id = sqlc.narg(branch_id))
  AND c.accepted_by IS NOT NULL
  AND c.created_at >= sqlc.arg(from_ts) AND c.created_at < sqlc.arg(to_ts)
GROUP BY c.accepted_by, u.name
ORDER BY calls DESC, waiter_name;

-- name: ReportWaiterCallsByReason :many
-- Per-reason call breakdown (FLAG-21). reason_id may be NULL (guest didn't pick a reason); those
-- roll up into one NULL bucket the caller labels "Unspecified".
SELECT
    c.reason_id                                   AS reason_id,
    coalesce(cr.label, '')                        AS reason_label,
    count(*)                                       AS calls,
    count(*) FILTER (WHERE c.status = 'done')      AS completed
FROM calls c
LEFT JOIN call_reasons cr ON cr.id = c.reason_id
WHERE c.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR c.branch_id = sqlc.narg(branch_id))
  AND c.created_at >= sqlc.arg(from_ts) AND c.created_at < sqlc.arg(to_ts)
GROUP BY c.reason_id, cr.label
ORDER BY calls DESC;
