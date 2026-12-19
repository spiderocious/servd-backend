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

-- name: MarkPaymentSuccessful :one
UPDATE payments SET status = 'successful', provider_ref = COALESCE(provider_ref, sqlc.narg(provider_ref)),
    fee_minor = sqlc.arg(fee_minor), paid_at = now()
WHERE id = sqlc.arg(id) AND status = 'pending'
RETURNING *;

-- name: MarkPaymentFailed :one
UPDATE payments SET status = 'failed'
WHERE id = sqlc.arg(id) AND status = 'pending'
RETURNING *;

-- name: SetPaymentRefundStatus :exec
UPDATE payments SET status = sqlc.arg(status) WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: ListPaymentsForOrder :many
SELECT * FROM payments WHERE order_id = $1 ORDER BY created_at;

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
