DROP INDEX IF EXISTS idx_order_business_guest_phone;
ALTER TABLE orders DROP COLUMN IF EXISTS guest_phone;
