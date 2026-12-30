-- Reverse of 000038: recreate the old business-only ledger tables exactly as 000006 built them (minus
-- the data, which the forward path moved to `wallets`). Lets `migrate down` past this point restore a
-- schema the old code could read.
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

CREATE TABLE ledger_journals (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    kind            TEXT        NOT NULL CHECK (kind IN
                      ('order_capture','refund','payout','subscription_charge','fee','reversal','cash','adjustment')),
    idempotency_key TEXT        NOT NULL,
    currency        TEXT        NOT NULL DEFAULT 'NGN',
    memo            TEXT,
    order_id        UUID        REFERENCES orders(id) ON DELETE SET NULL,
    payment_id      UUID        REFERENCES payments(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (business_id, idempotency_key)
);
CREATE INDEX idx_journal_business_kind_old ON ledger_journals (business_id, kind);
CREATE INDEX idx_journal_order_old ON ledger_journals (order_id);

CREATE TABLE ledger_lines (
    id            UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    journal_id    UUID        NOT NULL REFERENCES ledger_journals(id) ON DELETE CASCADE,
    account_id    UUID        NOT NULL REFERENCES ledger_accounts(id) ON DELETE RESTRICT,
    direction     TEXT        NOT NULL CHECK (direction IN ('debit','credit')),
    amount_minor  BIGINT      NOT NULL CHECK (amount_minor > 0),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_line_journal_old ON ledger_lines (journal_id);
CREATE INDEX idx_line_account_old ON ledger_lines (account_id);
