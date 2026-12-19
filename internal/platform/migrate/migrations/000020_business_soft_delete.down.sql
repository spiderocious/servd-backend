-- Reverting: fold any soft-deleted businesses back to 'suspended' so the restored 2-value CHECK holds.
UPDATE businesses SET status = 'suspended' WHERE status = 'deleted';
ALTER TABLE businesses
    DROP CONSTRAINT IF EXISTS businesses_status_check;
ALTER TABLE businesses
    ADD CONSTRAINT businesses_status_check CHECK (status IN ('active','suspended'));
ALTER TABLE businesses
    DROP COLUMN IF EXISTS deleted_reason,
    DROP COLUMN IF EXISTS deleted_at;
