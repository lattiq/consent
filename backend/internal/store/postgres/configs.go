package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lattiq/consent/backend/internal/config"
	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/store"
)

// ConfigChannel is the NOTIFY channel raised after every publish; the payload is the new version.
const ConfigChannel = "config"

const versionColumns = `version, hash, bundle, published_at, published_by`

// Publish stores v as previous+1 with ev, the config_published event on the fiduciary chain, in
// one transaction through the same path as Append with WriteSet.Config. The fiduciary chain lock
// serialises publishes; a previous that is not current, or an ev that does not continue the chain
// (a checks_digest landed since the caller read the head), is ErrConflict so the caller re-reads
// and retries. [design section 9]
func (p *Postgres) Publish(ctx context.Context, previous int, v config.Version, ev consent.Event) (*config.Version, error) {
	out := v
	out.Number = previous + 1
	err := pgx.BeginFunc(ctx, p.primary, func(tx pgx.Tx) error {
		rows, _ := tx.Query(ctx, lockPrincipal, consent.FiduciaryChain)
		locked, err := pgx.CollectExactlyOneRow(rows, scanPrincipal)
		if err != nil {
			return err
		}
		h, err := consent.EventHash(ev)
		if err != nil {
			return err
		}
		ws := &store.WriteSet{Events: []consent.Event{ev}, Config: &out, Principal: consent.Principal{ID: locked.ID, N: locked.N + 1,
			Head: &h, ChildOrWard: locked.ChildOrWard, Lang: locked.Lang}}
		if err := write(ctx, tx, locked, ws); errors.Is(err, ErrChain) {
			return store.ErrConflict
		} else if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// insertConfig stores ws.Config with the config_published event of the write set and raises
// NOTIFY config. The version must be the next one: an already published number, or a gap, is
// ErrConflict, which is how two publishes racing on one previous_version resolve. It fills
// Config.PublishedAt from the row.
func insertConfig(ctx context.Context, tx pgx.Tx, ws *store.WriteSet) error {
	c := ws.Config
	eventID := ""
	for _, ev := range ws.Events {
		if ev.Type == consent.ConfigPublished {
			eventID = ev.ID
		}
	}
	if eventID == "" {
		return fmt.Errorf("postgres: config version %d has no config_published event in its write set", c.Number)
	}
	hash, err := hashBytes(c.Hash)
	if err != nil {
		return err
	}
	bundle, err := json.Marshal(c.Bundle)
	if err != nil {
		return err
	}
	rows, _ := tx.Query(ctx, `INSERT INTO config_versions (version, hash, bundle, published_by, event_id)
		SELECT $1, $2, $3, $4, $5 WHERE $1 = (SELECT coalesce(max(version), 0) + 1 FROM config_versions)
		RETURNING published_at`, c.Number, hash, bundle, c.PublishedBy, eventID)
	publishedAt, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[time.Time])
	if errors.Is(err, pgx.ErrNoRows) {
		return store.ErrConflict
	}
	if err != nil {
		return err
	}
	c.PublishedAt = publishedAt
	_, err = tx.Exec(ctx, `SELECT pg_notify($1, $2)`, ConfigChannel, strconv.Itoa(c.Number))
	return err
}

// Version returns one published version; ErrNotFound when it does not exist.
func (p *Postgres) Version(ctx context.Context, n int) (*config.Version, error) {
	rows, _ := p.primary.Query(ctx, `SELECT `+versionColumns+` FROM config_versions WHERE version = $1`, n)
	v, err := pgx.CollectExactlyOneRow(rows, scanVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, store.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &v, nil
}

// Versions returns every published version in order; it implements config.Source.
func (p *Postgres) Versions(ctx context.Context) ([]config.Version, error) {
	rows, _ := p.primary.Query(ctx, `SELECT `+versionColumns+` FROM config_versions ORDER BY version`)
	return pgx.CollectRows(rows, scanVersion)
}

func scanVersion(row pgx.CollectableRow) (config.Version, error) {
	var (
		v      config.Version
		hash   []byte
		bundle []byte
	)
	if err := row.Scan(&v.Number, &hash, &bundle, &v.PublishedAt, &v.PublishedBy); err != nil {
		return v, err
	}
	v.Hash = *hashOf(hash)
	return v, json.Unmarshal(bundle, &v.Bundle)
}

// Watch fires on NOTIFY config; it implements config.Source.
func (p *Postgres) Watch(ctx context.Context) (<-chan struct{}, error) {
	return p.Subscribe(ctx, ConfigChannel), nil
}

// Subscribe LISTENs on channel from a dedicated connection and delivers one signal per
// notification, coalescing while the receiver is busy. A lost connection is re-established
// after a second; a signal is sent on every (re)connect so a subscriber that missed a
// notification during the gap reloads. The channel closes when ctx ends.
func (p *Postgres) Subscribe(ctx context.Context, channel string) <-chan struct{} {
	out := make(chan struct{}, 1)
	go func() {
		defer close(out)
		for ctx.Err() == nil {
			if err := p.listen(ctx, channel, out); err != nil && ctx.Err() == nil {
				select {
				case <-time.After(time.Second):
				case <-ctx.Done():
				}
			}
		}
	}()
	return out
}

func (p *Postgres) listen(ctx context.Context, channel string, out chan<- struct{}) error {
	conn, err := p.primary.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `LISTEN `+pgx.Identifier{channel}.Sanitize()); err != nil {
		return err
	}
	signal(out)
	for {
		if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
			_ = conn.Conn().Close(context.WithoutCancel(ctx))
			return err
		}
		signal(out)
	}
}

func signal(out chan<- struct{}) {
	select {
	case out <- struct{}{}:
	default:
	}
}
