package tx_test

import (
	"context"
	"crypto/rand"
	"io"
	"log/slog"
	"math/big"
	"sync"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/chain/mock"
	vencrypto "github.com/patrickballarano/vencura/service/internal/crypto"
	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
	"github.com/patrickballarano/vencura/service/pkg/tx"
	"github.com/patrickballarano/vencura/service/pkg/wallet"
)

type fixture struct {
	tx     *tx.Service
	wallet *wallet.Service
	users  *sqlite.UserRepo
	txRepo *sqlite.TxRepo
	chain  *mock.Client
	uid    string
	wid    string
	addr   common.Address
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)
	txs := sqlite.NewTxRepo(db)

	kek := make([]byte, 32)
	_, _ = rand.Read(kek)
	sealer, err := vencrypto.NewSealer(kek)
	require.NoError(t, err)

	ch := mock.NewClient()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	wsvc := wallet.New(wallets, ch, sealer)
	txsvc := tx.New(wallets, txs, ch, sealer, log)

	u := &domain.User{
		ID:           uuid.NewString(),
		Email:        "u@e.co",
		PasswordHash: "x",
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}
	require.NoError(t, users.Create(context.Background(), u))
	w, err := wsvc.Create(context.Background(), u.ID, "main")
	require.NoError(t, err)

	addr := common.HexToAddress(w.Address)
	ch.SetBalance(addr, big.NewInt(1_000_000_000_000_000_000)) // 1 ETH

	return &fixture{
		tx: txsvc, wallet: wsvc, users: users, txRepo: txs, chain: ch,
		uid: u.ID, wid: w.ID, addr: addr,
	}
}

func TestSendNative_HappyPath(t *testing.T) {
	f := newFixture(t)
	row, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:     "0x000000000000000000000000000000000000beef",
		Amount: big.NewInt(1_000),
	})
	require.NoError(t, err)
	require.Equal(t, domain.TxPending, row.Status)
	require.Equal(t, "1000", row.Amount)
	require.Nil(t, row.TokenAddress)
	require.NotEmpty(t, row.Hash)

	// Persisted.
	got, err := f.txRepo.FindByHash(context.Background(), row.Hash)
	require.NoError(t, err)
	require.Equal(t, row.ID, got.ID)
	require.Equal(t, domain.TxKindSend, got.Kind)
}

func TestSendERC20_TokenFieldSet(t *testing.T) {
	f := newFixture(t)
	tok := common.HexToAddress("0x000000000000000000000000000000000000feed")
	row, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:     "0x000000000000000000000000000000000000beef",
		Amount: big.NewInt(1_000_000),
		Token:  tok.Hex(),
	})
	require.NoError(t, err)
	require.NotNil(t, row.TokenAddress)
	require.Equal(t, tok.Hex(), *row.TokenAddress)
}

func TestSend_BadInputs(t *testing.T) {
	f := newFixture(t)

	cases := []struct {
		name  string
		in    tx.SendInput
		match error
	}{
		{"nil amount", tx.SendInput{UserID: f.uid, WalletID: f.wid, To: "0x0000000000000000000000000000000000000001"}, domain.ErrInvalid},
		{"negative amount", tx.SendInput{UserID: f.uid, WalletID: f.wid, To: "0x0000000000000000000000000000000000000001", Amount: big.NewInt(-1)}, domain.ErrInvalid},
		{"bad to", tx.SendInput{UserID: f.uid, WalletID: f.wid, To: "not-a-hex", Amount: big.NewInt(1)}, domain.ErrInvalid},
		{"bad token", tx.SendInput{UserID: f.uid, WalletID: f.wid, To: "0x0000000000000000000000000000000000000001", Amount: big.NewInt(1), Token: "not-hex"}, domain.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.tx.Send(context.Background(), tc.in)
			require.ErrorIs(t, err, tc.match)
		})
	}
}

// TestSend_AutoMirrorWhenToIsKnownWallet covers the v3.3 fix: when the
// caller pastes a recipient address that happens to belong to another
// VenCura wallet, Send() resolves it via WalletRepo.FindByAddress and
// creates the mirror row automatically — no need to use SendToFriend.
func TestSend_AutoMirrorWhenToIsKnownWallet(t *testing.T) {
	f := newFixture(t)
	// Create a second wallet on a different user so the destination address
	// is a real, in-DB VenCura wallet.
	otherUserID := uuid.NewString()
	otherUser := &domain.User{
		ID: otherUserID, Email: "other@e.co", PasswordHash: "x",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	require.NoError(t, f.users.Create(context.Background(), otherUser))
	otherWallet, err := f.wallet.Create(context.Background(), otherUserID, "main")
	require.NoError(t, err)

	// Send from our caller's wallet to the OTHER user's wallet address via
	// the regular Send path (no RecipientWalletID supplied).
	row, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:     otherWallet.Address,
		Amount: big.NewInt(1),
	})
	require.NoError(t, err)

	// Mirror row should exist on otherWallet.
	mirror, err := f.txRepo.ListByWallet(context.Background(), otherWallet.ID, 50, "")
	require.NoError(t, err)
	require.Len(t, mirror, 1)
	require.Equal(t, row.Hash, mirror[0].Hash)
	require.Equal(t, domain.TxKindReceived, mirror[0].Kind)
}

// TestSend_NoMirrorForExternalAddress confirms the auto-resolve path is a
// no-op when the destination address isn't in our DB.
func TestSend_NoMirrorForExternalAddress(t *testing.T) {
	f := newFixture(t)
	row, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:     "0x000000000000000000000000000000000000beef",
		Amount: big.NewInt(1),
	})
	require.NoError(t, err)
	// Sender row exists; nothing else.
	got, err := f.txRepo.FindByHash(context.Background(), row.Hash)
	require.NoError(t, err)
	require.Equal(t, f.wid, got.WalletID)
}

func TestSend_OwnershipEnforced(t *testing.T) {
	f := newFixture(t)
	_, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: "other-user", WalletID: f.wid,
		To: "0x000000000000000000000000000000000000beef", Amount: big.NewInt(1),
	})
	require.ErrorIs(t, err, domain.ErrNotFound)
}

func TestSend_ChainRejectionMapped(t *testing.T) {
	f := newFixture(t)
	f.chain.SendErr = errInjected("rejected")
	_, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To: "0x000000000000000000000000000000000000beef", Amount: big.NewInt(1),
	})
	require.ErrorIs(t, err, domain.ErrChainRejected)
}

func TestSignMessage_RoundTrips(t *testing.T) {
	f := newFixture(t)
	sig, addr, err := f.tx.SignMessage(context.Background(), f.uid, f.wid, "hello")
	require.NoError(t, err)
	require.Len(t, sig, 65)
	require.Equal(t, f.addr.Hex(), addr)
}

func TestSignMessage_Ownership(t *testing.T) {
	f := newFixture(t)
	_, _, err := f.tx.SignMessage(context.Background(), "other", f.wid, "hi")
	require.ErrorIs(t, err, domain.ErrNotFound)
}

func TestInternalTransfer_RequiresDifferentWallet(t *testing.T) {
	f := newFixture(t)
	_, err := f.tx.InternalTransfer(context.Background(), f.uid, f.wid, f.wid, big.NewInt(1), "", "", "")
	require.ErrorIs(t, err, domain.ErrInvalid)
}

func TestInternalTransfer_BothWalletsMustBelongToUser(t *testing.T) {
	f := newFixture(t)
	// Create a second wallet for the same user.
	w2, err := f.wallet.Create(context.Background(), f.uid, "checking")
	require.NoError(t, err)

	row, err := f.tx.InternalTransfer(context.Background(), f.uid, f.wid, w2.ID, big.NewInt(100), "", "", "")
	require.NoError(t, err)
	require.Equal(t, domain.TxKindInternal, row.Kind)
	require.Equal(t, w2.Address, row.ToAddr)
	require.Equal(t, domain.VisibilityPrivate, row.Visibility) // default for internal

	// Mirror row was inserted on the destination wallet.
	mirrorList, err := f.txRepo.ListByWallet(context.Background(), w2.ID, 50, "")
	require.NoError(t, err)
	require.Len(t, mirrorList, 1)
	require.Equal(t, row.Hash, mirrorList[0].Hash)
	require.Equal(t, domain.TxKindReceived, mirrorList[0].Kind)
}

func TestHistory_PaginatesAndScopes(t *testing.T) {
	f := newFixture(t)
	for i := 0; i < 3; i++ {
		_, err := f.tx.Send(context.Background(), tx.SendInput{
			UserID: f.uid, WalletID: f.wid,
			To: "0x000000000000000000000000000000000000beef", Amount: big.NewInt(int64(i + 1)),
		})
		require.NoError(t, err)
	}
	page1, err := f.tx.History(context.Background(), f.uid, f.wid, 2, "")
	require.NoError(t, err)
	require.Len(t, page1, 2)

	page2, err := f.tx.History(context.Background(), f.uid, f.wid, 2, page1[len(page1)-1].ID)
	require.NoError(t, err)
	require.Len(t, page2, 1)
}

func TestFindByHash_ScopedToOwner(t *testing.T) {
	f := newFixture(t)
	row, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To: "0x000000000000000000000000000000000000beef", Amount: big.NewInt(1),
	})
	require.NoError(t, err)

	got, err := f.tx.FindByHash(context.Background(), f.uid, row.Hash)
	require.NoError(t, err)
	require.Equal(t, row.ID, got.ID)

	_, err = f.tx.FindByHash(context.Background(), "other", row.Hash)
	require.ErrorIs(t, err, domain.ErrNotFound)
}

// TestSend_ConcurrentNoNonceReuse fires N concurrent sends from the same
// wallet and asserts every nonce is unique. The per-wallet mutex must
// serialize PendingNonce -> sign -> broadcast even under contention.
func TestSend_ConcurrentNoNonceReuse(t *testing.T) {
	f := newFixture(t)
	const N = 50

	var wg sync.WaitGroup
	errs := make(chan error, N)
	for i := 0; i < N; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := f.tx.Send(context.Background(), tx.SendInput{
				UserID: f.uid, WalletID: f.wid,
				To:     "0x000000000000000000000000000000000000beef",
				Amount: big.NewInt(1),
			})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	require.Len(t, f.chain.SendCalls, N)
	seen := map[uint64]bool{}
	for _, raw := range f.chain.SendCalls {
		var dec ethtypes.Transaction
		require.NoError(t, dec.UnmarshalBinary(raw))
		require.False(t, seen[dec.Nonce()], "nonce %d used twice", dec.Nonce())
		seen[dec.Nonce()] = true
	}
	require.Len(t, seen, N)
}

// errInjected is a typed error so tests can match specific failures.
type errInjected string

func (e errInjected) Error() string { return string(e) }

// TestSend_NativeWithMemo: native tx persists memo, marks memo_on_chain=true,
// and broadcasts a tx whose Data is exactly the UTF-8 memo bytes.
func TestSend_NativeWithMemo(t *testing.T) {
	f := newFixture(t)
	memo := "pizza 🍕"
	row, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:     "0x000000000000000000000000000000000000beef",
		Amount: big.NewInt(1_000),
		Memo:   memo,
	})
	require.NoError(t, err)
	require.NotNil(t, row.Memo)
	require.Equal(t, memo, *row.Memo)
	require.True(t, row.MemoOnChain)

	// Native sends never need a simulation.
	require.Empty(t, f.chain.SimulateCalls)

	// Broadcast Data == []byte(memo).
	require.Len(t, f.chain.SendCalls, 1)
	var dec ethtypes.Transaction
	require.NoError(t, dec.UnmarshalBinary(f.chain.SendCalls[0]))
	require.Equal(t, []byte(memo), dec.Data())

	// Gas limit must cover the larger of EIP-2028 (standard) and EIP-7623
	// (Prague calldata floor) on top of the 21_000 base intrinsic —
	// otherwise the chain rejects with "intrinsic gas too low". The mock
	// doesn't enforce this, so we recompute the minimum here.
	var standardData, floorData uint64
	for _, b := range []byte(memo) {
		if b == 0 {
			standardData += 4  // EIP-2028
			floorData += 10    // EIP-7623
		} else {
			standardData += 16 // EIP-2028
			floorData += 40    // EIP-7623
		}
	}
	required := uint64(21_000) + standardData
	if floored := uint64(21_000) + floorData; floored > required {
		required = floored
	}
	require.GreaterOrEqual(t, dec.Gas(), required,
		"gas limit must cover max(EIP-2028 standard, EIP-7623 floor) on top of 21_000")
}

// TestSend_ERC20WithMemo_SimulationOK: ERC-20 path packs transfer+memo,
// pre-flights via Simulate, marks memo_on_chain=true, and broadcasts the
// memo-bearing calldata.
func TestSend_ERC20WithMemo_SimulationOK(t *testing.T) {
	f := newFixture(t)
	tok := common.HexToAddress("0x000000000000000000000000000000000000feed")
	recipient := "0x000000000000000000000000000000000000beef"
	memo := "thanks 🙏"

	row, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:     recipient,
		Amount: big.NewInt(1_000_000),
		Token:  tok.Hex(),
		Memo:   memo,
	})
	require.NoError(t, err)
	require.NotNil(t, row.Memo)
	require.Equal(t, memo, *row.Memo)
	require.True(t, row.MemoOnChain)

	// Simulation ran with the memo-bearing calldata.
	require.Len(t, f.chain.SimulateCalls, 1)
	sim := f.chain.SimulateCalls[0]
	require.Equal(t, tok, sim.To)
	require.Equal(t, f.addr, sim.From)
	require.True(t, len(sim.Data) > 68, "simulation data must include trailing memo bytes")
	require.Equal(t, []byte(memo), sim.Data[68:])

	// Broadcast Data matches the simulated calldata exactly.
	require.Len(t, f.chain.SendCalls, 1)
	var dec ethtypes.Transaction
	require.NoError(t, dec.UnmarshalBinary(f.chain.SendCalls[0]))
	require.Equal(t, sim.Data, dec.Data())
}

// TestSend_ERC20WithMemo_SimulationReverts: a non-conformant token reverts
// on trailing bytes; we drop the memo from broadcast but keep it on the row
// with memo_on_chain=false. No error to caller, no extra gas charged.
func TestSend_ERC20WithMemo_SimulationReverts(t *testing.T) {
	f := newFixture(t)
	f.chain.SimulateErr = errInjected("execution reverted")

	tok := common.HexToAddress("0x000000000000000000000000000000000000feed")
	recipient := "0x000000000000000000000000000000000000beef"
	memo := "saved-locally"

	row, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:     recipient,
		Amount: big.NewInt(1_000_000),
		Token:  tok.Hex(),
		Memo:   memo,
	})
	require.NoError(t, err) // graceful fallback, not an error
	require.NotNil(t, row.Memo)
	require.Equal(t, memo, *row.Memo)
	require.False(t, row.MemoOnChain) // dropped from broadcast

	require.Len(t, f.chain.SendCalls, 1)
	var dec ethtypes.Transaction
	require.NoError(t, dec.UnmarshalBinary(f.chain.SendCalls[0]))
	require.Len(t, dec.Data(), 68, "fallback broadcast must use plain transfer calldata (4+32+32 bytes)")
}

// TestSend_MemoTooLong rejects oversize memos at the service boundary.
func TestSend_MemoTooLong(t *testing.T) {
	f := newFixture(t)
	huge := make([]byte, tx.MaxMemoBytes+1)
	for i := range huge {
		huge[i] = 'a'
	}
	_, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:     "0x000000000000000000000000000000000000beef",
		Amount: big.NewInt(1),
		Memo:   string(huge),
	})
	require.ErrorIs(t, err, domain.ErrInvalid)
	// Nothing broadcast.
	require.Empty(t, f.chain.SendCalls)
}

// TestSend_MemoInvalidUTF8 rejects byte sequences that aren't valid UTF-8.
func TestSend_MemoInvalidUTF8(t *testing.T) {
	f := newFixture(t)
	// 0xff is never a valid UTF-8 start byte.
	_, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:     "0x000000000000000000000000000000000000beef",
		Amount: big.NewInt(1),
		Memo:   string([]byte{0xff, 0xfe, 0xfd}),
	})
	require.ErrorIs(t, err, domain.ErrInvalid)
	require.Empty(t, f.chain.SendCalls)
}

// TestSend_MirrorRowCarriesMemo: the recipient mirror row has the same
// memo + memo_on_chain as the sender row.
func TestSend_MirrorRowCarriesMemo(t *testing.T) {
	f := newFixture(t)
	// Create another user with a wallet so the auto-mirror path triggers.
	otherUserID := uuid.NewString()
	require.NoError(t, f.users.Create(context.Background(), &domain.User{
		ID: otherUserID, Email: "mirror@e.co", PasswordHash: "x",
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}))
	otherWallet, err := f.wallet.Create(context.Background(), otherUserID, "main")
	require.NoError(t, err)

	memo := "for: bagels"
	sender, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:     otherWallet.Address,
		Amount: big.NewInt(1),
		Memo:   memo,
	})
	require.NoError(t, err)
	require.True(t, sender.MemoOnChain)

	mirror, err := f.txRepo.ListByWallet(context.Background(), otherWallet.ID, 50, "")
	require.NoError(t, err)
	require.Len(t, mirror, 1)
	require.NotNil(t, mirror[0].Memo)
	require.Equal(t, memo, *mirror[0].Memo)
	require.True(t, mirror[0].MemoOnChain)
	require.Equal(t, domain.TxKindReceived, mirror[0].Kind)
}

// fakeFriends + fakePrimary let us exercise SendToFriend without the real
// friend service, so this file stays focused on tx-side logic.
type fakeFriends struct {
	pairs map[string]bool // canonical "lo:hi" → true
	err   error
}

func (f *fakeFriends) AreFriends(_ context.Context, a, b string) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	if a > b {
		a, b = b, a
	}
	return f.pairs[a+":"+b], nil
}

type fakePrimary struct {
	addr map[string]string // userID → primary address
	err  map[string]error
}

func (p *fakePrimary) FindPrimary(_ context.Context, userID string) (*domain.Wallet, error) {
	if p.err != nil {
		if e, ok := p.err[userID]; ok {
			return nil, e
		}
	}
	if a, ok := p.addr[userID]; ok {
		return &domain.Wallet{Address: a, UserID: userID}, nil
	}
	return nil, domain.ErrNotFound
}

func TestSendToFriend_HappyPath(t *testing.T) {
	f := newFixture(t)

	friendID := uuid.NewString()
	friendAddr := "0x000000000000000000000000000000000000beef"
	friends := &fakeFriends{pairs: map[string]bool{}}
	if f.uid < friendID {
		friends.pairs[f.uid+":"+friendID] = true
	} else {
		friends.pairs[friendID+":"+f.uid] = true
	}
	primaries := &fakePrimary{addr: map[string]string{friendID: friendAddr}}
	f.tx.WithFriends(friends, primaries)

	row, err := f.tx.SendToFriend(context.Background(), f.uid, f.wid, friendID, big.NewInt(123), "", "", "")
	require.NoError(t, err)
	require.Equal(t, domain.TxKindFriend, row.Kind)
	require.Equal(t, domain.VisibilityFriends, row.Visibility)
	// Address is checksummed by go-ethereum; compare canonically.
	require.Equal(t,
		common.HexToAddress(friendAddr),
		common.HexToAddress(row.ToAddr))
}

func TestSendToFriend_NotFriendsForbidden(t *testing.T) {
	f := newFixture(t)
	friends := &fakeFriends{pairs: map[string]bool{}}
	primaries := &fakePrimary{addr: map[string]string{}}
	f.tx.WithFriends(friends, primaries)

	_, err := f.tx.SendToFriend(context.Background(), f.uid, f.wid, "stranger", big.NewInt(1), "", "", "")
	require.ErrorIs(t, err, domain.ErrForbidden)
}

func TestSendToFriend_FriendHasNoPrimary(t *testing.T) {
	f := newFixture(t)
	friendID := "friend"
	friends := &fakeFriends{pairs: map[string]bool{}}
	if f.uid < friendID {
		friends.pairs[f.uid+":"+friendID] = true
	} else {
		friends.pairs[friendID+":"+f.uid] = true
	}
	primaries := &fakePrimary{addr: map[string]string{} /* no entry for friendID */}
	f.tx.WithFriends(friends, primaries)

	_, err := f.tx.SendToFriend(context.Background(), f.uid, f.wid, friendID, big.NewInt(1), "", "", "")
	require.ErrorIs(t, err, domain.ErrFriendHasNoWallet)
}

func TestSend_HonorsVisibility(t *testing.T) {
	f := newFixture(t)
	row, err := f.tx.Send(context.Background(), tx.SendInput{
		UserID: f.uid, WalletID: f.wid,
		To:         "0x000000000000000000000000000000000000beef",
		Amount:     big.NewInt(1),
		Visibility: domain.VisibilityPrivate,
	})
	require.NoError(t, err)
	require.Equal(t, domain.VisibilityPrivate, row.Visibility)
}
