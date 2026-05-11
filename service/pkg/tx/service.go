// Package tx contains the transaction-related use cases: sign messages,
// send native + ERC-20 transactions, internal transfers between a user's
// wallets, and history pagination.
//
// Per-wallet nonce safety:
//
//   The lockFor() helper returns a *sync.Mutex keyed by wallet address. The
//   send path holds it across PendingNonce -> build -> sign -> broadcast and
//   releases it before WaitMined (which a separate ConfirmationWorker handles).
//   This serializes outbound txs from a single wallet without serializing
//   across wallets.
package tx

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/google/uuid"
	"log/slog"

	"github.com/patrickballarano/vencura/service/internal/chain"
	"github.com/patrickballarano/vencura/service/internal/chain/erc20"
	vencrypto "github.com/patrickballarano/vencura/service/internal/crypto"
	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/internal/repository"
)

// MaxMemoBytes is the per-tx memo size cap. Etherscan's UTF-8 input-data view
// truncates around 1KB, and a Venmo-style note rarely needs more than a tweet.
const MaxMemoBytes = 256

// Default gas limits per kind. ERC-20 transfer is generously sized; unused
// gas is refunded by the EVM.
//
// gasLimitNative is the bare 21_000 minimum for an empty-calldata value
// transfer. When we attach memo bytes to a native send, we add the
// per-byte calldata cost (EIP-2028) on top — see intrinsicDataGas below.
const (
	gasLimitNative uint64 = 21_000
	gasLimitERC20  uint64 = 100_000
)

// FriendChecker is the surface tx.Service needs from friend.Service.
type FriendChecker interface {
	AreFriends(ctx context.Context, a, b string) (bool, error)
}

// PrimaryFinder is the surface tx.Service needs to look up a friend's
// primary wallet (any *wallet.Service or *sqlite.WalletRepo satisfies this).
type PrimaryFinder interface {
	FindPrimary(ctx context.Context, userID string) (*domain.Wallet, error)
}

type Service struct {
	wallets   repository.WalletRepo
	txs       repository.TxRepo
	chain     chain.ChainClient
	sealer    *vencrypto.Sealer
	log       *slog.Logger
	friends   FriendChecker
	primaries PrimaryFinder

	now      func() time.Time
	chainID  *big.Int     // cached after first lookup
	chainMu  sync.Mutex   // guards chainID
	locksMap sync.Map     // map[common.Address]*sync.Mutex
}

func New(
	wallets repository.WalletRepo,
	txs repository.TxRepo,
	ch chain.ChainClient,
	sealer *vencrypto.Sealer,
	log *slog.Logger,
) *Service {
	return &Service{
		wallets: wallets, txs: txs, chain: ch, sealer: sealer,
		log: log, now: time.Now,
	}
}

// WithFriends wires in the friendship + primary-wallet dependencies needed
// for SendToFriend. Returns the receiver for chaining at construction time.
func (s *Service) WithFriends(friends FriendChecker, primaries PrimaryFinder) *Service {
	s.friends = friends
	s.primaries = primaries
	return s
}

// SignMessage signs an arbitrary message with the wallet's key per EIP-191.
// Returns the signature and the wallet's address (callers can verify both
// match against the recovered signer).
func (s *Service) SignMessage(ctx context.Context, userID, walletID, message string) ([]byte, string, error) {
	w, err := s.loadOwned(ctx, userID, walletID)
	if err != nil {
		return nil, "", err
	}
	priv, err := s.unsealKey(w)
	if err != nil {
		return nil, "", err
	}
	defer vencrypto.Wipe(priv)

	sig, err := chain.SignMessage(priv, []byte(message))
	if err != nil {
		return nil, "", fmt.Errorf("sign: %w", err)
	}
	return sig, w.Address, nil
}

// SendInput captures the parameters for Send.
type SendInput struct {
	UserID     string
	WalletID   string
	To         string  // hex address
	Amount     *big.Int
	Token      string  // hex address; "" means native
	Kind       domain.TxKind        // optional; defaults to TxKindSend
	Visibility domain.TxVisibility  // optional; defaults to VisibilityFriends
	// RecipientWalletID, when set, names a known VenCura wallet on the
	// receiving end of the tx. Send persists a mirror row on it so the
	// recipient sees the tx in their wallet history. Used by InternalTransfer
	// (recipient = caller's other wallet) and SendToFriend (recipient =
	// friend's primary wallet).
	RecipientWalletID string
	// Memo is an optional UTF-8 note attached to the send. ≤MaxMemoBytes.
	// Persisted on the row regardless of whether it lands on-chain (an ERC-20
	// preflight failure drops the bytes from broadcast but keeps the row
	// memo populated).
	Memo string
}

// Send broadcasts a transaction. It returns the persisted Tx row (status
// pending) and the broadcast hash. The ConfirmationWorker will later flip
// status to confirmed/failed/dropped.
func (s *Service) Send(ctx context.Context, in SendInput) (*domain.Tx, error) {
	if in.Amount == nil || in.Amount.Sign() < 0 {
		return nil, fmt.Errorf("%w: amount must be non-negative", domain.ErrInvalid)
	}
	if !common.IsHexAddress(in.To) {
		return nil, fmt.Errorf("%w: 'to' address", domain.ErrInvalid)
	}
	if in.Token != "" && !common.IsHexAddress(in.Token) {
		return nil, fmt.Errorf("%w: token address", domain.ErrInvalid)
	}
	if in.Kind == "" {
		in.Kind = domain.TxKindSend
	}
	if in.Visibility == "" {
		in.Visibility = domain.VisibilityFriends
	}
	if !domain.IsValidVisibility(in.Visibility) {
		return nil, fmt.Errorf("%w: visibility", domain.ErrInvalid)
	}
	memo := strings.TrimSpace(in.Memo)
	memoBytes := []byte(memo)
	if len(memoBytes) > MaxMemoBytes {
		return nil, fmt.Errorf("%w: memo exceeds %d bytes", domain.ErrInvalid, MaxMemoBytes)
	}
	if len(memoBytes) > 0 && !utf8.Valid(memoBytes) {
		return nil, fmt.Errorf("%w: memo must be valid UTF-8", domain.ErrInvalid)
	}

	w, err := s.loadOwned(ctx, in.UserID, in.WalletID)
	if err != nil {
		return nil, err
	}
	walletAddr := common.HexToAddress(w.Address)

	chainID, err := s.getChainID(ctx)
	if err != nil {
		return nil, fmt.Errorf("chain id: %w", err)
	}
	gas, err := s.chain.GasParams(ctx)
	if err != nil {
		return nil, fmt.Errorf("gas params: %w", err)
	}

	// Build tx skeleton (nonce filled inside the lock).
	var (
		toForTx     common.Address
		value       *big.Int
		data        []byte
		gasLim      uint64
		toRec       string
		tokenP      *string
		memoOnChain bool
	)
	if in.Token == "" {
		toForTx = common.HexToAddress(in.To)
		value = new(big.Int).Set(in.Amount)
		gasLim = gasLimitNative
		toRec = toForTx.Hex()
		// Native ETH transfers don't ABI-decode tx.Data; appending UTF-8 memo
		// bytes is the canonical "ETH transfer with memo" pattern Etherscan
		// renders via "Input Data → View as UTF-8". No simulation needed —
		// any non-empty Data is valid for value transfers to an EOA.
		//
		// Intrinsic gas: empty-data value transfers cost 21_000. Each byte of
		// calldata adds EIP-2028 cost (16 non-zero, 4 zero). Without bumping
		// the limit, the chain rejects with "intrinsic gas too low" the moment
		// a memo is attached.
		if len(memoBytes) > 0 {
			data = append([]byte(nil), memoBytes...)
			memoOnChain = true
			gasLim += intrinsicDataGas(data)
		}
	} else {
		token := common.HexToAddress(in.Token)
		recipient := common.HexToAddress(in.To)
		var packErr error
		data, packErr = erc20.TransferDataWithMemo(recipient, in.Amount, memoBytes)
		if packErr != nil {
			return nil, fmt.Errorf("erc20 pack: %w", packErr)
		}
		toForTx = token  // tx.To = token contract; recipient is in calldata
		value = new(big.Int) // 0 for ERC-20
		gasLim = gasLimitERC20
		toRec = recipient.Hex()
		tokenAddr := token.Hex()
		tokenP = &tokenAddr

		// Pre-flight when we appended memo bytes. Standard ERC-20s (≥95% of
		// tokens) ignore trailing bytes, but a token that validates
		// msg.data.length will revert. eth_call surfaces that without the
		// user paying gas; on revert we drop the memo from broadcast but
		// keep it on the persisted row so the SPA can show "📎 saved".
		if len(memoBytes) > 0 {
			if simErr := s.chain.Simulate(ctx, common.HexToAddress(w.Address), token, big.NewInt(0), data); simErr != nil {
				s.log.Warn("erc20 memo preflight reverted; falling back to off-chain memo only",
					"wallet", w.Address,
					"token", token.Hex(),
					"err", simErr,
				)
				plain, packErr := erc20.TransferData(recipient, in.Amount)
				if packErr != nil {
					return nil, fmt.Errorf("erc20 pack fallback: %w", packErr)
				}
				data = plain
				memoOnChain = false
			} else {
				memoOnChain = true
			}
		}
	}

	priv, err := s.unsealKey(w)
	if err != nil {
		return nil, err
	}
	defer vencrypto.Wipe(priv)

	// --- Critical section: nonce → build → sign → broadcast.
	lock := s.lockFor(walletAddr)
	lock.Lock()
	defer lock.Unlock()

	nonce, err := s.chain.PendingNonce(ctx, walletAddr)
	if err != nil {
		return nil, fmt.Errorf("nonce: %w", err)
	}
	rawTx := types.NewTx(&types.DynamicFeeTx{
		ChainID:   chainID,
		Nonce:     nonce,
		GasTipCap: gas.TipCap,
		GasFeeCap: gas.FeeCap,
		Gas:       gasLim,
		To:        &toForTx,
		Value:     value,
		Data:      data,
	})
	signedTx, err := chain.SignTx(priv, rawTx, chainID)
	if err != nil {
		return nil, fmt.Errorf("sign tx: %w", err)
	}
	encoded, err := chain.EncodeTx(signedTx)
	if err != nil {
		return nil, fmt.Errorf("encode tx: %w", err)
	}
	hash, err := s.chain.SendRawTx(ctx, encoded)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", domain.ErrChainRejected, err.Error())
	}

	var memoCol *string
	if memo != "" {
		m := memo
		memoCol = &m
	}
	row := &domain.Tx{
		ID:           uuid.NewString(),
		WalletID:     w.ID,
		Hash:         hash.Hex(),
		FromAddr:     walletAddr.Hex(),
		ToAddr:       toRec,
		Amount:       in.Amount.String(),
		TokenAddress: tokenP,
		Kind:         in.Kind,
		Status:       domain.TxPending,
		Visibility:   in.Visibility,
		Memo:         memoCol,
		MemoOnChain:  memoOnChain,
		CreatedAt:    s.now().UTC(),
	}
	if err := s.txs.Create(ctx, row); err != nil {
		return nil, fmt.Errorf("persist tx: %w", err)
	}

	// Auto-resolve recipient wallet from the on-chain destination. This makes
	// "send to friend's address by paste" behave identically to "send to
	// friend by name": the recipient sees the tx in their wallet history.
	// Best-effort — a miss (address isn't a known VenCura wallet) just means
	// no mirror, which is correct for genuine external sends.
	if in.RecipientWalletID == "" {
		if rw, lookupErr := s.wallets.FindByAddress(ctx, toRec); lookupErr == nil {
			in.RecipientWalletID = rw.ID
		}
	}

	// Mirror row for the recipient (when known): same hash, perspective
	// flipped to "received" so the recipient's wallet history shows it.
	// Same wallet on both sides is impossible at this point (Send rejects
	// to == from at validation upstream); the mirror is a separate row,
	// not a duplicate of the sender's.
	if in.RecipientWalletID != "" && in.RecipientWalletID != w.ID {
		mirror := &domain.Tx{
			ID:           uuid.NewString(),
			WalletID:     in.RecipientWalletID,
			Hash:         hash.Hex(),
			FromAddr:     walletAddr.Hex(),
			ToAddr:       toRec,
			Amount:       in.Amount.String(),
			TokenAddress: tokenP,
			Kind:         domain.TxKindReceived,
			Status:       domain.TxPending,
			Visibility:   in.Visibility,
			Memo:         memoCol,
			MemoOnChain:  memoOnChain,
			CreatedAt:    s.now().UTC(),
		}
		if err := s.txs.Create(ctx, mirror); err != nil {
			// Don't fail the whole send for a mirror persistence error;
			// the on-chain tx is already broadcast. Log loudly so we can
			// trace stuck recipient histories.
			s.log.Error("mirror row persist failed",
				"hash", hash.Hex(),
				"recipient_wallet_id", in.RecipientWalletID,
				"err", err,
			)
		}
	}
	return row, nil
}

// InternalTransfer sends from one of the user's wallets to another of the
// same user's wallets. Implementation calls Send with kind=internal after
// verifying both wallets belong to the user.
//
// Default visibility for internal transfers is `private` ("moving my own
// money" rarely needs to broadcast to friends); the caller can override.
func (s *Service) InternalTransfer(ctx context.Context, userID, fromWalletID, toWalletID string, amount *big.Int, token string, visibility domain.TxVisibility, memo string) (*domain.Tx, error) {
	if fromWalletID == toWalletID {
		return nil, fmt.Errorf("%w: cannot transfer to self", domain.ErrInvalid)
	}
	to, err := s.loadOwned(ctx, userID, toWalletID)
	if err != nil {
		return nil, err
	}
	if visibility == "" {
		visibility = domain.VisibilityPrivate
	}
	return s.Send(ctx, SendInput{
		UserID:            userID,
		WalletID:          fromWalletID,
		To:                to.Address,
		Amount:            amount,
		Token:             token,
		Kind:              domain.TxKindInternal,
		Visibility:        visibility,
		RecipientWalletID: to.ID, // mirror so the destination wallet's history shows it
		Memo:              memo,
	})
}

// SendToFriend sends from fromWalletID to the friend's primary wallet.
// Verifies that callerID and friendUserID are accepted friends; returns
// ErrForbidden otherwise. Returns ErrFriendHasNoWallet if the friend has
// no primary wallet on file.
//
// Default visibility is `friends` (it's a social action by definition).
func (s *Service) SendToFriend(ctx context.Context, callerID, fromWalletID, friendUserID string, amount *big.Int, token string, visibility domain.TxVisibility, memo string) (*domain.Tx, error) {
	if s.friends == nil || s.primaries == nil {
		return nil, fmt.Errorf("tx: SendToFriend requires friends + primaries deps")
	}
	ok, err := s.friends.AreFriends(ctx, callerID, friendUserID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, domain.ErrForbidden
	}
	primary, err := s.primaries.FindPrimary(ctx, friendUserID)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, domain.ErrFriendHasNoWallet
	}
	if err != nil {
		return nil, err
	}
	if visibility == "" {
		visibility = domain.VisibilityFriends
	}
	return s.Send(ctx, SendInput{
		UserID:            callerID,
		WalletID:          fromWalletID,
		To:                primary.Address,
		Amount:             amount,
		Token:             token,
		Kind:              domain.TxKindFriend,
		Visibility:        visibility,
		RecipientWalletID: primary.ID, // mirror onto friend's primary wallet
		Memo:              memo,
	})
}

// History returns transactions for a wallet (newest first), paginated by cursor.
func (s *Service) History(ctx context.Context, userID, walletID string, limit int, cursor string) ([]*domain.Tx, error) {
	if _, err := s.loadOwned(ctx, userID, walletID); err != nil {
		return nil, err
	}
	return s.txs.ListByWallet(ctx, walletID, limit, cursor)
}

// FindByHash returns a transaction by its hash. Visible to the wallet's
// owner only.
func (s *Service) FindByHash(ctx context.Context, userID, hash string) (*domain.Tx, error) {
	hash = strings.TrimSpace(hash)
	t, err := s.txs.FindByHash(ctx, hash)
	if err != nil {
		return nil, err
	}
	if _, err := s.loadOwned(ctx, userID, t.WalletID); err != nil {
		// Map ownership failure to NotFound to avoid leaking existence.
		if errors.Is(err, domain.ErrNotFound) {
			return nil, domain.ErrNotFound
		}
		return nil, err
	}
	return t, nil
}

// helpers

func (s *Service) loadOwned(ctx context.Context, userID, walletID string) (*domain.Wallet, error) {
	w, err := s.wallets.FindByID(ctx, walletID)
	if err != nil {
		return nil, err
	}
	if w.UserID != userID {
		return nil, domain.ErrNotFound
	}
	return w, nil
}

func (s *Service) unsealKey(w *domain.Wallet) ([]byte, error) {
	return s.sealer.Open(vencrypto.Envelope{
		Ciphertext: w.EncryptedPrivKey,
		KeyNonce:   w.KeyNonce,
		WrappedDEK: w.WrappedDEK,
		DEKNonce:   w.DEKNonce,
	})
}

func (s *Service) getChainID(ctx context.Context) (*big.Int, error) {
	s.chainMu.Lock()
	defer s.chainMu.Unlock()
	if s.chainID != nil {
		return new(big.Int).Set(s.chainID), nil
	}
	id, err := s.chain.ChainID(ctx)
	if err != nil {
		return nil, err
	}
	s.chainID = new(big.Int).Set(id)
	return id, nil
}

// intrinsicDataGas returns the minimum gas a tx must commit for `data` bytes
// of calldata. The chain enforces the larger of two pricing schedules:
//
//   - EIP-2028 (Istanbul, standard cost):    16 per non-zero byte, 4 per zero.
//   - EIP-7623 (Prague, calldata floor):     40 per non-zero byte, 10 per zero
//     (i.e. 10 gas per "token", where non-zero=4 tokens, zero=1 token).
//
// EIP-7623's floor is strictly larger whenever data is non-empty, so on
// post-Prague networks (Sepolia + mainnet, since May 2025) it dominates.
// We still compute both and return the max so this stays correct on any
// hypothetical pre-Prague chain.
//
// Without this bump on a memo-bearing native send, the chain rejects with
// "intrinsic gas too low" since the bare 21_000 only covers an
// empty-calldata value transfer.
func intrinsicDataGas(data []byte) uint64 {
	const (
		standardPerNonZero uint64 = 16 // EIP-2028
		standardPerZero    uint64 = 4
		floorPerNonZero    uint64 = 40 // EIP-7623: 4 tokens × 10 gas/token
		floorPerZero       uint64 = 10 // EIP-7623: 1 token × 10 gas/token
	)
	var standard, floor uint64
	for _, b := range data {
		if b == 0 {
			standard += standardPerZero
			floor += floorPerZero
		} else {
			standard += standardPerNonZero
			floor += floorPerNonZero
		}
	}
	if floor > standard {
		return floor
	}
	return standard
}

func (s *Service) lockFor(addr common.Address) *sync.Mutex {
	if m, ok := s.locksMap.Load(addr); ok {
		return m.(*sync.Mutex)
	}
	m, _ := s.locksMap.LoadOrStore(addr, &sync.Mutex{})
	return m.(*sync.Mutex)
}
