-- Partner payouts (sprint 019 F2). Partner-keyed mirror of the business payout queries: accounts,
-- payout requests, PIN, and the 24h account cooldown. The money movement itself goes through the
-- wallet engine (owner_type='partner'); these queries own the partner payout bookkeeping.

-- name: CreatePartnerPayoutAccount :one
INSERT INTO partner_payout_accounts (partner_id, bank_code, account_number, account_name, verified, is_default)
VALUES (sqlc.arg(partner_id), sqlc.arg(bank_code), sqlc.arg(account_number), sqlc.arg(account_name),
        sqlc.arg(verified), sqlc.arg(is_default))
RETURNING *;

-- name: ListPartnerPayoutAccounts :many
SELECT * FROM partner_payout_accounts WHERE partner_id = sqlc.arg(partner_id) ORDER BY is_default DESC, created_at DESC;

-- name: GetPartnerPayoutAccount :one
SELECT * FROM partner_payout_accounts WHERE id = sqlc.arg(id) AND partner_id = sqlc.arg(partner_id);

-- name: GetDefaultPartnerPayoutAccount :one
SELECT * FROM partner_payout_accounts WHERE partner_id = sqlc.arg(partner_id) AND is_default = true LIMIT 1;

-- name: ClearPartnerDefaultAccounts :exec
UPDATE partner_payout_accounts SET is_default = false, updated_at = now() WHERE partner_id = sqlc.arg(partner_id);

-- name: SetPartnerDefaultAccount :exec
UPDATE partner_payout_accounts SET is_default = true, updated_at = now()
WHERE id = sqlc.arg(id) AND partner_id = sqlc.arg(partner_id);

-- name: CreatePartnerPayout :one
INSERT INTO partner_payouts (partner_id, payout_account_id, amount_minor, currency, status, idempotency_key)
VALUES (sqlc.arg(partner_id), sqlc.narg(payout_account_id), sqlc.arg(amount_minor), sqlc.arg(currency),
        sqlc.arg(status), sqlc.arg(idempotency_key))
RETURNING *;

-- name: ListPartnerPayouts :many
-- Payout history with the destination account joined (bank + account number, masked in the mapper).
-- A payout whose account was later deleted keeps showing (LEFT JOIN → empty bank/number).
SELECT
    p.id,
    p.amount_minor,
    p.currency,
    p.status,
    p.provider_ref,
    p.created_at,
    p.completed_at,
    COALESCE(a.bank_code, '')::text      AS account_bank_code,
    COALESCE(a.account_number, '')::text AS account_number
FROM partner_payouts p
LEFT JOIN partner_payout_accounts a ON a.id = p.payout_account_id
WHERE p.partner_id = sqlc.arg(partner_id)
ORDER BY p.created_at DESC
LIMIT sqlc.arg(lim);

-- name: GetPartnerPayout :one
SELECT * FROM partner_payouts WHERE id = sqlc.arg(id) AND partner_id = sqlc.arg(partner_id);

-- name: SetPartnerPayoutProviderRef :exec
UPDATE partner_payouts SET provider_ref = sqlc.arg(provider_ref) WHERE id = sqlc.arg(id);

-- name: MarkPartnerPayoutCompleted :exec
UPDATE partner_payouts SET status = 'completed', provider_ref = sqlc.narg(provider_ref), completed_at = now()
WHERE id = sqlc.arg(id);

-- name: MarkPartnerPayoutFailed :exec
UPDATE partner_payouts SET status = 'failed' WHERE id = sqlc.arg(id);

-- name: GetPartnerPin :one
SELECT pin_hash FROM partner_payout_pins WHERE partner_id = sqlc.arg(partner_id);

-- name: GetPartnerPinMeta :one
-- For the Settings PIN row: whether a PIN is set and when it last changed.
SELECT changed_at FROM partner_payout_pins WHERE partner_id = sqlc.arg(partner_id);

-- name: UpsertPartnerPin :exec
INSERT INTO partner_payout_pins (partner_id, pin_hash, changed_at)
VALUES (sqlc.arg(partner_id), sqlc.arg(pin_hash), now())
ON CONFLICT (partner_id) DO UPDATE SET pin_hash = EXCLUDED.pin_hash, changed_at = now();

-- name: TouchPartnerCooldown :exec
INSERT INTO partner_payout_cooldowns (partner_id, default_changed_at)
VALUES (sqlc.arg(partner_id), now())
ON CONFLICT (partner_id) DO UPDATE SET default_changed_at = now();

-- name: GetPartnerCooldown :one
SELECT default_changed_at FROM partner_payout_cooldowns WHERE partner_id = sqlc.arg(partner_id);

-- name: GetPartnerAutoPayout :one
SELECT enabled, frequency, min_amount_minor, alerts_enabled, last_period FROM partner_autopayout WHERE partner_id = sqlc.arg(partner_id);

-- name: UpsertPartnerAutoPayout :exec
INSERT INTO partner_autopayout (partner_id, enabled, frequency, min_amount_minor, alerts_enabled, updated_at)
VALUES (sqlc.arg(partner_id), sqlc.arg(enabled), sqlc.arg(frequency), sqlc.arg(min_amount_minor), sqlc.arg(alerts_enabled), now())
ON CONFLICT (partner_id) DO UPDATE SET enabled = EXCLUDED.enabled, frequency = EXCLUDED.frequency,
  min_amount_minor = EXCLUDED.min_amount_minor, alerts_enabled = EXCLUDED.alerts_enabled, updated_at = now();

-- name: MarkPartnerAutoPayoutRan :exec
UPDATE partner_autopayout SET last_period = sqlc.arg(last_period), updated_at = now() WHERE partner_id = sqlc.arg(partner_id);

-- name: ListPartnerAutoPayoutsDue :many
-- Partners with automatic payouts on, whose last run wasn't this period.
SELECT partner_id, frequency, min_amount_minor FROM partner_autopayout
WHERE enabled = true AND last_period <> sqlc.arg(period);
