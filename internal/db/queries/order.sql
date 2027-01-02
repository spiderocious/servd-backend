-- Ordering + ticket + table-session queries (RFC §3d). The service enforces the state machines;
-- these are the typed data access. Money is minor units + currency; tax_lines is frozen jsonb.

-- ===== table sessions =====

-- name: OpenTableSession :one
INSERT INTO table_sessions (business_id, branch_id, table_id, seated_count, owner_user_id)
VALUES (sqlc.arg(business_id), sqlc.arg(branch_id), sqlc.arg(table_id), sqlc.narg(seated_count), sqlc.narg(owner_user_id))
RETURNING *;

-- name: GetOpenSessionForTable :one
SELECT * FROM table_sessions WHERE table_id = $1 AND closed_at IS NULL ORDER BY opened_at DESC LIMIT 1;

-- name: GetTableSession :one
SELECT * FROM table_sessions WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: CloseTableSession :one
UPDATE table_sessions SET closed_at = now() WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: SetSessionOwner :exec
UPDATE table_sessions SET owner_user_id = sqlc.narg(owner_user_id) WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: MoveSessionOrders :exec
UPDATE orders SET table_id = sqlc.arg(table_id), updated_at = now() WHERE session_id = sqlc.arg(session_id);

-- name: ListOpenSessionsForBranch :many
-- GAP 9: every currently-open (not closed) table session for a branch — the occupancy signal behind
-- the waiter floor plan (which tables are seated, by whom, how many guests).
SELECT * FROM table_sessions
WHERE business_id = sqlc.arg(business_id) AND branch_id = sqlc.arg(branch_id) AND closed_at IS NULL
ORDER BY opened_at;

-- name: ListOpenSessionsForBusiness :many
-- Every currently-open (not closed) table session across the business, for the owner Tables list's
-- occupancy overlay (all branches in one read). Keyed by table_id at the call site.
SELECT * FROM table_sessions
WHERE business_id = sqlc.arg(business_id) AND closed_at IS NULL
ORDER BY opened_at;

-- name: SetSessionSeatedCount :exec
UPDATE table_sessions SET seated_count = sqlc.narg(seated_count) WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- ===== stations (GAP 7) =====

-- name: CreateStation :one
INSERT INTO stations (business_id, branch_id, name, sort_order)
VALUES (sqlc.arg(business_id), sqlc.arg(branch_id), sqlc.arg(name), sqlc.arg(sort_order))
RETURNING *;

-- name: ListStationsForBranch :many
SELECT * FROM stations WHERE business_id = sqlc.arg(business_id) AND branch_id = sqlc.arg(branch_id)
ORDER BY sort_order, name;

-- name: GetStation :one
SELECT * FROM stations WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: UpdateStation :one
UPDATE stations
SET name = COALESCE(NULLIF(sqlc.arg(name)::text, ''), name),
    sort_order = sqlc.arg(sort_order),
    updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: DeleteStation :exec
DELETE FROM stations WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: SetTicketStation :exec
-- Route a ticket to a station (GAP 7). The FK (ON DELETE SET NULL) guarantees a real station or NULL.
UPDATE tickets SET station_id = sqlc.narg(station_id), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- ===== orders =====

-- name: CreateOrder :one
INSERT INTO orders (ref, business_id, branch_id, table_id, session_id, status, currency,
                    subtotal_minor, discount_minor, service_charge_minor, tax_total_minor, total_minor,
                    tax_lines, payment_state, payment_mode, prep_target_minutes, note, guest_name, guest_phone, guest_email)
VALUES (sqlc.arg(ref), sqlc.arg(business_id), sqlc.arg(branch_id), sqlc.narg(table_id), sqlc.narg(session_id),
        sqlc.arg(status), sqlc.arg(currency), sqlc.arg(subtotal_minor), sqlc.arg(discount_minor),
        sqlc.arg(service_charge_minor), sqlc.arg(tax_total_minor), sqlc.arg(total_minor),
        sqlc.arg(tax_lines)::jsonb, sqlc.arg(payment_state), sqlc.arg(payment_mode),
        sqlc.arg(prep_target_minutes), sqlc.narg(note), sqlc.narg(guest_name), sqlc.narg(guest_phone), sqlc.narg(guest_email))
RETURNING *;

-- name: CreateOrderLine :one
INSERT INTO order_lines (order_id, item_id, item_name_snapshot, variation_id, variation_label_snapshot,
                         side_ids, side_labels_snapshot, qty, unit_price_minor, line_total_minor, note)
VALUES (sqlc.arg(order_id), sqlc.arg(item_id), sqlc.arg(item_name_snapshot), sqlc.narg(variation_id),
        sqlc.narg(variation_label_snapshot), sqlc.arg(side_ids)::text[], sqlc.arg(side_labels_snapshot)::text[],
        sqlc.arg(qty), sqlc.arg(unit_price_minor), sqlc.arg(line_total_minor), sqlc.narg(note))
RETURNING *;

-- name: GetOrder :one
SELECT * FROM orders WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: GetOrderForUpdate :one
-- Row-locked order fetch for the settle path (BUG-01): the cash-settle tx takes FOR UPDATE on the
-- order row, then re-checks payment_state under the lock, so two concurrent settles of one order
-- serialise — the second sees payment_state='paid' and is rejected instead of double-crediting.
SELECT * FROM orders WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) FOR UPDATE;

-- name: GetOrderByRef :one
SELECT * FROM orders WHERE ref = $1;

-- name: ListOrderLines :many
SELECT * FROM order_lines WHERE order_id = $1 ORDER BY created_at;

-- name: ListOrdersForSession :many
SELECT * FROM orders WHERE session_id = $1 AND status <> 'voided' ORDER BY placed_at;

-- name: ListOrdersForBranch :many
-- Tenant-scoped on BOTH business_id and branch_id (rule §6): a foreign branch UUID from another
-- business yields zero rows, never that business's orders (BUG-02). business_id comes from the
-- authenticated principal, branch_id from the URL. Optional placed_at from/to window (FLAG-24): NULL
-- bounds mean "unbounded on that side", so the live register board (no window) and a dated history
-- query both run through this one query.
SELECT * FROM orders WHERE business_id = sqlc.arg(business_id) AND branch_id = sqlc.arg(branch_id)
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
  AND (sqlc.narg(from_ts)::timestamptz IS NULL OR placed_at >= sqlc.narg(from_ts))
  AND (sqlc.narg(to_ts)::timestamptz IS NULL OR placed_at <= sqlc.narg(to_ts))
ORDER BY placed_at DESC LIMIT sqlc.arg(lim);

-- name: ListOrdersArchive :many
-- Owner-facing cross-branch sales archive (FLAG-17): business-scoped (NOT branch-pinned, unlike the
-- staff register board), optional branch/status filters, optional placed_at window, and KEYSET
-- pagination on (placed_at, id) descending so an owner can page arbitrarily far back without the
-- 200-row cap. The cursor is the last row of the previous page; NULL cursor = first page. Tie-break
-- on id keeps the order total within one placed_at instant. Callers ask for lim+1 to detect "more".
SELECT * FROM orders
WHERE orders.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR branch_id = sqlc.narg(branch_id))
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
  AND (sqlc.narg(from_ts)::timestamptz IS NULL OR placed_at >= sqlc.narg(from_ts))
  AND (sqlc.narg(to_ts)::timestamptz IS NULL OR placed_at <= sqlc.narg(to_ts))
  -- C-03 sales-history filters: payment states (+ cancelled = voided), amount range, tables, menu items.
  AND (
    (sqlc.narg(payment_states)::text[] IS NULL AND NOT sqlc.arg(want_voided)::bool)
    OR (sqlc.narg(payment_states)::text[] IS NOT NULL AND payment_state = ANY(sqlc.narg(payment_states)::text[]))
    OR (sqlc.arg(want_voided)::bool AND status = 'voided')
  )
  AND (sqlc.narg(amount_min)::bigint IS NULL OR total_minor >= sqlc.narg(amount_min))
  AND (sqlc.narg(amount_max)::bigint IS NULL OR total_minor <= sqlc.narg(amount_max))
  AND (sqlc.narg(search)::text IS NULL OR ref ILIKE '%' || sqlc.narg(search)::text || '%'
       OR orders.table_id IN (SELECT t.id FROM tables t WHERE t.business_id = orders.business_id AND t.label ILIKE '%' || sqlc.narg(search)::text || '%'))
  AND (sqlc.narg(table_ids)::text[] IS NULL OR table_id = ANY(sqlc.narg(table_ids)::text[]::uuid[]))
  AND (sqlc.narg(item_ids)::text[] IS NULL OR EXISTS (
        SELECT 1 FROM order_lines ol WHERE ol.order_id = orders.id AND ol.item_id = ANY(sqlc.narg(item_ids)::text[]::uuid[])))
  AND (
    sqlc.narg(cursor_placed_at)::timestamptz IS NULL
    OR (placed_at, id) < (sqlc.narg(cursor_placed_at)::timestamptz, sqlc.narg(cursor_id)::uuid)
  )
ORDER BY placed_at DESC, id DESC
LIMIT sqlc.arg(lim) OFFSET COALESCE(sqlc.narg(row_offset)::int, 0);

-- name: CountOrdersArchive :one
-- Total rows matching the SAME filters as ListOrdersArchive (no cursor/limit) — numbered paging
-- ("Showing 8 of 412").
SELECT count(*)::bigint FROM orders
WHERE orders.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR branch_id = sqlc.narg(branch_id))
  AND (sqlc.narg(status)::text IS NULL OR status = sqlc.narg(status))
  AND (sqlc.narg(from_ts)::timestamptz IS NULL OR placed_at >= sqlc.narg(from_ts))
  AND (sqlc.narg(to_ts)::timestamptz IS NULL OR placed_at <= sqlc.narg(to_ts))
  AND (
    (sqlc.narg(payment_states)::text[] IS NULL AND NOT sqlc.arg(want_voided)::bool)
    OR (sqlc.narg(payment_states)::text[] IS NOT NULL AND payment_state = ANY(sqlc.narg(payment_states)::text[]))
    OR (sqlc.arg(want_voided)::bool AND status = 'voided')
  )
  AND (sqlc.narg(amount_min)::bigint IS NULL OR total_minor >= sqlc.narg(amount_min))
  AND (sqlc.narg(amount_max)::bigint IS NULL OR total_minor <= sqlc.narg(amount_max))
  AND (sqlc.narg(search)::text IS NULL OR ref ILIKE '%' || sqlc.narg(search)::text || '%'
       OR orders.table_id IN (SELECT t.id FROM tables t WHERE t.business_id = orders.business_id AND t.label ILIKE '%' || sqlc.narg(search)::text || '%'))
  AND (sqlc.narg(table_ids)::text[] IS NULL OR table_id = ANY(sqlc.narg(table_ids)::text[]::uuid[]))
  AND (sqlc.narg(item_ids)::text[] IS NULL OR EXISTS (
        SELECT 1 FROM order_lines ol WHERE ol.order_id = orders.id AND ol.item_id = ANY(sqlc.narg(item_ids)::text[]::uuid[])));

-- name: CountOrdersArchiveByState :many
-- Tab totals: counts per payment state (+ voided as 'cancelled') under every filter EXCEPT the payment-state
-- one, so "All · Paid · Refunded" stay meaningful while another tab is selected.
SELECT (CASE WHEN status = 'voided' THEN 'cancelled' ELSE payment_state END)::text AS state, count(*)::bigint AS n
FROM orders
WHERE orders.business_id = sqlc.arg(business_id)
  AND (sqlc.narg(branch_id)::uuid IS NULL OR branch_id = sqlc.narg(branch_id))
  AND (sqlc.narg(from_ts)::timestamptz IS NULL OR placed_at >= sqlc.narg(from_ts))
  AND (sqlc.narg(to_ts)::timestamptz IS NULL OR placed_at <= sqlc.narg(to_ts))
  AND (sqlc.narg(amount_min)::bigint IS NULL OR total_minor >= sqlc.narg(amount_min))
  AND (sqlc.narg(amount_max)::bigint IS NULL OR total_minor <= sqlc.narg(amount_max))
  AND (sqlc.narg(search)::text IS NULL OR ref ILIKE '%' || sqlc.narg(search)::text || '%'
       OR orders.table_id IN (SELECT t.id FROM tables t WHERE t.business_id = orders.business_id AND t.label ILIKE '%' || sqlc.narg(search)::text || '%'))
  AND (sqlc.narg(table_ids)::text[] IS NULL OR table_id = ANY(sqlc.narg(table_ids)::text[]::uuid[]))
  AND (sqlc.narg(item_ids)::text[] IS NULL OR EXISTS (
        SELECT 1 FROM order_lines ol WHERE ol.order_id = orders.id AND ol.item_id = ANY(sqlc.narg(item_ids)::text[]::uuid[])))
GROUP BY 1;

-- name: ArchiveLineCounts :many
-- Items per order for one archive page (sum of quantities).
SELECT order_id, COALESCE(SUM(qty), 0)::bigint AS items
FROM order_lines WHERE order_id = ANY(sqlc.arg(order_ids)::text[]::uuid[]) GROUP BY order_id;

-- name: ArchivePaymentMethods :many
-- The settling payment's method per order for one archive page (latest successful/refunded/partial payment).
SELECT DISTINCT ON (order_id) order_id, method, provider
FROM payments
WHERE business_id = sqlc.arg(business_id) AND order_id = ANY(sqlc.arg(order_ids)::text[]::uuid[])
  AND status IN ('successful','refunded','partial')
ORDER BY order_id, paid_at DESC NULLS LAST, created_at DESC;

-- name: SetOrderStatus :one
UPDATE orders SET status = sqlc.arg(status),
    started_at = COALESCE(started_at, sqlc.narg(started_at)),
    ready_at   = COALESCE(ready_at, sqlc.narg(ready_at)),
    served_at  = COALESCE(served_at, sqlc.narg(served_at)),
    voided_at  = COALESCE(voided_at, sqlc.narg(voided_at)),
    updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: BumpPrepTarget :one
UPDATE orders SET prep_target_minutes = prep_target_minutes + sqlc.arg(minutes), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: SetOrderPaymentState :exec
UPDATE orders SET payment_state = sqlc.arg(payment_state), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- ===== tickets =====

-- name: CreateTicket :one
INSERT INTO tickets (order_id, business_id, branch_id, station_id, status, note)
VALUES (sqlc.arg(order_id), sqlc.arg(business_id), sqlc.arg(branch_id), sqlc.narg(station_id), 'new', sqlc.narg(note))
RETURNING *;

-- name: CreateTicketLineState :exec
INSERT INTO ticket_line_states (ticket_id, order_line_id, done) VALUES (sqlc.arg(ticket_id), sqlc.arg(order_line_id), false);

-- name: GetTicket :one
SELECT * FROM tickets WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id);

-- name: GetTicketByOrder :one
SELECT * FROM tickets WHERE order_id = $1;

-- name: ListTicketsForBranch :many
-- Tenant-scoped on business_id + branch_id (rule §6); a foreign branch UUID returns nothing (BUG-02).
SELECT * FROM tickets WHERE tickets.business_id = sqlc.arg(business_id) AND tickets.branch_id = sqlc.arg(branch_id)
  AND tickets.status <> 'ready'
  AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.id = tickets.order_id AND o.status = 'voided') -- a cancelled order is not cooked
  ORDER BY tickets.new_at;

-- name: ListReadyTicketsForBranch :many
-- Tenant-scoped on business_id + branch_id (rule §6), matching ListTicketsForBranch (BUG-02).
SELECT * FROM tickets WHERE tickets.business_id = sqlc.arg(business_id) AND tickets.branch_id = sqlc.arg(branch_id)
  AND tickets.status = 'ready'
  AND NOT EXISTS (SELECT 1 FROM orders o WHERE o.id = tickets.order_id AND o.status = 'voided')
  ORDER BY tickets.ready_at;

-- name: SetTicketStatus :one
UPDATE tickets SET status = sqlc.arg(status),
    started_at = COALESCE(started_at, sqlc.narg(started_at)),
    ready_at   = COALESCE(ready_at, sqlc.narg(ready_at)),
    updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id)
RETURNING *;

-- name: ListTicketLineStates :many
SELECT * FROM ticket_line_states WHERE ticket_id = $1;

-- name: SetTicketLineDone :exec
UPDATE ticket_line_states SET done = sqlc.arg(done), done_at = CASE WHEN sqlc.arg(done) THEN now() ELSE NULL END
WHERE ticket_id = sqlc.arg(ticket_id) AND order_line_id = sqlc.arg(order_line_id);

-- name: CountAutoAdvanceCandidates :many
-- Orders still 'incoming' past the auto-advance delay (worker flips them to 'preparing').
SELECT id, business_id, branch_id FROM orders
WHERE status = 'incoming' AND placed_at <= now() - make_interval(secs => sqlc.arg(delay_seconds)::int);

-- name: EditOrderDetails :one
-- Sprint 022 order.edit: change the note and guest name of a live order (never its lines or money).
UPDATE orders SET note = sqlc.narg(note), guest_name = sqlc.narg(guest_name), updated_at = now()
WHERE id = sqlc.arg(id) AND business_id = sqlc.arg(business_id) AND status NOT IN ('served','voided')
RETURNING *;

-- name: TableInBranch :one
SELECT EXISTS (SELECT 1 FROM tables WHERE id = $1 AND business_id = $2 AND branch_id = $3);

-- name: UserInBusiness :one
SELECT EXISTS (SELECT 1 FROM users WHERE id = $1 AND business_id = $2);

-- name: GetTableStatusForOrder :one
-- A table that is paused (ordering switched off) or inactive does not take new orders.
SELECT status FROM tables WHERE id = $1 AND business_id = $2;
