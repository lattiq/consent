# @lattiq/consent (TypeScript)

Client for the Consent Lifecycle Manager API and an offline verifier for signed evidence exports.
No runtime dependencies: it uses `fetch` and WebCrypto, so it runs on Node 22.18+ and in browsers
with Ed25519 support.

## Install

```sh
npm install @lattiq/consent
```

## Quickstart

```ts
import { ConsentClient } from '@lattiq/consent';

const client = new ConsentClient({
  baseUrl: 'https://consent.example.com',
  token: process.env.CONSENT_KEY,
});

await client.capture({
  principal: 'CUST-0042871',
  actor: { type: 'principal' },
  channel: 'app',
  method: 'screen',
  choices: [{ purpose: 'loan-offers-sms', choice: 'decline' }],
}); // sends a fresh Idempotency-Key; pass { idempotencyKey } to control it

const [r] = await client.check(['CUST-0042871'], ['loan-offers-sms']); // r.valid, r.reason

const ctl = new AbortController();
await client.follow(
  async entry => {
    await stopSending(entry.event);
  },
  { cursor: saved, signal: ctl.signal }
);
```

`follow` polls the feed, calls your handler per entry, and acknowledges stop events only after the
handler resolves. It stores nothing: persist `entry.seq` yourself. For manual control,
`for await (const e of client.feed(cursor))` yields entries and `feed.cursor` is always the
resume point. Also available: `artefact`, `history` (async iterator), `noticeSent`, `notice`
(current version, or a given one), `readFeed` (one page), `ack`, `evidence`, `jwks`.

## Errors

Every non-2xx response throws `ConsentError` with the problem fields `status`, `type`, `title`,
`detail`, `instance`, `errors`, and `code` (the slug, such as `capture_refused` or `in_progress`).
Timeouts and network failures surface as the platform's own errors.

```ts
try {
  await client.capture(req);
} catch (e) {
  if (e instanceof ConsentError && e.code === 'capture_refused')
    console.log(e.errors);
  else throw e;
}
```

## Verify evidence offline

```ts
import { verify } from '@lattiq/consent';
const report = await verify(
  await client.evidence('CUST-0042871'),
  await client.jwks()
);
if (!report.ok) console.error(report.failures);
```

Six checks, in this order:

- `signature`: schema, detached JWS (EdDSA, `b64: false`, `crit: ["b64"]`), `kid` in the JWKS, `exported_at` within the key's validity window
- `event_hashes`: `n` equals position, principal matches, `sha256(JCS(event))` per event
- `chain_links`: `prev` of the first event is null, `prev[i]` equals `hash[i-1]`
- `chain_head`: `chain.n` equals the event count, `head` equals the last hash, `artefact.chain` equals `chain`
- `artefact_signature`: JWS over the artefact without its signature, `as_of` within the key's validity window
- `notice_hashes`: every `notices[]` entry hashes to its `hash`; every event `notice` matches an entry on id, version, language and hash (and `privacy_policy_hash` if present)

A seventh check, `artefact_derivation` (the artefact equals the state replayed from the events and config versions), runs only on the server and in the CLI: use `consent evidence verify` or `POST /v1/evidence/verify`.

## Test

```sh
npm ci
npm run check   # type-check, ESLint, Prettier
npm test        # node:test, no test dependencies
npm run build   # runs check first, then compiles to dist/
```

`make check`, `make fix` and `make build` wrap the same scripts. Node 24 is pinned in `.nvmrc`; the
package itself runs on Node 22.18 and later.
