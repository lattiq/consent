# internal/api

The HTTP layer for `api/openapi.yaml`. Handlers decode, authorise, call the engine and encode; the
rules live in `internal/engine`.

## Request path

1. `observe` takes a valid inbound `X-Request-Id` or makes one, starts the server span named
   `{method} {http.route}` (the route template, never the URL), sets the response headers
   (`X-Request-Id`, `X-Content-Type-Options`, `Cache-Control: no-store`), turns a panic into a 500
   problem, records `http.server.request.duration` and writes one access log line (system or
   subject, route, status, duration; never a principal id).
2. `guard` applies the optional per-address rate limit, asks `auth.Authorize` for the caller, bounds the body (1 MiB; 16 MiB for publish and
   verify) and the work (30 s), and renders any error the handler returns.
3. The handler runs. Writes that take `Idempotency-Key` go through `Server.idempotent`.

## Errors

Every failure is `application/problem+json` with `type` `urn:lattiq:consent:problem:<slug>`.
`Server.fail` is the one place errors are mapped:

| Source | Status |
| --- | --- |
| `engine.ErrBadRequest` | 400, slug is the engine code |
| `engine.ErrInvalid` | 422, slug is the engine code |
| `engine.ErrRefused` | 409 `capture_refused`, one `errors[]` entry per refusal |
| `store.ErrNotFound`, `ErrConflict`, `ErrInProgress` | 404, 409 `version_conflict`, 409 `in_progress` |
| unreachable database, timeouts | 503 `storage_unavailable` |
| anything else | 500 `internal`, logged |

## Tests

`TestContract` sends a request for every operation to a server on embedded Postgres and validates
each response against the schema the spec declares for its status. The other tests use `memstore`.
