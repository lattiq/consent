package engine

import (
	"context"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// Unchanged returns the version in force when b hashes to it, and nil otherwise. Publishing such
// a bundle would add a version that changes nothing, so the caller answers with the version in
// force instead. This also makes a retried publish whose first attempt succeeded return that
// version rather than a conflict. [DEF-7]
func (e *Engine) Unchanged(b config.Bundle) (*config.Version, error) {
	cur := e.Config.Current()
	if cur == nil {
		return nil, nil
	}
	hash, err := config.HashBundle(&b)
	if err != nil || hash != cur.Hash {
		return nil, err
	}
	return cur, nil
}

// Publish validates and stores a new config version built by the CLI: the bundle is re-validated
// against the version in force, hashed, numbered previous+1 and committed with its
// config_published event on the fiduciary chain in one Append. [DEF-7, STO-5, ADR-0006]
func (e *Engine) Publish(ctx context.Context, c Caller, previous int, b config.Bundle) (*config.Version, []config.Finding, error) {
	cur := e.Config.Current()
	if (cur == nil && previous != 0) || (cur != nil && cur.Number != previous) {
		return nil, nil, store.ErrConflict
	}
	if findings := config.ValidateBundle(&b, cur, e.Labels); len(findings) > 0 {
		return nil, findings, nil
	}
	hash, err := config.HashBundle(&b)
	if err != nil {
		return nil, nil, err
	}
	var v config.Version
	err = e.Store.Append(ctx, consent.FiduciaryChain, func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		now := e.now()
		v = config.Version{Number: previous + 1, Hash: hash, PublishedAt: now, PublishedBy: c.Subject, Bundle: b}
		ch := newChain(p)
		if _, err := ch.add(consent.Event{
			ID:            newID(now),
			Type:          consent.ConfigPublished,
			At:            now,
			ConfigVersion: v.Number,
			System:        c.system(),
			Version:       v.Number,
			Hash:          hash,
			By:            c.Subject,
		}); err != nil {
			return nil, err
		}
		return &store.WriteSet{Events: ch.events, Principal: ch.principal, Config: &v}, nil
	})
	if err != nil {
		return nil, nil, err
	}
	e.Config.Add(v)
	return &v, nil, nil
}
