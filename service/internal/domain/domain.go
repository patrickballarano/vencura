// Package domain holds the core entities and sentinel errors for VenCura.
//
// Entities are plain data with no behavior. Persistence concerns (column tags,
// scanners) live in the repository layer; chain concerns live in the chain
// layer. This package is the dependency-free center of the codebase.
package domain

import (
	"errors"
	"math/big"
	"time"
)

// User identifies an authenticated principal.
type User struct {
	ID           string    `db:"id"            json:"id"`
	Email        string    `db:"email"         json:"email"`
	PasswordHash string    `db:"password_hash" json:"-"`
	CreatedAt    time.Time `db:"created_at"    json:"created_at"`
	UpdatedAt    time.Time `db:"updated_at"    json:"updated_at"`
}

// Wallet is a custodial Ethereum EOA owned by a user.
//
// The private key is stored in two encrypted forms:
//   - encrypted_priv_key (AES-256-GCM, key = DEK, nonce = key_nonce)
//   - wrapped_dek        (AES-256-GCM, key = master KEK, nonce = dek_nonce)
//
// Plaintext keys exist only inside signer calls.
type Wallet struct {
	ID               string    `db:"id"                  json:"id"`
	UserID           string    `db:"user_id"             json:"user_id"`
	Name             string    `db:"name"                json:"name"`
	Address          string    `db:"address"             json:"address"`
	EncryptedPrivKey []byte    `db:"encrypted_priv_key"  json:"-"`
	KeyNonce         []byte    `db:"key_nonce"           json:"-"`
	WrappedDEK       []byte    `db:"wrapped_dek"         json:"-"`
	DEKNonce         []byte    `db:"dek_nonce"           json:"-"`
	IsPrimary        bool      `db:"is_primary"          json:"is_primary"`
	CreatedAt        time.Time `db:"created_at"          json:"created_at"`
}

// TxKind distinguishes a generic send from a same-user internal transfer or
// a friend-to-friend send (all are on-chain, but tagged for clearer UX).
type TxKind string

const (
	TxKindSend     TxKind = "send"
	TxKindInternal TxKind = "internal"
	TxKindFriend   TxKind = "friend"
	// TxKindReceived marks a "mirror" row persisted on the recipient's wallet
	// when the sender used internal-transfer or send-to-friend. Same hash as
	// the sender row; lets the recipient see the tx in their wallet history.
	TxKindReceived TxKind = "received"
)

// TxVisibility controls who sees a transaction in feeds. Default is "friends".
type TxVisibility string

const (
	VisibilityPublic  TxVisibility = "public"  // (reserved; behaves like friends in v2)
	VisibilityFriends TxVisibility = "friends"
	VisibilityPrivate TxVisibility = "private"
)

// IsValidVisibility reports whether v is a recognized visibility value.
func IsValidVisibility(v TxVisibility) bool {
	switch v {
	case VisibilityPublic, VisibilityFriends, VisibilityPrivate:
		return true
	}
	return false
}

// TxStatus mirrors the lifecycle of a broadcast transaction.
type TxStatus string

const (
	TxPending   TxStatus = "pending"
	TxConfirmed TxStatus = "confirmed"
	TxFailed    TxStatus = "failed"
	TxDropped   TxStatus = "dropped"
)

// Tx records a transaction we broadcast (or that affected one of our wallets).
//
// Amount is stored as a decimal string so big.Int values fit in SQLite without
// precision loss. Use AmountBig / SetAmount to round-trip.
type Tx struct {
	ID           string       `db:"id"            json:"id"`
	WalletID     string       `db:"wallet_id"     json:"wallet_id"`
	Hash         string       `db:"hash"          json:"hash"`
	FromAddr     string       `db:"from_addr"     json:"from"`
	ToAddr       string       `db:"to_addr"       json:"to"`
	Amount       string       `db:"amount"        json:"amount"`
	TokenAddress *string      `db:"token_address" json:"token_address,omitempty"`
	Kind         TxKind       `db:"kind"          json:"kind"`
	Status       TxStatus     `db:"status"        json:"status"`
	Visibility   TxVisibility `db:"visibility"    json:"visibility"`
	BlockNumber  *int64       `db:"block_number"  json:"block_number,omitempty"`
	GasUsed      *int64       `db:"gas_used"      json:"gas_used,omitempty"`
	FeeWei       *string      `db:"fee_wei"       json:"fee_wei,omitempty"`
	Error        *string      `db:"error"         json:"error,omitempty"`
	// Memo is the optional UTF-8 note attached to the send. Persisted on every
	// row regardless of whether it landed on-chain — the SPA renders it from
	// the DB rather than re-decoding our calldata.
	Memo         *string      `db:"memo"          json:"memo,omitempty"`
	// MemoOnChain is true when the memo was embedded in tx.Data. Native sends
	// always set this when memo is present; ERC-20 sends require a successful
	// eth_call pre-flight (some non-conformant tokens revert on trailing bytes).
	MemoOnChain  bool         `db:"memo_on_chain" json:"memo_on_chain"`
	CreatedAt    time.Time    `db:"created_at"    json:"created_at"`
	ConfirmedAt  *time.Time   `db:"confirmed_at"  json:"confirmed_at,omitempty"`
}

// AmountBig parses Amount into a *big.Int. Returns nil if Amount is empty
// or unparseable (treat as zero).
func (t *Tx) AmountBig() *big.Int {
	if t.Amount == "" {
		return new(big.Int)
	}
	n, ok := new(big.Int).SetString(t.Amount, 10)
	if !ok {
		return new(big.Int)
	}
	return n
}

// SetAmount stores n as a decimal string.
func (t *Tx) SetAmount(n *big.Int) {
	if n == nil {
		t.Amount = "0"
		return
	}
	t.Amount = n.String()
}

// FriendshipStatus is the lifecycle state of a friend relationship.
type FriendshipStatus string

const (
	FriendshipPending  FriendshipStatus = "pending"
	FriendshipAccepted FriendshipStatus = "accepted"
	FriendshipDeclined FriendshipStatus = "declined"
)

// Friendship is a single canonical row per user-pair (UserA < UserB).
// Use CanonicalPair to derive UserA / UserB from any two ids.
type Friendship struct {
	UserA     string           `db:"user_a"      json:"user_a"`
	UserB     string           `db:"user_b"      json:"user_b"`
	Status    FriendshipStatus `db:"status"      json:"status"`
	Initiator string           `db:"initiator"   json:"initiator"`
	CreatedAt time.Time        `db:"created_at"  json:"created_at"`
	UpdatedAt time.Time        `db:"updated_at"  json:"updated_at"`
}

// CanonicalPair returns (lo, hi) for the two ids in lexicographic order. The
// friendships table's CHECK constraint requires user_a < user_b.
func CanonicalPair(a, b string) (string, string) {
	if a < b {
		return a, b
	}
	return b, a
}

// Other returns the user id that isn't `me` from the pair. Caller is expected
// to have verified `me` is one of UserA or UserB.
func (f *Friendship) Other(me string) string {
	if f.UserA == me {
		return f.UserB
	}
	return f.UserA
}

// NotificationKind enumerates the notification types we emit.
type NotificationKind string

const (
	NotifFriendRequestReceived NotificationKind = "friend_request_received"
	NotifFriendRequestAccepted NotificationKind = "friend_request_accepted"
	NotifTxTerminal            NotificationKind = "tx_terminal"
	// NotifTxReceived fires when an incoming tx (mirror row, kind=received)
	// reaches a terminal state — i.e. someone you know just sent you crypto.
	NotifTxReceived            NotificationKind = "tx_received"
)

// Notification is a per-user event row. payload is a JSON blob whose shape
// varies by kind — see service/pkg/notification for the canonical payloads.
type Notification struct {
	ID        string           `db:"id"         json:"id"`
	UserID    string           `db:"user_id"    json:"-"`
	Kind      NotificationKind `db:"kind"       json:"kind"`
	Payload   string           `db:"payload"    json:"payload"`
	ReadAt    *time.Time       `db:"read_at"    json:"read_at,omitempty"`
	CreatedAt time.Time        `db:"created_at" json:"created_at"`
}

// Sentinel errors. Services and handlers map these to HTTP statuses.
var (
	ErrNotFound           = errors.New("not found")
	ErrConflict           = errors.New("conflict")
	ErrUnauthorized       = errors.New("unauthorized")
	ErrForbidden          = errors.New("forbidden")
	ErrInvalid            = errors.New("invalid")
	ErrInsufficientFunds  = errors.New("insufficient funds")
	ErrChainRejected      = errors.New("chain rejected transaction")

	// v2: social-layer sentinels.
	ErrSelfFriend         = errors.New("cannot friend yourself")
	ErrAlreadyFriends     = errors.New("already friends")
	ErrNoSuchUser         = errors.New("no such user")
	ErrFriendHasNoWallet  = errors.New("friend has no wallet yet")
)
