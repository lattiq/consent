# lattiq-consent (Python)

Client for the Consent Lifecycle Manager API and an offline verifier for signed evidence exports.
The client uses only the standard library (Python 3.11+). Verification needs `cryptography` for
Ed25519, as an optional extra.

## Install

```sh
pip install lattiq-consent            # client only
pip install 'lattiq-consent[verify]'  # adds offline verification
```

## Quickstart

```python
import threading
from lattiq_consent import Client

client = Client("https://consent.example.com", token="ck_k1_secret")

client.capture(
    {
        "principal": "CUST-0042871",
        "actor": {"type": "principal"},
        "channel": "app",
        "method": "screen",
        "choices": [{"purpose": "loan-offers-sms", "choice": "decline"}],
    }
)  # sends a fresh Idempotency-Key; pass idempotency_key= to control it

result = client.check(["CUST-0042871"], ["loan-offers-sms"])[
    0
]  # result["valid"], result.get("reason")

stop = threading.Event()
client.follow(lambda entry: stop_sending(entry["event"]), cursor=saved, stop=stop)
```

`follow` polls the feed, calls your handler per entry, and acknowledges stop events only after
the handler returns. It stores nothing: persist `entry["seq"]` yourself. For manual control,
`for entry in client.feed(cursor)` yields entries and `feed.cursor` is always the resume point.
Also available: `artefact`, `history` (generator), `notice_sent`, `notice` (current version, or a given
one), `read_feed` (one page), `ack`, `evidence`, `jwks`.
Methods take and return plain dicts shaped like `api/openapi.yaml`.

## Errors

Every non-2xx response raises `ConsentError` with `status`, `type`, `title`, `detail`, `instance`,
`errors` and `code` (the slug, such as `capture_refused` or `in_progress`). Timeouts and network
failures surface as `TimeoutError` and `urllib.error.URLError`.

```python
try:
    client.capture(req)
except ConsentError as e:
    if e.code == "capture_refused":
        print(e.errors)
    else:
        raise
```

## Verify evidence offline

```python
from lattiq_consent import verify

report = verify(client.evidence("CUST-0042871"), client.jwks())
assert report["ok"], report["failures"]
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
make install   # uv sync --all-extras
make check     # ruff, ruff format --check, mypy, pytest
make build     # sdist and wheel, then twine check
```

Without `make`: `uv sync --all-extras && uv run pytest`. `LICENSE` here is a copy of the repository
root file, because the sdist needs it inside the package directory.

The package uses a `src/` layout on purpose: tests import the installed package, not the source tree.
