-- Remove the storage-provider selection seeded by the up migration (FLAG-14).
DELETE FROM config_entries WHERE scope = 'global' AND scope_id IS NULL AND key = 'provider.storage';
