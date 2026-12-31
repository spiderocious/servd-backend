-- Sprint 022 (Cosmos) D22-22: when a restaurant turns on "manager approval for refunds" (a plan feature),
-- a refund is REQUESTED first and APPROVED by someone else (never the requester). This table is the queue.
CREATE TABLE refund_requests (
    id            UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    business_id   UUID        NOT NULL REFERENCES businesses(id) ON DELETE CASCADE,
    payment_id    UUID        NOT NULL,
    amount_minor  BIGINT,
    reason        TEXT,
    requested_by  UUID        NOT NULL,
    status        TEXT        NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','rejected')),
    decided_by    UUID,
    decided_at    TIMESTAMPTZ,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX refund_requests_business_status ON refund_requests (business_id, status, created_at DESC);
