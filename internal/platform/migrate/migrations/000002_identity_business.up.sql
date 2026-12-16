-- 000002 — identity + business/tenancy (RFC §3a, §3b, §5). Postgres is the source of truth.
-- Tenancy spine: Business → Branch → Area; Business → User → Role; plus credentials, sessions,
-- devices, settings, and the guest's table tokens.

-- ---------------------------------------------------------------------------
-- Business (tenant root) + its subscription-less core (subscription lands §5)
-- ---------------------------------------------------------------------------
CREATE TABLE businesses (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    name           TEXT        NOT NULL,
    slug           TEXT        NOT NULL,
    type           TEXT,                                   -- restaurant type (ref data)
    status         TEXT        NOT NULL DEFAULT 'active' CHECK (status IN ('active','suspended')),
    timezone       TEXT        NOT NULL DEFAULT 'Africa/Lagos',
    currency       TEXT        NOT NULL DEFAULT 'NGN',
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX uq_business_slug ON businesses (slug);

CREATE TABLE branches (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    name           TEXT        NOT NULL,
    address        TEXT,
    state          TEXT,                                   -- NG state (ref data)
    lga            TEXT,
    is_default     BOOLEAN     NOT NULL DEFAULT false,
    status         TEXT        NOT NULL DEFAULT 'active' CHECK (status IN ('active','inactive')),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_branch_business ON branches (business_id);

CREATE TABLE areas (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id      UUID        NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    name           TEXT        NOT NULL,                   -- 'Main hall', 'Terrace', 'VIP'
    sort_order     INT         NOT NULL DEFAULT 0,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_area_branch ON areas (branch_id);

-- ---------------------------------------------------------------------------
-- Roles & permissions (RFC §3b.iii, §3d.v — the 14-permission RBAC enum)
-- ---------------------------------------------------------------------------
CREATE TABLE roles (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    name           TEXT        NOT NULL,
    kind           TEXT        NOT NULL CHECK (kind IN ('owner','builtin','custom')),
    permissions    TEXT[]      NOT NULL DEFAULT '{}',      -- subset of the 14-value perm enum
    branch_only    BOOLEAN     NOT NULL DEFAULT false,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_role_business ON roles (business_id);

-- ---------------------------------------------------------------------------
-- Users + credentials (RFC §3b.i–ii). Contact may be email or "passcode only"
-- (kitchen staff, no login). OTP codes live in Redis, not here.
-- ---------------------------------------------------------------------------
CREATE TABLE users (
    id              UUID       PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     UUID       NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    name            TEXT       NOT NULL,
    email           TEXT,
    phone           TEXT,
    status          TEXT       NOT NULL DEFAULT 'active' CHECK (status IN ('active','disabled')),
    role_id         UUID       REFERENCES roles(id) ON DELETE SET NULL,
    home_branch_id  UUID       REFERENCES branches(id) ON DELETE SET NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_user_business ON users (business_id);
-- email is unique per business when present (not globally — the same person may own two brands)
CREATE UNIQUE INDEX uq_user_email ON users (business_id, lower(email)) WHERE email IS NOT NULL;

CREATE TABLE credentials (
    user_id         UUID       PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    password_hash   TEXT,                                  -- Argon2id, optional
    totp_secret     TEXT,
    backup_codes    TEXT[]     NOT NULL DEFAULT '{}',
    pin_hash        TEXT,                                  -- staff device PIN, Argon2id
    pin_fails       INT        NOT NULL DEFAULT 0,
    pin_locked      BOOLEAN    NOT NULL DEFAULT false,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Refresh/session rows — stored for rotation (not revocation yet, 1c.iv). The row exists so
-- "signed-in devices" can list + delete them, and a sid denylist can switch on later.
CREATE TABLE sessions (
    id              UUID       PRIMARY KEY DEFAULT gen_random_uuid(),  -- the sid claim
    user_id         UUID       NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    business_id     UUID       NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    device_label    TEXT,
    refresh_hash    TEXT       NOT NULL,                   -- sha256 of the opaque refresh token
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_used_at    TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at      TIMESTAMPTZ NOT NULL,
    revoked_at      TIMESTAMPTZ
);
CREATE INDEX idx_session_user ON sessions (user_id);
CREATE UNIQUE INDEX uq_session_refresh ON sessions (refresh_hash);

-- Devices (shared kitchen screen / register) — RFC §3g.vi
CREATE TABLE devices (
    id              UUID       PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id     UUID       NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    branch_id       UUID       NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    kind            TEXT       NOT NULL CHECK (kind IN ('kitchen','register')),
    label           TEXT       NOT NULL,
    locked          BOOLEAN    NOT NULL DEFAULT false,
    last_seen_at    TIMESTAMPTZ,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_device_branch ON devices (branch_id);

-- Table tokens — the guest's ENTIRE identity (RFC §3b.v). Opaque token baked into a QR.
CREATE TABLE table_tokens (
    token           TEXT       PRIMARY KEY,                -- opaque, baked into the QR
    table_id        UUID       NOT NULL,                   -- FK added with the menu/table schema
    branch_id       UUID       NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    business_id     UUID       NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    active          BOOLEAN    NOT NULL DEFAULT true,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_tabletoken_branch ON table_tokens (branch_id);

-- Per-business settings blob (runtime prefs/flags live in config_entries; this is the 1:1 doc).
CREATE TABLE business_settings (
    business_id     UUID       PRIMARY KEY REFERENCES businesses(id) ON DELETE CASCADE,
    settings        JSONB      NOT NULL DEFAULT '{}'::jsonb,
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
