-- Remove the AI-provider selection seeded by the up migration (sprint-008 RFC-002). provider.vision
-- was left untouched by the up, so there's nothing to restore for it here.
DELETE FROM config_entries WHERE scope = 'global' AND scope_id IS NULL AND key = 'provider.ai';
