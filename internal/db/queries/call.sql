-- Waiter-call queries (RFC §3e.i). The service enforces the 1/2-min guest throttle + the state
-- machine; these are the typed data access. Response time = accepted_at − created_at (computed in
-- the service from the row's timestamps).

-- name: CreateCall :one
INSERT INTO calls (business_id, branch_id, table_id, area_id, reason_id, note, source, estimate_seconds, linked_order_id)
VALUES (sqlc.arg(business_id), sqlc.arg(branch_id), sqlc.narg(table_id), sqlc.narg(area_id),
        sqlc.narg(reason_id), sqlc.narg(note), sqlc.arg(source), sqlc.arg(estimate_seconds), sqlc.narg(linked_order_id))
RETURNING *;

-- name: GetCall :one
SELECT * FROM calls WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: GetCallPublic :one
-- Guest read by id (no tenant key — the id is the unguessable handle the guest holds).
SELECT * FROM calls WHERE id = $1;

-- name: LastGuestCallForTable :one
-- Most recent guest call for a table, to enforce the 1-per-2-min throttle regardless of status.
SELECT * FROM calls
WHERE table_id = sqlc.arg(table_id) AND source = 'guest'
ORDER BY created_at DESC LIMIT 1;

-- name: ListWaitingCallsForBranch :many
-- Tenant-scoped on business_id + branch_id (F-024).
SELECT * FROM calls WHERE business_id = sqlc.arg(business_id) AND branch_id = sqlc.arg(branch_id) AND status = 'waiting' ORDER BY created_at;

-- name: ListCallsForBranch :many
-- Waiter/owner board: waiting + accepted + recently done, newest activity first. Tenant-scoped on
-- business_id AND branch_id (F-024: a foreign branch UUID must return nothing). The service filters
-- by area for a waiter and by the "mine" lens using accepted_by.
SELECT * FROM calls
WHERE business_id = sqlc.arg(business_id)
  AND branch_id = sqlc.arg(branch_id)
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
  -- A-04: a waiter who passed a call never sees it come back to them (it stays in the pool for others).
  AND (sqlc.narg(viewer)::uuid IS NULL OR NOT (
        status = 'waiting'
        AND EXISTS (SELECT 1 FROM call_passes cp WHERE cp.call_id = calls.id AND cp.staff_id = sqlc.narg(viewer)::uuid)))
ORDER BY created_at DESC LIMIT sqlc.arg(lim);

-- name: AcceptCall :one
-- First-wins accept: only transitions a still-waiting call. A second accept affects 0 rows, which
-- the service reads as "already taken".
UPDATE calls
SET status = 'accepted', accepted_by = sqlc.arg(accepted_by), accepted_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status = 'waiting'
RETURNING *;

-- name: PassCall :one
-- Return an accepted|waiting call to the pool (back to waiting, clear who holds it).
UPDATE calls
SET status = 'waiting', accepted_by = NULL, accepted_at = NULL
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status IN ('waiting','accepted')
RETURNING *;

-- name: DoneCall :one
UPDATE calls
SET status = 'done', done_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status = 'accepted'
RETURNING *;

-- name: CancelCall :one
UPDATE calls
SET status = 'cancelled', cancelled_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status IN ('waiting','accepted')
RETURNING *;

-- name: CancelCallPublic :one
-- Guest cancels their own waiting call by id (no tenant key; id is the handle).
UPDATE calls
SET status = 'cancelled', cancelled_at = now()
WHERE id = $1 AND status = 'waiting' AND source = 'guest'
RETURNING *;

-- name: RecordPass :exec
INSERT INTO call_passes (call_id, staff_id, reason) VALUES (sqlc.arg(call_id), sqlc.arg(staff_id), sqlc.narg(reason));

-- name: ListPasses :many
SELECT * FROM call_passes WHERE call_id = $1 ORDER BY passed_at;

-- name: CallReasonLabel :one
SELECT label FROM call_reasons WHERE id = $1;

-- name: CallTableLabel :one
-- The scanned table's label, for the guest call modal's "Table 2 · Get the bill" chip.
SELECT label FROM tables WHERE id = $1;

-- name: CallStaffName :one
-- The accepting waiter's name, for the guest modal ("Tunde is on the way").
SELECT name FROM users WHERE id = $1;

-- name: CountShiftStaffNotPassed :one
-- A-04: how many people are on shift (on|break) at the branch who have NOT passed this call. 0 means
-- everyone available has declined it — the call is unattended and the manager must be alerted.
SELECT count(DISTINCT s.user_id)::int FROM shifts s
WHERE s.business_id = sqlc.arg(business_id) AND s.branch_id = sqlc.arg(branch_id)
  AND s.state IN ('on','break')
  AND NOT EXISTS (SELECT 1 FROM call_passes cp WHERE cp.call_id = sqlc.arg(call_id) AND cp.staff_id = s.user_id);

-- name: CallReasonVisible :one
-- A call reason a guest may pick: one of the platform's defaults (no business) or this restaurant's own.
SELECT EXISTS (SELECT 1 FROM call_reasons WHERE id = $1 AND active = TRUE AND (business_id IS NULL OR business_id = $2));
