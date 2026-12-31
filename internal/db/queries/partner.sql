-- Referral partner product (sprint 019 F2). A partner is its own auth principal (aud:partner). Their
-- earnings live in the wallet ledger (owner_type='partner'); these queries own the partner entity,
-- referral codes, attribution and accrual bookkeeping.

-- name: CreatePartner :one
INSERT INTO partners (email, name, work_description)
VALUES (sqlc.arg(email), sqlc.arg(name), sqlc.arg(work_description))
RETURNING *;

-- name: GetPartner :one
SELECT * FROM partners WHERE id = sqlc.arg(id);

-- name: GetPartnerByEmail :one
SELECT * FROM partners WHERE lower(email) = lower(sqlc.arg(email));

-- name: UpdatePartnerProfile :one
UPDATE partners
SET name = sqlc.arg(name), work_description = sqlc.arg(work_description), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: ClosePartner :exec
UPDATE partners SET status = 'closed', updated_at = now() WHERE id = sqlc.arg(id);

-- name: CreateReferralCode :one
INSERT INTO partner_referral_codes (code, partner_id)
VALUES (sqlc.arg(code), sqlc.arg(partner_id))
RETURNING *;

-- name: GetReferralCode :one
SELECT * FROM partner_referral_codes WHERE code = sqlc.arg(code);

-- name: GetActiveReferralCodeForPartner :one
SELECT * FROM partner_referral_codes WHERE partner_id = sqlc.arg(partner_id)
ORDER BY created_at DESC LIMIT 1;

-- name: AttributeBusinessToPartner :exec
-- Set attribution ONCE (never overwrite an existing one).
UPDATE businesses
SET referred_by_partner_id = sqlc.arg(partner_id)
WHERE id = sqlc.arg(business_id) AND referred_by_partner_id IS NULL;

-- name: ListPartnerRestaurants :many
-- The "Your restaurants" table on the dashboard: businesses this partner brought.
SELECT b.id, b.name, b.created_at
FROM businesses b
WHERE b.referred_by_partner_id = sqlc.arg(partner_id)
ORDER BY b.created_at DESC;

-- name: CountPartnerRestaurants :one
SELECT COUNT(*)::bigint FROM businesses WHERE referred_by_partner_id = sqlc.arg(partner_id);

-- name: GetAccrualConfig :one
SELECT rate_bps, window_months FROM partner_accrual_config WHERE id = 1;

-- name: UpdateAccrualConfig :one
UPDATE partner_accrual_config
SET rate_bps = sqlc.arg(rate_bps), window_months = sqlc.arg(window_months), updated_at = now()
WHERE id = 1
RETURNING rate_bps, window_months;

-- name: RecordAccrual :exec
-- Idempotent: one row per order. ON CONFLICT DO NOTHING means a replay never double-credits.
INSERT INTO partner_accruals (order_id, partner_id, amount_minor, currency)
VALUES (sqlc.arg(order_id), sqlc.arg(partner_id), sqlc.arg(amount_minor), sqlc.arg(currency))
ON CONFLICT (order_id) DO NOTHING;

-- name: AccrualExists :one
SELECT EXISTS(SELECT 1 FROM partner_accruals WHERE order_id = sqlc.arg(order_id))::bool;

-- name: SumPartnerAccruals :one
-- Lifetime earned (all accruals ever credited to this partner).
SELECT COALESCE(SUM(amount_minor), 0)::bigint FROM partner_accruals WHERE partner_id = sqlc.arg(partner_id);

-- name: SumPartnerAccrualsSince :one
-- Earned in a window (e.g. this month) — for the dashboard tiles.
SELECT COALESCE(SUM(amount_minor), 0)::bigint FROM partner_accruals
WHERE partner_id = sqlc.arg(partner_id) AND created_at >= sqlc.arg(since);
