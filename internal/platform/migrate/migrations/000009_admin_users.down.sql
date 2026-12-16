ALTER TABLE businesses
    DROP COLUMN IF EXISTS suspended_by,
    DROP COLUMN IF EXISTS suspended_at,
    DROP COLUMN IF EXISTS suspended_reason;

DROP TABLE IF EXISTS admin_users;
