//go:build integration

// SDK-driven integration tests: exercises the api/client SDK against a
// full in-process VenCura stack booted via testharness. These prove the
// SDK and the service work together — that the typed responses the SDK
// expects line up with what the server actually sends, that auto-refresh
// works against the real auth flow, and that the SSE consumer reads what
// the real SSE handler writes.
package tests_test

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"

	vencura "github.com/patrickballarano/vencura/api/client"
	"github.com/patrickballarano/vencura/service/internal/testharness"
)

// TestSDK_FullFlow runs register → wallet → send-with-memo → WaitForTx →
// history check, all through the SDK. If any return type, error mapping,
// or auth flow has drifted, this fails before the unit tests can save us.
func TestSDK_FullFlow(t *testing.T) {
	s := testharness.Boot(t)
	ctx := context.Background()

	cli, err := vencura.New(s.Srv.URL + "/api/v1")
	require.NoError(t, err)

	sess, err := cli.Register(ctx, "alice@example.com", "password1234")
	require.NoError(t, err)
	require.NotEmpty(t, sess.Access)
	require.NotEmpty(t, sess.Refresh)
	require.Equal(t, "alice@example.com", sess.Email)

	w, err := cli.CreateWallet(ctx, "main")
	require.NoError(t, err)
	require.NotEmpty(t, w.Address)
	s.Chain.SetBalance(common.HexToAddress(w.Address), big.NewInt(1_000_000_000_000_000))

	// Send with a memo so we exercise the on-chain memo path through the SDK.
	send, err := cli.Send(ctx, w.Id, vencura.SendOpts{
		To:     "0x000000000000000000000000000000000000beef",
		Amount: "1000",
		Memo:   "sdk hello 🚀",
	})
	require.NoError(t, err)
	require.Equal(t, "pending", send.Status)
	s.Chain.SetReceipt(common.HexToHash(send.TxHash), ethtypes.ReceiptStatusSuccessful, 100, 21000)

	// WaitForTx polls until confirmed; mock worker ticks at 30ms.
	tx, err := cli.WaitForTx(ctx, send.TxHash, vencura.WaitOpts{
		Timeout: 3 * time.Second,
		Poll:    50 * time.Millisecond,
	})
	require.NoError(t, err)
	require.Equal(t, "confirmed", tx.Status)
	require.NotNil(t, tx.Memo)
	require.Equal(t, "sdk hello 🚀", *tx.Memo)
	require.True(t, tx.MemoOnChain)

	// History shows the row.
	hist, err := cli.ListWalletTxs(ctx, w.Id, vencura.ListTxsOpts{})
	require.NoError(t, err)
	require.Len(t, hist.Items, 1)
	require.Equal(t, send.TxHash, hist.Items[0].Hash)
}

// TestSDK_NotificationStream — boots the stack, friends Alice+Bob, opens
// Alice's SSE subscription via the SDK, has Alice send to Bob, and asserts
// the tx_terminal event lands typed on the channel.
func TestSDK_NotificationStream(t *testing.T) {
	s := testharness.Boot(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	aliceCli, err := vencura.New(s.Srv.URL + "/api/v1")
	require.NoError(t, err)
	_, err = aliceCli.Register(ctx, "alice@example.com", "password1234")
	require.NoError(t, err)

	bobCli, err := vencura.New(s.Srv.URL + "/api/v1")
	require.NoError(t, err)
	bobSess, err := bobCli.Register(ctx, "bob@example.com", "password1234")
	require.NoError(t, err)

	wA, err := aliceCli.CreateWallet(ctx, "main")
	require.NoError(t, err)
	_, err = bobCli.CreateWallet(ctx, "main")
	require.NoError(t, err)
	s.Chain.SetBalance(common.HexToAddress(wA.Address), big.NewInt(1_000_000_000_000_000))

	// Friend up: Alice requests, Bob accepts.
	_, err = aliceCli.RequestFriendship(ctx, "bob@example.com")
	require.NoError(t, err)
	aliceMe, err := aliceCli.Me(ctx)
	require.NoError(t, err)
	_, err = bobCli.AcceptFriendRequest(ctx, aliceMe.Id)
	require.NoError(t, err)

	// Alice subscribes to her own notification stream.
	events, err := aliceCli.SubscribeNotifications(ctx, vencura.SubscribeOpts{
		ReconnectBackoff: false, // single connection is enough for this test
	})
	require.NoError(t, err)

	// Wait for Alice's SSE subscription to register server-side before sending.
	require.Eventually(t, func() bool { return s.Notif.SubCount(aliceMe.Id) == 1 },
		2*time.Second, 20*time.Millisecond)

	// Alice sends to Bob; the tx_terminal event should land on her stream.
	send, err := aliceCli.SendToFriend(ctx, wA.Id, bobSess.UserID, vencura.SendOpts{
		Amount: "1000",
		Memo:   "thanks 🙏",
	})
	require.NoError(t, err)
	s.Chain.SetReceipt(common.HexToHash(send.TxHash), ethtypes.ReceiptStatusSuccessful, 100, 21000)

	// Drain until we see the terminal event for our hash.
	deadline := time.After(3 * time.Second)
	gotTerminal := false
	for !gotTerminal {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("event channel closed before tx_terminal arrived")
			}
			if ev.Kind == vencura.EventTxTerminal && ev.TxTerminal != nil &&
				ev.TxTerminal.Hash == send.TxHash {
				require.Equal(t, "confirmed", ev.TxTerminal.Status)
				gotTerminal = true
			}
		case <-deadline:
			t.Fatal("timed out waiting for tx_terminal event")
		}
	}
}

// TestSDK_ErrorMapping_UnauthorizedAccess confirms cross-user wallet
// access returns ErrNotFound through the SDK (not ErrForbidden) —
// matching the server's enumeration-defense policy.
func TestSDK_ErrorMapping_UnauthorizedAccess(t *testing.T) {
	s := testharness.Boot(t)
	ctx := context.Background()

	aliceCli, err := vencura.New(s.Srv.URL + "/api/v1")
	require.NoError(t, err)
	_, err = aliceCli.Register(ctx, "alice@example.com", "password1234")
	require.NoError(t, err)
	aliceWallet, err := aliceCli.CreateWallet(ctx, "main")
	require.NoError(t, err)

	bobCli, err := vencura.New(s.Srv.URL + "/api/v1")
	require.NoError(t, err)
	_, err = bobCli.Register(ctx, "bob@example.com", "password1234")
	require.NoError(t, err)

	_, err = bobCli.GetWallet(ctx, aliceWallet.Id)
	require.ErrorIs(t, err, vencura.ErrNotFound, "non-owner must get ErrNotFound (not Forbidden)")

	_, err = bobCli.WalletBalance(ctx, aliceWallet.Id, "")
	require.ErrorIs(t, err, vencura.ErrNotFound)

	_, err = bobCli.Send(ctx, aliceWallet.Id, vencura.SendOpts{
		To: "0x000000000000000000000000000000000000beef", Amount: "1",
	})
	require.ErrorIs(t, err, vencura.ErrNotFound)
}
