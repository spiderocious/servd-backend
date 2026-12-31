-- Payment queries (RFC §3f.i, §6b). The payment module orchestrates pending→charge→capture; the
-- ledger post + order payment-state flip happen in the same tx as the status change.

-- name: CreatePayment :one
INSERT INTO payments (ref, business_id, order_id, subscription_id, provider, provider_ref, method,
                      amount_minor, fee_minor, currency, status, channel, hosted_url)
VALUES (sqlc.arg(ref), sqlc.arg(business_id), sqlc.narg(order_id), sqlc.narg(subscription_id),
        sqlc.arg(provider), sqlc.narg(provider_ref), sqlc.arg(method), sqlc.arg(amount_minor),
        sqlc.arg(fee_minor), sqlc.arg(currency), sqlc.arg(status), sqlc.narg(channel), sqlc.narg(hosted_url))
RETURNING *;

-- name: GetPayment :one
SELECT * FROM payments WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: GetPaymentForUpdate :one
-- Row-locked payment fetch for the refund path (BUG-03): the refund tx locks the payment row, then
-- sums prior refunds under the lock, so two concurrent equal-amount refunds serialise and the
-- cumulative-refund ceiling is enforced race-free.
SELECT * FROM payments WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) FOR UPDATE;

-- name: GetPaymentByRef :one
SELECT * FROM payments WHERE ref = $1;

-- name: GetPaymentByProviderRef :one
SELECT * FROM payments WHERE provider = sqlc.arg(provider) AND provider_ref = sqlc.arg(provider_ref);

-- name: SetPaymentProviderRef :exec
UPDATE payments SET provider_ref = sqlc.arg(provider_ref), hosted_url = sqlc.narg(hosted_url)
WHERE id = sqlc.arg(id);

-- name: SetPaymentChargeRef :exec
-- The Bachs refund charge id ("ch_..."), captured on verify/webhook (sprint 016). Deliberately NOT
-- COALESCEd like provider_ref: this column has nothing earlier to protect, and a later event
-- overwriting it with the same value is harmless.
UPDATE payments SET charge_ref = sqlc.arg(charge_ref) WHERE id = sqlc.arg(id);

-- name: MarkPaymentSuccessful :one
-- #18: also persists the method detail the provider reported (card brand/last-4, sending bank, USSD
-- code). COALESCE keeps any value already stored if a later replay carries none, so the detail is
-- never wiped by a thinner event.
UPDATE payments SET status = 'successful', provider_ref = COALESCE(provider_ref, sqlc.narg(provider_ref)),
    fee_minor = sqlc.arg(fee_minor), paid_at = now(),
    card_brand = COALESCE(sqlc.narg(card_brand), card_brand),
    card_last4 = COALESCE(sqlc.narg(card_last4), card_last4),
    bank_name  = COALESCE(sqlc.narg(bank_name),  bank_name),
    ussd_code  = COALESCE(sqlc.narg(ussd_code),  ussd_code)
WHERE id = sqlc.arg(id) AND status = 'pending'
RETURNING *;

-- name: MarkPaymentFailed :one
UPDATE payments SET status = 'failed'
WHERE id = sqlc.arg(id) AND status = 'pending'
RETURNING *;

-- name: SetPaymentRefundStatus :exec
UPDATE payments SET status = sqlc.arg(status) WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: ListPaymentsForOrder :many
-- Tenant-scoped (F-021): an order id alone must never reveal another business's payments.
SELECT * FROM payments WHERE business_id = sqlc.arg(business_id) AND order_id = sqlc.arg(order_id) ORDER BY created_at;

-- name: ListPaymentsForBranchBusiness :many
SELECT * FROM payments WHERE business_id = sqlc.arg(business_id) ORDER BY created_at DESC LIMIT sqlc.arg(lim);

-- name: GetPaymentByID :one
-- System reconcile fetch (NOT tenant-scoped): the worker reconcile pass and the on-demand verify
-- path resolve a payment by id alone to re-check it against the provider. Tenant scoping is enforced
-- at the API boundary before this is reached; the reconciler is a trusted system job.
SELECT * FROM payments WHERE id = $1;

-- name: ListPendingPaymentsToReconcile :many
-- The poll-first reconcile backstop: pending payments that have a provider ref (so there is
-- something to verify) and were created before the cutoff, oldest first. The Redis poll schedule
-- drives the tight cadence; this query is the self-healing net that catches anything the schedule
-- lost (a worker restart, a dropped schedule entry).
SELECT * FROM payments
WHERE status = 'pending' AND provider_ref IS NOT NULL AND created_at < sqlc.arg(older_than)
ORDER BY created_at
LIMIT sqlc.arg(lim);

-- name: ListOrderLinesForPayment :many
-- #19: the order lines behind a payment, so a refund can be apportioned across them. Read inside the
-- refund tx (the payment module owns the refund record; this is a read of the order's lines purely to
-- build the financial attribution). item_id/name_snapshot/qty/line_total feed the apportionment.
SELECT ol.id, ol.item_id, ol.item_name_snapshot, ol.qty, ol.line_total_minor
FROM order_lines ol
JOIN payments p ON p.order_id = ol.order_id
WHERE p.id = sqlc.arg(payment_id)
ORDER BY ol.line_total_minor DESC, ol.created_at;

-- name: InsertRefundLine :exec
-- #19: one apportioned refund line.
INSERT INTO refund_lines (refund_id, payment_id, order_id, order_line_id, item_id, item_name_snapshot, qty, amount_minor)
VALUES (sqlc.arg(refund_id), sqlc.arg(payment_id), sqlc.narg(order_id), sqlc.arg(order_line_id),
        sqlc.arg(item_id), sqlc.arg(item_name_snapshot), sqlc.arg(qty), sqlc.arg(amount_minor));

-- name: DeleteRefundLines :exec
-- Undo the per-item refund attribution when the provider refused the refund after the ledger posted.
DELETE FROM refund_lines WHERE refund_id = sqlc.arg(refund_id);

-- name: InsertRefundRequest :one
INSERT INTO refund_requests (business_id, payment_id, amount_minor, reason, requested_by)
VALUES ($1, $2, sqlc.narg(amount_minor), sqlc.narg(reason), $3)
RETURNING *;

-- name: ListRefundRequests :many
SELECT * FROM refund_requests WHERE business_id = $1 AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status)::text)
ORDER BY created_at DESC LIMIT 100;

-- name: GetRefundRequest :one
SELECT * FROM refund_requests WHERE id = $1 AND business_id = $2;

-- name: DecideRefundRequest :one
UPDATE refund_requests SET status = $3, decided_by = $4, decided_at = now()
WHERE id = $1 AND business_id = $2 AND status = 'pending'
RETURNING *;
