-- Restore credentials.user_id as a NOT NULL primary key (reverse of the transitional nullable move).
-- Rows created identity-first with a NULL user_id would block this; drop them (they are unreachable by
-- the legacy user_id path anyway).
ALTER TABLE credentials DROP CONSTRAINT IF EXISTS uq_credentials_user;
DELETE FROM credentials WHERE user_id IS NULL;
ALTER TABLE credentials ALTER COLUMN user_id SET NOT NULL;
ALTER TABLE credentials ADD PRIMARY KEY (user_id);
