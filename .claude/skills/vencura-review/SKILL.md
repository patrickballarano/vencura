---
name: vencura-review
description: Review a VenCura code change against the architecture invariants the project enforces. Triggers when the user asks to review their changes, review a diff, or review a PR for VenCura. Loads the rules-to-check, the high-risk files, and the failure modes most likely to slip through, so the review surfaces real issues instead of restating the diff.
---

# VenCura — code review

The architecture has explicit rules. A review's job is to catch the rule violations and the risk-weighted failure modes — not to summarize what changed (the diff already does that).

## Process

1. Read `git diff` for the changes under review.
2. For each touched file, check the rules in **Section A** below.
3. For features that span multiple files, check the workflows in **Section B**.
4. Sanity-check the test changes in **Section C**.
5. Report:
   - **Must-fix**: rule violations, security issues, broken invariants.
   - **Should-fix**: missing tests, unclear naming, dead code.
   - **Nudge**: style consistency, doc updates.
   - Skip flagging anything that's already correct — silence is approval.

Keep the review terse. Cite file:line for everything.

## Section A — file/package-level rules

### `service/internal/http/handlers/*` and `service/internal/http/server.go`

- ❌ Direct DB call (any `repository.*` import).
- ❌ Direct chain call (any `chain.ChainClient` method invocation outside `ResolveAmount` and the readiness probe).
- ❌ Business logic (visibility defaults, ownership checks, gas math). Push to a service.
- ✅ Validate request shape, call a service, map domain sentinels via `errors.Is` to typed responses.
- ✅ Wallet-ownership middleware returns **404, not 403**, on miss (avoids enumeration).

### `service/pkg/tx/service.go`

- ❌ Holding the per-wallet lock across `WaitMined` (would serialize all sends behind block confirmation).
- ❌ Caching nonces across requests. `PendingNonce` is authoritative.
- ❌ Building a tx without including the per-wallet `lockFor` mutex around `PendingNonce → sign → SendRawTx`.
- ❌ A native send with calldata (memo) that doesn't bump `gasLim` by `intrinsicDataGas(data)`. EIP-7623 floor is enforced; 21_000 alone gets rejected.
- ❌ ERC-20 send with memo that doesn't pre-flight via `chain.Simulate` and gracefully fall back on revert.
- ✅ `defer vencrypto.Wipe(priv)` immediately after `unsealKey`.
- ✅ Mirror row gets the same Memo + MemoOnChain as the sender row.

### `service/internal/chain/*`

- ❌ Any method on `ChainClient` that takes a `*ecdsa.PrivateKey` or accepts a wallet ID. The interface is pure RPC I/O.
- ❌ Real ethereum impl missing `c.wait(ctx)` (the rate limiter) — every RPC must go through it.
- ❌ Mock missing recorded-calls slice or error-override field for the new method (tests can't assert otherwise).
- ❌ ABI helpers via abigen. ERC-20 stays hand-rolled in `chain/erc20/erc20.go`.

### `service/internal/crypto/envelope.go`

- ❌ Plaintext key kept past the signer call (must be wiped via `defer Wipe(...)`).
- ❌ KEK reused as DEK. Each wallet gets a fresh DEK from `crypto/rand`.
- ❌ Nonce reuse. Each encryption draws a fresh nonce.

### `service/internal/repository/sqlite/*`

- ❌ Returning a raw `sql.ErrNoRows` (must map to `domain.ErrNotFound`).
- ❌ Swallowing constraint errors (must map UNIQUE violations to `domain.ErrConflict`).
- ❌ SELECT that drops columns added in a later migration. After a schema change, every SELECT in the package needs the new column.
- ✅ INSERT statements use `?` placeholders; no string interpolation.

### `api/openapi.yaml` and `api/api.gen.go`

- ❌ Direct edit to `api.gen.go`. It's generated. Edit `openapi.yaml` and run `make generate`.
- ❌ Optional response field that the server forgets to populate (causes inconsistent API surface).
- ✅ New required field added to a response schema also added to its mapping in `apiTx` / `apiFeedItem` / etc. helpers.

### `service/internal/auth/*`

- ❌ Hardcoded bcrypt cost (must come from injected config so tests can use `MinCost`).
- ❌ JWT verification that doesn't check the `kind` claim (access vs refresh token mix-up).

### `service/internal/storage/migrations/*`

- ❌ Missing `.down.sql` (even if it's a comment-only stub for irreversible changes).
- ❌ Schema change without a corresponding update to every SELECT/INSERT in the affected repo.
- ✅ Sequential numbering, no gaps.

## Section B — cross-file workflows

### "New endpoint" diff

Should touch all five:
1. `api/openapi.yaml` (path + schema)
2. `api/api.gen.go` (regenerated, not hand-edited)
3. `service/internal/http/server.go` (implementation)
4. `service/internal/http/router_test.go` (typed-client test)
5. (optional) `service/tests/<flow>_test.go` — only when the change affects a multi-step user flow worth covering end-to-end.

If only 1-3 are present, ask why the router test is missing.

### "New domain entity" diff

Should touch:
1. `service/internal/domain/domain.go`
2. `service/internal/storage/migrations/NNNN_*.up.sql` + `.down.sql`
3. `service/internal/repository/interfaces.go`
4. `service/internal/repository/sqlite/<entity>.go`
5. `service/internal/repository/sqlite/sqlite_test.go`

### "New chain method" diff

Should touch:
1. `service/internal/chain/client.go` (interface)
2. `service/internal/chain/ethereum/client.go` (impl + rate-limit wrap)
3. `service/internal/chain/mock/mock.go` (impl + recorded calls + error override)

If the mock change is missing, **call it out** — it forces tests to either ignore the new behavior or work around the missing surface.

## Section C — test review

- ❌ Test file without `t.Helper()` on test helpers (causes wrong line numbers in failure output).
- ❌ Test that doesn't pass `-race`. The tx package especially needs it.
- ❌ Test that creates real bcrypt hashes at production cost (slow). Inject `MinCost`.
- ❌ Time-dependent test that uses `time.Now()` directly. Use the injected clock (e.g. `s.now` on services).
- ❌ Mock chain test that doesn't seed the receipt the worker will look up (worker test will hang until timeout).
- ✅ A regression test for any "intrinsic gas too low" / "nonce too low" / "execution reverted" fix — these recur otherwise.

## Things that look like bugs but aren't

- `apiTx` and `apiFeedItem` map *some* fields conditionally (`if t.TokenAddress != nil`). That's how the OpenAPI optional fields surface as nullable JSON. Don't ask why it isn't a single struct copy.
- `404 not 403` on wallet-ownership miss is intentional. Enumeration defense.
- `0003_mirror_txs.down.sql` is a comment-only stub. SQLite can't easily restore a column-level `UNIQUE` once dropped — calling that out in a comment is the right move, not a regression.
- `api/tools.go` is a tool dependency stub for `oapi-codegen`. Looks empty because it is.

## Where to look first when something's "just not working"

| Symptom | First place to look |
|---|---|
| `intrinsic gas too low` | `service/pkg/tx/service.go` `intrinsicDataGas` + the gas-limit construction in `Send`. |
| `nonce too low` | Per-wallet lock scope in `service/pkg/tx/service.go`. Lock must span `PendingNonce → SendRawTx`. |
| `execution reverted` on ERC-20 send | The `Simulate` pre-flight should have caught it. Check the fallback path persisted the row with `MemoOnChain=false`. |
| 401 on every request after deploy | `VENCURA_AUTH__JWT_SECRET` was rotated. Issued tokens are now invalid; users need to re-login. |
| `/readyz` 503 | Chain RPC unreachable. `VENCURA_CHAIN__INFURA_RPC_URL` likely wrong or rate-limited. |
| Empty `/wallets/:id/tokens` | `VENCURA_ETHERSCAN__API_KEY` not set or rate-limited. Server logs print a warn at boot when the key is missing. |
