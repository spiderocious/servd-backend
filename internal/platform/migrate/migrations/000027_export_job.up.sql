-- sprint-013 go-live-hardening (RFC-report-pdf-export, note-01 #11): the async PDF export job.
-- An owner POSTs …/export → a row here (status 'queued') + a Redis queue push; the worker renders the
-- PDF (maroto, in-process — no headless Chrome), stores it in R2, flips the row to 'ready' with the
-- download URL, and emails the owner. The owner app polls this row until ready.
--
-- report_kind mirrors internal/platform/pdf.ReportKind; range_code is the report window ('today',
-- '7d', '30d', …). Tenant-scoped by business_id (every read filters on it — cross-tenant is 403).
CREATE TABLE report_export_jobs (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    requested_by   UUID        NOT NULL,
    report_kind    TEXT        NOT NULL CHECK (report_kind IN
                       ('summary','item_sales','payments','waiter_calls','prep_time')),
    range_code     TEXT        NOT NULL,
    status         TEXT        NOT NULL DEFAULT 'queued' CHECK (status IN
                       ('queued','processing','ready','failed')),
    blob_ref       TEXT,                                   -- object key in R2 once rendered
    download_url   TEXT,                                   -- presigned GET, set when ready
    error_code     TEXT,                                   -- SV-… code when status='failed'
    requested_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at   TIMESTAMPTZ
);

-- The list/poll read: a business's exports, newest first.
CREATE INDEX idx_report_export_business ON report_export_jobs (business_id, requested_at DESC);
