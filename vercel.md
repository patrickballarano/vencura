# Deploying VenCura with Vercel (free)

This guide covers a free-hosting deployment that uses **Vercel for the SPA only** and a **separate Go-friendly host for the API**. Pair this with `fly.md` if you decide to use Vercel + Fly together; the contrast also helps if you eventually want to consolidate on Fly alone.

---

## Will VenCura run on Vercel? Read this first.

**Not as a single deploy, no.** Vercel's Go runtime executes each handler as a stateless serverless function (10-second wall-clock cap on Hobby, no persistent filesystem, no long-running goroutines outliving a request). VenCura needs:

| What VenCura does | Why Vercel functions can't do it |
|---|---|
| Holds a per-wallet `sync.Map[address]*sync.Mutex` across requests | Each invocation gets a fresh process — the mutex map evaporates. Two concurrent sends would reuse a nonce. |
| Runs the `ConfirmationWorker` goroutine ticking every 5s | Goroutines that outlive the request are killed when the function returns. |
| Persists wallets + transactions to SQLite at `/data/vencura.db` | No writable filesystem in serverless. SQLite would reset on every cold start. |
| Streams notifications via SSE (long-lived HTTP) | 10s function timeout severs the stream. |
| Compiles with `CGO_ENABLED=1` (go-ethereum's `secp256k1`) | Vercel Go runtime is CGO-disabled. |

The architecturally honest path: **Vercel for the static SPA (where it's excellent — free global CDN), a stateful host for the API**. The two halves talk over HTTPS with CORS.

```
┌─────────────────────────────────┐         ┌──────────────────────────────┐
│ Vercel  — vencura.vercel.app    │  HTTPS  │ Render / Koyeb / Cloud Run   │
│ Static SPA (index.html, app.js) │ ──────► │ vencura Go binary             │
│ Free CDN, global edge           │  +CORS  │ SQLite on a (rented) volume   │
└─────────────────────────────────┘         └──────────────────────────────┘
```

If you want one consolidated home with persistent state, real free tier, and SSE that doesn't time out, **`fly.md` is still the recommended option**. The Vercel route below is for "I already use Vercel and want to keep the SPA there."

---

## What you need

| Account | Why | Cost |
|---|---|---|
| Vercel (Hobby) | Static SPA hosting | Free |
| Render (Free Web Service) **or** Koyeb (Free Service) **or** Google Cloud Run | Hosts the Go binary | Free with caveats — see below |
| Sepolia RPC URL | Same Infura/Alchemy key as local dev | Free |
| (Optional) Etherscan V2 API key | ERC-20 token detection | Free |

I'll use **Render Web Service** in the worked example below — it natively builds Dockerfiles, supports CGO, and has a free tier that mostly works for a take-home / demo. **Caveats covered at the bottom.**

---

## Step 1 — make the SPA point at an external API

The bundled SPA today is embedded in the Go binary and talks to itself via relative paths (`/api/v1/...`). When the SPA lives on Vercel and the API lives elsewhere, those paths have to become absolute URLs.

The smallest possible change — **one new line** in `service/pkg/web/static/index.html`, before `<script src="app.js">`:

```html
<!-- Set at build time by Vercel, baked into the served HTML. -->
<script>window.VENCURA_API_BASE = "https://your-api.onrender.com/api/v1";</script>
<script src="app.js"></script>
```

…and **one tiny change** in `service/pkg/web/static/app.js`'s `api()` function, prepending the base URL if it's set:

```js
async function api(path, opts = {}, retried = false) {
  const base = window.VENCURA_API_BASE || "";
  const fullPath = path.startsWith("http") ? path : base + path;
  // ... rest of the function uses fullPath instead of path
  const res = await fetch(fullPath, { ...opts, headers });
  // ...
}
```

And same trick for the SSE URL constructed in `openSSE()`:

```js
const url = (window.VENCURA_API_BASE || "") + "/notifications/stream?access=" + encodeURIComponent(tokens.access);
```

This way the binary still serves the SPA same-origin in local dev (`window.VENCURA_API_BASE` is undefined, prefix is `""`, paths stay relative), and the Vercel-hosted copy uses the absolute URL.

---

## Step 2 — deploy the SPA to Vercel

The SPA is just three static files (`index.html`, `app.js`, `app.css`) in `service/pkg/web/static/`. Vercel needs a tiny config to know that.

### `vercel.json` (create at repo root)

```json
{
  "buildCommand": "",
  "outputDirectory": "service/pkg/web/static",
  "framework": null,
  "cleanUrls": true,
  "trailingSlash": false,
  "rewrites": [
    { "source": "/(.*)", "destination": "/index.html" }
  ]
}
```

The rewrite makes every non-asset path fall through to `index.html`, which the SPA's client-side router then handles. (There IS no router today — every "view" lives in one HTML — but the rewrite is harmless and future-proof.)

### Deploy

```bash
# Once, on your laptop:
npm i -g vercel
vercel login

# In the repo root:
vercel              # interactive — accept defaults for a new project
vercel --prod       # promote to production
```

Vercel detects no framework, ships the contents of `service/pkg/web/static/` as static files behind their CDN. First deploy takes ~30s; subsequent deploys are seconds.

You'll get a URL like `https://vencura-abc123.vercel.app`. Open it in a browser — you should see the login form. (It won't *work* yet because the API isn't deployed — clicking Login will fail with a CORS or DNS error. That's Step 3.)

---

## Step 3 — deploy the API to Render Web Service (free)

Render builds your Dockerfile, runs the resulting image, attaches an HTTPS endpoint, and supports CGO out of the box. The free tier gives you 750 hours/month of compute (enough for one always-running service) but **spins down after 15 minutes of inactivity** and **doesn't persist disk**.

### Setup

1. Create a Render account at https://render.com
2. Connect your GitHub repo (or push to a new one — Render builds from Git, not local files)
3. Create a new **Web Service**:
   - **Environment**: Docker
   - **Region**: Oregon (US-West) or Frankfurt — pick whatever's closest to your test users
   - **Branch**: main
   - **Dockerfile path**: `./Dockerfile`
   - **Plan**: Free
4. Set environment variables (Render's "Environment" tab):

```
VENCURA_CHAIN__INFURA_RPC_URL  =  https://sepolia.infura.io/v3/<your-project-id>
VENCURA_CRYPTO__MASTER_KEK_B64 =  <output of: openssl rand -base64 32>
VENCURA_AUTH__JWT_SECRET       =  <output of: openssl rand -base64 48>
VENCURA_SERVER__CORS_ORIGINS   =  https://<your-vercel-url>.vercel.app
VENCURA_ETHERSCAN__API_KEY     =  <optional — leave blank if you skip token detection>
```

The `VENCURA_SERVER__CORS_ORIGINS` value is the critical one — it tells the API which origin the SPA is served from, so cross-origin XHR + SSE work. Multiple origins are comma-separated.

5. Click **Create Web Service**. Render builds the Dockerfile (~5–10 min for the first build because of go-ethereum's CGO dance), then assigns a URL like `https://vencura.onrender.com`.

### Wire the SPA at the new URL

Update the `<script>` in `service/pkg/web/static/index.html` (Step 1) to point at this URL:

```html
<script>window.VENCURA_API_BASE = "https://vencura.onrender.com/api/v1";</script>
```

Push the change → Vercel re-deploys automatically → the SPA now hits the Render-hosted API.

---

## Step 4 — smoke test

```bash
# API health
curl https://vencura.onrender.com/healthz   # → 200 ok
curl https://vencura.onrender.com/readyz    # → 200 ok once chain ping completes

# CORS pre-flight from the SPA's origin
curl -I -X OPTIONS https://vencura.onrender.com/api/v1/me \
     -H "Origin: https://your-vercel-url.vercel.app" \
     -H "Access-Control-Request-Method: GET"
# Expect: Access-Control-Allow-Origin: https://your-vercel-url.vercel.app
```

Browser test:
1. Open `https://your-vercel-url.vercel.app`.
2. Register a user, fund the wallet via [Sepolia faucet](https://sepoliafaucet.com/), send a small tx with a memo.
3. Watch the bell icon for the `tx_terminal` notification — confirms SSE is flowing across the two origins.

---

## Caveats (read before you ship anything that matters)

| Issue | Why it happens | Workaround |
|---|---|---|
| **Render free service sleeps after 15 min** | Free tier policy. First request after a sleep takes ~30s to wake the container. | Use UptimeRobot (free) to ping `/healthz` every 10 min. Or accept the cold-start UX. |
| **SQLite file resets on restart** | Render free tier doesn't include persistent disk. Each new instance (sleep wake, deploy, OOM) starts from a fresh `/data`. | For a take-home demo this is fine — re-register and the schema rebuilds in ~1s from embedded migrations. For real users, upgrade to Render's $7/mo Disk add-on (1GB). |
| **SSE drops every ~15 min during idle** | Render's free tier proxies disconnect long-lived idle connections; the SDK auto-reconnects so it's usually invisible. | Already handled by the SDK (`SubscribeOpts.ReconnectBackoff = true` by default). Notifications missed during the gap are still persisted server-side; the bell dropdown shows them on next reconnect. |
| **CORS pre-flight failures** | `VENCURA_SERVER__CORS_ORIGINS` missing or doesn't include the Vercel URL exactly. | Set the env var to the exact origin (no trailing slash). Check `fly logs`-equivalent on Render for "blocked by CORS." |
| **Build times out** | go-ethereum's first compile is heavy. Render's free tier build slot has limited CPU. | Once cached, subsequent builds are minutes not 10+ minutes. First deploy may need a retry. |
| **`MASTER_KEK_B64` lost = every wallet bricked** | Same as Fly. | Save the value to your password manager *before* setting it on Render. |

---

## Alternative API hosts (if Render doesn't fit)

All free-tier, all support Go + CGO via Docker, all roughly equivalent for a demo:

| Host | Free tier | Sleeps? | Disk? | Notes |
|---|---|---|---|---|
| **Render** | 750 hr/mo | After 15 min | Ephemeral | Used above. Easiest UX. |
| **Koyeb** | 1 service, 512 MB | After 5 min | Ephemeral | Slightly faster cold starts than Render. |
| **Google Cloud Run** | 2M req/mo, 360k vCPU-sec | Yes (scale-to-zero) | None — need Cloud SQL ($) or external DB | Most generous free CPU budget but needs a non-SQLite DB. |
| **Fly.io** | Tiny free allowance (often hit limits) | Optional (this repo's `fly.toml` opts in) | 1GB persistent volume | True persistence, no DB rewrite. See `fly.md`. |

For this stack specifically, **Fly is the only free option that gets you both persistent SQLite and reliable SSE**. Render works fine if you accept SQLite resets and 15-min sleeps.

---

## Cost comparison

For a small take-home / demo with intermittent traffic:

| Option | $ / mo (light usage) | Cold starts | Persistent state | SSE |
|---|---|---|---|---|
| Vercel SPA + Render free API | $0 | Yes (~30s) | No (SQLite resets) | Reconnects every ~15 min |
| Vercel SPA + Render $7 Disk | $7 | Yes (~30s) | Yes | Same |
| Vercel SPA + Koyeb free | $0 | Yes (~10s) | No | Same |
| Fly only (per `fly.toml` in this repo) | $0 if within free allowance | If auto-stop on, ~1–2s | Yes (1 GB volume) | Reconnects on cold-start only |
| Fly only, always-on | ~$3 ($1.94 shared-cpu-1x + ~$0.15 vol + IPs) | None | Yes | Stable |

For production, none of these "free" options are realistic — replace SQLite with managed Postgres, move the KEK to KMS, etc. See `SECURITY.md`'s Tier 1/2/3 roadmap.

---

## Why this repo's `fly.toml` exists and `vercel.json` doesn't

Fly's persistent-disk + always-on machine model is a direct fit for a single-binary stateful Go app. Vercel's serverless model isn't. Treating Vercel as a CDN for the SPA and pointing it at a stateful backend elsewhere is the architecturally honest way to use Vercel here.

If you want the simplest path, deploy to Fly per `fly.md` and skip Vercel entirely. If you want Vercel anyway — for the CDN, the preview-deploy UX, the brand — split the architecture as documented above and accept the cold-start trade-off on the API side.
