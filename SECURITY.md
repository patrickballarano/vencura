# Security — VenCura

A custodial wallet inherently shoulders the risk of "we hold the user's keys." This document is honest about what the take-home implementation defends against, what it doesn't, and what I'd build with more time + budget to close those gaps. Read alongside the **Security** section in `README.md` (high-level) and the architecture in `.claude/skills/vencura-layout/SKILL.md`.

If you're filing a security issue, see **Reporting** at the bottom.

---

## Threat model

Who we're defending against (in priority order):

1. **A malicious user of the API** trying to spend funds from another user's wallet, escalate privileges, exfiltrate keys, or bypass auth.
2. **A network attacker** who can intercept HTTP requests if TLS were missing or misconfigured.
3. **An attacker with read-only DB access** (leaked SQLite file, backup snapshot, or volume snapshot).
4. **An attacker who steals the production env** (e.g. leaked dotenv, CI secret dump, exposed `fly secrets list` output).
5. **A compromised dependency** in the Go module graph or container base image.

**Out of scope** for the take-home:

- An attacker with full RCE on the running machine. (Defense at that level requires HSM/KMS-backed signing, addressed in **Future improvements**.)
- A compromised Infura account. (We trust the RPC provider for liveness; we don't trust them with funds — every send is signed locally.)
- A user who legitimately signs a malicious payload from a phishing site. (Out of scope without WebAuthn or transaction-confirmation UX, addressed below.)

---

## Current security posture

### Authentication & sessions

- **Bcrypt** for password hashing. Cost is injected via config (production = 12, tests = `MinCost`). Live in `service/internal/auth/password.go`.
- **JWT** access tokens (15-min default TTL) + rotating **refresh tokens** (7-day default). HMAC-SHA256 keyed off `VENCURA_AUTH__JWT_SECRET` (≥32 chars, validated at startup). Live in `service/internal/auth/jwt.go`.
- **`kind` claim distinguishes access vs refresh tokens.** A refresh token can't be used to call `/me`; an access token can't be used to refresh. Mismatch → `domain.ErrUnauthorized`.
- **Auth middleware** parses + verifies the bearer token on every non-public route. Public routes (`/auth/*`, `/healthz`, `/readyz`) opt out via OpenAPI `security: []`.

### Wallet ownership

- **Per-route ownership middleware** scopes every `/wallets/:id/*` request to `caller.user_id == wallet.user_id`. Returns **404, not 403**, on miss to avoid existence enumeration.
- **Same pattern** applied at the service layer (`loadOwned` in `tx.Service`) so a missed middleware bug doesn't bypass the check.

### Key management (envelope encryption)

The most security-load-bearing part of the codebase. Lives in `service/internal/crypto/envelope.go`.

- **Per-wallet DEK.** Each wallet generates a fresh 32-byte data-encryption key from `crypto/rand` at creation time. The wallet's private key is encrypted with **AES-256-GCM** under that DEK, with a fresh 12-byte nonce.
- **KEK-wrapped DEKs.** The DEK itself is encrypted with AES-256-GCM under the master KEK loaded from `VENCURA_CRYPTO__MASTER_KEK_B64` (base64 32 bytes, validated at boot). Both ciphertexts (key + DEK) and both nonces are stored on the wallet row.
- **Plaintext key lifetime is bounded to one signer call.** `Sealer.Open` returns the bytes; the calling site wraps the use in `defer vencrypto.Wipe(priv)` which zeroes the slice. Plaintext never reaches a log line, an HTTP response, or a chain interface call — `chain.ChainClient` is pure I/O and signing is plain functions in `service/internal/chain/signer.go` that take the raw `*ecdsa.PrivateKey`.
- **No private-key-returning endpoint exists.** Even on wallet creation, the response only contains the address.
- **Tampering tests** (4 variants) cover ciphertext mutation, DEK swap, nonce reuse detection, and KEK rotation rejection. Live in `service/internal/crypto/envelope_test.go`.

### Transaction safety

- **Per-wallet nonce serialization.** A `sync.Map[address]*sync.Mutex` in `tx.Service` serializes `PendingNonce → build → sign → SendRawTx`. A 50-goroutine concurrent-send test asserts no nonce reuse under contention.
- **Lock released before `WaitMined`** so confirmation latency doesn't serialize all sends from a wallet. The `ConfirmationWorker` handles status transitions out-of-band.
- **EIP-1559 only.** `DynamicFeeTx` with `GasFeeCap = BaseFee*2 + TipCap` for ~6 blocks of base-fee headroom. No legacy `LegacyTx` paths.
- **Intrinsic gas covers EIP-7623.** Native sends with calldata (memo) bump `gasLim` by `intrinsicDataGas(data)` which computes `max(EIP-2028 standard, EIP-7623 floor)`. Without this the chain rejects pre-mempool. Regression-tested.
- **ERC-20 memo pre-flight.** Trailing memo bytes after the standard transfer calldata are rejected by some non-conformant tokens. We pre-flight via `eth_call` (`chain.Simulate`) and gracefully fall back to plain `transfer` calldata + off-chain-only memo persistence on revert. The user pays no gas for the failed simulation.

### API surface

- **CORS** allowlist via `CORS_ORIGINS` (comma-separated). Empty = same-origin only, which matches the bundled SPA.
- **Body validation** via oapi-codegen typed request structs. Path params validated server-side. Memo bytes capped at 256 at the HTTP boundary (`validateMemo`) and again at the service boundary (defense-in-depth).
- **Rate limit** via `golang.org/x/time/rate` on every Infura RPC call (5 rps default, configurable). A hostile caller can't amplify into the RPC budget.
- **No stack traces in error responses.** Domain sentinels map to terse JSON: `{"error": "<short message>"}`.

### Network & transport

- **TLS terminated at Fly.io edge.** `force_https = true` in `fly.toml` redirects HTTP → HTTPS.
- **No HTTP server outside `:8080`.** `/healthz` and `/readyz` live on the same port as the app — not split out where they could leak chain config.

### Logging & observability

- **No secrets in logs.** Request logger redacts the email at `INFO`. Private key material is never passed to a logger because it never leaves the signer call.
- **`slog` in JSON in prod, text in dev.** `LOG_LEVEL` controls verbosity; default `info`.
- **Request IDs** propagated through middleware so a "what happened" trace can join across log lines.

### Operational

- **Migrations embedded in the binary** (`service/internal/storage/migrations/migrations.go` + `embed.FS`). A fresh volume self-bootstraps; no separate migration step that could be forgotten or run twice.
- **Graceful shutdown.** `SIGTERM` cancels the request context (so SSE streams hang up cleanly), then `srv.Shutdown` drains for 15s. The confirmation worker stops on the same context.
- **Container hygiene.** Non-root user (uid 1000) in the runtime image. `ca-certificates` only — no shell, no debug tools.

---

## Known weaknesses

Tracked deliberately so they're not "hidden risks." Severity is the impact-times-likelihood I'd assign for a *production* deployment; the take-home audience is a hiring manager, not a regulator.

| ID | Weakness | Severity | Mitigation today | Production fix |
|---|---|---|---|---|
| **W1** | KEK in env var | **Critical** | KEK is base64-encoded, 32 bytes, validated at boot. Wrapped-DEKs only. | Replace with **AWS KMS Decrypt** or CloudHSM for the wrap operation. The env var becomes a `kms-key-id` reference, not key material. (See Tier 1 below.) |
| **W2** | No nonce reservation table | High | Per-wallet mutex serializes intra-instance. | Persist `(wallet_id, reserved_nonce, expires_at)` rows with TTL; reaper sweeps expired reservations on restart. (See Tier 1.) |
| **W3** | Single-instance lock map | High | Acceptable for a 1-machine demo. | Distributed lock — Redis or DB advisory locks (Postgres `pg_try_advisory_lock`). (See Tier 1.) |
| **W4** | Dropped-tx detection by timeout only | Medium | After `TX_DROP_AFTER` (15m default) → `dropped` status. | Replacement-by-fee: bump tip by ≥10% and resign with the same nonce; track replacement chain. (See Tier 2.) |
| **W5** | No per-user spending caps or 2FA | High | None today. | Velocity limits per wallet/day + WebAuthn confirmation for amounts above a threshold. (See Tier 2.) |
| **W6** | JWT secret not rotated | Medium | Manual rotation requires every user to re-login. | Key-id header in JWTs + grace-period rotation: keep two valid secrets for the rotation window. (See Tier 2.) |
| **W7** | No rate limit on auth endpoints | Medium | Bcrypt's cost slows brute-force naturally. | Per-IP and per-email rate limit on `/auth/login` + `/auth/register`. Lockout after N failures. (See Tier 2.) |
| **W8** | Refresh tokens not revocable mid-TTL | Medium | 7-day TTL caps damage. | Refresh-token allowlist table; logout / "revoke session" deletes the row. (See Tier 2.) |
| **W9** | No idempotency on `/send` | Medium | A double-submit creates two pending txs. The per-wallet lock prevents nonce reuse but they spend separately. | Idempotency-Key header + 24h dedupe table. (See Tier 2.) |
| **W10** | No webhook signing | Low (no webhooks shipped) | N/A. | When webhooks are added: HMAC-SHA256 signature header + per-account secret, replay-protected via timestamp window. |
| **W11** | SQLite single point of write | Low (matches single-instance design) | Volume snapshots cover backup. | Postgres + WAL streaming + read replicas. Then redo the lock layer for multi-writer. |
| **W12** | No CSP / security headers | Low | Same-origin SPA + bearer auth limit XSS blast radius. | Strict CSP, HSTS preload, `Permissions-Policy`, `Cross-Origin-Resource-Policy: same-site`. |
| **W13** | No build provenance | Low | Multi-stage Docker build is reproducible-ish. | SLSA Level 3: signed build attestations, dependency lock with checksums, runtime image scanning (Trivy in CI). |
| **W14** | KEK loss = total brick | **Critical** | Operator must back up the KEK independently before first deploy. | KMS-managed KEK with key rotation + multi-region replication. Optional: M-of-N split key (Shamir secret sharing) for cold backup. |

---

## Future improvements (prioritized)

Tiered by what you'd want before letting real users custody real funds. Each item lists the rough effort + the failure mode it closes.

### Tier 1 — must-have for production custody (~2–3 engineer-weeks)

1. **Move KEK to AWS KMS / Cloud KMS.** *Effort: 2–3 days.*
   - Replace `VENCURA_CRYPTO__MASTER_KEK_B64` env with `KMS_KEY_ID`. `Sealer.Open` calls `kms:Decrypt` on the wrapped DEK; `kms:Encrypt` on wallet creation.
   - Closes **W1**: the KEK never sits in plaintext anywhere outside the HSM. Anyone who pops the env now has a key-id, not a key.
   - Add Tier-1 KMS key policy: only the production IAM role can `Decrypt`; CloudTrail logs every operation.

2. **Persistent nonce reservation table.** *Effort: 3–4 days.*
   - Schema: `wallet_nonces(wallet_id, nonce, expires_at)`. Service reserves before `SendRawTx`, releases on broadcast success or commits a "leaked nonce" record on crash. A reaper sweeps expired rows on startup.
   - Closes **W2**: a crash mid-broadcast no longer leaks the nonce permanently.

3. **Distributed lock for multi-instance deploys.** *Effort: 3–4 days, depends on data-store choice.*
   - Postgres advisory locks if we migrate off SQLite (see Tier 3). Redis `SET NX EX` works otherwise.
   - Closes **W3**: scaling out won't double-spend.

4. **Real RPC observability.** *Effort: 2 days.*
   - OpenTelemetry traces around every `ChainClient` call. Latency histograms, error rates, 429-rate per provider.
   - Closes "we don't know Infura is degrading until users report it."

5. **Backup strategy.** *Effort: 2 days for SQLite snapshots; longer if migrating.*
   - Encrypted Litestream replication of the SQLite file to S3, with per-wallet recovery test included in the runbook.
   - Closes operational risk: a Fly volume corruption = total wallet loss without backups.

### Tier 2 — strongly recommended for production (~1–2 months)

6. **WebAuthn / passkey transaction confirmation.** *Effort: 2 weeks.*
   - For amounts above a configurable threshold (or for any send to a never-before-seen recipient), require an inline WebAuthn assertion. Pairs with **W5**.
   - Bonus: passkey login replaces password entirely, which removes most of `service/internal/auth/password.go`'s remaining surface.

7. **Velocity limits & per-user spending caps.** *Effort: 1 week.*
   - Per-wallet daily / weekly send caps, configurable per-user. Hard-block sends that exceed the cap; surface a warning at 80%. Pairs with **W5**.

8. **Replacement-by-fee for stuck txs.** *Effort: 1 week.*
   - Detect pending > N minutes with insufficient gas price; resign with the same nonce + bumped fee (≥10%). Track the resubmit chain so the UI shows "bumped 2x".
   - Closes **W4**.

9. **Auth-endpoint rate limiting + lockout.** *Effort: 3 days.*
   - `/auth/login` and `/auth/register` get per-IP + per-email token-bucket limits. After N failures from one IP, return a 429 for an exponentially backed-off window.
   - Closes **W7**.

10. **JWT key rotation.** *Effort: 4 days.*
    - `kid` header in tokens. Verifier holds a list of `(kid, secret, valid_until)`. Rotation issues new tokens with the new `kid` while accepting old ones until they expire naturally.
    - Closes **W6**.

11. **Refresh-token allowlist.** *Effort: 3 days.*
    - Store `(user_id, refresh_jti, expires_at)` rows; refresh verification requires the row exist. Logout deletes; "revoke all sessions" clears all rows for the user.
    - Closes **W8**.

12. **Idempotency on `/send` family.** *Effort: 3 days.*
    - `Idempotency-Key` header. Server stores `(key, response)` for 24h. Re-submission returns the cached response without re-broadcasting.
    - Closes **W9**.

13. **Per-tx confirmation policy.** *Effort: 1 week.*
    - Configurable confirmation depth (1 / 6 / 12 blocks) per wallet or per amount. The worker only marks `confirmed` after the depth is reached, with reorg protection.

### Tier 3 — strategic / longer-term

14. **Postgres + WAL streaming + read replicas.** *Effort: 2 weeks for the migration alone, more for the operational changes.*
    - Drops SQLite's single-writer constraint; unlocks multi-instance + multi-region deploys with proper failover. Pairs with the distributed lock from Tier 1.
    - Closes **W11**.

15. **MPC custody (Fireblocks-style).** *Effort: months. This is a category change, not a feature.*
    - Replace the per-wallet `*ecdsa.PrivateKey` with a threshold signature scheme where the key never exists in one place. The signer becomes a coordinator across N parties; M of them must agree to sign.
    - Closes the entire blast radius of "RCE on the production machine = all wallets gone."

16. **Webhook delivery for tx state.** *Effort: 1 week + ongoing reliability work.*
    - Fan-out tx state changes (confirmed / failed / dropped) to per-account webhook URLs with HMAC signing, exponential-backoff retries, dead-letter queue. Mirrors the Fireblocks API surface for downstream integrations.

17. **Strict CSP + security headers.** *Effort: 1 day, then iterate.*
    - Closes **W12**.

18. **SLSA Level 3 build provenance.** *Effort: 1 week to integrate, then maintenance.*
    - GitHub Actions reusable workflow that signs build attestations with Sigstore, container scanning with Trivy, lockfile + checksum verification on every CI run.
    - Closes **W13**.

19. **Per-wallet KEK derivation (BIP-32-style).** *Effort: 2 weeks.*
    - Replace the per-wallet random DEK with a deterministic derivation from a master seed kept in KMS. Lets us recover wallets from the seed alone (with KMS auth), which simplifies disaster recovery.

20. **HSM-backed KEK with M-of-N split-key cold backup.** *Effort: 2 weeks once Tier 1 #1 is done.*
    - Shamir secret sharing for the KEK so cold backup requires 3-of-5 (or similar) human approvals to reconstruct. Pairs with **W14**: the KEK can survive a single-cloud outage without ever existing in plaintext on disk.

---

## What's intentionally NOT on the roadmap

These come up in security reviews but don't make sense for this design:

- **End-to-end encryption of memos.** Memos are designed to be public on-chain; encrypting them defeats the Venmo-style social UX. If a user wants a private note, that's a future "off-chain memo" feature, not a memo-encryption feature.
- **Zero-knowledge proof of ownership for wallet exports.** We don't export private keys; there's nothing to prove ownership of.
- **Anti-MEV protection on user txs.** Out of scope for Sepolia (no MEV on testnet) and arguable on mainnet for non-DeFi value transfers.
- **Custom ERC-20 transfer ABIs.** Adding bespoke "memo-aware" tokens to a standard list creates a maintenance burden with diminishing returns. The trailing-bytes pattern + simulation pre-flight handles ~95% of tokens; the rest gracefully degrade to off-chain memo.

---

## Reporting a security issue

For real-world security disclosure on this take-home: open a private security advisory on the GitHub repo (Settings → Security → Advisories → "Report a vulnerability") and tag it `security`. Do not file a public issue. I'll respond within 5 business days and coordinate disclosure if applicable.

If the repo isn't on GitHub at the time of disclosure, email the owner directly via the address in `git log --format='%ae' | head -1`.
