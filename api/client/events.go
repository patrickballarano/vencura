package client

import (
	"encoding/json"
	"time"
)

// EventKind enumerates the notification kinds the server emits over SSE.
// Mirrors domain.NotificationKind in service/internal/domain/domain.go.
type EventKind string

const (
	EventFriendRequestReceived EventKind = "friend_request_received"
	EventFriendRequestAccepted EventKind = "friend_request_accepted"
	EventTxTerminal            EventKind = "tx_terminal"
	EventTxReceived            EventKind = "tx_received"
)

// Event is a single notification surfaced by SubscribeNotifications.
// Exactly one of the typed-payload pointers is non-nil, matching Kind.
// Unknown kinds (added server-side after the SDK was built) leave all
// pointers nil but populate Raw so forward-compat callers can decode them.
type Event struct {
	Kind      EventKind
	Raw       json.RawMessage
	CreatedAt time.Time // server doesn't currently send this; reserved

	FriendRequestReceived *FriendRequestReceivedPayload
	FriendRequestAccepted *FriendRequestAcceptedPayload
	TxTerminal            *TxTerminalPayload
	TxReceived            *TxReceivedPayload
}

// TxTerminalPayload is the body of a "tx_terminal" event — the
// ConfirmationWorker emits one per sender row when a pending tx reaches
// confirmed / failed / dropped.
type TxTerminalPayload struct {
	Hash         string `json:"hash"`
	WalletID     string `json:"wallet_id"`
	Status       string `json:"status"`
	To           string `json:"to"`
	From         string `json:"from"`
	Amount       string `json:"amount"`
	Kind         string `json:"kind"`
	TokenAddress string `json:"token_address,omitempty"`
	Error        string `json:"error,omitempty"`
}

// TxReceivedPayload is the body of a "tx_received" event — fired when a
// mirror row (kind=received) reaches a terminal state. Same shape as
// TxTerminalPayload plus an optional sender email when the sender is a
// known VenCura user.
type TxReceivedPayload struct {
	TxTerminalPayload
	FromEmail string `json:"from_email,omitempty"`
}

// FriendRequestReceivedPayload is the body of a "friend_request_received"
// event, fired on the recipient when someone sends them a friend request.
type FriendRequestReceivedPayload struct {
	FromUserID string `json:"from_user_id"`
	FromEmail  string `json:"from_email,omitempty"`
}

// FriendRequestAcceptedPayload is the body of a "friend_request_accepted"
// event, fired on the original sender when their request is accepted.
type FriendRequestAcceptedPayload struct {
	ByUserID string `json:"by_user_id"`
	ByEmail  string `json:"by_email,omitempty"`
}

// notificationWrapper mirrors the JSON shape the server writes to each
// SSE data line. The server hands the *domain.Notification verbatim to
// json.Marshal, so the SDK receives the wrapper here and the actual
// payload object is a JSON-encoded *string* in the Payload field — we
// re-Unmarshal it on the way out.
type notificationWrapper struct {
	ID        string    `json:"id"`
	Kind      string    `json:"kind"`
	Payload   string    `json:"payload"`
	CreatedAt time.Time `json:"created_at"`
}

// decodeEvent unwraps the Notification envelope the server writes, then
// fills the right typed-payload pointer based on Kind. Unknown kinds
// leave all typed pointers nil — caller can still read Raw.
func decodeEvent(kindFromHeader EventKind, data []byte) (*Event, error) {
	var w notificationWrapper
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, err
	}
	// Trust the body Kind over the SSE event-line kind. They should match,
	// but the body is what the server's domain layer authored.
	kind := EventKind(w.Kind)
	if kind == "" {
		kind = kindFromHeader
	}
	inner := []byte(w.Payload)

	ev := &Event{
		Kind:      kind,
		Raw:       append(json.RawMessage(nil), inner...),
		CreatedAt: w.CreatedAt,
	}
	switch kind {
	case EventTxTerminal:
		var p TxTerminalPayload
		if err := json.Unmarshal(inner, &p); err != nil {
			return nil, err
		}
		ev.TxTerminal = &p
	case EventTxReceived:
		var p TxReceivedPayload
		if err := json.Unmarshal(inner, &p); err != nil {
			return nil, err
		}
		ev.TxReceived = &p
	case EventFriendRequestReceived:
		var p FriendRequestReceivedPayload
		if err := json.Unmarshal(inner, &p); err != nil {
			return nil, err
		}
		ev.FriendRequestReceived = &p
	case EventFriendRequestAccepted:
		var p FriendRequestAcceptedPayload
		if err := json.Unmarshal(inner, &p); err != nil {
			return nil, err
		}
		ev.FriendRequestAccepted = &p
	}
	return ev, nil
}
