# rules.md — binding rules for the Servd backend

A checklist to stick to. If a change breaks one of these, it's wrong — fix the change, not the
rule. Orientation lives in [`CLAUDE.md`](./CLAUDE.md).

## 1. Layering (SoC)
- [ ] `routes → controller → service → repo`; dependencies point **inward only**.
- [ ] `*gin.Context` never passes the controller. Services take typed structs, return
      `ServiceResult[T]`. A service that imports `gin` is a bug.
- [ ] Repos do datastore access **only** — no business rules, no HTTP.
- [ ] A module never imports another module's repo or touches its tables. Cross-module calls go
      through the other module's **service interface** (`<name>.iface.go`).
- [ ] No import cycles. `ledger` depends on nothing domain-specific (lowest layer).

## 2. The code system
- [ ] Every response — success and failure — is the one envelope, shaped only by `ResponseUtil`.
- [ ] Every outcome carries an `SV-<DOMAIN>-<KIND>-<NNNN>` identity from the `codes` registry.
      **Distinct logical branches get distinct codes** (don't collapse "Sunday" and "past date"
      into one generic validation code — a reader must tell them apart by the code).
- [ ] Success has codes too. Register codes in `<module>.codes.go`; a duplicate identity panics
      at boot (keep it that way).
- [ ] Never inline an HTTP status or a human message in a handler. Status is a separate coarse
      field on the code; messages come from the `messages` registry by key.
- [ ] Every response carries `trace_id`; it's also the `X-Request-Id` header. Mutations write it
      to the row/audit event they create.

## 3. Money & ledger
- [ ] Money is `money.Money{amount int64 minor-units, currency}`. **No `float` anywhere near money.**
- [ ] Serialise money as `{amount, currency, currencyCode}` via ResponseUtil — never a formatted
      string; `int64` beyond JS-safe range serialises as a string.
- [ ] All money movement posts a **balanced** double-entry journal with an **idempotency key** and
      a typed kind. Assert balanced **before** write. Never `UPDATE account SET balance = …`.
- [ ] Balances and finance figures are **ledger views**, never stored running sums.
- [ ] Prices are **re-computed server-side** at order time and **snapshotted** on the line — never
      trust a client total. Tax lines are computed at order time and **frozen**.

## 4. Providers & external deps
- [ ] Each external capability is a narrow Go interface with a real impl **and** a scriptable
      `mock` (success/failure/pending/timeout/specific code, + mock webhooks).
- [ ] Callers depend on the interface; adding/switching a provider is **config, not code**.
- [ ] Selection is **global** (one active impl per capability, platform-wide). Resolver takes a
      `ctx` so per-restaurant scope can be added later — but v1 ignores tenant for selection.
- [ ] Vendor amounts normalise to Money; vendor errors map to our `SV-…` codes. No vendor quirk
      leaks past the interface.

## 4b. Idempotency
- [ ] Every money-moving `POST` requires an `Idempotency-Key`. A replay with the same body returns
      the original response; a different body → `idempotency_mismatch` (422).
- [ ] Webhook processing is idempotent on the provider's `data.id`/`reference`.
- [ ] Ledger posts carry their own idempotency key so a retried capture never double-posts.
- [ ] On a provider 5xx for a transfer/payout: **verify-before-retry** (status-check first — never
      blind-retry money out).

## 5. Datastores
- [ ] **Connect-only.** Never create/drop a database, never `FLUSHDB`, never a destructive op.
- [ ] Schema changes only via **golang-migrate**, forward-only, run pre-start; destructive steps
      are two-phase (add → backfill → switch → drop later).
- [ ] Postgres = source of truth (pgx + **sqlc**, no ORM). Mongo = audit/jobs/webhook captures.
      Redis = ephemeral (cache/SSE/rate-limit/OTP/idempotency/queue), **never** a source of truth.
- [ ] Keep pgx usage **PgBouncer-transaction-mode-safe** (don't depend on session-pinned state or
      server-side prepared statements that break under a pooler).

## 6. Auth & tenancy
- [ ] JWT access ≤15m (asymmetric), refresh ~30d (opaque, rotated). Carry a `sid` claim (v1 has no
      revocation, but the hook is there).
- [ ] Two independent gates on protected routes: **RBAC perm** (`RequirePerm`) **and** **plan
      feature** (`RequireFeature`). Plus tenant scoping on every query.
- [ ] Cross-tenant access is **403 forbidden**, never 404 (don't leak existence).
- [ ] Sensitive actions (refund, bank-account change, …) need a **manager step-up** and are
      **audited**.
- [ ] OTP/PIN/login are rate-limited; PINs/passwords hashed (Argon2id), constant-time compares.
      Never store a PAN/CVV — only a provider card-auth reference (PCI SAQ-A).

## 7. Realtime
- [ ] **SSE only** (server→client). Client actions stay REST. No WebSocket, no hybrid.
- [ ] Events originate from the **transactional outbox** — never fire for a rolled-back change.
      At-least-once delivery ⇒ events carry an id and consumers dedupe.
- [ ] Timers/late-derivation are **server-computed** from `*_at` timestamps; clients only render
      countdowns. Never trust a device clock.

## 8. Observability
- [ ] Structured JSON logs, one event per line, each with `trace_id`. HTTP access log uses the
      **route template**, not the raw path (no PII/cardinality).
- [ ] **No PII in logs or metric labels** (mask emails/phones/PANs).
- [ ] `/metrics` exposes request/latency/error by module+severity, SSE conns, outbox lag, queue
      depth, per-provider stats, and a **ledger-imbalance gauge that must always read 0**.
- [ ] Every mutating action (human **or** system) writes an audit event.

## 9. Secrets & privacy
- [ ] Secrets only in `.env` (gitignored) and Brimble env vars. Never in a tracked file. Mask keys
      in any command output.
- [ ] The owner's personal data is private — never send it to an external service without explicit
      approval.

## 10. Done means done
- [ ] `go build ./... && go vet ./... && go test ./...` all green.
- [ ] New endpoints appear in **API.md** with **every** response variant + code, and in
      **qa-handoff.md**'s edge-case → code table.
- [ ] Tests exist for the invariant seams the change touches (ledger balance, idempotency replay,
      order+payment tx, tax freeze, concurrent status, tenant isolation).
- [ ] Nothing claimed "working" without having actually run it.
