# Bachs payments — design + build notes

**Status: BUILT** (one-time checkout, poll-first). Awaiting sandbox keys to run the VERIFY list.

Bachs is a third `PaymentProvider` alongside Payshiga and Paystack. It is integrated the same way
they are — one impl behind the existing `providers.PaymentProvider` interface, registered in the
composition root only when configured, settled poll-first — so it inherits the whole money path
(ledger capture, idempotency, the reconcile ticker, admin provider-switching) for free.

This note records the decisions, the places the implementation deliberately differs from the pasted
brief, and the items that must be checked against a real sandbox before trusting it for live money.

## What Bachs is (and why the mapping is not 1:1)

Bachs is a **hosted-checkout + product-catalog** gateway: you define products in its dashboard and a
checkout takes a `product_cart` of `{product_id, quantity}`, not an arbitrary amount. Servd order
payments are **arbitrary computed totals**. The two models are reconciled by a decision (confirmed
with the product owner):

- **One dynamic-priced product per order.** We keep a single dashboard product (its id in
  `BACHS_PRODUCT_ID`) and send the order's computed total as a **per-item fixed-price override** in
  the cart (`pricing:{price_type:"fixed", amount:"<decimal>"}`), with `reference` = the order's
  payment ref. Servd stays the price authority — the Bachs catalog price is never trusted; the
  server always decides the amount. No per-dish catalog to mirror.

## Architecture: poll-first (house rule)

Webhooks are a **secondary nudge**, never the settle source — same as Payshiga/Paystack:

- `CreateCharge` → `POST /v1/checkout-sessions` → returns `checkout_id` + `checkout_url`. We store
  the `checkout_id` as the payment's `provider_ref` and send the payer to `checkout_url`.
- `VerifyCharge(checkout_id)` → `GET /v1/checkout-sessions/{id}` is the **primary** settle check.
  It returns `"successful"` only when the retrieved checkout `status == "completed"`. The reconcile
  ticker and the on-demand "I've paid" verify both call it, so a charge settles from polling even if
  no webhook ever arrives.
- `VerifyWebhook` validates `X-Bachs-Signature-V2` and, when valid, the service re-verifies via
  `VerifyCharge` and settles through the one idempotent `reconcilePayment`. The webhook body's
  amount/status are never trusted on their own.

### Amount match before fulfilling (hard requirement from the Bachs docs)

The docs require matching the paid amount+currency to the order before fulfilling. Two layers:

1. `captureSuccess` posts the **stored** order amount to the ledger, never the provider's claimed
   amount — so a mismatched checkout can't cause a wrong-amount capture.
2. `VerifyCharge` surfaces the checkout's verified amount on `ChargeResult.Amount`, and
   `reconcilePayment` **refuses to settle** (holds the payment pending, logs loudly with
   `SV-PAY-ERR-0024`, and stops re-polling) when that non-zero amount differs from the stored total.
   Providers that don't report a verified amount leave it zero and skip the check (behaviour
   unchanged for Payshiga/Paystack/mock).

### Events

`checkout.completed` and `collection.succeeded` both map to `charge.success` (fulfil on whichever
arrives first — the re-verify + idempotent capture makes "fulfil once" safe). `checkout.expired`
maps to `charge.failed`. `collection.failed` / `collection.underpaid` are **non-terminal** at Bachs
(a later payment can still complete the checkout), so they map through unchanged and the reconciler
simply keeps polling.

### Signature verification (its own verifier — NOT the shared SHA512 util)

`X-Bachs-Signature-V2` = `t=<ts>,v1=<sig>[,v1=<sig>...]`. Each `v1` is hex **HMAC-SHA256** of
`"<ts>.<rawbody>"` keyed with the endpoint's `whsec_` secret. We:
- read the **raw** body before any JSON parse,
- accept if **any** `v1` candidate matches (secret rotation sends two — comparing only the first
  fails during rotation),
- enforce a **±300s** timestamp tolerance (replay guard),
- fall back to the legacy `X-Bachs-Signature` + `X-Bachs-Timestamp` pair (same digest),
- constant-time compare, and **fail closed** on a missing secret/timestamp/signature.

The shared `verifyHMACSHA512` is SHA512-over-raw-body (Payshiga/Paystack); Bachs needs its own
SHA256-over-"ts.body" verifier, so it lives in `bachs.go`.

### Amounts: decimal strings ↔ int64 minor, NO FLOATS

Bachs amounts are decimal strings at the currency's precision (`"75000.00"`); Servd money is int64
minor units. `minorToDecimalString` / `decimalStringToMinor` convert both ways with pure integer
math (split on `.`, pad/validate the fractional part, reject excess precision rather than round).
"No floats, ever" holds end to end.

## Subscriptions

Scope included subscriptions, but Bachs's recurring model is a **recurring-product checkout** that
Bachs itself owns the lifecycle of (`customer.subscription.*` events; there is no
charge-authorization endpoint). Servd already has its **own** subscription engine (poll-first
renewals, dunning, invoices, ledger). Running Bachs's native subscription lifecycle alongside it
would create two competing subscription state machines.

**Decision:** Servd's subscription engine stays the single source of truth; it uses Payshiga/Paystack
for card-on-file recurring charges (`ChargeAuthorization` / `CreateCardSetup`). Bachs's
`ChargeAuthorization` and `CreateCardSetup` therefore **fail closed** rather than invent an endpoint.
A Bachs-native recurring checkout (where Bachs owns the subscription) is a separate, larger design
that would require Servd to consume Bachs subscription events as the authority — intentionally not
built here. Revisit if the product wants Bachs to own subscription billing.

Payouts/transfers are a Bachs Connect/marketplace concern outside this integration; `ResolveAccount`
/ `Transfer` / `VerifyTransfer` fail closed so a misconfiguration can't route a Servd payout through
Bachs.

## VERIFY against sandbox (before trusting for real money)

- **Per-item price override shape.** We send `pricing:{price_type:"fixed", amount:"<decimal>"}` on the
  cart item. Confirm Bachs honours a per-checkout override over the catalog price and the exact field
  names (the checkout-sessions guide documents it; confirm live).
- **Retrieved checkout object.** Confirm the full `status` enum and that `amount`+`currency` are
  present on the retrieve response (the create response only showed `status:"open"`; the object
  schema page carries the enum). We treat `"completed"` as settled, everything else as pending.
- **Refund endpoint.** We POST `/v1/refunds {charge_id, amount?}` — confirm the real path/shape.
- **`checkout.completed` for a free/zero checkout.** The docs note it is also sent for a free
  checkout; our re-verify (settle only on `status=="completed"` + amount match) already guards this,
  but confirm behaviour.

## Dashboard setup (not code — the account owner does this)

1. Create ONE product (e.g. "Servd order"), note its `product_id` → `BACHS_PRODUCT_ID`.
2. Create a webhook endpoint pointing at `POST {API_BASE}/api/v1/payments/webhooks/bachs`; note its
   `whsec_` signing secret → `BACHS_WEBHOOK_SECRET`. (Webhooks are a nudge; polling settles even if
   the endpoint is never configured, but configure it for faster settle.)
3. Mint a sandbox API key (`sk_sandbox_…`) → `BACHS_KEY`.
4. `success_url` is `PAYMENT_CALLBACK_URL` and MUST be publicly reachable even in sandbox.
5. Switch the active provider to `bachs` via the admin provider-switch (RFC §7) when ready; until
   then `mock` (or whichever is selected) stays active. Bachs only registers at all once the key +
   product id are present.

## Files

- `internal/platform/providers/bachs.go` — the impl + V2 verifier + amount conversion.
- `internal/platform/providers/bachs_test.go` — request building, status/amount mapping, the V2
  signature verifier (valid / rotation / tampered / missing / stale / legacy), event mapping, amount
  round-trips, unsupported-ops-fail-closed.
- `internal/platform/providers/interfaces.go` — `ChargeResult.Amount` (additive, for the match guard).
- `internal/platform/config/config.go` — `BachsAPIKey/BaseURL/WebhookSecret/ProductID` (+ the
  `firstNonEmpty` helper so `BACHS_KEY`/`BACHS_API_KEY` both work).
- `internal/server/server.go` — `buildProviders` registers `bachs` when key + product id are present.
- `internal/modules/payment/payment.routes.go` — `POST /webhooks/bachs`.
- `internal/modules/payment/payment.service.go` — the reconcile amount-mismatch guard.
- `internal/modules/payment/payment.codes.go` — `SV-PAY-ERR-0024` (amount mismatch).
- `internal/platform/providers/mock.go` — `ScriptVerifyAmount` (test hook for the guard).
