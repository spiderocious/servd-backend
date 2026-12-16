-- Phase 5 down — reverse 000007 in FK-safe order.

-- restore the 000006 payouts shape
ALTER TABLE payouts DROP CONSTRAINT IF EXISTS payouts_status_check;
ALTER TABLE payouts
    DROP COLUMN IF EXISTS requested_by,
    DROP COLUMN IF EXISTS approved_by,
    DROP COLUMN IF EXISTS approved_at,
    DROP COLUMN IF EXISTS failure_reason,
    ALTER COLUMN status SET DEFAULT 'processing';
ALTER TABLE payouts
    ADD CONSTRAINT payouts_status_check
    CHECK (status IN ('processing','completed','failed'));

ALTER TABLE payments DROP CONSTRAINT IF EXISTS fk_payment_subscription;
DROP TABLE IF EXISTS invoices;
DROP TABLE IF EXISTS subscriptions;
DROP TABLE IF EXISTS plans;
