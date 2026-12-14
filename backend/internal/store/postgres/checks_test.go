package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/lattiq/consent/backend/internal/consent"
)

func results(n int, valid bool) []consent.Result {
	out := make([]consent.Result, n)
	for i := range out {
		out[i] = consent.Result{Principal: fmt.Sprintf("p%03d", i%100), Purpose: consent.ID(fmt.Sprintf("purpose-%d", i/100)), Valid: valid}
		if !valid {
			out[i].Reason = consent.ReasonWithdrawn
		}
	}
	return out
}

func TestLogChecksAndChecksOf(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	base := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	// The migration creates partitions only for the current and next month, so a fixed past
	// date needs its partition created here.
	must(t, s.EnsureCheckPartition(ctx, base))
	for i := range 5 {
		must(t, s.LogChecks(ctx, "crm", base.Add(time.Duration(i)*time.Minute), []consent.Result{
			{Principal: "p1", Purpose: "a", Valid: true},
			{Principal: "p1", Purpose: "b", Valid: false, Reason: consent.ReasonDeclined},
			{Principal: "p2", Purpose: "a", Valid: true},
		}))
	}
	must(t, s.LogChecks(ctx, "crm", base, nil))

	var seen []string
	cursor := ""
	for page := 0; ; page++ {
		items, next, err := s.ChecksOf(ctx, "p1", base, base.Add(3*time.Minute), cursor, 3)
		must(t, err)
		for _, c := range items {
			seen = append(seen, fmt.Sprintf("%s/%s/%v", c.At.UTC().Format("15:04"), c.Purpose, c.Valid))
		}
		if next == "" {
			break
		}
		if len(items) != 3 {
			t.Fatalf("page %d: %d items with a next cursor", page, len(items))
		}
		cursor = next
	}
	want := []string{"10:03/b/false", "10:03/a/true", "10:02/b/false", "10:02/a/true", "10:01/b/false", "10:01/a/true", "10:00/b/false", "10:00/a/true"}
	if strings.Join(seen, " ") != strings.Join(want, " ") {
		t.Fatalf("pages:\n%v\nwant\n%v", seen, want)
	}
	items, _, err := s.ChecksOf(ctx, "p2", time.Time{}, time.Time{}, "", 100)
	must(t, err)
	if len(items) != 5 || items[0].Reason != "" || items[0].System != "crm" {
		t.Fatalf("unbounded: %+v", items)
	}
}

// TestLogChecksInsertVersusCopy measures the unnest INSERT LogChecks uses against pgx CopyFrom.
func TestLogChecksInsertVersusCopy(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	copyFrom := func(at time.Time, rs []consent.Result) error {
		src := pgx.CopyFromSlice(len(rs), func(i int) ([]any, error) {
			return []any{at, "crm", rs[i].Principal, string(rs[i].Purpose), rs[i].Valid, nullString(string(rs[i].Reason))}, nil
		})
		_, err := s.primary.CopyFrom(ctx, pgx.Identifier{"checks"}, []string{"at", "system_id", "principal_id", "purpose_id", "valid", "reason"}, src)
		return err
	}
	const rounds = 20
	measure := func(rs []consent.Result, log func(time.Time, []consent.Result) error) time.Duration {
		must(t, log(time.Now(), rs)) // warm the connection and statement
		start := time.Now()
		for range rounds {
			must(t, log(time.Now(), rs))
		}
		return time.Since(start) / rounds
	}
	for _, n := range []int{5, 500, 5000} {
		rs := results(n, n%2 == 0)
		insert := measure(rs, func(at time.Time, rs []consent.Result) error { return s.LogChecks(ctx, "crm", at, rs) })
		cp := measure(rs, copyFrom)
		t.Logf("%5d rows: unnest INSERT %v, COPY %v (per call, mean of %d after a warm-up call)", n, insert, cp, rounds)
	}
	var count int
	must(t, s.primary.QueryRow(ctx, `SELECT count(*) FROM checks`).Scan(&count))
	if count != 2*(rounds+1)*(5+500+5000) {
		t.Fatalf("rows logged: %d", count)
	}
}

// TestDigestDay recomputes the digest by hand from the design's encoding. [design section 11]
func TestDigestDay(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	must(t, s.EnsureCheckPartition(ctx, day))
	ist := time.FixedZone("IST", 5*3600+1800)
	must(t, s.LogChecks(ctx, "crm", time.Date(2026, 10, 8, 23, 59, 59, 999999000, time.UTC), []consent.Result{{Principal: "p2", Purpose: "a", Valid: true}}))
	must(t, s.LogChecks(ctx, "sms", time.Date(2026, 10, 8, 9, 30, 0, 123456000, ist), []consent.Result{
		{Principal: "p1", Purpose: "b", Valid: false, Reason: consent.ReasonWithdrawn},
		{Principal: "p1", Purpose: "a", Valid: true},
	}))
	must(t, s.LogChecks(ctx, "crm", time.Date(2026, 10, 8, 9, 30, 0, 123456000, ist), []consent.Result{{Principal: "p1", Purpose: "a", Valid: true}}))
	must(t, s.LogChecks(ctx, "crm", day.Add(24*time.Hour), []consent.Result{{Principal: "p9", Purpose: "a", Valid: true}}))      // next day
	must(t, s.LogChecks(ctx, "crm", day.Add(-time.Microsecond), []consent.Result{{Principal: "p9", Purpose: "a", Valid: true}})) // previous day

	lines := []string{
		`{"at":"2026-10-08T04:00:00.123456Z","principal":"p1","purpose":"a","reason":null,"system":"crm","valid":true}`,
		`{"at":"2026-10-08T04:00:00.123456Z","principal":"p1","purpose":"a","reason":null,"system":"sms","valid":true}`,
		`{"at":"2026-10-08T04:00:00.123456Z","principal":"p1","purpose":"b","reason":"withdrawn","system":"sms","valid":false}`,
		`{"at":"2026-10-08T23:59:59.999999Z","principal":"p2","purpose":"a","reason":null,"system":"crm","valid":true}`,
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n") + "\n"))
	d, err := s.DigestDay(ctx, time.Date(2026, 10, 8, 15, 0, 0, 0, ist))
	must(t, err)
	if d.Day != "2026-10-08" || d.Partition != "checks_2026_10" || d.Count != 4 || d.Hash != consent.Hash("sha256:"+hex.EncodeToString(sum[:])) {
		t.Fatalf("digest %+v", d)
	}
	has, err := s.HasDigest(ctx, day)
	must(t, err)
	if has {
		t.Fatal("digest reported before it was written")
	}
	appendEvent(t, s, consent.FiduciaryChain, consent.Event{Type: consent.ChecksDigest, System: "consent", Day: d.Day, Partition: d.Partition, Count: &d.Count, Hash: d.Hash})
	has, err = s.HasDigest(ctx, day.Add(5*time.Hour))
	must(t, err)
	if !has {
		t.Fatal("digest not found after it was written")
	}
	empty, err := s.DigestDay(ctx, day.AddDate(0, 0, 3))
	must(t, err)
	emptySum := sha256.Sum256(nil)
	if empty.Count != 0 || empty.Hash != consent.Hash("sha256:"+hex.EncodeToString(emptySum[:])) {
		t.Fatalf("empty day %+v", empty)
	}
}
