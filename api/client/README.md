# VenCura Go SDK

Ergonomic Go client for the VenCura API. Wraps the OpenAPI-generated typed client (`github.com/patrickballarano/vencura/api`) with auth handling, automatic token refresh, sentinel error mapping, an SSE consumer for the notification stream, and a `WaitForTx` polling helper for the sync-submit / async-confirm transaction lifecycle.

## Install

```bash
go get github.com/patrickballarano/vencura/api@latest
```

Then import the SDK sub-package:

```go
import vencura "github.com/patrickballarano/vencura/api/client"
```

## Quick start

```go
package main

import (
    "context"
    "fmt"
    "log"

    vencura "github.com/patrickballarano/vencura/api/client"
)

func main() {
    ctx := context.Background()
    cli, err := vencura.New("https://vencura.example.com/api/v1")
    if err != nil { log.Fatal(err) }

    // Register attaches the session to the client automatically.
    if _, err := cli.Register(ctx, "alice@example.com", "password1234"); err != nil {
        log.Fatal(err)
    }

    w, err := cli.CreateWallet(ctx, "main")
    if err != nil { log.Fatal(err) }
    fmt.Println("send ETH to:", w.Address)

    // After funding via a faucet:
    res, err := cli.Send(ctx, w.Id, vencura.SendOpts{
        To:     "0x000000000000000000000000000000000000beef",
        Amount: "1000",
        Memo:   "first send 🚀",
    })
    if err != nil { log.Fatal(err) }

    // Sync-submit / async-confirm — wait for terminal status.
    tx, err := cli.WaitForTx(ctx, res.TxHash, vencura.WaitOpts{})
    if err != nil { log.Fatal(err) }
    fmt.Printf("confirmed in block %d\n", *tx.BlockNumber)
}
```

## Authentication

| Method | What it does |
|---|---|
| `Register(ctx, email, password)` | Creates a new account + attaches a session. |
| `Login(ctx, email, password)` | Exchanges credentials for tokens + attaches a session. |
| `Refresh(ctx)` | Manually rotates the access token (rarely needed — the SDK does it automatically on 401). |
| `Logout()` | Clears the local session. Server-side revocation isn't implemented today (see SECURITY.md W8). |
| `Me(ctx)` | Returns the current authenticated user. |
| `SetSession(*Session)` | Restores a persisted session. |
| `Session()` | Returns a snapshot of the current credentials. |

**Auto-refresh.** A custom `http.RoundTripper` watches for 401, calls `/auth/refresh`, and retries the original request once. Transparent to callers. If the refresh token is also expired or rotated, the session is cleared and the call returns `ErrSessionExpired`.

**Persistence.** `Session.SaveTo(path)` writes the JSON to disk (mode 0600); `client.LoadSession(path)` reads it back. Pair with `Client.SetSession` for a "remember-me" CLI flow.

## Wallets

| Method | Returns |
|---|---|
| `CreateWallet(ctx, name)` | `*api.Wallet` — name optional |
| `ListWallets(ctx)` | `[]api.Wallet` |
| `GetWallet(ctx, walletID)` | `*api.Wallet` |
| `SetPrimaryWallet(ctx, walletID)` | error |
| `WalletBalance(ctx, walletID, tokenAddr)` | `*api.Balance` — pass `""` for native ETH |
| `ListWalletTokens(ctx, walletID, opts)` | `[]api.DetectedTokenBalance` |
| `SignMessage(ctx, walletID, message)` | `(signatureBytes, address, error)` |

## Transactions

| Method | Notes |
|---|---|
| `Send(ctx, walletID, SendOpts)` | Generic send (native or ERC-20). |
| `SendToFriend(ctx, walletID, friendUserID, SendOpts)` | Server resolves friend's primary wallet. |
| `InternalTransfer(ctx, fromWalletID, toWalletID, SendOpts)` | Move between your own wallets. |
| `GetTx(ctx, hash)` | Current status by hash. |
| `ListWalletTxs(ctx, walletID, opts)` | Cursor-paginated history. |
| `WaitForTx(ctx, hash, WaitOpts)` | Polls until `confirmed` / `failed` / `dropped`. Returns `ErrChainRejected` on non-confirmed terminal status. |

`SendOpts.Amount` is a smallest-unit decimal string (wei for ETH). The SDK does not parse `"1.5 ETH"` — that's a follow-up.

`SendOpts.Memo` is optional, ≤256 UTF-8 bytes. Embedded in `tx.Data` on-chain when possible (always for native; for ERC-20 the server pre-flights via `eth_call` and falls back to off-chain-only persistence if the destination contract rejects trailing bytes).

## Friends & feed

| Method | Returns |
|---|---|
| `SearchUser(ctx, email)` | `*api.User` (excludes self) |
| `RequestFriendship(ctx, email)` | `*api.FriendshipStatus` — auto-accepts on mutual pending |
| `ListFriendRequests(ctx, dir)` | `[]api.FriendRequest` — `FriendIncoming` or `FriendOutgoing` |
| `AcceptFriendRequest(ctx, otherUserID)` | `*api.FriendshipStatus` |
| `DeclineFriendRequest(ctx, otherUserID)` | error |
| `CancelFriendRequest(ctx, otherUserID)` | error |
| `ListFriends(ctx)` | `[]api.Friend` |
| `Unfriend(ctx, otherUserID)` | error |
| `GetFeed(ctx, FeedOpts)` | `*api.FeedPage` (one page) |
| `IterFeed(ctx, FeedOpts)` | Iterator that drains all pages lazily |

## Notifications

| Method | Notes |
|---|---|
| `ListNotifications(ctx, opts)` | Persisted notifications, newest first. |
| `MarkNotificationRead(ctx, id)` | Mark one. |
| `MarkAllNotificationsRead(ctx)` | Mark all unread. |
| `SubscribeNotifications(ctx, SubscribeOpts)` | Returns `<-chan Event`. Auto-reconnects with backoff. |

Each `Event` has a `Kind` (`EventTxTerminal`, `EventTxReceived`, `EventFriendRequestReceived`, `EventFriendRequestAccepted`) and exactly one typed payload field populated. Unknown kinds (added server-side after the SDK was built) leave all typed fields nil but populate `Event.Raw` for forward-compat.

## Errors

All errors wrap one of these sentinels:

```go
ErrUnauthorized
ErrSessionExpired      // refresh failed; re-login required
ErrForbidden
ErrNotFound
ErrConflict
ErrInvalid
ErrChainRejected
ErrFriendHasNoWallet
ErrNoSession           // method called before Login/Register/SetSession
ErrTimeout             // WaitForTx deadline expired
```

The concrete error type is `*client.APIError`:

```go
type APIError struct {
    Op         string // SDK method name
    StatusCode int    // HTTP status
    Message    string // server's {"error": "..."} body
}
```

Pattern:

```go
if _, err := cli.Send(ctx, walletID, opts); err != nil {
    switch {
    case errors.Is(err, vencura.ErrChainRejected):
        var ae *vencura.APIError
        errors.As(err, &ae)
        log.Printf("chain rejected: %s", ae.Message)
    case errors.Is(err, vencura.ErrInvalid):
        // …
    }
}
```

## Options

```go
cli, _ := vencura.New(url,
    vencura.WithHTTPClient(&http.Client{Timeout: 30 * time.Second}),
    vencura.WithLogger(slog.Default()),
)
```

`WithHTTPClient` lets you supply custom TLS / proxy / pooling settings. The SDK wraps your client's `Transport` with the auto-refresh interceptor.

`WithLogger` attaches an `*slog.Logger`. The SDK emits warn-level lines on recoverable failures (refresh retries, SSE reconnects).

## When to use this package vs. the raw client

Use **`api.ClientWithResponses`** directly when:
- You need a single one-shot call from a script
- You want full control over status-code dispatch
- You don't need auto-refresh or sentinel-friendly errors

Use **`api/client`** (this package) when:
- You're building a long-running app or CLI
- You want auto-refresh on 401
- You want `errors.Is(err, ErrNotFound)` to work
- You want a typed SSE channel without writing your own framer
- You want `WaitForTx` instead of writing your own polling loop

## Examples

See [`example_test.go`](./example_test.go) for runnable examples covering each major flow. They appear under "Examples" in `go doc github.com/patrickballarano/vencura/api/client`.
