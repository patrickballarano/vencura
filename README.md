# VenCura

A multi-tenant custodial wallet API on Ethereum Sepolia. Users register, create one or more wallets, get balances (native ETH + ERC-20), sign messages, send transactions, transfer between their own wallets, and view full transaction history. Backend in Go; small vanilla-JS SPA served from the same binary.

```
make run                # boot locally on :8080
make test               # unit tests across both modules with -race
make test-integration   # full app + mocked chain end-to-end (in /service/tests)
make generate           # regen api.gen.go from api/openapi.yaml after spec edits
```

The repo is two Go modules (`/api` for the OpenAPI contract + generated code, `/service` for the binary, internals, and integration tests). The `Makefile` at the repo root dispatches into the right one for each command — most contributors don't need to think about the split.

---

## Why this design

A wallet API is the obvious target. The interesting questions sit one layer below it — **how do you store a private key safely**, **how do you not double-spend a nonce under concurrency**, **how do you keep the chain client mockable so tests stay fast and deterministic**, and (added later) **how do you let users attach a Venmo-style memo that survives onto Etherscan**. This implementation makes those tradeoffs explicit instead of hiding them in a single `Wallet` god-object.

### Architecture

```mermaid
graph TD
    Client(["Browser<br/>vanilla JS SPA<br/>(served by us)"])
    Volume[("SQLite<br/>persistent volume<br/>/data/vencura.db")]
    Infura(["Infura<br/>Sepolia RPC"])
    Etherscan(["Etherscan V2 API<br/>token detection"])

    subgraph Backend["VenCura Go server (single binary)"]
        Router["chi router"]
        MW["Middleware<br/>auth · request-id · logger<br/>wallet-ownership · CORS"]
        Handlers["Handlers<br/>StrictServerInterface impl<br/>DTOs in/out · no business logic"]

        subgraph Services["Service layer · orchestration · locks · policy"]
            UserSvc["user"]
            WalletSvc["wallet"]
            TxSvc["tx<br/>per-wallet nonce mutex"]
            FriendSvc["friend"]
            FeedSvc["feed"]
            NotifSvc["notification + SSE"]
        end

        Crypto["Sealer<br/>envelope encryption<br/>AES-256-GCM × 2"]
        Auth["Auth<br/>bcrypt + JWT"]
        Repo["Repository (sqlx)<br/>migrations embedded"]
        Chain["ChainClient interface<br/>pure I/O · never sees keys"]
        Tokens["Token detector<br/>cache + Etherscan client"]
        Worker["ConfirmationWorker<br/>5s tick · goroutine"]

        Router --> MW
        MW --> Handlers
        Handlers --> Services
        Services --> Crypto
        Services --> Auth
        Services --> Repo
        Services --> Chain
        WalletSvc --> Tokens
        Worker -->|"poll pending"| Repo
        Worker -->|"WaitMined"| Chain
        Worker -->|"emit terminal"| NotifSvc
    end

    Client -->|"HTTP/JSON"| Router
    NotifSvc -.->|"SSE push"| Client
    Repo -->|"reads / writes"| Volume
    Chain -->|"5 rps rate-limited"| Infura
    Tokens -->|"rate-limited"| Etherscan

    classDef async fill:#fef3c7,stroke:#92400e
    classDef secret fill:#fee2e2,stroke:#b91c1c
    classDef svc fill:#e0f2fe,stroke:#0369a1
    classDef ext fill:#f3f4f6,stroke:#4b5563,stroke-dasharray: 5 5
    class Worker async
    class Crypto secret
    class Services svc
    class Client,Volume,Infura,Etherscan ext
```

Inside the box is everything we ship; outside the box is everything we depend on. The four external boundaries (one client, one disk, two third-party APIs) are all the I/O surface area there is.

Three rules the layout enforces:

1. **Handlers never touch the database or the chain.** They validate DTOs and call a service.
2. **The chain client is a pure I/O interface.** Signing lives in a separate package as plain functions that take a key and a payload — never an interface call. This keeps the mock clean (no key handling) and keeps the real client purely about RPC.
3. **Per-wallet nonce serialization** lives in the tx service via a `sync.Map[address]*sync.Mutex`. The lock spans `PendingNonce → build → sign → broadcast`. Released before `WaitMined`, which a background worker handles.

### Architecture decisions

The ~6 choices that shaped everything else. Each is a "decision · why · trade-off" triple — the trade-off line is the one to push back on if you're rebuilding for production.

| # | Decision | Why | Trade-off |
|---|---|---|---|
| **1** | **Layered architecture** with `handler → service → {repo, chain, crypto, auth}`, `ChainClient` as a pure I/O interface (signing is plain functions in `chain/signer.go`). | Mock stays trivial (no key plumbing). Key material physically can't leak through an interface boundary. Tests of business logic don't need an RPC. | Slightly more files than a `Wallet` god-object; engineers must internalize "a handler that imports `repository` is a bug." |
| **2** | **Per-wallet nonce mutex** via `sync.Map[address]*sync.Mutex`, locked across `PendingNonce → sign → broadcast` and released **before** `WaitMined`. | Eliminates intra-instance double-spend. Doesn't serialize across wallets — sends from different wallets stay independent. The 50-goroutine concurrent-send test pins this down. | Multi-instance deploys need a distributed lock (Redis / DB advisory lock). Tracked as **W3** in `SECURITY.md`. |
| **3** | **Synchronous submit, asynchronous confirm.** `POST /send` returns `202 + tx_hash` after broadcast (~1s). A separate `ConfirmationWorker` goroutine polls pending rows and transitions status to `confirmed` / `failed` / `dropped`. | Mirrors how Fireblocks / Coinbase Custody report tx state — submit cheaply, confirm out-of-band. Frees the request handler from blocking on block time. | Frontend has to poll (`GET /transactions/:hash`) or subscribe to SSE for terminal status. Worth it for the latency win. |
| **4** | **Envelope encryption** for keys: per-wallet DEK (`crypto/rand` 32 bytes) wraps the privkey via AES-256-GCM; KEK from env wraps the DEK via AES-256-GCM. Plaintext keys exist only inside one signer call and the buffer is `defer`-wiped. | KMS / HSM swap is one function (`Sealer.Open`) away — production fix is "make `Open` call KMS Decrypt instead of unwrapping locally." Compromised KEK doesn't decrypt anything beyond what's already wrapped. | KEK in env is the obvious open weakness (**W1**). The architecture lets you fix it without touching anything else; we just haven't yet. |
| **5** | **SQLite + sqlx + embedded `embed.FS` migrations** instead of Postgres + a separate migrate step. | Single-binary deploy. Fresh Fly volume self-bootstraps. Tests get an in-memory DB per-test with the real migrations applied — no Docker for unit tests. | Single-writer; multi-region impossible without migrating to Postgres (Tier 3 in `SECURITY.md`). Acceptable for a take-home; not for production custody. |
| **6** | **OpenAPI 3 spec as source of truth** (`api/openapi.yaml`); `oapi-codegen` produces the strict server interface, request/response types, and a typed Go client used by router tests. | One spec defines the contract. Adding an endpoint = edit yaml, `make generate`, implement the new method on `Server`, write a typed-client test. The SPA could codegen its client from the same spec. | A spec edit always pairs with `make generate` — easy to forget locally; `make verify-generated` is the CI guardrail. |

A few smaller decisions worth knowing about:

- **Hand-written ERC-20 ABI helpers** (`service/internal/chain/erc20/erc20.go`) instead of `abigen`. The surface is small (`transfer`, `balanceOf`, `decimals`, `symbol`) and hand-rolled is clearer than 500 lines of generated code — and cheaper to extend (`TransferDataWithMemo` is 8 lines).
- **Hand-written chain mock** instead of `testify/mock`. Tests assert behavior (broadcast Data matches expected calldata) rather than calls (was `SendRawTx` called?). Adding a `ChainClient` method = three manual edits (interface, ethereum impl, mock impl); the discipline is the point.
- **Memo on-chain via raw `tx.Data`.** Two different patterns depending on token type, with a graceful fallback for the ~5% of ERC-20s that reject trailing bytes:

```mermaid
flowchart TD
    Start(["POST /send with memo"]) --> Validate{"memo ≤ 256 B<br/>and valid UTF-8?"}
    Validate -- no --> Reject400(["400 Bad Request"])
    Validate -- yes --> TokenType{"native or<br/>ERC-20?"}

    TokenType -- native --> NativeData["data = UTF-8 memo bytes<br/>gasLim = 21 000 + intrinsicDataGas(data)<br/>(covers EIP-7623 floor)"]
    NativeData --> Broadcast

    TokenType -- ERC-20 --> ERC20Data["data = TransferData(to, amount)<br/>‖ UTF-8 memo bytes"]
    ERC20Data --> Sim{"eth_call simulation<br/>succeeds?"}
    Sim -- yes --> Broadcast["Sign + broadcast<br/>with memo bytes"]
    Sim -- no, reverts --> Fallback["Drop memo bytes<br/>data = TransferData(to, amount)"]
    Fallback --> BroadcastPlain["Sign + broadcast<br/>without memo bytes"]

    Broadcast --> Persist["Persist row:<br/>memo populated<br/>memo_on_chain = true<br/>SPA shows 📎 on-chain"]
    BroadcastPlain --> PersistFallback["Persist row:<br/>memo populated<br/>memo_on_chain = false<br/>SPA shows 📎 saved"]

    classDef ok fill:#d1fae5,stroke:#047857
    classDef warn fill:#fef3c7,stroke:#92400e
    classDef bad fill:#fee2e2,stroke:#b91c1c
    class Persist ok
    class PersistFallback warn
    class Reject400 bad
```

See `.claude/skills/vencura-chain/SKILL.md` for the gas math and EIP cross-references.

### Project layout

The repo is split into **two Go modules** so the API contract can be versioned and consumed independently of the service implementation:

```
api/                          ─── Go module #1: API contract ───
  go.mod                       module github.com/patrickballarano/vencura/api
  openapi.yaml                 source of truth for every HTTP type + route
  api.gen.go                   GENERATED — server stubs, request/response types, typed client
  cfg.yaml                     oapi-codegen config
  gen.go                       //go:generate directive
  tools.go                     pin oapi-codegen as a tool dependency

service/                      ─── Go module #2: app + tests ───
  go.mod                       module github.com/patrickballarano/vencura/service
                               (replace github.com/patrickballarano/vencura/api => ../api)
  cmd/server/main.go           entrypoint, wire-up, graceful shutdown
  internal/                    common internals (only importable within service/...)
    auth/                      bcrypt + JWT
    chain/
      client.go                ChainClient interface
      signer.go                EIP-191 + EIP-1559 signing (plain functions)
      erc20/                   hand-written ABI helpers + memo trailing-bytes
      ethereum/                go-ethereum impl with token-bucket rate limiter
      mock/                    hand-written mock with recorded-calls slices
    config/                    stdlib env loader + minimal dotenv reader
    crypto/                    envelope encryption (DEK per wallet, KEK from env)
    domain/                    entities + sentinel errors (dependency-free)
    http/
      router.go, middleware.go, sse.go, amount.go
      server.go                StrictServerInterface impl (one method per operationId)
    logger/                    slog (JSON in prod, text in dev)
    repository/
      interfaces.go            UserRepo, WalletRepo, TxRepo, FriendshipRepo, NotificationRepo
      sqlite/                  sqlx-backed implementations + migrate.go
      testdb/                  in-memory test helper, migrations per-test
    storage/
      migrations/              NNNN_name.{up,down}.sql + embed.FS
    testharness/               in-process Boot() + AuthedClient() shared by integration tests
    tokens/                    ERC-20 detection cache + Detector interface
      etherscan/               Etherscan V2 API client
  pkg/                         domain bounded contexts — the "app packages"
    feed/                      aggregate self+friends confirmed-tx stream
    friend/                    requests + cohort lookups
    notification/              persisted notifications + SSE fan-out
    tx/                        send (per-wallet nonce mutex), sign, history, internal-transfer, ConfirmationWorker
    user/                      register, login, me
    wallet/                    create, list, balance, token detection
    web/                       vanilla JS + HTML SPA, embedded into the binary
  tests/                       integration tests (//go:build integration)
                               run via `make test-integration`
```

A few non-obvious choices:

- **`service/pkg/*` holds the domain bounded contexts** — feed, friend, notification, tx, user, wallet, plus the embedded SPA at `pkg/web`. They live alongside `service/internal/` (not under it) because each one is a distinct app package with its own public surface, exported for use by the HTTP layer and by the testharness. `service/internal/` stays reserved for shared infrastructure that isn't itself a domain (auth, crypto, repos, chain client, migrations).
- **`migrations` lives at `service/internal/storage/migrations/`** rather than at the module root. Migrations are a storage concern; grouping them under `internal/storage/` makes room for future siblings (object storage, caches, event log) without re-shuffling.
- **`testharness` lives in `service/internal/`**, not at module root, because it's only meant to be consumed by the integration tests inside `service/tests/`. Keeping it `internal` blocks future external misuse.
- **`/api` is a separate module with its own `go.mod`**. The `replace` directive in `service/go.mod` points at the local sibling for development; a downstream consumer (a CLI, a future SDK) would add `github.com/patrickballarano/vencura/api` as a regular dependency once the module is published.

### Send-transaction flow

The most interesting flow in the system: per-wallet lock, signer key wipe, ERC-20 simulation pre-flight, mirror row for the recipient, async confirmation by a background worker.

```mermaid
sequenceDiagram
    actor User
    participant SPA
    participant H as Handler
    participant Tx as tx.Service
    participant L as per-wallet<br/>Mutex
    participant Cr as Sealer
    participant Ch as ChainClient
    participant Re as Repo
    participant W as Confirmation<br/>Worker
    participant S as Sepolia

    User->>SPA: Send 0.001 ETH<br/>memo "drinks 🍹"
    SPA->>H: POST /wallets/:id/send
    H->>Tx: Send(SendInput)

    Note over Tx: Validate memo<br/>≤256 B, valid UTF-8

    Tx->>Re: loadOwned(wallet)
    Tx->>Cr: unsealKey(wallet)
    Cr-->>Tx: priv key<br/>(defer Wipe)

    Note over Tx: Build calldata.<br/>Native: data=[]byte(memo), bump gas<br/>by intrinsicDataGas (EIP-7623).<br/>ERC-20: TransferDataWithMemo(...).

    alt ERC-20 with memo
        Tx->>Ch: Simulate (eth_call)
        Ch->>S: eth_call
        S-->>Ch: ok / revert
        Ch-->>Tx: nil / err
        Note over Tx: On revert: drop memo from<br/>broadcast, persist row with<br/>memo_on_chain=false
    end

    Tx->>L: Lock(walletAddr)
    Tx->>Ch: PendingNonce
    Ch-->>Tx: nonce
    Tx->>Tx: Sign EIP-1559 DynamicFeeTx
    Tx->>Ch: SendRawTx(signed)
    Ch->>S: eth_sendRawTransaction
    S-->>Ch: hash
    Ch-->>Tx: hash
    Tx->>L: Unlock

    Tx->>Re: INSERT tx (pending)<br/>+ mirror row if recipient<br/>is a known wallet
    Tx-->>H: row
    H-->>SPA: 202 {hash, "pending"}

    rect rgb(254, 243, 199)
    Note over W,S: Out-of-band, every 5s
    loop
        W->>Re: ListPending
        W->>Ch: WaitMined(hash)
        Ch->>S: eth_getTransactionReceipt
        S-->>Ch: receipt
        W->>Re: UPDATE status=confirmed<br/>+ block_number, gas_used, fee
        W->>SPA: SSE push (tx_terminal,<br/>tx_received)
    end
    end
```

What this picture makes obvious:

- The lock window is **as short as possible**: nonce → sign → broadcast. The repo write happens *outside* the lock so a slow disk doesn't serialize sends.
- **`WaitMined` is never inside the lock**, so the next send from the same wallet doesn't wait for block confirmation latency (~12s).
- The mirror row makes "Bob received from Alice" appear in Bob's wallet history without a separate code path on the receive side — it's the same `SendInput` deriving both rows.
- The simulation pre-flight is a no-op for native sends (EOAs accept any calldata) and only fires for ERC-20 + memo combinations.

### Current state

What's wired up end-to-end today (✅ = ships in the demo):

| Area | Status |
|---|---|
| Auth (register, login, refresh, JWT + bcrypt) | ✅ |
| Wallet CRUD (create, list, get, primary toggle, sign message) | ✅ |
| Native ETH balance + send | ✅ |
| ERC-20 balance + send with auto-detection (Etherscan V2) | ✅ |
| Internal wallet-to-wallet transfers (with mirror row) | ✅ |
| Send-to-friend by user ID (resolves to friend's primary wallet) | ✅ |
| Friend system (search, request, accept/decline, unfriend) | ✅ |
| Feed (cohort = self + friends, visibility filter, hash dedupe) | ✅ |
| Notifications (persisted, SSE push, bell unread count, in-app navigation) | ✅ |
| Tx history per wallet (cursor paginated) | ✅ |
| ConfirmationWorker (pending → confirmed / failed / dropped) | ✅ |
| On-chain memo for native sends (with EIP-7623 intrinsic gas math) | ✅ |
| On-chain memo for ERC-20 sends (with simulation pre-flight + graceful fallback) | ✅ |
| Vanilla-JS SPA (login, accounts, send, friends, feed, bell) | ✅ |
| Fly.io deployment + persistent volume + secrets | ✅ |

What's planned, prioritized in `SECURITY.md`:

| Tier | Item | Why |
|---|---|---|
| 1 | KMS-backed KEK | Removes the env-KEK weakness (W1) without architectural changes. |
| 1 | Persistent nonce reservation table | Crash-safe nonce tracking (W2). |
| 1 | Distributed lock | Unblocks multi-instance deploys (W3). |
| 2 | WebAuthn confirmation for high-value sends | Closes "compromised JWT spends funds" (W5). |
| 2 | Replacement-by-fee for stuck txs | Closes the "dropped tx" silent failure (W4). |
| 3 | Postgres + WAL streaming | Drops the SQLite single-writer ceiling (W11). |
| 3 | MPC custody (Fireblocks-style) | Removes "RCE = all wallets gone" entirely. |

---

## API

| Method | Path | Body / Query | Returns |
|---|---|---|---|
| POST | `/api/v1/auth/register` | `{ email, password }` | `{ user, access, refresh }` |
| POST | `/api/v1/auth/login` | `{ email, password }` | `{ user, access, refresh }` |
| POST | `/api/v1/auth/refresh` | `{ refresh }` | `{ access }` |
| GET  | `/api/v1/me` | — | `{ user }` |
| GET  | `/api/v1/wallets` | — | `[Wallet]` |
| POST | `/api/v1/wallets` | `{ name }` | `Wallet` (no key returned, ever) |
| GET  | `/api/v1/wallets/:id` | — | `Wallet` |
| GET  | `/api/v1/wallets/:id/balance` | `?token=0x…` (omit for native) | `{ amount, decimals, symbol }` |
| POST | `/api/v1/wallets/:id/sign` | `{ message }` | `{ signature, address }` |
| POST | `/api/v1/wallets/:id/send` | `{ to, amount, token? }` | `202 { tx_hash, status: "pending" }` |
| POST | `/api/v1/wallets/:id/internal-transfer` | `{ to_wallet_id, amount, token? }` | `202 { tx_hash }` |
| GET  | `/api/v1/wallets/:id/transactions` | `?cursor=&limit=` | `{ items, next_cursor }` |
| GET  | `/api/v1/transactions/:hash` | — | `Tx` (current status) |
| GET  | `/healthz` | — | liveness |
| GET  | `/readyz` | — | readiness (DB + chain ping) |

All non-auth routes require `Authorization: Bearer <access>`. Wallet-scoped routes verify ownership in middleware before reaching the handler.

### Client SDK

For Go apps that want to talk to the API, the [`api/client`](api/client/) package wraps the OpenAPI-generated client with ergonomic auth handling, automatic token refresh on 401, sentinel errors that work with `errors.Is`, a polling helper for the sync-submit / async-confirm tx flow, and an SSE consumer for the notification stream.

```go
import vencura "github.com/patrickballarano/vencura/api/client"

cli, _ := vencura.New("https://vencura.example.com/api/v1")
_, _ = cli.Register(ctx, "alice@example.com", "password1234")

w, _ := cli.CreateWallet(ctx, "main")
res, _ := cli.Send(ctx, w.Id, vencura.SendOpts{
    To: "0x000000000000000000000000000000000000beef", Amount: "1000", Memo: "pizza 🍕",
})
tx, _ := cli.WaitForTx(ctx, res.TxHash, vencura.WaitOpts{}) // blocks until confirmed/failed/dropped

events, _ := cli.SubscribeNotifications(ctx, vencura.SubscribeOpts{})
for ev := range events { /* typed payload per ev.Kind */ }
```

Full reference + error handling notes + persisted-session pattern in [`api/client/README.md`](api/client/README.md). The package lives inside the `api` module (`github.com/patrickballarano/vencura/api/client`), so consumers only need one `go get` to pull both the contract and the SDK.

### Transaction lifecycle

See the **Send-transaction flow** sequence diagram above for the full picture. Summary: per-wallet lock spans `PendingNonce → sign → broadcast`, repo write happens after the lock is released, `WaitMined` is handled out-of-band by the `ConfirmationWorker` (5s tick) which transitions status to `confirmed` / `failed` / `dropped`. Frontend polls `GET /transactions/:hash` or subscribes to `tx_terminal` SSE notifications for terminal updates. Mirrors how Fireblocks / Coinbase Custody report tx state via webhooks.

---

## Security

> **Deep dive:** [`SECURITY.md`](SECURITY.md) has the full threat model, the 14-row known-weaknesses table with severity + production fixes, and the 3-tier improvement roadmap. This section is a quick-look summary.

### What's done

- **Envelope encryption for private keys.** Each wallet gets a fresh 32-byte DEK from `crypto/rand`. The private key is encrypted with AES-256-GCM under that DEK; the DEK is encrypted with AES-256-GCM under a master KEK loaded from the `MASTER_KEK_B64` env. Both ciphertexts and nonces are stored on the wallet row. Plaintext keys exist only inside the signer call and the buffer is wiped on `defer`.
- **Bcrypt** for passwords (cost 12 in prod, `MinCost` in tests via injected config).
- **JWT** access tokens (15 min) + rotating refresh tokens (7 days). HMAC-SHA256 with a secret from env.
- **Wallet ownership middleware** scopes every `/wallets/:id/*` request to `caller.user_id == wallet.user_id`. Returns 404 (not 403) on miss to avoid enumeration.
- **Per-wallet `sync.Mutex`** serializes nonce read → sign → broadcast, eliminating double-spend and nonce-reuse races within a single instance.
- **Rate limiter** in front of every Infura call (`golang.org/x/time/rate`, 5 req/s) so the demo doesn't get 429'd and so a hostile caller can't amplify into our RPC budget.
- **No secrets in logs.** Request logger redacts email at INFO; private key material never reaches a log line.
- **CORS** allowlisted to the configured frontend origin.
- **TLS** terminated at Fly.io edge.

### Known weaknesses (called out honestly)

| Weakness | Mitigation in production |
|---|---|
| KEK in env | Replace with KMS / CloudHSM. Real custody (Fireblocks) goes further: MPC, where the key never exists in one place. |
| No nonce reservation table | A crash mid-broadcast can leak a nonce. Production stores reserved nonces with TTL and reaps on restart. |
| Dropped-tx detection by timeout only | No replacement-by-fee bump logic. After N minutes pending → `dropped`. |
| Single-instance lock map | A multi-instance deploy needs distributed locking (Redis / DB advisory locks). |
| No per-user spending caps or 2FA | Add velocity limits + WebAuthn for production. |
| JWT secret not rotated | Add a key-id header + grace-period rotation. |

---

## Testing

| Layer | Where | Approach |
|---|---|---|
| Crypto | `service/internal/crypto/` | Round-trip + tampering tests on envelope encryption (4 tamper variants verified). |
| Auth | `service/internal/auth/` | Real bcrypt (MinCost), real JWT signing, expiry test via injected clock, kind mismatch (access vs refresh) rejected. |
| Repos | `service/internal/repository/sqlite/` | In-memory SQLite with migrations applied per-test, cursor pagination test included. |
| Chain (real) | `service/internal/chain/ethereum/` | `//go:build sepolia` tag — opt-in test that hits Sepolia for `BalanceNative` and `ChainID`. |
| Chain (mock) | `service/internal/chain/mock/` | Hand-written mock implementing the interface (~190 lines, no codegen). |
| Services | `service/{tx,wallet,feed,...}/` | Mock chain + in-memory repo. **50-goroutine concurrent-send test asserts no nonce reuse.** |
| Handlers | `service/internal/http/` | Real router via `httptest.Server` covering 2xx, 400, 401, 404. |
| Integration | `service/tests/` | `//go:build integration` — eight end-to-end flows boot the full app via the `testharness` package. Cover: single-user send/confirm, social send + SSE + private filtering, ERC-20 token detection, internal-transfer mirror rows, ERC-20 memo simulation-revert fallback, wallet-name privacy, cross-user 404 enumeration defense, unauthenticated route rejection. |

```bash
make test                # unit tests across BOTH modules with -race
make test-integration    # eight end-to-end flows in /service/tests, mocked chain
make test-sepolia        # opt-in, hits real Sepolia (read-only)
make lint                # go vet across both modules + golangci-lint if installed
make cover               # coverage report at coverage.html
```

Current coverage: **~70%** of `internal/` statements (all critical paths tested; the 30% uncovered is dominated by `service/internal/chain/ethereum`, which only the `sepolia`-tagged tests reach).

---

## Running locally

```bash
cp .env.example service/.env
# Generate the two required secrets and append:
echo "VENCURA_CRYPTO__MASTER_KEK_B64=$(openssl rand -base64 32)" >> service/.env
echo "VENCURA_AUTH__JWT_SECRET=$(openssl rand -base64 48)"      >> service/.env
# VENCURA_CHAIN__INFURA_RPC_URL is preset to a Sepolia endpoint in .env.example.

make run                 # boots server on :8080
open http://localhost:8080/
```

The first request applies migrations into `service/vencura.db` (Go's CWD when `make run` cd's into `service/`). Fund your test wallet via any Sepolia faucet (e.g. https://sepoliafaucet.com/).

### Configuration model

Config loads in three layers, each overriding the previous:

```
DefaultConfig() in code  →  service/config.yaml  →  .env / os.Environ
```

- `service/internal/config/config.go` — struct + `DefaultConfig()` + `Load()`. Layered loading is via [koanf](https://github.com/knadh/koanf).
- `service/config.yaml` — committed runtime tuning that's not secret. First line carries an inline `$schema: ./config-schema.json` reference so editors with YAML LSP support (VSCode YAML extension, JetBrains) auto-complete every key + flag typos.
- `service/.env` (or any orchestrator-set env) — VENCURA_-prefixed only. Anything else is ignored. Convention: `VENCURA_<SECTION>__<FIELD>` where `__` (double underscore) maps to a `.` (struct nesting). Examples:

| Env var | Maps to | Required? |
|---|---|---|
| `VENCURA_CHAIN__INFURA_RPC_URL` | `Chain.InfuraRPCURL` | **yes** |
| `VENCURA_CRYPTO__MASTER_KEK_B64` | `Crypto.MasterKEKB64` (base64 32 bytes) | **yes** |
| `VENCURA_AUTH__JWT_SECRET` | `Auth.JWTSecret` (≥32 chars) | **yes** |
| `VENCURA_ETHERSCAN__API_KEY` | `Etherscan.APIKey` | optional (token detection) |
| `VENCURA_SERVER__LISTEN_ADDR` | `Server.ListenAddr` | optional, default `:8080` |
| `VENCURA_LOG__LEVEL` | `Log.Level` | optional, default `info` |
| `VENCURA_DATABASE__URL` | `Database.URL` | optional, default SQLite |
| `VENCURA_AUTH__{ACCESS_TTL,REFRESH_TTL,BCRYPT_COST}` | `Auth.*` | optional |
| `VENCURA_CHAIN__RATE_LIMIT_RPS` | `Chain.RateLimitRPS` | optional, default 5 |
| `VENCURA_TX__{DROP_AFTER,CONFIRM_EVERY}` | `Tx.*` | optional |
| `VENCURA_ETHERSCAN__{BASE_URL,CHAIN_ID,RPS}` | `Etherscan.*` | optional |
| `VENCURA_TOKENS__CACHE_TTL` | `Tokens.CacheTTL` | optional |
| `VENCURA_SERVER__CORS_ORIGINS` | `Server.CORSOrigins` (CSV) | optional |

The full struct is in `service/internal/config/config.go`. The JSON schema is generated from it via `make generate`; commit the regenerated `service/config-schema.json` so fresh clones get IDE autocomplete.

---

## Deploying to Fly.io

> **Step-by-step guide:** [`fly.md`](fly.md) covers prerequisites, app/volume creation, secret management, common failures, and the auto-stop trade-offs. This section is the TL;DR.

```bash
fly launch --no-deploy            # generates fly.toml on first run
fly volumes create vencura_data --size 1
fly secrets set MASTER_KEK_B64=… JWT_SECRET=… INFURA_RPC_URL=…
fly deploy
```

The Dockerfile is multi-stage: `golang:1.25-bookworm` builder with `CGO_ENABLED=1` (go-ethereum's `secp256k1` requires CGO), `debian:bookworm-slim` runtime with `ca-certificates`. **Do not switch to Alpine** — musl + ethereum libs is a known multi-hour rabbit hole.

The persistent volume mounts at `/data`; SQLite lives there. Migrations are embedded into the binary and applied on startup, so a fresh volume self-bootstraps.

---

## What I'd do with another week

The short list (full prioritized plan with effort estimates and threat-model linkage in [`SECURITY.md`](SECURITY.md)):

- **KMS-backed KEK.** Replace `MASTER_KEK_B64` with `kms:Decrypt` on the wrap operation. Blast radius drops from "anyone with prod env" to "anyone with the KMS key policy." (~2 days; SECURITY.md Tier 1.)
- **Persistent nonce reservation table.** TTL + crash-recovery reaper so a mid-broadcast crash doesn't leak a nonce. Pairs with the next item. (~3 days; Tier 1.)
- **Distributed lock.** DB advisory lock or Redis `SET NX EX` so the per-wallet mutex survives multi-instance deploys. (~3 days; Tier 1.)
- **Replacement-by-fee for stuck txs.** Bump tip ≥10%, resign with the same nonce, surface "bumped 2×" in the UI. (~1 week; Tier 2.)
- **WebAuthn for high-value sends.** Inline passkey assertion above a configurable threshold. Pairs naturally with passkey login replacing bcrypt. (~2 weeks; Tier 2.)
- **Webhook delivery.** Per-account HMAC-signed POSTs for tx state changes — mirrors Fireblocks' downstream-integration surface. (~1 week; Tier 3.)

---

## Layout pointers

### Docs

- `README.md` — this file (overview, design tradeoffs, API table).
- `fly.md` — step-by-step Fly.io deployment guide.
- `SECURITY.md` — current security posture, threat model, known weaknesses, prioritized future work.

### Architectural anchors

- `api/openapi.yaml` — the API contract; source of truth for every type and route
- `service/internal/chain/client.go` — the `ChainClient` interface
- `service/internal/chain/signer.go` — signing logic, key wipe
- `service/internal/crypto/envelope.go` — DEK/KEK envelope encryption
- `service/pkg/tx/service.go` — per-wallet nonce mutex + send orchestration
- `service/pkg/tx/worker.go` — confirmation worker
- `service/internal/testharness/harness.go` — in-process app boot for integration tests

### Claude Code skills

Auto-loaded by Claude Code when you're working in this repo. Each is a focused workflow brief:

| Skill | Triggers when… |
|---|---|
| `.claude/skills/vencura-layout/SKILL.md` | You ask "where does X go" or which package owns something. |
| `.claude/skills/vencura-dev/SKILL.md` | You're running, testing, generating, or asking about make targets. |
| `.claude/skills/vencura-review/SKILL.md` | You ask Claude to review a diff/PR against the architecture invariants. |
| `.claude/skills/vencura-chain/SKILL.md` | The work touches gas, nonces, ERC-20 calldata, on-chain memos, or anything Sepolia/Infura. |
| `.claude/skills/vencura-build/SKILL.md` | You're scaffolding the project from scratch (the original take-home build). |

The original approved plan that drove the initial build lives at `.claude/plans/hi-i-want-to-fluttering-wolf.md`.
