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
-- Settings → Profile: name/work plus the extended contact fields. Logo + login-alerts are set by
-- their own focused queries (an upload / a toggle) so a profile save never clobbers them.
UPDATE partners
SET name = sqlc.arg(name),
    work_description = sqlc.arg(work_description),
    legal_name = sqlc.arg(legal_name),
    phone = sqlc.arg(phone),
    address = sqlc.arg(address),
    updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetPartnerLogo :exec
UPDATE partners SET logo_url = sqlc.arg(logo_url), updated_at = now() WHERE id = sqlc.arg(id);

-- name: SetPartnerLoginAlerts :exec
UPDATE partners SET login_alerts = sqlc.arg(login_alerts), updated_at = now() WHERE id = sqlc.arg(id);

-- name: ClosePartner :exec
UPDATE partners SET status = 'closed', updated_at = now() WHERE id = sqlc.arg(id);

-- --- 2FA (TOTP), mirroring identity's two-phase enrol ---

-- name: GetPartnerCredentials :one
SELECT * FROM partner_credentials WHERE partner_id = sqlc.arg(partner_id);

-- name: StagePartnerTotpSecret :exec
INSERT INTO partner_credentials (partner_id, totp_secret, enabled_at, backup_codes)
VALUES (sqlc.arg(partner_id), sqlc.arg(totp_secret), NULL, '{}')
ON CONFLICT (partner_id) DO UPDATE
    SET totp_secret = EXCLUDED.totp_secret, enabled_at = NULL, backup_codes = '{}', updated_at = now();

-- name: EnablePartnerTotp :exec
UPDATE partner_credentials SET enabled_at = now(), backup_codes = sqlc.arg(backup_codes), updated_at = now()
WHERE partner_id = sqlc.arg(partner_id);

-- name: DisablePartnerTotp :exec
UPDATE partner_credentials SET totp_secret = NULL, enabled_at = NULL, backup_codes = '{}', updated_at = now()
WHERE partner_id = sqlc.arg(partner_id);

-- --- signed-in devices (partner sessions) ---

-- name: CreatePartnerSession :one
INSERT INTO partner_sessions (partner_id, token_hash, device_label, ip, location)
VALUES (sqlc.arg(partner_id), sqlc.arg(token_hash), sqlc.arg(device_label), sqlc.narg(ip), sqlc.narg(location))
RETURNING *;

-- name: ListPartnerSessions :many
SELECT * FROM partner_sessions
WHERE partner_id = sqlc.arg(partner_id) AND revoked_at IS NULL
ORDER BY last_used_at DESC;

-- name: TouchPartnerSession :exec
UPDATE partner_sessions SET last_used_at = now() WHERE token_hash = sqlc.arg(token_hash) AND revoked_at IS NULL;

-- name: PartnerSessionActive :one
SELECT EXISTS(
    SELECT 1 FROM partner_sessions WHERE token_hash = sqlc.arg(token_hash) AND revoked_at IS NULL
)::bool;

-- name: RevokePartnerSession :exec
UPDATE partner_sessions SET revoked_at = now()
WHERE id = sqlc.arg(id) AND partner_id = sqlc.arg(partner_id) AND revoked_at IS NULL;

-- name: RevokeOtherPartnerSessions :exec
UPDATE partner_sessions SET revoked_at = now()
WHERE partner_id = sqlc.arg(partner_id) AND token_hash <> sqlc.arg(keep_token_hash) AND revoked_at IS NULL;

-- name: SeenPartnerDevice :one
-- Login-alert dedup: has this partner used this exact device label before (any session, revoked or not)?
SELECT EXISTS(
    SELECT 1 FROM partner_sessions WHERE partner_id = sqlc.arg(partner_id) AND device_label = sqlc.arg(device_label)
)::bool;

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
-- The "Your restaurants" table on the dashboard: businesses this partner brought, with the partner's
-- earnings from each (sum of accruals) and the business's subscription status (NULL = no subscription
-- yet = "setting up"). Casts keep sqlc's types concrete (COALESCE/SUM otherwise come back interface{}).
SELECT
    b.id,
    b.name,
    b.created_at,
    COALESCE(SUM(pa.amount_minor), 0)::bigint AS earned_minor,
    COALESCE(s.status, '')::text AS subscription_status
FROM businesses b
LEFT JOIN partner_accruals pa
    ON pa.business_id = b.id AND pa.partner_id = sqlc.arg(partner_id)
LEFT JOIN subscriptions s
    ON s.business_id = b.id
WHERE b.referred_by_partner_id = sqlc.arg(partner_id)
GROUP BY b.id, b.name, b.created_at, s.status
ORDER BY b.created_at DESC;

-- name: SumPartnerPaidOut :one
-- The "Paid out so far" tile: total of this partner's completed payouts.
SELECT
    COALESCE(SUM(amount_minor), 0)::bigint AS total_minor,
    COUNT(*)::bigint AS payout_count
FROM partner_payouts
WHERE partner_id = sqlc.arg(partner_id) AND status = 'completed';

-- name: MonthlyPartnerEarnings :many
-- The earnings chart: this partner's accruals grouped by calendar month, oldest first, for the last
-- `months` months. date_trunc gives the month bucket; the cast keeps the type concrete.
SELECT
    date_trunc('month', created_at)::timestamptz AS month,
    COALESCE(SUM(amount_minor), 0)::bigint AS amount_minor
FROM partner_accruals
WHERE partner_id = sqlc.arg(partner_id)
  AND created_at >= sqlc.arg(since)
GROUP BY 1
ORDER BY 1 ASC;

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
-- Idempotent: one row per order. ON CONFLICT DO NOTHING means a replay never double-credits. Carries
-- the business so per-restaurant earnings can be summed on the dashboard.
INSERT INTO partner_accruals (order_id, partner_id, business_id, amount_minor, currency)
VALUES (sqlc.arg(order_id), sqlc.arg(partner_id), sqlc.arg(business_id), sqlc.arg(amount_minor), sqlc.arg(currency))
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
