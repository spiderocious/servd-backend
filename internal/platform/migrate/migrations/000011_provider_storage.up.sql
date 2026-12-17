-- FLAG-14: seed the global storage-provider selection so the registry + admin provider-switcher
-- know about the new BlobStorage capability. Starts on "mock" like every other provider, so the
-- platform boots and the upload → AI-Snap flow works in dev/CI without a cloud account. Idempotent:
-- ON CONFLICT (uq_config: scope, scope_id, key) DO NOTHING, so a re-run is a no-op.
INSERT INTO config_entries (scope, scope_id, key, value) VALUES
    ('global', NULL, 'provider.storage', '"mock"'::jsonb)
ON CONFLICT (scope, scope_id, key) DO NOTHING;
