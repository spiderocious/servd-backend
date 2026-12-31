-- Sprint 019 F2 (Settings redo): the profile + security surface the partner Settings screen needs.
-- The partner realm is its own principal (separate from owner/users), so these mirror the identity
-- module's 2FA + signed-in-devices + account fields on partner-owned tables. All additive.

-- 1) Extended profile fields (Settings → Profile): a legal/company name, contact phone, address, a
--    logo URL (upload sets it), and a per-partner login-alerts toggle (Settings → Security).
ALTER TABLE partners ADD COLUMN legal_name          TEXT    NOT NULL DEFAULT '';
ALTER TABLE partners ADD COLUMN phone               TEXT    NOT NULL DEFAULT '';
ALTER TABLE partners ADD COLUMN address             TEXT    NOT NULL DEFAULT '';
ALTER TABLE partners ADD COLUMN logo_url            TEXT    NOT NULL DEFAULT '';
ALTER TABLE partners ADD COLUMN login_alerts        BOOLEAN NOT NULL DEFAULT true;

-- 2) Payout alerts toggle (Settings → Payouts): email + in-app alerts when a payout is requested,
--    sent or fails. Lives with the rest of the auto-payout config.
ALTER TABLE partner_autopayout ADD COLUMN alerts_enabled BOOLEAN NOT NULL DEFAULT true;

-- 3) Partner 2FA (TOTP). Mirrors identity's credentials: a staged secret becomes active only once the
--    partner proves a code (enabled_at set). "secret present AND enabled_at set" = 2FA on.
CREATE TABLE partner_credentials (
    partner_id   UUID        PRIMARY KEY REFERENCES partners(id) ON DELETE CASCADE,
    totp_secret  TEXT,                               -- base32 shared secret; null = not enrolled
    enabled_at   TIMESTAMPTZ,                        -- set when the partner confirms a code; null = staged/off
    backup_codes TEXT[]      NOT NULL DEFAULT '{}',  -- hashed one-time recovery codes
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 4) Partner sessions (Settings → Security "Signed-in devices"). The login/verify flow mints a row;
--    the partner authenticator checks it is not revoked; the UI lists + signs out. token_hash is the
--    sha256 of the opaque partner token, so a session can be matched to the bearer that created it.
CREATE TABLE partner_sessions (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    partner_id   UUID        NOT NULL REFERENCES partners(id) ON DELETE CASCADE,
    token_hash   TEXT        NOT NULL,               -- sha256 of the opaque session token
    device_label TEXT        NOT NULL DEFAULT '',    -- e.g. "MacBook Pro · Chrome" (from UA)
    ip           TEXT,                               -- client IP at login (geo + audit)
    location     TEXT,                               -- resolved from ip, e.g. "Lagos, NG"; null if unresolved
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at   TIMESTAMPTZ
);
CREATE INDEX idx_partner_session_partner ON partner_sessions (partner_id) WHERE revoked_at IS NULL;
CREATE UNIQUE INDEX uq_partner_session_token ON partner_sessions (token_hash);
