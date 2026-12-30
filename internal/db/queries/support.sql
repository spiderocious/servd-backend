-- C-07 contact-support requests.

-- name: CreateSupportRequest :one
INSERT INTO support_requests (name, contact, topic, message, context, attachments, source_app)
VALUES (sqlc.arg(name), sqlc.arg(contact), sqlc.arg(topic), sqlc.arg(message), sqlc.arg(context),
        sqlc.arg(attachments), sqlc.arg(source_app))
RETURNING *;
