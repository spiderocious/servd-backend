# CLAUDE.md — Servd backend

Read this first. It orients you; [`rules.md`](./rules.md) is the binding checklist. The full
design is the RFC at `ai-engineering/backend/servd-backend-rfc.html` (source:
`ai-engineering/backend/plan/source/*.md`). Current sprint:
`ai-engineering/sprints/003-16-12-2026-backend-core/`.

## What this is
The Servd backend: a QR-ordering + table-service platform for Nigerian restaurants. One
**Go 1.27 + Gin modular monolith**, module path `servd/backend`, deployed on **Brimble**
(single-env, prod-only). Datastores: **Postgres** (source of truth), **Redis** (cache / SSE
fan-out / rate-limit / OTP / idempotency / queue), **Mongo** (audit, AI-Snap jobs, raw webhook
captures).

## The non-negotiables (see rules.md for the full list)
1. **Strict layers:** `routes → controller → service → repo`, dependencies inward only.
   `*gin.Context` stops at the controller. Services take typed input, return `ServiceResult[T]`,
   and **never import gin or see a request**. Repos do datastore access only.
2. **The code system:** every outcome — success and **every** logical branch, validation error,
   auth/authz/business-rule stop — carries a stable `SV-<DOMAIN>-<KIND>-<NNNN>` identity from the
   `codes` registry, **distinct from the HTTP status**, plus a `trace_id`. Given a code you can
   tell which branch ran. Never inline a status or a message string.
3. **Money is a value object** (`int64` minor units + currency). **No floats, ever.** All money
   movement goes through the **ledger** (balanced, idempotent) — never an `UPDATE balance`.
4. **Every external dependency is behind an interface** with a real impl **and** a scriptable
   **mock**. Callers hold the interface, never a concrete provider. Provider selection is
   **global** (one active impl per capability, platform-wide).
5. **Connect-only datastores.** The app connects to what the env names; it never creates, drops,
   or flushes a database. Migrations are the only schema authority (golang-migrate, pre-start,
   forward-only).
6. **Tenant scoping on every query.** Cross-tenant access is **403**, never 404.
7. **Multi-currency by design, NGN today.** Timestamps stored UTC. Server is the clock — never
   trust a device clock; realtime timers are rendered from server `*_at` timestamps.

## Module anatomy (every module looks the same)
```
internal/modules/<name>/
  <name>.routes.go       Register(group, deps) — owns its middleware order
  <name>.controller.go   thin: parse+validate → service → ResponseUtil
  <name>.service.go      business logic; typed in, ServiceResult[T] out; NO gin
  <name>.repo.go         Postgres (pgx/sqlc) or Mongo access only
  <name>.iface.go        the service interface other modules depend on
  <name>.types.go        wire types + row types + mappers (row→wire, dates→ISO)
  <name>.codes.go        this module's SV-… success/error codes
  <name>.events.go       outbox event kinds + SSE events it emits
  <name>_test.go         seam tests (service + contract)
```

## Platform libraries (`internal/platform/*`)
`codes` · `messages` · `money` · `httpx` (ServiceResult, envelope, ResponseUtil, middleware,
ratelimit, idempotency) · `logging` (slog + trace_id) · `postgres` · `mongo` · `redis` · `config`
(DB-backed, scoped, cached) · `providers` (registry + mocks) · `outbox` · `sse` · `metrics` ·
`mail` · `notify`.

## Process roles (one image)
`cmd/api` (HTTP + SSE) and `cmd/worker` (`PROCESS_ROLE=worker` — drains outbox + queue: webhooks,
renewals, payouts, AI-Snap, email, SSE delivery). A stopped worker's symptom is silence — say so
loudly in any change that adds time-based behaviour.

## Tech choices (settled — don't re-litigate)
Gin (not chi). pgx + **sqlc** typed queries, **no ORM**. **golang-migrate** migrations, pre-start.
Plain pgx pool now; keep it **PgBouncer-transaction-mode-safe** (no reliance on server-side
prepared statements that break under a pooler). **SSE** for realtime (no WebSocket). JWT access +
refresh, **no revocation in v1** (carry a `sid` so a denylist can switch on later).

## Working style here
- Match existing patterns; read a neighbouring module before adding one.
- `go build ./... && go vet ./... && go test ./...` must be green before you call anything done.
- Keep API.md and qa-handoff.md current as you add endpoints — the code system is only useful if
  the docs enumerate every variant + code.
- Secrets live in `.env` (gitignored) and Brimble env vars — **never** in a tracked file; mask
  keys in any output.
