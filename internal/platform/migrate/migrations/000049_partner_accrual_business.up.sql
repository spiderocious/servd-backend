-- Sprint 019 F2 (dashboard redo): attribute each partner earnings accrual to the business it came
-- from, so the "Your restaurants" table can show per-restaurant earnings ("Your 20%") and we can
-- derive the Servd fee that produced it. Accruals were keyed only by order_id; the business is a join
-- away through orders. Additive + backfilled; the accrual writer sets it going forward.
ALTER TABLE partner_accruals ADD COLUMN business_id UUID REFERENCES businesses(id) ON DELETE SET NULL;

-- Backfill from the order the accrual was posted for.
UPDATE partner_accruals pa
SET business_id = o.business_id
FROM orders o
WHERE o.id = pa.order_id
  AND pa.business_id IS NULL;

CREATE INDEX idx_partner_accrual_business ON partner_accruals (partner_id, business_id)
    WHERE business_id IS NOT NULL;
