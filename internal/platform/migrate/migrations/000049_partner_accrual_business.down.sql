DROP INDEX IF EXISTS idx_partner_accrual_business;
ALTER TABLE partner_accruals DROP COLUMN IF EXISTS business_id;
