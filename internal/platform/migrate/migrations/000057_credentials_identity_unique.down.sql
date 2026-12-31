-- Reverse the plain unique; restore the partial index form from 000056.
ALTER TABLE credentials DROP CONSTRAINT IF EXISTS uq_credentials_identity;
ALTER TABLE credentials ALTER COLUMN identity_id DROP NOT NULL;
CREATE UNIQUE INDEX uq_credentials_identity ON credentials (identity_id) WHERE identity_id IS NOT NULL;
