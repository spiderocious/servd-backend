-- C-07: contact-support requests (the "Contact support" dialog on every app + the 404/error pages).
-- `ref` is the human reference shown to the sender ("SV-2481"); attachments are public upload URLs.
CREATE SEQUENCE support_ref_seq START 2481;

CREATE TABLE support_requests (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    ref         TEXT        NOT NULL UNIQUE DEFAULT ('SV-' || nextval('support_ref_seq')),
    name        TEXT        NOT NULL,
    contact     TEXT        NOT NULL,           -- email or phone, as typed
    topic       TEXT        NOT NULL,
    message     TEXT        NOT NULL,
    context     TEXT        NOT NULL DEFAULT '',-- auto-attached error details (code, url, browser, time)
    attachments JSONB       NOT NULL DEFAULT '[]'::jsonb,
    source_app  TEXT        NOT NULL DEFAULT '',-- owner | waiter | kitchen | guest | admin | accounts
    business_id UUID        REFERENCES businesses(id) ON DELETE SET NULL,
    status      TEXT        NOT NULL DEFAULT 'open',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_support_requests_created ON support_requests (created_at DESC);
