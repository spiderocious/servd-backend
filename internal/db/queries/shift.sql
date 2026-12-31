-- Shift queries (RFC §3e.ii). Schedule-ahead CRUD (owner) + live on/break/resume/end (waiter). The
-- one-live-shift-per-user invariant is a partial unique index; the service maps its violation to a
-- clean conflict code.

-- name: ScheduleShift :one
INSERT INTO shifts (business_id, user_id, branch_id, state, scheduled_start, scheduled_end, areas_planned)
VALUES (sqlc.arg(business_id), sqlc.arg(user_id), sqlc.arg(branch_id), 'scheduled',
        sqlc.narg(scheduled_start), sqlc.narg(scheduled_end), sqlc.arg(areas_planned)::text[])
RETURNING *;

-- name: GetShift :one
SELECT * FROM shifts WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: UpdateScheduledShift :one
UPDATE shifts
SET scheduled_start = sqlc.narg(scheduled_start), scheduled_end = sqlc.narg(scheduled_end),
    areas_planned = sqlc.arg(areas_planned)::text[], updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND state = 'scheduled'
RETURNING *;

-- name: DeleteScheduledShift :exec
DELETE FROM shifts WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND state = 'scheduled';

-- name: ListScheduledShifts :many
-- Owner schedule view: shifts whose scheduled window overlaps [from,to] in a branch. Tenant-scoped on
-- business_id AND branch_id (F-009: a foreign branch UUID must return nothing).
SELECT * FROM shifts
WHERE business_id = sqlc.arg(business_id)
  AND branch_id = sqlc.arg(branch_id)
  AND scheduled_start IS NOT NULL
  AND scheduled_start < sqlc.arg(to_ts)
  AND (scheduled_end IS NULL OR scheduled_end > sqlc.arg(from_ts))
ORDER BY scheduled_start;

-- name: CurrentShiftForUser :one
-- The user's live shift (on|break) if any — the "Me" screen's current state.
SELECT * FROM shifts WHERE user_id = $1 AND state IN ('on','break')
ORDER BY started_at DESC NULLS LAST LIMIT 1;

-- name: NextScheduledShiftForUser :one
-- The user's next upcoming scheduled shift (for the "next shift" hint on the Me screen).
SELECT * FROM shifts
WHERE user_id = $1 AND state = 'scheduled' AND scheduled_start >= now()
ORDER BY scheduled_start LIMIT 1;

-- name: StartShift :one
-- Sign in: a scheduled shift goes on (keeps its id), carrying its planned areas as tonight's areas.
UPDATE shifts
SET state = 'on', started_at = now(), areas_tonight = sqlc.arg(areas_tonight)::text[], updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND state = 'scheduled'
RETURNING *;

-- name: StartAdhocShift :one
-- Sign in with no pre-assignment: create an already-on shift.
INSERT INTO shifts (business_id, user_id, branch_id, state, started_at, areas_tonight)
VALUES (sqlc.arg(business_id), sqlc.arg(user_id), sqlc.arg(branch_id), 'on', now(), sqlc.arg(areas_tonight)::text[])
RETURNING *;

-- name: BreakShift :one
-- GAP 11: break_minutes carries the planned break length (nullable = open-ended) so the client can
-- render a real countdown, not just "on break since …".
UPDATE shifts
SET state = 'break', break_started_at = now(), cover_user_id = sqlc.narg(cover_user_id),
    break_minutes = sqlc.narg(break_minutes), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND state = 'on'
RETURNING *;

-- name: ResumeShift :one
UPDATE shifts
SET state = 'on', break_started_at = NULL, cover_user_id = NULL, break_minutes = NULL, updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND state = 'break'
RETURNING *;

-- name: EndShift :one
-- GAP 8: handover_user_id records the colleague who inherited this waiter's open tables at clock-out.
UPDATE shifts
SET state = 'off', ends_at = now(), handover_user_id = sqlc.narg(handover_user_id), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND state IN ('on','break')
RETURNING *;

-- name: ListActiveShiftsForBranch :many
-- GAP 10: everyone currently on shift (on|break) at a branch — the colleague roster behind the
-- break-cover and end-of-shift hand-off pickers. Joined to users for the display name.
SELECT s.*, u.name AS user_name
FROM shifts s JOIN users u ON u.id = s.user_id
WHERE s.business_id = sqlc.arg(business_id) AND s.branch_id = sqlc.arg(branch_id)
  AND s.state IN ('on','break')
ORDER BY u.name;

-- name: ShiftUserInBusiness :one
-- Tenant guard for Schedule: the staff member must belong to the caller's business (F-010).
SELECT EXISTS (SELECT 1 FROM users WHERE id = sqlc.arg(user_id) AND business_id = sqlc.arg(business_id)) AS ok;

-- name: ShiftBranchInBusiness :one
-- Tenant guard for Schedule: the branch must belong to the caller's business (F-010).
SELECT EXISTS (SELECT 1 FROM branches WHERE id = sqlc.arg(branch_id) AND business_id = sqlc.arg(business_id)) AS ok;
