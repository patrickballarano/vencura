package client

import (
	"context"
	"fmt"
	"net/http"

	"github.com/patrickballarano/vencura/api"
)

// FeedOpts tunes GetFeed.
type FeedOpts struct {
	// Cursor for pagination — pass the NextCursor from a previous page.
	Cursor string
	// Limit caps the page size. Server clamps to [1, 200]; 0 = server default.
	Limit int
}

// GetFeed returns one page of the social feed (cohort = caller + accepted
// friends), newest first, confirmed transactions only. Use IterFeed for
// transparent cursor-driven iteration.
func (c *Client) GetFeed(ctx context.Context, opts FeedOpts) (*api.FeedPage, error) {
	if err := c.requireSession(); err != nil {
		return nil, err
	}
	params := &api.GetFeedParams{}
	if opts.Cursor != "" {
		params.Cursor = &opts.Cursor
	}
	if opts.Limit > 0 {
		params.Limit = &opts.Limit
	}
	resp, err := c.raw.GetFeedWithResponse(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("client: GetFeed: %w", err)
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
		return nil, errFromStatus("GetFeed", resp.StatusCode(), resp.Body)
	}
	p := api.FeedPage(*resp.JSON200)
	return &p, nil
}

// FeedIterator drains the feed across all pages. Stop by either consuming
// every item or breaking out of the loop — the iterator is lazy and only
// makes the next request when Next is called.
//
//	for it := cli.IterFeed(ctx, client.FeedOpts{Limit: 50}); it.Next(); {
//	    item := it.Item()
//	    // …
//	}
//	if err := it.Err(); err != nil { ... }
type FeedIterator struct {
	c       *Client
	ctx     context.Context
	opts    FeedOpts
	page    *api.FeedPage
	idx     int
	current api.FeedItem
	err     error
	done    bool
}

// IterFeed returns a paging iterator over the feed.
func (c *Client) IterFeed(ctx context.Context, opts FeedOpts) *FeedIterator {
	return &FeedIterator{c: c, ctx: ctx, opts: opts}
}

// Next advances to the next item, fetching another page if needed. Returns
// false at end-of-stream or on error (check Err).
func (it *FeedIterator) Next() bool {
	if it.done || it.err != nil {
		return false
	}
	// Fetch the first page (or the next page) when we've exhausted the local buffer.
	if it.page == nil || it.idx >= len(it.page.Items) {
		if it.page != nil && (it.page.NextCursor == nil || *it.page.NextCursor == "") {
			it.done = true
			return false
		}
		if it.page != nil {
			it.opts.Cursor = *it.page.NextCursor
		}
		p, err := it.c.GetFeed(it.ctx, it.opts)
		if err != nil {
			it.err = err
			return false
		}
		it.page = p
		it.idx = 0
		if len(it.page.Items) == 0 {
			it.done = true
			return false
		}
	}
	it.current = it.page.Items[it.idx]
	it.idx++
	return true
}

// Item returns the item Next most recently advanced to.
func (it *FeedIterator) Item() api.FeedItem { return it.current }

// Err returns the error that ended iteration, if any.
func (it *FeedIterator) Err() error { return it.err }
