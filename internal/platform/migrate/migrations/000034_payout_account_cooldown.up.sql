-- C-08: a newly added payout account can receive payouts only after a cooldown (default 24h, set by the
-- service at creation). Existing accounts are usable immediately (usable_from = created_at).
ALTER TABLE payout_accounts ADD COLUMN usable_from TIMESTAMPTZ;
UPDATE payout_accounts SET usable_from = created_at;
ALTER TABLE payout_accounts ALTER COLUMN usable_from SET DEFAULT now();
ALTER TABLE payout_accounts ALTER COLUMN usable_from SET NOT NULL;

-- C-08: the owner's payout PIN (4 digits, hashed). Stored + changeable now; asking for it on send/approve
-- is a documented fast-follow.
CREATE TABLE payout_pins (
    business_id UUID        PRIMARY KEY REFERENCES businesses(id) ON DELETE CASCADE,
    pin_hash    TEXT        NOT NULL,
    changed_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
