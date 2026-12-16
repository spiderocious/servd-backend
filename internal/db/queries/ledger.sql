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

-- name: BusinessBalancesByKind :many
-- All of a business's account balances in one read (the Finance/Payouts views).
SELECT a.kind,
       COALESCE(SUM(CASE WHEN l.direction = 'debit' THEN l.amount_minor ELSE -l.amount_minor END), 0)::bigint AS balance
FROM ledger_accounts a
LEFT JOIN ledger_lines l ON l.account_id = a.id
WHERE a.business_id = $1
GROUP BY a.kind;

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
