-- forward-only in practice; the permission rewrite is not reversible.
DROP TABLE IF EXISTS membership_grants;
DROP TABLE IF EXISTS membership_roles;
ALTER TABLE roles DROP COLUMN IF EXISTS template_version;
ALTER TABLE roles DROP COLUMN IF EXISTS template_key;
ALTER TABLE users DROP COLUMN IF EXISTS status_note;
