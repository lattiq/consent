package config

import (
	"context"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
)

// History is the in-memory view of every published version. Safe for concurrent reads.
// It implements consent.History. Bundles are kilobytes and a fiduciary publishes tens of
// versions a year, so holding them all is cheap and supersededAt never touches the database.
type History struct {
	mu       sync.RWMutex
	versions []Version // ascending by Number
	points   map[consent.ID][]point

	lastReloadAt  time.Time
	lastReloadErr error

	stopped chan struct{} // closed when the watch loop has returned
}

// point is one purpose version as first published.
type point struct {
	version        int
	needsReconsent bool
	publishedAt    time.Time
}

// NewHistory loads every version from src and reloads on Watch until ctx is done.
func NewHistory(ctx context.Context, src Source) (*History, error) {
	h := &History{stopped: make(chan struct{})}
	if err := h.Reload(ctx, src); err != nil {
		return nil, err
	}
	ch, err := src.Watch(ctx)
	if err != nil {
		return nil, err
	}
	go h.follow(ctx, src, ch)
	return h, nil
}

// NewHistoryFrom builds a history from versions already in hand: tests, the CLI and the verifier.
func NewHistoryFrom(versions ...Version) *History {
	h := &History{stopped: make(chan struct{})}
	close(h.stopped)
	h.replace(versions)
	return h
}

func (h *History) follow(ctx context.Context, src Source, ch <-chan struct{}) {
	defer close(h.stopped)
	for {
		select {
		case <-ctx.Done():
			for range ch { // the source closes ch once it has let go of its connection
			}
			return
		case _, ok := <-ch:
			if !ok {
				return
			}
			_ = h.Reload(ctx, src) // a failed reload keeps the last good view and is recorded; the next notify or poll retries
		}
	}
}

// Stopped is closed once the watch loop NewHistory started has returned, after its ctx ended and
// the source closed the watch channel. Shutdown waits on it before closing the database.
func (h *History) Stopped() <-chan struct{} {
	if h.stopped == nil { // a zero History has no watch loop
		return closedChan
	}
	return h.stopped
}

var closedChan = func() chan struct{} { c := make(chan struct{}); close(c); return c }()

// Reload replaces the view with what src holds now. The outcome is kept for LastReload.
func (h *History) Reload(ctx context.Context, src Source) error {
	versions, err := src.Versions(ctx)
	if err == nil {
		h.replace(versions)
	}
	h.mu.Lock()
	h.lastReloadAt, h.lastReloadErr = time.Now(), err
	h.mu.Unlock()
	return err
}

// LastReload returns when the last Reload finished and the error it ended with, nil on success.
// Readiness reads it: a history whose latest reload failed is serving a stale view. [design section 17]
func (h *History) LastReload() (at time.Time, err error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.lastReloadAt, h.lastReloadErr
}

// Add records a version this instance just published, so its own reads see it before NOTIFY arrives.
func (h *History) Add(v Version) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, have := range h.versions {
		if have.Number == v.Number {
			return
		}
	}
	h.index(append(h.versions, v))
}

func (h *History) replace(versions []Version) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.index(append([]Version(nil), versions...))
}

// index sorts versions and rebuilds the per-purpose points; called under the write lock.
func (h *History) index(versions []Version) {
	sort.Slice(versions, func(i, j int) bool { return versions[i].Number < versions[j].Number })
	h.versions = versions
	h.points = map[consent.ID][]point{}
	for _, v := range versions {
		for _, p := range v.Bundle.File.Purposes {
			if !slices.ContainsFunc(h.points[p.ID], func(pt point) bool { return pt.version == p.Version }) {
				h.points[p.ID] = append(h.points[p.ID], point{p.Version, p.NeedsReconsent, v.PublishedAt})
			}
		}
	}
}

// Current returns the version in force, nil before the first publish.
func (h *History) Current() *Version {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if len(h.versions) == 0 {
		return nil
	}
	return &h.versions[len(h.versions)-1]
}

// Get returns a specific version.
func (h *History) Get(n int) (*Version, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for i := range h.versions {
		if h.versions[i].Number == n {
			return &h.versions[i], true
		}
	}
	return nil, false
}

// Versions returns every version in ascending order.
func (h *History) Versions() []Version {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return append([]Version(nil), h.versions...)
}

// Purpose returns the purpose as defined in the current version.
func (h *History) Purpose(id consent.ID) (*consent.Purpose, bool) {
	cur := h.Current()
	if cur == nil {
		return nil, false
	}
	return cur.Bundle.File.Purpose(id)
}

// PurposeAt returns purpose id at a pinned version, as first published. The validator keeps
// the fields that matter identical wherever a version appears, so the first is the definition.
func (h *History) PurposeAt(id consent.ID, version int) (*consent.Purpose, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for i := range h.versions {
		if p, ok := h.versions[i].Bundle.File.Purpose(id); ok && p.Version == version {
			return p, true
		}
	}
	return nil, false
}

// Notice returns a notice version with its pinned purposes and rendered texts; version 0 means current.
// Purposes are pinned at the versions in force in the config version that first carried the notice version.
func (h *History) Notice(id consent.ID, version int) (*consent.Notice, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if version == 0 {
		if len(h.versions) == 0 {
			return nil, false
		}
		n, ok := h.versions[len(h.versions)-1].Bundle.File.Notice(id)
		if !ok {
			return nil, false
		}
		version = n.Version
	}
	for i := range h.versions {
		v := &h.versions[i]
		n, ok := v.Bundle.File.Notice(id)
		if !ok || n.Version != version {
			continue
		}
		return v.notice(n), true
	}
	return nil, false
}

func (v *Version) notice(n *NoticeFile) *consent.Notice {
	out := &consent.Notice{ID: n.ID, Version: n.Version, Purposes: map[consent.ID]int{}, PurposeOrder: append([]consent.ID(nil), n.Purposes...),
		Links: n.Links, Texts: map[consent.Language]consent.Rendered{}}
	for _, id := range n.Purposes {
		if p, ok := v.Bundle.File.Purpose(id); ok {
			out.Purposes[id] = p.Version
		}
	}
	for lang, r := range v.Bundle.Notices[n.ID][n.Version] {
		out.Texts[lang] = r
	}
	return out
}

// IsCurrentNotice reports whether (id, version) is the notice version in force.
func (h *History) IsCurrentNotice(id consent.ID, version int) bool {
	cur := h.Current()
	if cur == nil {
		return false
	}
	n, ok := cur.Bundle.File.Notice(id)
	return ok && n.Version == version
}

// SupersededAt implements consent.History: the earliest publish time of a version of purpose
// greater than version that needs re-consent.
func (h *History) SupersededAt(purpose consent.ID, version int) (time.Time, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var at time.Time
	found := false
	for _, p := range h.points[purpose] {
		if p.version > version && p.needsReconsent && (!found || p.publishedAt.Before(at)) {
			at, found = p.publishedAt, true
		}
	}
	return at, found
}

// SupersededBelow returns the lowest purpose version with no later needs_reconsent version,
// for the listing predicate; 0 when no version of the purpose needs re-consent. [design section 6]
func (h *History) SupersededBelow(purpose consent.ID) int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	below := 0
	for _, p := range h.points[purpose] {
		if p.needsReconsent && p.version > below {
			below = p.version
		}
	}
	return below
}

// Mapped reports whether system may check and receive purpose in the current version.
func (h *History) Mapped(system, purpose consent.ID) bool {
	p, ok := h.Purpose(purpose)
	return ok && p.Mapped(system)
}

// MappedPurposes lists the purposes a system is mapped to in the current version.
func (h *History) MappedPurposes(system consent.ID) []consent.ID {
	cur := h.Current()
	if cur == nil {
		return nil
	}
	var ids []consent.ID
	for _, p := range cur.Bundle.File.Purposes {
		if p.Mapped(system) {
			ids = append(ids, p.ID)
		}
	}
	return ids
}

// SystemsByPurpose inverts the mapping of the current version; the sequencer uses it to write pending acks.
func (h *History) SystemsByPurpose() map[consent.ID][]consent.ID {
	cur := h.Current()
	if cur == nil {
		return nil
	}
	m := map[consent.ID][]consent.ID{}
	for _, p := range cur.Bundle.File.Purposes {
		m[p.ID] = append([]consent.ID(nil), p.Systems...)
	}
	return m
}
