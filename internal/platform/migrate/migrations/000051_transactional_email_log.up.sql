-- Sprint 019 F4 (email enablement): the designed transactional emails become live sends. This log
-- gives the mailer two things: idempotency (an at-least-once outbox redelivery must not re-send) and
-- an audit trail (what template went to whom, when, the provider's message id, any error). It also
-- backs scheduled-send dedupe — one daily summary per owner per day, one trial-ending per trial, etc.
-- All additive; nothing else references these tables, so a rollback is a clean DROP.

CREATE TABLE transactional_email_log (
    id                  BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    email_kind          TEXT        NOT NULL,                 -- template stem, e.g. "10-payment-receipt"
    recipient_hash      TEXT        NOT NULL,                 -- sha256(lower(recipient)) — never store the raw address
    dedupe_key          TEXT        NOT NULL,                 -- unique per logical send; stops double-sends
    business_id         UUID,                                 -- nullable (guest/admin sends have none)
    status              TEXT        NOT NULL DEFAULT 'pending',-- pending | sent | failed
    provider_message_id TEXT,                                 -- Resend id on success
    error               TEXT,                                 -- last error on failure
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    sent_at             TIMESTAMPTZ
);

-- Idempotency: a given logical email is sent at most once. The dispatcher inserts (ON CONFLICT DO
-- NOTHING) BEFORE sending; if the row already exists and is sent, it skips. dedupe_key encodes the
-- event identity (e.g. "10-payment-receipt:<paymentId>" or "14-daily-summary:<businessId>:<date>").
CREATE UNIQUE INDEX uq_transactional_email_dedupe ON transactional_email_log (dedupe_key);

-- Audit lookups: by recipient, by business, by kind over time.
CREATE INDEX idx_transactional_email_business ON transactional_email_log (business_id, created_at DESC);
CREATE INDEX idx_transactional_email_kind     ON transactional_email_log (email_kind, created_at DESC);
