-- Sprint 019 F3 (customers directory): when a table asks guests for their details
-- (tables.require_guest_name, now surfaced as "Ask for guest details"), the guest app may send a
-- phone number alongside the name. Phone is the grouping key for the Customers section: orders with
-- the same normalised phone roll up into one customer. Free text, nullable (staff-placed orders,
-- tables that don't ask, and guests who skip the field all have none); normalised and validated in
-- the order service, never trusted from the column.
ALTER TABLE orders ADD COLUMN guest_phone TEXT;

-- Supports the group-by-phone customers read + the per-customer order history (business-scoped,
-- keyed on phone). Partial index: only rows that actually carry a phone participate.
CREATE INDEX idx_order_business_guest_phone
  ON orders (business_id, guest_phone)
  WHERE guest_phone IS NOT NULL;
