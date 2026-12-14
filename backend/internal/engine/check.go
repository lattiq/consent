package engine

import (
	"context"
	"fmt"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/obs"
)

// Check answers validity for principals x purposes from one snapshot and logs every result before
// returning: the response is sent only after the log commits. [USE-1 to USE-4, STO-5, ADR-0004]
func (e *Engine) Check(ctx context.Context, c Caller, principals []string, purposes []consent.ID) (_ []consent.Result, err error) {
	ctx, span := obs.Start(ctx, "engine.Check")
	defer func() { obs.End(span, err) }()
	if c.System == "" {
		return nil, ErrForbidden
	}
	cur, err := e.current()
	if err != nil {
		return nil, err
	}
	var bad []error
	for i, id := range principals {
		switch {
		case !consent.ValidPrincipal(id):
			bad = append(bad, invalidAt(fmt.Sprintf("/principals/%d", i), InvalidPrincipal, "principal %q", id))
		case !cur.Bundle.File.Policy.AllowsPrincipal(id):
			bad = append(bad, invalidAt(fmt.Sprintf("/principals/%d", i), InvalidPrincipal, "principal %q does not match policy.principal_id_pattern", id))
		}
	}
	if err := collect(bad...); err != nil {
		return nil, err
	}
	defs := make([]*consent.Purpose, len(purposes))
	for i, id := range purposes {
		p, ok := cur.Bundle.File.Purpose(id)
		if !ok {
			return nil, &ErrBadRequest{Code: InvalidPurposeUnknown, Message: fmt.Sprintf("purpose %s", id)}
		}
		defs[i] = p
	}
	people, rows, err := e.Store.Snapshot(ctx, principals, purposes)
	if err != nil {
		return nil, err
	}
	byKey := make(map[[2]string]*consent.Consent, len(rows))
	for i := range rows {
		byKey[[2]string{rows[i].Principal, string(rows[i].Purpose)}] = &rows[i]
	}
	now := e.now()
	pol := cur.Bundle.File.Policy
	results := make([]consent.Result, 0, len(principals)*len(purposes))
	for _, id := range principals {
		for i, p := range defs {
			r := consent.Check(people[id], byKey[[2]string{id, string(purposes[i])}], p, c.System, pol, e.Config, now)
			r.Principal = id
			results = append(results, r)
		}
	}
	if err := e.Store.LogChecks(ctx, c.System, now, results); err != nil {
		return nil, err
	}
	return results, nil
}
