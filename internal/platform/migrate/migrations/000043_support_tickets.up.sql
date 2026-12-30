-- C-07 (support tickets): a contact-support request becomes a two-way ticket. A request now belongs to the signed-in
-- user who opened it (when there is one), has a status the team moves through, an optional assignee, and a thread of
-- messages (+ internal team notes the sender never sees). Additive, forward-only.
ALTER TABLE support_requests
    ADD COLUMN user_id           UUID REFERENCES users(id) ON DELETE SET NULL,
    ADD COLUMN assignee_id       UUID REFERENCES admin_users(id) ON DELETE SET NULL,
    ADD COLUMN last_message_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN user_last_read_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    ADD COLUMN resolved_at       TIMESTAMPTZ;
UPDATE support_requests SET last_message_at = created_at, user_last_read_at = created_at;
-- statuses the team + user move a ticket through: open | in_progress | waiting_on_you | resolved
CREATE INDEX idx_support_user ON support_requests (user_id, last_message_at DESC);
CREATE INDEX idx_support_status ON support_requests (status, last_message_at DESC);

CREATE TABLE support_messages (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    ticket_id   UUID        NOT NULL REFERENCES support_requests(id) ON DELETE CASCADE,
    author_kind TEXT        NOT NULL CHECK (author_kind IN ('user', 'admin')),
    author_id   UUID,
    author_name TEXT        NOT NULL DEFAULT '',
    body        TEXT        NOT NULL,
    attachments JSONB       NOT NULL DEFAULT '[]'::jsonb,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_support_messages_ticket ON support_messages (ticket_id, created_at);

-- Internal team notes: a separate table so they can never leak through a thread read by the sender.
CREATE TABLE support_notes (
    id         UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    ticket_id  UUID        NOT NULL REFERENCES support_requests(id) ON DELETE CASCADE,
    admin_id   UUID        REFERENCES admin_users(id) ON DELETE SET NULL,
    admin_name TEXT        NOT NULL DEFAULT '',
    body       TEXT        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_support_notes_ticket ON support_notes (ticket_id, created_at);

-- Existing requests get their opening message in the thread.
INSERT INTO support_messages (ticket_id, author_kind, author_name, body, attachments, created_at)
SELECT id, 'user', name, message, attachments, created_at FROM support_requests;
