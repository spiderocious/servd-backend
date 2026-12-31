-- Sprint 019 F4: let a guest optionally give an email at checkout so we can send them the receipt
-- (email 17). Mirrors guest_name (000031) and guest_phone (000045). Optional; NULL = no receipt email.
ALTER TABLE orders ADD COLUMN guest_email TEXT;
