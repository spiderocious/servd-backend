-- #12 (Settings · Billing "Billing contact"): the email invoices/receipts go to. One per business
-- subscription; NULL falls back to the owner's account email at send time.
ALTER TABLE subscriptions ADD COLUMN billing_email TEXT;

-- #13 (Billing history "Pro plan · Annual" per row): snapshot the plan + cycle onto each invoice at
-- creation, so a later plan/cycle change never rewrites what a past invoice was for. Existing rows
-- stay NULL (their plan is unknown historically — the view simply omits the label for them).
ALTER TABLE invoices ADD COLUMN plan_code TEXT;
ALTER TABLE invoices ADD COLUMN plan_name TEXT;
ALTER TABLE invoices ADD COLUMN cycle     TEXT;
