-- Phase 7 — admin principals (RFC §7a.i). Servd platform operators, SEPARATE from business users:
-- their own table, their own roles (super_admin|support|finance_ops|read_only). Admin auth reuses
-- the JWT library (§5) with aud:admin and the OTP challenge flow; there are no passwords here. A
-- bootstrap super_admin is upserted from an env-provided email at boot (emails are env, never
-- committed), so this migration only creates the table.
CREATE TABLE admin_users (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    email       TEXT        NOT NULL UNIQUE,
    name        TEXT        NOT NULL DEFAULT '',
    role        TEXT        NOT NULL DEFAULT 'read_only'
                  CHECK (role IN ('super_admin','support','finance_ops','read_only')),
    active      BOOLEAN     NOT NULL DEFAULT true,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_seen_at TIMESTAMPTZ
);

-- businesses already carry status IN ('active','suspended') (migration 000002); the admin console
-- (RFC §7d.i suspend/reactivate) flips that column and records WHY here. A suspended business's
-- guest + staff flows are blocked at the edge; businesses.status stays the source of truth.
ALTER TABLE businesses
    ADD COLUMN IF NOT EXISTS suspended_reason TEXT,
    ADD COLUMN IF NOT EXISTS suspended_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS suspended_by UUID REFERENCES admin_users(id);
