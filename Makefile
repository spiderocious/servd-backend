# Servd backend — dev tasks. Reads DATABASE_URL etc. from .env (gitignored) when you `make -e`
# or export them yourself. Requires: go 1.27, sqlc (go install), a reachable Postgres/Mongo/Redis.

SQLC := $(shell go env GOPATH)/bin/sqlc

.PHONY: help
help:
	@echo "targets: sqlc | migrate-up | migrate-down | migrate-version | build | vet | test | test-int | run-api | run-worker"

# Regenerate type-safe DB code from internal/db/queries against the migration schema.
.PHONY: sqlc
sqlc:
	$(SQLC) generate

# Migrations (run as Brimble pre-start: `./migrate up`). DATABASE_URL must be set.
.PHONY: migrate-up
migrate-up:
	go run ./cmd/migrate up
.PHONY: migrate-down
migrate-down:
	go run ./cmd/migrate down $(or $(STEPS),1)
.PHONY: migrate-version
migrate-version:
	go run ./cmd/migrate version

.PHONY: build
build:
	go build ./...
.PHONY: vet
vet:
	go vet ./...

# Unit + any test that doesn't need a DB.
.PHONY: test
test:
	go test ./...

# Integration tests: require a reachable Postgres/Mongo/Redis (TEST_DATABASE_URL etc.).
# Tagged `integration` so plain `go test` stays fast and DB-free in CI without stores.
.PHONY: test-int
test-int:
	go test -tags=integration ./...

.PHONY: run-api
run-api:
	go run ./cmd/api
.PHONY: run-worker
run-worker:
	PROCESS_ROLE=worker go run ./cmd/worker
