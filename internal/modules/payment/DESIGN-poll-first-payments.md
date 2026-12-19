# Design/build plan — real providers (Payshiga + Paystack), poll-first settlement

**Status:** ✅ BUILT 2026-12-18 (steps 1–8 done). Unit + full `-tags integration -p 1` green
against real PG/Mongo/Redis. Real money paths await sandbox keys (added to `.env`/Brimble later) and
the `VERIFY` walkthrough below. What was built:
- `VerifyCharge` added to the `PaymentProvider` interface + mock + both real clients.
- Settle refactor: one idempotent `reconcilePayment` that the worker ticker, on-demand `VerifyNow`,
  and the webhook all funnel through; the webhook no longer settles on its own word (re-verifies).
- Redis `PollScheduler` (backoff 5→10→20→40→60→120→180s, max 7 attempts then expire→"I've paid?").
- `VerifyNow` (staff `POST /staff/payments/:id/verify`) + `VerifyNowByRef` (guest
  `POST /payments/ref/:ref/verify`); worker `runPaymentReconcile` ticker (10s) + 30s backstop sweep.
- Subscription renewal now poll-first: a pending card-auth charge re-verifies and DEFERS (never
  finalizes before confirmed; next tick retries; no false dunning).
- Payouts were already poll-first (`VerifyProcessing`), unchanged.
- Real clients: `providers/payshiga.go` (api-key header), `providers/paystack.go` (Bearer), shared
  `payhttp.go` (timeout + retry-once + HMAC-SHA512-raw-body verify). Registered only when a key is
  present (mock stays default otherwise). Config in `PaymentConfig`; keys in `.env.example`.
- Tests: mock-driven end-to-end poll-first settle (no webhook) + idempotency under webhook+repoll;
  both real clients' request-building/status-mapping/HMAC-verify against httptest fixtures.

Remaining before real money: supply sandbox keys and walk every `VERIFY` item below.

**Status (original plan):** IN PROGRESS (2026-12-18). Build to spec; sandbox-only unknowns marked `VERIFY`.
**Decisions (user, 2026-12-18):** build BOTH providers end-to-end across all four money flows
(order-pay, subscriptions, payouts, refunds). User supplies sandbox keys later (into `.env`/Brimble;
never tracked). **Architecture steer:** *verification/polling is the primary settle channel;
webhooks are one secondary signal, never the sole source of truth.*

Spec authority: RFC `ai-engineering/backend/plan/source/06-payments-billing.md` + `external-research.md`.

---

## The principle, concretely

A payment/charge/payout is settled by **verifying it against the provider**, not by trusting a
webhook. Webhooks merely *nudge* the same idempotent verify-and-settle path to run sooner. Three
ways the settle path is triggered, all converging on one idempotent function per flow:

1. **Worker reconcile ticker** (primary, self-healing) — scans non-terminal rows and verifies each.
2. **On-demand verify** (UX) — a user hitting "I've paid"/status verifies immediately, then arms a
   backoff poll (see lifecycle below).
3. **Webhook** (secondary) — a verified webhook just calls the same settle path; never settles on
   the webhook's word alone (it re-verifies, or at minimum flows through the same idempotent post).

Payouts ALREADY work this way (`RunApproved` + `VerifyProcessing` via `VerifyTransfer`). This build
brings order-pay and subscription charges up to the same poll-first standard, and adds the two real
provider clients behind the existing interface.

## On-demand verify lifecycle (per the user's spec)

For a pending order payment:
1. User taps "I've paid" / opens the status screen → **verify now** against the provider, return
   fresh state.
2. If still pending, **arm a polling schedule** for that ref with **widening intervals**
   (e.g. 5s, 10s, 20s, 40s, 60s, 120s…) tracked in Redis per payment ref.
3. After a **cap** (max attempts or max elapsed, e.g. ~10 min), **stop polling** and the payment
   **returns to the "I've paid?" state** — the user must tap again to re-arm. No infinite polling.
4. A webhook (if it ever arrives) short-circuits: it triggers an immediate verify-and-settle,
   which (being idempotent) also makes any in-flight poll a no-op.

The poll schedule state lives in Redis (`pollsched:<ref>` → next-due + attempt count); the worker
reconcile ticker reads due entries. On-demand verify writes/advances the schedule.

## Interface change (one addition)

`PaymentProvider` gains a charge-status poll to match the existing `VerifyTransfer`:

```go
// VerifyCharge polls the provider for the current status of a charge by its provider ref (or our
// reference when the provider keys on that). The poll-first counterpart of the charge.success
// webhook — the worker and on-demand verify both call it; the result maps to our ChargeResult.
VerifyCharge(ctx, ref string) (ChargeResult, error)
```
Added to: interface, mock (returns scripted status by ref), payshiga, paystack. The mock's
`VerifyCharge` lets the whole poll-first flow run in dev/CI with no vendor.

## New provider clients

Both are thin typed Go HTTP clients (no SDK exists for Payshiga; we don't pull Paystack's).
Shared helpers: a small `httpclient` with timeout + retry-once-on-5xx, raw-body HMAC-SHA512 verify
util (both providers use SHA512 over raw body; different header + key), kobo normalization to Money.

### Payshiga (`providers/payshiga.go`) — `api-key` header, base `api.payshiga.com` [VERIFY base/version]
- CreateCharge → `POST /payments/create/link` (channel card/bank_transfer; `recurring:true` for card-auth). [VERIFY amount unit: kobo vs ×100]
- CreateCardSetup → payment link with `recurring:true` + customer; AuthRef via result or card-setup webhook.
- ChargeAuthorization → charge the stored card-auth. [VERIFY exact endpoint — docs thin]
- VerifyCharge → `GET /transactions/{reference}`.
- Refund → `POST /refund`. [VERIFY partial-refund support]
- ResolveAccount → `POST /ng-bank/name-enquiry`; ListBanks → `GET /banks?currency=NGN`.
- Transfer → `POST /transfer`; VerifyTransfer → `GET /transactions/{reference}` (or transfer status).
- VerifyWebhook → HMAC-SHA512 raw body, header `x-shiga-signature`. [VERIFY dashboard webhook-secret vs api-key]
- Inbound VA credit → surfaces as `charge.success`. [VERIFY — research flags a gap here]

### Paystack (`providers/paystack.go`) — `Bearer` sk key, base `api.paystack.co`
- CreateCharge → `POST /transaction/initialize` (authorization_url + reference).
- VerifyCharge → `GET /transaction/verify/:reference` (THE canonical poll — Paystack is verify-first by design).
- ChargeAuthorization → `POST /transaction/charge_authorization` (reusable authorization_code).
- CreateCardSetup → initialize a tiny auth-and-refund or a dedicated flow to capture an authorization_code.
- DVA (pay-at-table) → `POST /dedicated_account`; inbound transfer → `charge.success`.
- Refund → `POST /refund`.
- ResolveAccount → `GET /bank/resolve`; ListBanks → `GET /bank?currency=NGN`.
- Transfer → `POST /transferrecipient` then `POST /transfer`; VerifyTransfer → `GET /transfer/verify/:reference`.
- VerifyWebhook → HMAC-SHA512 raw body, header `x-paystack-signature`. [VERIFY newer `whsec_`/`paystack-signature` scheme before trusting]

## Settle-path refactor (payment module)

- Extract the webhook's capture logic into an idempotent `reconcilePayment(ctx, paymentID)` that:
  verifies via `VerifyCharge`, and on "successful" runs the existing `captureSuccess` (idempotent on
  the capture key), on "failed" marks failed. The webhook handler and the worker/on-demand paths all
  call this one function.
- New worker method `ReconcilePending(ctx, batch)` — lists pending payments due per the Redis poll
  schedule (or older than N seconds as a backstop) and calls `reconcilePayment` for each.
- New read path `VerifyNow(ctx, paymentID|ref)` for the status endpoint — verifies immediately,
  advances the poll schedule, returns fresh `PaymentView`.

## Subscription charges

`renewOne` already charges via `ChargeAuthorization`. Add a reconcile for charges that come back
`pending` (some PSPs settle card-auth async): a `ReconcilePendingInvoices` worker pass that polls
`VerifyCharge` for the charge ref and finalizes the invoice/period on success, matching the
order-pay pattern. Dunning unchanged.

## Worker wiring

Add two tickers (mirroring `runPayouts`):
- `runPaymentReconcile` — `ReconcilePending` (order payments), ~10s base, honoring the Redis schedule.
- extend `runSubscriptionRenewals` or add `runInvoiceReconcile` for pending sub-charges, ~60s.

## Config / env (keys added to .env.example, VALUES go in real .env/Brimble — never tracked)

```
PAYSHIGA_API_KEY=            # api-key header
PAYSHIGA_BASE_URL=https://api.payshiga.com   # VERIFY
PAYSHIGA_WEBHOOK_SECRET=     # if distinct from api-key — VERIFY
PAYSTACK_SECRET_KEY=         # sk_test_… / sk_live_…
PAYSTACK_BASE_URL=https://api.paystack.co
PAYSTACK_WEBHOOK_SECRET=     # whsec_… if newer scheme — VERIFY
```
Register both in `server.go` + `BuildWorkerProviders` only when their key is present (empty key →
not registered, mock stays default). Admin can then switch `provider.payment` live.

## Test plan

- Mock-driven end-to-end (no vendor): initiate → pending → reconcile poll flips to paid → ledger
  posted once (idempotent under duplicate reconcile + webhook). On-demand verify advances schedule;
  schedule expiry returns to "I've paid" state.
- Each real client: unit-test request building + response parsing + webhook HMAC verify against
  canned fixtures (captured/synthetic). No live calls in CI.
- Integration: the reconcile tickers + settle idempotency against real PG (mock provider).
- Sandbox (manual, once keys exist): walk each `VERIFY` item.

## Build order

1. Interface `VerifyCharge` + mock. 2. Settle refactor (`reconcilePayment` + webhook calls it).
3. Redis poll schedule + `VerifyNow` + `ReconcilePending` + worker ticker. 4. Subscription pending
reconcile. 5. Payshiga client. 6. Paystack client. 7. Config/env + registration. 8. Tests + docs.
