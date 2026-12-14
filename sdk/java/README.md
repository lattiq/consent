# Consent Lifecycle Manager: Java SDK

JDK 17 or later, no dependencies (`java.net.http`, built-in Ed25519).

Maven coordinates `com.lattiq:consent-sdk:0.1.0` (`pom.xml` has no dependencies), or copy
`src/main/java/com/lattiq/consent` into your build.

## Quickstart

```java
Client c = Client.builder("https://consent.example.com", System.getenv("CONSENT_KEY")).build();

var res = c.capture(CaptureRequest.builder("CUST-0042871", Actor.principal(), "app", "screen")
        .choice("loan-offers-sms", "decline").build());
List<CheckResult> results = c.check(List.of("CUST-0042871"), List.of("loan-offers-sms"));

c.follow(savedCursor,
        entry -> stopProcessing(entry.event()), // stop events are acked after this returns
        Client.FollowOptions.defaults().withCursorSaved(this::saveCursor));
```

Also: `artefact`, `history` (lazy `Iterable<Event>`), `noticeSent`, `notice` (current version, or
a given one), `readFeed` (one page), `feed` (an `Iterable` of entries until caught up; `cursor()` is
the resume point), `ack`, `evidence`, `jwks`. Defaults: 10 s timeout, override with `Builder.timeout` or `Builder.httpClient`.

`capture` and `noticeSent` generate an `Idempotency-Key` when you pass none; set
`idempotencyKey(...)` on the request to reuse one across retries. `follow` stores nothing:
the `cursorSaved` callback runs after each page is handled and acknowledged. It runs until the
thread is interrupted or the handler throws.

## Errors

Non-2xx responses throw `ConsentException` with `status()`, `type()`, `title()`, `detail()`,
`instance()`, `errors()` and `code()` (the problem slug, such as `capture_refused`).
Network failures throw `UncheckedIOException`.

```java
try { c.capture(req); }
catch (ConsentException e) { if (e.code().equals("capture_refused")) e.errors().forEach(System.out::println); }
```

## Verify evidence offline

```java
Verifier.Report r = Verifier.verify(c.evidence("CUST-0042871", false), c.jwks());
if (!r.ok()) r.failures().forEach(System.out::println);
```

Six checks, in this order:

- `signature`: schema, detached JWS (EdDSA, `b64: false`, `crit: ["b64"]`), `kid` in the JWKS, `exported_at` within the key's validity window
- `event_hashes`: `n` equals position, principal matches, `sha256(JCS(event))` per event
- `chain_links`: `prev` of the first event is null, `prev[i]` equals `hash[i-1]`
- `chain_head`: `chain.n` equals the event count, `head` equals the last hash, `artefact.chain` equals `chain`
- `artefact_signature`: JWS over the artefact without its signature, `as_of` within the key's validity window
- `notice_hashes`: every `notices[]` entry hashes to its `hash`; every event `notice` matches an entry on id, version, language and hash (and `privacy_policy_hash` if present)

A seventh check, `artefact_derivation` (the artefact equals the state replayed from the events and config versions), runs only on the server and in the CLI: use `consent evidence verify` or `POST /v1/evidence/verify`. Pass the exact text you stored. Unreadable input throws `IllegalArgumentException`.

## Test

    sh test.sh

It needs JDK 17 or later on the PATH, or `JAVA_HOME` set.
