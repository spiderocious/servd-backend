-- #4 / owner gap (d): enrich signed-in-device rows with the context the Settings → Security screen
-- shows — the client IP a session was created from, and a human location resolved from it. The
-- device label column already exists (000002); this adds the two it was missing. Both nullable:
-- older sessions and any login where geo-IP is unconfigured simply carry null, and the UI renders
-- only what is present (never a fabricated location).
ALTER TABLE sessions
    ADD COLUMN ip       TEXT,   -- client IP the session was created from (for geo + audit)
    ADD COLUMN location TEXT;   -- human location resolved from ip at login, e.g. "Lagos, NG"; null if unresolved
