-- Sprint 019 F4: GeoIP becomes an admin-switchable provider (like payment/email/ai). Default noop so
-- no user IP leaves the building until an admin opts into a real provider. Values: noop | mock | ipapi.
-- The geoip.Selector defaults to noop when the key is absent, so this is purely for admin visibility
-- + an explicit default row. Additive; a rollback deletes the one row.
-- Default to the real hosted lookup (ipapi) per Feranmi's call — sign-in emails show a real location.
-- Admins can switch to noop/mock any time via the admin console (config_entries provider.geoip).
INSERT INTO config_entries (scope, scope_id, key, value)
VALUES ('global', NULL, 'provider.geoip', '"ipapi"'::jsonb)
ON CONFLICT DO NOTHING;
