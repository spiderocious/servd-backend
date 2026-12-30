-- Sprint 016 — subscription module v2: make it a general, multi-subscription, provider-abstracted
-- module (not a single hardcoded SaaS-plan flow), with full Bachs support. Additive + forward-only
-- (pre-launch). The money side is UNCHANGED (charges post through wallet.Post as before); this
-- migration only reshapes the subscription/invoice schema the module reads.

-- 1. Drop the one-subscription-per-business constraint. A business can now hold several concurrent
--    subscriptions (today's SaaS plan is the first consumer, not the only one ever).
DROP INDEX IF EXISTS uq_subscription_business;

-- 2. What a subscription is FOR. 'platform_plan' is the existing SaaS tier (Starter/Pro/Business); a
--    future consumer registers its own purpose string. A free, namespaced string (NOT a foreign key)
--    so a second consumer needs only a constant in its own module, never a schema migration.
ALTER TABLE subscriptions ADD COLUMN purpose TEXT NOT NULL DEFAULT 'platform_plan';

-- 3. At most ONE subscription per (business, purpose) — replaces the old blanket one-per-business.
CREATE UNIQUE INDEX uq_subscription_business_purpose ON subscriptions (business_id, purpose);

-- 4. The second provider identifier Bachs needs alongside card_auth_ref (which keeps the pm_...
--    payment-method id). The cust_... customer id. NULL for Payshiga/Paystack (one slot suffices).
ALTER TABLE subscriptions ADD COLUMN card_customer_ref TEXT;

-- 5. The remainder still owed after ChargeNow (TotalAmount - ChargeNow), minor units. Collected at the
--    next cycle boundary, then zeroed. 0 when ChargeNow == TotalAmount (no second charge ever happens).
ALTER TABLE subscriptions ADD COLUMN remainder_minor BIGINT NOT NULL DEFAULT 0;

-- 6. Status model: add 'pending_setup' (hosted checkout created, card not yet added) and drop
--    'trialing' (the module has no trial concept — a trial is a CONSUMER's choice of ChargeNow). Any
--    existing 'trialing' row is pre-launch noise; move it to a valid new value before swapping the
--    CHECK so no row ever violates it. New rows default to pending_setup (a subscription is not active
--    until its card + ChargeNow land).
UPDATE subscriptions SET status = 'active' WHERE status = 'trialing';
ALTER TABLE subscriptions DROP CONSTRAINT IF EXISTS subscriptions_status_check;
ALTER TABLE subscriptions ALTER COLUMN status SET DEFAULT 'pending_setup';
ALTER TABLE subscriptions ADD CONSTRAINT subscriptions_status_check
    CHECK (status IN ('pending_setup','active','past_due','paused','cancelled'));

-- 7. Tag what KIND of subscription charge an invoice records (setup | period | retry), for billing
--    history. The money still flows through one wallet journal (JKindSubscriptionCharge); this is the
--    per-attempt audit label the billing view reads. NULL for pre-existing rows.
ALTER TABLE invoices ADD COLUMN charge_kind TEXT
    CHECK (charge_kind IN ('setup','period','retry') OR charge_kind IS NULL);
