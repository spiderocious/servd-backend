-- Sprint 022 (Cosmos): operator roles are data, editable like restaurant roles (D22-26). The four built-in
-- operator roles are seeded by the app from the platform templates at start-up (and "Reset to default"
-- restores them); this table holds them plus any role a super admin creates. admin_users.role now
-- references a role key instead of a fixed list.
CREATE TABLE operator_roles (
    key              TEXT        PRIMARY KEY,
    name             TEXT        NOT NULL,
    permissions      TEXT[]      NOT NULL DEFAULT '{}',
    builtin          BOOLEAN     NOT NULL DEFAULT FALSE,
    template_version INT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);
ALTER TABLE admin_users DROP CONSTRAINT IF EXISTS admin_users_role_check;
