.PHONY: all build run test test-integration test-sepolia lint fmt cover generate verify-generated tidy clean help

# Two-module repo:
#   /api      — OpenAPI spec + generated server stubs/client (own go.mod)
#   /service  — main binary, services, internals, integration tests
# This Makefile dispatches into each module so contributors don't have to
# remember which directory holds which command.

GO ?= go
SERVICE_DIR := service
API_DIR := api
BIN := $(SERVICE_DIR)/bin/vencura

all: build

# ─── Build & run ───────────────────────────────────────────────────────────────

build:
	mkdir -p $(SERVICE_DIR)/bin
	cd $(SERVICE_DIR) && $(GO) build -o bin/vencura ./cmd/server

run:
	cd $(SERVICE_DIR) && $(GO) run ./cmd/server

# ─── Test ──────────────────────────────────────────────────────────────────────

# Unit tests for both modules. -race + -count=1 (defeats Go's test cache).
test:
	cd $(API_DIR) && $(GO) test -race -count=1 ./...
	cd $(SERVICE_DIR) && $(GO) test -race -count=1 ./...

# Integration tests live in /service/tests and require -tags=integration.
test-integration:
	cd $(SERVICE_DIR) && $(GO) test -race -count=1 -tags=integration ./tests/...

# Opt-in real-Sepolia smoke for the ethereum client. Read-only.
test-sepolia:
	cd $(SERVICE_DIR) && $(GO) test -count=1 -tags=sepolia ./internal/chain/ethereum/...

cover:
	cd $(SERVICE_DIR) && $(GO) test -race -count=1 -coverprofile=coverage.out -coverpkg=./... ./...
	cd $(SERVICE_DIR) && $(GO) tool cover -func=coverage.out | tail -n 1
	cd $(SERVICE_DIR) && $(GO) tool cover -html=coverage.out -o coverage.html

# ─── Lint, fmt, codegen ────────────────────────────────────────────────────────

lint:
	cd $(API_DIR) && $(GO) vet ./...
	cd $(SERVICE_DIR) && $(GO) vet ./...
	@command -v golangci-lint >/dev/null 2>&1 \
		&& (cd $(SERVICE_DIR) && golangci-lint run) \
		|| echo "golangci-lint not installed, skipped"

fmt:
	cd $(API_DIR) && $(GO) fmt ./...
	cd $(SERVICE_DIR) && $(GO) fmt ./...

# Regenerate everything that's generated. Today that's:
#   - api/api.gen.go              from api/openapi.yaml
#   - service/config-schema.json  from service/internal/config/config.go
# Run after editing the OpenAPI spec OR the Config struct.
generate:
	cd $(API_DIR) && $(GO) generate ./...
	cd $(SERVICE_DIR) && $(GO) generate ./...

# CI guardrail: re-run codegen and fail if the working tree is dirty.
# Catches "forgot to commit the regenerated artifact" mistakes.
verify-generated:
	cd $(API_DIR) && $(GO) generate ./...
	cd $(SERVICE_DIR) && $(GO) generate ./...
	@if ! git diff --quiet -- '$(API_DIR)/*.gen.go' '$(SERVICE_DIR)/config-schema.json'; then \
		echo "Generated code is out of date. Run 'make generate' and commit."; \
		git diff -- '$(API_DIR)/*.gen.go' '$(SERVICE_DIR)/config-schema.json' | head -60; \
		exit 1; \
	fi

# Sync go.mod/go.sum across both modules.
tidy:
	cd $(API_DIR) && $(GO) mod tidy
	cd $(SERVICE_DIR) && $(GO) mod tidy

# ─── Housekeeping ──────────────────────────────────────────────────────────────

clean:
	rm -rf $(SERVICE_DIR)/bin $(SERVICE_DIR)/dist $(SERVICE_DIR)/tmp
	rm -f $(SERVICE_DIR)/coverage.out $(SERVICE_DIR)/coverage.html
	rm -f $(SERVICE_DIR)/*.db $(SERVICE_DIR)/*.db-shm $(SERVICE_DIR)/*.db-wal

help:
	@echo "Targets:"
	@echo "  build              — compile $(BIN)"
	@echo "  run                — go run the server (uses .env at repo root)"
	@echo "  test               — unit tests for both modules with -race"
	@echo "  test-integration   — boots full app + mock chain end-to-end"
	@echo "  test-sepolia       — opt-in, hits real Sepolia (read-only)"
	@echo "  cover              — coverage report at $(SERVICE_DIR)/coverage.html"
	@echo "  lint               — go vet across both modules"
	@echo "  fmt                — go fmt across both modules"
	@echo "  generate           — regen $(API_DIR)/api.gen.go from openapi.yaml"
	@echo "  verify-generated   — fail if generated code is out of date"
	@echo "  tidy               — go mod tidy across both modules"
	@echo "  clean              — wipe build + db artifacts"
