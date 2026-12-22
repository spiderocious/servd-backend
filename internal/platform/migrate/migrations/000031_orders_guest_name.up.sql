-- note-2 #42 follow-up: when a table asks guests for their name (tables.require_guest_name), the
-- guest app sends it with the order so the kitchen, waiter and owner can call the order by name.
-- Free text, nullable (staff-placed orders and tables that don't ask have none); validated and
-- trimmed in the order service, never trusted from the column.
ALTER TABLE orders ADD COLUMN guest_name TEXT;
