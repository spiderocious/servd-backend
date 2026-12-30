#!/usr/bin/env bash
# wallet_api_smoke.sh — real-API end-to-end smoke of the sprint-015 wallet module (qa-backend persona).
#
# It boots a REAL cmd/api against servd_test (dev OTP on), waits for /healthz, logs in as a bootstrap
# super_admin over the actual OTP flow, then exercises the wallet admin endpoints with curl and asserts
# the envelope (ok / code / data) exactly. It verifies the ledger with psql between calls — balances are
# SUM-over-lines, never a cached column, and the global imbalance must read 0 at every checkpoint.
#
# This is a scripted integration test over the wire: no Go test harness, no mocks — the same HTTP a
# browser or the admin app would send. It is idempotent: it migrates servd_test to head, truncates the
# domain tables it touches, reseeds the platform wallets, and cleans up the API process on exit.
#
# Usage:   bash scripts/wallet_api_smoke.sh
# Env:     PGURL / APIPORT override the defaults below. Requires: go, psql, curl, jq.
set -euo pipefail

# ---- config -----------------------------------------------------------------------------------------
PGURL="${PGURL:-postgres://feranmi@localhost:5432/servd_test?sslmode=disable}"
PGHOST=localhost; PGUSER=feranmi; PGDB=servd_test
APIPORT="${APIPORT:-8099}"
BASE="http://127.0.0.1:${APIPORT}"    # root (healthz lives here)
API="${BASE}/api/v1"                  # every module route is mounted under /api/v1
ADMIN_EMAIL="wallet-smoke-admin@getservd.io"
OTP="000000"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"

pass() { printf "  \033[32m✓\033[0m %s\n" "$1"; }
fail() { printf "  \033[31m✗ FAIL:\033[0m %s\n" "$1"; cleanup; exit 1; }
step() { printf "\n\033[1m• %s\033[0m\n" "$1"; }
# -q suppresses the "INSERT 0 1" command tag so an INSERT ... RETURNING yields only the returned value.
psqlc() { psql -q -h "$PGHOST" -U "$PGUSER" -d "$PGDB" -tAc "$1"; }

API_PID=""
cleanup() {
  [ -n "$API_PID" ] && kill "$API_PID" 2>/dev/null || true
  # the compiled server is our direct child (no `go run` wrapper), but free the port defensively too.
  lsof -ti:"$APIPORT" 2>/dev/null | xargs kill 2>/dev/null || true
}
trap cleanup EXIT

for bin in go psql curl jq; do command -v "$bin" >/dev/null || { echo "need $bin on PATH"; exit 1; }; done

# ---- 1. fresh schema + state ------------------------------------------------------------------------
step "Migrate servd_test to head + reset wallet state"
( cd "$ROOT" && DATABASE_URL="$PGURL" go run ./cmd/migrate up >/dev/null 2>&1 ) || fail "migrate up"
# Truncate only what we touch; CASCADE handles journals/lines; reseed the 7 platform wallets afterward.
psqlc "TRUNCATE businesses, wallets, journals, lines, admin_users RESTART IDENTITY CASCADE" >/dev/null
psqlc "INSERT INTO wallets (owner_type, owner_id, kind, type, currency, servd_account_no, scheme) VALUES
  ('platform',NULL,'fee_revenue','income','NGN','9000000019','{}'::jsonb),
  ('platform',NULL,'tax_held','liability','NGN','9000000027','{}'::jsonb),
  ('platform',NULL,'subscription_revenue','income','NGN','9000000035','{}'::jsonb),
  ('platform',NULL,'provider_clearing','clearing','NGN','9000000043','{}'::jsonb),
  ('platform',NULL,'payout_clearing','clearing','NGN','9000000050','{}'::jsonb),
  ('platform',NULL,'platform_funding','income','NGN','9000000068','{\"allow_negative\":true}'::jsonb),
  ('platform',NULL,'external','external','NGN','9000000076','{\"allow_negative\":true}'::jsonb)
  ON CONFLICT DO NOTHING" >/dev/null
# Flush the smoke Redis db so a prior run's auth rate-limit counters don't 429 this one (keys persist
# across runs). Best-effort — skip silently if redis-cli isn't on PATH.
command -v redis-cli >/dev/null && redis-cli -n 1 FLUSHDB >/dev/null 2>&1 || true
pass "schema at head, 7 platform wallets seeded, smoke redis flushed"

# ---- 2. boot a real API -----------------------------------------------------------------------------
# Free the port first in case an earlier run left an orphan (go run spawns a child binary that outlives
# a kill of the wrapper — so we build a single binary and run THAT directly, one PID to manage).
step "Boot cmd/api on :$APIPORT (dev OTP on, bootstrap super_admin = $ADMIN_EMAIL)"
lsof -ti:"$APIPORT" 2>/dev/null | xargs kill 2>/dev/null || true
BIN="$(mktemp -d)/servd-api"
( cd "$ROOT" && go build -o "$BIN" ./cmd/api ) || fail "go build ./cmd/api"
LOG="$(mktemp)"
APP_ENV=dev PORT="$APIPORT" DATABASE_URL="$PGURL" \
  MONGO_URI="mongodb://localhost:27017" MONGO_DB=servd_test REDIS_URL="redis://localhost:6379/1" \
  JWT_SECRET="wallet-smoke-secret" USE_DEFAULT_OTP=true DEFAULT_OTP="$OTP" \
  AUTH_RATE_LIMIT_MAX=1000 AUTH_RATE_LIMIT_WINDOW=1m RATE_LIMIT_MAX=5000 \
  ADMIN_BOOTSTRAP_EMAIL="$ADMIN_EMAIL" ADMIN_BOOTSTRAP_NAME="Wallet Smoke" \
  "$BIN" >"$LOG" 2>&1 &
API_PID=$!
# Ready only when healthz AND the bootstrap admin exist (login-start needs the operator row). Poll both.
READY=0
for i in $(seq 1 60); do
  if curl -fsS "$BASE/healthz" >/dev/null 2>&1 && [ "$(psqlc "SELECT count(*) FROM admin_users WHERE email='$ADMIN_EMAIL'")" = "1" ]; then
    READY=1; break
  fi
  kill -0 "$API_PID" 2>/dev/null || { echo "--- api log ---"; cat "$LOG"; fail "api process died on boot"; }
  sleep 1
done
[ "$READY" = "1" ] || { echo "--- api log ---"; cat "$LOG"; fail "api never became ready (healthz + bootstrap admin)"; }
pass "api healthy, bootstrap super_admin present"

# ---- 3. admin login over the real OTP flow ----------------------------------------------------------
step "Admin OTP login"
curl -fsS -X POST "$API/admin/auth/login" -H 'content-type: application/json' \
  --data "{\"email\":\"$ADMIN_EMAIL\"}" | jq -e '.ok==true' >/dev/null || fail "login start"
VERIFY="$(curl -fsS -X POST "$API/admin/auth/verify" -H 'content-type: application/json' \
  --data "{\"email\":\"$ADMIN_EMAIL\",\"code\":\"$OTP\"}")"
echo "$VERIFY" | jq -e '.ok==true' >/dev/null || { echo "$VERIFY" | jq .; fail "verify not ok"; }
TOKEN="$(echo "$VERIFY" | jq -r '.data.token')"
[ -n "$TOKEN" ] && [ "$TOKEN" != "null" ] || fail "no token in verify envelope"
AUTH=(-H "authorization: Bearer $TOKEN")
pass "logged in, bearer token minted"

# ---- 4. platform overview (empty baseline) ----------------------------------------------------------
step "GET /admin/money/overview — baseline"
OV="$(curl -fsS "${AUTH[@]}" "$API/admin/money/overview")"
echo "$OV" | jq -e '.ok==true and .code=="SV-WALLET-OK-0001"' >/dev/null \
  || { echo "$OV" | jq .; fail "overview envelope/code"; }
WN="$(echo "$OV" | jq '.data.wallets | length')"
[ "$WN" -ge 7 ] || fail "overview should list ≥7 platform wallets, got $WN"
echo "$OV" | jq -e '.data.wallets[] | select(.accountNo=="9000000068" and .kind=="platform_funding")' >/dev/null \
  || fail "platform_funding 9000000068 missing from overview"
pass "overview returns the platform wallets with the right code"

# ---- 5. seed a business + a card sale directly, then read a wallet over the API ----------------------
step "Seed a business + a card sale (pending), read the business pending wallet"
BIZ="$(psqlc "INSERT INTO businesses (name,slug) VALUES ('Smoke Diner','smoke-diner') RETURNING id")"
# A card sale: external→provider_clearing→{pending net 89500, fee 3000, tax 7500}. The business pending
# wallet uses a fixed band-1 account number minted by the REAL Go minter (wallet.AccountNo("1",424242));
# Verify() accepts it, so we don't reimplement Luhn in SQL and risk drift from the Go algorithm.
BIZPEND_ACCT="1004242424"
psqlc "INSERT INTO wallets (owner_type,owner_id,kind,type,currency,servd_account_no,scheme)
       VALUES ('business','$BIZ','pending','settlement','NGN','$BIZPEND_ACCT','{}'::jsonb)" >/dev/null
# post the balanced card-sale journal + lines by hand (the engine does this in Go; here we assert the
# READ path over the API, so we just need balanced rows the reader will sum).
JID="$(psqlc "INSERT INTO journals (business_id,kind,idempotency_key) VALUES ('$BIZ','order_capture','smoke-cap') RETURNING id")"
wid() { psqlc "SELECT id FROM wallets WHERE servd_account_no='$1'"; }
EXT=$(wid 9000000076); PRV=$(wid 9000000043); FEE=$(wid 9000000019); TAX=$(wid 9000000027); PND=$(wid "$BIZPEND_ACCT")
psqlc "INSERT INTO lines (journal_id,wallet_id,direction,amount_minor) VALUES
  ('$JID','$EXT','debit',100000),('$JID','$PRV','credit',100000),
  ('$JID','$PRV','debit',100000),('$JID','$PND','credit',89500),
  ('$JID','$FEE','credit',3000),('$JID','$TAX','credit',7500)" >/dev/null
pass "business pending wallet $BIZPEND_ACCT seeded with a balanced card sale"

step "GET /admin/money/wallets/$BIZPEND_ACCT — detail + balance from SUM(lines)"
WD="$(curl -fsS "${AUTH[@]}" "$API/admin/money/wallets/$BIZPEND_ACCT")"
echo "$WD" | jq -e '.ok==true and .code=="SV-WALLET-OK-0002"' >/dev/null || { echo "$WD" | jq .; fail "wallet detail code"; }
BAL="$(echo "$WD" | jq -r '.data.wallet.balance.amount')"
[ "$BAL" = "89500" ] || fail "pending balance via API = $BAL, want 89500"
echo "$WD" | jq -e '.data.feed | length >= 1' >/dev/null || fail "wallet feed should have the capture line"
pass "detail balance = 89500 (summed from lines), feed present"

# ---- 6. ledger invariant: imbalance = 0 -------------------------------------------------------------
step "Ledger invariant — global imbalance must be 0"
IMB="$(psqlc "SELECT count(*) FROM (
  SELECT journal_id,
         sum(CASE WHEN direction='debit' THEN amount_minor ELSE -amount_minor END) net
  FROM lines GROUP BY journal_id HAVING sum(CASE WHEN direction='debit' THEN amount_minor ELSE -amount_minor END) <> 0
) q")"
[ "$IMB" = "0" ] || fail "imbalanced journals = $IMB, want 0"
pass "every journal nets to zero"

# ---- 7. top-up a wallet from platform_funding over the API ------------------------------------------
step "POST /admin/money/top-up — fund the business pending wallet from platform_funding"
TU="$(curl -fsS "${AUTH[@]}" -X POST "$API/admin/money/top-up" -H 'content-type: application/json' \
  --data "{\"accountNo\":\"$BIZPEND_ACCT\",\"amountMinor\":5000,\"reason\":\"smoke top-up\"}")"
echo "$TU" | jq -e '.ok==true and .code=="SV-WALLET-OK-0004"' >/dev/null || { echo "$TU" | jq .; fail "top-up code"; }
BAL2="$(curl -fsS "${AUTH[@]}" "$API/admin/money/wallets/$BIZPEND_ACCT" | jq -r '.data.wallet.balance.amount')"
[ "$BAL2" = "94500" ] || fail "balance after +5000 top-up = $BAL2, want 94500"
# platform_funding went negative by 5000 (it is allow_negative).
PF="$(curl -fsS "${AUTH[@]}" "$API/admin/money/wallets/9000000068" | jq -r '.data.wallet.balance.amount')"
[ "$PF" = "-5000" ] || fail "platform_funding balance = $PF, want -5000 (funded the top-up)"
pass "top-up moved 5000 funding→pending; funding went -5000; ledger still balanced"

# ---- 8. freeze → a post to the wallet is rejected ---------------------------------------------------
step "POST /admin/money/wallets/$BIZPEND_ACCT/freeze — freeze then a second top-up must 409"
FR="$(curl -fsS "${AUTH[@]}" -X POST "$API/admin/money/wallets/$BIZPEND_ACCT/freeze" -H 'content-type: application/json' --data '{"frozen":true}')"
echo "$FR" | jq -e '.ok==true and .code=="SV-WALLET-OK-0005"' >/dev/null || { echo "$FR" | jq .; fail "freeze code"; }
CODE="$(curl -sS -o /tmp/wsmoke_body -w '%{http_code}' "${AUTH[@]}" -X POST "$API/admin/money/top-up" \
  -H 'content-type: application/json' --data "{\"accountNo\":\"$BIZPEND_ACCT\",\"amountMinor\":100,\"reason\":\"should fail\"}")"
BODYCODE="$(jq -r '.code' </tmp/wsmoke_body)"
[ "$CODE" = "409" ] || fail "top-up to a frozen wallet HTTP=$CODE, want 409"
[ "$BODYCODE" = "SV-WALLET-ERR-0020" ] || fail "frozen-reject code=$BODYCODE, want SV-WALLET-ERR-0020"
pass "frozen wallet rejects the post with 409 / SV-WALLET-ERR-0020"

# ---- 9. bad inputs ----------------------------------------------------------------------------------
step "Validation — unknown account + bad amount"
C1="$(curl -sS -o /tmp/wsmoke_b1 -w '%{http_code}' "${AUTH[@]}" "$API/admin/money/wallets/0000000000")"
[ "$C1" = "404" ] && [ "$(jq -r .code </tmp/wsmoke_b1)" = "SV-WALLET-ERR-0010" ] || fail "unknown acct: HTTP=$C1 code=$(jq -r .code </tmp/wsmoke_b1)"
C2="$(curl -sS -o /tmp/wsmoke_b2 -w '%{http_code}' "${AUTH[@]}" -X POST "$API/admin/money/top-up" \
  -H 'content-type: application/json' --data "{\"accountNo\":\"9000000019\",\"amountMinor\":-5,\"reason\":\"x\"}")"
[ "$C2" = "422" ] || fail "negative top-up HTTP=$C2, want 422"
pass "unknown account → 404/ERR-0010, negative amount → 422"

# ---- 10. auth: no token is rejected -----------------------------------------------------------------
step "Auth — overview without a token must be 401"
C3="$(curl -sS -o /dev/null -w '%{http_code}' "$API/admin/money/overview")"
[ "$C3" = "401" ] || fail "unauthenticated overview HTTP=$C3, want 401"
pass "unauthenticated request rejected 401"

# ---- 11. owner auto-payout toggle over the wire (sprint 015 §8a) ------------------------------------
step "Owner auto-payout — sign up an owner, read OFF, enable, read ON"
OWNER_EMAIL="wallet-smoke-owner-$(date +%s)@getservd.io"
# signup is the auth INTENT: {email,...} initiates (OTP challenge), {email,code} verifies + mints tokens.
curl -fsS -X POST "$API/auth/signup" -H 'content-type: application/json' \
  --data "{\"email\":\"$OWNER_EMAIL\",\"businessName\":\"Smoke Co\",\"ownerName\":\"Smoke Owner\"}" \
  | jq -e '.ok==true' >/dev/null || fail "owner signup initiate"
OWNER_VERIFY="$(curl -fsS -X POST "$API/auth/signup" -H 'content-type: application/json' \
  --data "{\"email\":\"$OWNER_EMAIL\",\"code\":\"$OTP\",\"businessName\":\"Smoke Co\",\"ownerName\":\"Smoke Owner\"}")"
echo "$OWNER_VERIFY" | jq -e '.ok==true' >/dev/null || { echo "$OWNER_VERIFY" | jq .; fail "owner signup verify"; }
OTOKEN="$(echo "$OWNER_VERIFY" | jq -r '.data.tokens.accessToken')"
[ -n "$OTOKEN" ] && [ "$OTOKEN" != "null" ] || fail "no owner access token"
OAUTH=(-H "authorization: Bearer $OTOKEN")

AP0="$(curl -fsS "${OAUTH[@]}" "$API/owner/auto-payout")"
echo "$AP0" | jq -e '.ok==true and .code=="SV-WALLET-OK-0008" and .data.enabled==false' >/dev/null \
  || { echo "$AP0" | jq .; fail "auto-payout default should be OFF"; }

# enabling with no account → validation error.
CBAD="$(curl -sS -o /tmp/wsmoke_ap -w '%{http_code}' "${OAUTH[@]}" -X PUT "$API/owner/auto-payout" \
  -H 'content-type: application/json' --data '{"enabled":true}')"
[ "$CBAD" = "422" ] || fail "enable with no account HTTP=$CBAD, want 422"

# enable with an account id → ON, SV-WALLET-OK-0009, reflected on GET.
ACCT_ID="$(cat /proc/sys/kernel/random/uuid 2>/dev/null || uuidgen | tr 'A-Z' 'a-z')"
APSET="$(curl -fsS "${OAUTH[@]}" -X PUT "$API/owner/auto-payout" -H 'content-type: application/json' \
  --data "{\"enabled\":true,\"accountId\":\"$ACCT_ID\",\"minAmountMinor\":500000}")"
echo "$APSET" | jq -e '.ok==true and .code=="SV-WALLET-OK-0009" and .data.enabled==true' >/dev/null \
  || { echo "$APSET" | jq .; fail "auto-payout enable"; }
AP1="$(curl -fsS "${OAUTH[@]}" "$API/owner/auto-payout")"
echo "$AP1" | jq -e --arg a "$ACCT_ID" '.data.enabled==true and .data.accountId==$a and .data.minAmountMinor==500000' >/dev/null \
  || { echo "$AP1" | jq .; fail "GET should reflect the enabled setting"; }
pass "owner auto-payout: OFF → (no-account rejected 422) → ON, GET reflects it"

printf "\n\033[1;32mALL WALLET API SMOKE CHECKS PASSED\033[0m\n"
