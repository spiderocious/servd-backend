-- B-02: the plan catalogue mirrors the public landing page (landing-page/src/lib/plans.ts), which is the
-- source of truth for price, limits and benefits. Prices in NGN kobo: monthly; quarterly = 3 x monthly;
-- annual = 10 x monthly ("2 months free"). Limits are the ones the landing page promises (kitchen
-- access, waiter accounts, custom staff roles); -1 = unlimited. AI Snap is now on Starter too.
UPDATE plans SET
  prices   = '{"monthly":1000000,"quarterly":3000000,"annual":10000000}'::jsonb,
  limits   = '{"kitchens":1,"waiters":2,"custom_roles":0}'::jsonb,
  features = '{"ai_snap":true,"refund_approvals":false,"csv_export":false,"splits":false,"priority_support":false}'::jsonb
WHERE code = 'starter';

UPDATE plans SET
  prices   = '{"monthly":1500000,"quarterly":4500000,"annual":15000000}'::jsonb,
  limits   = '{"kitchens":2,"waiters":4,"custom_roles":2}'::jsonb,
  features = '{"ai_snap":true,"refund_approvals":true,"csv_export":true,"splits":true,"priority_support":false}'::jsonb
WHERE code = 'pro';

UPDATE plans SET
  prices   = '{"monthly":2500000,"quarterly":7500000,"annual":25000000}'::jsonb,
  limits   = '{"kitchens":-1,"waiters":-1,"custom_roles":-1}'::jsonb,
  features = '{"ai_snap":true,"refund_approvals":true,"csv_export":true,"splits":true,"priority_support":true}'::jsonb
WHERE code = 'business';
