---
name: vencura-dev
description: VenCura day-to-day developer loop — make targets, code generation, running locally, testing, adding migrations/endpoints/chain methods. Triggers when the user asks "how do I run/test/generate", references `make generate` or `make test`, edits the OpenAPI spec, adds a migration, or asks about the local-dev workflow. Loads the commands and the right order to run them in.
---

# VenCura — dev loop

The minimum a contributor needs to keep `make test` green and avoid the boring footguns.

## First-time bootstrap

```bash
cp .env.example service/.env
echo "VENCURA_CRYPTO__MASTER_KEK_B64=$(openssl rand -base64 32)" >> service/.env
echo "VENCURA_AUTH__JWT_SECRET=$(openssl rand -base64 48)"      >> service/.env
# .env.example already has a working Sepolia VENCURA_CHAIN__INFURA_RPC_URL for local testing.
# Non-secret tunables (log level, listen addr, …) live in service/config.yaml — committed.
make run     # boots on :8080; applies migrations into ./service/vencura.db on first request
```

If you want token detection, also set `VENCURA_ETHERSCAN__API_KEY` (free signup). Without it, the server boots fine but `/wallets/:id/tokens` returns an empty list.

## Make targets

| Target | What it does |
|---|---|
| `make build` | Compile to `service/bin/vencura`. |
| `make run` | `cd service && go run ./cmd/server`. |
| `make test` | Unit tests across **both** modules with `-race -count=1`. **Always pass `-race` — the per-wallet mutex is the whole point of the tx layer.** |
| `make test-integration` | Adds `-tags=integration`. Runs the eight end-to-end flows in `service/tests/`. |
| `make test-sepolia` | Adds `-tags=sepolia`. Hits real Sepolia (read-only) for `service/internal/chain/ethereum`. Needs `SEPOLIA_TEST_ADDRESS` set. |
| `make lint` | `go vet` across both modules + `golangci-lint` if installed. |
| `make fmt` | `go fmt` across both modules. |
| `make generate` | Regenerates everything generated: `api/api.gen.go` from `api/openapi.yaml`, plus `service/config-schema.json` from `service/internal/config/config.go`. Run after editing the OpenAPI spec OR the `Config` struct. |
| `make tidy` | `go mod tidy` across both modules. Run when you add/remove a dep. |
| `make verify-generated` | CI guardrail: regen + fail if the working tree changed. (Requires a git repo.) |
| `make cover` | Coverage HTML at `service/coverage.html`. Target ≥85% on `service/...`. |
| `make clean` | Wipes build artifacts + local DBs. |

## Editing the OpenAPI spec

The spec at `api/openapi.yaml` is the source of truth for every HTTP type and route. After ANY edit:

```bash
make generate
go build ./...    # confirms the regen didn't break callers
```

`api/api.gen.go` is generated. **Never hand-edit it** — the next `make generate` will silently overwrite your changes.

What lives in the spec vs the server:

- `openapi.yaml` defines paths, request/response schemas, status codes.
- `service/internal/http/server.go` implements `api.StrictServerInterface` — one method per `operationId`.
- `service/internal/http/sse.go` is the only hand-written endpoint (text/event-stream is awkward to express in OpenAPI; we stub it as a path comment).

## Adding a migration

```bash
# Name the next number sequentially; both files must exist.
touch service/internal/storage/migrations/0005_<short_name>.up.sql
touch service/internal/storage/migrations/0005_<short_name>.down.sql
```

- Up migration runs on every server boot via `embed.FS`. SQLite is the only target — keep dialect-portable if possible but no need to be pedantic.
- Down migration is for local development only. Production never rolls schemas backwards.
- For ALTER TABLE that SQLite can't do in place (column constraints, dropping UNIQUE), rebuild the table with a `_new` swap (see `0003_mirror_txs.up.sql` for the template).
- After writing the migration, run `make test` — `service/internal/repository/testdb/testdb.go` applies all migrations per-test, so a broken migration fails the whole repo suite.

## Adding an HTTP endpoint (full path)

1. `api/openapi.yaml` — add the path + schemas. Reuse existing schemas where possible.
2. `make generate` — regenerates request/response types and the strict server interface.
3. `service/internal/http/server.go` — implement the new method on `Server`. Map sentinels with the `errors.Is` switch pattern already used elsewhere in the file (400 → `ErrInvalid`, 404 → `ErrNotFound`, 422 → `ErrChainRejected`, etc.).
4. `service/internal/http/router_test.go` — typed-client test asserting 2xx and the most likely 4xx.
5. `service/tests/<flow>_test.go` — only if the endpoint changes a multi-step user flow. New file uses the shared `testharness` package.
6. **If the endpoint is user-facing**, add an ergonomic method on `api/client.Client` (see existing wallets/transactions/friends files for the pattern: validate session, call `c.raw.<Op>WithResponse`, map status to sentinel via `errFromStatus`, return clean Go types). Add a godoc-discoverable `Example_<topic>` test in `api/client/example_test.go` so it appears under `go doc`.

## Adding a chain RPC method

1. `service/internal/chain/client.go` — extend the `ChainClient` interface.
2. `service/internal/chain/ethereum/client.go` — real impl. Wrap in `c.wait(ctx)` for rate limiting.
3. `service/internal/chain/mock/mock.go` — mock impl with a recorded-calls slice (e.g. `SimulateCalls []SimulateCall`) and an error-override field (`SimulateErr error`).

If the RPC is supposed to fail predictably under certain conditions, surface that as a typed error in `service/internal/domain/domain.go` and map it in the HTTP layer.

## Test flags worth knowing

- `-race` is non-negotiable for the tx package (the per-wallet mutex is what's being tested).
- `-count=1` defeats Go's test cache. Always use it; flaky-by-cache is a real failure mode.
- `-tags=integration` enables build-tagged integration files. Don't rename the tag.
- `-tags=sepolia` hits real Sepolia. Read-only by design; never write.

## Sharp edges (real time-savers)

1. **CGO is required.** go-ethereum's `secp256k1` needs it. The Dockerfile uses Debian; **don't switch to Alpine** — musl + ethereum libs is a multi-hour rabbit hole.
2. **`modernc.org/sqlite`** (pure Go) is the SQLite driver. Don't swap to `mattn/go-sqlite3` — that adds a second CGO dimension to the data layer.
3. **No `abigen`.** ERC-20 ABI is hand-written in `service/internal/chain/erc20/erc20.go`. The surface is small enough that codegen would be 500+ lines for no win.
4. **Don't cache nonces across requests.** The tx service calls `PendingNonce` inside the per-wallet lock; that's the source of truth for our scope.
5. **Don't hold the per-wallet lock across `WaitMined`.** The lock spans `PendingNonce → sign → SendRawTx` only. The ConfirmationWorker handles WaitMined separately.
6. **Memo + intrinsic gas.** Native sends with memo MUST bump `gasLim` by `intrinsicDataGas(data)` to cover EIP-2028 + EIP-7623 calldata costs. See `vencura-chain` skill for the full table.
7. **Empty `make verify-generated`** errors out when you're not in a git repo. Not a regression; just ignore.

## Manual smoke test (local)

After `make run`:

1. Open http://localhost:8080
2. Register Alice + Bob in two browsers.
3. Friend up: Alice searches Bob's email, sends request; Bob accepts.
4. Fund Alice's wallet via https://sepoliafaucet.com/
5. Send 0.001 ETH from Alice → Bob with memo "pizza 🍕".
6. Wait ~15s, check the row goes from `pending` → `confirmed`.
7. Click the ↗ on Bob's wallet history row → Etherscan should render the memo under "Input Data → View as UTF-8".

## Verification before declaring a change done

```bash
go vet ./...
go test -race -count=1 ./...
go test -race -count=1 -tags=integration ./...
```

If any of these fail, fix root cause — don't `t.Skip` the test or comment out the assertion. The integration suite is fast (~5s); there's no excuse for skipping it.
