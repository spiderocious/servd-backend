-- Sprint 021 (auth revamp) P1 — split IDENTITY (the person: email + credentials) from MEMBERSHIP
-- (where they work: a `users` row = business + role). This is the keystone of multi-business/multi-access.
--
-- Decisions baked in (RFC §Locked product decisions):
--   D1  — a person may hold MULTIPLE roles in the SAME business ⇒ NO unique(business_id, identity_id).
--   D2  — one credential row per identity; keep-newest if a collision ever existed (none today).
--   D10 — production is test data; destructive is allowed. This migration is still written additively
--         (new table + nullable fkeys + backfill) so it is replayable on a fresh DB and the build stays
--         green while readers are swapped incrementally; credentials.user_id is kept until a later
--         migration drops it.
--
-- What this does NOT do: it does not move the ~15 branch-scoped operational FKs (orders/tables/menu/…)
-- or drop the branch layer. Per D5/D9 a branch stays as each business's single default branch; "branch"
-- just stops being a user-facing concept. Business = restaurant, which is already 100% the live reality.

-- 1) identities — the global person. Email is globally unique HERE (the rule leaves service code).
CREATE TABLE identities (
    id         uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    email      text NOT NULL,
    name       text NOT NULL,
    phone      text,
    status     text NOT NULL DEFAULT 'active',
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT identities_status_check CHECK (status IN ('active', 'disabled'))
);
CREATE UNIQUE INDEX uq_identity_email ON identities (lower(email));

-- 2) users becomes the MEMBERSHIP row: add identity_id (nullable for now; backfilled below, then set
--    NOT NULL once every row has one). Keep id/business_id/role_id/home_branch_id so all 13 operational
--    FKs onto users.id are untouched.
ALTER TABLE users ADD COLUMN identity_id uuid REFERENCES identities(id) ON DELETE CASCADE;

-- 3) Backfill: one identity per DISTINCT email (D2: keep the most-recently-updated row's name/phone on a
--    collision; today there are 0 collisions so this is a straight 1:1). Rows with a NULL email (none in
--    practice for owner/staff) get their own identity keyed on a synthetic address so the NOT NULL +
--    unique still hold; such a row can't log in by email anyway.
INSERT INTO identities (email, name, phone, status, created_at, updated_at)
SELECT DISTINCT ON (lower(u.email))
       lower(u.email), u.name, u.phone, 'active', u.created_at, u.updated_at
FROM users u
WHERE u.email IS NOT NULL
ORDER BY lower(u.email), u.updated_at DESC;

UPDATE users u
SET identity_id = i.id
FROM identities i
WHERE u.email IS NOT NULL AND lower(u.email) = i.email;

-- Emailless users (edge case): mint a throwaway identity each so the column can go NOT NULL.
INSERT INTO identities (email, name, phone, status)
SELECT 'noemail+' || u.id::text || '@servd.invalid', u.name, u.phone, u.status
FROM users u WHERE u.identity_id IS NULL;
UPDATE users u
SET identity_id = i.id
FROM identities i
WHERE u.identity_id IS NULL AND i.email = 'noemail+' || u.id::text || '@servd.invalid';

ALTER TABLE users ALTER COLUMN identity_id SET NOT NULL;

-- 4) Drop the business-scoped email-uniqueness index. Per D1 a person may hold several memberships in a
--    business, and email uniqueness now lives on identities. Membership identity is (business_id,
--    identity_id, role_id) but is deliberately NOT unique (D1 allows Owner + Waiter in one business).
DROP INDEX IF EXISTS uq_user_email;
CREATE INDEX idx_user_identity ON users (identity_id);

-- 5) credentials gain identity_id (additive). Backfill from the user's identity. Keep user_id + its PK
--    working so every existing credential query still resolves while readers are swapped; a later
--    migration drops user_id. D2: if two user rows ever shared an identity (not today), keep the
--    most-recently-updated credential row for that identity.
ALTER TABLE credentials ADD COLUMN identity_id uuid REFERENCES identities(id) ON DELETE CASCADE;
UPDATE credentials c SET identity_id = u.identity_id FROM users u WHERE u.id = c.user_id;

-- De-dupe to one credential row per identity (keep newest), then enforce uniqueness so identity-keyed
-- reads are unambiguous. (No-op today: 0 shared identities.)
DELETE FROM credentials c
USING credentials c2
WHERE c.identity_id = c2.identity_id
  AND c.updated_at < c2.updated_at;
CREATE UNIQUE INDEX uq_credentials_identity ON credentials (identity_id) WHERE identity_id IS NOT NULL;
