-- Phase 6 — table-scan analytics (RFC §10h "scans today", ui-detail §4.5). Every time a guest opens
-- a table's QR menu we record a scan, so the owner sees traffic per table. Kept deliberately thin:
-- one row per scan, no PII (a coarse user-agent class + the table/branch), queried as counts.
-- AI-Snap jobs live in Mongo (domain model §3h.ii), so there is no SQL table for them here.
CREATE TABLE table_scans (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id   UUID        NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    table_id    UUID        NOT NULL REFERENCES tables(id) ON DELETE CASCADE,
    ua_class    TEXT        NOT NULL DEFAULT 'other',  -- ios | android | other (coarse, no PII)
    scanned_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- the owner's "scans today" is a count by table over a day window; index the hot path.
CREATE INDEX idx_table_scans_table_time ON table_scans (table_id, scanned_at);
CREATE INDEX idx_table_scans_business_time ON table_scans (business_id, scanned_at);

-- backfill the FK that 000002 deferred (table_tokens.table_id → tables, now that tables exists).
ALTER TABLE table_tokens
    ADD CONSTRAINT fk_table_token_table FOREIGN KEY (table_id) REFERENCES tables(id) ON DELETE CASCADE;
