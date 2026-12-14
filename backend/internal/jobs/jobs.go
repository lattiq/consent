// Package jobs runs the leader's background work: feed sequencing, expiry,
// grace stamping and end, reminders, the daily checks digest, stats,
// idempotency purge and check partitions. One instance holds the leader
// advisory lock at a time; every job transaction takes the job fence, and
// every change that appends an event is re-checked under the principal lock,
// so a second leader during a hand-over is harmless. StampGrace is the one
// bulk predicate update; it touches no event and needs no principal lock.
// Every job is idempotent and batched.
// [design section 15]
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/lattiq/consent/backend/internal/consent"
	"github.com/lattiq/consent/backend/internal/engine"
	"github.com/lattiq/consent/backend/internal/obs"
	"github.com/lattiq/consent/backend/internal/store"
)

// Intervals are fixed; they are not configuration.
const (
	SequenceEvery  = 250 * time.Millisecond
	ExpiryEvery    = time.Minute
	GraceEvery     = time.Minute
	ReminderEvery  = time.Hour
	DigestEvery    = time.Hour
	StatsEvery     = time.Hour
	PurgeEvery     = time.Hour
	PartitionEvery = 24 * time.Hour
	LeadRetry      = 5 * time.Second
	Batch          = 1000

	// IdempotencyTTL is how long first responses are kept.
	IdempotencyTTL = 24 * time.Hour
	// JobTimeout bounds one run of a job.
	JobTimeout = 5 * time.Minute
	// DigestMargin is how long after a UTC day closes before it is digested, covering replica lag.
	DigestMargin = time.Hour
	// DigestLookback is how many closed days before the latest one the digest job looks at for a
	// missing digest. It matches the 90 day retention the design sizes checks for; older rows may be gone.
	DigestLookback = 90
	// DigestBackfill caps the earlier days one run digests, so catching up never holds the job long.
	DigestBackfill = 7
)

// MaxBatches caps the batches one run of a job drains, so a row that stays a candidate
// cannot hold a job in a loop. The next tick continues where this one stopped.
const MaxBatches = 100

// SequenceBudget bounds one sequencer run, so a burst drains within a tick instead of waiting for many.
const SequenceBudget = 200 * time.Millisecond

// Recorder receives job metrics. api.Metrics implements it.
type Recorder interface {
	JobRun(job string, took time.Duration, err error)
	Leader(held bool)
}

// Store is the part of the persistence layer the jobs use. The server passes the full
// store.Store.
type Store interface {
	TryLead(ctx context.Context) (lease context.Context, release func(), err error)
	Sequence(ctx context.Context, limit int, systemsByPurpose map[consent.ID][]consent.ID) (int, error)
	ExpiredCandidates(ctx context.Context, now time.Time, limit int) ([]consent.Consent, error)
	StampGrace(ctx context.Context, purpose consent.ID, below int, graceEnds time.Time, limit int) (int, error)
	GraceEndedCandidates(ctx context.Context, now time.Time, limit int) ([]consent.Consent, error)
	ReminderCandidates(ctx context.Context, before time.Time, limit int) ([]consent.Consent, error)
	PurgeIdempotency(ctx context.Context, before time.Time, limit int) (int, error)
	ComputeStats(ctx context.Context, now time.Time, purposes []consent.Purpose, systems []consent.ID, pol consent.Policy, sup store.Supersession) (*store.Stats, error)
	EnsureCheckPartition(ctx context.Context, month time.Time) error
}

// Runner owns the leader loop.
type Runner struct {
	Store    Store
	Engine   *engine.Engine
	Recorder Recorder // optional
	Log      *slog.Logger
	Now      func() time.Time
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// Run blocks until ctx is done. It tries to lead every LeadRetry and, while
// leading, runs each job on its interval. Jobs run under the lease, which ends on
// shutdown or when the store loses the lock; the jobs then stop at the next batch
// boundary and the instance campaigns again after LeadRetry.
func (r *Runner) Run(ctx context.Context) error {
	for {
		lease, release, err := r.Store.TryLead(ctx)
		switch {
		case err != nil && ctx.Err() == nil:
			r.log().ErrorContext(ctx, "jobs.Runner leader election errored", "error", err)
		case lease != nil:
			r.lead(lease)
			release()
			if r.Recorder != nil {
				r.Recorder.Leader(false)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(LeadRetry):
		}
	}
}

// lead runs every job on its own ticker until ctx is done, so a slow digest never delays the sequencer.
func (r *Runner) lead(ctx context.Context) {
	r.log().InfoContext(ctx, "jobs.Runner leading")
	if r.Recorder != nil {
		r.Recorder.Leader(true)
	}
	var wg sync.WaitGroup
	for _, j := range []struct {
		name  string
		every time.Duration
		run   func(context.Context) error
	}{
		{"sequence", SequenceEvery, r.sequence},
		{"expire", ExpiryEvery, r.expire},
		{"grace", GraceEvery, r.grace},
		{"remind", ReminderEvery, r.remind},
		{"digest", DigestEvery, r.digest},
		{"stats", StatsEvery, r.stats},
		{"purge", PurgeEvery, r.purge},
		{"partition", PartitionEvery, r.partition},
	} {
		wg.Go(func() { r.loop(ctx, j.name, j.every, j.run) })
	}
	wg.Wait()
}

// loop runs job now and then every interval. Each run is bounded by JobTimeout and stops with ctx;
// batches are transactions, so an interrupted run leaves no partial batch.
func (r *Runner) loop(ctx context.Context, name string, every time.Duration, job func(context.Context) error) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		start := time.Now()
		jobCtx, cancel := context.WithTimeout(ctx, JobTimeout)
		err := r.safely(jobCtx, name, job)
		cancel()
		if errors.Is(err, engine.ErrNotReady) {
			err = nil // nothing is published yet, so there is nothing to do
		}
		if r.Recorder != nil {
			r.Recorder.JobRun(name, time.Since(start), err)
		}
		if err != nil && ctx.Err() == nil {
			r.log().ErrorContext(ctx, "jobs.Runner job errored", "job", name, "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// safely runs one job and turns a panic into an error carrying the stack, so a bug in one job
// run is logged and counted instead of killing the process. The next tick runs the job again.
func (r *Runner) safely(ctx context.Context, name string, job func(context.Context) error) (err error) {
	ctx, span := obs.Start(ctx, "jobs."+name)
	defer func() { obs.End(span, err) }()
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("job %s panicked: %v\n%s", name, p, debug.Stack())
		}
	}()
	return job(ctx)
}

// drain calls batch until it reports fewer than Batch rows, MaxBatches times at most. It stops
// at the first batch that fails, so a persistent failure ends the run instead of repeating, and
// between batches once ctx is done.
func drain(ctx context.Context, batch func() (int, error)) error {
	for range MaxBatches {
		n, err := batch()
		if err != nil || n < Batch || ctx.Err() != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) sequence(ctx context.Context) error {
	systems := r.Engine.Config.SystemsByPurpose()
	deadline := time.Now().Add(SequenceBudget)
	for time.Now().Before(deadline) {
		n, err := r.Store.Sequence(ctx, Batch, systems)
		if err != nil || n < Batch || ctx.Err() != nil {
			return err
		}
	}
	return nil
}

// each applies fn to every row, continuing past a failure so one bad row does not block the rest,
// and returns the first failure.
func each(rows []consent.Consent, fn func(consent.Consent) error) error {
	var first error
	for _, row := range rows {
		if err := fn(row); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (r *Runner) expire(ctx context.Context) error {
	return drain(ctx, func() (int, error) {
		rows, err := r.Store.ExpiredCandidates(ctx, r.now(), Batch)
		if err != nil {
			return 0, err
		}
		return len(rows), each(rows, func(row consent.Consent) error { return r.Engine.Expire(ctx, row) })
	})
}

// grace runs both passes: stamp grace_ends on rows a re-consent version supersedes, then end the
// grace windows that have closed. Pass 1 walks each purpose's versions upward, so a row below
// version v takes the time version v was superseded, not a later one. [design section 15]
func (r *Runner) grace(ctx context.Context) error {
	cur := r.Engine.Config.Current()
	if cur == nil {
		return nil
	}
	pol := cur.Bundle.File.Policy
	for _, p := range cur.Bundle.File.Purposes {
		for v := 1; v <= p.Version; v++ {
			at, ok := r.Engine.Config.SupersededAt(p.ID, v)
			if !ok {
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err := drain(ctx, func() (int, error) { return r.Store.StampGrace(ctx, p.ID, v+1, pol.GraceEnds(at), Batch) }); err != nil {
				return err
			}
		}
	}
	return drain(ctx, func() (int, error) {
		rows, err := r.Store.GraceEndedCandidates(ctx, r.now(), Batch)
		if err != nil {
			return 0, err
		}
		return len(rows), each(rows, func(row consent.Consent) error { return r.Engine.Supersede(ctx, row) })
	})
}

func (r *Runner) remind(ctx context.Context) error {
	cur := r.Engine.Config.Current()
	if cur == nil {
		return nil
	}
	pol := cur.Bundle.File.Policy
	days := pol.ExpiryReminderDays
	for i := range cur.Bundle.File.Purposes {
		days = max(days, cur.Bundle.File.Purposes[i].ReminderDays(pol))
	}
	before := r.now().AddDate(0, 0, days)
	return drain(ctx, func() (int, error) {
		rows, err := r.Store.ReminderCandidates(ctx, before, Batch)
		if err != nil {
			return 0, err
		}
		return len(rows), each(rows, func(row consent.Consent) error { return r.Engine.Remind(ctx, row) })
	})
}

// digest anchors the most recent UTC day that closed at least DigestMargin ago, after any earlier
// closed day within DigestLookback that has no digest and has checks. Earlier days go oldest first,
// at most DigestBackfill per run, so a long outage is caught up over several runs and the chain
// stays in day order.
func (r *Runner) digest(ctx context.Context) error {
	closed := r.now().Add(-DigestMargin).UTC()
	latest := time.Date(closed.Year(), closed.Month(), closed.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -1)
	var first error
	keep := func(err error) {
		if first == nil {
			first = err
		}
	}
	written := 0
	for back := DigestLookback; back > 0 && written < DigestBackfill; back-- {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		appended, err := r.Engine.DigestEarlier(ctx, latest.AddDate(0, 0, -back))
		if err != nil {
			keep(err)
		} else if appended {
			written++
		}
	}
	if err := r.Engine.Digest(ctx, latest); err != nil {
		keep(err)
	}
	return first
}

func (r *Runner) stats(ctx context.Context) error {
	cur := r.Engine.Config.Current()
	if cur == nil {
		return nil
	}
	f := cur.Bundle.File
	_, err := r.Store.ComputeStats(ctx, r.now(), f.Purposes, f.SystemIDs(), f.Policy, r.Engine.Config)
	return err
}

func (r *Runner) purge(ctx context.Context) error {
	return drain(ctx, func() (int, error) { return r.Store.PurgeIdempotency(ctx, r.now().Add(-IdempotencyTTL), Batch) })
}

// partition makes sure this month and next month can take check rows.
func (r *Runner) partition(ctx context.Context) error {
	now := r.now().UTC()
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, m := range []time.Time{month, month.AddDate(0, 1, 0)} {
		if err := r.Store.EnsureCheckPartition(ctx, m); err != nil {
			return err
		}
	}
	return nil
}
