-- Reverse sprint 021 P1 identity/membership split. Restores the business-scoped email-uniqueness index
-- and drops the identities layer. (Destructive on identities data, which is fine — it is derived.)
DROP INDEX IF EXISTS uq_credentials_identity;
ALTER TABLE credentials DROP COLUMN IF EXISTS identity_id;

DROP INDEX IF EXISTS idx_user_identity;
ALTER TABLE users DROP COLUMN IF EXISTS identity_id;
CREATE UNIQUE INDEX uq_user_email ON users (business_id, lower(email)) WHERE email IS NOT NULL;

DROP TABLE IF EXISTS identities;
