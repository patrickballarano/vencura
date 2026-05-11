---
name: vencura-build
description: Build the VenCura custodial wallet API in Go per the approved plan at .claude/plans/hi-i-want-to-fluttering-wolf.md. Triggers when the user asks to build/implement VenCura, build the custodial wallet API, execute the VenCura plan, or scaffold the FireblocksWallet project. Loads execution context (layout, libraries, sharp edges, build order) before any code is written.
---

# VenCura — build skill

You are implementing a take-home interview project. The plan was reviewed and approved by the user. **Read it before doing anything else:** `.claude/plans/hi-i-want-to-fluttering-wolf.md`.

The interviewer is evaluating: clean Go architecture, comprehensive testing, and demonstrated understanding of custody primitives. The repo is greenfield Go (an `.idea/` directory is the only thing present at start).

## Hard requirements (don't violate these)

- **Layered architecture.** `handler → service → {repository, chain}`. Handlers validate DTOs and call a service. Handlers never touch the database or the chain. Services own orchestration, locks, and policy.
- **`ChainClient` is a pure I/O interface.** No key handling. Signing lives in `service/internal/chain/signer.go` as plain functions that take a `*ecdsa.PrivateKey` and a payload. The mock implements only `ChainClient`.
- **Per-wallet nonce serialization.** A `sync.Map` of `*sync.Mutex` keyed by address in the tx service. Lock spans `PendingNonce → build → sign → broadcast`. Released **before** waiting for receipt. Test it with a 100-goroutine concurrent-send test asserting no nonce reuse.
- **Envelope encryption for private keys.** Per-wallet DEK from `crypto/rand` encrypts the priv key with AES-256-GCM. The DEK itself is encrypted with AES-256-GCM under a master KEK loaded from `VENCURA_CRYPTO__MASTER_KEK_B64` env. Plaintext keys exist only inside the signer call; wipe the byte slice on `defer`.
- **Hybrid tx lifecycle.** `POST /wallets/:id/send` returns `202 + tx_hash` after broadcast (sync). A separate `ConfirmationWorker` goroutine ticks every 5s, polls `pending` rows, calls `WaitMined`, and updates status to `confirmed` / `failed` / `dropped`.
- **Comprehensive tests.** Coverage target ≥85% on `internal/`. In-memory SQLite + migrations applied per-test. Hand-written mocks for `ChainClient` (no testify/mock codegen). Real bcrypt at `MinCost` and real JWT signing in auth tests.

## Sharp edges (these will eat your time if you don't pre-empt them)

1. **CGO is unavoidable.** go-ethereum's `secp256k1` needs CGO. Build with Debian, not Alpine. Dockerfile: `golang:1.22-bookworm` builder with `CGO_ENABLED=1`, `debian:bookworm-slim` runtime with `ca-certificates`.
2. **EIP-1559 only.** Sepolia is post-merge. Use `types.LatestSignerForChainID(chainID)` and build `types.DynamicFeeTx` with `GasTipCap` + `GasFeeCap`. Compute `GasFeeCap = baseFee*2 + tipCap`. Avoid the older `HomesteadSigner` / `EIP155Signer` constructors.
3. **`abigen` for ERC-20.** Don't hand-roll ABI packing. Drop the standard ERC-20 ABI in `service/internal/chain/erc20/erc20.json`, generate `erc20.go` via `abigen`, commit the generated file, document the `go:generate` directive.
4. **Infura rate limits.** Wrap every ethclient call in a `golang.org/x/time/rate.Limiter` (default 5 req/s, configurable via env). One reviewer hammering will 429 you mid-demo otherwise.
5. **Bcrypt cost in tests.** Inject cost via config. Tests use `bcrypt.MinCost` or auth tests crawl.
6. **DB driver.** Use `modernc.org/sqlite` (pure Go) for SQLite — saves a CGO dimension on the data layer even though chain still needs CGO.
7. **Migrations on Fly.io.** Embed migrations into the binary via `embed.FS` and apply them on startup. A fresh persistent volume must self-bootstrap.
8. **Dropped-tx recovery is out of scope.** Mark `pending` → `dropped` after N minutes (configurable, default 15). Document the limitation in the README's security section.

## Build order (follow this — earlier steps unblock later ones)

1. `go mod init`, `Makefile`, `Dockerfile`, `fly.toml`, `.env.example`, `.gitignore`.
2. `service/internal/config` (stdlib env loader, `Load() (*Config, error)`), `service/internal/logger` (slog), `service/internal/domain` (User, Wallet, Tx + sentinel errors), `service/internal/crypto/envelope.go` + tests.
3. `migrations/0001_init.up.sql` (per the plan's schema), `service/internal/repository/testdb` helper, `service/internal/repository/interfaces.go`, `service/internal/repository/sqlite/{user,wallet,tx}.go` + tests.
4. `service/internal/auth` — bcrypt + JWT issue/verify + tests.
5. `service/internal/chain/client.go` (interface), `service/internal/chain/signer.go` (EIP-191 + EIP-1559) + tests, `service/internal/chain/mock`, `service/internal/chain/erc20` (`go:generate` + commit output), `service/internal/chain/ethereum` (real impl with rate limiter).
6. `service/pkg/user`, `service/pkg/wallet`, `service/pkg/tx` (incl. nonce-lock map, send + sign + history + internal-transfer + ConfirmationWorker), all with mock-chain + in-memory-repo tests, plus the concurrent-send test.
7. `service/internal/http/{router,middleware,dto}.go`, `service/internal/http/handlers/{auth,wallets,transactions,health}.go` + httptest tests covering 2xx + 4xx paths and ownership 404s.
8. `cmd/server/main.go` — wire everything, embed migrations, start ConfirmationWorker, graceful shutdown on SIGTERM.
9. `web/` — vanilla TS + HTML SPA: login/register, wallet list + create, balance view, sign-message form, send form, tx history with status polling. Served by Go from a `//go:embed web/*` filesystem.
10. Integration tests — `//go:build integration`, full register → login → create wallet → send → poll-confirmed via real router + mock chain. Sepolia opt-in test under `//go:build sepolia` (read-only `BalanceNative` only — don't make reviewers fund a wallet).
11. README finalization (the design parts are already in place; fill in the concrete `make run` / `fly deploy` commands once you've actually run them).
12. Verify: `make lint && make test && make test-integration`. Boot locally, exercise the SPA flow. `fly deploy` if the user wants the live URL.

## Critical files (the lift list)

- `cmd/server/main.go` — wire-up, graceful shutdown, ConfirmationWorker startup
- `service/internal/chain/client.go` — interface, the testability anchor
- `service/internal/chain/signer.go` — EIP-191 + EIP-1559, key buffer wipe on defer
- `service/internal/chain/ethereum/client.go` — go-ethereum impl + `rate.Limiter`
- `service/internal/chain/mock/mock.go` — hand-written mock
- `service/internal/crypto/envelope.go` — DEK/KEK envelope encryption
- `service/pkg/tx/service.go` — per-wallet nonce mutex + send orchestration
- `service/pkg/tx/worker.go` — ConfirmationWorker
- `service/internal/repository/sqlite/wallet.go` — encrypted blob columns
- `service/internal/repository/testdb/testdb.go` — in-memory test DB helper
- `service/internal/http/middleware.go` — auth + wallet-ownership middleware (404 on miss, not 403)
- `service/internal/http/handlers/{wallets,transactions,auth}.go`
- `migrations/0001_init.up.sql`
- `web/index.html`, `web/app.ts`

## Library pins (don't substitute without a reason)

- Router: `github.com/go-chi/chi/v5`
- DB: `modernc.org/sqlite` (pure Go) + `github.com/jmoiron/sqlx`
- Migrations: `github.com/golang-migrate/migrate/v4`
- Ethereum: `github.com/ethereum/go-ethereum` (ethclient, crypto, accounts/abi/bind)
- JWT: `github.com/golang-jwt/jwt/v5`
- Password: `golang.org/x/crypto/bcrypt`
- Rate limit: `golang.org/x/time/rate`
- UUIDs: `github.com/google/uuid`
- Test: `github.com/stretchr/testify` (assert + require only — no `testify/mock`)
- Logging: `log/slog` (stdlib)
- Config: stdlib `os.Getenv` + an explicit `Load()` (no third-party config dep)

## Things to NOT do

- Don't put a top-level `test/` directory — it fights `go test ./...`. Co-locate integration tests with the package they exercise using build tags.
- Don't use `pkg/` — there's no public-API surface for outside importers. Everything is `internal/`.
- Don't return private keys from any endpoint, ever, even on wallet creation.
- Don't log emails at INFO. Redact in the request logger.
- Don't cache nonces across requests. `PendingNonce` is authoritative for our scope.
- Don't hold the per-wallet lock across `WaitMined` — it would serialize all sends behind block confirmation latency.
- Don't write a `CLAUDE.md` if there's nothing useful in it that isn't already in this skill or the plan.
- Don't add features not in the plan. The optional features were already chosen with the user (multi-wallet, internal transfer, full history, ERC-20 send). Stop there.

## Verification before declaring done

1. `make lint && make test` — all green, ≥85% statement coverage on `internal/`.
2. `make test-integration` — full app boots with mocked chain, end-to-end flow passes.
3. `make test-sepolia` (with `SEPOLIA_TEST_ADDRESS` set) — read-only proof the real RPC works.
4. `make run` — `/healthz` returns 200; `/readyz` returns 200 once chain ping succeeds.
5. Manual SPA flow: register → create wallet → fund via faucet → refresh balance → sign message → send to a second wallet → watch status flip from `pending` to `confirmed`.
6. (If the user wants a live URL) `fly deploy` succeeds and `/healthz` is reachable on the Fly URL.
