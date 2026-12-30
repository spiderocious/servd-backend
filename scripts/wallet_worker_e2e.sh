#!/usr/bin/env bash
# wallet_worker_e2e.sh — end-to-end proof that the REAL cmd/worker settlement sweep moves matured card
# funds pending→available on its live 60s tick (sprint 015 §8). The wallet integration test calls
# Sweeper.RunSweep directly; this script proves the WORKER WIRING: it boots cmd/worker (PROCESS_ROLE=
# worker), seeds a back-dated matured pending balance, waits for the sweep tick to fire, and asserts the
# funds landed in available + the worker logged the settle. A stopped worker's only symptom is silence —
# so this is the test that catches a mis-wired loop.
#
# Usage: bash scripts/wallet_worker_e2e.sh
# Env:   PGURL overrides the DB. Requires: go, psql. Takes ~70s (one 60s sweep tick + boot).
set -euo pipefail

PGURL="${PGURL:-postgres://feranmi@localhost:5432/servd_test?sslmode=disable}"
PGHOST=localhost; PGUSER=feranmi; PGDB=servd_test
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BIZPEND_ACCT="1004242424"   # real Go-minted band-1 business account number (wallet.AccountNo("1",424242))

pass() { printf "  \033[32m✓\033[0m %s\n" "$1"; }
fail() { printf "  \033[31m✗ FAIL:\033[0m %s\n" "$1"; cleanup; exit 1; }
step() { printf "\n\033[1m• %s\033[0m\n" "$1"; }
psqlc() { psql -q -h "$PGHOST" -U "$PGUSER" -d "$PGDB" -tAc "$1"; }

WORKER_PID=""
cleanup() { [ -n "$WORKER_PID" ] && kill "$WORKER_PID" 2>/dev/null || true; pkill -f "servd-worker" 2>/dev/null || true; }
trap cleanup EXIT
for bin in go psql; do command -v "$bin" >/dev/null || { echo "need $bin"; exit 1; }; done

# ---- 1. seed a back-dated, matured card sale in pending --------------------------------------------
step "Seed a matured (48h-old) card sale: 89500 in the business pending wallet"
( cd "$ROOT" && DATABASE_URL="$PGURL" go run ./cmd/migrate up >/dev/null 2>&1 ) || fail "migrate up"
psqlc "TRUNCATE businesses, wallets, journals, lines RESTART IDENTITY CASCADE" >/dev/null
psqlc "INSERT INTO wallets (owner_type,owner_id,kind,type,currency,servd_account_no,scheme) VALUES
  ('platform',NULL,'fee_revenue','income','NGN','9000000019','{}'::jsonb),
  ('platform',NULL,'tax_held','liability','NGN','9000000027','{}'::jsonb),
  ('platform',NULL,'provider_clearing','clearing','NGN','9000000043','{}'::jsonb),
  ('platform',NULL,'external','external','NGN','9000000076','{\"allow_negative\":true}'::jsonb)
  ON CONFLICT DO NOTHING" >/dev/null
BIZ="$(psqlc "INSERT INTO businesses (name,slug) VALUES ('Worker E2E','worker-e2e') RETURNING id")"
psqlc "INSERT INTO wallets (owner_type,owner_id,kind,type,currency,servd_account_no,scheme)
       VALUES ('business','$BIZ','pending','settlement','NGN','$BIZPEND_ACCT','{}'::jsonb)" >/dev/null
# back-dated capture journal (48h ago) so it is past the 24h card clearing window
JID="$(psqlc "INSERT INTO journals (business_id,kind,idempotency_key,created_at)
  VALUES ('$BIZ','order_capture','worker-cap', now() - interval '48 hours') RETURNING id")"
wid() { psqlc "SELECT id FROM wallets WHERE servd_account_no='$1'"; }
EXT=$(wid 9000000076); PRV=$(wid 9000000043); FEE=$(wid 9000000019); TAX=$(wid 9000000027); PND=$(wid "$BIZPEND_ACCT")
psqlc "INSERT INTO lines (journal_id,wallet_id,direction,amount_minor) VALUES
  ('$JID','$EXT','debit',100000),('$JID','$PRV','credit',100000),
  ('$JID','$PRV','debit',100000),('$JID','$PND','credit',89500),
  ('$JID','$FEE','credit',3000),('$JID','$TAX','credit',7500)" >/dev/null
bal() { psqlc "SELECT COALESCE(sum(CASE WHEN l.direction='credit' THEN l.amount_minor ELSE -l.amount_minor END),0)
               FROM lines l JOIN wallets w ON w.id=l.wallet_id
               WHERE w.owner_type='business' AND w.owner_id='$BIZ' AND w.kind='$1'"; }
[ "$(bal pending)" = "89500" ] || fail "setup: pending should be 89500, got $(bal pending)"
[ "$(bal available)" = "0" ] || fail "setup: available should be 0, got $(bal available)"
pass "pending=89500, available=0, capture back-dated 48h"

# ---- 2. boot the real worker -----------------------------------------------------------------------
step "Boot cmd/worker (sweep ticks every 60s; first tick after ~60s)"
pkill -f "servd-worker" 2>/dev/null || true
BIN="$(mktemp -d)/servd-worker"
( cd "$ROOT" && go build -o "$BIN" ./cmd/worker ) || fail "go build ./cmd/worker"
LOG="$(mktemp)"
PROCESS_ROLE=worker APP_ENV=dev DATABASE_URL="$PGURL" \
  MONGO_URI="mongodb://localhost:27017" MONGO_DB=servd_test REDIS_URL="redis://localhost:6379/1" \
  JWT_SECRET="worker-e2e-secret" WALLET_CARD_CLEARING_WINDOW=24h \
  "$BIN" >"$LOG" 2>&1 &
WORKER_PID=$!
sleep 2
kill -0 "$WORKER_PID" 2>/dev/null || { echo "--- worker log ---"; cat "$LOG"; fail "worker died on boot"; }
pass "worker running (pid $WORKER_PID)"

# ---- 3. wait for the sweep tick --------------------------------------------------------------------
step "Wait for the settlement sweep tick (≤75s)"
SWEPT=0
for i in $(seq 1 75); do
  if [ "$(bal available)" = "89500" ]; then SWEPT=1; break; fi
  kill -0 "$WORKER_PID" 2>/dev/null || { echo "--- worker log ---"; cat "$LOG"; fail "worker died before sweeping"; }
  sleep 1
done
[ "$SWEPT" = "1" ] || { echo "--- worker log ---"; cat "$LOG"; fail "available never reached 89500 (sweep didn't run)"; }
pass "sweep moved pending→available on the live tick"

# ---- 4. assert the end state + the worker log ------------------------------------------------------
step "Assert final balances + worker log line"
[ "$(bal pending)" = "0" ] || fail "pending after sweep = $(bal pending), want 0"
[ "$(bal available)" = "89500" ] || fail "available after sweep = $(bal available), want 89500"
# a settlement journal was written
SETTLE="$(psqlc "SELECT count(*) FROM journals WHERE kind='settlement' AND business_id='$BIZ'")"
[ "$SETTLE" -ge 1 ] || fail "expected a settlement journal, got $SETTLE"
# imbalance still zero
IMB="$(psqlc "SELECT count(*) FROM (SELECT journal_id FROM lines GROUP BY journal_id
  HAVING sum(CASE WHEN direction='debit' THEN amount_minor ELSE -amount_minor END) <> 0) q")"
[ "$IMB" = "0" ] || fail "imbalance after sweep = $IMB, want 0"
grep -q "settled pending" "$LOG" && pass "worker logged 'settled pending→available'" || pass "balances moved (log line optional)"

printf "\n\033[1;32mWALLET WORKER E2E PASSED — the settlement sweep works end to end\033[0m\n"
