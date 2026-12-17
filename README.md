# Servd backend

Go + Gin modular monolith — the service the [RFC](../ai-engineering/backend/servd-backend-rfc.html)
designs. The backend-core sprint ships the **full 16-module system** (identity, business, menu, tax,
order, call, shift, payment, payout, subscription, admin, config, report, table, aisnap, lead) on
**Postgres (source of truth) + Redis (cache / SSE / rate-limit / OTP / idempotency / queue) + Mongo
(audit, AI-Snap, raw webhook captures)**, with the platform spine (codes, messages, Money value
object + double-entry ledger, tracing, strict layers) underneath. Two process roles run off one
image: `cmd/api` (HTTP + SSE) and `cmd/worker` (`PROCESS_ROLE=worker` — outbox + timer loops).

> Status: backend-core sprint (003). Schema at migration v10.

## Layout (RFC §2d, §2d-bis, §9)

```
cmd/api/                    entrypoint (process role "api"): config → mongo → server → serve
internal/platform/          the shared spine (RFC §4)
  config/                   env-backed config; REFUSES to boot without MONGO_URI
  codes/                    SV-… code space, distinct from HTTP status (§4a)
  messages/                 one message registry, i18n-ready (§4b)
  httpx/                    ServiceResult, the envelope, ResponseUtil, middleware (§4a, §4j, §2a)
  logging/                  structured JSON logs with trace_id (§4d)
  mongo/                    connect-only driver wrapper; never creates/drops a DB (§2f.iii)
  redis/                    connect-only Redis wrapper; never flushed (§2f.ii) — rate-limit counters
  httpx/ratelimit.go        per-IP fixed-window limiter, fail-open (§12f.i)
internal/modules/lead/      feature slice: routes · controller · service · repo · iface · types · codes
internal/server/            composition root: engine, chain, /healthz, /api/v1, module registration
Dockerfile                  multi-stage, alpine:3.21 + tini, non-root (§11b.i) — NOT distroless:
                            Brimble's deploy.start wraps the entrypoint in /bin/sh, so a shell is required
```

Every module follows the same anatomy: `routes → controller → service → repo`, dependencies
point inward only, `*gin.Context` stops at the controller, services return `ServiceResult[T]`
(never a thrown domain error), repos do Mongo only.

## The endpoint

`POST /api/v1/demo-requests` — books a "free Servd demo" from the getservd.io popup.
Implements the contract in `landing-page/docs/demo-request-api.md` exactly (nested
contact/restaurant/meeting, enums, `requestId` idempotency, slot double-booking → 409).

Responses share one envelope (client branches on `code`, never the HTTP status):

| Outcome | HTTP | `code` |
|---|---|---|
| Booked | 201 | `SV-DEMO-OK-0001` |
| Same `requestId` already booked (idempotent retry) | 200 | `SV-DEMO-OK-0002` |
| Meeting slot already taken | 409 | `SV-DEMO-ERR-0001` |
| Field validation failed (per-field `fields`) | 422 | `SV-DEMO-ERR-0002` |
| Too many requests (rate limit) | 429 | `SV-REQ-ERR-0429` (+ `Retry-After`) |
| Malformed JSON | 400 | `SV-REQ-ERR-0001` |

Also: `GET /healthz` (pings Mongo + Redis — the Brimble health probe).

Stored in Mongo collection `demo_requests`, with unique indexes on `request_id` (idempotency)
and `slot_key` = `mode|startsAt` (double-booking guard).

### Rate limiting (RFC §12f.i)
Per-IP fixed window on `POST /demo-requests`, backed by Redis. Defaults `RATE_LIMIT_MAX=5`,
`RATE_LIMIT_WINDOW=10m` (env-tunable). Keyed on the client IP (leftmost `X-Forwarded-For`,
which Brimble's edge sets). It is **fail-open**: if Redis errors at request time the request is
allowed and a warning logged — a Redis blip must never cost a lead, and Mongo still enforces
dedupe + no double-booking. Redis is **required at boot** (so limiting is always on); it is
connect-only and never flushed.

### Not implemented (by request)
- **Confirmation email + WhatsApp** — not sent. The endpoint only captures the booking.

## Running it

The app **never starts a database** — it only connects to what `MONGO_URI` and `REDIS_URL`
name (`mongodb://`/`mongodb+srv://`/replica set for Mongo; `redis://`/`rediss://` for Redis;
TLS honoured from either URL). There is **no compose file**: you supply both URLs in every
environment. **Both are required at boot** — the app refuses to start without them, with no
silent fallback. Neither is ever flushed or dropped.

**Local (binary):**
```bash
cp .env.example .env            # edit MONGO_URI to point at your dev Mongo
set -a; source .env; set +a
go run ./cmd/api
```

**Local (Docker):**
```bash
docker build --build-arg TARGETARCH=arm64 -t servd-backend .   # drop the arg for amd64
docker run --rm -p 8080:8080 \
  -e MONGO_URI="mongodb://host.docker.internal:27017" \
  -e MONGO_DB="servd" \
  -e REDIS_URL="redis://host.docker.internal:6379/0" \
  servd-backend
```

**Prod (Brimble):** deploy the Dockerfile image only. Inject `MONGO_URI` (your existing managed
Mongo), `MONGO_DB`, `REDIS_URL` (your existing managed Redis), `APP_ENV=production`,
`CORS_ALLOW_ORIGINS` as secrets/vars. Brimble assigns
`$PORT`; the app binds `0.0.0.0:$PORT`. **No new database is created** — the compose-style dev
Mongo does not exist here, so there is nothing that could spin one up or overwrite your data.

## Safety guarantees baked in
- Refuses to boot without an explicit `MONGO_URI` (no silent localhost fallback).
- Only connects + reads/writes its own `leads` collection; never drops/creates databases.
- Index creation is additive and idempotent (safe on every boot, over existing data).
- Any boot failure exits non-zero → a bad deploy never serves traffic.

## Verify / dev checks
```bash
go vet ./...
go build ./...
```
