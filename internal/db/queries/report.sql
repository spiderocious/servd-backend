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
