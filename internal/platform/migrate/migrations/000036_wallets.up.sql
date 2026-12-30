-- Sprint 015 — the Wallet system. Generalises the business-only ledger (000006) into a wallet
-- primitive any owner can hold: a platform (Servd), a business, or a future owner type. The
-- double-entry rules are unchanged — every journal's lines sum to zero, balances are SUM-over-lines
-- (never stored), posts are idempotent on (owner, key). What changes is the OWNER of an account.
--
-- This migration BUILDS the new tables and seeds Servd's own platform wallets. 000033 backfills the
-- old ledger into them; 000034 retires the old tables. Additive, forward-only (pre-launch).

-- ===== the account-number sequence (sprint 015 §6) =====
-- An 8-digit running number inside each servd_account_number: P · SSSSSSSS · C (band · seq · Luhn).
-- One global sequence so no two wallets ever collide. 10^8 is ample.
CREATE SEQUENCE IF NOT EXISTS wallet_account_seq START 1;

-- ===== wallets (generalises ledger_accounts) =====
-- One row per (owner_type, owner_id, kind, currency). owner_id is NULL for platform singletons
-- (one fee_revenue wallet for all of Servd), the business id otherwise. kind is the ROLE the wallet
-- plays (available/pending/fee_revenue/…); type is its behaviour class (settlement/income/liability/
-- clearing/cash/external) which drives the scheme + reporting. scheme + limits are per-wallet policy.
CREATE TABLE wallets (
    id               UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_type       TEXT        NOT NULL CHECK (owner_type IN ('platform','business','branch')),
    owner_id         UUID,       -- NULL for platform singletons; business/branch id otherwise
    kind             TEXT        NOT NULL,
    type             TEXT        NOT NULL CHECK (type IN
                       ('settlement','income','liability','clearing','cash','external')),
    currency         TEXT        NOT NULL DEFAULT 'NGN',
    servd_account_no TEXT        NOT NULL,
    scheme           JSONB       NOT NULL DEFAULT '{}'::jsonb,
    limits           JSONB       NOT NULL DEFAULT '{}'::jsonb,
    status           TEXT        NOT NULL DEFAULT 'active' CHECK (status IN ('active','frozen')),
    metadata         JSONB       NOT NULL DEFAULT '{}'::jsonb,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- One wallet per owner+kind+currency. owner_id is nullable for platform singletons, so NULLS NOT
-- DISTINCT makes two platform rows of the same kind collide (there is exactly one platform
-- fee_revenue wallet), matching the config_entries uniqueness pattern (000001).
CREATE UNIQUE INDEX uq_wallet_owner_kind ON wallets (owner_type, owner_id, kind, currency) NULLS NOT DISTINCT;
CREATE UNIQUE INDEX uq_wallet_account_no ON wallets (servd_account_no);
CREATE INDEX idx_wallet_owner ON wallets (owner_type, owner_id);

-- ===== journals (generalises ledger_journals) =====
-- A journal is one balanced post. idempotency_key makes a retried capture/refund/payout/charge a
-- no-op. business_id is a convenience SCOPE for tenant reads (the restaurant a journal concerns), not
-- the account owner — a platform-only post leaves it NULL. The (business_id, idempotency_key) key is
-- retained for business-scoped posts; platform/cross-owner posts use a dedicated uniqueness on the key
-- within a NULL business (see the two partial unique indexes below) so both are deduped correctly.
CREATE TABLE journals (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     UUID        REFERENCES businesses(id) ON DELETE CASCADE,  -- NULL for platform-only posts
    kind            TEXT        NOT NULL CHECK (kind IN
                      ('order_capture','refund','payout','subscription_charge','fee','reversal',
                       'cash','adjustment','settlement','topup')),
    idempotency_key TEXT        NOT NULL,
    currency        TEXT        NOT NULL DEFAULT 'NGN',
    memo            TEXT,
    order_id        UUID        REFERENCES orders(id) ON DELETE SET NULL,
    payment_id      UUID        REFERENCES payments(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- Idempotency is on the key, scoped by business when present and globally when platform-only. Two
-- partial unique indexes cover both cases (a single UNIQUE(business_id, key) with NULLS NOT DISTINCT
-- would also work, but splitting keeps the business-scoped index identical to the old ledger's and
-- makes the platform-only dedupe explicit).
CREATE UNIQUE INDEX uq_journal_biz_key ON journals (business_id, idempotency_key) WHERE business_id IS NOT NULL;
CREATE UNIQUE INDEX uq_journal_platform_key ON journals (idempotency_key) WHERE business_id IS NULL;
-- Index names are GLOBAL in Postgres, and migrations 000036→000038 run while the OLD ledger_* tables
-- (and their idx_journal_business_kind / idx_journal_order / idx_line_journal) still exist — they are
-- not dropped until 000038. So the wallet journal/line indexes carry a wallet-specific name to avoid
-- a "relation already exists" collision during the overlap.
CREATE INDEX idx_wjournal_business_kind ON journals (business_id, kind);
CREATE INDEX idx_wjournal_order ON journals (order_id);
CREATE INDEX idx_wjournal_payment ON journals (payment_id);

-- ===== lines (generalises ledger_lines) =====
-- A line moves an amount on ONE wallet. Signed minor units (direction gives the sign); a journal's
-- lines SUM to 0. A line references a WALLET now, not an account — and a single journal's lines may
-- span wallets of DIFFERENT owners (a sale credits a business wallet AND Servd's fee_revenue).
CREATE TABLE lines (
    id            UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    journal_id    UUID        NOT NULL REFERENCES journals(id) ON DELETE CASCADE,
    wallet_id     UUID        NOT NULL REFERENCES wallets(id) ON DELETE RESTRICT,
    direction     TEXT        NOT NULL CHECK (direction IN ('debit','credit')),
    amount_minor  BIGINT      NOT NULL CHECK (amount_minor > 0),  -- magnitude; direction gives sign
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_wline_journal ON lines (journal_id);
CREATE INDEX idx_wline_wallet ON lines (wallet_id);

-- ===== seed Servd's own platform wallets (sprint 015 §5c) =====
-- One singleton each (owner_id NULL). Account numbers are band 9 (platform), minted here with their
-- own small sequence offset so they are stable + deterministic across environments; the Luhn check
-- digit is computed by hand for these fixed seeds. provider_clearing/payout_clearing hold float;
-- fee_revenue/subscription_revenue are income; tax_held is the FIRS liability; platform_funding is the
-- named source every admin top-up draws from.
-- Account numbers: band 9 (platform) + an 8-digit seq (00000001..07) + a Luhn check digit computed
-- with the SAME algorithm wallet.Luhn uses in Go (double digits at odd positions counting the check
-- digit as position 0). These exact values are asserted by a boot/seed test so they can never drift.
INSERT INTO wallets (owner_type, owner_id, kind, type, currency, servd_account_no, scheme) VALUES
 ('platform', NULL, 'fee_revenue',          'income',    'NGN', '9000000019', '{}'::jsonb),
 ('platform', NULL, 'tax_held',             'liability', 'NGN', '9000000027', '{}'::jsonb),
 ('platform', NULL, 'subscription_revenue', 'income',    'NGN', '9000000035', '{}'::jsonb),
 ('platform', NULL, 'provider_clearing',    'clearing',  'NGN', '9000000043', '{}'::jsonb),
 ('platform', NULL, 'payout_clearing',      'clearing',  'NGN', '9000000050', '{}'::jsonb),
 ('platform', NULL, 'platform_funding',     'income',    'NGN', '9000000068', '{"allow_negative":true}'::jsonb),
 ('platform', NULL, 'external',             'external',   'NGN', '9000000076', '{"allow_negative":true}'::jsonb);
