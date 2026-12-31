ALTER TABLE wallets DROP CONSTRAINT IF EXISTS wallets_owner_type_check;
ALTER TABLE wallets ADD CONSTRAINT wallets_owner_type_check
    CHECK (owner_type IN ('platform','business','branch'));

DROP INDEX IF EXISTS idx_business_referred_by;
ALTER TABLE businesses DROP COLUMN IF EXISTS referred_by_partner_id;

DROP TABLE IF EXISTS partner_accrual_config;
DROP TABLE IF EXISTS partner_accruals;
DROP TABLE IF EXISTS partner_referral_codes;
DROP TABLE IF EXISTS partners;
