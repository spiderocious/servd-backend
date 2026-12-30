UPDATE roles SET permissions = array_remove(permissions, 'request-payouts');
DROP INDEX IF EXISTS uq_payout_reference;
ALTER TABLE payouts DROP COLUMN IF EXISTS note;
ALTER TABLE payouts DROP COLUMN IF EXISTS reference;
DROP SEQUENCE IF EXISTS payout_reference_seq;
