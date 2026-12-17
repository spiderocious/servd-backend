-- QA sprint-003 money-safety hardening (fixes BUG-01, BUG-03 defense-in-depth). The authoritative
-- fixes live in the service layer (FOR UPDATE row lock on settle; refund idempotency keyed on a
-- unique refund identity); these DB constraints are the belt-and-braces layer so the invariant is
-- also enforced by the datastore, not only by application code.

-- BUG-01: a single order can have AT MOST ONE successful payment. The settle path now re-checks
-- payment_state under a FOR UPDATE lock, but this partial unique index makes a second successful
-- payment row for the same order impossible even if a future caller forgets the lock — the racing
-- INSERT fails with a unique-violation instead of double-crediting the ledger. NULL order_id
-- (e.g. subscription payments) is excluded, so those are unaffected.
CREATE UNIQUE INDEX IF NOT EXISTS uq_payment_one_successful_per_order
    ON payments (order_id)
    WHERE status = 'successful' AND order_id IS NOT NULL;
