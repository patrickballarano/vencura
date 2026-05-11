// Package wallet contains use cases for managing wallets: create, list, get,
// and read balances. Private keys never leave this package's interior — once
// encrypted in Create, plaintext only re-emerges in service/tx for signing.
package wallet

import (
	"context"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/google/uuid"

	"github.com/patrickballarano/vencura/service/internal/chain"
	vencrypto "github.com/patrickballarano/vencura/service/internal/crypto"
	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository"
	"github.com/patrickballarano/vencura/service/internal/tokens"
)

type Service struct {
	wallets  repository.WalletRepo
	chain    chain.ChainClient
	sealer   *vencrypto.Sealer
	detector tokens.Detector // optional; nil disables /tokens
	now      func() time.Time
}

func New(wallets repository.WalletRepo, ch chain.ChainClient, sealer *vencrypto.Sealer) *Service {
	return &Service{wallets: wallets, chain: ch, sealer: sealer, now: time.Now}
}

// WithTokenDetector wires in a token discovery source so ListTokenBalances
// can populate the SPA's token dropdowns. Returns the receiver for chaining.
// Nil is acceptable (no-op behavior — equivalent to tokens.NoopDetector).
func (s *Service) WithTokenDetector(d tokens.Detector) *Service {
	s.detector = d
	return s
}

// Create generates a fresh keypair, encrypts the private key under the
// envelope sealer, and persists the wallet. The plaintext key is wiped
// immediately after encryption.
//
// If the caller has no other wallets, this one is auto-marked primary.
// Otherwise primary stays where it was; user can SetPrimary later.
func (s *Service) Create(ctx context.Context, userID, name string) (*domain.Wallet, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "main"
	}
	priv, addr, err := chain.GenerateKey()
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	defer vencrypto.Wipe(priv)

	env, err := s.sealer.Seal(priv)
	if err != nil {
		return nil, fmt.Errorf("seal: %w", err)
	}

	count, err := s.wallets.CountByUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("count wallets: %w", err)
	}

	w := &domain.Wallet{
		ID:               uuid.NewString(),
		UserID:           userID,
		Name:             name,
		Address:          addr.Hex(),
		EncryptedPrivKey: env.Ciphertext,
		KeyNonce:         env.KeyNonce,
		WrappedDEK:       env.WrappedDEK,
		DEKNonce:         env.DEKNonce,
		IsPrimary:        count == 0, // first wallet auto-primary
		CreatedAt:        s.now().UTC(),
	}
	if err := s.wallets.Create(ctx, w); err != nil {
		return nil, err
	}
	return w, nil
}

// SetPrimary marks walletID as the user's primary wallet. Returns
// domain.ErrNotFound if the wallet doesn't belong to userID.
func (s *Service) SetPrimary(ctx context.Context, userID, walletID string) error {
	return s.wallets.SetPrimary(ctx, userID, walletID)
}

// FindPrimary returns the user's primary wallet, or domain.ErrNotFound if
// none exists.
func (s *Service) FindPrimary(ctx context.Context, userID string) (*domain.Wallet, error) {
	return s.wallets.FindPrimary(ctx, userID)
}

// List returns wallets owned by the user.
func (s *Service) List(ctx context.Context, userID string) ([]*domain.Wallet, error) {
	return s.wallets.ListByUser(ctx, userID)
}

// Get returns a wallet by ID, requiring that it belongs to userID. Returns
// domain.ErrNotFound for both missing rows and ownership mismatches to
// avoid enumeration.
func (s *Service) Get(ctx context.Context, userID, walletID string) (*domain.Wallet, error) {
	w, err := s.wallets.FindByID(ctx, walletID)
	if err != nil {
		return nil, err
	}
	if w.UserID != userID {
		return nil, domain.ErrNotFound
	}
	return w, nil
}

// Balance is the response shape of GetBalance.
type Balance struct {
	Amount   string `json:"amount"` // wei or smallest token unit, decimal string
	Decimals uint8  `json:"decimals"`
	Symbol   string `json:"symbol"`
}

// GetBalance returns the native ETH balance, or an ERC-20 balance if token
// is non-empty. Token must be a hex address.
func (s *Service) GetBalance(ctx context.Context, userID, walletID, token string) (*Balance, error) {
	w, err := s.Get(ctx, userID, walletID)
	if err != nil {
		return nil, err
	}
	addr := common.HexToAddress(w.Address)

	if token == "" {
		bal, err := s.chain.BalanceNative(ctx, addr)
		if err != nil {
			return nil, fmt.Errorf("native balance: %w", err)
		}
		return &Balance{Amount: bal.String(), Decimals: 18, Symbol: "ETH"}, nil
	}

	if !common.IsHexAddress(token) {
		return nil, fmt.Errorf("%w: token address", domain.ErrInvalid)
	}
	tok := common.HexToAddress(token)
	bal, dec, sym, err := s.chain.ERC20Balance(ctx, tok, addr)
	if err != nil {
		return nil, fmt.Errorf("erc20 balance: %w", err)
	}
	return &Balance{Amount: bal.String(), Decimals: dec, Symbol: sym}, nil
}

// DetectedTokenBalance is one row of /wallets/:id/tokens.
type DetectedTokenBalance struct {
	Address  string `json:"address"`
	Symbol   string `json:"symbol"`
	Name     string `json:"name"`
	Decimals uint8  `json:"decimals"`
	Amount   string `json:"amount"` // raw, decimal string
}

// ListTokenBalances enumerates the ERC-20 tokens the wallet has touched
// (via the configured Detector) and reads each on-chain balance. The
// caller controls whether zero balances are included and whether to bypass
// the per-wallet TTL cache (used by the SPA's "refresh" button after a
// deposit so the list reflects the new arrival immediately).
//
// If no Detector is wired (production with ETHERSCAN_API_KEY missing, or
// a test that didn't configure one), this returns an empty list — the SPA
// gracefully shows just ETH in that case.
func (s *Service) ListTokenBalances(ctx context.Context, userID, walletID string, includeZero, refresh bool) ([]DetectedTokenBalance, error) {
	w, err := s.Get(ctx, userID, walletID)
	if err != nil {
		return nil, err
	}
	if s.detector == nil {
		return []DetectedTokenBalance{}, nil
	}
	walletAddr := common.HexToAddress(w.Address)
	if refresh {
		// If the detector supports invalidation (i.e. it's a *tokens.Cache),
		// drop its entry for this wallet so the next call re-fetches.
		if inv, ok := s.detector.(interface{ Invalidate(common.Address) }); ok {
			inv.Invalidate(walletAddr)
		}
	}
	knownTokens, err := s.detector.DetectedTokens(ctx, walletAddr)
	if err != nil {
		return nil, fmt.Errorf("detect tokens: %w", err)
	}
	out := make([]DetectedTokenBalance, 0, len(knownTokens))
	for _, t := range knownTokens {
		bal, err := s.chain.ERC20BalanceOnly(ctx, t.Address, walletAddr)
		if err != nil {
			// Skip tokens we can't read — don't fail the whole list because
			// one contract is broken.
			continue
		}
		if !includeZero && bal.Sign() == 0 {
			continue
		}
		out = append(out, DetectedTokenBalance{
			Address:  t.Address.Hex(),
			Symbol:   t.Symbol,
			Name:     t.Name,
			Decimals: t.Decimals,
			Amount:   bal.String(),
		})
	}
	// Larger balances first; alphabetical by symbol on tie.
	sort.SliceStable(out, func(i, j int) bool {
		ai, _ := new(big.Int).SetString(out[i].Amount, 10)
		aj, _ := new(big.Int).SetString(out[j].Amount, 10)
		if ai == nil || aj == nil {
			return out[i].Symbol < out[j].Symbol
		}
		switch ai.Cmp(aj) {
		case 1:
			return true
		case -1:
			return false
		}
		return out[i].Symbol < out[j].Symbol
	})
	return out, nil
}

