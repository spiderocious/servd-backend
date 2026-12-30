-- Sprint 015 — backfill the old business-only ledger (000006) into the new wallet tables (000032).
-- Pre-launch there is little or no money data, but this is written to be correct + idempotent
-- regardless, so a dev DB with seeded sales migrates cleanly. After this the old ledger_* tables are
-- unused; 000034 drops them.
--
-- Account-kind → (owner, kind, type) mapping:
--   available    → business available  (settlement)
--   pending      → business pending     (settlement)
--   cash         → business cash        (cash)
--   receivable   → the single platform EXTERNAL wallet   (the payer side; no longer per-business)
--   platform_fee → platform fee_revenue (income)
--   tax_held     → platform tax_held    (liability)
--   payout       → platform payout_clearing (clearing)
--
-- Business wallets get a minted servd_account_number: band 1 (available), 2 (pending), 0 (other
-- business kinds), + the shared wallet_account_seq, + a Luhn check digit (computed in SQL to match
-- wallet.Luhn in Go). A helper function computes the check digit; it is dropped at the end.

CREATE OR REPLACE FUNCTION pg_temp.luhn_check(num9 TEXT) RETURNS INT AS $$
DECLARE
  s INT := 0; i INT; d INT; pos INT;
BEGIN
  -- positions 1..9 from the right of the final 10-digit number (check digit is pos 0).
  FOR i IN 1..length(num9) LOOP
    d := substr(num9, length(num9) - i + 1, 1)::INT;  -- i-th digit from the right
    pos := i;
    IF pos % 2 = 1 THEN
      d := d * 2;
      IF d > 9 THEN d := d - 9; END IF;
    END IF;
    s := s + d;
  END LOOP;
  RETURN (10 - (s % 10)) % 10;
END;
$$ LANGUAGE plpgsql;

DO $$
DECLARE
  acc RECORD;
  new_wallet_id UUID;
  band TEXT;
  seq8 TEXT;
  acctno TEXT;
  o_type TEXT; o_id UUID; w_kind TEXT; w_type TEXT;
BEGIN
  -- Guard: nothing to do if the old table is already gone (034 ran) or empty.
  IF NOT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_name = 'ledger_accounts') THEN
    RETURN;
  END IF;

  -- 1) Create a wallet for every old account, remembering the mapping on a temp table.
  CREATE TEMP TABLE acct_map (old_account_id UUID PRIMARY KEY, new_wallet_id UUID NOT NULL) ON COMMIT DROP;

  FOR acc IN SELECT * FROM ledger_accounts LOOP
    -- map kind → (owner, kind, type) + account-number band
    IF acc.kind = 'available' THEN
      o_type := 'business'; o_id := acc.business_id; w_kind := 'available'; w_type := 'settlement'; band := '1';
    ELSIF acc.kind = 'pending' THEN
      o_type := 'business'; o_id := acc.business_id; w_kind := 'pending'; w_type := 'settlement'; band := '2';
    ELSIF acc.kind = 'cash' THEN
      o_type := 'business'; o_id := acc.business_id; w_kind := 'cash'; w_type := 'cash'; band := '0';
    ELSIF acc.kind = 'receivable' THEN
      -- the payer side collapses to the single platform external wallet; reuse it, don't mint new.
      SELECT id INTO new_wallet_id FROM wallets WHERE owner_type='platform' AND owner_id IS NULL AND kind='external' AND currency=acc.currency;
      INSERT INTO acct_map (old_account_id, new_wallet_id) VALUES (acc.id, new_wallet_id) ON CONFLICT DO NOTHING;
      CONTINUE;
    ELSIF acc.kind = 'platform_fee' THEN
      SELECT id INTO new_wallet_id FROM wallets WHERE owner_type='platform' AND owner_id IS NULL AND kind='fee_revenue' AND currency=acc.currency;
      INSERT INTO acct_map (old_account_id, new_wallet_id) VALUES (acc.id, new_wallet_id) ON CONFLICT DO NOTHING;
      CONTINUE;
    ELSIF acc.kind = 'tax_held' THEN
      SELECT id INTO new_wallet_id FROM wallets WHERE owner_type='platform' AND owner_id IS NULL AND kind='tax_held' AND currency=acc.currency;
      INSERT INTO acct_map (old_account_id, new_wallet_id) VALUES (acc.id, new_wallet_id) ON CONFLICT DO NOTHING;
      CONTINUE;
    ELSIF acc.kind = 'payout' THEN
      SELECT id INTO new_wallet_id FROM wallets WHERE owner_type='platform' AND owner_id IS NULL AND kind='payout_clearing' AND currency=acc.currency;
      INSERT INTO acct_map (old_account_id, new_wallet_id) VALUES (acc.id, new_wallet_id) ON CONFLICT DO NOTHING;
      CONTINUE;
    ELSE
      o_type := 'business'; o_id := acc.business_id; w_kind := acc.kind; w_type := 'settlement'; band := '0';
    END IF;

    -- A business wallet: reuse if it already exists (idempotent re-run), else mint a number + create.
    SELECT id INTO new_wallet_id FROM wallets
      WHERE owner_type=o_type AND owner_id=o_id AND kind=w_kind AND currency=acc.currency;
    IF new_wallet_id IS NULL THEN
      seq8 := lpad(nextval('wallet_account_seq')::TEXT, 8, '0');
      acctno := band || seq8 || pg_temp.luhn_check(band || seq8)::TEXT;
      INSERT INTO wallets (owner_type, owner_id, kind, type, currency, servd_account_no)
        VALUES (o_type, o_id, w_kind, w_type, acc.currency, acctno)
        RETURNING id INTO new_wallet_id;
    END IF;
    INSERT INTO acct_map (old_account_id, new_wallet_id) VALUES (acc.id, new_wallet_id) ON CONFLICT DO NOTHING;
  END LOOP;

  -- 2) Copy journals (skip any already copied by id, so a re-run is a no-op).
  INSERT INTO journals (id, business_id, kind, idempotency_key, currency, memo, order_id, payment_id, created_at)
  SELECT j.id, j.business_id, j.kind, j.idempotency_key, j.currency, j.memo, j.order_id, j.payment_id, j.created_at
  FROM ledger_journals j
  WHERE NOT EXISTS (SELECT 1 FROM journals nj WHERE nj.id = j.id);

  -- 3) Copy lines, re-pointed at the matching wallet.
  INSERT INTO lines (id, journal_id, wallet_id, direction, amount_minor, created_at)
  SELECT l.id, l.journal_id, m.new_wallet_id, l.direction, l.amount_minor, l.created_at
  FROM ledger_lines l
  JOIN acct_map m ON m.old_account_id = l.account_id
  WHERE NOT EXISTS (SELECT 1 FROM lines nl WHERE nl.id = l.id);
END $$;
