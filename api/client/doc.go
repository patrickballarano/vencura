// Package client is the Go SDK for the VenCura API.
//
// It wraps the OpenAPI-generated typed client (in the parent api package)
// with the ergonomics any production app needs: bearer-token plumbing,
// automatic refresh on 401, sentinel error mapping for errors.Is, a polling
// helper for the "submit-then-confirm" tx flow, and an SSE consumer for
// the notification stream.
//
// # Quick start
//
//	import (
//	    "context"
//	    "fmt"
//	    "log"
//
//	    vencura "github.com/patrickballarano/vencura/api/client"
//	)
//
//	func main() {
//	    ctx := context.Background()
//	    cli, err := vencura.New("https://vencura.example.com/api/v1")
//	    if err != nil { log.Fatal(err) }
//
//	    // Register or Login attaches the session to the client.
//	    if _, err := cli.Login(ctx, "alice@example.com", "password1234"); err != nil {
//	        log.Fatal(err)
//	    }
//
//	    w, err := cli.CreateWallet(ctx, "main")
//	    if err != nil { log.Fatal(err) }
//
//	    // Fund w.Address via a Sepolia faucet, then:
//	    res, err := cli.Send(ctx, w.Id, vencura.SendOpts{
//	        To:     "0x000000000000000000000000000000000000beef",
//	        Amount: "1000",
//	        Memo:   "first send 🚀",
//	    })
//	    if err != nil { log.Fatal(err) }
//
//	    tx, err := cli.WaitForTx(ctx, res.TxHash, vencura.WaitOpts{})
//	    if err != nil { log.Fatal(err) }
//	    fmt.Printf("confirmed in block %d\n", *tx.BlockNumber)
//	}
//
// # Auth + session
//
// Tokens (15-min access + 7-day refresh) are issued by Register or Login
// and stored in the Client. Every authed call attaches the access token;
// on 401 the SDK rotates via /auth/refresh and retries the call once
// without the caller noticing.
//
// To persist credentials across program restarts, call Session.SaveTo
// after Login and Client.SetSession with a LoadSession result on the
// next boot.
//
// # Error handling
//
// Every method returns either (result, nil) or (nil, error). Errors wrap
// sentinel values so callers can switch on them with errors.Is:
//
//	if _, err := cli.Send(ctx, walletID, opts); err != nil {
//	    switch {
//	    case errors.Is(err, vencura.ErrChainRejected):
//	        // tx submission failed at the chain layer
//	    case errors.Is(err, vencura.ErrInvalid):
//	        // bad input — see err.(*vencura.APIError).Message
//	    case errors.Is(err, vencura.ErrSessionExpired):
//	        // refresh token expired or rotated; user must re-login
//	    default:
//	        // network error or 5xx
//	    }
//	}
//
// # SSE notifications
//
// SubscribeNotifications streams typed events on a channel. Reconnect with
// exponential backoff is enabled by default; cancel the context to stop:
//
//	events, _ := cli.SubscribeNotifications(ctx, vencura.SubscribeOpts{})
//	for ev := range events {
//	    if ev.Kind == vencura.EventTxTerminal {
//	        fmt.Println(ev.TxTerminal.Hash, "→", ev.TxTerminal.Status)
//	    }
//	}
//
// # When NOT to use this package
//
// If you only need a single, one-shot call from a script and don't want
// any of the SDK's session/refresh/error-mapping behavior, import the
// parent api package directly and use api.NewClientWithResponses. The SDK
// is purely an ergonomic layer; the underlying API is unchanged.
package client
