-- Sprint 016 (Bachs gaps) — the refund charge id. Bachs returns TWO ids for one payment in different
-- namespaces: a checkout_id ("chk_...", what we settle/verify on, stored in provider_ref) and a charge
-- id ("ch_...", found at charge.payment_id on a retrieved/completed checkout). Bachs's refund API is
-- keyed on the CHARGE id, not the checkout id — so refunding with provider_ref would send the wrong
-- identifier (confirmed live, research/sandbox-verified/full-e2e-run.md). provider_ref cannot carry it:
-- MarkPaymentSuccessful COALESCEs provider_ref so it is never overwritten once the checkout_id is set.
-- This dedicated column holds the charge id, captured on verify/webhook, and is what Refund sends as
-- charge_id. NULL for Payshiga/Paystack — their single provider_ref already IS their refund key.
-- Additive, forward-only (pre-launch).
ALTER TABLE payments ADD COLUMN charge_ref TEXT;
