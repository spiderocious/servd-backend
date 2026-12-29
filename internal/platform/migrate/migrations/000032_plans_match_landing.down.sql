UPDATE plans SET
  prices   = '{"monthly":500000,"quarterly":1350000,"annual":5000000}'::jsonb,
  limits   = '{"staff":3,"kitchens":1,"custom_roles":0,"categories":5,"items":50}'::jsonb,
  features = '{"ai_snap":false,"refund_approvals":false,"csv_export":false,"splits":false,"priority_support":false}'::jsonb
WHERE code = 'starter';
UPDATE plans SET
  prices   = '{"monthly":1500000,"quarterly":4050000,"annual":15000000}'::jsonb,
  limits   = '{"staff":15,"kitchens":3,"custom_roles":5,"categories":50,"items":500}'::jsonb
WHERE code = 'pro';
UPDATE plans SET
  prices   = '{"monthly":4000000,"quarterly":10800000,"annual":40000000}'::jsonb,
  limits   = '{"staff":-1,"kitchens":-1,"custom_roles":-1,"categories":-1,"items":-1}'::jsonb
WHERE code = 'business';
