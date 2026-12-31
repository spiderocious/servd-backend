DROP TABLE IF EXISTS operator_roles;
ALTER TABLE admin_users ADD CONSTRAINT admin_users_role_check CHECK (role IN ('super_admin','support','finance_ops','read_only'));
