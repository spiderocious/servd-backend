-- Sprint 019 F2 — partner payouts. Partners withdraw their referral earnings on the SAME rails as a
-- business (provider Transfer, wallet ledger, 4-digit PIN, 24h account cooldown), but their payout
-- storage is partner-keyed (a partner is not a business, so the business payout tables' business_id
-- FK can't hold them). These mirror payout_accounts / payouts / payout_pins, keyed on partner_id.

CREATE TABLE partner_payout_accounts (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    partner_id      UUID        NOT NULL REFERENCES partners(id) ON DELETE CASCADE,
    bank_code       TEXT        NOT NULL,
    account_number  TEXT        NOT NULL,                   -- stored; API masks it
    account_name    TEXT        NOT NULL,                   -- verified via name-enquiry
    verified        BOOLEAN     NOT NULL DEFAULT false,
    is_default      BOOLEAN     NOT NULL DEFAULT false,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_partner_payoutacct_partner ON partner_payout_accounts (partner_id);

CREATE TABLE partner_payouts (
    id                UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    partner_id        UUID        NOT NULL REFERENCES partners(id) ON DELETE CASCADE,
    payout_account_id UUID        REFERENCES partner_payout_accounts(id) ON DELETE SET NULL,
    amount_minor      BIGINT      NOT NULL,
    currency          TEXT        NOT NULL DEFAULT 'NGN',
    status            TEXT        NOT NULL DEFAULT 'processing'
                        CHECK (status IN ('processing','completed','failed')),
    provider_ref      TEXT,
    idempotency_key   TEXT        NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at      TIMESTAMPTZ,
    UNIQUE (partner_id, idempotency_key)
);
CREATE INDEX idx_partner_payout_partner ON partner_payouts (partner_id);

CREATE TABLE partner_payout_pins (
    partner_id  UUID        PRIMARY KEY REFERENCES partners(id) ON DELETE CASCADE,
    pin_hash    TEXT        NOT NULL,
    changed_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Account-change cooldown (mirrors the business 24h cooldown): the last time a partner's default
-- payout account changed, so a fresh change is held for 24h before a payout can target it.
CREATE TABLE partner_payout_cooldowns (
    partner_id       UUID        PRIMARY KEY REFERENCES partners(id) ON DELETE CASCADE,
    default_changed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Automatic payouts (sprint 019 F2, Figma payouts settings): run a payout on a schedule when the
-- balance clears a minimum. One row per partner; absent = off.
CREATE TABLE partner_autopayout (
    partner_id       UUID        PRIMARY KEY REFERENCES partners(id) ON DELETE CASCADE,
    enabled          BOOLEAN     NOT NULL DEFAULT false,
    frequency        TEXT        NOT NULL DEFAULT 'monthly'
                       CHECK (frequency IN ('daily','weekly','monthly')),
    min_amount_minor BIGINT      NOT NULL DEFAULT 0,
    last_period      TEXT        NOT NULL DEFAULT '',   -- once-per-period guard (worker-written)
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
