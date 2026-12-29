DELETE FROM calls WHERE source = 'staff';
ALTER TABLE calls DROP CONSTRAINT IF EXISTS calls_source_check;
ALTER TABLE calls ADD CONSTRAINT calls_source_check CHECK (source IN ('guest','kitchen'));
