# syntax=docker/dockerfile:1

# ---- Servd backend (api) — multi-stage build (RFC §11b.i) ----------------------------------
# Stage 1 builds a static binary with the module cache mounted for fast rebuilds.
# Stage 2 is a minimal non-root Alpine image carrying ONLY the binary + CA certs
# (needed so the Mongo driver can verify TLS to Atlas / mongodb+srv endpoints).
#
# Why Alpine and not distroless/static: Brimble's runtime launches the container's start
# command through /bin/sh, which distroless images do not ship — the container failed to
# start with "failed to load /bin/sh: no such file or directory" (exit 127). Alpine keeps
# the image tiny (~15MB) and non-root while providing the shell the platform expects. The
# Go binary is fully static (CGO_ENABLED=0), so it runs on musl without any libc concern.
#
# This image builds the API ONLY. It never starts a database. At runtime it connects to
# whatever MONGO_URI points at (standalone, replica set, or Atlas +srv), injected as a secret.
# The container listens on $PORT and binds 0.0.0.0 — do NOT hardcode PORT in prod (Brimble sets it).

# ---------- build stage ----------
FROM golang:1.27-bookworm AS build
WORKDIR /src

# Download deps first (cached layer) — copy go.mod/go.sum before the rest of the source.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

# Copy the source and build a static, stripped binary for linux/amd64 by default
# (override with --build-arg TARGETARCH for arm64 multi-arch builds).
COPY . .
ARG TARGETOS=linux
ARG TARGETARCH=amd64
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api

# Also build the migrate runner + the worker. The platform runs `/app/migrate up` as the
# pre-start command (brimble.toml before_start) so the schema is at head before any process
# serves; the worker is the PROCESS_ROLE=worker instance (drains the outbox + timers). Both are
# tiny static binaries and keep schema migration OUT of the api/worker processes (no startup race).
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate \
 && CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/worker ./cmd/worker

# ---------- runtime stage ----------
# Alpine: has /bin/sh (required by the platform's start wrapper), ships a package
# manager only at build time, and runs as a created non-root user at runtime.
FROM alpine:3.21 AS runtime
WORKDIR /app

# CA certs for TLS to Atlas / mongodb+srv; tini is a tiny init so signals (SIGTERM
# for graceful shutdown) reach the app as PID 1's child. Create a non-root user.
RUN apk add --no-cache ca-certificates tini \
    && addgroup -S servd && adduser -S -G servd servd

# Copy the static binaries in and hand ownership to the non-root user. `migrate` runs as the
# platform pre-start command; `worker` is launched by the worker instance's start command.
COPY --from=build --chown=servd:servd /out/api /app/api
COPY --from=build --chown=servd:servd /out/migrate /app/migrate
COPY --from=build --chown=servd:servd /out/worker /app/worker

# Role-based entrypoint. Brimble's `deploy.start` from brimble.toml is NOT reliable for the worker
# service (its config-apply fails with "Autoscaling group already exists", so the start override never
# lands and the "worker" ran /app/api silently — AI-Snap jobs sat in `extracting` forever). The image
# itself therefore picks the binary from PROCESS_ROLE: `worker` runs /app/worker, anything else (the
# api service sets nothing / "api") runs /app/api. exec so tini's child is the real process (SIGTERM).
RUN printf '#!/bin/sh\nif [ "$PROCESS_ROLE" = "worker" ]; then exec /app/worker; fi\nexec /app/api\n' > /app/entrypoint.sh \
    && chmod 0755 /app/entrypoint.sh && chown servd:servd /app/entrypoint.sh

# Document the default port; Brimble assigns $PORT at runtime and the app reads it.
ENV PORT=8080
EXPOSE 8080

# Non-root. No DB is ever started here. tini reaps and forwards signals to the API.
USER servd:servd
ENTRYPOINT ["/sbin/tini", "--", "/app/entrypoint.sh"]
