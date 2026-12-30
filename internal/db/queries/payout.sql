-- Payout queries (RFC §6h). A payout is REQUESTED, APPROVED by a manager, then EXECUTED via the
-- provider Transfer with a verify-before-retry on the provider_ref. The available→payout ledger
-- post happens in the same tx that flips the payout to processing.

-- ===== payout accounts =====

-- name: CreatePayoutAccount :one
INSERT INTO payout_accounts (business_id, bank_code, account_number, account_name, verified, is_default, usable_from, provider_destination_id)
VALUES (sqlc.arg(business_id), sqlc.arg(bank_code), sqlc.arg(account_number), sqlc.arg(account_name),
        sqlc.arg(verified), sqlc.arg(is_default), sqlc.arg(usable_from), sqlc.narg(provider_destination_id))
RETURNING *;

-- name: GetPayoutAccount :one
SELECT * FROM payout_accounts WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: GetDefaultPayoutAccount :one
SELECT * FROM payout_accounts WHERE business_id = sqlc.arg(business_id) AND is_default = true LIMIT 1;

-- name: ListPayoutAccounts :many
SELECT * FROM payout_accounts WHERE business_id = sqlc.arg(business_id) ORDER BY created_at DESC;

-- name: ClearDefaultPayoutAccounts :exec
UPDATE payout_accounts SET is_default = false, updated_at = now() WHERE business_id = sqlc.arg(business_id);

-- name: SetPayoutAccountDefault :one
UPDATE payout_accounts SET is_default = true, updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- ===== payouts =====

-- name: CreatePayout :one
INSERT INTO payouts (business_id, payout_account_id, amount_minor, currency, status,
                     idempotency_key, requested_by, note)
VALUES (sqlc.arg(business_id), sqlc.narg(payout_account_id), sqlc.arg(amount_minor),
        sqlc.arg(currency), sqlc.arg(status), sqlc.arg(idempotency_key), sqlc.narg(requested_by), sqlc.narg(note))
RETURNING *;

-- name: GetPayout :one
SELECT * FROM payouts WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: GetPayoutByKey :one
SELECT * FROM payouts WHERE business_id = sqlc.arg(business_id) AND idempotency_key = sqlc.arg(idempotency_key);

-- name: ApprovePayout :one
UPDATE payouts
SET status = 'approved', approved_by = sqlc.narg(approved_by), approved_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status = 'requested'
RETURNING *;

-- name: RejectPayout :one
UPDATE payouts
SET status = 'rejected', approved_by = sqlc.narg(approved_by), approved_at = now(),
    failure_reason = sqlc.narg(failure_reason)
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status = 'requested'
RETURNING *;

-- name: MarkPayoutProcessing :one
UPDATE payouts
SET status = 'processing', provider_ref = COALESCE(sqlc.narg(provider_ref), provider_ref)
WHERE id = sqlc.arg(id) AND status = 'approved'
RETURNING *;

-- name: RequeueFailedPayout :one
-- Admin money-ops re-queue (RFC §7d.iii): a FAILED payout had its ledger hold reversed, so the
-- funds are available again; flipping it back to 'approved' lets the worker re-execute it (re-hold
-- + re-transfer). Only a failed payout is re-queable; the status guard makes it idempotent.
UPDATE payouts
SET status = 'approved', failure_reason = NULL, provider_ref = NULL
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status = 'failed'
RETURNING *;

-- name: SetPayoutProviderRef :exec
UPDATE payouts SET provider_ref = sqlc.arg(provider_ref) WHERE id = sqlc.arg(id);

-- name: MarkPayoutCompleted :one
UPDATE payouts
SET status = 'completed', provider_ref = COALESCE(sqlc.narg(provider_ref), provider_ref),
    receipt_pdf = COALESCE(sqlc.narg(receipt_pdf), receipt_pdf), completed_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: MarkPayoutFailed :one
UPDATE payouts
SET status = 'failed', failure_reason = sqlc.narg(failure_reason)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: FailApprovedPayout :one
-- Guarded approved→failed transition used by the execution solvency check (BUG-06): when the hold
-- would overdraw `available`, the payout is failed WITHOUT posting a ledger hold, inside the same
-- tx as the solvency read (under the business advisory lock). The status guard makes it a no-op on
-- any non-approved payout, so it can never clobber a payout a sibling worker already moved to
-- 'processing' (and that DID post a hold).
UPDATE payouts
SET status = 'failed', failure_reason = sqlc.narg(failure_reason)
WHERE id = sqlc.arg(id) AND status = 'approved'
RETURNING *;

-- name: ListPayouts :many
SELECT * FROM payouts WHERE business_id = sqlc.arg(business_id)
ORDER BY created_at DESC LIMIT sqlc.arg(lim);

-- name: ListApprovedPayouts :many
-- The payout worker's selector: approved payouts awaiting execution.
SELECT * FROM payouts WHERE status = 'approved' ORDER BY created_at LIMIT sqlc.arg(lim);

-- name: ListProcessingPayouts :many
-- Verify-before-retry: processing payouts whose provider state must be re-checked.
SELECT * FROM payouts WHERE status = 'processing' ORDER BY created_at LIMIT sqlc.arg(lim);

-- ===== payout PIN (C-08) =====

-- name: GetPayoutPin :one
SELECT * FROM payout_pins WHERE business_id = sqlc.arg(business_id);

-- name: UpsertPayoutPin :one
INSERT INTO payout_pins (business_id, pin_hash, changed_at)
VALUES (sqlc.arg(business_id), sqlc.arg(pin_hash), now())
ON CONFLICT (business_id) DO UPDATE SET pin_hash = EXCLUDED.pin_hash, changed_at = now()
RETURNING *;

-- name: UserNamesByIDs :many
-- Display names for the "Requested by" column (one read per list page).
SELECT id, name FROM users WHERE business_id = sqlc.arg(business_id) AND id = ANY(sqlc.arg(ids)::text[]::uuid[]);

-- name: ManagersCanRequestPayouts :one
-- The business's "Managers can request payouts" preference (default ON when never saved).
SELECT COALESCE((SELECT (settings ->> 'managersCanRequestPayouts')::boolean FROM business_settings WHERE business_id = sqlc.arg(business_id)), true)::boolean;
