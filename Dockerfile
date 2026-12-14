# syntax=docker/dockerfile:1

# ---- Servd backend (api) — multi-stage build (RFC §11b.i) ----------------------------------
# Stage 1 builds a static binary with the module cache mounted for fast rebuilds.
# Stage 2 is a minimal non-root distroless image carrying ONLY the binary + CA certs
# (needed so the Mongo driver can verify TLS to Atlas / mongodb+srv endpoints).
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

# ---------- runtime stage ----------
# distroless static: no shell, no package manager, runs as nonroot (uid 65532).
FROM gcr.io/distroless/static-debian12:nonroot AS runtime
WORKDIR /app

# CA certs come with distroless static's base; copy the binary in.
COPY --from=build /out/api /app/api

# Document the default port; Brimble assigns $PORT at runtime and the app reads it.
ENV PORT=8080
EXPOSE 8080

# Non-root by default (distroless nonroot). No DB is ever started here.
USER nonroot:nonroot
ENTRYPOINT ["/app/api"]
