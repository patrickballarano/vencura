# Deploying VenCura on Oracle Cloud (Always Free)

A truly-free-forever deployment with persistent SQLite, reliable SSE, and a public HTTPS URL via Cloudflare Tunnel. No metered compute hours, no 12-month cliff, no $7/mo persistent-disk add-on. ~30 minutes of one-time setup; near zero maintenance after.

This guide pairs with `fly.md` and `vercel.md`. Use this one if you got bitten by Fly's metered free tier or you want a setup that lasts indefinitely.

---

## Why Oracle Always Free

| Resource | Free allowance | What VenCura uses |
|---|---|---|
| Compute | Ampere A1 Arm: up to **4 OCPUs + 24 GB RAM** (split across VMs) — or 2 AMD `E2.1.Micro` VMs | One VM with 1 OCPU + 6 GB is overkill |
| Block storage | **200 GB** total | A few MB for the SQLite file + WAL |
| Outbound egress | **10 TB/month** | Negligible (Sepolia RPC + a handful of users) |
| Cost ceiling | **$0 forever**, not metered | n/a |

Crucially: **the VM runs continuously and you are NOT billed for compute time**. That's the difference from Fly, Render, Cloud Run, etc. Long-running goroutines (the `ConfirmationWorker`) and long-lived SSE connections don't accrue charges.

### Honest caveats up front

1. **Signup requires a payment method.** Oracle holds a small auth (often $1, refunded) for fraud detection. As long as you stay on "Always Free Eligible" shapes, you're never charged. They occasionally pause free-tier signups in capacity-constrained regions — pick a region with availability.
2. **Ampere A1 shapes (the good ones) are capacity-constrained.** "Out of capacity" errors are common in popular regions. Retry at off-peak hours, or fall back to the AMD micro shape — also free, smaller but enough.
3. **You manage the OS.** SSH in, install Go, run as a service. ~30 min of one-time setup vs `fly deploy`'s one-liner.
4. **Verification approval can take 24–48 hours.** Sign up now even if you're not ready to deploy yet.

---

## Prerequisites

| Need | How to get it |
|---|---|
| Oracle Cloud account | https://signup.cloud.oracle.com (free; payment method required but no charges in free tier) |
| SSH key pair | `ssh-keygen -t ed25519 -f ~/.ssh/oracle_vencura` |
| (Optional) A domain you own | Any registrar; needed for a stable Cloudflare Tunnel URL. Skip if you only need a random-name URL for testing. |
| Cloudflare account | https://dash.cloudflare.com/sign-up — free |
| Local `flyctl`-equivalent for Oracle | None needed; everything is browser + SSH |

---

## Step 1 — create the VM

1. Sign in to Oracle Cloud → **Menu → Compute → Instances** → **Create Instance**.
2. **Name**: `vencura`.
3. **Image and shape**:
   - Click **Edit** → **Change image** → **Canonical Ubuntu** → **22.04 LTS** (Always Free Eligible).
   - **Change shape** → **Ampere** category → **VM.Standard.A1.Flex**. Set OCPU count to **1** and memory to **6 GB**. (You can go higher within the free tier, but VenCura doesn't need it.)
   - **If A1 says "Out of capacity"**: switch to **AMD** category → **VM.Standard.E2.1.Micro**. Same flow, smaller box — works fine for VenCura.
4. **Networking**: leave the auto-created VCN and subnet defaults. Note the **public IPv4 address** you'll be assigned (you'll see it after the instance is up).
5. **Add SSH keys** → **Paste public keys** → paste the contents of `~/.ssh/oracle_vencura.pub`.
6. **Boot volume**: leave at default (50 GB; free tier allows up to 200 GB).
7. Click **Create**. Provisioning takes 30–60 seconds.

Once the instance shows **RUNNING**, copy its **Public IP address** from the details page.

### Open the firewall (ingress rules)

Oracle has two firewall layers: the **VCN Security List** (cloud-level) and the **host's iptables** (OS-level). We need the host firewall open since Cloudflare Tunnel doesn't need inbound ports, but SSH (port 22) does.

The VCN default allows port 22 from anywhere. If you're NOT using Cloudflare Tunnel (e.g., going direct-IP + Caddy), come back here and open 80/443 too — see Step 7B.

---

## Step 2 — SSH in + initial hardening

```bash
ssh -i ~/.ssh/oracle_vencura ubuntu@<PUBLIC_IP>
```

You're in. Do a one-time hardening pass:

```bash
sudo apt update && sudo apt upgrade -y
sudo apt install -y ufw fail2ban unattended-upgrades

# Host firewall: allow SSH only (Cloudflare Tunnel makes outbound connections, no inbound port needed)
sudo ufw default deny incoming
sudo ufw default allow outgoing
sudo ufw allow 22/tcp
sudo ufw --force enable

# Automatic security updates (kernel + apt) — set and forget
sudo dpkg-reconfigure -plow unattended-upgrades

# fail2ban watches /var/log/auth.log and bans brute-force SSH attempts
sudo systemctl enable --now fail2ban
```

Disable password SSH (you uploaded a key already):

```bash
sudo sed -i 's/^#*PasswordAuthentication.*/PasswordAuthentication no/' /etc/ssh/sshd_config
sudo sed -i 's/^#*PermitRootLogin.*/PermitRootLogin no/' /etc/ssh/sshd_config
sudo systemctl restart ssh
```

---

## Step 3 — install build dependencies

VenCura needs Go 1.25+ and a working C toolchain for go-ethereum's `secp256k1` (CGO).

```bash
# Install C toolchain
sudo apt install -y build-essential git ca-certificates curl

# Install Go 1.25 from the official tarball (apt's Go is usually behind)
GO_VERSION=1.25.0
ARCH=$(dpkg --print-architecture)            # amd64 or arm64
curl -fsSL "https://go.dev/dl/go${GO_VERSION}.linux-${ARCH}.tar.gz" \
  | sudo tar -C /usr/local -xzf -
echo 'export PATH=$PATH:/usr/local/go/bin' | sudo tee /etc/profile.d/go.sh
source /etc/profile.d/go.sh

# Verify
go version    # → go version go1.25.0 linux/<amd64|arm64>
gcc --version # → gcc 11.x or newer
```

---

## Step 4 — create a service user and clone VenCura

Running the server as a non-root user is the only sensible default.

```bash
sudo useradd --system --create-home --shell /usr/sbin/nologin vencura

# Data directory for the SQLite file (separate from the binary so updates don't touch state)
sudo mkdir -p /var/lib/vencura
sudo chown vencura:vencura /var/lib/vencura
sudo chmod 750 /var/lib/vencura

# App directory for the binary + config
sudo mkdir -p /opt/vencura
sudo chown vencura:vencura /opt/vencura
```

Clone and build as the `vencura` user (or as `ubuntu` and copy artifacts in — either is fine):

```bash
cd /opt/vencura
sudo -u vencura git clone https://github.com/patrickballarano/vencura.git .
cd service
sudo -u vencura /usr/local/go/bin/go build -trimpath -ldflags="-s -w" -o /opt/vencura/bin/vencura ./cmd/server
```

First build pulls all deps and compiles go-ethereum — takes 2–5 minutes on the A1 Flex. Subsequent builds are seconds (Go's build cache lives in `~/.cache/go-build`).

You should now have:
- `/opt/vencura/bin/vencura` — the binary
- `/opt/vencura/service/config.yaml` — the committed runtime config (non-secrets)
- `/opt/vencura/service/internal/storage/migrations/*.sql` — embedded in the binary; no separate install
- `/opt/vencura/service/pkg/web/static/*` — embedded SPA

---

## Step 5 — configure secrets

The runtime config layers `service/config.yaml` (committed, non-secrets) → `.env` (secrets, never committed). For the systemd-managed service we'll put the `.env` file at `/etc/vencura/env`.

```bash
sudo mkdir -p /etc/vencura
sudo touch /etc/vencura/env
sudo chown root:vencura /etc/vencura/env
sudo chmod 640 /etc/vencura/env

sudo tee /etc/vencura/env >/dev/null <<EOF
# Secrets. Generate with:
#   openssl rand -base64 32   (KEK)
#   openssl rand -base64 48   (JWT secret)
VENCURA_CHAIN__INFURA_RPC_URL=https://sepolia.infura.io/v3/<your-project-id>
VENCURA_CRYPTO__MASTER_KEK_B64=$(openssl rand -base64 32)
VENCURA_AUTH__JWT_SECRET=$(openssl rand -base64 48)

# Optional: ERC-20 token detection. Free signup at etherscan.io.
# VENCURA_ETHERSCAN__API_KEY=

# Database lives outside /opt so apt-get-style updates don't touch it.
VENCURA_DATABASE__URL=file:/var/lib/vencura/vencura.db?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)

# CORS allowlist — set to your eventual Cloudflare Tunnel hostname.
# Leave blank for same-origin only (the embedded SPA hits its own server).
# VENCURA_SERVER__CORS_ORIGINS=https://vencura.example.com

# Listen address. Loopback only — Cloudflare Tunnel reaches us via 127.0.0.1.
VENCURA_SERVER__LISTEN_ADDR=127.0.0.1:8080
EOF
```

**Critical**: back up the value of `VENCURA_CRYPTO__MASTER_KEK_B64` to your password manager BEFORE running the server. If you lose it, every wallet's encrypted key is unrecoverable. Same as Fly's W1 in `SECURITY.md`.

---

## Step 6 — systemd service

```bash
sudo tee /etc/systemd/system/vencura.service >/dev/null <<'EOF'
[Unit]
Description=VenCura custodial wallet API
Documentation=https://github.com/patrickballarano/vencura
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=vencura
Group=vencura
EnvironmentFile=/etc/vencura/env
WorkingDirectory=/opt/vencura/service
ExecStart=/opt/vencura/bin/vencura
Restart=on-failure
RestartSec=5s

# Hardening
NoNewPrivileges=true
PrivateTmp=true
ProtectSystem=strict
ProtectHome=true
ReadWritePaths=/var/lib/vencura
ProtectKernelTunables=true
ProtectControlGroups=true
ProtectKernelModules=true
PrivateDevices=true
RestrictSUIDSGID=true
RestrictRealtime=true
MemoryDenyWriteExecute=false   # Go's runtime needs JIT-style mmap; keep false
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
EOF

sudo systemctl daemon-reload
sudo systemctl enable --now vencura
sudo systemctl status vencura     # should print "active (running)"
```

Tail the logs:

```bash
sudo journalctl -u vencura -f
```

Looks healthy? Check the bound port:

```bash
curl -s http://127.0.0.1:8080/healthz   # → ok
curl -s http://127.0.0.1:8080/readyz    # → ok once the chain ping completes (~2-5s)
```

If `/readyz` 503s, your `VENCURA_CHAIN__INFURA_RPC_URL` is unreachable — re-check it.

At this point VenCura is running on the VM but ONLY reachable from `127.0.0.1`. Step 7 exposes it to the internet.

---

## Step 7A — expose via Cloudflare Tunnel (recommended)

A Cloudflare Tunnel is a long-lived outbound connection from the VM to Cloudflare. Inbound traffic to your domain hits Cloudflare's edge, then flows down the tunnel to your VM. **No public IP exposure, no inbound ports open, no Let's Encrypt cron job, free TLS, free DDoS protection.**

### 7A.1 — install cloudflared

```bash
ARCH=$(dpkg --print-architecture)
curl -fsSL "https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-linux-${ARCH}.deb" \
  -o /tmp/cloudflared.deb
sudo dpkg -i /tmp/cloudflared.deb
cloudflared --version
```

### 7A.2 — add your domain to Cloudflare (one-time)

Skip this if your domain is already on Cloudflare.

1. https://dash.cloudflare.com → **Add a site** → enter `example.com` → **Free plan**.
2. Cloudflare scans your DNS, then gives you 2 nameservers. Change your registrar's nameservers to those. Propagation takes minutes to hours.

If you don't have a domain, skip Step 7A entirely and use Step 7C (quick `trycloudflare.com` tunnel).

### 7A.3 — authenticate cloudflared with your account

```bash
sudo -u vencura cloudflared tunnel login
```

This prints a URL. Open it in your laptop's browser, sign into Cloudflare, pick the domain you added in 7A.2, click **Authorize**. Back on the VM the command exits — a credentials cert is now at `~vencura/.cloudflared/cert.pem`.

### 7A.4 — create and route the tunnel

```bash
sudo -u vencura cloudflared tunnel create vencura
# Output includes a tunnel UUID and a path to a credentials JSON.
# Example: Tunnel credentials written to /home/vencura/.cloudflared/<uuid>.json

# Route DNS: traffic to vencura.example.com → this tunnel
sudo -u vencura cloudflared tunnel route dns vencura vencura.example.com
```

### 7A.5 — write the tunnel config

```bash
sudo mkdir -p /etc/cloudflared
sudo tee /etc/cloudflared/config.yml >/dev/null <<'EOF'
tunnel: vencura
credentials-file: /home/vencura/.cloudflared/<UUID>.json

ingress:
  # SPA + REST: standard HTTP
  - hostname: vencura.example.com
    service: http://127.0.0.1:8080
    originRequest:
      # SSE keepalive: don't let cloudflared idle-time-out the stream.
      noTLSVerify: true
      connectTimeout: 30s
      keepAliveTimeout: 90s
      tcpKeepAlive: 30s
      disableChunkedEncoding: false
  # Catch-all: 404 anything else hitting this tunnel
  - service: http_status:404
EOF
```

Replace `<UUID>` with the one from the `tunnel create` output (look at `ls /home/vencura/.cloudflared/`).

### 7A.6 — run cloudflared as a systemd service

```bash
sudo cloudflared service install
# This installs /etc/systemd/system/cloudflared.service that uses /etc/cloudflared/config.yml
sudo systemctl status cloudflared
```

### 7A.7 — wire up CORS (if you'll embed the SPA from another origin) and test

The bundled SPA is served same-origin by the binary, so for this default deploy CORS is a non-issue. If you later host the SPA on Vercel (per `vercel.md`), add the Vercel origin to `/etc/vencura/env`:

```bash
sudo sed -i 's|^# VENCURA_SERVER__CORS_ORIGINS=.*|VENCURA_SERVER__CORS_ORIGINS=https://your-vencura.vercel.app|' /etc/vencura/env
sudo systemctl restart vencura
```

Smoke test from your laptop:

```bash
curl -fs https://vencura.example.com/healthz   # → ok
curl -fs https://vencura.example.com/readyz    # → ok
open https://vencura.example.com               # SPA loads
```

If health check passes but the SPA can't connect, check the browser dev console — usually a stale cached `service worker`-style asset; hard-refresh (Cmd+Shift+R).

---

## Step 7B — alternative: direct public IP + Caddy

If you don't want a Cloudflare account, or prefer the VM's own public IP, run Caddy on the box for free Let's Encrypt TLS.

```bash
# Open 80/443 in Oracle's VCN Security List (Networking → VCN → your subnet's
# attached Security List → Add Ingress Rule).
# Source: 0.0.0.0/0, Protocol: TCP, Destination Port: 80, 443

# Open the host firewall (UFW). UFW manages iptables — don't add raw iptables
# rules alongside it; they end up in dead-code positions UFW never reaches.
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
sudo ufw reload
sudo ufw status verbose

# Install Caddy
sudo apt install -y debian-keyring debian-archive-keyring apt-transport-https
curl -1sLf https://dl.cloudsmith.io/public/caddy/stable/gpg.key | sudo gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
curl -1sLf https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt | sudo tee /etc/apt/sources.list.d/caddy-stable.list
sudo apt update && sudo apt install -y caddy

# Configure Caddy
sudo tee /etc/caddy/Caddyfile >/dev/null <<'EOF'
vencura.example.com {
    reverse_proxy 127.0.0.1:8080 {
        # SSE needs long-lived connections
        flush_interval -1
        transport http {
            keepalive 90s
        }
    }
}
EOF

sudo systemctl reload caddy
```

Point your domain's A record at the VM's public IP. Caddy provisions Let's Encrypt automatically on first request.

Caveat vs Cloudflare Tunnel: your VM's public IP is exposed and you handle DDoS on your own. Free Cloudflare gives you both for free if you go 7A.

---

## Step 7C — quickest path: throwaway `trycloudflare.com` URL

No domain, no Cloudflare account, no signup — useful for a 5-minute "is this thing on" check.

```bash
cloudflared tunnel --url http://127.0.0.1:8080
```

Prints a `https://<random-words>.trycloudflare.com` URL that proxies to your VM's :8080. The URL changes every time you restart cloudflared, so it's only good for testing. Don't use it for anything you want bookmarked.

---

## Step 7D — alternative: free DuckDNS subdomain + Caddy direct

If you want a stable URL but don't want to buy a domain, **DuckDNS** gives you `<yours>.duckdns.org` for free, forever, no email signup. It can't be combined with Cloudflare Tunnel (Cloudflare Tunnel requires DNS authority over the domain, which DuckDNS doesn't delegate). The path that works is: DuckDNS for DNS → VM's public IP → Caddy on the VM for free Let's Encrypt TLS.

This is a variant of Step 7B; pick this *instead of* 7A/7B/7C, not in addition.

### 7D.1 — claim a DuckDNS subdomain

1. Visit https://www.duckdns.org and sign in with GitHub / Google / Reddit / Twitter (no email signup required).
2. In the **domains** field, type a subdomain you want (e.g. `vencura-pat`). Click **add domain**.
3. **Copy the token** shown at the top of the page — it's your write-credential for the DNS record. Treat it like a password.

### 7D.2 — open ports for Caddy + Let's Encrypt

Caddy serves on 80/443; Let's Encrypt's HTTP-01 challenge needs port 80 reachable.

**Oracle VCN ingress (cloud-side firewall):** in the Oracle console → **Networking → Virtual Cloud Networks** → your VCN → **Default Security List** → **Add Ingress Rules**. Add two rules:

| Source CIDR | IP Protocol | Destination Port |
|---|---|---|
| `0.0.0.0/0` | TCP | `80` |
| `0.0.0.0/0` | TCP | `443` |

**Host firewall (UFW on the VM):**

UFW (enabled in Step 2) manages iptables for you — don't go around it with raw `iptables -I` rules. Doing so puts rules in dead-code positions that never fire, because UFW makes its allow/deny decisions inside its own chain hierarchy *before* the rest of INPUT runs.

```bash
sudo ufw allow 80/tcp
sudo ufw allow 443/tcp
sudo ufw reload                    # commits the change to the live chains
sudo ufw status verbose
#   Expected: 22/tcp, 80/tcp, 443/tcp all listed with `ALLOW IN`.
```

If you've skipped UFW entirely (you really shouldn't, but if so), Oracle's stock `iptables-persistent` will block 80/443 with a `REJECT` near the top of INPUT — you'd need raw iptables surgery (`iptables -I INPUT <N> -p tcp --dport 80 -j ACCEPT`, then `netfilter-persistent save`). But mixing UFW + raw inserts creates a confusing iptables that's hard to debug, so pick one.

Verify reachability from your laptop:

```bash
nc -zv <VM-PUBLIC-IP> 80    # succeeded!
nc -zv <VM-PUBLIC-IP> 443   # succeeded!
```

If those time out, the issue is upstream — see the **VCN security lists** check below.

**Oracle VCN security lists (cloud-layer firewall):** Your subnet has one or more security lists attached. Make sure 80/443 ingress is allowed on **whichever list the subnet actually uses** (check Networking → VCN → Subnets → your subnet → Security Lists section). Adding rules to the wrong list is the most common "I opened the ports but it still doesn't work" failure.

### 7D.3 — point the DuckDNS subdomain at your VM

Two ways: a one-shot manual update, or a cron that keeps the record fresh (recommended — Oracle Always Free VMs use ephemeral public IPs that can change if the instance is stopped and restarted).

```bash
DUCKDNS_SUBDOMAIN=vencura-pat
DUCKDNS_TOKEN=<paste-your-token>

# One-shot update (empty ip= asks DuckDNS to detect your current public IP)
curl -fsS "https://www.duckdns.org/update?domains=${DUCKDNS_SUBDOMAIN}&token=${DUCKDNS_TOKEN}&ip="
# Expected output: OK
```

For the persistent updater, write a tiny script + cron entry:

```bash
sudo tee /usr/local/bin/duckdns-update >/dev/null <<EOF
#!/usr/bin/env bash
set -euo pipefail
curl -fsS "https://www.duckdns.org/update?domains=${DUCKDNS_SUBDOMAIN}&token=${DUCKDNS_TOKEN}&ip=" \\
  >> /var/log/duckdns.log
EOF
sudo chmod +x /usr/local/bin/duckdns-update
sudo chmod 700 /usr/local/bin/duckdns-update   # contains the token

# Refresh every 5 minutes
echo "*/5 * * * * root /usr/local/bin/duckdns-update" | sudo tee /etc/cron.d/duckdns
```

Verify the DNS propagated (usually <60s):

```bash
dig +short ${DUCKDNS_SUBDOMAIN}.duckdns.org
# Should print your VM's public IP. Re-run until it does.
```

### 7D.4 — install Caddy + point it at VenCura

```bash
sudo apt install -y debian-keyring debian-archive-keyring apt-transport-https
curl -1sLf https://dl.cloudsmith.io/public/caddy/stable/gpg.key | sudo gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
curl -1sLf https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt | sudo tee /etc/apt/sources.list.d/caddy-stable.list
sudo apt update && sudo apt install -y caddy

sudo tee /etc/caddy/Caddyfile >/dev/null <<EOF
${DUCKDNS_SUBDOMAIN}.duckdns.org {
    reverse_proxy 127.0.0.1:8080 {
        # SSE keepalive: -1 disables Caddy's response buffering so
        # `event:`/`data:` frames flush to the client immediately.
        flush_interval -1
        transport http {
            keepalive 90s
            keepalive_idle_conns 4
        }
    }

    # Sensible log location; rotates automatically via Caddy's defaults.
    log {
        output file /var/log/caddy/vencura.log
        format console
    }
}
EOF

sudo systemctl reload caddy
sudo systemctl status caddy   # should be active (running)
```

Caddy provisions a Let's Encrypt certificate on first inbound request. The HTTP-01 challenge calls `<yours>.duckdns.org` on port 80, Caddy answers it, the cert is issued, and Caddy switches subsequent traffic to TLS automatically. Auto-renewal is built-in (cron-less, daemon-side).

Tail the issuance to confirm:

```bash
sudo journalctl -u caddy -f
# Look for: "certificate obtained successfully" within a few seconds of the first curl.
```

### 7D.5 — smoke test from your laptop

```bash
curl -fs https://vencura-pat.duckdns.org/healthz   # → ok
curl -fs https://vencura-pat.duckdns.org/readyz    # → ok
open  https://vencura-pat.duckdns.org              # SPA loads
```

If the first curl 503s ("Caddy: TLS handshake error"), wait ~10 seconds for cert issuance and retry. If port 80 isn't reachable from outside, double-check VCN ingress rules (Step 7D.2) — that's the most common stumbling block.

### Caveats specific to DuckDNS

1. **No DDoS protection.** Your VM's public IP is exposed. For a take-home / demo this is fine; for production, switch to Cloudflare (with a paid or free real domain, Step 7A) for free DDoS + WAF.
2. **Let's Encrypt rate limit.** Cert issuance is rate-limited at the *registered domain* level (`duckdns.org`), not per subdomain. In practice you have ~50 cert issuances per week shared with the entire DuckDNS userbase. Caddy auto-renews 30 days before expiry, so under normal operation you'll issue once per ~60 days — well under the limit. But if you reinstall Caddy repeatedly during testing, you can hit a temporary 1-week block. Avoid by keeping `/var/lib/caddy/.local/share/caddy/certificates` between rebuilds.
3. **Public IP rotation.** Always Free Oracle VMs get ephemeral IPs. Stop+start can issue a new IP. The cron in 7D.3 catches this within 5 minutes; Caddy then continues serving on the new IP automatically (no cert reissue needed).

---

## Step 8 — verify end-to-end

From your laptop:

1. Visit `https://vencura.example.com/` (or the trycloudflare URL).
2. Register an account.
3. Create a wallet → copy the address → fund via https://sepoliafaucet.com.
4. Send 0.001 ETH to a test address with a memo like `oracle hello 🐘`.
5. Wait ~15s for the row to flip from `pending` → `confirmed`.
6. Open the bell dropdown — the `tx_terminal` notification should be there (SSE flowing).
7. Click the ↗ on the row → Etherscan should show the memo under "Input Data → View as UTF-8".

All of that should "just work." If something's stuck, hit Step 11 (troubleshooting).

---

## Step 9 — backups

The SQLite file is at `/var/lib/vencura/vencura.db`. The block volume is durable but **the VM itself is not a backup**. A daily snapshot to Oracle Object Storage (10 GB free) is the cheap-and-cheerful path.

```bash
# Install the OCI CLI (one-time)
bash -c "$(curl -L https://raw.githubusercontent.com/oracle/oci-cli/master/scripts/install/install.sh)"
oci setup config       # follow prompts; uses your tenancy + user OCID

# Create an Object Storage bucket
oci os bucket create --name vencura-backups --compartment-id <your-compartment-ocid>

# Daily backup script
sudo tee /usr/local/bin/vencura-backup >/dev/null <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
DATE=$(date +%Y-%m-%d)
TMP=/tmp/vencura-${DATE}.db
# SQLite "VACUUM INTO" gives a consistent snapshot without locking the live DB
sudo -u vencura sqlite3 /var/lib/vencura/vencura.db "VACUUM INTO '${TMP}'"
gzip -9 ${TMP}
oci os object put --bucket-name vencura-backups --file ${TMP}.gz --name vencura-${DATE}.db.gz
rm -f ${TMP}.gz
EOF
sudo chmod +x /usr/local/bin/vencura-backup

# Daily cron at 03:00
echo "0 3 * * * root /usr/local/bin/vencura-backup" | sudo tee /etc/cron.d/vencura-backup
```

You'll need `sqlite3` installed (`sudo apt install sqlite3`) for the `VACUUM INTO` trick to work on a hot DB without locking out the running server.

For free, 10 GB of object storage holds **several years** of daily SQLite snapshots (a single take-home demo's DB is sub-MB).

---

## Step 10 — updating / redeploying

```bash
sudo -u vencura git -C /opt/vencura pull
cd /opt/vencura/service
sudo -u vencura /usr/local/go/bin/go build -trimpath -ldflags="-s -w" -o /opt/vencura/bin/vencura ./cmd/server
sudo systemctl restart vencura
sudo journalctl -u vencura -f
```

The schema migrations are embedded; they apply on startup. No separate migrate step.

If a release adds a new env var, edit `/etc/vencura/env` and restart. The koanf loader's `Validate()` will fail fast at startup with a precise error if a new required field is missing.

---

## Step 11 — troubleshooting

| Symptom | Likely cause | Fix |
|---|---|---|
| `cloudflared tunnel create` says "missing cert.pem" | You skipped `cloudflared tunnel login` | Re-run login, make sure to do it as the `vencura` user so the cert lands in the right home dir |
| Tunnel running but `https://vencura.example.com` 502s | `tunnel run` can't reach `127.0.0.1:8080` | `sudo systemctl status vencura` — is it bound to 127.0.0.1? `ss -tlnp | grep 8080` confirms |
| `/readyz` 503 | Chain RPC unreachable | Double-check `VENCURA_CHAIN__INFURA_RPC_URL`; `journalctl -u vencura` shows the RPC error |
| `go build` fails with `undefined: secp256k1_*` | CGO disabled or gcc missing | `sudo apt install build-essential`, `CGO_ENABLED=1 go build ...` |
| `A1.Flex out of capacity` at instance creation | Free tier popular in your region | Retry off-peak (US Pacific late night); or use AMD `E2.1.Micro` |
| `sudo systemctl start vencura` exits status=2 | KEK or JWT_SECRET missing/invalid | Tail the log: `journalctl -u vencura --since '1 minute ago'` — Validate() will name the missing field |
| SSE drops every few minutes through Cloudflare | Default tunnel `connectTimeout` is too aggressive | Already configured in Step 7A.5 — verify `/etc/cloudflared/config.yml` matches |
| SQLite file growing rapidly | WAL not auto-checkpointing | Add `&_pragma=wal_autocheckpoint(1000)` to `VENCURA_DATABASE__URL` |
| Out of disk on /var | SQLite WAL stuck open | `sqlite3 /var/lib/vencura/vencura.db "PRAGMA wal_checkpoint(TRUNCATE);"` |
| Forgot the KEK after a fresh deploy | Catastrophic — every wallet's key is encrypted under it | No recovery. Restore the SQLite file AND the KEK from backup together. Never lose one without the other. |

---

## Step 12 — confirm you're not being billed

A weekly habit for peace of mind:

1. Oracle Cloud → **Billing → Cost Analysis**. The graph should be flat at $0.
2. **Billing → Budgets** → create a budget with `$1/month` threshold + email alert. You'll get pinged the moment anything starts metering.
3. **Resources → Compute → Instances** — every running instance should show "Always Free Eligible" in the shape column.
4. **Resources → Storage → Block Volumes** — every volume should also say "Always Free Eligible".

If you ever see a non-zero balance, the most common culprits are: a second volume above the 200 GB combined limit, a public IP on a stopped instance (reserved IPs are paid), or an instance with a paid shape created accidentally.

---

## Step 13 — what I'd tighten with more time

These are nice-to-haves, not required:

- **Postgres instead of SQLite.** Oracle Always Free includes 2 Autonomous Databases (Postgres-compatible). Bigger lift — would need to swap the repository implementation. Tracked as Tier 3 in `SECURITY.md`.
- **OCI KMS for the master KEK.** Oracle's Vault service has a free tier. Same idea as SECURITY.md W1 / Tier 1, but instead of AWS KMS.
- **Auto-renew Cloudflare Tunnel credentials before they expire** (they don't expire short-term, but worth a cron audit).
- **Off-site backups** — Oracle Object Storage is on Oracle Cloud. For real disaster recovery, also push to a non-Oracle bucket (e.g. Backblaze B2 has 10 GB free).
- **Monitoring** — `node_exporter` + Grafana Cloud free tier gets you basic VM + service metrics without paying.

---

## TL;DR command sequence

If you just want to skim the happy path:

```bash
# On laptop
ssh-keygen -t ed25519 -f ~/.ssh/oracle_vencura

# … create Ampere A1 Flex VM in Oracle console, paste public key …

# On the VM
ssh -i ~/.ssh/oracle_vencura ubuntu@<IP>
sudo apt update && sudo apt install -y build-essential git ufw fail2ban
ARCH=$(dpkg --print-architecture)
curl -fsSL "https://go.dev/dl/go1.25.0.linux-${ARCH}.tar.gz" | sudo tar -C /usr/local -xzf -
echo 'export PATH=$PATH:/usr/local/go/bin' | sudo tee /etc/profile.d/go.sh && source /etc/profile.d/go.sh

sudo useradd --system --create-home --shell /usr/sbin/nologin vencura
sudo mkdir -p /var/lib/vencura /opt/vencura && sudo chown vencura:vencura /var/lib/vencura /opt/vencura
sudo -u vencura git clone https://github.com/patrickballarano/vencura.git /opt/vencura
cd /opt/vencura/service
sudo -u vencura /usr/local/go/bin/go build -trimpath -ldflags="-s -w" -o /opt/vencura/bin/vencura ./cmd/server

# … set /etc/vencura/env with VENCURA_* secrets (Step 5) …
# … install systemd unit (Step 6) …
# … install cloudflared + configure tunnel (Step 7A) …

sudo systemctl enable --now vencura cloudflared
```

That's it. Free forever, persistent SQLite, public HTTPS, no metered compute.
