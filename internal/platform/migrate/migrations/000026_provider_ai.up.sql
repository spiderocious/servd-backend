-- sprint-008 RFC-002: seed the global AI-provider selection so the registry + admin provider-switcher
-- know about the new "ai" capability (it replaces "vision" as the switchable capability — AI work now
-- goes through AIService). Starts on "mock" like every other provider, so the platform boots and the
-- AI-Snap flow works in dev/CI keyless (deterministic two-dish output). Idempotent:
-- ON CONFLICT (scope, scope_id, key) DO NOTHING, so a re-run is a no-op.
--
-- provider.vision is intentionally LEFT in place for one release (no hard cutover) — the registry now
-- reads provider.ai, but an older row lingering does no harm; a later migration removes it.
INSERT INTO config_entries (scope, scope_id, key, value) VALUES
    ('global', NULL, 'provider.ai', '"mock"'::jsonb)
ON CONFLICT (scope, scope_id, key) DO NOTHING;
