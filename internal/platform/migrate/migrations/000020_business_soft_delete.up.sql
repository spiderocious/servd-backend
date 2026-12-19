-- Owner gap (c): "Delete restaurant account" (Settings → danger zone). SOFT delete only — the owner
-- marks the business deleted (type-the-name-to-confirm at the edge); no row is purged here. A hard
-- purge + the data-retention policy is a separate, later decision, so this only extends the lifecycle
-- with a third status and records when/why. The existing money-path suspension gate already blocks
-- any status other than 'active', so a 'deleted' business is locked out by the same mechanism as a
-- suspended one; deletion additionally revokes the tenant's sessions (in the service) so it bites now.
ALTER TABLE businesses
    DROP CONSTRAINT IF EXISTS businesses_status_check;
ALTER TABLE businesses
    ADD CONSTRAINT businesses_status_check CHECK (status IN ('active','suspended','deleted'));
ALTER TABLE businesses
    ADD COLUMN IF NOT EXISTS deleted_at     TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS deleted_reason TEXT;
