-- Reverse of 000006.
ALTER TABLE ledger_journals DROP CONSTRAINT IF EXISTS fk_journal_payment;
DROP TABLE IF EXISTS payouts;
DROP TABLE IF EXISTS payout_accounts;
DROP TABLE IF EXISTS payments;
DROP TABLE IF EXISTS ledger_lines;
DROP TABLE IF EXISTS ledger_journals;
DROP TABLE IF EXISTS ledger_accounts;
