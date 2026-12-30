DROP TABLE IF EXISTS support_notes;
DROP TABLE IF EXISTS support_messages;
DROP INDEX IF EXISTS idx_support_status;
DROP INDEX IF EXISTS idx_support_user;
ALTER TABLE support_requests
    DROP COLUMN IF EXISTS resolved_at,
    DROP COLUMN IF EXISTS user_last_read_at,
    DROP COLUMN IF EXISTS last_message_at,
    DROP COLUMN IF EXISTS assignee_id,
    DROP COLUMN IF EXISTS user_id;
