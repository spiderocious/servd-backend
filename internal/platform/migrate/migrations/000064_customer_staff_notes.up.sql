-- Sprint 019 F3 (customer-detail redesign): "Staff notes" on the customer Profile sidebar — a team
-- thread a staff member writes about a guest (distinct from the guest-left "kitchen notes", which are
-- derived from orders.note). A customer is identified by (business_id, guest_phone), the same grouping
-- key the Customers section uses; notes are deleted when the customer's PII is deleted (handled in Go).
CREATE TABLE customer_staff_notes (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id    UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    guest_phone    TEXT        NOT NULL,
    author_user_id UUID        NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    body           TEXT        NOT NULL,
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- Newest-first reads scoped to one customer within one business.
CREATE INDEX customer_staff_notes_business_phone
    ON customer_staff_notes (business_id, guest_phone, created_at DESC);
