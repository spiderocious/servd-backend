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

-- name: ReportPaymentItems :many
-- #18 itemized payments: one row per payment over the window, newest first, for the owner's
-- Payments history table. Distinct from ReportPaymentsByMethod (the 4 summary cards) — this is the
-- line-by-line list. Includes every status (successful | refunded | failed | partial | pending) so
-- the history is truthful; the caller can narrow with the optional status filter. `channel` is the
-- coarse provider channel (CARD | BANK_TRANSFER | …). #18: card_brand/card_last4/bank_name/ussd_code
-- are the masked method detail the provider reported on capture (nullable — a provider that reported
-- none, or a cash payment, leaves them null); the view builds a rich methodLabel from them when
-- present and falls back to method + channel otherwise.
SELECT
    p.id,
    p.ref,
    p.order_id,
    o.ref           AS order_ref,
    p.method,
    p.channel,
    p.provider,
    p.amount_minor,
    p.fee_minor,
    p.currency,
    p.status,
    p.card_brand,
    p.card_last4,
    p.bank_name,
    p.ussd_code,
    p.created_at,
    p.paid_at
FROM payments p
LEFT JOIN orders o ON o.id = p.order_id
WHERE p.business_id = sqlc.arg(business_id)
  AND p.created_at >= sqlc.arg(from_ts) AND p.created_at < sqlc.arg(to_ts)
  AND (sqlc.narg(status)::text IS NULL OR p.status = sqlc.narg(status))
ORDER BY p.created_at DESC, p.id DESC
LIMIT sqlc.arg(row_limit);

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

-- name: ReportPrepTime :one
-- Kitchen prep-time metrics (honest "average prep time"). A ticket's prep time is ready_at -
-- started_at (seconds), counted only for tickets that reached 'ready' with both timestamps set.
-- Windowed on new_at (when the ticket landed in the kitchen), matching how orders window on
-- placed_at. ready_tickets is the sample size behind the average; avg is 0 when there is none.
SELECT
    count(*) FILTER (WHERE status = 'ready' AND ready_at IS NOT NULL AND started_at IS NOT NULL) AS ready_tickets,
    coalesce(avg(EXTRACT(EPOCH FROM (ready_at - started_at)))
             FILTER (WHERE ready_at IS NOT NULL AND started_at IS NOT NULL), 0)::float8          AS avg_prep_seconds
FROM tickets
WHERE business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR branch_id = sqlc.narg(branch_id))
  AND new_at >= sqlc.arg(from_ts) AND new_at < sqlc.arg(to_ts);

-- name: ReportSalesByItem :many
-- Per-item sales breakdown (FLAG-21: top/lowest-selling items). Groups paid orders' lines by the
-- item, using the name SNAPSHOT (so a renamed/deleted item still reads correctly). qty is units
-- sold; gross is the summed line totals (minor units). Ordered best-selling first by revenue; the
-- caller slices the head for "top" and the tail for "lowest". Scoped via the parent order so branch
-- + window + paid-state all live on orders, matching the other roll-ups.
-- #17: each row also carries the item's CURRENT category (id + name) so the Reports screen can group
-- or filter item sales by category. The line itself has no category snapshot, so this is the item's
-- category today (LEFT JOIN via the soft item_id → items → categories): an item deleted since the
-- sale, or one whose category changed, reflects its current state, and a vanished item reads null.
SELECT
    ol.item_id                                   AS item_id,
    ol.item_name_snapshot                        AS item_name,
    i.category_id                                AS category_id,
    c.name                                       AS category_name,
    coalesce(sum(ol.qty), 0)::bigint             AS qty,
    count(DISTINCT ol.order_id)                  AS orders,
    coalesce(sum(ol.line_total_minor), 0)::bigint AS gross_minor
FROM order_lines ol
JOIN orders o ON o.id = ol.order_id
LEFT JOIN items i ON i.id = ol.item_id
LEFT JOIN categories c ON c.id = i.category_id
WHERE o.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR o.branch_id = sqlc.narg(branch_id))
  AND o.payment_state = 'paid'
  AND o.placed_at >= sqlc.arg(from_ts) AND o.placed_at < sqlc.arg(to_ts)
GROUP BY ol.item_id, ol.item_name_snapshot, i.category_id, c.name
ORDER BY gross_minor DESC, qty DESC, item_name;

-- name: ReportWaiterCallsByWaiter :many
-- Per-waiter call breakdown (FLAG-21). Only calls that were accepted have a waiter; unaccepted calls
-- have no accepted_by and are excluded here (they still count in the headline ReportWaiterCalls).
-- avg_response_seconds is per waiter. Ordered by volume handled.
-- #21: also returns fastest_response_seconds (the waiter's single quickest accept), top_area_name
-- (the area they handled the most calls from) and top_table_label ("most calls from" origin). The
-- two "top" values use correlated subqueries that pick the modal area/table for this waiter in the
-- same window/branch scope; ties break by name/label for a stable answer. NULL when the waiter's
-- calls carried no area/table.
SELECT
    c.accepted_by                                                                 AS waiter_id,
    coalesce(u.name, '')                                                          AS waiter_name,
    count(*)                                                                      AS calls,
    count(*) FILTER (WHERE c.status = 'done')                                     AS completed,
    coalesce(avg(EXTRACT(EPOCH FROM (c.accepted_at - c.created_at))), 0)::float8   AS avg_response_seconds,
    coalesce(min(EXTRACT(EPOCH FROM (c.accepted_at - c.created_at))), 0)::float8   AS fastest_response_seconds,
    coalesce((SELECT a.name
       FROM calls c2
       JOIN areas a ON a.id = c2.area_id
      WHERE c2.accepted_by = c.accepted_by
        AND c2.business_id = sqlc.arg(business_id)
        AND (sqlc.narg(branch_id)::uuid IS NULL OR c2.branch_id = sqlc.narg(branch_id))
        AND c2.created_at >= sqlc.arg(from_ts) AND c2.created_at < sqlc.arg(to_ts)
      GROUP BY a.name
      ORDER BY count(*) DESC, a.name
      LIMIT 1), '')::text                                                     AS top_area_name,
    coalesce((SELECT t.label
       FROM calls c3
       JOIN tables t ON t.id = c3.table_id
      WHERE c3.accepted_by = c.accepted_by
        AND c3.business_id = sqlc.arg(business_id)
        AND (sqlc.narg(branch_id)::uuid IS NULL OR c3.branch_id = sqlc.narg(branch_id))
        AND c3.created_at >= sqlc.arg(from_ts) AND c3.created_at < sqlc.arg(to_ts)
      GROUP BY t.label
      ORDER BY count(*) DESC, t.label
      LIMIT 1), '')::text                                                     AS top_table_label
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

-- name: ReportRefundsTotal :one
-- #19: total refunded in the window (sum of attributed refund lines), tenant + branch scoped via the
-- payment's order. Basis is the refund's own time (refund_lines.created_at), not the order's placed
-- time, so it reflects money returned during the window.
SELECT coalesce(sum(rl.amount_minor), 0)::bigint AS refunded_minor
FROM refund_lines rl
JOIN payments p ON p.id = rl.payment_id
LEFT JOIN orders o ON o.id = rl.order_id
WHERE p.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR o.branch_id = sqlc.narg(branch_id))
  AND rl.created_at >= sqlc.arg(from_ts) AND rl.created_at < sqlc.arg(to_ts);

-- name: ReportRefundsByItem :many
-- #19: refunded amount + attributed qty per item in the window (for the sales report's per-item
-- Refunds column). Same scope/basis as ReportRefundsTotal.
SELECT rl.item_id, coalesce(sum(rl.amount_minor), 0)::bigint AS refunded_minor,
       coalesce(sum(rl.qty), 0)::bigint AS refunded_qty
FROM refund_lines rl
JOIN payments p ON p.id = rl.payment_id
LEFT JOIN orders o ON o.id = rl.order_id
WHERE p.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR o.branch_id = sqlc.narg(branch_id))
  AND rl.created_at >= sqlc.arg(from_ts) AND rl.created_at < sqlc.arg(to_ts)
GROUP BY rl.item_id;

-- ── Report export jobs (sprint-013, note-01 #11) ──────────────────────────────────────────────

-- name: CreateReportExportJob :one
-- Enqueue a PDF export (status 'queued'); the worker picks it up off the Redis queue.
INSERT INTO report_export_jobs (business_id, requested_by, report_kind, range_code)
VALUES (sqlc.arg(business_id), sqlc.arg(requested_by), sqlc.arg(report_kind), sqlc.arg(range_code))
RETURNING *;

-- name: GetReportExportJob :one
-- Tenant-scoped fetch for the poll endpoint (cross-tenant yields no row → 403 in the service).
SELECT * FROM report_export_jobs
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: GetReportExportJobForWorker :one
-- Worker fetch by id alone (the queue payload is trusted; it carries the business_id for rendering).
SELECT * FROM report_export_jobs WHERE id = sqlc.arg(id);

-- name: ListReportExportJobs :many
-- A business's recent exports, newest first (export history).
SELECT * FROM report_export_jobs
WHERE business_id = sqlc.arg(business_id)
ORDER BY requested_at DESC
LIMIT sqlc.arg(row_limit);

-- name: MarkReportExportProcessing :exec
UPDATE report_export_jobs SET status = 'processing'
WHERE id = sqlc.arg(id) AND status = 'queued';

-- name: MarkReportExportReady :exec
UPDATE report_export_jobs
SET status = 'ready', blob_ref = sqlc.arg(blob_ref), download_url = sqlc.arg(download_url),
    completed_at = now()
WHERE id = sqlc.arg(id);

-- name: MarkReportExportFailed :exec
UPDATE report_export_jobs
SET status = 'failed', error_code = sqlc.arg(error_code), completed_at = now()
WHERE id = sqlc.arg(id);
