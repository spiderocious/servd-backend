-- Sprint 021 P1: credentials now belong to the IDENTITY (identity_id, unique + not-null since 000057).
-- The legacy user_id is kept transitionally for readers not yet swapped (login/2FA/PIN), but new rows
-- are created identity-first and have no user_id. Make user_id nullable so those inserts succeed, while
-- keeping a plain UNIQUE on user_id so the old ON CONFLICT (user_id) upserts still infer the index.
-- Standard SQL UNIQUE treats NULLs as distinct, so identity-first rows (user_id = NULL) never collide
-- with each other. A later migration drops user_id entirely once no reader uses it.
ALTER TABLE credentials DROP CONSTRAINT IF EXISTS credentials_pkey;
ALTER TABLE credentials ALTER COLUMN user_id DROP NOT NULL;
ALTER TABLE credentials ADD CONSTRAINT uq_credentials_user UNIQUE (user_id);
