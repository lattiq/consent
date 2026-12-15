# Consent Lifecycle Manager

An open-source server that records, checks and proves consent under India's DPDP Act. One Go binary and one Postgres database.

It keeps every consent choice as a hash-chained, signed event. Your systems ask it "may I use this person's data for this purpose?" and get an answer in milliseconds, and they hear about withdrawals through a change feed. Any person's history exports as a signed document that a regulator or auditor can verify offline.

It is for data fiduciaries that need consent management without buying a platform: lenders, insurers, fintechs and others who run their own infrastructure. You bring a config file that lists your purposes and notices. The server does the rest.

**API reference:** [lattiq.github.io/consent](https://lattiq.github.io/consent/). To send requests from it, run the quickstart below: a local server serves the same reference with Try it.

## Try it in two minutes (Docker)

You need Docker with Compose. From the repository root:

```
make quickstart
```

This builds the server, starts Postgres, loads the [lending example](backend/examples/lending) config and creates a demo key. The output ends with a link to **http://127.0.0.1:8080/docs** that carries the key. Open it: the API reference, with a Test button on every operation and the key already filled in, so you can send real requests straight away. Start with `GET /notices/{notice}` (`onboarding`, `en`), then `POST /captures` and `POST /checks`.

The API is on the same port, and the demo key is printed in the output, so curl and the SDKs work too. `make quickstart-down` stops it and deletes its data. Everything listens on 127.0.0.1 only. The demo key belongs to the system `mobile-app` with every system scope, and staff routes are not set up here; the quickstart below covers them.

Without make: `docker compose -f deploy/compose/quickstart.yml up --build`.

## Quickstart (15 minutes, no Docker)

This walks through every step by hand, including staff tokens and evidence export.


Run every command from the repository root. You need Go 1.26, Node 22 or later, curl, Python 3 (for pretty-printing) and the Postgres 16 server and client tools (`initdb`, `pg_ctl`, `psql`, `createdb`). On macOS: `brew install postgresql@16`. On Debian or Ubuntu: `sudo apt install postgresql-16`, then `export PATH=/usr/lib/postgresql/16/bin:$PATH`. Without a package manager, any Postgres 16 you can reach works: skip step 2, set `CONSENT_DB_URL` to it in step 3, and run the one `psql` command in step 3 from any machine that has it.

### 1. Build

```
go -C backend build -o ../consent ./cmd/consent
./consent version
```

```
dev (unknown)
```

### 2. Start Postgres

With the tools from the prerequisites on your `PATH` (on macOS, `export PATH="$(brew --prefix postgresql@16)/bin:$PATH"`):

```
initdb -D ./pgdata -U postgres -A trust
pg_ctl -D ./pgdata -o "-p 55432" -l pg.log start
createdb -h 127.0.0.1 -p 55432 -U postgres consent
```

Any Postgres 16 works. The rest of this page uses port 55432 and the database `consent`.

### 3. Migrate and create the app login

```
export CONSENT_DB_URL=postgres://postgres@127.0.0.1:55432/consent
./consent migrate
```

```
applied 1 migration(s)
```

The migration creates a role `consent_app` that can only append to the evidence tables. Give it a login and run the server as that role, so a bug cannot rewrite evidence:

```
psql "$CONSENT_DB_URL" -c "ALTER ROLE consent_app LOGIN PASSWORD 'dev'"
export CONSENT_DB_URL=postgres://consent_app:dev@127.0.0.1:55432/consent
```

### 4. Create keys

```
./consent keys create signing > signing.key
chmod 600 signing.key
./consent keys create api --system mobile-app --scopes capture,check,read > app.key
./consent keys create api --system sms-campaigns --scopes check,feed > sms.key
```

```
registered signing key 4b406ec53214e915
key id 495c98b6f51b0fa2
key id 75c9fa336da6b585
```

`signing.key` signs every evidence document. `app.key` and `sms.key` are API keys for two systems named in the example config. Each key is printed once and only its hash is stored.

### 5. Serve

```
./consent serve --signing-key-file signing.key --config backend/examples/lending/config.yaml
```

The server publishes the config as version 1 on first start. In another terminal:

```
curl -s localhost:8080/readyz
```

```
ok
```

### 6. Capture a choice

The person must see a notice, and the capture carries the notice hash. Fetch the hash, then record three choices:

```
export APP_KEY=$(cat app.key)
export SMS_KEY=$(cat sms.key)
HASH=$(curl -s -H "Authorization: Bearer $APP_KEY" "localhost:8080/v1/notices/onboarding?lang=en" \
  | python3 -c 'import sys,json; print(json.load(sys.stdin)["hash"])')

curl -s -X POST localhost:8080/v1/captures \
  -H "Authorization: Bearer $APP_KEY" -H "Idempotency-Key: demo-1" -H "Content-Type: application/json" \
  -d '{"principal":"CUST-1001","actor":{"type":"principal"},"channel":"app","method":"screen",
       "notice":{"id":"onboarding","version":5,"language":"en","hash":"'"$HASH"'"},
       "choices":[{"purpose":"loan-underwriting","choice":"accept"},
                  {"purpose":"loan-offers-sms","choice":"accept"},
                  {"purpose":"partner-cross-sell","choice":"decline"}]}' \
  | python3 -c 'import sys,json; d=json.load(sys.stdin); print([(e["type"],e["purpose"]) for e in d["events"]])'
```

```
[('given', 'loan-underwriting'), ('given', 'loan-offers-sms'), ('declined', 'partner-cross-sell')]
```

`"version":5` is the version of the `onboarding` notice in `backend/examples/lending/config.yaml`; the capture must name the version the person saw, and the server refuses an out-of-date one.

`account-servicing` is not in the request: it rests on legitimate use, not consent, and the server refuses a consent choice for it (`purpose_not_consent`).

### 7. Check

The SMS tool asks before sending:

```
curl -s -X POST localhost:8080/v1/checks -H "Authorization: Bearer $SMS_KEY" -H "Content-Type: application/json" \
  -d '{"principals":["CUST-1001","CUST-2002"],"purposes":["loan-offers-sms"]}'
```

```
{"results":[{"principal":"CUST-1001","purpose":"loan-offers-sms","valid":true,"basis":"consent","until":"2027-10-08T17:53:46.16354+05:30"},{"principal":"CUST-2002","purpose":"loan-offers-sms","valid":false,"reason":"never_asked"}]}
```

### 8. Withdraw and see the stop

```
curl -s -X POST localhost:8080/v1/captures -H "Authorization: Bearer $APP_KEY" -H "Content-Type: application/json" \
  -d '{"principal":"CUST-1001","actor":{"type":"principal"},"channel":"app","method":"screen",
       "choices":[{"purpose":"loan-offers-sms","choice":"decline"}]}' \
  | python3 -c 'import sys,json; d=json.load(sys.stdin); print([(e["type"],e["purpose"]) for e in d["events"]])'
```

```
[('withdrawn', 'loan-offers-sms')]
```

The same check now returns `"valid":false,"reason":"withdrawn"`. The withdrawal is on the feed with `ack_required: true`. A sequencer that runs every 250 ms puts new events on the feed in order, so an event appears within about a second of the capture. Read the feed:

```
curl -s "localhost:8080/v1/feed?cursor=0" -H "Authorization: Bearer $SMS_KEY" \
  | python3 -c 'import sys,json; print([(i["seq"],i["ack_required"],i["event"]["type"],i["event"]["id"]) for i in json.load(sys.stdin)["items"]])'
```

```
[(1, False, 'config_published', '01a11b78-2ce5-75d5-adfe-7e90ca277f6b'), (5, False, 'given', '01a11b78-38f3-74b0-98c2-f6f30f65b2bd'), (9, True, 'withdrawn', '01a11b78-3921-7353-8b4e-6ba8b3e9b7af')]
```

If the list stops before `withdrawn`, the sequencer has not got to it yet: run the command again. The ids differ on every run.

Acknowledge the withdrawal once the SMS tool has stopped. This reads the id of the entry with `ack_required` from the feed, and tries a second time after a second if the sequencer has not got to it yet:

```
for try in 1 2; do
  EVT=$(curl -s "localhost:8080/v1/feed?cursor=0" -H "Authorization: Bearer $SMS_KEY" \
    | python3 -c 'import sys,json; print(next((i["event"]["id"] for i in json.load(sys.stdin)["items"] if i["ack_required"]), ""))')
  [ -n "$EVT" ] && break; sleep 1
done
curl -s -X POST localhost:8080/v1/feed/acks -H "Authorization: Bearer $SMS_KEY" -H "Content-Type: application/json" \
  -d '{"events":["'"$EVT"'"]}'
```

```
{"acknowledged":1,"rejected":[]}
```

### 9. Export and verify evidence

Evidence export is for staff, so it needs an OIDC access token with the role `compliance_owner`, `auditor` or `administrator`. In production that comes from your identity provider. For a local run, `backend/tools/devidp` is a development-only identity provider: it serves discovery and a JWKS on 127.0.0.1 and prints a token for a role and an audience. Never use it outside your machine.

In a new terminal, start it and keep it running. It prints the token as its first line:

```
go -C backend run ./tools/devidp --role compliance_owner --audience consent-dev > staff.token
```

Stop the server from step 5 (Ctrl-C) and start it again with the provider's issuer and audience:

```
./consent serve --signing-key-file signing.key --config backend/examples/lending/config.yaml \
  --oidc-issuer http://127.0.0.1:8084 --oidc-audience consent-dev
```

Back in the first terminal:

```
./consent evidence export CUST-1001 --server http://localhost:8080 --token "$(cat staff.token)" -o evidence.json
curl -s localhost:8080/v1/jwks > jwks.json
./consent evidence verify evidence.json --jwks jwks.json
```

```
evidence.json verified: 8 events, chain head sha256:22e63707bdf55c7aa30cee4bca7542e894648ac4d72f71d39467d6f0b56bb1e9
```

Verification needs no server and no database. See [docs/guides/evidence.md](docs/guides/evidence.md).

### 10. Open the demos

The screens are plain files. Each demo serves them next to a fake of the API, so they run without the server above:

```
node frontend/web/demo/server.mjs       # http://127.0.0.1:8082   notice, /manage.html, /demo/banner.html
node frontend/console/demo/server.mjs   # http://127.0.0.1:8083   the compliance console
```

The demo servers are a fake API for looking at the screens. They are not the engine and record nothing. To point the notice component at the real server from steps 1 to 9, run the 25-line proxy in [docs/guides/integrate.md](docs/guides/integrate.md#1-capture-from-a-screen) with `CONSENT_KEY=$APP_KEY`, serve it on the same origin as your page, and set the element's `notice-url` and `capture-url` to the proxy's `/consent/notices/onboarding` and `/consent/captures`. More in [frontend/web/README.md](frontend/web/README.md) and [frontend/console/README.md](frontend/console/README.md).

Screenshots, light and dark, desktop and 390 px wide, are in [docs/images](docs/images).

| | |
|---|---|
| ![Notice](docs/images/web-notice-light-desktop.png) | ![Console person](docs/images/console-person-light-desktop.png) |

## Stop it

```
pg_ctl -D ./pgdata stop
```

## Where next

| Read | For |
|---|---|
| [docs/guides/concepts.md](docs/guides/concepts.md) | purposes, notices, artefacts, events, the feed, states |
| [docs/guides/integrate.md](docs/guides/integrate.md) | capture from a screen, check from a system, follow the feed, the SDKs |
| [docs/guides/config.md](docs/guides/config.md) | write and publish a config, versions, re-consent |
| [docs/guides/operate.md](docs/guides/operate.md) | deploy, keys, backups, alerts, upgrades |
| [docs/guides/evidence.md](docs/guides/evidence.md) | export, verify offline, what the checks prove |
| [backend/content/TRANSLATIONS.md](backend/content/TRANSLATIONS.md) | which notice languages are reviewed (only English is human-written) |
| [docs/design.md](docs/design.md) | the full design |
| [docs/adr](docs/adr) | decisions and why |
| [docs/security.md](docs/security.md) | threat model and controls |
| [docs/compliance-mapping.md](docs/compliance-mapping.md) | DPDP Act and Rules provisions mapped to features and requirement IDs |
| [AGENTS.md](AGENTS.md) | repository layout, build and test commands, conventions for contributors and AI coding tools |
| [docs/requirements.md](docs/requirements.md) | every requirement ID and its text |
| [docs/traceability.md](docs/traceability.md) | each requirement, its code and its test |
| [docs/channels](docs/channels) and [docs/checklists](docs/checklists) | per-channel capture patterns and review checklists |
| [api/openapi.yaml](api/openapi.yaml) | the HTTP contract |
| [lattiq.github.io/consent](https://lattiq.github.io/consent/) | the API reference to read online, published on each release |
| [api/bruno](api/bruno) | a Bruno collection for every operation, run with `make api-test` |
| `/docs` on a server started with `--docs` | the API reference with Try it. The server always serves the spec at `/openapi.yaml`. |
| [deploy/README.md](deploy/README.md) | Compose, Helm, alerts, releases |
| `sdk/go`, `sdk/java`, `sdk/python`, `sdk/typescript` | clients and offline verifiers |

## Contributing

Contributions are welcome. Start with [CONTRIBUTING.md](CONTRIBUTING.md) for setup and what a change must include, and follow the [Code of Conduct](CODE_OF_CONDUCT.md). Report security problems privately as described in [SECURITY.md](SECURITY.md), not in a public issue. Changes between versions are in [CHANGELOG.md](CHANGELOG.md).

## Status

Version 0.1.0, an early release. Until 1.0, the API in `api/openapi.yaml`, the database schema and the evidence format may change between minor versions. Every breaking change is listed in [CHANGELOG.md](CHANGELOG.md) with what to do about it. CI builds the Docker image; the Compose file itself is not exercised in CI.
