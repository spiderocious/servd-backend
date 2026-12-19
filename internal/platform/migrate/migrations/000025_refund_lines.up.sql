-- #19 (Reports · per-item refunds): attribute each refund to the order lines it reverses, so the
-- sales report can show refunds (and net) per item, not just a payment-level total.
--
-- The refund UI refunds a whole payment (or an amount), not a hand-picked line, so attribution is
-- derived: a refund is apportioned across the order's lines in proportion to each line's total, with
-- the rounding remainder assigned to the largest line so the per-line amounts sum EXACTLY to the
-- refund amount (no money is lost or invented). refund_id groups the lines of one refund attempt
-- (the same id used as the ledger idempotency key), so the attribution and the ledger journal agree.
CREATE TABLE refund_lines (
    id                 UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    refund_id          UUID        NOT NULL,                               -- groups one refund's lines
    payment_id         UUID        NOT NULL REFERENCES payments(id) ON DELETE CASCADE,
    order_id           UUID,                                               -- soft ref (order may be archived)
    order_line_id      UUID        NOT NULL,                               -- the reversed line
    item_id            UUID        NOT NULL,                               -- for grouping in the report
    item_name_snapshot TEXT        NOT NULL,                               -- stable label, like order_lines
    qty                INT         NOT NULL,                               -- qty attributed (0 for a pure value split)
    amount_minor       BIGINT      NOT NULL CHECK (amount_minor >= 0),     -- refunded amount for this line
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_refund_lines_payment ON refund_lines (payment_id);
CREATE INDEX idx_refund_lines_item    ON refund_lines (item_id);
