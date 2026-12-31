-- Sprint 019 F2 — referral partner product. Marketing partners sign up, get a referral link, see the
-- restaurants they brought, earn a share of Servd's service fee, and get paid on the same rails as a
-- business. A partner is its own auth audience (aud:partner); its earnings live in the wallet ledger
-- under a new owner type.

-- 1) The partner principal (aud:partner). Email is the login identity (OTP, like owners).
CREATE TABLE partners (
    id               UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    email            TEXT        NOT NULL,
    name             TEXT        NOT NULL DEFAULT '',
    work_description TEXT        NOT NULL DEFAULT '',
    status           TEXT        NOT NULL DEFAULT 'active' CHECK (status IN ('active','closed')),
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_partner_email ON partners (lower(email));

-- 2) The referral code that ties a restaurant sign-up to a partner (the thing in the partner's link).
CREATE TABLE partner_referral_codes (
    code       TEXT        PRIMARY KEY,
    partner_id UUID        NOT NULL REFERENCES partners(id) ON DELETE CASCADE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_partner_referral_partner ON partner_referral_codes (partner_id);

-- 3) Attribution (signup-link only): set ONCE, at business sign-up, when the sign-up carried a valid
--    referral code. Null = the business was not referred. The accrual window counts from the
--    business's created_at.
ALTER TABLE businesses ADD COLUMN referred_by_partner_id UUID REFERENCES partners(id) ON DELETE SET NULL;
CREATE INDEX idx_business_referred_by ON businesses (referred_by_partner_id) WHERE referred_by_partner_id IS NOT NULL;

-- 4) Idempotent accrual ledger pointer: one accrual posting per (settled) order, so a replay never
--    double-credits a partner. Records the order it came from and the partner it credited.
CREATE TABLE partner_accruals (
    order_id    UUID        PRIMARY KEY,
    partner_id  UUID        NOT NULL REFERENCES partners(id) ON DELETE CASCADE,
    amount_minor BIGINT     NOT NULL,
    currency    TEXT        NOT NULL DEFAULT 'NGN',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_partner_accrual_partner ON partner_accruals (partner_id);

-- 5) Admin-editable accrual policy (one global row to start): rate (bps) + window (months). Default
--    20% of Servd's service fee for 12 months.
CREATE TABLE partner_accrual_config (
    id            INT         PRIMARY KEY DEFAULT 1 CHECK (id = 1),
    rate_bps      INT         NOT NULL DEFAULT 2000,   -- 2000 = 20%
    window_months INT         NOT NULL DEFAULT 12,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
INSERT INTO partner_accrual_config (id) VALUES (1) ON CONFLICT (id) DO NOTHING;

-- 6) Let a wallet be owned by a partner (earnings wallet). Extend the owner_type CHECK; the rest of
--    the wallet machinery (payout, PIN, cooldown, auto-payout) is owner-agnostic and needs no change.
ALTER TABLE wallets DROP CONSTRAINT IF EXISTS wallets_owner_type_check;
ALTER TABLE wallets ADD CONSTRAINT wallets_owner_type_check
    CHECK (owner_type IN ('platform','business','branch','partner'));
