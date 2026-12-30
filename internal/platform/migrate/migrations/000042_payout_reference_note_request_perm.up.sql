-- T2 (Finance redesign): every payout gets a human reference ("PO-1042"), an optional owner note, and managers
-- can request payouts (new `request-payouts` permission; owners still approve). Additive, forward-only.
CREATE SEQUENCE IF NOT EXISTS payout_reference_seq START 1001;

ALTER TABLE payouts ADD COLUMN reference TEXT;
ALTER TABLE payouts ADD COLUMN note TEXT;

DO $$
DECLARE r RECORD;
BEGIN
  FOR r IN SELECT id FROM payouts ORDER BY created_at, id LOOP
    UPDATE payouts SET reference = 'PO-' || nextval('payout_reference_seq') WHERE id = r.id;
  END LOOP;
END $$;

ALTER TABLE payouts ALTER COLUMN reference SET DEFAULT ('PO-' || nextval('payout_reference_seq'));
ALTER TABLE payouts ALTER COLUMN reference SET NOT NULL;
CREATE UNIQUE INDEX uq_payout_reference ON payouts (reference);

-- The built-in Manager role gains `request-payouts` (an owner can still untick it per role).
UPDATE roles SET permissions = array_append(permissions, 'request-payouts')
WHERE kind = 'builtin' AND name = 'Manager' AND NOT ('request-payouts' = ANY(permissions));
