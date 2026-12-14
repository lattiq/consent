package engine

import (
	"context"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/obs"
	"github.com/lattiq/consent/backend/internal/store"
)

// FeedEntry is one feed item.
type FeedEntry struct {
	Seq         int64         `json:"seq"`
	AckRequired bool          `json:"ack_required"`
	Event       consent.Event `json:"event"`
}

// FeedPage is one feed response. Next is never zero-valued on a non-empty feed. [design section 8]
type FeedPage struct {
	Items []FeedEntry `json:"items"`
	Next  int64       `json:"next_cursor"`
	Head  int64       `json:"head"`
}

// Feed reads the calling system's view of the feed from cursor and records the cursor served:
// events on the purposes the system is mapped to, every config_published event and the message
// events addressed to it. Stop events on its purposes carry ack_required. [Downstream: Sync, WDR-6]
func (e *Engine) Feed(ctx context.Context, c Caller, cursor int64, limit int) (_ *FeedPage, err error) {
	ctx, span := obs.Start(ctx, "engine.Feed")
	defer func() { obs.End(span, err) }()
	if c.System == "" {
		return nil, ErrForbidden
	}
	if cursor < 0 {
		cursor = 0
	}
	purposes := e.Config.MappedPurposes(c.System)
	items, next, head, err := e.Store.Read(ctx, cursor, limit, store.FeedFilter{Purposes: purposes, ToSystem: c.System})
	if err != nil {
		return nil, err
	}
	mapped := make(map[consent.ID]bool, len(purposes))
	for _, p := range purposes {
		mapped[p] = true
	}
	page := &FeedPage{Items: make([]FeedEntry, 0, len(items)), Next: next, Head: head}
	for _, s := range items {
		page.Items = append(page.Items, FeedEntry{Seq: s.Seq, AckRequired: s.Event.Type.IsStop() && mapped[s.Event.Purpose], Event: s.Event})
	}
	if err := e.Store.Touch(ctx, c.System, next); err != nil {
		return nil, err
	}
	return page, nil
}

// Ack records acknowledgements for the calling system. Duplicate ids in one request count once;
// an id already acknowledged counts as acknowledged. [WDR-6]
func (e *Engine) Ack(ctx context.Context, c Caller, events []string) (acked int, rejected []string, err error) {
	if c.System == "" {
		return 0, nil, ErrForbidden
	}
	distinct := make([]string, 0, len(events))
	seen := make(map[string]bool, len(events))
	for _, id := range events {
		if !seen[id] {
			seen[id] = true
			distinct = append(distinct, id)
		}
	}
	rejected, err = e.Store.Ack(ctx, c.System, distinct)
	if err != nil {
		return 0, nil, err
	}
	return len(distinct) - len(rejected), rejected, nil
}
