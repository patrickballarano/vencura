# Deploying VenCura to Fly.io

A focused, step-by-step guide for getting VenCura live on [Fly.io](https://fly.io). Pairs with `fly.toml`; everything not configured there has to be set explicitly via `fly secrets` or `fly volumes`. If you just want the high-level pitch, see the **Deploying to Fly.io** section in `README.md`.

---

## TL;DR

```bash
brew install flyctl              # or curl -L https://fly.io/install.sh | sh
fly auth login                   # one-time
fly apps create vencura          # pick your own app name; update fly.toml
fly volumes create vencura_data --region iad --size 1
fly secrets set \
  VENCURA_CRYPTO__MASTER_KEK_B64="$(openssl rand -base64 32)" \
  VENCURA_AUTH__JWT_SECRET="$(openssl rand -base64 48)" \
  VENCURA_CHAIN__INFURA_RPC_URL="https://sepolia.infura.io/v3/<YOUR_PROJECT_ID>" \
  VENCURA_ETHERSCAN__API_KEY="<your-etherscan-v2-key-or-skip>"
fly deploy
fly status                       # confirm machine is up
fly logs                         # tail startup output
open https://<your-app>.fly.dev/healthz
```

If `fly deploy` succeeds and `/healthz` returns `200`, the SPA is live at `https://<your-app>.fly.dev/`.

---

## Prerequisites

| Tool | Why |
|---|---|
| `flyctl` | Fly.io's CLI. Installs everything else you need. |
| Fly.io account | `fly auth signup` (or `login`). Card on file is required even for the small instance — see the **Cost** note below. |
| `openssl` | Generates the 32-byte KEK and JWT secret. Comes with macOS / most Linux distros. |
| Sepolia RPC URL | Infura, Alchemy, QuickNode, or your own node. The take-home ships with an Infura URL in `.env.example` you can use locally; **don't reuse the same project for production traffic** — get your own. |
| (optional) Etherscan V2 API key | Free at [etherscan.io/myapikey](https://etherscan.io/myapikey). Without it, ERC-20 token detection is disabled but ETH balance + sends still work. |

---

## 1. Configure the app name

`fly.toml` ships with a placeholder name (`vencura-aged-butterfly-6182`). Either:

- **Reuse it** if you happen to own that app, or
- **Pick your own** (`fly apps create my-vencura`) and edit the first line of `fly.toml`:

  ```toml
  app = 'my-vencura'
  ```

Region: defaults to `iad` (US East). If most users are elsewhere, change `primary_region` and pass `--region <code>` to the volume create below. List regions with `fly platform regions`.

---

## 2. Create the persistent volume

VenCura uses SQLite at `/data/vencura.db`. Without a volume, the DB resets every deploy.

```bash
fly volumes create vencura_data --region iad --size 1   # 1 GB is plenty
```

The volume name **must** match `[[mounts]].source` in `fly.toml`. Don't rename one without the other — the app will boot but the mount will be empty.

> **Single-volume caveat.** A volume is pinned to one machine. Don't scale beyond `--max-machines-running=1` until you replace SQLite with a networked DB or accept multiple isolated DB copies.

---

## 3. Set the secrets

Fly secrets are env vars encrypted at rest and injected into the process at startup. They don't appear in `fly.toml` and aren't visible from the dashboard once set.

### Required

| Secret | How to generate / where to get it | Notes |
|---|---|---|
| `VENCURA_CRYPTO__MASTER_KEK_B64` | `openssl rand -base64 32` | Wraps every per-wallet DEK. **Losing this brick-walls every wallet's private key.** Store the value in your password manager *before* you set it. |
| `VENCURA_AUTH__JWT_SECRET` | `openssl rand -base64 48` (any string ≥ 32 chars) | HMAC-SHA256 secret for access + refresh tokens. Rotating it invalidates every issued token. |
| `VENCURA_CHAIN__INFURA_RPC_URL` | `https://sepolia.infura.io/v3/<PROJECT_ID>` (or Alchemy equivalent) | Required at startup — boot fails fast if missing. |

### Optional

| Secret | Default behavior if unset |
|---|---|
| `VENCURA_ETHERSCAN__API_KEY` | Token detection disabled; SPA only shows native ETH. ETH sends and ERC-20 sends *by-address-paste* still work. |
| `CORS_ORIGINS` | Same-origin only. Set to a comma-separated allowlist (e.g. `https://app.example.com,https://staging.example.com`) when serving the SPA from a different host. The bundled SPA is same-origin, so most setups leave this unset. |

### One-shot setter

```bash
fly secrets set \
  VENCURA_CRYPTO__MASTER_KEK_B64="$(openssl rand -base64 32)" \
  VENCURA_AUTH__JWT_SECRET="$(openssl rand -base64 48)" \
  VENCURA_CHAIN__INFURA_RPC_URL="https://sepolia.infura.io/v3/<YOUR_PROJECT_ID>" \
  VENCURA_ETHERSCAN__API_KEY="<paste-or-omit>"
```

Verify (names only — values are hidden after set):

```bash
fly secrets list
```

> **Don't `fly secrets set` from a shell with logging enabled.** A typo in the value isn't reversible without rotation. Generate the KEK locally first and copy/paste it into the command.

---

## 4. (First-time) Make sure the values won't break boot

A common cause of crash-loop on first deploy is bad config — easier to catch with a local boot than from `fly logs`.

```bash
cp .env.example .env
echo "VENCURA_CRYPTO__MASTER_KEK_B64=$(openssl rand -base64 32)" >> .env
echo "VENCURA_AUTH__JWT_SECRET=$(openssl rand -base64 48)" >> .env
# leave VENCURA_CHAIN__INFURA_RPC_URL as the take-home Sepolia endpoint or replace
make run
```

`/healthz` returning `200` and `/readyz` returning `200` (after the chain ping completes — usually <5s) means your config is sane. Stop the local server before deploying.

---

## 5. Deploy

```bash
fly deploy
```

Behind the scenes:

1. Fly builds the Dockerfile (multi-stage, `golang:1.25-bookworm` builder + `debian:bookworm-slim` runtime — CGO is required for go-ethereum's `secp256k1`).
2. The image is pushed to Fly's registry.
3. A new machine is rolled. The persistent volume re-attaches at `/data`.
4. On boot, the binary runs the embedded migrations (currently `0001_init` → `0004_memo`) against the SQLite file at `/data/vencura.db`. A fresh volume self-bootstraps.
5. Health checks at `/healthz` (process up) and `/readyz` (DB + chain reachable) gate traffic.

Typical first deploy is 60–90s. Subsequent deploys are faster thanks to layer caching.

---

## 6. Verify

```bash
fly status                         # machine state, version, IP
fly logs                           # tail recent logs (Ctrl+C to exit)
curl https://<your-app>.fly.dev/healthz   # → 200 ok
curl https://<your-app>.fly.dev/readyz    # → 200 ok once chain RPC pings successfully
```

Then in a browser:

1. Open `https://<your-app>.fly.dev/`
2. Register two accounts in two private windows (e.g. `alice@x.co` / `bob@x.co`).
3. From Alice, send a friend request; from Bob, accept.
4. Fund Alice's wallet via [Sepolia faucet](https://sepoliafaucet.com/).
5. From Alice's Send view, try a small transfer to Bob with a memo (e.g. `pizza 🍕`). Once confirmed, the row in Bob's wallet history should show a `📎 on-chain` badge, and the Etherscan link should render the memo under "Input Data → View as UTF-8".

---

## Auto-stop and SSE notifications

`fly.toml` sets `auto_stop_machines = true` with `min_machines_running = 0`. The machine sleeps when idle (no incoming requests for ~5 minutes by default) and wakes on the next request.

What this affects:

- **First-request latency after sleep.** Cold start is ~1–2s for the binary plus a few seconds for the chain RPC ping in `/readyz`. The browser's first request automatically wakes the machine — Fly proxy holds the connection.
- **The SSE notification stream (`/api/v1/notifications/stream`).** When the machine sleeps, the EventSource on every connected client disconnects. Browsers auto-reconnect, which wakes the machine again. Notifications that arrived *while sleeping* are still persisted and surface in the bell dropdown on the next reconnect — only real-time toasts are missed during the sleep window.
- **The confirmation worker.** Stops when the machine sleeps. A pending tx broadcast right before sleep won't transition to `confirmed` until the next request wakes the machine. The polling SPA naturally triggers a wake the moment the user reopens the page; the worker then catches up on its next 5-second tick.

For an always-warm setup, switch to:

```toml
auto_stop_machines = false
min_machines_running = 1
```

This costs more (the machine stays billable 24/7) but eliminates the cold-start and SSE-drop quirks.

---

## Cost notes

- The `shared-cpu-1x` / 512 MB / 1 GB volume combo is the smallest realistic shape. With auto-stop, idle hours don't accrue compute charges — only the volume is metered continuously.
- Fly's pricing changes periodically; check [fly.io/docs/about/pricing](https://fly.io/docs/about/pricing) before assuming a "free tier." Auto-stop minimizes spend regardless.
- Outbound bandwidth from Sepolia RPC calls counts against Fly's egress.

---

## Updating

```bash
git pull
fly deploy            # builds + rolls a new machine; volume re-attaches
```

Schema migrations run on the new binary's startup. The down-migration files exist for local development and aren't applied automatically — Fly never rolls a migration backwards.

To roll back the *binary* (not the schema), check `fly releases` and `fly deploy --image <previous-image-ref>`. If a migration introduced an incompatible schema change, you may need to write a forward-only fix migration rather than rolling back.

---

## Common failure modes

| Symptom | Likely cause | Fix |
|---|---|---|
| Boot loop with `VENCURA_CRYPTO__MASTER_KEK_B64: ...` | Secret missing or not 32 bytes after base64 decode | Re-run `openssl rand -base64 32` and `fly secrets set`. |
| `VENCURA_AUTH__JWT_SECRET must be at least 32 chars` | Secret too short | Use `openssl rand -base64 48`. |
| `/readyz` 503 but `/healthz` 200 | Chain RPC unreachable (bad URL, bad project ID, Infura down) | `fly secrets set VENCURA_CHAIN__INFURA_RPC_URL=...` with a known-good URL; `fly logs` will show the underlying RPC error. |
| `/api/v1/wallets/.../tokens` returns empty list | `VENCURA_ETHERSCAN__API_KEY` not set, or rate-limited | Set the key, or live without token detection (ETH still works). |
| SPA loads but every API call 401s | VENCURA_AUTH__JWT_SECRET rotated; clients hold stale tokens | Have users log out + back in, or delete tokens from `localStorage`. |
| `volume not found` during deploy | `[[mounts]].source` in `fly.toml` doesn't match the volume name | `fly volumes list` to confirm; rename one to match the other. |
| Machine OOMs under load | 512 MB is tight if go-ethereum eats heap | Bump `[[vm]] memory` to `1gb`. |

---

## Useful commands

```bash
fly logs                          # live tail
fly logs --since 1h               # historical
fly ssh console                   # shell into the running machine
fly ssh sftp shell                # browse / pull /data/vencura.db
fly secrets unset OLD_VAR         # remove a secret (triggers a redeploy)
fly volumes list                  # disk usage + machine attachment
fly machines list                 # what's running
fly scale count 1                 # force exactly one machine (default)
fly scale memory 1024             # bump VM memory
fly status --all                  # everything in one place
fly destroy <app>                 # nuke; deletes volumes too — confirm twice
```

---

## What's intentionally out of scope

- **No release_command.** Migrations are embedded in the binary and run on startup. Adding a `release_command` would only duplicate work and create a release-stage failure mode.
- **No multi-region.** SQLite + a single volume = single region. The `WaitMined` worker also assumes one writer.
- **No external KMS.** `VENCURA_CRYPTO__MASTER_KEK_B64` is an env var, not a fetched-from-KMS value. The README's *What I'd do with another week* section calls out the AWS KMS swap.
- **No webhook delivery for tx state.** SPA polls `/transactions/:hash`; SSE pushes terminal-status notifications. A production custody surface would mirror Fireblocks' webhook API.
