-- sprint-013 go-live-hardening (note-01 #11): the generic async export-job engine
-- (internal/platform/exportjob). ANY feature that needs "generate a file off the request path, store
-- it, hand back a link" is a producer here — reports today, audit-log / invoices / data dumps later —
-- so none of them re-implement a table, status machine, queue or worker.
--
-- An owner POSTs …/export → a row here (status 'queued') + a Redis queue push; the worker looks up the
-- producer's registered Renderer, renders the artifact (e.g. a PDF via maroto, in-process — no headless
-- Chrome), stores it in the active object store, flips the row to 'ready' with a presigned download
-- URL, and emails the requester. The client polls this row until ready.
--
--   producer  — which feature owns the render ('report', 'audit', …); maps to a registered Renderer.
--   kind      — the producer's sub-type ('summary','payments', an audit scope, …). Opaque to the engine.
--   params    — the producer's render inputs as JSON (range code, filters, …). Opaque to the engine.
--
-- Tenant-scoped by business_id (every read filters on it — cross-tenant is 403, never 404).
CREATE TABLE export_jobs (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    requested_by   UUID        NOT NULL,
    producer       TEXT        NOT NULL,                     -- registered Renderer key
    kind           TEXT        NOT NULL,                     -- producer sub-type (opaque to engine)
    params         JSONB       NOT NULL DEFAULT '{}'::jsonb, -- producer render inputs (opaque)
    status         TEXT        NOT NULL DEFAULT 'queued' CHECK (status IN
                       ('queued','processing','ready','failed')),
    content_type   TEXT,                                     -- artifact MIME, set when ready
    filename       TEXT,                                     -- suggested download name, set when ready
    blob_ref       TEXT,                                     -- object key once rendered
    download_url   TEXT,                                     -- presigned GET, set when ready
    error_code     TEXT,                                     -- SV-… code when status='failed'
    requested_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    completed_at   TIMESTAMPTZ
);

-- The list/poll read: a business's exports, newest first (optionally narrowed to one producer).
CREATE INDEX idx_export_jobs_business ON export_jobs (business_id, requested_at DESC);
