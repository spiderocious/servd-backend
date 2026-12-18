-- Switch the global OTP provider from the mock (which only logs the code) to the real email sender,
-- so login/signup codes are actually delivered as email in production. The "email" OTP sender is
-- registered in buildProviders when a mail key is present, reusing the same Resend emailer that
-- backs provider.email. Before this, provider.otp was seeded to "mock" in 000001 and no real OTP
-- sender existed — codes were only written to the logs.
--
-- Scoped to value = '"mock"' so this only promotes the stale seeded default; it never clobbers a
-- selection an admin changed deliberately via the config/provider UI.
UPDATE config_entries
SET value = '"email"'::jsonb, updated_at = now()
WHERE scope = 'global' AND scope_id IS NULL
  AND key = 'provider.otp'
  AND value = '"mock"'::jsonb;
