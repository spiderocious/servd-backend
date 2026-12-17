-- Ledger queries (RFC §3f.ii, §6d). All money moves here via balanced journal posts. Balances are
-- SUM-over-lines views, never a stored/updated column.

-- name: EnsureAccount :one
-- Idempotently get-or-create a business account of a kind (the post path calls this for each line's
-- account). ON CONFLICT returns the existing row.
INSERT INTO ledger_accounts (business_id, kind, currency)
VALUES (sqlc.arg(business_id), sqlc.arg(kind), sqlc.arg(currency))
ON CONFLICT (business_id, kind, currency) DO UPDATE SET kind = EXCLUDED.kind
RETURNING *;

-- name: GetAccountByKind :one
SELECT * FROM ledger_accounts WHERE business_id = sqlc.arg(business_id) AND kind = sqlc.arg(kind) AND currency = sqlc.arg(currency);

-- name: CreateJournal :one
INSERT INTO ledger_journals (business_id, kind, idempotency_key, currency, memo, order_id, payment_id)
VALUES (sqlc.arg(business_id), sqlc.arg(kind), sqlc.arg(idempotency_key), sqlc.arg(currency),
        sqlc.narg(memo), sqlc.narg(order_id), sqlc.narg(payment_id))
RETURNING *;

-- name: GetJournalByKey :one
SELECT * FROM ledger_journals WHERE business_id = sqlc.arg(business_id) AND idempotency_key = sqlc.arg(idempotency_key);

-- name: CreateLine :one
INSERT INTO ledger_lines (journal_id, account_id, direction, amount_minor)
VALUES (sqlc.arg(journal_id), sqlc.arg(account_id), sqlc.arg(direction), sqlc.arg(amount_minor))
RETURNING *;

-- name: ListLinesForJournal :many
SELECT * FROM ledger_lines WHERE journal_id = $1 ORDER BY created_at;

-- name: AccountBalanceMinor :one
-- Signed balance of an account: debits add, credits subtract. The caller interprets the sign per
-- account kind. NULL (no lines) coalesces to 0.
SELECT COALESCE(SUM(CASE WHEN direction = 'debit' THEN amount_minor ELSE -amount_minor END), 0)::bigint AS balance
FROM ledger_lines WHERE account_id = $1;

-- name: AvailableBalanceMinor :one
-- Signed balance of a business's account of a kind, computed in the CALLER's transaction (so a
-- solvency check and the debit it guards see the same snapshot). Credit-grown accounts (available)
-- come back ≤0 under the debit-positive convention; the caller negates to get spendable funds.
-- Pair with LockBusinessLedger in the same tx to serialise concurrent holds for one business.
SELECT COALESCE(SUM(CASE WHEN l.direction = 'debit' THEN l.amount_minor ELSE -l.amount_minor END), 0)::bigint AS balance
FROM ledger_accounts a
LEFT JOIN ledger_lines l ON l.account_id = a.id
WHERE a.business_id = sqlc.arg(business_id) AND a.kind = sqlc.arg(kind) AND a.currency = sqlc.arg(currency);

-- name: LockBusinessLedger :exec
-- Transaction-scoped advisory lock keyed on a business id. Taken at the top of a payout hold tx so
-- two concurrent holds for the SAME business serialise: the second waits for the first to commit,
-- then reads the post-debit available balance — closing the TOCTOU that let two approved payouts
-- each pass a stale solvency check and overdraw `available` negative (BUG-06). Released at tx end.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(business_id)::text, 0));

-- name: BusinessBalancesByKind :many
-- All of a business's account balances in one read (the Finance/Payouts views).
SELECT a.kind,
       COALESCE(SUM(CASE WHEN l.direction = 'debit' THEN l.amount_minor ELSE -l.amount_minor END), 0)::bigint AS balance
FROM ledger_accounts a
LEFT JOIN ledger_lines l ON l.account_id = a.id
WHERE a.business_id = $1
GROUP BY a.kind;

-- name: SumRefundedMinorForPayment :one
-- Total already-refunded minor units for a payment: the sum of DEBIT lines on the business's
-- `available` account across that payment's refund journals. Used by the refund path to reject a
-- cumulative over-refund (BUG-03) instead of relying on an amount-folded idempotency key. Runs in
-- the refund tx, after the payment row is locked, so it sees all prior committed refunds.
SELECT COALESCE(SUM(l.amount_minor), 0)::bigint AS refunded
FROM ledger_journals j
JOIN ledger_lines l ON l.journal_id = j.id
JOIN ledger_accounts a ON a.id = l.account_id
WHERE j.payment_id = sqlc.arg(payment_id)
  AND j.kind = 'refund'
  AND a.kind = 'available'
  AND l.direction = 'debit';

-- name: GlobalImbalanceCount :one
-- Count of journals whose lines DON'T sum to zero (debits≠credits). Must always be 0; the worker
-- publishes this to the imbalance gauge (RFC §6d.iii).
SELECT COUNT(*)::bigint FROM (
    SELECT j.id
    FROM ledger_journals j
    JOIN ledger_lines l ON l.journal_id = j.id
    GROUP BY j.id
    HAVING SUM(CASE WHEN l.direction = 'debit' THEN l.amount_minor ELSE -l.amount_minor END) <> 0
) bad;
