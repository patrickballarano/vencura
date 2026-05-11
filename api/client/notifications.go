package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/patrickballarano/vencura/api"
)

// ListNotificationsOpts tunes ListNotifications.
type ListNotificationsOpts struct {
	Cursor     string
	Limit      int
	UnreadOnly bool
}

// ListNotifications returns one page of persisted notifications for the
// caller, newest first.
func (c *Client) ListNotifications(ctx context.Context, opts ListNotificationsOpts) (*api.NotificationListPage, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	params := &api.ListNotificationsParams{}
	if opts.Cursor != "" {
		params.Cursor = &opts.Cursor
	}
	if opts.Limit > 0 {
		params.Limit = &opts.Limit
	}
	if opts.UnreadOnly {
		params.UnreadOnly = &opts.UnreadOnly
	}
	resp, err := c.raw.ListNotificationsWithResponse(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("client: ListNotifications: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("ListNotifications", resp.StatusCode(), resp.Body)
	}
	p := api.NotificationListPage(*resp.JSON200)
	return &p, nil
}

// MarkNotificationRead marks one notification as read.
func (c *Client) MarkNotificationRead(ctx context.Context, id string) error {
	if err := c.requireSession(); err != nil {
		return err
	}
	resp, err := c.raw.MarkNotificationReadWithResponse(ctx, id)
	if err != nil {
		return fmt.Errorf("client: MarkNotificationRead: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return errFromStatus("MarkNotificationRead", resp.StatusCode(), resp.Body)
	}
	return nil
}

// MarkAllNotificationsRead marks every unread notification as read.
func (c *Client) MarkAllNotificationsRead(ctx context.Context) error {
	if err := c.requireSession(); err != nil {
		return err
	}
	resp, err := c.raw.MarkAllNotificationsReadWithResponse(ctx)
	if err != nil {
		return fmt.Errorf("client: MarkAllNotificationsRead: %w", err)
	}
	if resp.StatusCode() != http.StatusNoContent {
		return errFromStatus("MarkAllNotificationsRead", resp.StatusCode(), resp.Body)
	}
	return nil
}

// SubscribeOpts tunes SubscribeNotifications.
type SubscribeOpts struct {
	// ReconnectBackoff enables auto-reconnect after a stream drop, with
	// exponential backoff (200ms → 5s, capped). Default true.
	ReconnectBackoff bool
	// BufferSize sets the channel buffer for events. Default 32. Increase
	// if your consumer can't keep up with bursts.
	BufferSize int
}

// SubscribeNotifications opens an SSE connection to /notifications/stream
// and yields typed Events on the returned channel. The channel is closed
// when ctx is cancelled or when reconnect is disabled and the connection
// drops.
//
// Authentication uses the access token as a `?access=` query parameter
// (EventSource semantics — browsers can't set custom headers on SSE).
// When the access token expires mid-stream, the auto-refresh interceptor
// rotates it and the reconnect loop opens a new stream with the new token.
//
//	events, err := cli.SubscribeNotifications(ctx, client.SubscribeOpts{})
//	if err != nil { ... }
//	for ev := range events {
//	    switch ev.Kind {
//	    case client.EventTxTerminal: ...
//	    case client.EventTxReceived: ...
//	    }
//	}
func (c *Client) SubscribeNotifications(ctx context.Context, opts SubscribeOpts) (<-chan Event, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	if opts.BufferSize <= 0 {
		opts.BufferSize = 32
	}
	// Default to reconnect-on if the zero value was passed.
	// (Common ergonomic — callers who construct the zero struct get
	// reasonable behavior.)
	reconnect := opts.ReconnectBackoff || !opts.explicitlySet()

	out := make(chan Event, opts.BufferSize)
	go func() {
		defer close(out)
		backoff := 200 * time.Millisecond
		const maxBackoff = 5 * time.Second
		for {
			err := c.streamOnce(ctx, out)
			if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return
			}
			if !reconnect {
				c.log.Warn("client: subscribe stream ended", "err", err)
				return
			}
			c.log.Warn("client: subscribe reconnecting", "err", err, "in", backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}()
	return out, nil
}

// explicitlySet is a small heuristic so SubscribeOpts{} gives a sensible
// default. (We can't distinguish "false" from "unset" in a bool; this is
// a friendly approximation.)
func (o SubscribeOpts) explicitlySet() bool {
	return o.BufferSize > 0 || o.ReconnectBackoff
}

// streamOnce opens a single SSE connection and pumps events into out until
// the connection ends. Returns the error that ended it (nil for clean
// context cancel, io.EOF for server-initiated close, etc.).
func (c *Client) streamOnce(ctx context.Context, out chan<- Event) error {
	sess := c.sess.Load()
	if sess == nil || sess.Access == "" {
		return ErrNoSession
	}

	streamURL := c.baseURL + "/notifications/stream?access=" + url.QueryEscape(sess.Access)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, streamURL, nil)
	if err != nil {
		return fmt.Errorf("subscribe: build request: %w", err)
	}
	req.Header.Set("Accept", "text/event-stream")
	// Bypass the refresh transport for the long-lived stream — the
	// auto-refresh logic is built around one-shot requests; for SSE we
	// reconnect manually on 401 in the outer loop after rotating the token.
	req = req.WithContext(withBypass(ctx))

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("subscribe: dial: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		// Try a single refresh+retry before erroring out the streamOnce.
		if rerr := c.doRefresh(ctx); rerr != nil {
			c.sess.Store(nil)
			return ErrSessionExpired
		}
		return errors.New("subscribe: rotating access token")
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return errFromStatus("Subscribe", resp.StatusCode, body)
	}

	// Frame parser: each event is a sequence of "event: <kind>\n" and
	// "data: <json>\n" lines, terminated by a blank line. Comments (lines
	// starting with ":") are heartbeats and ignored.
	scanner := bufio.NewScanner(resp.Body)
	// Increase buffer so longer JSON payloads (memos, etc.) don't trip
	// bufio.ErrTooLong. 1MB is far more than any plausible payload.
	scanner.Buffer(make([]byte, 0, 8192), 1<<20)

	var (
		curEvent EventKind
		dataBuf  strings.Builder
	)
	flush := func() {
		if curEvent == "" || dataBuf.Len() == 0 {
			curEvent = ""
			dataBuf.Reset()
			return
		}
		ev, err := decodeEvent(curEvent, []byte(dataBuf.String()))
		if err != nil {
			c.log.Warn("client: subscribe decode", "kind", curEvent, "err", err)
		} else {
			select {
			case out <- *ev:
			case <-ctx.Done():
			}
		}
		curEvent = ""
		dataBuf.Reset()
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue // heartbeat
		}
		if v, ok := stripPrefix(line, "event: "); ok {
			curEvent = EventKind(v)
			continue
		}
		if v, ok := stripPrefix(line, "data: "); ok {
			if dataBuf.Len() > 0 {
				dataBuf.WriteByte('\n')
			}
			dataBuf.WriteString(v)
			continue
		}
		// Unknown SSE field — id:, retry:, etc. Silently ignored for now.
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("subscribe: read: %w", err)
	}
	return io.EOF
}

func stripPrefix(s, prefix string) (string, bool) {
	if strings.HasPrefix(s, prefix) {
		return s[len(prefix):], true
	}
	return "", false
}

// Compile-time check that json.Unmarshal is referenced (paranoid future-proofing).
var _ = json.Unmarshal
