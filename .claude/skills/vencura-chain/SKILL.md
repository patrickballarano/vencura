---
name: vencura-chain
description: Hard-won knowledge about the chain primitives VenCura depends on — EIP-1559 gas, EIP-2028/EIP-7623 calldata pricing, ERC-20 calldata layout, on-chain memo encoding, per-wallet nonce serialization, the confirmation worker, and Sepolia/Infura specifics. Triggers on questions about gas, nonce, intrinsic-gas errors, EIP-7623, ERC-20 calldata, on-chain memos, the confirmation worker, dropped txs, or anything Sepolia/Infura-flavored. Loads the rules so chain-touching code lands correct on the first try.
---

# VenCura — chain primitives

Everything below has been hit in practice in this codebase. If a chain-related change feels surprising, the answer is probably in this file.

## Gas pricing (the part that bites)

**Sepolia and mainnet are both on the Prague hardfork (since May 2025).** That means **EIP-7623 (calldata floor)** is enforced on top of EIP-2028 (Istanbul calldata standard). Required intrinsic gas is `max(standard, floor)`:

| Schedule | Per non-zero byte | Per zero byte | Notes |
|---|---|---|---|
| EIP-2028 (standard) | 16 | 4 | Istanbul, 2019. |
| **EIP-7623 (floor)** | **40** | **10** | Prague, 2025. 10 gas per "token", non-zero byte = 4 tokens, zero byte = 1 token. |

The floor is **strictly larger whenever data is non-empty**, so on Sepolia today, every byte of calldata effectively costs 40 (non-zero) or 10 (zero) gas at minimum. Required intrinsic gas for a memo-bearing native send:

```
gas_required = 21_000 + max(standard_data_cost, floor_data_cost)
             = 21_000 + floor_data_cost          // since floor > standard always when data > 0
             = 21_000 + 10 * tokens
             = 21_000 + 10 * (zero_bytes + 4 * non_zero_bytes)
```

For "drinks 🍹" (7 ASCII + 4-byte UTF-8 emoji = 11 non-zero bytes):
- Standard: 21_000 + 11 × 16 = 21_176
- Floor:    21_000 + 11 × 40 = **21_440** ← chain enforces this

**The gas-limit math lives in `service/pkg/tx/service.go`** as `intrinsicDataGas(data)`. It computes both schedules and returns the larger. If you add a code path that builds a native tx with calldata and forgets to bump `gasLim` by this helper, the chain rejects pre-mempool with `intrinsic gas too low`.

ERC-20 sends use `gasLimitERC20 = 100_000`, which absorbs trailing memo bytes (≤256 bytes ≈ 11k extra gas worst case) without a manual bump. Don't reduce that limit.

## EIP-1559 fee construction

`chain.GasParams` returns `{TipCap, FeeCap}` where:

```
FeeCap = BaseFee * 2 + TipCap
```

That gives ~6 blocks of headroom against rising base fee. We pull `SuggestGasTipCap` + the head block's `BaseFee` from RPC. Don't downgrade to legacy `LegacyTx` — Sepolia is post-merge.

## Per-wallet nonce serialization

The tx service holds a `sync.Map[address]*sync.Mutex`. The lock spans:

```
PendingNonce → build tx → sign → SendRawTx
```

It's released **before** `WaitMined`. A separate `ConfirmationWorker` polls pending rows. If you put `WaitMined` inside the lock you serialize every send from a wallet behind block confirmation latency (~12s per send) — game over for any user with two pending txs.

The 50-goroutine concurrent-send test in `service/pkg/tx/service_test.go` is the regression guard. Don't comment it out.

## ConfirmationWorker

Lives in `service/pkg/tx/worker.go`. Ticks every 5s (configurable via `TX_CONFIRM_INTERVAL`). For each `pending` row:

1. Calls `chain.WaitMined(hash)`.
2. On success: updates status to `confirmed` + records `block_number`, `gas_used`, `fee_wei`, `confirmed_at`. Fires a `tx_terminal` notification (and a `tx_received` notification if the tx is a mirror row).
3. On revert: marks `failed`.
4. After `TX_DROP_AFTER` (default 15m): marks `dropped`.

There's no replacement-by-fee. A dropped tx stays dropped — the user resubmits. Listed as a known limitation in `SECURITY.md`.

## ERC-20 calldata layout

Standard transfer: `selector(4) + address(32, left-padded) + amount(32, big-endian)` = 68 bytes total.

```
0xa9059cbb ‖ 000000000000000000000000<20-byte address> ‖ <32-byte amount>
```

Helper: `erc20.TransferData(to, amount)`. Selector `0xa9059cbb` = `keccak256("transfer(address,uint256)")[:4]`.

## On-chain memo encoding

Two different patterns; both are visible on Etherscan via "Input Data → View as UTF-8":

### Native ETH transfer

```go
data = []byte(memo)
gasLim = 21_000 + intrinsicDataGas(data)   // EIP-7623 floor
```

No simulation needed. EOAs accept any calldata.

### ERC-20 transfer

```go
data = TransferDataWithMemo(to, amount, memoBytes)   // 68-byte transfer + trailing memo
```

The EVM ABI decoder reads the declared params (`address, uint256`) and ignores trailing bytes. OpenZeppelin-derived ERC-20s (≥95% of tokens in the wild) don't check `msg.data.length` and silently accept the extra bytes.

**A small minority of tokens (notably some "strict" or anti-spoof contracts) revert on trailing bytes.** We pre-flight via `chain.Simulate(...)` (which is `eth_call` from the wallet against the token with the full calldata). On revert:

1. Drop the memo bytes from broadcast (`data = TransferData(to, amount)`).
2. Persist the row with `Memo` populated, `MemoOnChain = false`.
3. SPA renders a `📎 saved` (amber) badge instead of `📎 on-chain` (green).
4. **No error returned to the caller** — the user gets the same UX with off-chain-only memo.

This logic is in the ERC-20 branch of `service/pkg/tx/service.go`. Tested in `TestSend_ERC20WithMemo_SimulationReverts`.

## Memo length cap

256 UTF-8 bytes, validated at:

1. SPA: `pickMemo` in `web/static/app.js` uses `TextEncoder` to measure bytes and rejects oversized client-side.
2. HTTP: `validateMemo` in `service/internal/http/server.go` returns 400 on oversize.
3. Service: `tx.MaxMemoBytes` constant; `Send` re-validates as defense-in-depth and adds UTF-8 validity check (`utf8.Valid`).

Don't lift the cap without thinking about Etherscan's input-data UTF-8 view truncation (~1KB) and the per-byte gas cost.

## Rate limiting Infura

Every `ethclient` call goes through `c.wait(ctx)` — a `golang.org/x/time/rate.Limiter` defaulted to 5 rps via `RATE_LIMIT_RPS`. If you add a new method to the ethereum impl and forget the wait, Infura will 429 you mid-demo and silent failures cascade into "tx never confirms" mysteries.

The mock chain doesn't rate-limit (tests should be fast).

## ChainID caching

`tx.Service.getChainID(ctx)` caches the result after the first lookup behind a mutex. Sepolia is `11155111`. Don't hardcode — the mock can override via `ChainIDV` for chain-fork testing.

## Sepolia operational notes

- **Faucet:** https://sepoliafaucet.com (per-day cap, may need multiple requests).
- **Explorer:** https://sepolia.etherscan.io
- **Block time:** ~12s. Don't poll for confirmations more aggressively than the worker's 5s tick — you'll just hammer Infura.
- **Receipt availability:** ~1-2 blocks after inclusion. If `WaitMined` returns within milliseconds, you're hitting cache; expect ~15-25s for a fresh broadcast.
- **Pending tx visibility:** Etherscan shows pending txs in the address page within ~5s of broadcast. If yours doesn't appear, check that `SendRawTx` actually returned a non-zero hash.

## When you see these errors

| Error | Root cause |
|---|---|
| `intrinsic gas too low` | Native send with calldata not bumping `gasLim` per `intrinsicDataGas`. (Or someone reduced `gasLimitERC20` below ~85k.) |
| `nonce too low` | Two concurrent sends hit the same nonce. Per-wallet lock scope is broken. |
| `replacement transaction underpriced` | A bumped-fee resubmit with the same nonce but FeeCap not >+10% the previous. We don't do RBF; this only appears if you hand-test it. |
| `execution reverted` (ERC-20) | The token contract didn't accept the call. Most common: trying to send more than the wallet's token balance. The `Simulate` pre-flight catches this for memo-bearing sends. |
| `nonce too high` | Wallet was reset (e.g. local re-deploy) but the tx history wasn't. Drop the local DB or use a fresh wallet. |
