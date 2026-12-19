-- #8 (owner Staff screen "Last active"): record when a user last authenticated.
-- Stamped on every token mint (login + refresh); NULL for an invited staffer who has never
-- signed in. Distinct from devices.last_seen_at, which tracks shared kitchen/register screens.
ALTER TABLE users ADD COLUMN last_seen_at TIMESTAMPTZ;
