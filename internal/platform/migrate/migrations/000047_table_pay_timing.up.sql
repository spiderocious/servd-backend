-- Sprint 019 S1 (#32): per-table choice of when guests pay. 'after' (default) = pay after service
-- (today's dine-in behaviour); 'before' = pay in-app before the kitchen gets the order, using the
-- existing hosted_url pay-before checkout. Per-table so a venue can mix (e.g. a takeaway counter table
-- is pay-before while dine-in tables are pay-after).
ALTER TABLE tables ADD COLUMN pay_timing TEXT NOT NULL DEFAULT 'after'
    CHECK (pay_timing IN ('before','after'));
