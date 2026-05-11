// Package http hosts the HTTP transport. The bulk of it is generated from
// internal/api/openapi.yaml — this file implements the generated
// StrictServerInterface by delegating to existing services.
//
// Each method follows the same skeleton:
//
//   1. Validate input (mostly done by oapi-codegen via the request struct,
//      so this is a sanity check at most).
//   2. Call the relevant service.
//   3. On success: return the typed 2xx response object.
//   4. On error: classify domain sentinel → typed 4xx; bubble unexpected
//      errors so oapi-codegen renders 500.
package http

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/patrickballarano/vencura/api"
	"github.com/patrickballarano/vencura/service/internal/chain"
	"github.com/patrickballarano/vencura/service/internal/domain"
	"github.com/patrickballarano/vencura/service/pkg/feed"
	"github.com/patrickballarano/vencura/service/pkg/friend"
	"github.com/patrickballarano/vencura/service/pkg/notification"
	"github.com/patrickballarano/vencura/service/pkg/tx"
	"github.com/patrickballarano/vencura/service/pkg/user"
	"github.com/patrickballarano/vencura/service/pkg/wallet"
)

// validateMemo trims the memo, enforces the byte cap, and returns the cleaned
// value. It catches oversize memos at the HTTP boundary so the chain layer
// never sees them. The service layer re-validates (defense-in-depth + UTF-8).
func validateMemo(p *api.Memo) (string, error) {
	if p == nil {
		return "", nil
	}
	m := strings.TrimSpace(string(*p))
	if len(m) > tx.MaxMemoBytes {
		return "", fmt.Errorf("%w: memo exceeds %d bytes", domain.ErrInvalid, tx.MaxMemoBytes)
	}
	return m, nil
}

// Server is the StrictServerInterface implementation. One thin struct that
// wires every operation to the appropriate service.
type Server struct {
	Users  *user.Service
	Wallet *wallet.Service
	Tx     *tx.Service
	Friend *friend.Service
	Feed   *feed.Service
	Notif  *notification.Service
	Chain  chain.ChainClient
}

// Compile-time check.
var _ api.StrictServerInterface = (*Server)(nil)

// =============================================================================
// Auth
// =============================================================================

func (s *Server) RegisterUser(ctx context.Context, req api.RegisterUserRequestObject) (api.RegisterUserResponseObject, error) {
	if req.Body == nil {
		return api.RegisterUser400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: "missing body"}}, nil
	}
	u, tokens, err := s.Users.Register(ctx, string(req.Body.Email), req.Body.Password)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalid):
			return api.RegisterUser400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrConflict):
			return api.RegisterUser409JSONResponse{ConflictJSONResponse: api.ConflictJSONResponse{Error: err.Error()}}, nil
		}
		return nil, err
	}
	return api.RegisterUser201JSONResponse{
		User:    apiUser(u),
		Access:  tokens.Access,
		Refresh: tokens.Refresh,
	}, nil
}

func (s *Server) LoginUser(ctx context.Context, req api.LoginUserRequestObject) (api.LoginUserResponseObject, error) {
	if req.Body == nil {
		return api.LoginUser401JSONResponse{UnauthorizedJSONResponse: api.UnauthorizedJSONResponse{Error: "missing body"}}, nil
	}
	u, tokens, err := s.Users.Login(ctx, string(req.Body.Email), req.Body.Password)
	if err != nil {
		if errors.Is(err, domain.ErrUnauthorized) {
			return api.LoginUser401JSONResponse{UnauthorizedJSONResponse: api.UnauthorizedJSONResponse{Error: "invalid credentials"}}, nil
		}
		return nil, err
	}
	return api.LoginUser200JSONResponse{
		User:    apiUser(u),
		Access:  tokens.Access,
		Refresh: tokens.Refresh,
	}, nil
}

func (s *Server) RefreshToken(ctx context.Context, req api.RefreshTokenRequestObject) (api.RefreshTokenResponseObject, error) {
	if req.Body == nil {
		return api.RefreshToken401JSONResponse{UnauthorizedJSONResponse: api.UnauthorizedJSONResponse{Error: "missing body"}}, nil
	}
	access, err := s.Users.Refresh(ctx, req.Body.Refresh)
	if err != nil {
		return api.RefreshToken401JSONResponse{UnauthorizedJSONResponse: api.UnauthorizedJSONResponse{Error: err.Error()}}, nil
	}
	return api.RefreshToken200JSONResponse{Access: access}, nil
}

// =============================================================================
// Self / Users
// =============================================================================

func (s *Server) GetMe(ctx context.Context, _ api.GetMeRequestObject) (api.GetMeResponseObject, error) {
	uid := UserID(ctx)
	u, err := s.Users.Me(ctx, uid)
	if err != nil {
		return nil, err
	}
	return api.GetMe200JSONResponse{User: apiUser(u)}, nil
}

func (s *Server) SearchUserByEmail(ctx context.Context, req api.SearchUserByEmailRequestObject) (api.SearchUserByEmailResponseObject, error) {
	uid := UserID(ctx)
	u, err := s.Friend.FindByEmail(ctx, uid, string(req.Params.Email))
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalid):
			return api.SearchUserByEmail400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrNoSuchUser), errors.Is(err, domain.ErrNotFound):
			return api.SearchUserByEmail404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "no such user"}}, nil
		}
		return nil, err
	}
	return api.SearchUserByEmail200JSONResponse(apiUser(u)), nil
}

// =============================================================================
// Wallets
// =============================================================================

func (s *Server) ListWallets(ctx context.Context, _ api.ListWalletsRequestObject) (api.ListWalletsResponseObject, error) {
	uid := UserID(ctx)
	ws, err := s.Wallet.List(ctx, uid)
	if err != nil {
		return nil, err
	}
	out := make([]api.Wallet, 0, len(ws))
	for _, w := range ws {
		out = append(out, apiWallet(w))
	}
	return api.ListWallets200JSONResponse(out), nil
}

func (s *Server) CreateWallet(ctx context.Context, req api.CreateWalletRequestObject) (api.CreateWalletResponseObject, error) {
	name := ""
	if req.Body != nil && req.Body.Name != nil {
		name = *req.Body.Name
	}
	w, err := s.Wallet.Create(ctx, UserID(ctx), name)
	if err != nil {
		return nil, err
	}
	return api.CreateWallet201JSONResponse(apiWallet(w)), nil
}

func (s *Server) GetWallet(ctx context.Context, req api.GetWalletRequestObject) (api.GetWalletResponseObject, error) {
	w, err := s.Wallet.Get(ctx, UserID(ctx), req.WalletID)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return api.GetWallet404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	return api.GetWallet200JSONResponse(apiWallet(w)), nil
}

func (s *Server) GetWalletBalance(ctx context.Context, req api.GetWalletBalanceRequestObject) (api.GetWalletBalanceResponseObject, error) {
	token := ""
	if req.Params.Token != nil {
		token = *req.Params.Token
	}
	bal, err := s.Wallet.GetBalance(ctx, UserID(ctx), req.WalletID, token)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalid):
			return api.GetWalletBalance400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrNotFound):
			return api.GetWalletBalance404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	return api.GetWalletBalance200JSONResponse{
		Amount:   bal.Amount,
		Decimals: int(bal.Decimals),
		Symbol:   bal.Symbol,
	}, nil
}

func (s *Server) ListWalletTokens(ctx context.Context, req api.ListWalletTokensRequestObject) (api.ListWalletTokensResponseObject, error) {
	includeZero := boolPtr(req.Params.IncludeZero)
	refresh := boolPtr(req.Params.Refresh)
	rows, err := s.Wallet.ListTokenBalances(ctx, UserID(ctx), req.WalletID, includeZero, refresh)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return api.ListWalletTokens404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	out := make([]api.DetectedTokenBalance, 0, len(rows))
	for _, r := range rows {
		out = append(out, api.DetectedTokenBalance{
			Address:  r.Address,
			Symbol:   r.Symbol,
			Name:     r.Name,
			Decimals: int(r.Decimals),
			Amount:   r.Amount,
		})
	}
	return api.ListWalletTokens200JSONResponse(out), nil
}

func (s *Server) SignMessage(ctx context.Context, req api.SignMessageRequestObject) (api.SignMessageResponseObject, error) {
	if req.Body == nil || strings.TrimSpace(req.Body.Message) == "" {
		return api.SignMessage400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: "message required"}}, nil
	}
	sig, addr, err := s.Tx.SignMessage(ctx, UserID(ctx), req.WalletID, req.Body.Message)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalid):
			return api.SignMessage400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrNotFound):
			return api.SignMessage404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	return api.SignMessage200JSONResponse{
		Signature: "0x" + hex.EncodeToString(sig),
		Address:   addr,
	}, nil
}

func (s *Server) SendTransaction(ctx context.Context, req api.SendTransactionRequestObject) (api.SendTransactionResponseObject, error) {
	if req.Body == nil {
		return api.SendTransaction400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: "missing body"}}, nil
	}
	tok := strPtr(req.Body.Token)
	amount, err := ResolveAmount(ctx, s.Chain, req.Body.Amount, tok)
	if err != nil {
		return api.SendTransaction400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
	}
	memo, err := validateMemo(req.Body.Memo)
	if err != nil {
		return api.SendTransaction400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
	}
	row, err := s.Tx.Send(ctx, tx.SendInput{
		UserID:     UserID(ctx),
		WalletID:   req.WalletID,
		To:         req.Body.To,
		Amount:     amount,
		Token:      tok,
		Visibility: visibility(req.Body.Visibility),
		Memo:       memo,
	})
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalid):
			return api.SendTransaction400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrNotFound):
			return api.SendTransaction404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		case errors.Is(err, domain.ErrChainRejected):
			return api.SendTransaction422JSONResponse{UnprocessableEntityJSONResponse: api.UnprocessableEntityJSONResponse{Error: err.Error()}}, nil
		}
		return nil, err
	}
	return api.SendTransaction202JSONResponse(apiSendResp(row)), nil
}

func (s *Server) SendToFriend(ctx context.Context, req api.SendToFriendRequestObject) (api.SendToFriendResponseObject, error) {
	if req.Body == nil || strings.TrimSpace(req.Body.FriendUserId) == "" {
		return api.SendToFriend400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: "friend_user_id required"}}, nil
	}
	tok := strPtr(req.Body.Token)
	amount, err := ResolveAmount(ctx, s.Chain, req.Body.Amount, tok)
	if err != nil {
		return api.SendToFriend400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
	}
	memo, err := validateMemo(req.Body.Memo)
	if err != nil {
		return api.SendToFriend400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
	}
	row, err := s.Tx.SendToFriend(ctx, UserID(ctx), req.WalletID, req.Body.FriendUserId,
		amount, tok, visibility(req.Body.Visibility), memo)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalid):
			return api.SendToFriend400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrForbidden):
			return api.SendToFriend403JSONResponse{ForbiddenJSONResponse: api.ForbiddenJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrNotFound):
			return api.SendToFriend404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		case errors.Is(err, domain.ErrFriendHasNoWallet), errors.Is(err, domain.ErrChainRejected):
			return api.SendToFriend422JSONResponse{UnprocessableEntityJSONResponse: api.UnprocessableEntityJSONResponse{Error: err.Error()}}, nil
		}
		return nil, err
	}
	return api.SendToFriend202JSONResponse(apiSendResp(row)), nil
}

func (s *Server) InternalTransfer(ctx context.Context, req api.InternalTransferRequestObject) (api.InternalTransferResponseObject, error) {
	if req.Body == nil {
		return api.InternalTransfer400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: "missing body"}}, nil
	}
	tok := strPtr(req.Body.Token)
	amount, err := ResolveAmount(ctx, s.Chain, req.Body.Amount, tok)
	if err != nil {
		return api.InternalTransfer400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
	}
	memo, err := validateMemo(req.Body.Memo)
	if err != nil {
		return api.InternalTransfer400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
	}
	row, err := s.Tx.InternalTransfer(ctx, UserID(ctx), req.WalletID, req.Body.ToWalletId,
		amount, tok, visibility(req.Body.Visibility), memo)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalid):
			return api.InternalTransfer400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrNotFound):
			return api.InternalTransfer404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		case errors.Is(err, domain.ErrChainRejected):
			return api.InternalTransfer422JSONResponse{UnprocessableEntityJSONResponse: api.UnprocessableEntityJSONResponse{Error: err.Error()}}, nil
		}
		return nil, err
	}
	return api.InternalTransfer202JSONResponse(apiSendResp(row)), nil
}

func (s *Server) SetPrimaryWallet(ctx context.Context, req api.SetPrimaryWalletRequestObject) (api.SetPrimaryWalletResponseObject, error) {
	if err := s.Wallet.SetPrimary(ctx, UserID(ctx), req.WalletID); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return api.SetPrimaryWallet404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	return api.SetPrimaryWallet200Response{}, nil
}

func (s *Server) ListWalletTransactions(ctx context.Context, req api.ListWalletTransactionsRequestObject) (api.ListWalletTransactionsResponseObject, error) {
	cursor := strPtr(req.Params.Cursor)
	limit := intPtr(req.Params.Limit)
	rows, err := s.Tx.History(ctx, UserID(ctx), req.WalletID, limit, cursor)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return api.ListWalletTransactions404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	items := make([]api.Tx, 0, len(rows))
	for _, t := range rows {
		items = append(items, apiTx(t))
	}
	resp := api.TxHistoryPage{Items: items}
	if limit > 0 && len(items) == limit {
		next := items[len(items)-1].Id
		resp.NextCursor = &next
	}
	return api.ListWalletTransactions200JSONResponse(resp), nil
}

// =============================================================================
// Transactions (single)
// =============================================================================

func (s *Server) GetTransactionByHash(ctx context.Context, req api.GetTransactionByHashRequestObject) (api.GetTransactionByHashResponseObject, error) {
	t, err := s.Tx.FindByHash(ctx, UserID(ctx), req.Hash)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return api.GetTransactionByHash404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	return api.GetTransactionByHash200JSONResponse(apiTx(t)), nil
}

// =============================================================================
// Friends
// =============================================================================

func (s *Server) RequestFriendship(ctx context.Context, req api.RequestFriendshipRequestObject) (api.RequestFriendshipResponseObject, error) {
	if req.Body == nil {
		return api.RequestFriendship400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: "missing body"}}, nil
	}
	f, err := s.Friend.Request(ctx, UserID(ctx), string(req.Body.Email))
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalid), errors.Is(err, domain.ErrSelfFriend):
			return api.RequestFriendship400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrNoSuchUser):
			return api.RequestFriendship404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "no such user"}}, nil
		case errors.Is(err, domain.ErrAlreadyFriends), errors.Is(err, domain.ErrConflict):
			return api.RequestFriendship409JSONResponse{ConflictJSONResponse: api.ConflictJSONResponse{Error: err.Error()}}, nil
		}
		return nil, err
	}
	body := api.FriendshipStatus{Status: api.FriendshipStatusStatus(f.Status)}
	if f.Status == domain.FriendshipAccepted {
		return api.RequestFriendship200JSONResponse(body), nil
	}
	return api.RequestFriendship201JSONResponse(body), nil
}

func (s *Server) ListFriendRequests(ctx context.Context, req api.ListFriendRequestsRequestObject) (api.ListFriendRequestsResponseObject, error) {
	dir := api.Incoming
	if req.Params.Direction != nil {
		dir = *req.Params.Direction
	}
	uid := UserID(ctx)
	var rows []friend.Request
	var err error
	switch dir {
	case api.Outgoing:
		rows, err = s.Friend.ListOutgoing(ctx, uid)
	default:
		rows, err = s.Friend.ListIncoming(ctx, uid)
	}
	if err != nil {
		return nil, err
	}
	out := make([]api.FriendRequest, 0, len(rows))
	for _, r := range rows {
		out = append(out, api.FriendRequest{
			OtherUserId: r.OtherUserID,
			Email:       openapi_types.Email(r.Email),
			CreatedAt:   r.CreatedAt,
		})
	}
	return api.ListFriendRequests200JSONResponse(out), nil
}

func (s *Server) AcceptFriendRequest(ctx context.Context, req api.AcceptFriendRequestRequestObject) (api.AcceptFriendRequestResponseObject, error) {
	f, err := s.Friend.Accept(ctx, UserID(ctx), req.OtherUserID)
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalid):
			return api.AcceptFriendRequest400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrNotFound):
			return api.AcceptFriendRequest404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	return api.AcceptFriendRequest200JSONResponse{Status: api.FriendshipStatusStatus(f.Status)}, nil
}

func (s *Server) DeclineFriendRequest(ctx context.Context, req api.DeclineFriendRequestRequestObject) (api.DeclineFriendRequestResponseObject, error) {
	if err := s.Friend.Decline(ctx, UserID(ctx), req.OtherUserID); err != nil {
		switch {
		case errors.Is(err, domain.ErrInvalid):
			return api.DeclineFriendRequest400JSONResponse{BadRequestJSONResponse: api.BadRequestJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrNotFound):
			return api.DeclineFriendRequest404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	return api.DeclineFriendRequest204Response{}, nil
}

func (s *Server) CancelFriendRequest(ctx context.Context, req api.CancelFriendRequestRequestObject) (api.CancelFriendRequestResponseObject, error) {
	if err := s.Friend.Cancel(ctx, UserID(ctx), req.OtherUserID); err != nil {
		switch {
		case errors.Is(err, domain.ErrForbidden):
			return api.CancelFriendRequest403JSONResponse{ForbiddenJSONResponse: api.ForbiddenJSONResponse{Error: err.Error()}}, nil
		case errors.Is(err, domain.ErrNotFound):
			return api.CancelFriendRequest404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	return api.CancelFriendRequest204Response{}, nil
}

func (s *Server) ListFriends(ctx context.Context, _ api.ListFriendsRequestObject) (api.ListFriendsResponseObject, error) {
	rows, err := s.Friend.ListFriends(ctx, UserID(ctx))
	if err != nil {
		return nil, err
	}
	out := make([]api.Friend, 0, len(rows))
	for _, r := range rows {
		f := api.Friend{
			UserId: r.UserID,
			Email:  openapi_types.Email(r.Email),
			Since:  r.Since,
		}
		if r.PrimaryAddress != nil {
			f.PrimaryAddress = r.PrimaryAddress
		}
		out = append(out, f)
	}
	return api.ListFriends200JSONResponse(out), nil
}

func (s *Server) Unfriend(ctx context.Context, req api.UnfriendRequestObject) (api.UnfriendResponseObject, error) {
	if err := s.Friend.Unfriend(ctx, UserID(ctx), req.UserID); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return api.Unfriend404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	return api.Unfriend204Response{}, nil
}

// =============================================================================
// Feed
// =============================================================================

func (s *Server) GetFeed(ctx context.Context, req api.GetFeedRequestObject) (api.GetFeedResponseObject, error) {
	cursor := strPtr(req.Params.Cursor)
	limit := intPtrOr(req.Params.Limit, 30)
	page, err := s.Feed.Get(ctx, UserID(ctx), limit, cursor)
	if err != nil {
		return nil, err
	}
	items := make([]api.FeedItem, 0, len(page.Items))
	for _, it := range page.Items {
		items = append(items, apiFeedItem(it))
	}
	resp := api.FeedPage{Items: items}
	if page.NextCursor != "" {
		nc := page.NextCursor
		resp.NextCursor = &nc
	}
	return api.GetFeed200JSONResponse(resp), nil
}

// =============================================================================
// Notifications
// =============================================================================

func (s *Server) ListNotifications(ctx context.Context, req api.ListNotificationsRequestObject) (api.ListNotificationsResponseObject, error) {
	cursor := strPtr(req.Params.Cursor)
	limit := intPtrOr(req.Params.Limit, 30)
	unreadOnly := boolPtr(req.Params.UnreadOnly)
	uid := UserID(ctx)
	items, err := s.Notif.List(ctx, uid, limit, cursor, unreadOnly)
	if err != nil {
		return nil, err
	}
	count, err := s.Notif.UnreadCount(ctx, uid)
	if err != nil {
		return nil, err
	}
	out := make([]api.Notification, 0, len(items))
	for _, n := range items {
		out = append(out, apiNotification(n))
	}
	resp := api.NotificationListPage{Items: out, UnreadCount: count}
	if len(items) == limit && len(items) > 0 {
		nc := items[len(items)-1].ID
		resp.NextCursor = &nc
	}
	return api.ListNotifications200JSONResponse(resp), nil
}

func (s *Server) MarkNotificationRead(ctx context.Context, req api.MarkNotificationReadRequestObject) (api.MarkNotificationReadResponseObject, error) {
	if err := s.Notif.MarkRead(ctx, UserID(ctx), req.Id); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return api.MarkNotificationRead404JSONResponse{NotFoundJSONResponse: api.NotFoundJSONResponse{Error: "not found"}}, nil
		}
		return nil, err
	}
	return api.MarkNotificationRead204Response{}, nil
}

func (s *Server) MarkAllNotificationsRead(ctx context.Context, _ api.MarkAllNotificationsReadRequestObject) (api.MarkAllNotificationsReadResponseObject, error) {
	if err := s.Notif.MarkAllRead(ctx, UserID(ctx)); err != nil {
		return nil, err
	}
	return api.MarkAllNotificationsRead204Response{}, nil
}

// =============================================================================
// Conversion helpers (domain → api types)
// =============================================================================

func apiUser(u *domain.User) api.User {
	return api.User{
		Id:        u.ID,
		Email:     openapi_types.Email(u.Email),
		CreatedAt: u.CreatedAt,
	}
}

func apiWallet(w *domain.Wallet) api.Wallet {
	return api.Wallet{
		Id:        w.ID,
		Name:      w.Name,
		Address:   w.Address,
		IsPrimary: w.IsPrimary,
		CreatedAt: w.CreatedAt,
	}
}

func apiTx(t *domain.Tx) api.Tx {
	out := api.Tx{
		Id:          t.ID,
		WalletId:    t.WalletID,
		Hash:        t.Hash,
		From:        t.FromAddr,
		To:          t.ToAddr,
		Amount:      t.Amount,
		Kind:        string(t.Kind),
		Status:      string(t.Status),
		Visibility:  string(t.Visibility),
		Memo:        t.Memo,
		MemoOnChain: t.MemoOnChain,
		CreatedAt:   t.CreatedAt,
	}
	if t.TokenAddress != nil {
		out.TokenAddress = t.TokenAddress
	}
	if t.BlockNumber != nil {
		bn := int(*t.BlockNumber)
		out.BlockNumber = &bn
	}
	if t.GasUsed != nil {
		gu := int(*t.GasUsed)
		out.GasUsed = &gu
	}
	if t.FeeWei != nil {
		out.FeeWei = t.FeeWei
	}
	if t.Error != nil {
		out.Error = t.Error
	}
	if t.ConfirmedAt != nil {
		out.ConfirmedAt = t.ConfirmedAt
	}
	return out
}

func apiSendResp(t *domain.Tx) api.SendResp {
	return api.SendResp{TxHash: t.Hash, Status: string(t.Status)}
}

func apiFeedItem(it feed.Item) api.FeedItem {
	out := api.FeedItem{
		Id:          it.ID,
		Hash:        it.Hash,
		WalletId:    it.WalletID,
		ActorId:     it.ActorID,
		ActorEmail:  openapi_types.Email(it.ActorEmail),
		From:        it.From,
		To:          it.To,
		Amount:      it.Amount,
		Kind:        string(it.Kind),
		Status:      string(it.Status),
		Visibility:  string(it.Visibility),
		Memo:        it.Memo,
		MemoOnChain: it.MemoOnChain,
		CreatedAt:   it.CreatedAt,
	}
	if it.WalletName != "" {
		wn := it.WalletName
		out.WalletName = &wn
	}
	if it.RecipientUserID != nil {
		out.RecipientUserId = it.RecipientUserID
	}
	if it.RecipientEmail != nil {
		em := openapi_types.Email(*it.RecipientEmail)
		out.RecipientEmail = &em
	}
	if it.TokenAddress != nil {
		out.TokenAddress = it.TokenAddress
	}
	if it.BlockNumber != nil {
		bn := int(*it.BlockNumber)
		out.BlockNumber = &bn
	}
	if it.ConfirmedAt != nil {
		out.ConfirmedAt = it.ConfirmedAt
	}
	return out
}

func apiNotification(n *domain.Notification) api.Notification {
	out := api.Notification{
		Id:        n.ID,
		Kind:      string(n.Kind),
		Payload:   n.Payload,
		CreatedAt: n.CreatedAt,
	}
	if n.ReadAt != nil {
		out.ReadAt = n.ReadAt
	}
	return out
}

// =============================================================================
// Tiny utility helpers
// =============================================================================

// visibility coerces an *api.Visibility into a domain.TxVisibility, defaulting
// to the empty string so callers downstream can apply their per-flow defaults.
func visibility(v *api.Visibility) domain.TxVisibility {
	if v == nil {
		return ""
	}
	return domain.TxVisibility(*v)
}

func boolPtr(p *bool) bool {
	if p == nil {
		return false
	}
	return *p
}

func strPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func intPtr(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// intPtrOr returns *p when set; otherwise the supplied default.
func intPtrOr(p *int, def int) int {
	if p == nil {
		return def
	}
	return *p
}

// keep fmt import alive for future error formatting.
var _ = fmt.Sprintf
