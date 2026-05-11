package wallet_test

import (
	"context"
	"crypto/rand"
	"errors"
	"math/big"
	"testing"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/patrickballarano/vencura/service/internal/chain/mock"
	vencrypto "github.com/patrickballarano/vencura/service/internal/crypto"
	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository/sqlite"
	"github.com/patrickballarano/vencura/service/internal/repository/testdb"
	"github.com/patrickballarano/vencura/service/pkg/wallet"
	"github.com/patrickballarano/vencura/service/internal/tokens"
)

func newSvc(t *testing.T) (*wallet.Service, *mock.Client, string) {
	t.Helper()
	db := testdb.New(t)
	users := sqlite.NewUserRepo(db)
	wallets := sqlite.NewWalletRepo(db)

	kek := make([]byte, 32)
	_, _ = rand.Read(kek)
	sealer, err := vencrypto.NewSealer(kek)
	require.NoError(t, err)

	ch := mock.NewClient()
	svc := wallet.New(wallets, ch, sealer)

	// Seed a user.
	u := mkUser(t, users, "u@e.co")
	return svc, ch, u.ID
}

func TestCreate_PersistsEncryptedKey(t *testing.T) {
	svc, _, uid := newSvc(t)
	w, err := svc.Create(context.Background(), uid, "main")
	require.NoError(t, err)
	require.NotEmpty(t, w.Address)
	require.NotEmpty(t, w.EncryptedPrivKey)
	require.NotEmpty(t, w.WrappedDEK)
	require.Len(t, w.KeyNonce, 12)
	require.Len(t, w.DEKNonce, 12)
}

func TestCreate_DefaultName(t *testing.T) {
	svc, _, uid := newSvc(t)
	w, err := svc.Create(context.Background(), uid, "  ")
	require.NoError(t, err)
	require.Equal(t, "main", w.Name)
}

func TestList_OnlyOwnersWallets(t *testing.T) {
	svc, _, uid := newSvc(t)
	_, err := svc.Create(context.Background(), uid, "a")
	require.NoError(t, err)
	_, err = svc.Create(context.Background(), uid, "b")
	require.NoError(t, err)
	list, err := svc.List(context.Background(), uid)
	require.NoError(t, err)
	require.Len(t, list, 2)
}

func TestGet_OwnershipEnforced(t *testing.T) {
	svc, _, uid := newSvc(t)
	w, _ := svc.Create(context.Background(), uid, "x")
	got, err := svc.Get(context.Background(), uid, w.ID)
	require.NoError(t, err)
	require.Equal(t, w.ID, got.ID)

	// Different user → not found (no enumeration leak).
	_, err = svc.Get(context.Background(), "other-user", w.ID)
	require.ErrorIs(t, err, domain.ErrNotFound)
}

func TestGetBalance_Native(t *testing.T) {
	svc, ch, uid := newSvc(t)
	w, _ := svc.Create(context.Background(), uid, "x")
	addr := common.HexToAddress(w.Address)
	ch.SetBalance(addr, big.NewInt(123_000_000))

	bal, err := svc.GetBalance(context.Background(), uid, w.ID, "")
	require.NoError(t, err)
	require.Equal(t, "123000000", bal.Amount)
	require.Equal(t, uint8(18), bal.Decimals)
	require.Equal(t, "ETH", bal.Symbol)
}

func TestGetBalance_ERC20(t *testing.T) {
	svc, ch, uid := newSvc(t)
	w, _ := svc.Create(context.Background(), uid, "x")
	addr := common.HexToAddress(w.Address)
	tok := common.HexToAddress("0x000000000000000000000000000000000000beef")
	ch.SetERC20Balance(tok, addr, big.NewInt(1_000_000), 6, "USDC")

	bal, err := svc.GetBalance(context.Background(), uid, w.ID, tok.Hex())
	require.NoError(t, err)
	require.Equal(t, "1000000", bal.Amount)
	require.Equal(t, uint8(6), bal.Decimals)
	require.Equal(t, "USDC", bal.Symbol)
}

func TestGetBalance_BadTokenAddr(t *testing.T) {
	svc, _, uid := newSvc(t)
	w, _ := svc.Create(context.Background(), uid, "x")
	_, err := svc.GetBalance(context.Background(), uid, w.ID, "not-a-hex-address")
	require.ErrorIs(t, err, domain.ErrInvalid)
}

// --- v3 token detection ---

type fakeDetector struct {
	out []tokens.Token
	err error
}

func (f *fakeDetector) DetectedTokens(_ context.Context, _ common.Address) ([]tokens.Token, error) {
	return f.out, f.err
}

func TestListTokenBalances_HidesZeroByDefault(t *testing.T) {
	svc, ch, uid := newSvc(t)
	w, _ := svc.Create(context.Background(), uid, "x")
	addr := common.HexToAddress(w.Address)

	usdc := common.HexToAddress("0x000000000000000000000000000000000000beef")
	weth := common.HexToAddress("0x000000000000000000000000000000000000feed")
	dai  := common.HexToAddress("0x000000000000000000000000000000000000abcd")
	ch.SetERC20Balance(usdc, addr, big.NewInt(123_000_000), 6, "USDC")
	ch.SetERC20Balance(weth, addr, big.NewInt(0),           18, "WETH")
	ch.SetERC20Balance(dai, addr, big.NewInt(50_000),       18, "DAI")

	svc.WithTokenDetector(&fakeDetector{out: []tokens.Token{
		{Address: usdc, Symbol: "USDC", Name: "USD Coin", Decimals: 6},
		{Address: weth, Symbol: "WETH", Name: "Wrapped Ether", Decimals: 18},
		{Address: dai, Symbol: "DAI", Name: "Dai Stablecoin", Decimals: 18},
	}})

	out, err := svc.ListTokenBalances(context.Background(), uid, w.ID, false, false)
	require.NoError(t, err)
	require.Len(t, out, 2, "WETH (zero) hidden")
	// Sorted by amount desc.
	require.Equal(t, "USDC", out[0].Symbol)
	require.Equal(t, "DAI", out[1].Symbol)
	require.Equal(t, "USD Coin", out[0].Name)
}

func TestListTokenBalances_IncludeZeroReturnsAll(t *testing.T) {
	svc, ch, uid := newSvc(t)
	w, _ := svc.Create(context.Background(), uid, "x")
	addr := common.HexToAddress(w.Address)

	usdc := common.HexToAddress("0x000000000000000000000000000000000000beef")
	weth := common.HexToAddress("0x000000000000000000000000000000000000feed")
	ch.SetERC20Balance(usdc, addr, big.NewInt(1), 6, "USDC")
	ch.SetERC20Balance(weth, addr, big.NewInt(0), 18, "WETH")

	svc.WithTokenDetector(&fakeDetector{out: []tokens.Token{
		{Address: usdc, Symbol: "USDC", Decimals: 6},
		{Address: weth, Symbol: "WETH", Decimals: 18},
	}})
	out, err := svc.ListTokenBalances(context.Background(), uid, w.ID, true, false)
	require.NoError(t, err)
	require.Len(t, out, 2)
}

func TestListTokenBalances_NoDetectorIsEmpty(t *testing.T) {
	svc, _, uid := newSvc(t)
	w, _ := svc.Create(context.Background(), uid, "x")
	out, err := svc.ListTokenBalances(context.Background(), uid, w.ID, false, false)
	require.NoError(t, err)
	require.Empty(t, out)
}

func TestListTokenBalances_OwnershipEnforced(t *testing.T) {
	svc, _, uid := newSvc(t)
	w, _ := svc.Create(context.Background(), uid, "x")
	svc.WithTokenDetector(&fakeDetector{})
	_, err := svc.ListTokenBalances(context.Background(), "other-user", w.ID, false, false)
	require.ErrorIs(t, err, domain.ErrNotFound)
	_ = uid
}

func TestListTokenBalances_RefreshBypassesCache(t *testing.T) {
	svc, ch, uid := newSvc(t)
	w, _ := svc.Create(context.Background(), uid, "x")
	addr := common.HexToAddress(w.Address)

	tok := common.HexToAddress("0x000000000000000000000000000000000000beef")
	ch.SetERC20Balance(tok, addr, big.NewInt(1_000_000), 6, "USDC")

	// Wrap a fake detector in the real Cache so we can prove invalidation works.
	inner := &countingDetector{out: []tokens.Token{
		{Address: tok, Symbol: "USDC", Name: "USD Coin", Decimals: 6},
	}}
	svc.WithTokenDetector(tokens.NewCache(inner, time.Hour))

	// First call: fetches via inner.
	_, err := svc.ListTokenBalances(context.Background(), uid, w.ID, false, false)
	require.NoError(t, err)
	require.EqualValues(t, 1, inner.calls)

	// Second call without refresh: cache hit, inner not touched.
	_, err = svc.ListTokenBalances(context.Background(), uid, w.ID, false, false)
	require.NoError(t, err)
	require.EqualValues(t, 1, inner.calls)

	// Third call WITH refresh: cache invalidated → inner called again.
	_, err = svc.ListTokenBalances(context.Background(), uid, w.ID, false, true)
	require.NoError(t, err)
	require.EqualValues(t, 2, inner.calls)
}

type countingDetector struct {
	calls int
	out   []tokens.Token
}

func (c *countingDetector) DetectedTokens(_ context.Context, _ common.Address) ([]tokens.Token, error) {
	c.calls++
	return c.out, nil
}

func TestListTokenBalances_DetectorErrorPropagates(t *testing.T) {
	svc, _, uid := newSvc(t)
	w, _ := svc.Create(context.Background(), uid, "x")
	svc.WithTokenDetector(&fakeDetector{err: errors.New("boom")})
	_, err := svc.ListTokenBalances(context.Background(), uid, w.ID, false, false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "detect tokens")
}

// helpers

func mkUser(t *testing.T, repo *sqlite.UserRepo, email string) *domain.User {
	t.Helper()
	u := &domain.User{
		ID:           uuid.NewString(),
		Email:        email,
		PasswordHash: "x",
		CreatedAt:    time.Now().UTC(),
		UpdatedAt:    time.Now().UTC(),
	}
	require.NoError(t, repo.Create(context.Background(), u))
	return u
}
