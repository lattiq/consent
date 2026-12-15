# Integrate

**Audience:** engineers who connect screens and downstream systems.  
**Scope:** capture, check and feed from application code, and the SDKs.

Three jobs: record what people choose, ask before using data, and stop when people withdraw. The examples use the server and keys from the [quickstart](../../README.md). The full contract is [api/openapi.yaml](../../api/openapi.yaml), and you can read it online at [lattiq.github.io/consent](https://lattiq.github.io/consent/). To browse it and send requests from a web page, start the server with `--docs` and open http://localhost:8080/docs. `make quickstart` does this for you.

## 1. Capture from a screen

The browser never holds an API key. Your backend exposes two endpoints and forwards them with a key that has the `capture` and `read` scopes. It sets the principal from the logged-in session, not from the request body.

```js
// proxy.mjs: node proxy.mjs, with CONSENT_KEY set
import { createServer } from 'node:http';

const API = process.env.CONSENT_URL ?? 'http://localhost:8080';
const KEY = process.env.CONSENT_KEY;

createServer(async (req, res) => {
  const url = new URL(req.url, 'http://x');
  const notice = url.pathname.match(/^\/consent\/notices\/([\w-]+)$/);
  let target;
  if (req.method === 'GET' && notice) target = `/v1/notices/${notice[1]}${url.search}`;
  else if (req.method === 'POST' && url.pathname === '/consent/captures') target = '/v1/captures';
  else return res.writeHead(404).end();

  const principal = 'CUST-1001'; // take this from the logged-in session, never from the request
  let body;
  if (req.method === 'POST') {
    const chunks = [];
    for await (const c of req) chunks.push(c);
    body = JSON.stringify({ ...JSON.parse(Buffer.concat(chunks)), principal });
  }
  const up = await fetch(API + target, {
    method: req.method, body,
    headers: { authorization: `Bearer ${KEY}`, 'content-type': 'application/json', 'idempotency-key': req.headers['idempotency-key'] ?? '' },
  });
  res.writeHead(up.status, { 'content-type': up.headers.get('content-type') });
  res.end(Buffer.from(await up.arrayBuffer()));
}).listen(8090);
```

Then drop the screens from [frontend/web/](../../frontend/web/README.md) into your pages:

```html
<consent-notice notice-url="/consent/notices/onboarding" capture-url="/consent/captures" principal="CUST-1001" channel="web"></consent-notice>
<script type="module" src="/consent-notice.js"></script>
```

The element fetches the notice, shows one accept and one decline per purpose, posts the choices and tells the person plainly when the server refuses (guardian needed, ask-again wait, notice out of date). `<consent-manage>` shows current state and a withdraw button. Other channels (app, branch, call centre, SMS, WhatsApp, IVR) post the same request with a different `channel` and `method`: see [docs/channels](../channels).

Rules that matter:

- Send an `Idempotency-Key` on every capture. A retry with the same key returns the stored result and writes nothing twice.
- Send the notice `hash` you fetched. The server refuses an unknown hash (`notice_hash_mismatch` or `notice_unknown`).
- Withdrawing is the same call with `choice: decline`. The server turns it into a `withdrawn` event.
- A 409 `capture_refused` lists each refusal with a code. Show it; do not retry.

### Choosing the principal id

The `principal` is stored in clear in every table and in every evidence export, and a chain cannot be erased. Use an opaque id.

- Use your internal customer id (`CUST-1001`).
- Never use a phone number, an email address, a name or a government number.
- If a contact detail is the only stable key you have, derive the id with a keyed hash: HMAC-SHA-256 with a secret you hold and keep out of this product. A plain SHA-256 of a phone number can be reversed by trying every number, so it is not enough.

```python
import hmac, hashlib
principal = hmac.new(SECRET, b"CUST-1001", hashlib.sha256).hexdigest()[:32]
```

To make the server enforce the shape, set `policy.principal_id_pattern` in the [config](config.md), for example `[a-f0-9]{32}` for the id above. The server then refuses any other id in a capture, check or notice-sent call with 422 `principal_invalid`. It matches the whole id.

Keep the mapping from id to person in your own systems. Erasing that link is how you answer an erasure request without touching the evidence. See [ADR 0011](../adr/0011-opaque-principal-ids.md).

## 2. Check from a system

Ask before each use of the data. One call takes up to 1000 principals and 50 purposes:

```
curl -s -X POST localhost:8080/v1/checks -H "Authorization: Bearer $SMS_KEY" -H "Content-Type: application/json" \
  -d '{"principals":["CUST-1001","CUST-2002"],"purposes":["loan-offers-sms"]}'
```

```
{"results":[{"principal":"CUST-1001","purpose":"loan-offers-sms","valid":false,"reason":"withdrawn"},{"principal":"CUST-2002","purpose":"loan-offers-sms","valid":false,"reason":"never_asked"}]}
```

Only `valid: true` means you may process. Any other answer, and any error, means you may not. If the server is down, a check fails with 503: do not fall back to a cached "yes". A valid answer carries `until`; treat it as a ceiling, not a licence to cache. A batch job should check in bulk at the start and again before it sends.

The key's system decides the answer: a system not mapped to a purpose in the config gets `not_mapped`.

## 3. Follow the feed and acknowledge stops

Withdrawals, expiries and supersessions must reach every system that holds the data. Each system reads the feed with its own key, keeps its cursor, and acknowledges stops after it has acted.

```
curl -s "localhost:8080/v1/feed?cursor=0" -H "Authorization: Bearer $SMS_KEY"
```

```
{"items":[ ...,{"seq":9,"ack_required":true,"event":{"id":"01a11b25-61b6-7651-b323-2f9b1ab4eaaf","type":"withdrawn", ...}}],"next_cursor":10,"head":10}
```

Loop: read from the saved cursor, handle each item in order, acknowledge items with `ack_required`, save `next_cursor`, repeat. Save the cursor only after the work is done, so a crash replays instead of skipping. Handlers must tolerate seeing an item twice.

```
curl -s -X POST localhost:8080/v1/feed/acks -H "Authorization: Bearer $SMS_KEY" -H "Content-Type: application/json" \
  -d '{"events":["01a11b25-61b6-7651-b323-2f9b1ab4eaaf"]}'
```

```
{"acknowledged":1,"rejected":[]}
```

The console Systems screen shows each system's cursor, lag and unacknowledged stops, and turns red when one is older than an hour.

## 4. The SDKs

Each SDK does capture, check, feed following with acknowledgement, and offline evidence verification. The snippets below ran against the quickstart server.

Python (`PYTHONPATH=sdk/python/src`):

```python
from lattiq_consent import Client
c = Client("http://localhost:8080", token=SMS_KEY)
print(c.check(["CUST-1001"], ["loan-offers-sms"])[0])
for e in c.feed(0):
    print(e["seq"], e["event"]["type"], e["ack_required"])
```

```
{'principal': 'CUST-1001', 'purpose': 'loan-offers-sms', 'valid': False, 'reason': 'withdrawn'}
1 config_published False
5 given False
9 withdrawn True
```

Go:

```go
c := consent.New("http://localhost:8080", os.Getenv("CONSENT_KEY"))
r, err := c.Check(ctx, []string{"CUST-1001"}, []string{"loan-offers-sms"})
```

```
[{Principal:CUST-1001 Purpose:loan-offers-sms Valid:false Basis: Until:<nil> Reason:withdrawn}] <nil>
```

TypeScript:

```ts
const c = new ConsentClient({ baseUrl: "http://localhost:8080", token: process.env.K });
console.log(await c.check(["CUST-1001"], ["loan-offers-sms"]));
```

Java: `Client.builder(url, key).build().check(List.of("CUST-1001"), List.of("loan-offers-sms"))`. This line was not run here; the SDK has its own test suite.

Every SDK has a `follow` helper that reads the feed, calls your handler per entry and acknowledges stops only after the handler returns. Each README lists errors and the verify checks: [Go](../../sdk/go/README.md), [Java](../../sdk/java/README.md), [Python](../../sdk/python/README.md), [TypeScript](../../sdk/typescript/README.md).
