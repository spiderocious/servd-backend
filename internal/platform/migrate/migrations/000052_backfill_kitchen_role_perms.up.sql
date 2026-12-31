-- Backfill the built-in Kitchen role's permissions for businesses created before 2026-12-18.
--
-- Built-in roles are seeded only at signup (identity.builtinRoles) and are immutable (UpdateRole rejects
-- kind='builtin'), so when Kitchen gained `take-orders` + `table-calls` (it needs them to read the ticket
-- board — RequireTakeOrders gates it) older businesses kept the old {mark-served, sold-out} set and their
-- Kitchen staff hit "You don't have access to the kitchen screen" / 403s on the kitchen board.
--
-- ADDITIVE ONLY: unions the missing permissions in; never removes one. Idempotent (re-running is a no-op).
-- Scoped to kind = 'builtin' AND name = 'Kitchen' so custom roles (even ones named "Kitchen") are untouched.
UPDATE roles
SET permissions = ARRAY(
    SELECT DISTINCT p FROM unnest(permissions || ARRAY['take-orders', 'table-calls']) AS p ORDER BY p
)
WHERE kind = 'builtin'
  AND name = 'Kitchen'
  AND NOT (permissions @> ARRAY['take-orders', 'table-calls']);
