# Security

**Audience:** security reviewers, operators and engineers who change the evidence or auth code.  
**Scope:** the threat model, data classes, controls with their tests, and the review and tool results for the first release. Reporting is in [SECURITY.md](../SECURITY.md).

This page is the threat model, the review record and the tool results for the first release. It
describes what the code does today. Where a control has limits, the limits are stated.

## Assets

| ID | Asset | What protects it |
| --- | --- | --- |
| A1 | Evidence integrity: the event chain, exports and artefacts | Hash chain per principal, Ed25519 signatures, append-only database role |
| A2 | Consent state: what the check path answers | Derivation from events, system identity taken from the key, idempotent capture |
| A3 | Signing key | File or environment variable outside the database, refused if other users can read it |
| A4 | Staff identity and roles | OIDC bearer tokens verified against the issuer, roles from a configured claim |
| A5 | System API keys | Only `sha256(secret)` is stored; secrets are 256 random bits |
| A6 | Personal data | The product stores a principal id you choose, not names or contact details; logs carry no principal id |

## Actors

| ID | Actor | Assumed capability |
| --- | --- | --- |
| TA1 | Fiduciary staff | Holds an OIDC token with one role. May make mistakes; may be malicious within that role. |
| TA2 | Downstream system | Holds one API key with a few scopes. May be compromised. |
| TA3 | Database administrator | Full read and write on Postgres. Outside the application's control. |
| TA4 | Network attacker | Can reach the listener, can send any bytes, cannot break TLS you terminate in front of it. |
| TA5 | Malicious principal input | Controls what a screen sends: strings, sizes and shapes of a capture, and the notice text a person sees. |
| TA6 | Config author | Writes the config directory on an operator machine. Trusted, but the CLI still keeps paths inside that directory. |

## Trust boundaries

1. Internet or intranet to the API listener. The server speaks plain HTTP; terminate TLS in front of it.
2. API listener to the admin listener. `/metrics` is on a second address, `127.0.0.1:8081` by default.
3. Application to Postgres. The app role can insert and select events, not update or delete them.
4. Application to the identity provider. Token verification fetches its keys; if it is down the answer is 503, not 401 and not allow.
5. Operator machine to the API. The CLI sends a rendered bundle; the server never reads a path from a request.
6. Browser to the API. The web components run in the fiduciary's page and hold no token; the console holds a staff token for the tab only. The API reference at `/docs`, off unless the server runs with `--docs`, holds whatever key the reader pastes, for the tab only. Its Content-Security-Policy allows scripts from the server and the pinned Scalar bundle on cdn.jsdelivr.net, and requests to the server only.

## Data classes

All data stays in your Postgres. The only outbound calls from the server are OIDC discovery and JWKS fetches, when staff tokens are enabled. Personal data here means data you can link to a person.

| Class | Example | Table | Protection at rest | Readable by | In logs | In exports |
| --- | --- | --- | --- | --- | --- | --- |
| Principal id | `CUST-1001` | `principals`, `events`, `feed`, `checks`, `consents` | Your volume and database encryption. Pseudonymous by [ADR 0011](adr/0011-opaque-principal-ids.md). | Roles with database access; staff roles through the API; systems with `check`, `capture`, `feed` or `read` scopes | No, at info level | Yes |
| Guardian id and verification reference | `GRD-77`, `kyc:ref-9` | `events` (document) | As above. Free text you supplied. | As above | No | Yes |
| Operator subject | `sub` of a staff token | `events` (`recorded_by`) | As above | Staff roles; database access | Yes, as `subject` | Yes |
| `custom` values | Fiduciary fields on a capture | `events` (document) | As above | As above | No | Yes |
| Consent events and the chain | `given`, `withdrawn` | `events` | Insert and select only for the app role; hash chain and signatures | As above | No | Yes, signed |
| Notice and message text | Rendered notice text per language | `config_versions` | Immutable rows; hashes pinned in events | Anyone who can read the notice endpoint | No | Hashes, and text on request |
| Check log | Who asked, for which purpose, the answer | `checks` | The app role can delete rows; deletion after a day is digested is detectable ([ADR 0004](adr/0004-check-path.md)) | Staff; database access | No | With `?checks=true` |
| API key hashes | `sha256(secret)` | `api_keys` | Hash only; 256-bit secrets | Database access | No | No |
| API key secrets | `ck_<id>_<secret>` | Not stored | Shown once at creation | Holder only | Never | No |
| Signing private key | Ed25519 key | Not in the database | File mode check; your secret store | The server process | Never | No |
| Database credentials | `CONSENT_DB_URL` | Environment or Secret | Your secret store | The server process, operators | Never | No |

## Threats, controls and tests

| Threat | Control | Test |
| --- | --- | --- |
| An event is altered, removed or inserted after the fact | Per-principal hash chain, head stored on the principal, `chain_links` and `chain_head` checks | `TestExportSignVerifyRoundTrip` in `backend/internal/evidence`; `TestVerifyRejectsOneByteMutation` in `sdk/go` |
| An export or artefact is forged | Detached JWS over the canonical document; `signature` and `artefact_signature` checks; key validity window | `TestExportSignVerifyRoundTrip` (artefact changed under a valid export signature); `TestVerifyArtefactSignatureIsCheckedOnItsOwn` in `sdk/go` |
| A retired or leaked key signs a later document | Verifier requires the document date inside the key's `[created_at, retired_at)` | `TestValidityWindow`, `TestRotation` |
| Stored notice text differs from what was shown | `notice_hashes` check re-hashes normalised text; `Normalise` is a fixed point | `TestNormalise`, `FuzzNormalise` |
| The app role rewrites history | Database grants: insert and select only on `events`; checks table cannot be dropped by the app role | `TestAppRoleCannotAlterEvidence` |
| A downstream system claims to be another | `system` comes from the key, never the body | `TestAuthMatrix` |
| Over-broad credential | Scopes on keys, roles on staff tokens, 403 without either | `TestAuthMatrix`, `TestStaffTokens` |
| Token for another audience or issuer | OIDC audience and issuer enforced; startup refuses an issuer with no audience | `TestStaffTokenForAnotherAudienceIsRejected`, `TestOIDCNeedsAnAudience` |
| Revoked key keeps working | The key cache lives 10 s at most; revocation takes effect after it | `TestKeyCacheAndRevocation` |
| Staff action attributed to someone else | `recorded_by` must equal the token subject | `TestStaffRecordedBy` |
| Replay of a capture | `Idempotency-Key`; a second request replays the stored response | `TestIdempotency` |
| Oversized or malformed body | 1 MiB limit (16 MiB for config publish and verify), unknown fields refused, 30 s request timeout | `TestProblems`, `FuzzDecodeCapture` |
| Slow clients and large headers | Read header, read, write and idle timeouts; 32 KiB header limit | `TestHTTPServerLimits` |
| Server errors leak internals | Unmapped errors become `500 internal error`; the cause goes to the log with a request id | `TestProblems` |
| Secrets or principal ids in logs | One access log line per request: id, route pattern, status, duration, system or subject. No headers, no body, no path values. | `TestLogsCarryNoPrincipal` (also checks the key secret) |
| SQL injection | Every statement uses bind parameters; no query is built from request data | Review (see below) |
| Path traversal through config | Notice and privacy policy paths must stay inside the config directory | `TestRenderFindings` |
| Stored XSS through notice or purpose text | Web components and console escape every interpolated value; links accept only `http`, `https` and `mailto` | `frontend/web/test`, `frontend/console/test` |
| Staff token theft from the console | Token kept in `sessionStorage` for the tab, never in `localStorage` or a cookie | `frontend/console/test` |
| Signing key left readable | The server refuses to start if the key file is open to other users | `TestEncodeDecode` in `backend/internal/sign` |
| Parser crash on hostile input | Native fuzz targets for JCS, notice normalise and render, label parsing, config decoding, evidence verify, request decoding | `Fuzz*` tests, run for 60 s each before release |

## Residual risks

These limits are design decisions, stated in design section 11. Each has an ID so issues and ADRs can cite it.

| ID | Risk | Action |
| --- | --- | --- |
| R1 | A person with write access to the database can rewrite a chain, including its head, and the next artefact will be consistent with the rewrite. The chain and signatures detect changes made after a document was signed. The window you cannot detect is as long as your export interval. | Export on a schedule and store the files where the database administrator cannot reach them. Keep the artefacts your systems already hold. |
| R2 | Checks are logged, not chained. The daily `checks_digest` event anchors each closed day. Rows of the current day are not anchored yet. | Include the fiduciary chain in your scheduled exports. |
| R3 | Anyone who holds the signing key can sign any document. | Keep the key off the database host, rotate it, and if it leaks retire it with `retired_at` set to the last trusted moment. |
| R4 | The server has no TLS. | Put the server behind a gateway that terminates TLS. |
| R5 | An API key is a bearer secret. Anyone who holds it has its scopes ([ADR 0008](adr/0008-authentication.md)). | Scope keys narrowly, one per system. Rotate on staff changes. |
| R6 | The product does not verify who a guardian or a person is (CAP-4). | The fiduciary verifies and records a reference. |
| R7 | The 10 s key cache means a revoked key can work for up to 10 s on an instance that cached it. | Revoke early. For an incident, also block the key at the gateway. |
| R8 | Principal ids, guardian ids, operator subjects, verification references and `custom` values are stored in clear ([ADR 0011](adr/0011-opaque-principal-ids.md)). A caller can send a phone number or email as an id. | Use internal ids or keyed hashes. Encrypt the database volume. |

## Review record

| Item | Result |
| --- | --- |
| Secrets in logs | None. Authorization headers, bodies and path values are never logged. Test extended to cover the key secret. |
| Key comparison | The secret is never compared in application code. The store looks the row up by `id` and `sha256(secret)`; 256-bit secrets make a timing attack on the hash lookup unusable. No `==` on secrets exists. |
| Signing key file | Fixed. `sign.Load` now refuses a file readable or writable by other users. Group access is allowed for Kubernetes `fsGroup` mounts. The Helm chart now sets `fsGroup` and mode `0440`, because the old `0400` root-owned mount was unreadable by the non-root user. Docker Compose bind mounts keep the host mode: use `chmod 640` and a matching group, or `600` with a matching user. |
| HTTP server | Fixed. Header limit was the 1 MiB default; now 32 KiB. Read header, read, write and idle timeouts were already set. |
| Problem details | No stack, SQL or Go type names. Decoding errors are rewritten in terms of JSON fields. |
| SQL | All statements in `backend/internal/store/postgres` use `$n` parameters. gosec reports no injection finding. |
| Path traversal | Fixed. A notice or privacy policy path in a config could point outside the config directory; `filepath.IsLocal` is now required. The server never reads paths from requests. |
| Integer conversions | Fixed. A `uint64` policy value above the `int` range wrapped; the pool size is clamped to `int32`. |
| Evidence verify names | The server now reports the six SDK check names plus `artefact_derivation`, and checks the artefact's own signature, which it did not before. |
| Notice normalisation | Fixed. Found by fuzzing: a text starting with two byte order marks was not a fixed point of `Normalise`, so a stored hash could differ from a re-normalised one. All leading marks are now dropped. |
| Web components XSS | Every value goes through `escapeHtml`; fiduciary URLs are scheme-checked; no `eval`, no `document.write`. |
| Console token storage | `sessionStorage` only. |

## Tool results

`govulncheck ./...` on Go 1.26.3 reported one module finding and ten standard library findings.

- `golang.org/x/text` v0.40.0 (GO-2026-6629): fixed by upgrading to v0.41.0.
- Standard library (net/http, crypto/tls, crypto/x509, net/url, encoding/xml, encoding/asn1, net/textproto): fixed in Go 1.26.4 to 1.26.6. These come from the toolchain, not from the module. Release builds must use Go 1.26.6 or later. The Dockerfile and CI resolve the newest 1.26 patch.

`gosec ./...` reported 23 issues.

| Rule | Where | Verdict |
| --- | --- | --- |
| G115 integer conversion (2) | `backend/internal/config/defaults.go`, `backend/internal/store/postgres/postgres.go` | Fixed |
| G704 SSRF (2) | `backend/cmd/consent/remote.go` | Justified: the CLI calls the server URL its operator passes on the command line |
| G703, G304 path (7) | `backend/cmd/consent/evidencecmd.go`, `backend/internal/config`, `backend/internal/notice/labels.go`, `backend/internal/sign/keys.go` | Justified: paths come from the operator's flags and config, and config paths are now confined to the config directory |
| G703, G301, G306 (3) | `backend/tools/fixturegen/main.go` | Justified: test fixture generator, not shipped |
| G705 XSS | `backend/internal/api/api.go` | Justified: the body is JSON with `Content-Type: application/json` |
| G104 unhandled errors (5) | `backend/internal/store/postgres/jobs.go`, `configs.go`, `backend/internal/auth/authtest`, `backend/cmd/consent/serve.go` | Justified: close and unlock on a path that is already failing, and test helpers |

## Fuzzing

Native Go fuzz targets live next to the code. Run one for a minute with
`go test ./internal/notice -run '^$' -fuzz '^FuzzNormalise$' -fuzztime 60s`.

| Target | Package | Property |
| --- | --- | --- |
| `FuzzCanonicalize` | `backend/internal/jcs` | No panic; output is valid JSON and a fixed point |
| `FuzzNormalise` | `backend/internal/notice` | Output passes `IsNormalised`; has only LF; one trailing LF |
| `FuzzRender` | `backend/internal/notice` | No panic; `Render` accepts only what `Placeholders` accepts |
| `FuzzParseLabels` | `backend/internal/notice` | No panic |
| `FuzzConfigDecode` | `backend/internal/config` | No panic in decode and validate; decoded config marshals |
| `FuzzVerify` | `backend/internal/evidence` | No panic on mutated exports; report lists every check |
| `FuzzDecodeCapture` | `backend/internal/api` | Accepted bodies marshal; rejected bodies are 400 problems |

Crashing inputs are kept under `testdata/fuzz` and run on every `go test`.

## Reporting

See `SECURITY.md` at the repository root.
