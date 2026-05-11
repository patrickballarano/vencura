package client_test

// These example functions are picked up by `go doc` and rendered under the
// "Examples" section. They're also compiled by `go test ./...`, so a
// breaking API change in the SDK fails fast in CI.
//
// They don't call live servers — they show shape, not behavior. Replace
// the URL and credentials with your own to run them.

import (
	"context"
	"errors"
	"fmt"
	"log"

	vencura "github.com/patrickballarano/vencura/api/client"
)

// Example shows the smallest useful program: register, create a wallet,
// print its address.
func Example() {
	ctx := context.Background()
	cli, err := vencura.New("https://vencura.example.com/api/v1")
	if err != nil {
		log.Fatal(err)
	}

	if _, err := cli.Register(ctx, "alice@example.com", "password1234"); err != nil {
		log.Fatal(err)
	}

	w, err := cli.CreateWallet(ctx, "main")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("wallet address:", w.Address)
}

// Example_send demonstrates the sync-submit / async-confirm flow: Send
// returns immediately with a pending hash; WaitForTx polls until terminal.
func Example_send() {
	ctx := context.Background()
	cli, _ := vencura.New("https://vencura.example.com/api/v1")
	_, _ = cli.Login(ctx, "alice@example.com", "password1234")

	wallets, _ := cli.ListWallets(ctx)
	walletID := wallets[0].Id

	res, err := cli.Send(ctx, walletID, vencura.SendOpts{
		To:     "0x000000000000000000000000000000000000beef",
		Amount: "1000", // 1000 wei
		Memo:   "pizza 🍕",
	})
	if errors.Is(err, vencura.ErrChainRejected) {
		log.Fatalf("chain rejected: %v", err)
	} else if err != nil {
		log.Fatal(err)
	}

	tx, err := cli.WaitForTx(ctx, res.TxHash, vencura.WaitOpts{})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("tx %s status=%s\n", tx.Hash, tx.Status)
}

// Example_subscribeNotifications shows the SSE consumer. The channel
// closes when the context is cancelled; reconnect-on-drop is on by
// default with exponential backoff.
func Example_subscribeNotifications() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cli, _ := vencura.New("https://vencura.example.com/api/v1")
	_, _ = cli.Login(ctx, "alice@example.com", "password1234")

	events, err := cli.SubscribeNotifications(ctx, vencura.SubscribeOpts{})
	if err != nil {
		log.Fatal(err)
	}

	for ev := range events {
		switch ev.Kind {
		case vencura.EventTxTerminal:
			fmt.Printf("tx %s → %s\n", ev.TxTerminal.Hash, ev.TxTerminal.Status)
		case vencura.EventTxReceived:
			fmt.Printf("received %s from %s\n", ev.TxReceived.Amount, ev.TxReceived.FromEmail)
		case vencura.EventFriendRequestReceived:
			fmt.Printf("friend request from %s\n", ev.FriendRequestReceived.FromEmail)
		case vencura.EventFriendRequestAccepted:
			fmt.Printf("%s accepted your request\n", ev.FriendRequestAccepted.ByEmail)
		}
	}
}

// Example_socialFlow strings the friend + send-to-friend operations into
// a single mini-flow.
func Example_socialFlow() {
	ctx := context.Background()
	cli, _ := vencura.New("https://vencura.example.com/api/v1")
	_, _ = cli.Login(ctx, "alice@example.com", "password1234")

	// Find Bob and send him a friend request.
	bob, err := cli.SearchUser(ctx, "bob@example.com")
	if err != nil {
		log.Fatal(err)
	}
	status, err := cli.RequestFriendship(ctx, string(bob.Email))
	if err != nil {
		log.Fatal(err)
	}
	if status.Status != "accepted" {
		fmt.Println("request sent — waiting for Bob to accept")
		return
	}

	// Already friends (Bob had a mutual pending request, auto-accept fired).
	wallets, _ := cli.ListWallets(ctx)
	_, err = cli.SendToFriend(ctx, wallets[0].Id, bob.Id, vencura.SendOpts{
		Amount: "1000",
		Memo:   "thanks for lunch 🙏",
	})
	if errors.Is(err, vencura.ErrFriendHasNoWallet) {
		log.Println("Bob hasn't created a wallet yet")
	}
}

// Example_persistedSession shows the "remember-me" pattern for CLIs and
// long-running daemons: save credentials to disk after login, restore on
// next boot.
func Example_persistedSession() {
	ctx := context.Background()
	cli, _ := vencura.New("https://vencura.example.com/api/v1")

	const sessionPath = "/home/alice/.vencura/session.json"

	// First boot: log in and persist.
	if sess, err := vencura.LoadSession(sessionPath); err == nil {
		cli.SetSession(sess)
	} else {
		sess, err := cli.Login(ctx, "alice@example.com", "password1234")
		if err != nil {
			log.Fatal(err)
		}
		if err := sess.SaveTo(sessionPath); err != nil {
			log.Fatal(err)
		}
	}

	// Now use the client. Tokens auto-rotate via /auth/refresh on 401.
	me, err := cli.Me(ctx)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("hello", me.Email)
}
