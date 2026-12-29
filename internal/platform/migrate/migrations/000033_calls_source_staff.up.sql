-- A-04/N-05: a waiter's "Call for help" creates a call with source='staff'. The original CHECK only
-- allowed 'guest' and 'kitchen', so every staff call failed to save. Widen it.
ALTER TABLE calls DROP CONSTRAINT IF EXISTS calls_source_check;
ALTER TABLE calls ADD CONSTRAINT calls_source_check CHECK (source IN ('guest','kitchen','staff'));
