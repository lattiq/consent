package engine

import (
	"context"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// Expire, Supersede and Remind are the job entry points. Each runs one Append for the row's
// principal, re-reads the row under the lock, skips it when event_id differs from row.EventID or
// Derive no longer qualifies it, and otherwise writes the row change and its event. [design section 15]

// Expire ends a given row whose validity has run out: base expired and an expired event. [MAN-4, STO-1]
func (e *Engine) Expire(ctx context.Context, row consent.Consent) error {
	return e.transition(ctx, row, func(cur *consent.Consent, d consent.Derived, now time.Time) (consent.Event, bool) {
		if d.State != consent.StateExpired {
			return consent.Event{}, false
		}
		return consent.Event{Type: consent.Expired, Purpose: cur.Purpose, PurposeVersion: cur.PurposeVersion}, true
	})
}

// Supersede ends a given row whose grace window has closed: base superseded and a superseded event. [MAN-3]
func (e *Engine) Supersede(ctx context.Context, row consent.Consent) error {
	return e.transition(ctx, row, func(cur *consent.Consent, d consent.Derived, now time.Time) (consent.Event, bool) {
		if d.State != consent.StateSuperseded || now.Before(d.GraceEnds) {
			return consent.Event{}, false
		}
		grace := d.GraceEnds
		return consent.Event{Type: consent.Superseded, Purpose: cur.Purpose, PurposeVersion: cur.PurposeVersion, GraceEnds: &grace}, true
	})
}

// transition re-checks the candidate under the principal lock and commits the event and the projected row.
func (e *Engine) transition(ctx context.Context, row consent.Consent, decide func(*consent.Consent, consent.Derived, time.Time) (consent.Event, bool)) error {
	cur, err := e.current()
	if err != nil {
		return err
	}
	pol := cur.Bundle.File.Policy
	return e.Store.Append(ctx, row.Principal, func(p *consent.Principal, rows []consent.Consent) (*store.WriteSet, error) {
		live := indexRows(rows)[row.Purpose]
		if live == nil || live.EventID != row.EventID || live.Base != consent.BaseGiven {
			return nil, nil
		}
		now := e.now()
		ev, ok := decide(live, consent.Derive(live, pol, e.Config, now), now)
		if !ok {
			return nil, nil
		}
		ev.ID, ev.At, ev.ConfigVersion, ev.System = newID(now), now, cur.Number, consent.JobSystem
		ch := newChain(p)
		if ev, err = ch.add(ev); err != nil {
			return nil, err
		}
		next := consent.Project(live, &ev, consent.Validity{}, pol)
		return &store.WriteSet{Events: ch.events, Upserts: []consent.Consent{next}, Principal: ch.principal}, nil
	})
}

// Remind writes one reminder for a given row: reconsent_needed while a grace window runs, else
// expiry_reminder when expiry is within the purpose's reminder window; then stamps reminded_at.
// Without a message system nothing is written and the row stays a candidate. [MAN-3, MAN-4, design section 14]
func (e *Engine) Remind(ctx context.Context, row consent.Consent) error {
	cur, err := e.current()
	if err != nil {
		return err
	}
	if cur.Bundle.File.Messages == nil {
		return nil
	}
	pol := cur.Bundle.File.Policy
	return e.Store.Append(ctx, row.Principal, func(p *consent.Principal, rows []consent.Consent) (*store.WriteSet, error) {
		live := indexRows(rows)[row.Purpose]
		if live == nil || live.EventID != row.EventID || live.Base != consent.BaseGiven || !live.RemindedAt.IsZero() {
			return nil, nil
		}
		def, ok := cur.Bundle.File.Purpose(live.Purpose)
		if !ok {
			return nil, nil
		}
		now := e.now()
		d := consent.Derive(live, pol, e.Config, now)
		var tpl string
		var expiry time.Time
		switch {
		case d.State == consent.StateSuperseded:
			tpl = consent.TemplateReconsentNeeded
		case d.State == consent.Active && !d.ExpiresAt.IsZero() && !d.ExpiresAt.After(now.AddDate(0, 0, def.ReminderDays(pol))):
			tpl, expiry = consent.TemplateExpiryReminder, d.ExpiresAt
		default:
			return nil, nil
		}
		msg, ok := e.messageEvent(cur, tpl, live.Purpose, p.Lang, consent.JobSystem, "", expiry, now)
		if !ok {
			return nil, nil
		}
		ch := newChain(p)
		if _, err := ch.add(msg); err != nil {
			return nil, err
		}
		next := *live
		next.RemindedAt = now
		return &store.WriteSet{Events: ch.events, Upserts: []consent.Consent{next}, Principal: ch.principal}, nil
	})
}

// Digest appends the checks_digest event for day on the fiduciary chain unless one exists. The
// check is repeated under the chain lock, so concurrent callers append one event. [STO-5, design section 11]
func (e *Engine) Digest(ctx context.Context, day time.Time) error {
	_, err := e.digest(ctx, day, true)
	return err
}

// DigestEarlier is Digest for a day that was missed. A day without checks has nothing to anchor,
// so it is left alone. It reports whether it appended an event. [STO-5]
func (e *Engine) DigestEarlier(ctx context.Context, day time.Time) (bool, error) {
	return e.digest(ctx, day, false)
}

func (e *Engine) digest(ctx context.Context, day time.Time, empty bool) (bool, error) {
	cur, err := e.current()
	if err != nil {
		return false, err
	}
	done, err := e.Store.HasDigest(ctx, day)
	if err != nil || done {
		return false, err
	}
	digest, err := e.Store.DigestDay(ctx, day)
	if err != nil || (digest.Count == 0 && !empty) {
		return false, err
	}
	appended := false
	err = e.Store.Append(ctx, consent.FiduciaryChain, func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		if done, err := e.Store.HasDigest(ctx, day); err != nil || done {
			return nil, err
		}
		now := e.now()
		ch := newChain(p)
		if _, err := ch.add(consent.Event{
			ID:            newID(now),
			Type:          consent.ChecksDigest,
			At:            now,
			ConfigVersion: cur.Number,
			System:        consent.JobSystem,
			Day:           digest.Day,
			Partition:     digest.Partition,
			Count:         &digest.Count,
			Hash:          digest.Hash,
		}); err != nil {
			return nil, err
		}
		appended = true
		return &store.WriteSet{Events: ch.events, Principal: ch.principal}, nil
	})
	return appended && err == nil, err
}
