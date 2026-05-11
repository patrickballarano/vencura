// VenCura SPA. Plain JS, JSDoc-typed for editor support without a build step.
//
// Layout: an outer multi-view router. Top header has the bell + user + logout;
// left rail (desktop) or bottom tab bar (mobile) switches the active view.
//
// Live updates: a single EventSource opens after login. Each event:
//   - bumps unread count + decorates the bell badge
//   - inserts a notification at the top of the dropdown list
//   - shows a toast
//   - kicks a refresh of the active view if it's relevant
//
// Polling fallback: feed and unread-count poll every 30s as a backstop.

const $ = (s, root = document) => root.querySelector(s);
const $$ = (s, root = document) => Array.from(root.querySelectorAll(s));

// --- token storage ---
const tokens = {
  get access()  { return localStorage.getItem("vc_access")  || ""; },
  set access(v) { v ? localStorage.setItem("vc_access", v)  : localStorage.removeItem("vc_access"); },
  get refresh() { return localStorage.getItem("vc_refresh") || ""; },
  set refresh(v){ v ? localStorage.setItem("vc_refresh", v) : localStorage.removeItem("vc_refresh"); },
};

// --- module state ---
const state = {
  me: null,            // { id, email }
  view: "feed",        // current visible view name
  wallets: [],         // [{id, name, address, is_primary, ...}]
  selectedWalletID: null,
  friends: [],         // [{user_id, email, primary_address}]
  unreadCount: 0,
  notifs: [],          // recent notifications shown in bell dropdown
  sse: null,           // EventSource
  feedPollTimer: null,
  tokensByWallet: {},  // walletID → { tokens, includeZero, fetchedAt }
  // tokenMeta accumulates address (lowercase) → {symbol,name,decimals} across
  // every wallet's /tokens fetch. Used to render tx amounts in human units.
  // Reset on logout.
  tokenMeta: {},
};

// --- API client with auto-refresh-on-401 ---
async function api(path, opts = {}, retried = false) {
  const headers = { ...(opts.headers || {}) };
  if (opts.body && !headers["Content-Type"]) headers["Content-Type"] = "application/json";
  if (tokens.access) headers["Authorization"] = "Bearer " + tokens.access;
  const res = await fetch(path, { ...opts, headers });
  if (res.status === 401 && !retried && tokens.refresh) {
    const r = await fetch("/api/v1/auth/refresh", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ refresh: tokens.refresh }),
    });
    if (r.ok) {
      const j = await r.json();
      tokens.access = j.access;
      // SSE was authed with the old token; reconnect with the new one.
      reopenSSE();
      return api(path, opts, true);
    }
    logout();
    throw new Error("session expired");
  }
  if (!res.ok) {
    let msg = "error";
    try { msg = (await res.json()).error; } catch {}
    throw new Error(msg);
  }
  if (res.status === 204) return null;
  return res.json();
}

// --- View router ---
function showView(name) {
  if (!state.me && name !== "auth") return;
  state.view = name;
  $$(".view").forEach(v => v.classList.add("hidden"));
  $("#view-" + name)?.classList.remove("hidden");
  $$(".nav-item").forEach(b => b.classList.toggle("active", b.dataset.view === name));
  // View-specific load.
  if (name === "feed") loadFeed();
  if (name === "accounts") loadAccountsView();
  if (name === "send") loadSendView();
  if (name === "friends") loadFriendsView();
}

// =================================================================
// AUTH
// =================================================================

$("#form-login").addEventListener("submit", async (e) => {
  e.preventDefault();
  const fd = new FormData(e.target);
  await doAuth("/api/v1/auth/login", {
    email: fd.get("email"), password: fd.get("password"),
  });
});

$("#btn-register").addEventListener("click", async () => {
  const fd = new FormData($("#form-login"));
  await doAuth("/api/v1/auth/register", {
    email: fd.get("email"), password: fd.get("password"),
  });
});

async function doAuth(path, body) {
  try {
    const j = await api(path, { method: "POST", body: JSON.stringify(body) });
    tokens.access = j.access; tokens.refresh = j.refresh;
    state.me = j.user;
    afterLogin();
  } catch (e) {
    setMsg("#auth-msg", e.message);
  }
}

$("#btn-logout").addEventListener("click", logout);

function logout() {
  tokens.access = ""; tokens.refresh = "";
  state.me = null;
  state.tokensByWallet = {};
  state.tokenMeta = {};
  if (state.sse) { state.sse.close(); state.sse = null; }
  if (state.feedPollTimer) clearInterval(state.feedPollTimer);
  $("#view-auth").classList.remove("hidden");
  $("#app-shell").classList.add("hidden");
}

async function bootstrap() {
  if (!tokens.access) { $("#view-auth").classList.remove("hidden"); return; }
  try {
    const me = await api("/api/v1/me");
    state.me = me.user;
    afterLogin();
  } catch {
    logout();
  }
}

function afterLogin() {
  $("#view-auth").classList.add("hidden");
  $("#app-shell").classList.remove("hidden");
  $("#who").textContent = state.me.email;
  setMsg("#auth-msg", "");
  openSSE();
  refreshUnreadCount();
  refreshFriendBadges(); // initial load
  showView("feed");
  // Prefetch ERC-20 metadata across all wallets in the background so feed
  // amounts render in human units (e.g. "1.5 USDC" instead of "1500000")
  // without waiting for the user to navigate to Accounts. ETH is fine
  // immediately because its decimals are hardcoded.
  (async () => {
    try {
      const ws = await api("/api/v1/wallets") || [];
      for (const w of ws) await loadTokens(w.id, false, false);
      if (state.view === "feed") loadFeed();
    } catch {}
  })();
  if (state.feedPollTimer) clearInterval(state.feedPollTimer);
  state.feedPollTimer = setInterval(() => {
    if (state.view === "feed") loadFeed();
    refreshUnreadCount();
  }, 30000);
}

// =================================================================
// SSE — live notifications
// =================================================================

function openSSE() {
  if (!tokens.access) return;
  if (state.sse) state.sse.close();
  state.sse = new EventSource("/api/v1/notifications/stream?access=" + encodeURIComponent(tokens.access));
  // Each kind needs its own listener since EventSource dispatches by `event:` line.
  ["friend_request_received", "friend_request_accepted", "tx_terminal", "tx_received"].forEach(kind => {
    state.sse.addEventListener(kind, (e) => {
      try {
        const n = JSON.parse(e.data);
        handleNotification(n);
      } catch (err) {
        console.warn("bad sse payload", err);
      }
    });
  });
  state.sse.onerror = () => { /* EventSource auto-reconnects */ };
}

function reopenSSE() { openSSE(); }

function handleNotification(n) {
  state.unreadCount += 1;
  state.notifs.unshift(n);
  if (state.notifs.length > 20) state.notifs.pop();
  renderUnreadBadge();
  renderNotifList();
  showToast(summarizeNotification(n));
  // View-specific refreshes.
  if (n.kind === "friend_request_received" || n.kind === "friend_request_accepted") {
    refreshFriendBadges();
    if (state.view === "friends") loadFriendsView();
    if (state.view === "feed")    loadFeed();
  }
  if (n.kind === "tx_terminal" || n.kind === "tx_received") {
    if (state.view === "accounts") loadAccountsHistory();
    if (state.view === "feed")     loadFeed();
  }
}

function summarizeNotification(n) {
  let p = {};
  try { p = JSON.parse(n.payload); } catch {}
  switch (n.kind) {
    case "friend_request_received": return `Friend request from ${p.from_email || "someone"}`;
    case "friend_request_accepted": return `${p.by_email || "Friend"} accepted your request`;
    case "tx_terminal":              return `Transaction ${p.status}: ${(p.hash || "").slice(0, 10)}…`;
    case "tx_received": {
      const sender = p.from_email || (p.from ? truncAddr(p.from) : "someone");
      const amount = formatTxAmount(p.token_address || null, p.amount);
      return `Received ${amount} from ${sender}`;
    }
    default: return n.kind;
  }
}

// =================================================================
// BELL + NOTIFICATIONS
// =================================================================

$("#btn-bell").addEventListener("click", () => {
  $("#bell-dropdown").classList.toggle("hidden");
  if (!$("#bell-dropdown").classList.contains("hidden")) loadNotifications();
});
$("#btn-mark-all").addEventListener("click", async () => {
  await api("/api/v1/notifications/read-all", { method: "POST" });
  state.unreadCount = 0;
  state.notifs.forEach(n => n.read_at = new Date().toISOString());
  renderUnreadBadge(); renderNotifList();
});
document.addEventListener("click", (e) => {
  // close dropdown if click outside
  if (!$("#bell-dropdown").contains(e.target) && !$("#btn-bell").contains(e.target)) {
    $("#bell-dropdown").classList.add("hidden");
  }
});

async function loadNotifications() {
  const j = await api("/api/v1/notifications?limit=20");
  state.notifs = j.items || [];
  state.unreadCount = j.unread_count || 0;
  renderUnreadBadge(); renderNotifList();
}

async function refreshUnreadCount() {
  try {
    const j = await api("/api/v1/notifications?limit=1");
    state.unreadCount = j.unread_count || 0;
    renderUnreadBadge();
  } catch {}
}

function renderUnreadBadge() {
  const el = $("#unread-count");
  if (state.unreadCount > 0) {
    el.textContent = state.unreadCount > 99 ? "99+" : state.unreadCount;
    el.classList.remove("hidden");
  } else {
    el.classList.add("hidden");
  }
}

function renderNotifList() {
  const ul = $("#notif-list");
  ul.innerHTML = "";
  if (state.notifs.length === 0) {
    $("#notif-empty").classList.remove("hidden");
    return;
  }
  $("#notif-empty").classList.add("hidden");
  for (const n of state.notifs) {
    const li = document.createElement("li");
    if (!n.read_at) li.classList.add("unread");
    li.innerHTML = `${escapeHtml(summarizeNotification(n))}<time>${timeAgo(n.created_at)}</time>`;
    li.addEventListener("click", async () => {
      if (!n.read_at) {
        try {
          await api("/api/v1/notifications/" + n.id + "/read", { method: "POST" });
          n.read_at = new Date().toISOString();
          state.unreadCount = Math.max(0, state.unreadCount - 1);
          renderUnreadBadge(); renderNotifList();
        } catch {}
      }
      navigateForNotification(n);
    });
    ul.appendChild(li);
  }
}

function navigateForNotification(n) {
  $("#bell-dropdown").classList.add("hidden");
  if (n.kind === "friend_request_received" || n.kind === "friend_request_accepted") {
    showView("friends");
  } else if (n.kind === "tx_terminal" || n.kind === "tx_received") {
    showView("accounts");
  }
}

// =================================================================
// FEED
// =================================================================

async function loadFeed() {
  try {
    const j = await api("/api/v1/feed?limit=30");
    renderFeed(j.items || []);
  } catch (e) {
    console.warn(e);
  }
}

function renderFeed(items) {
  const ul = $("#feed-list");
  ul.innerHTML = "";
  if (items.length === 0) { $("#feed-empty").classList.remove("hidden"); return; }
  $("#feed-empty").classList.add("hidden");
  for (const it of items) {
    const li = document.createElement("li");
    li.className = "feed-item";
    const initials = (it.actor_email || "?").slice(0, 2).toUpperCase();
    const recipient = it.recipient_email
      ? `<strong>${escapeHtml(it.recipient_email)}</strong>`
      : formatAddressCell(it.to);
    // Server hides wallet_name on entries where the viewer isn't the actor —
    // your own wallet labels are private to you. Only show the segment when
    // the API actually returned one.
    const metaParts = [];
    if (it.wallet_name) metaParts.push(escapeHtml(it.wallet_name));
    metaParts.push(timeAgo(it.created_at));
    metaParts.push(formatHashCell(it.hash));
    li.innerHTML = `
      <div class="feed-avatar">${escapeHtml(initials)}</div>
      <div class="feed-line">
        <strong>${escapeHtml(it.actor_email)}</strong>
        ${verbForKind(it.kind)}
        ${recipient}
        ${formatMemoLine(it.memo, it.memo_on_chain)}
        <div class="feed-meta">${metaParts.join(" · ")}</div>
      </div>
      <div class="feed-amount">${escapeHtml(formatTxAmount(it.token_address, it.amount))}</div>
    `;
    ul.appendChild(li);
  }
}

function verbForKind(kind) {
  if (kind === "friend")   return "sent to";
  if (kind === "internal") return "moved between wallets to";
  return "sent to";
}

// =================================================================
// ACCOUNTS
// =================================================================

async function loadAccountsView() {
  try {
    state.wallets = await api("/api/v1/wallets") || [];
  } catch (e) { console.warn(e); state.wallets = []; }

  // Default selection: primary, else first, else nothing.
  if (!state.selectedWalletID || !state.wallets.find(w => w.id === state.selectedWalletID)) {
    const pri = state.wallets.find(w => w.is_primary);
    state.selectedWalletID = (pri || state.wallets[0])?.id || null;
  }

  // Populate the wallet selector + the internal-transfer destination dropdown.
  const sel = $("#acc-select");
  sel.innerHTML = "";
  for (const w of state.wallets) {
    const opt = document.createElement("option");
    opt.value = w.id;
    opt.textContent = (w.is_primary ? "★ " : "") + w.name + " — " + truncAddr(w.address);
    sel.appendChild(opt);
  }
  if (state.selectedWalletID) sel.value = state.selectedWalletID;
  renderAccountsDetail();
}

$("#acc-select").addEventListener("change", (e) => {
  state.selectedWalletID = e.target.value;
  renderAccountsDetail();
});

$("#btn-acc-create").addEventListener("click", async () => {
  const name = prompt("Wallet name?", "savings");
  if (!name) return;
  await api("/api/v1/wallets", { method: "POST", body: JSON.stringify({ name }) });
  await loadAccountsView();
});

$("#btn-acc-set-primary").addEventListener("click", async () => {
  if (!state.selectedWalletID) return;
  await api("/api/v1/wallets/" + state.selectedWalletID + "/primary", { method: "POST" });
  await loadAccountsView();
});

$("#btn-acc-copy").addEventListener("click", () => {
  const w = currentWallet();
  if (w) navigator.clipboard.writeText(w.address);
});

$("#acc-token-select").addEventListener("change", () => {
  renderAccountsBalanceFromCache();
});
$("#acc-show-zero").addEventListener("change", async () => {
  const w = currentWallet(); if (!w) return;
  await loadTokens(w.id, $("#acc-show-zero").checked);
  populateAccountTokenSelect(w.id);
  renderAccountsBalanceFromCache();
});
$("#btn-acc-refresh-tokens").addEventListener("click", async () => {
  const w = currentWallet(); if (!w) return;
  // Force-refresh: drop client cache AND tell the server to bypass its
  // per-wallet TTL so a freshly-arrived deposit shows up immediately.
  delete state.tokensByWallet[w.id];
  await loadTokens(w.id, $("#acc-show-zero").checked, /*refresh=*/true);
  populateAccountTokenSelect(w.id);
  populateInternalTransferTokenSelect(w.id);
  renderAccountsBalanceFromCache();
});

$("#form-sign").addEventListener("submit", async (e) => {
  e.preventDefault();
  const w = currentWallet(); if (!w) return;
  const fd = new FormData(e.target);
  try {
    const r = await api("/api/v1/wallets/" + w.id + "/sign", {
      method: "POST", body: JSON.stringify({ message: fd.get("message") }),
    });
    $("#sign-out").textContent = JSON.stringify(r, null, 2);
  } catch (err) {
    $("#sign-out").textContent = "Error: " + err.message;
  }
});

$("#form-internal").addEventListener("submit", async (e) => {
  e.preventDefault();
  const w = currentWallet(); if (!w) return;
  const fd = new FormData(e.target);
  const tok = pickedToken($("#internal-token-select"));
  const conv = toSmallestUnit(fd.get("amount"), tok.decimals);
  if (!conv.ok) { alert("Amount: " + conv.error); return; }
  const memo = pickMemo(fd.get("memo"));
  if (memo === null) { alert("Memo too long (256-byte cap)."); return; }
  try {
    await api("/api/v1/wallets/" + w.id + "/internal-transfer", {
      method: "POST",
      body: JSON.stringify({
        to_wallet_id: fd.get("to_wallet_id"),
        amount: conv.value,
        token: tok.value || undefined,
        visibility: fd.get("visibility") || undefined,
        memo: memo || undefined,
      }),
    });
    e.target.reset();
    await loadAccountsHistory();
  } catch (err) { alert("Transfer failed: " + err.message); }
});

$("#btn-acc-refresh-history").addEventListener("click", loadAccountsHistory);

function currentWallet() {
  return state.wallets.find(w => w.id === state.selectedWalletID) || null;
}

async function renderAccountsDetail() {
  const w = currentWallet();
  if (!w) {
    $("#acc-address").textContent = "—";
    $("#acc-balance").textContent = "—";
    $("#acc-primary-flag").classList.add("hidden");
    $("#btn-acc-set-primary").classList.add("hidden");
    return;
  }
  $("#acc-address").textContent = w.address;
  $("#acc-primary-flag").classList.toggle("hidden", !w.is_primary);
  $("#btn-acc-set-primary").classList.toggle("hidden", w.is_primary);

  // Populate "move to my other wallet" select.
  const dest = $("#form-internal select[name=to_wallet_id]");
  dest.innerHTML = "";
  for (const other of state.wallets) {
    if (other.id === w.id) continue;
    const opt = document.createElement("option");
    opt.value = other.id;
    opt.textContent = other.name + " — " + truncAddr(other.address);
    dest.appendChild(opt);
  }

  // Token selectors + balance.
  await loadTokens(w.id, $("#acc-show-zero").checked);
  populateAccountTokenSelect(w.id);
  populateInternalTransferTokenSelect(w.id);
  renderAccountsBalanceFromCache();
  loadAccountsHistory();
}

// =================================================================
// TOKENS — shared loader + select populators
// =================================================================

// loadTokens fetches /tokens for the wallet and caches it. Populates ETH
// (always-first) plus every detected ERC-20. Pass refresh=true to bypass
// the SERVER cache as well as the client cache (used by the manual refresh
// button after a deposit lands).
async function loadTokens(walletID, includeZero = false, refresh = false) {
  try {
    const params = new URLSearchParams();
    if (includeZero) params.set("include_zero", "true");
    if (refresh) params.set("refresh", "true");
    const q = params.toString() ? "?" + params.toString() : "";
    const erc20s = await api("/api/v1/wallets/" + walletID + "/tokens" + q) || [];
    state.tokensByWallet[walletID] = {
      tokens: erc20s, includeZero, fetchedAt: Date.now(),
    };
    // Accumulate metadata so we can render historical amounts even after the
    // user empties out a token (it'd be filtered from later /tokens calls).
    for (const t of erc20s) {
      state.tokenMeta[t.address.toLowerCase()] = {
        symbol: t.symbol, name: t.name, decimals: t.decimals,
      };
    }
  } catch (e) {
    console.warn("loadTokens", e);
    state.tokensByWallet[walletID] = { tokens: [], includeZero, fetchedAt: Date.now() };
  }
}

// formatTxAmount returns "X SYMBOL" with decimals correctly placed.
//   - tokenAddr null/empty → native ETH (18 decimals)
//   - tokenAddr in tokenMeta → use cached symbol/decimals
//   - tokenAddr not yet seen → fall back to raw amount + truncated address
//
// The fallback only triggers for tokens we've never had in any of our
// wallets — typical case is a friend's tx in the feed involving a token
// we don't hold. The raw display is correct, just less readable.
function formatTxAmount(tokenAddr, rawAmount) {
  if (!tokenAddr) {
    return formatAmount(rawAmount, 18) + " ETH";
  }
  const meta = state.tokenMeta[String(tokenAddr).toLowerCase()];
  if (meta) {
    return formatAmount(rawAmount, meta.decimals) + " " + meta.symbol;
  }
  return rawAmount + " (" + truncAddr(tokenAddr) + ")";
}

// tokenOptionsForWallet returns the [{value, label, decimals, symbol, amount}]
// list for dropdowns. Always includes ETH first, then detected tokens.
function tokenOptionsForWallet(walletID) {
  const cached = state.tokensByWallet[walletID];
  const erc20s = cached?.tokens || [];
  const native = {
    value: "", symbol: "ETH", name: "Ether",
    decimals: 18, amount: null,
    label: "ETH (native)",
  };
  const opts = [native];
  for (const t of erc20s) {
    const human = t.amount ? formatAmount(t.amount, t.decimals) : "—";
    opts.push({
      value: t.address, symbol: t.symbol, name: t.name,
      decimals: t.decimals, amount: t.amount,
      label: `${t.symbol} — ${t.name} (${human})`,
    });
  }
  return opts;
}

function fillSelect(selectEl, opts, currentValue) {
  if (!selectEl) return;
  const previous = currentValue ?? selectEl.value ?? "";
  selectEl.innerHTML = "";
  for (const o of opts) {
    const optEl = document.createElement("option");
    optEl.value = o.value;
    optEl.textContent = o.label;
    optEl.dataset.decimals = String(o.decimals ?? 18);
    optEl.dataset.symbol = o.symbol || "";
    selectEl.appendChild(optEl);
  }
  if (opts.some(o => o.value === previous)) selectEl.value = previous;
}

function populateAccountTokenSelect(walletID) {
  const opts = tokenOptionsForWallet(walletID);
  fillSelect($("#acc-token-select"), opts);
}

function populateInternalTransferTokenSelect(walletID) {
  const opts = tokenOptionsForWallet(walletID);
  fillSelect($("#internal-token-select"), opts);
}

function populateSendTokenSelect(walletID) {
  const opts = tokenOptionsForWallet(walletID);
  fillSelect($("#send-token-select"), opts);
}

// renderAccountsBalanceFromCache reads the picked token's balance from the
// cache so the displayed number matches the dropdown without an extra fetch.
async function renderAccountsBalanceFromCache() {
  const w = currentWallet(); if (!w) return;
  const sel = $("#acc-token-select");
  const value = sel.value;
  const opts = tokenOptionsForWallet(w.id);
  const picked = opts.find(o => o.value === value) || opts[0];

  if (!picked.value) {
    // ETH — fetch live native balance.
    try {
      const b = await api("/api/v1/wallets/" + w.id + "/balance");
      $("#acc-balance").textContent = formatAmount(b.amount, b.decimals) + " " + b.symbol;
    } catch {
      $("#acc-balance").textContent = "error";
    }
    return;
  }
  if (picked.amount == null) {
    $("#acc-balance").textContent = "—";
    return;
  }
  $("#acc-balance").textContent = formatAmount(picked.amount, picked.decimals) + " " + picked.symbol;
}

async function loadAccountsHistory() {
  const w = currentWallet(); if (!w) return;
  const j = await api("/api/v1/wallets/" + w.id + "/transactions?limit=20");
  const tbody = $("#acc-tx-tbody");
  tbody.innerHTML = "";
  for (const t of (j.items || [])) {
    const tr = document.createElement("tr");
    tr.innerHTML = `
      <td data-label="Hash">${formatHashCell(t.hash)}</td>
      <td data-label="Kind">${escapeHtml(t.kind)}</td>
      <td data-label="From">${formatAddressCell(t.from)}</td>
      <td data-label="To">${formatAddressCell(t.to)}</td>
      <td data-label="Amount">${escapeHtml(formatTxAmount(t.token_address, t.amount))}</td>
      <td data-label="Memo">${formatMemoCell(t.memo, t.memo_on_chain)}</td>
      <td data-label="Status">${escapeHtml(t.status)}</td>
      <td data-label="Block">${t.block_number ?? ""}</td>
    `;
    tbody.appendChild(tr);
  }
}

// =================================================================
// SEND
// =================================================================

let sendMode = "friend"; // "friend" | "address"

async function loadSendView() {
  // Refresh wallets and friends.
  try { state.wallets = await api("/api/v1/wallets") || []; } catch {}
  try { state.friends = await api("/api/v1/friends") || []; } catch {}

  // From-wallet selector defaults to primary.
  const from = $("#form-send select[name=from_wallet_id]");
  from.innerHTML = "";
  for (const w of state.wallets) {
    const opt = document.createElement("option");
    opt.value = w.id;
    opt.textContent = (w.is_primary ? "★ " : "") + w.name + " — " + truncAddr(w.address);
    from.appendChild(opt);
  }
  const pri = state.wallets.find(w => w.is_primary);
  if (pri) from.value = pri.id;

  // Friend select.
  const friendSel = $("#form-send select[name=friend_user_id]");
  friendSel.innerHTML = "";
  for (const f of state.friends) {
    const opt = document.createElement("option");
    opt.value = f.user_id;
    opt.textContent = f.email + (f.primary_address ? " — " + truncAddr(f.primary_address) : " (no wallet)");
    friendSel.appendChild(opt);
  }
  updateFriendPreview();

  // Token select for the selected from-wallet.
  await refreshSendTokensForCurrentWallet();
}

async function refreshSendTokensForCurrentWallet() {
  const wid = $("#form-send select[name=from_wallet_id]").value;
  if (!wid) return;
  await loadTokens(wid, false);
  populateSendTokenSelect(wid);
}

$("#form-send select[name=from_wallet_id]").addEventListener("change",
  refreshSendTokensForCurrentWallet);

$$(".tabs .tab").forEach(b => {
  b.addEventListener("click", () => {
    sendMode = b.dataset.mode;
    $$(".tabs .tab").forEach(x => x.classList.toggle("active", x === b));
    $("#send-mode-friend").classList.toggle("hidden", sendMode !== "friend");
    $("#send-mode-address").classList.toggle("hidden", sendMode !== "address");
  });
});

$("#form-send select[name=friend_user_id]").addEventListener("change", updateFriendPreview);

function updateFriendPreview() {
  const sel = $("#form-send select[name=friend_user_id]");
  const f = state.friends.find(x => x.user_id === sel.value);
  if (!f) { $("#send-friend-preview").textContent = ""; return; }
  $("#send-friend-preview").textContent = f.primary_address
    ? "→ " + f.primary_address
    : "Friend has no wallet yet — send will fail.";
}

$("#form-send").addEventListener("submit", async (e) => {
  e.preventDefault();
  const fd = new FormData(e.target);
  const fromWallet = fd.get("from_wallet_id");
  const tok = pickedToken($("#send-token-select"));
  const conv = toSmallestUnit(fd.get("amount"), tok.decimals);
  if (!conv.ok) { setMsg("#send-msg", "Amount: " + conv.error); return; }
  const amount = conv.value;
  const token = tok.value || undefined;
  const visibility = fd.get("visibility") || undefined;
  const memo = pickMemo(fd.get("memo"));
  if (memo === null) { setMsg("#send-msg", "Memo too long (256-byte cap)."); return; }
  setMsg("#send-msg", "");
  try {
    if (sendMode === "friend") {
      const friendUserID = fd.get("friend_user_id");
      await api("/api/v1/wallets/" + fromWallet + "/send-to-friend", {
        method: "POST",
        body: JSON.stringify({ friend_user_id: friendUserID, amount, token, visibility, memo: memo || undefined }),
      });
    } else {
      const to = fd.get("to");
      await api("/api/v1/wallets/" + fromWallet + "/send", {
        method: "POST",
        body: JSON.stringify({ to, amount, token, visibility, memo: memo || undefined }),
      });
    }
    setMsg("#send-msg", "Sent — track on Feed once confirmed.", true);
    e.target.reset();
    // Re-populate the from-select since reset() clears it.
    await refreshSendTokensForCurrentWallet();
    if (sendMode === "friend") {
      $("#form-send select[name=friend_user_id]").value = state.friends[0]?.user_id || "";
      updateFriendPreview();
    }
  } catch (err) {
    setMsg("#send-msg", err.message);
  }
});

// =================================================================
// FRIENDS
// =================================================================

async function loadFriendsView() {
  // Load all sections in parallel.
  const [friends, incoming, outgoing] = await Promise.all([
    api("/api/v1/friends").catch(() => []),
    api("/api/v1/friends/requests?direction=incoming").catch(() => []),
    api("/api/v1/friends/requests?direction=outgoing").catch(() => []),
  ]);
  state.friends = friends || [];
  renderPeopleList("#list-friends", state.friends.map(f => ({
    id: f.user_id, email: f.email, sub: f.primary_address ? truncAddr(f.primary_address) : "(no wallet)",
    actions: [{ label: "Unfriend", danger: true, onClick: async () => {
      await api("/api/v1/friends/" + f.user_id, { method: "DELETE" });
      loadFriendsView(); refreshFriendBadges();
    }}],
  })));
  renderPeopleList("#list-incoming", (incoming || []).map(r => ({
    id: r.other_user_id, email: r.email, sub: timeAgo(r.created_at),
    actions: [
      { label: "Accept", onClick: async () => {
        await api("/api/v1/friends/requests/" + r.other_user_id + "/accept", { method: "POST" });
        loadFriendsView(); refreshFriendBadges();
      }},
      { label: "Decline", onClick: async () => {
        await api("/api/v1/friends/requests/" + r.other_user_id + "/decline", { method: "POST" });
        loadFriendsView(); refreshFriendBadges();
      }},
    ],
  })));
  $("#incoming-count").textContent = (incoming?.length || 0) ? `(${incoming.length})` : "";
  renderPeopleList("#list-outgoing", (outgoing || []).map(r => ({
    id: r.other_user_id, email: r.email, sub: timeAgo(r.created_at),
    actions: [{ label: "Cancel", danger: true, onClick: async () => {
      await api("/api/v1/friends/requests/" + r.other_user_id, { method: "DELETE" });
      loadFriendsView();
    }}],
  })));
  refreshFriendBadges(incoming?.length || 0);
}

$("#form-find").addEventListener("submit", async (e) => {
  e.preventDefault();
  const fd = new FormData(e.target);
  const email = fd.get("email");
  const out = $("#find-result");
  out.textContent = "searching…";
  try {
    const u = await api("/api/v1/users/search?email=" + encodeURIComponent(email));
    out.innerHTML = "";
    const wrap = document.createElement("div");
    wrap.className = "row";
    const span = document.createElement("span");
    span.textContent = u.email;
    const btn = document.createElement("button");
    btn.textContent = "Send request";
    btn.addEventListener("click", async () => {
      try {
        await api("/api/v1/friends/requests", {
          method: "POST", body: JSON.stringify({ email: u.email }),
        });
        out.textContent = "Request sent.";
        loadFriendsView();
      } catch (err) {
        out.textContent = "Error: " + err.message;
      }
    });
    wrap.append(span, btn);
    out.appendChild(wrap);
  } catch (err) {
    out.textContent = "No user with that email.";
  }
});

function renderPeopleList(sel, rows) {
  const ul = $(sel);
  ul.innerHTML = "";
  for (const r of rows) {
    const li = document.createElement("li");
    li.innerHTML = `<div><strong>${escapeHtml(r.email)}</strong><br><span class="muted small">${escapeHtml(r.sub)}</span></div>`;
    const actions = document.createElement("div");
    actions.className = "actions";
    for (const a of (r.actions || [])) {
      const b = document.createElement("button");
      b.className = a.danger ? "" : "text-btn";
      b.textContent = a.label;
      b.addEventListener("click", async () => {
        try { await a.onClick(); } catch (e) { alert(e.message); }
      });
      actions.appendChild(b);
    }
    li.appendChild(actions);
    ul.appendChild(li);
  }
}

async function refreshFriendBadges(forceCount) {
  let n;
  if (typeof forceCount === "number") n = forceCount;
  else {
    try {
      const incoming = await api("/api/v1/friends/requests?direction=incoming");
      n = (incoming || []).length;
    } catch { return; }
  }
  for (const id of ["friends-badge-rail", "friends-badge-bottom"]) {
    const el = $("#" + id);
    if (!el) continue;
    if (n > 0) { el.textContent = n > 99 ? "99+" : n; el.classList.remove("hidden"); }
    else { el.classList.add("hidden"); }
  }
}

// =================================================================
// NAV WIRING (left rail + bottom tabs)
// =================================================================

$$(".nav-item").forEach(b => {
  b.addEventListener("click", () => showView(b.dataset.view));
});

// =================================================================
// HELPERS
// =================================================================

function setMsg(sel, text, ok = false) {
  const el = $(sel);
  if (!el) return;
  el.textContent = text || "";
  el.classList.toggle("ok", ok);
}

function showToast(text) {
  const t = document.createElement("div");
  t.className = "toast";
  t.textContent = text;
  $("#toast-container").appendChild(t);
  setTimeout(() => t.remove(), 4000);
}

function truncAddr(s) {
  if (!s) return "";
  if (s.length <= 14) return s;
  return s.slice(0, 8) + "…" + s.slice(-4);
}

// Etherscan explorer URLs. Hardcoded to Sepolia since the backend's
// ETHERSCAN_CHAIN_ID also defaults to Sepolia. Multi-chain is a v4 concern.
const ETHERSCAN_BASE = "https://sepolia.etherscan.io";
const etherscanTxURL   = (h) => `${ETHERSCAN_BASE}/tx/${encodeURIComponent(h)}`;
const etherscanAddrURL = (a) => `${ETHERSCAN_BASE}/address/${encodeURIComponent(a)}`;

// formatHashCell renders <code>truncated</code> + copy + "open in etherscan"
// as inline icon buttons. The buttons capture clicks via a delegated handler
// (see initIconActions below) so we don't bind one listener per row.
function formatHashCell(hash) {
  if (!hash) return "";
  const t = escapeHtml(truncAddr(hash));
  const full = escapeHtml(hash);
  const url = escapeHtml(etherscanTxURL(hash));
  return (
    `<code>${t}</code>` +
    ` <button class="icon-inline" data-copy="${full}" title="Copy">📋</button>` +
    ` <a class="icon-inline" href="${url}" target="_blank" rel="noopener" title="Open on Etherscan">↗</a>`
  );
}

// formatAddressCell mirrors formatHashCell but points the open-link at
// /address/ rather than /tx/.
function formatAddressCell(addr) {
  if (!addr) return "";
  const t = escapeHtml(truncAddr(addr));
  const full = escapeHtml(addr);
  const url = escapeHtml(etherscanAddrURL(addr));
  return (
    `<code>${t}</code>` +
    ` <button class="icon-inline" data-copy="${full}" title="Copy">📋</button>` +
    ` <a class="icon-inline" href="${url}" target="_blank" rel="noopener" title="Open on Etherscan">↗</a>`
  );
}

// Single delegated copy handler; bound once at startup.
function initIconActions() {
  document.addEventListener("click", (e) => {
    const btn = e.target.closest("button.icon-inline[data-copy]");
    if (!btn) return;
    const text = btn.dataset.copy;
    if (!text) return;
    navigator.clipboard.writeText(text).then(() => {
      const original = btn.textContent;
      btn.textContent = "✓";
      setTimeout(() => { btn.textContent = original; }, 900);
    }).catch(() => {});
  });
}

function timeAgo(iso) {
  if (!iso) return "";
  const ms = Date.now() - new Date(iso).getTime();
  const s = Math.floor(ms / 1000);
  if (s < 60)   return s + "s";
  const m = Math.floor(s / 60);  if (m < 60) return m + "m";
  const h = Math.floor(m / 60);  if (h < 48) return h + "h";
  const d = Math.floor(h / 24);  return d + "d";
}

function escapeHtml(s) {
  return String(s ?? "").replace(/[&<>"']/g, c => ({
    "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;",
  }[c]));
}

// toSmallestUnit converts a human-readable decimal string (e.g. "1.5") to a
// smallest-unit decimal-string-of-an-integer (e.g. "1500000" with decimals=6).
// Returns { ok: false, error: string } on validation failure so the caller
// can surface the message inline rather than silently sending garbage.
function toSmallestUnit(raw, decimals) {
  const s = (raw || "").trim();
  if (s === "") return { ok: false, error: "amount required" };
  if (s.startsWith("-")) return { ok: false, error: "amount must be non-negative" };
  if ((s.match(/\./g) || []).length > 1) {
    return { ok: false, error: "amount must have at most one decimal point" };
  }
  const [whole = "0", frac = ""] = s.split(".");
  if (s.includes(".") && frac === "") return { ok: false, error: "missing fractional digits" };
  if (!/^\d*$/.test(whole) || !/^\d*$/.test(frac)) {
    return { ok: false, error: "amount must be a decimal number" };
  }
  if (frac.length > decimals) {
    return { ok: false, error: `too many fractional digits (max ${decimals})` };
  }
  const padded = frac + "0".repeat(decimals - frac.length);
  const combined = (whole + padded).replace(/^0+/, "") || "0";
  return { ok: true, value: combined };
}

// pickedToken returns the metadata for the currently-selected option in a
// token <select>. Decimals comes from the dataset attribute we set when
// populating the dropdown.
function pickedToken(selectEl) {
  if (!selectEl) return { value: "", decimals: 18, symbol: "ETH" };
  const opt = selectEl.options[selectEl.selectedIndex] || null;
  return {
    value: selectEl.value || "",
    decimals: opt ? Number(opt.dataset.decimals || 18) : 18,
    symbol: opt ? opt.dataset.symbol || "" : "",
  };
}

// pickMemo trims whitespace and enforces the 256-byte cap (the same limit the
// server enforces). Returns the cleaned string, "" for empty, or null when
// the memo would exceed the cap so callers can surface a UI error before
// firing a request that's guaranteed to 400.
function pickMemo(raw) {
  const s = (raw || "").trim();
  if (s === "") return "";
  if (new TextEncoder().encode(s).length > 256) return null;
  return s;
}

// formatMemoLine renders the memo + on-chain/saved badge as a sub-line under
// the amount in a feed card. Returns "" when there's no memo to show.
function formatMemoLine(memo, onChain) {
  if (!memo) return "";
  return `<div class="memo-line"><em>${escapeHtml(memo)}</em> ${formatMemoBadge(onChain)}</div>`;
}

// formatMemoCell renders the memo for the wallet-history table column —
// inline (no wrapper div) so the cell layout stays compact.
function formatMemoCell(memo, onChain) {
  if (!memo) return "";
  return `<em>${escapeHtml(memo)}</em> ${formatMemoBadge(onChain)}`;
}

function formatMemoBadge(onChain) {
  if (onChain) {
    return `<span class="memo-badge on-chain" title="Memo embedded in tx.Data — visible on Etherscan via Input Data → View as UTF-8.">📎 on-chain</span>`;
  }
  return `<span class="memo-badge saved" title="Memo saved by VenCura but not embedded on-chain (the destination contract rejected the trailing bytes during simulation).">📎 saved</span>`;
}

function formatAmount(raw, decimals) {
  if (!raw) return "0";
  if (!decimals) return raw;
  try {
    const n = BigInt(raw);
    const div = 10n ** BigInt(decimals);
    const whole = n / div;
    const frac = n % div;
    if (frac === 0n) return whole.toString();
    let f = frac.toString().padStart(decimals, "0").slice(0, 6).replace(/0+$/, "");
    return f.length ? `${whole}.${f}` : whole.toString();
  } catch { return raw; }
}

initIconActions();
bootstrap();
