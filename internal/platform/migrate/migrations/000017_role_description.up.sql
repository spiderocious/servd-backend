-- #10: the owner New/Edit-role screen has a "Description (optional)" field; RoleInput/RoleView had
-- no home for it. Nullable, free-text — a role is valid without one. Built-in/owner roles may carry a
-- canned description or none; custom roles set it from the form.
ALTER TABLE roles ADD COLUMN description TEXT;
