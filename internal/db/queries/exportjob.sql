-- Generic async export-job engine (internal/platform/exportjob, note-01 #11). Producer-agnostic: the
-- engine never knows what a job renders — `producer` names a registered Renderer, `kind`/`params` are
-- opaque. Tenant-scoped by business_id (cross-tenant reads yield no row → 403 in the service).

-- name: CreateExportJob :one
-- Enqueue an export (status 'queued'); the worker picks it up off the Redis queue.
INSERT INTO export_jobs (business_id, requested_by, producer, kind, params)
VALUES (sqlc.arg(business_id), sqlc.arg(requested_by), sqlc.arg(producer), sqlc.arg(kind), sqlc.arg(params))
RETURNING *;

-- name: GetExportJob :one
-- Tenant-scoped fetch for the poll endpoint (cross-tenant yields no row).
SELECT * FROM export_jobs
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: GetExportJobForWorker :one
-- Worker fetch by id alone (the queue payload is trusted; it carries the business_id for rendering).
SELECT * FROM export_jobs WHERE id = sqlc.arg(id);

-- name: ListExportJobs :many
-- A business's recent exports, newest first. producer = '' lists all; otherwise narrows to one.
SELECT * FROM export_jobs
WHERE business_id = sqlc.arg(business_id)
  AND (sqlc.arg(producer) = '' OR producer = sqlc.arg(producer))
ORDER BY requested_at DESC
LIMIT sqlc.arg(row_limit);

-- name: MarkExportJobProcessing :exec
UPDATE export_jobs SET status = 'processing', stage = 'retrieving', progress = 10
WHERE id = sqlc.arg(id) AND status = 'queued';

-- name: SetExportJobStage :execrows
-- Advance a live job's stage/progress. Rows-affected = 0 means the job is no longer queued/processing
-- (cancelled or finished) — the worker uses that to abandon work.
UPDATE export_jobs SET status = 'processing', stage = sqlc.arg(stage), progress = sqlc.arg(progress)
WHERE id = sqlc.arg(id) AND status IN ('queued', 'processing');

-- name: CancelExportJob :one
-- Owner cancel (tenant-scoped). Only a queued/processing job can be cancelled; a finished one yields no
-- row (the service then returns the job as-is).
UPDATE export_jobs SET status = 'cancelled', completed_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status IN ('queued', 'processing')
RETURNING *;

-- name: MarkExportJobReady :exec
-- Guarded: a job cancelled mid-render must not be flipped back to ready.
UPDATE export_jobs
SET status = 'ready', stage = 'ready', progress = 100,
    blob_ref = sqlc.arg(blob_ref),
    download_url = sqlc.arg(download_url),
    content_type = sqlc.arg(content_type),
    filename = sqlc.arg(filename),
    completed_at = now()
WHERE id = sqlc.arg(id) AND status IN ('queued', 'processing');

-- name: MarkExportJobFailed :exec
UPDATE export_jobs
SET status = 'failed', error_code = sqlc.arg(error_code), completed_at = now()
WHERE id = sqlc.arg(id) AND status IN ('queued', 'processing');

-- name: GetExportRequesterEmail :one
-- Resolve a requester's email for the "ready" notification (the engine emails the download link). No
-- business scope — the user id comes from the trusted job row.
SELECT email FROM users WHERE id = sqlc.arg(id);

-- name: GetExportBusinessName :one
-- The business display name, for a producer that wants it in the artifact (passed to Render via Job).
SELECT name FROM businesses WHERE id = sqlc.arg(id);
