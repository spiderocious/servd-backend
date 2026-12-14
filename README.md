# Servd backend

Go + Gin modular monolith — the service the [RFC](../ai-engineering/backend/servd-backend-rfc.html)
designs, started at small scale. This first slice ships **one module (`lead`)** and **Mongo only**
(no Redis, no Postgres yet), with the platform spine (codes, messages, Money-ready envelope,
tracing, strict layers) already in place so later modules slot in without reshuffling.

> Status: foundation + the leads endpoint. The RFC is still a **draft** (not approved).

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
internal/modules/lead/      feature slice: routes · controller · service · repo · iface · types · codes
internal/server/            composition root: engine, chain, /healthz, /api/v1, module registration
Dockerfile                  multi-stage, distroless, non-root (§11b.i)
```

Every module follows the same anatomy: `routes → controller → service → repo`, dependencies
point inward only, `*gin.Context` stops at the controller, services return `ServiceResult[T]`
(never a thrown domain error), repos do Mongo only.

## The endpoint

`POST /api/v1/leads` — captures a lead into Mongo.

Request (default schema; adjust `lead.types.go` + validation when the exact payload is fixed):
```json
{ "name": "Ada Obi", "email": "ada@example.com", "phone": "+2348012345678",
  "company": "Peppersoup Villa", "message": "…", "source": "landing-page", "meta": {} }
```

Responses share one envelope (client branches on `code`, never the HTTP status):

| Outcome | HTTP | `code` |
|---|---|---|
| Created | 201 | `SV-LEAD-OK-0001` |
| Already submitted (dedupe on email, case-insensitive) | 200 | `SV-LEAD-OK-0002` |
| Validation failed (per-field `fields`) | 422 | `SV-LEAD-ERR-0001` |
| Malformed JSON | 400 | `SV-REQ-ERR-0001` |

Also: `GET /healthz` (pings Mongo — the Brimble health probe).

## Running it

The app **never starts a database** — it only connects to whatever `MONGO_URI` names
(`mongodb://` standalone, `mongodb+srv://` Atlas, replica set; TLS honoured from the URI).
There is **no compose file**: you supply `MONGO_URI` in every environment.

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
  servd-backend
```

**Prod (Brimble):** deploy the Dockerfile image only. Inject `MONGO_URI` (your existing managed
Mongo), `MONGO_DB`, `APP_ENV=production`, `CORS_ALLOW_ORIGINS` as secrets/vars. Brimble assigns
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
