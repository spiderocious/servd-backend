-- Transactional email log (sprint 019 F4). Backs idempotency (dedupe_key unique) + audit. The worker
-- dispatcher claims a dedupe_key BEFORE sending, then marks it sent/failed.

-- ClaimTransactionalEmail inserts a pending row for a logical send. ON CONFLICT DO NOTHING means a
-- redelivered outbox event (at-least-once) is a no-op: rows_affected 0 → already handled, skip the send.
-- name: ClaimTransactionalEmail :execrows
INSERT INTO transactional_email_log (email_kind, recipient_hash, dedupe_key, business_id, status)
VALUES (sqlc.arg(email_kind), sqlc.arg(recipient_hash), sqlc.arg(dedupe_key), sqlc.narg(business_id), 'pending')
ON CONFLICT (dedupe_key) DO NOTHING;

-- MarkTransactionalEmailSent records a successful send + the provider's message id.
-- name: MarkTransactionalEmailSent :exec
UPDATE transactional_email_log
SET status = 'sent', provider_message_id = sqlc.arg(provider_message_id), sent_at = now(), error = NULL
WHERE dedupe_key = sqlc.arg(dedupe_key);

-- MarkTransactionalEmailFailed records a failure (keeps the row so a retry re-reads it, but the send
-- won't duplicate because the dedupe row exists; a failed row can be retried by the worker).
-- name: MarkTransactionalEmailFailed :exec
UPDATE transactional_email_log
SET status = 'failed', error = sqlc.arg(error)
WHERE dedupe_key = sqlc.arg(dedupe_key);

-- GetTransactionalEmailStatus reads a logical send's current state (used by the dispatcher to decide
-- whether to retry a 'failed' row vs skip a 'sent' one).
-- name: GetTransactionalEmailStatus :one
SELECT status FROM transactional_email_log WHERE dedupe_key = $1;

-- CountDailySummarySent — scheduled dedupe helper: has this business already had today's daily summary?
-- name: CountTransactionalEmailByDedupe :one
SELECT count(*) FROM transactional_email_log WHERE dedupe_key = $1 AND status = 'sent';
