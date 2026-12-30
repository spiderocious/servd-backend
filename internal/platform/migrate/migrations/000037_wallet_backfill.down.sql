-- Reverse of 000033: clear the backfilled journals/lines and the minted business wallets, leaving the
-- seeded platform wallets (owned by 000032) in place. (Pre-launch; 000032's down drops everything
-- anyway. This is here so the pair is honest.)
DELETE FROM lines;
DELETE FROM journals;
DELETE FROM wallets WHERE owner_type <> 'platform';
-- Reset the sequence so a re-up re-mints from 1 (dev only; harmless).
SELECT setval('wallet_account_seq', 1, false);
