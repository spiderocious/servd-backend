-- Phase 6 down — reverse 000008.
ALTER TABLE table_tokens DROP CONSTRAINT IF EXISTS fk_table_token_table;
DROP TABLE IF EXISTS table_scans;
