-- Roles pick which staff apps they can open (sprint 020 A-02).
--
-- Until now the kitchen/waiter app a staff account landed in was decided by the role NAME ("Kitchen" →
-- kitchen, "Waiter" → waiter, everything else → whatever door they knocked on). That left Manager, Cashier
-- and every custom role with no say. `apps` makes it an explicit, per-role setting: the subset of
-- {kitchen, waiter} the role may sign in to. The owner role is audience=owner and never uses it ('{}').
--
-- Additive + forward-only. Backfill keeps every existing role working exactly as it can today:
--   Kitchen → kitchen · Waiter → waiter · Manager → both · Cashier → waiter
--   custom  → both if it can take orders (kitchen/waiter boards need it), else waiter only.
ALTER TABLE roles
    ADD COLUMN apps TEXT[] NOT NULL DEFAULT '{}',
    ADD CONSTRAINT roles_apps_valid CHECK (apps <@ ARRAY['kitchen', 'waiter']::text[]);

UPDATE roles SET apps = ARRAY['kitchen']           WHERE kind = 'builtin' AND name = 'Kitchen';
UPDATE roles SET apps = ARRAY['waiter']            WHERE kind = 'builtin' AND name = 'Waiter';
UPDATE roles SET apps = ARRAY['kitchen', 'waiter'] WHERE kind = 'builtin' AND name = 'Manager';
UPDATE roles SET apps = ARRAY['waiter']            WHERE kind = 'builtin' AND name = 'Cashier';
UPDATE roles SET apps = CASE WHEN 'take-orders' = ANY(permissions) THEN ARRAY['kitchen', 'waiter'] ELSE ARRAY['waiter'] END
WHERE kind = 'custom';
