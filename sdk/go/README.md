# Consent Lifecycle Manager: Go SDK

Standard library only. Go 1.23 or later.

    go get github.com/lattiq/consent/sdk/go

## Quickstart

```go
c := consent.New("https://consent.example.com", os.Getenv("CONSENT_KEY"))

res, err := c.Capture(ctx, &consent.CaptureRequest{
	Principal: "CUST-0042871", Actor: consent.Actor{Type: "principal"},
	Channel: "app", Method: "screen",
	Choices: []consent.Choice{{Purpose: "loan-offers-sms", Choice: "decline"}},
})
results, err := c.Check(ctx, []string{"CUST-0042871"}, []string{"loan-offers-sms"})

err = c.Follow(ctx, savedCursor, func(e consent.FeedEntry) error {
	return stopProcessing(e.Event) // stop events are acked after this returns nil
}, consent.WithCursorSaved(saveCursor))
```

Also: `Artefact`, `History` (a `iter.Seq2[Event, error]`), `NoticeSent`, `Notice` (the current
version) and `NoticeVersion` (a given one), `ReadFeed` (one page), `Feed` (iterates entries
until caught up; `Cursor()` is the resume point), `Ack`, `Evidence`, `JWKS`. Options: `WithTimeout`
(default 10 s), `WithHTTPClient`, `WithUserAgent`.

`Capture` and `NoticeSent` set an `Idempotency-Key` when you leave it empty and store it on
the request, so retrying the same value is safe. `Follow` stores nothing: `WithCursorSaved`
is called after each page is handled and acknowledged.

## Errors

Every non-2xx response is a `*consent.Error` with the problem+json fields.

```go
var e *consent.Error
if errors.As(err, &e) && e.Code() == "capture_refused" {
	for _, item := range e.Errors { fmt.Println(item["purpose"], item["code"]) }
}
```

## Verify evidence offline

```go
doc, _ := c.Evidence(ctx, "CUST-0042871", false)
keys, _ := c.JWKS(ctx)
report, err := consent.Verify(doc, keys) // err: unreadable JSON; report.OK: all checks passed
```

Six checks, in this order:

- `signature`: schema, detached JWS (EdDSA, `b64: false`, `crit: ["b64"]`), `kid` in the JWKS, `exported_at` within the key's validity window
- `event_hashes`: `n` equals position, principal matches, `sha256(JCS(event))` per event
- `chain_links`: `prev` of the first event is null, `prev[i]` equals `hash[i-1]`
- `chain_head`: `chain.n` equals the event count, `head` equals the last hash, `artefact.chain` equals `chain`
- `artefact_signature`: JWS over the artefact without its signature, `as_of` within the key's validity window
- `notice_hashes`: every `notices[]` entry hashes to its `hash`; every event `notice` matches an entry on id, version, language and hash (and `privacy_policy_hash` if present)

A seventh check, `artefact_derivation` (the artefact equals the state replayed from the events and config versions), runs only on the server and in the CLI: use `consent evidence verify` or `POST /v1/evidence/verify`. Pass the exact bytes you stored.

## Test

    go test ./...

CI runs the tests on Go 1.23, the floor `go.mod` declares, and on the latest stable Go.

## Versions

This is a separate module (`github.com/lattiq/consent/sdk/go`). Go finds its versions through tags that carry the
directory prefix: release `v1.2.3` of the SDK is the tag `sdk/go/v1.2.3`.
