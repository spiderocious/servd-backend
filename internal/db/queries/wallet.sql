-- Wallet queries (sprint 015). The wallet module owns the generalised double-entry ledger: every
-- money move is a balanced journal post between wallets. Balances are SUM-over-lines views, never a
-- stored column. owner_id is nullable (platform singletons), so the get-or-create uses NULLS NOT
-- DISTINCT semantics via two queries (one for a concrete owner, one for the platform singleton).

-- name: NextWalletAccountSeq :one
-- The 8-digit running number inside a minted account number. Called once per new wallet.
SELECT nextval('wallet_account_seq')::bigint AS seq;

-- name: InsertWallet :one
-- Create a wallet with its minted servd_account_no. The caller computes the number (band + seq + Luhn).
INSERT INTO wallets (owner_type, owner_id, kind, type, currency, servd_account_no, scheme, limits, metadata)
VALUES (sqlc.arg(owner_type), sqlc.narg(owner_id), sqlc.arg(kind), sqlc.arg(type),
        sqlc.arg(currency), sqlc.arg(servd_account_no), sqlc.arg(scheme), sqlc.arg(limits), sqlc.arg(metadata))
RETURNING *;

-- name: GetBusinessWallet :one
-- Fetch a concrete-owner wallet (business/branch) by owner+kind+currency.
SELECT * FROM wallets
WHERE owner_type = sqlc.arg(owner_type) AND owner_id = sqlc.arg(owner_id)
  AND kind = sqlc.arg(kind) AND currency = sqlc.arg(currency);

-- name: GetPlatformWallet :one
-- Fetch a platform singleton (owner_id IS NULL) by kind+currency.
SELECT * FROM wallets
WHERE owner_type = 'platform' AND owner_id IS NULL
  AND kind = sqlc.arg(kind) AND currency = sqlc.arg(currency);

-- name: GetWalletByID :one
SELECT * FROM wallets WHERE id = $1;

-- name: GetWalletByAccountNo :one
SELECT * FROM wallets WHERE servd_account_no = $1;

-- name: ListWalletsForOwner :many
-- Every wallet an owner holds (the owner's Finance view; a business reads its available/pending/cash).
SELECT * FROM wallets
WHERE owner_type = sqlc.arg(owner_type) AND owner_id = sqlc.arg(owner_id)
ORDER BY kind;

-- name: ListPlatformWallets :many
-- All of Servd's own wallets (the admin money overview).
SELECT * FROM wallets WHERE owner_type = 'platform' AND owner_id IS NULL ORDER BY kind;

-- name: SetWalletStatus :one
-- Freeze / unfreeze a wallet (admin). Does not touch history.
UPDATE wallets SET status = sqlc.arg(status), updated_at = now() WHERE id = sqlc.arg(id) RETURNING *;

-- name: SetWalletScheme :one
-- Replace a wallet's scheme jsonb (e.g. the owner turning on auto-payout). Whole-document set.
UPDATE wallets SET scheme = sqlc.arg(scheme), updated_at = now() WHERE id = sqlc.arg(id) RETURNING *;

-- ===== journals + lines (the post path) =====

-- name: GetWalletJournalByBizKey :one
-- Idempotency for a business-scoped post: a prior journal with this (business, key) wins.
SELECT * FROM journals WHERE business_id = sqlc.arg(business_id) AND idempotency_key = sqlc.arg(idempotency_key);

-- name: GetWalletJournalByPlatformKey :one
-- Idempotency for a platform-only post (business_id IS NULL): a prior journal with this key wins.
SELECT * FROM journals WHERE business_id IS NULL AND idempotency_key = sqlc.arg(idempotency_key);

-- name: CreateWalletJournal :one
INSERT INTO journals (business_id, kind, idempotency_key, currency, memo, order_id, payment_id)
VALUES (sqlc.narg(business_id), sqlc.arg(kind), sqlc.arg(idempotency_key), sqlc.arg(currency),
        sqlc.narg(memo), sqlc.narg(order_id), sqlc.narg(payment_id))
RETURNING *;

-- name: CreateWalletLine :one
INSERT INTO lines (journal_id, wallet_id, direction, amount_minor)
VALUES (sqlc.arg(journal_id), sqlc.arg(wallet_id), sqlc.arg(direction), sqlc.arg(amount_minor))
RETURNING *;

-- name: ListLinesForWalletJournal :many
SELECT * FROM lines WHERE journal_id = $1 ORDER BY created_at;

-- ===== balances (SUM-over-lines) =====

-- name: WalletBalanceMinor :one
-- Signed balance of ONE wallet: debit adds, credit subtracts. NULL (no lines) → 0. The caller
-- interprets the sign per wallet kind (a credit-grown 'available' comes back <=0; negate to present).
SELECT COALESCE(SUM(CASE WHEN direction = 'debit' THEN amount_minor ELSE -amount_minor END), 0)::bigint AS balance
FROM lines WHERE wallet_id = $1;

-- name: WalletBalanceMinorInTx :one
-- Balance of a wallet computed in the CALLER's tx (so a solvency check and the debit it guards see one
-- snapshot). Pair with LockWallet in the same tx to serialise concurrent holds on one wallet.
SELECT COALESCE(SUM(CASE WHEN l.direction = 'debit' THEN l.amount_minor ELSE -l.amount_minor END), 0)::bigint AS balance
FROM wallets w LEFT JOIN lines l ON l.wallet_id = w.id
WHERE w.id = sqlc.arg(wallet_id);

-- name: OwnerWalletBalanceInTx :one
-- Signed in-tx balance of an owner's wallet of a kind, by (owner_type, owner_id, kind, currency) —
-- the direct replacement for the old AvailableBalanceMinor the payout solvency check uses, so it
-- needn't resolve a wallet id first. Credit-grown kinds come back ≤0; the caller negates. 0 when the
-- wallet doesn't exist yet.
SELECT COALESCE(SUM(CASE WHEN l.direction = 'debit' THEN l.amount_minor ELSE -l.amount_minor END), 0)::bigint AS balance
FROM wallets w LEFT JOIN lines l ON l.wallet_id = w.id
WHERE w.owner_type = sqlc.arg(owner_type) AND w.owner_id = sqlc.arg(owner_id)
  AND w.kind = sqlc.arg(kind) AND w.currency = sqlc.arg(currency);

-- name: LockOwnerWallet :exec
-- Advisory lock on an owner's wallet of a kind (by a deterministic key), so the payout solvency check
-- and its debit serialise even before the wallet row id is known. Keyed on owner+kind+currency text.
SELECT pg_advisory_xact_lock(hashtextextended(
  sqlc.arg(owner_type)::text || ':' || sqlc.arg(owner_id)::text || ':' || sqlc.arg(kind)::text || ':' || sqlc.arg(currency)::text, 0));

-- name: LockWallet :exec
-- Transaction-scoped advisory lock keyed on a wallet id, so two concurrent holds on the same wallet
-- serialise (the overdraw guard). Mirrors the old LockBusinessLedger; keyed on the wallet not the
-- business, so holds on different wallets of one business don't contend needlessly.
SELECT pg_advisory_xact_lock(hashtextextended(sqlc.arg(wallet_id)::text, 0));

-- name: ListWalletJournalFeed :many
-- The admin wallet-detail feed: every line that touched a wallet, newest first, with its journal's
-- kind/memo/ref and a per-line signed delta (positive = into the wallet in presentation terms depends
-- on the kind; the caller renders). Keyset by created_at+id for stable pagination.
SELECT l.id AS line_id, l.direction, l.amount_minor, l.created_at,
       j.id AS journal_id, j.kind AS journal_kind, j.memo, j.order_id, j.payment_id
FROM lines l JOIN journals j ON j.id = l.journal_id
WHERE l.wallet_id = sqlc.arg(wallet_id)
ORDER BY l.created_at DESC, l.id DESC
LIMIT sqlc.arg(row_limit);

-- name: WalletImbalanceCount :one
-- Count of journals whose lines don't sum to zero (debits != credits). Must always be 0; the worker
-- publishes it to the servd_wallet_imbalance gauge. The invariant that keeps the books honest.
SELECT COUNT(*)::bigint FROM (
    SELECT j.id FROM journals j JOIN lines l ON l.journal_id = j.id
    GROUP BY j.id
    HAVING SUM(CASE WHEN l.direction = 'debit' THEN l.amount_minor ELSE -l.amount_minor END) <> 0
) bad;

-- name: SumRefundedMinorForWalletPayment :one
-- Total GROSS minor units actually refunded for a payment, for the cumulative over-refund ceiling: what the
-- refund journals credited back to the payer (platform external), minus what a reversal journal took back out
-- when the provider refused that refund. (It used to sum the business net debits of refund journals only:
-- that excluded the fee/VAT share, so the ceiling could be exceeded, and it never netted a refused refund,
-- so one provider failure blocked later legitimate refunds. QA 2026-12-31.)
SELECT COALESCE(SUM(CASE
    WHEN j.kind = 'refund'   AND l.direction = 'credit' THEN l.amount_minor
    WHEN j.kind = 'reversal' AND l.direction = 'debit'  THEN -l.amount_minor
    ELSE 0 END), 0)::bigint AS refunded
FROM journals j
JOIN lines l ON l.journal_id = j.id
JOIN wallets w ON w.id = l.wallet_id
WHERE j.payment_id = sqlc.arg(payment_id)
  AND w.owner_type = 'platform'
  AND w.kind = 'external';

-- name: ListAutoPayoutWallets :many
-- Business available wallets whose scheme turns automatic payouts ON (sprint 015 §8/§9). The worker
-- reads these, and for each creates a payout through the normal payout path for the sweepable balance.
-- Returns the wallet + its scheme so the caller can read the account/min-amount; filtering on
-- enabled=true is done in SQL so a disabled wallet never reaches the worker.
SELECT w.id AS wallet_id, w.owner_id AS business_id, w.currency, w.scheme,
       COALESCE(SUM(CASE WHEN l.direction = 'debit' THEN l.amount_minor ELSE -l.amount_minor END), 0)::bigint AS signed_balance
FROM wallets w LEFT JOIN lines l ON l.wallet_id = w.id
WHERE w.owner_type = 'business' AND w.kind = 'available' AND w.status = 'active'
  AND (w.scheme -> 'auto_payout' ->> 'enabled')::boolean IS TRUE
GROUP BY w.id, w.owner_id, w.currency, w.scheme;

-- name: SetWalletAutoPayoutLastPeriod :exec
-- Once-per-period guard for automatic payouts: stamps the Lagos day a payout was created for.
UPDATE wallets
SET scheme = jsonb_set(scheme, '{auto_payout,last_period}', to_jsonb(@period::text), true), updated_at = now()
WHERE id = @wallet_id AND scheme ? 'auto_payout';

-- ===== settlement sweep (sprint 015 §8) =====

-- name: PendingToSweep :many
-- Business 'pending' wallets that have matured card funds to clear to 'available'. The sweepable
-- amount per wallet = (all CREDITS into pending whose journal is older than the cutoff) minus (ALL
-- DEBITS ever taken out of pending — prior sweeps + refunds). Flooring the difference at > 0 gives
-- "money that has sat in pending past its window and hasn't already left". Because every debit (sweep
-- or refund) is subtracted, a wallet can never be swept twice for the same money even though the
-- credit side filters on the cutoff. cutoff = now - the card clearing window; the worker posts a
-- settlement journal (Debit pending / Credit available) for each row, idempotent per sweep window.
SELECT w.id AS wallet_id, w.owner_id AS business_id, w.currency,
       (COALESCE(SUM(CASE WHEN l.direction='credit' AND j.created_at < sqlc.arg(cutoff) THEN l.amount_minor ELSE 0 END), 0)
        - COALESCE(SUM(CASE WHEN l.direction='debit' THEN l.amount_minor ELSE 0 END), 0))::bigint AS matured_minor
FROM wallets w
JOIN lines l ON l.wallet_id = w.id
JOIN journals j ON j.id = l.journal_id
WHERE w.owner_type='business' AND w.kind='pending' AND w.status='active'
GROUP BY w.id, w.owner_id, w.currency
HAVING (COALESCE(SUM(CASE WHEN l.direction='credit' AND j.created_at < sqlc.arg(cutoff) THEN l.amount_minor ELSE 0 END), 0)
        - COALESCE(SUM(CASE WHEN l.direction='debit' THEN l.amount_minor ELSE 0 END), 0)) > 0
LIMIT sqlc.arg(row_limit);
