-- Sprint 015 — retire the old business-only ledger (000006) now that the wallet tables (000036) are
-- the source of truth and every money module reads them. Two-phase per the forward-only discipline:
-- 000036 built the new tables, 000037 backfilled them, the code deploys reading only `wallets`, and
-- THIS migration (shipped together with that code) drops the old ones.
--
-- The old 000006 added an FK journals.payment_id → payments; the old ledger tables are gone here, so
-- that FK goes with them. The new `journals` has its own FK to payments (000036), unaffected.
DROP TABLE IF EXISTS ledger_lines;
DROP TABLE IF EXISTS ledger_journals;
DROP TABLE IF EXISTS ledger_accounts;
