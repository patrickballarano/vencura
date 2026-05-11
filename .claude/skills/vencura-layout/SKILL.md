---
name: vencura-layout
description: Where things live in the VenCura Go repo and which package owns what. Triggers when asked "where does X go", "what package should this live in", "how is the repo structured", or when starting work that needs to land code in the right layer (handler vs service vs repository vs chain). Loads the canonical layout + decision rules so changes go in the right place the first time.
---

# VenCura — repo layout & ownership

Authoritative answer to "where does X live" so you don't put a chain call in a handler or persistence logic in a service.

## The tree

The repo is **two Go modules**: `/api` for the OpenAPI contract + generated code, `/service` for everything else. The `Makefile` at the repo root dispatches into the right module for each command.

```
api/                          ─── module #1 ───
  go.mod                       module github.com/patrickballarano/vencura/api
  openapi.yaml                 source of truth for every HTTP type + route
  api.gen.go                   GENERATED. Never edit by hand; `make generate` rewrites it
  cfg.yaml                     oapi-codegen config
  gen.go                       //go:generate directive
  tools.go                     pin oapi-codegen as a tool dependency
  client/                      ergonomic Go SDK wrapping api.gen.go
                               (auth + auto-refresh + sentinel errors + SSE + WaitForTx)
    client.go, auth.go, wallets.go, transactions.go, friends.go,
    feed.go, notifications.go, events.go, session.go, errors.go,
    doc.go, README.md, client_test.go, example_test.go

service/                      ─── module #2 ───
  go.mod                       require github.com/patrickballarano/vencura/api (replace → ../api)
  config.yaml                  committed runtime tuning (non-secrets); has $schema directive
  config-schema.json           GENERATED (via `make generate`) — IDE autocomplete for config.yaml
  cmd/
    server/                    entrypoint, wire-up, graceful shutdown
    configschema/              GENERATOR — reflects on config.Config to write config-schema.json
  internal/                    common internals (only importable within service/...)
    auth/                      bcrypt password + JWT issue/verify
    chain/                     ChainClient interface + signer (pure I/O; never sees user IDs or DB)
      erc20/                   hand-written ERC-20 ABI helpers + memo trailing-bytes
      ethereum/                real go-ethereum impl with token-bucket rate limiter
      mock/                    hand-written test double (no testify/mock)
    config/                    layered koanf loader (defaults → yaml → env) + LoadDotenv helper
    crypto/                    envelope encryption (DEK per wallet, KEK from env)
    domain/                    entities + sentinel errors. Dependency-free center.
    http/                      transport: router, middleware, server.go (StrictServerInterface impl), sse.go, amount.go
    logger/                    slog setup (JSON in prod, text in dev)
    repository/                interfaces.go + sqlite/ + testdb/ (in-memory test helper)
      sqlite/                  sqlx-backed repos for users, wallets, txs, friendships, notifications + migrate.go
    storage/
      migrations/              NNNN_name.{up,down}.sql + migrations.go (embed.FS)
    testharness/               in-process Boot() + AuthedClient() shared by integration tests
    tokens/                    ERC-20 detection: cache + Detector interface
      etherscan/               Etherscan V2 API client
  pkg/                         domain bounded contexts — the "app packages"
    feed/                      aggregate self+friends confirmed-tx stream
    friend/                    friend requests + cohort lookups
    notification/              persisted user notifications + SSE fan-out
    tx/                        send (with per-wallet nonce mutex) + sign + history + ConfirmationWorker
    user/                      register, login, me
    wallet/                    create, list, balance, token detection
    web/                       embedded SPA: index.html, app.js, app.css + embed.go
  tests/                       integration tests (//go:build integration) — run via `make test-integration`
```

`service/pkg/*` holds the domain bounded contexts — `feed`, `friend`, `notification`, `tx`, `user`, `wallet`, plus the embedded SPA at `pkg/web`. They sit alongside `service/internal/` rather than nested under it because each one is a distinct app package with its own public surface, exported for use by the HTTP layer and by the testharness. `service/internal/` is reserved for shared infrastructure that isn't itself a domain (auth, crypto, repos, chain client, migrations, etc.).

Two things that look like duplicates but aren't:

- `service/internal/chain/erc20` (calldata helpers, no RPC) vs `service/internal/tokens` (which tokens does this wallet hold? — Etherscan-backed cache).
- `service/internal/repository/interfaces.go` (the contracts the service layer consumes) vs `service/internal/repository/sqlite/` (the only implementation today).

## Layering rules (don't violate these)

```
http handlers → services → { repository, chain, crypto, auth }
                              │
                              └── domain (everything imports this; it imports nothing inside the project)
```

- **Handlers** validate DTOs + map domain errors → HTTP status. They never touch DB or chain.
- **Services** orchestrate. They own locks, transactions across repos, and policy decisions (e.g. visibility defaults, ownership checks).
- **Repository** is persistence-only. No business rules, no chain calls.
- **Chain** is pure I/O. Never sees a private key, never imports the DB.
- **Signer** functions in `chain/signer.go` take `*ecdsa.PrivateKey` + payload — they're plain functions, not interface methods, so the mock chain stays key-free.

## Where to add a new HTTP endpoint

Five touchpoints, in order:

1. `api/openapi.yaml` — add the path + schemas.
2. `make generate` — regenerates `api/api.gen.go`. Don't hand-edit that file.
3. `service/internal/http/server.go` — implement the new method on `Server` (the StrictServerInterface impl). Map domain errors → typed responses.
4. `service/internal/http/router_test.go` — typed-client test for 2xx + at least one 4xx.
5. `service/internal/http/integration_test.go` — only if the endpoint changes a multi-step flow that already has an integration test.

## Where to add a new domain entity

1. `service/internal/domain/domain.go` — struct + db/json tags + sentinel errors if needed.
2. `service/internal/storage/migrations/NNNN_name.up.sql` + `.down.sql` — schema. Migrations apply on startup from the embedded FS.
3. `service/internal/repository/interfaces.go` — repo contract.
4. `service/internal/repository/sqlite/<entity>.go` — SQL impl, with `if isUniqueViolation(err) → ErrConflict` + `sql.ErrNoRows → ErrNotFound`.

## Where to add a new chain RPC method

1. `service/internal/chain/client.go` — extend the `ChainClient` interface.
2. `service/internal/chain/ethereum/client.go` — real impl wrapped in `c.wait(ctx)` for rate limiting.
3. `service/internal/chain/mock/mock.go` — mock impl with a recorded-calls slice and an error-override field for tests.

## Where to add a new chain primitive (ABI, signing, gas math)

- ERC-20 calldata: extend `service/internal/chain/erc20/erc20.go`. Don't ship abigen output — the surface is small, hand-rolled is clearer.
- Signing helpers: `service/internal/chain/signer.go`. Wipe plaintext key bytes on `defer`.
- Gas math: keep it in `service/pkg/tx/service.go` next to the other intrinsic-gas logic (see `intrinsicDataGas`).

## Where tests live

- **Co-located** with the package they exercise: `<package>/foo_test.go`.
- **Integration** tests share the package directory and use `//go:build integration`. Run via `make test-integration`.
- **Sepolia** real-RPC tests use `//go:build sepolia` and live next to the ethereum client. Run via `make test-sepolia`.
- **In-memory DB** for repo tests: `service/internal/repository/testdb/testdb.go` applies migrations per-test.

No top-level `test/` directory — that fights `go test ./...`.

## Where docs live

| File | Purpose |
|---|---|
| `README.md` | Project overview, design tradeoffs, API table, local + Fly deploy summary. |
| `fly.md` | Step-by-step Fly.io deployment guide (secrets, volumes, common failures). |
| `SECURITY.md` | Current security posture, threat model, known weaknesses, prioritized future work. |
| `.claude/skills/<name>/SKILL.md` | Workflow skills (this file is one). |

No `docs/` subdirectory yet — the four root markdowns are all linked from the README, so discoverability is fine. If a fifth doc shows up, consider grouping then.
