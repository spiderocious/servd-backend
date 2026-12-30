-- Reverse sprint 016 subscription v2. Note: a down of the status enum restores the old set INCLUDING
-- 'trialing'; any 'pending_setup' row is moved to 'past_due' first so it doesn't violate the old CHECK.
ALTER TABLE invoices DROP COLUMN charge_kind;

UPDATE subscriptions SET status = 'past_due' WHERE status = 'pending_setup';
ALTER TABLE subscriptions DROP CONSTRAINT IF EXISTS subscriptions_status_check;
ALTER TABLE subscriptions ALTER COLUMN status SET DEFAULT 'trialing';
ALTER TABLE subscriptions ADD CONSTRAINT subscriptions_status_check
    CHECK (status IN ('trialing','active','past_due','paused','cancelled'));

ALTER TABLE subscriptions DROP COLUMN remainder_minor;
ALTER TABLE subscriptions DROP COLUMN card_customer_ref;
ALTER TABLE subscriptions DROP COLUMN purpose;

DROP INDEX IF EXISTS uq_subscription_business_purpose;
CREATE UNIQUE INDEX uq_subscription_business ON subscriptions (business_id);
