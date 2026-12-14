package postgres

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

func bundle(name string) config.Bundle {
	return config.Bundle{
		File: config.File{Fiduciary: consent.Fiduciary{ID: "fid", Name: name}, Policy: consent.Policy{ReaskAfterDeclineDays: 30},
			Purposes: []consent.Purpose{{ID: "marketing", Version: 1, Validity: consent.Validity{Years: 1}, Systems: []consent.ID{"crm"}}}},
		Notices:  map[consent.ID]map[int]map[consent.Language]consent.Rendered{"n1": {1: {"en": {Text: "hello\n", Hash: consent.Hash("sha256:" + strings.Repeat("a", 64))}}}},
		Messages: map[consent.Language]map[string]map[consent.ID]string{"en": {"consent_given": {"marketing": "thanks"}}},
	}
}

// publishEvent builds the config_published event from the fiduciary chain head, as the engine does.
func publishEvent(t *testing.T, s *Postgres, version int) consent.Event {
	t.Helper()
	p, err := s.Principal(context.Background(), consent.FiduciaryChain)
	must(t, err)
	if p == nil {
		p = &consent.Principal{ID: consent.FiduciaryChain}
	}
	ev := consent.Event{ID: newUUID(), Type: consent.ConfigPublished, At: time.Now().Truncate(time.Microsecond), Principal: consent.FiduciaryChain,
		N: p.N + 1, Prev: p.Head, ConfigVersion: version, System: "consent", Version: version, Hash: consent.Hash("sha256:" + strings.Repeat("b", 64)), By: "admin"}
	return ev
}

func TestPublishVersionsAndWatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := newStore(t)
	signals, err := s.Watch(ctx)
	must(t, err)
	<-signals // the subscription's initial signal

	v := config.Version{Hash: consent.Hash("sha256:" + strings.Repeat("c", 64)), PublishedBy: "admin", Bundle: bundle("Acme")}
	out, err := s.Publish(ctx, 0, v, publishEvent(t, s, 1))
	must(t, err)
	if out.Number != 1 || out.PublishedAt.IsZero() {
		t.Fatalf("published %+v", out)
	}
	select {
	case <-signals:
	case <-time.After(5 * time.Second):
		t.Fatal("no NOTIFY config after publish")
	}
	if _, err := s.Publish(ctx, 0, v, publishEvent(t, s, 2)); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale previous: %v", err)
	}
	stale := publishEvent(t, s, 2)
	appendEvent(t, s, consent.FiduciaryChain, consent.Event{Type: consent.ChecksDigest, System: "consent", Day: "2026-10-07", Partition: "checks_2026_10", Hash: consent.Hash("sha256:" + strings.Repeat("d", 64))})
	if _, err := s.Publish(ctx, 1, v, stale); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("stale chain head: %v", err)
	}
	v.Bundle = bundle("Acme Two")
	out, err = s.Publish(ctx, 1, v, publishEvent(t, s, 2))
	must(t, err)
	if out.Number != 2 {
		t.Fatalf("second publish: %+v", out)
	}
	verifyChain(t, s, consent.FiduciaryChain, 3)

	versions, err := s.Versions(ctx)
	must(t, err)
	if len(versions) != 2 || versions[0].Number != 1 || versions[1].Number != 2 || versions[1].Bundle.File.Fiduciary.Name != "Acme Two" ||
		versions[0].Hash != v.Hash || versions[0].Bundle.Notices["n1"][1]["en"].Text != "hello\n" || versions[0].Bundle.Messages["en"]["consent_given"]["marketing"] != "thanks" {
		t.Fatalf("versions: %+v", versions)
	}
	got, err := s.Version(ctx, 2)
	must(t, err)
	if got.PublishedBy != "admin" || got.Bundle.File.Purposes[0].Validity.Years != 1 {
		t.Fatalf("version 2: %+v", got)
	}
	if _, err := s.Version(ctx, 3); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("missing version: %v", err)
	}
	var linked int
	must(t, s.primary.QueryRow(ctx, `SELECT count(*) FROM config_versions c JOIN events e ON e.id = c.event_id WHERE e.type = 'config_published'`).Scan(&linked))
	if linked != 2 {
		t.Fatalf("%d versions linked to their event", linked)
	}

	cancel()
	for range signals {
	}
}

// TestPublishThroughAppend is the engine's route: the version rides on the write set. [design section 9]
func TestPublishThroughAppend(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	publish := func(number int) error {
		return s.Append(ctx, consent.FiduciaryChain, func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
			ws := writeSet(t, p, consent.Event{Type: consent.ConfigPublished, System: "consent", Version: number, Hash: consent.Hash("sha256:" + strings.Repeat("b", 64)), By: "admin"})
			ws.Config = &config.Version{Number: number, Hash: consent.Hash("sha256:" + strings.Repeat("c", 64)), PublishedBy: "admin", Bundle: bundle("Acme")}
			return ws, nil
		})
	}
	must(t, publish(1))
	if err := publish(1); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("republish 1: %v", err)
	}
	if err := publish(3); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("gap: %v", err)
	}
	must(t, publish(2))
	verifyChain(t, s, consent.FiduciaryChain, 2) // the refused writes rolled back
	versions, err := s.Versions(ctx)
	must(t, err)
	if len(versions) != 2 || versions[1].Number != 2 || versions[1].PublishedAt.IsZero() {
		t.Fatalf("versions: %+v", versions)
	}
	err = s.Append(ctx, consent.FiduciaryChain, func(p *consent.Principal, _ []consent.Consent) (*store.WriteSet, error) {
		ws := writeSet(t, p, consent.Event{Type: consent.ChecksDigest, System: "consent", Day: "2026-10-07", Partition: "checks_2026_10", Count: new(int64), Hash: consent.Hash("sha256:" + strings.Repeat("d", 64))})
		ws.Config = &config.Version{Number: 3, Hash: consent.Hash("sha256:" + strings.Repeat("c", 64)), PublishedBy: "admin"}
		return ws, nil
	})
	if err == nil || errors.Is(err, store.ErrConflict) {
		t.Fatalf("config without a config_published event: %v", err)
	}
}
