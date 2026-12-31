-- QA (sprint 022): refresh-token reuse detection. A rotated session remembers the hash it just replaced; if
-- that old token is ever presented again it was stolen or replayed, so the whole session is revoked.
ALTER TABLE sessions ADD COLUMN prev_refresh_hash TEXT;
CREATE INDEX sessions_prev_refresh_hash ON sessions (prev_refresh_hash) WHERE prev_refresh_hash IS NOT NULL;
