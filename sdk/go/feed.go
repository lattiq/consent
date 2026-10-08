package consent

import (
	"context"
	"iter"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// ReadFeed reads one page of the change feed after cursor (0 starts from the beginning).
// limit 0 uses the server default. Persist FeedPage.NextCursor and pass it to the next call.
func (c *Client) ReadFeed(ctx context.Context, cursor int64, limit int) (*FeedPage, error) {
	q := url.Values{"cursor": {strconv.FormatInt(cursor, 10)}}
	if limit > 0 {
		q.Set("limit", strconv.Itoa(limit))
	}
	var out FeedPage
	if err := c.do(ctx, http.MethodGet, "/feed", q, "", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Feed iterates the change feed from a cursor until it reaches the head. Persist Cursor to resume.
type Feed struct {
	c      *Client
	cursor int64
	limit  int
}

// Feed returns an iterator over the change feed after cursor. limit 0 uses the server default.
func (c *Client) Feed(cursor int64, limit int) *Feed {
	return &Feed{c: c, cursor: cursor, limit: limit}
}

// Cursor is the seq of the last entry yielded, or the server's next cursor once a page is
// consumed.
func (f *Feed) Cursor() int64 { return f.cursor }

// Entries yields each entry in order and ends when the cursor reaches the feed head. A read
// failure is yielded as the last pair.
func (f *Feed) Entries(ctx context.Context) iter.Seq2[FeedEntry, error] {
	return func(yield func(FeedEntry, error) bool) {
		for {
			page, err := f.c.ReadFeed(ctx, f.cursor, f.limit)
			if err != nil {
				yield(FeedEntry{}, err)
				return
			}
			for _, e := range page.Items {
				f.cursor = e.Seq
				if !yield(e, nil) {
					return
				}
			}
			f.cursor = page.NextCursor
			if f.cursor >= page.Head {
				return
			}
		}
	}
}

// Ack acknowledges that processing stopped for the given event ids. It is idempotent.
func (c *Client) Ack(ctx context.Context, eventIDs []string) (*AckResult, error) {
	var out AckResult
	body := map[string]any{"events": eventIDs}
	if err := c.do(ctx, http.MethodPost, "/feed/acks", nil, newIdempotencyKey(), body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// FollowOption configures Follow.
type FollowOption func(*follow)

type follow struct {
	interval time.Duration
	limit    int
	saved    func(cursor int64) error
}

// WithPollInterval sets the wait between reads once the feed is caught up. The default is 2 seconds.
func WithPollInterval(d time.Duration) FollowOption { return func(f *follow) { f.interval = d } }

// WithLimit sets the page size of each read.
func WithLimit(n int) FollowOption { return func(f *follow) { f.limit = n } }

// WithCursorSaved registers a function called with the new cursor after every page has been
// handled and its stop events acknowledged. Store the cursor there. An error ends Follow.
func WithCursorSaved(fn func(cursor int64) error) FollowOption {
	return func(f *follow) { f.saved = fn }
}

// Follow reads the feed from cursor until ctx ends or handle fails, calling handle once per
// entry in order. After handle returns nil for an entry with AckRequired, the entry's event is
// acknowledged (in a batch per page, and before Follow returns on a handler error). The cursor
// does not advance past an entry whose handler failed, so a restart from the stored cursor sees
// it again. Follow stores nothing; use WithCursorSaved. It returns ctx.Err() when cancelled.
func (c *Client) Follow(ctx context.Context, cursor int64, handle func(FeedEntry) error, opts ...FollowOption) error {
	f := follow{interval: 2 * time.Second}
	for _, o := range opts {
		o(&f)
	}
	for {
		page, err := c.ReadFeed(ctx, cursor, f.limit)
		if err != nil {
			return err
		}
		var acks []string
		var handleErr error
		for _, e := range page.Items {
			if handleErr = handle(e); handleErr != nil {
				break
			}
			if e.AckRequired {
				acks = append(acks, e.Event.ID)
			}
		}
		if len(acks) > 0 {
			if _, err := c.Ack(ctx, acks); err != nil && handleErr == nil {
				return err
			}
		}
		if handleErr != nil {
			return handleErr
		}
		cursor = page.NextCursor
		if f.saved != nil {
			if err := f.saved(cursor); err != nil {
				return err
			}
		}
		if cursor >= page.Head {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(f.interval):
			}
		}
	}
}
