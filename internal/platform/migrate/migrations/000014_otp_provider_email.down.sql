-- Revert the global OTP provider to the mock. Scoped to value = '"email"' so a down-migration only
-- undoes the exact change 000014.up made and leaves any later admin selection alone.
UPDATE config_entries
SET value = '"mock"'::jsonb, updated_at = now()
WHERE scope = 'global' AND scope_id IS NULL
  AND key = 'provider.otp'
  AND value = '"email"'::jsonb;
