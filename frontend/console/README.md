# Consent console

The compliance owner's console for the Consent Lifecycle Manager. Plain ES modules, CSS custom properties,
light and dark themes, no build step, no dependencies. It reads the `/v1` API in `api/openapi.yaml`.

| Screen | Route | Calls |
|---|---|---|
| Overview | `#/overview` | `GET /stats` (shows `as_of`) |
| Systems | `#/systems` | `GET /systems` (red when a stop is overdue, WDR-6) |
| Consents | `#/consents` | `GET /principals` with purpose, state and flags, cursor paging |
| Person | `#/person/<id>` | artefact, events, checks, evidence download, `POST /evidence/verify` |
| Config | `#/config[/<n>]` | `GET /config/versions`, `GET /config/versions/{n}` (read only) |

## Run

Serve this directory as static files on the same origin as the API, or behind a proxy that forwards `/v1` to the
server. Any static server works, for example `python3 -m http.server` behind your proxy. To change the API prefix,
either edit `<meta name="api-base">` in `index.html` or put a `config.json` next to it:

    {"apiBase": "/v1"}

`config.json` is optional and read once at load. It wins over the meta tag. Only a path starting with `/` or an
`http(s)://` URL is accepted; anything else is ignored.

Every request ends after 30 seconds, and requests still running when you move to another screen are cancelled.

Offline demo with fake data built from the OpenAPI examples, run from `frontend/`:

    node console/demo/server.mjs      # http://127.0.0.1:8788

## Authentication

The API takes a staff OIDC bearer token (roles `compliance_owner`, `auditor` or `administrator` for most screens).

- Paste it: the token field at the top keeps it in `sessionStorage` for the tab, nowhere else. Closing the tab or
  pressing Clear removes it. A JWT whose `exp` has passed is removed on the next request and the bar says so. It is sent only as the `Authorization` header to the API base.
- Proxy: leave the field empty. Requests then carry no `Authorization` header, and a reverse proxy in front
  (oauth2-proxy, an ingress with OIDC) adds it.

A 401 or 403 shows the problem text on the screen. The evidence export is held in memory and handed to the
browser as a Blob download. It contains personal data, so treat the saved file accordingly.

## Content Security Policy

The console needs no inline script or style. Serve it with `Content-Security-Policy: default-src 'self'`
(the demo server sends this, plus `base-uri 'none'` and `frame-ancestors 'none'`). If `apiBase` points to another
origin, add that origin to `connect-src`. The consent server does not serve the console; set the header in the
proxy or static host that does.

## CORS

Same origin needs nothing. If the console is served from another origin, the API server must allow that origin
with `Access-Control-Allow-Headers: Authorization, Content-Type` and the methods `GET, POST`. Prefer a proxy
that puts both under one origin.

## Tests

From `frontend/`:

    node --test console/test

Covers formatters, state and system colouring, cursor pagination, the API client (timeout, cancel, token
expiry, `config.json`), the CSP header and the HTML builders. `console/test/xss.test.mjs` runs every screen in
jsdom against an API that returns hostile strings in every field and checks the parsed DOM.

Lint and type-check from `frontend/`: `npm ci && npm run check` (ESLint with `no-unsanitized`, Prettier,
`tsc --checkJs`). Markup reaches the page only through `setHtml()` and `insertHtml()` in `dom.js`.
