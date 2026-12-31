DROP TABLE IF EXISTS partner_sessions;
DROP TABLE IF EXISTS partner_credentials;
ALTER TABLE partner_autopayout DROP COLUMN IF EXISTS alerts_enabled;
ALTER TABLE partners DROP COLUMN IF EXISTS login_alerts;
ALTER TABLE partners DROP COLUMN IF EXISTS logo_url;
ALTER TABLE partners DROP COLUMN IF EXISTS address;
ALTER TABLE partners DROP COLUMN IF EXISTS phone;
ALTER TABLE partners DROP COLUMN IF EXISTS legal_name;
