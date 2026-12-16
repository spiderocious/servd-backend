-- Phase 4 — Money: the ledger (RFC §3f.ii, §6d) + payments + payouts. EVERY money move is a
-- balanced double-entry journal post with an idempotency key and a typed kind. No balance is ever
-- UPDATEd; balances are SUM-over-lines views. The /metrics imbalance gauge must always read 0.

-- ===== ledger accounts (per business) =====
-- One row per (business_id, kind). Kinds (RFC §6d.ii):
--   receivable   — owed to us by a payer (debit grows it)
--   available    — cleared funds the restaurant can be paid out (credit grows it)
--   pending      — card funds still clearing
--   tax_held     — VAT collected, held for FIRS
--   platform_fee — Servd's cut
--   cash         — cash drawer (staff-recorded collections)
--   payout       — funds sent out to the restaurant's bank
-- Direction convention: we store signed amounts on lines (debit = +, credit = −) and a balance is
-- the SUM of a kind's line amounts. "Balanced" means every journal's lines sum to exactly 0.
CREATE TABLE ledger_accounts (
    id            UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id   UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    kind          TEXT        NOT NULL CHECK (kind IN
                    ('receivable','available','pending','tax_held','platform_fee','cash','payout')),
    currency      TEXT        NOT NULL DEFAULT 'NGN',
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (business_id, kind, currency)
);
CREATE INDEX idx_ledgeracct_business ON ledger_accounts (business_id);

-- A journal is one balanced post. idempotency_key makes a retried capture/refund/payout a no-op.
CREATE TABLE ledger_journals (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    kind            TEXT        NOT NULL CHECK (kind IN
                      ('order_capture','refund','payout','subscription_charge','fee','reversal','cash','adjustment')),
    idempotency_key TEXT        NOT NULL,
    currency        TEXT        NOT NULL DEFAULT 'NGN',
    memo            TEXT,
    order_id        UUID        REFERENCES orders(id) ON DELETE SET NULL,
    payment_id      UUID,       -- soft ref to payments (declared below); set after the payment row
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (business_id, idempotency_key)
);
CREATE INDEX idx_journal_business_kind ON ledger_journals (business_id, kind);
CREATE INDEX idx_journal_order ON ledger_journals (order_id);

-- A line moves an amount on one account. Signed minor units; a journal's lines SUM to 0.
CREATE TABLE ledger_lines (
    id            UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    journal_id    UUID        NOT NULL REFERENCES ledger_journals(id) ON DELETE CASCADE,
    account_id    UUID        NOT NULL REFERENCES ledger_accounts(id) ON DELETE RESTRICT,
    direction     TEXT        NOT NULL CHECK (direction IN ('debit','credit')),
    amount_minor  BIGINT      NOT NULL CHECK (amount_minor > 0), -- magnitude; direction gives sign
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_line_journal ON ledger_lines (journal_id);
CREATE INDEX idx_line_account ON ledger_lines (account_id);

-- ===== payments (RFC §3f.i) =====
CREATE TABLE payments (
    id            UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    ref           TEXT        NOT NULL UNIQUE,              -- SV-PAY-…
    business_id   UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    order_id      UUID        REFERENCES orders(id) ON DELETE SET NULL,
    subscription_id UUID,                                  -- FK added with the subscription table (Phase 5)
    provider      TEXT        NOT NULL,                     -- payshiga|paystack|mock
    provider_ref  TEXT,                                     -- vendor charge id
    method        TEXT        NOT NULL CHECK (method IN ('card','transfer','ussd','cash')),
    amount_minor  BIGINT      NOT NULL,
    fee_minor     BIGINT      NOT NULL DEFAULT 0,
    currency      TEXT        NOT NULL DEFAULT 'NGN',
    status        TEXT        NOT NULL DEFAULT 'pending'
                    CHECK (status IN ('pending','successful','failed','refunded','partial')),
    channel       TEXT,                                     -- CARD|BANK_TRANSFER|…
    hosted_url    TEXT,                                     -- pay-before checkout link
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    paid_at       TIMESTAMPTZ
);
CREATE INDEX idx_payment_business ON payments (business_id);
CREATE INDEX idx_payment_order ON payments (order_id);
CREATE INDEX idx_payment_provider_ref ON payments (provider_ref);
-- a provider_ref is unique per provider once set (idempotent webhook capture on data.id/reference)
CREATE UNIQUE INDEX uq_payment_provider_ref ON payments (provider, provider_ref) WHERE provider_ref IS NOT NULL;

-- now that payments exists, point the soft payment_id ref at it
ALTER TABLE ledger_journals
    ADD CONSTRAINT fk_journal_payment FOREIGN KEY (payment_id) REFERENCES payments(id) ON DELETE SET NULL;

-- ===== payout accounts + payouts (RFC §3f.vii) =====
CREATE TABLE payout_accounts (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    bank_code       TEXT        NOT NULL,
    account_number  TEXT        NOT NULL,                   -- stored; API masks it
    account_name    TEXT        NOT NULL,                   -- verified via name-enquiry
    verified        BOOLEAN     NOT NULL DEFAULT false,
    is_default      BOOLEAN     NOT NULL DEFAULT false,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_payoutacct_business ON payout_accounts (business_id);

CREATE TABLE payouts (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    payout_account_id UUID      REFERENCES payout_accounts(id) ON DELETE SET NULL,
    amount_minor    BIGINT      NOT NULL,
    currency        TEXT        NOT NULL DEFAULT 'NGN',
    status          TEXT        NOT NULL DEFAULT 'processing'
                      CHECK (status IN ('processing','completed','failed')),
    provider_ref    TEXT,
    receipt_pdf     TEXT,
    idempotency_key TEXT        NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at    TIMESTAMPTZ,
    UNIQUE (business_id, idempotency_key)
);
CREATE INDEX idx_payout_business ON payouts (business_id);
