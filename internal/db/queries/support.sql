-- C-07 contact-support requests + tickets.

-- name: CreateSupportRequest :one
INSERT INTO support_requests (name, contact, topic, message, context, attachments, source_app, user_id, business_id)
VALUES (sqlc.arg(name), sqlc.arg(contact), sqlc.arg(topic), sqlc.arg(message), sqlc.arg(context),
        sqlc.arg(attachments), sqlc.arg(source_app), sqlc.narg(user_id), sqlc.narg(business_id))
RETURNING *;

-- name: CreateSupportMessage :one
INSERT INTO support_messages (ticket_id, author_kind, author_id, author_name, body, attachments)
VALUES (sqlc.arg(ticket_id), sqlc.arg(author_kind), sqlc.narg(author_id), sqlc.arg(author_name), sqlc.arg(body), sqlc.arg(attachments))
RETURNING *;

-- name: ListSupportMessages :many
SELECT * FROM support_messages WHERE ticket_id = sqlc.arg(ticket_id) ORDER BY created_at, id;

-- name: TouchSupportTicket :one
-- A new message moved the ticket: bump last_message_at and (optionally) its status.
UPDATE support_requests
SET last_message_at = now(),
    status = COALESCE(sqlc.narg(status)::text, status),
    resolved_at = CASE WHEN COALESCE(sqlc.narg(status)::text, status) = 'resolved' THEN COALESCE(resolved_at, now()) ELSE NULL END
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetSupportTicketStatus :one
UPDATE support_requests
SET status = sqlc.arg(status),
    resolved_at = CASE WHEN sqlc.arg(status) = 'resolved' THEN now() ELSE NULL END
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SetSupportTicketAssignee :one
UPDATE support_requests SET assignee_id = sqlc.narg(assignee_id) WHERE id = sqlc.arg(id) RETURNING *;

-- name: GetSupportTicket :one
SELECT * FROM support_requests WHERE id = sqlc.arg(id);

-- name: GetUserSupportTicket :one
SELECT * FROM support_requests WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: ListUserSupportTickets :many
-- The signed-in user's OWN tickets (never another user's), newest activity first, each with its latest message
-- and whether the team has written since the user last read it.
SELECT t.*,
       COALESCE((SELECT m.body FROM support_messages m WHERE m.ticket_id = t.id ORDER BY m.created_at DESC LIMIT 1), '')::text AS last_body,
       COALESCE((SELECT m.author_kind FROM support_messages m WHERE m.ticket_id = t.id ORDER BY m.created_at DESC LIMIT 1), 'user')::text AS last_author,
       EXISTS (SELECT 1 FROM support_messages m WHERE m.ticket_id = t.id AND m.author_kind = 'admin' AND m.created_at > t.user_last_read_at)::boolean AS unread
FROM support_requests t
WHERE t.user_id = sqlc.arg(user_id)
ORDER BY t.last_message_at DESC
LIMIT 100;

-- name: MarkSupportTicketRead :exec
UPDATE support_requests SET user_last_read_at = now() WHERE id = sqlc.arg(id) AND user_id = sqlc.arg(user_id);

-- name: CountUserUnreadSupportTickets :one
SELECT count(*)::bigint FROM support_requests t
WHERE t.user_id = sqlc.arg(user_id)
  AND EXISTS (SELECT 1 FROM support_messages m WHERE m.ticket_id = t.id AND m.author_kind = 'admin' AND m.created_at > t.user_last_read_at);

-- name: ListSupportTicketsAdmin :many
-- The team inbox: every ticket, filterable by status / assignee / free-text (ref, name, contact, message).
SELECT t.*,
       COALESCE((SELECT m.body FROM support_messages m WHERE m.ticket_id = t.id ORDER BY m.created_at DESC LIMIT 1), '')::text AS last_body,
       COALESCE((SELECT m.author_kind FROM support_messages m WHERE m.ticket_id = t.id ORDER BY m.created_at DESC LIMIT 1), 'user')::text AS last_author,
       COALESCE((SELECT a.name FROM admin_users a WHERE a.id = t.assignee_id), '')::text AS assignee_name
FROM support_requests t
WHERE (sqlc.narg(status)::text IS NULL OR t.status = sqlc.narg(status))
  AND (sqlc.narg(assignee_id)::uuid IS NULL OR t.assignee_id = sqlc.narg(assignee_id))
  AND (sqlc.narg(unassigned)::boolean IS NOT TRUE OR t.assignee_id IS NULL)
  AND (sqlc.narg(search)::text IS NULL
       OR t.ref ILIKE '%' || sqlc.narg(search)::text || '%'
       OR t.name ILIKE '%' || sqlc.narg(search)::text || '%'
       OR t.contact ILIKE '%' || sqlc.narg(search)::text || '%'
       OR t.message ILIKE '%' || sqlc.narg(search)::text || '%')
ORDER BY t.last_message_at DESC
LIMIT sqlc.arg(lim) OFFSET sqlc.arg(row_offset);

-- name: CountSupportTicketsByStatus :many
SELECT status, count(*)::bigint AS n FROM support_requests GROUP BY status;

-- name: CreateSupportNote :one
INSERT INTO support_notes (ticket_id, admin_id, admin_name, body) VALUES (sqlc.arg(ticket_id), sqlc.narg(admin_id), sqlc.arg(admin_name), sqlc.arg(body)) RETURNING *;

-- name: ListSupportNotes :many
SELECT * FROM support_notes WHERE ticket_id = sqlc.arg(ticket_id) ORDER BY created_at, id;

-- name: SupportUserContact :one
-- The signed-in sender's name + email (for prefill, the confirmation email and reply emails).
SELECT name, COALESCE(email, '')::text AS email FROM users WHERE id = sqlc.arg(id);
