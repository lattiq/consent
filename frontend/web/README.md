# Web screens

Plain files a fiduciary copies: no framework, no build, no dependencies.

| File | Element | Use |
| --- | --- | --- |
| `consent-notice.js` | `<consent-notice>` | Notice, per-purpose accept or decline, capture |
| `consent-banner.js` | `<consent-banner>` | Compact first layer for cookie purposes, `consent.granted(purpose)` |
| `consent-manage.js` | `<consent-manage>` | Current state and withdrawal; `manage.html` is a ready page |

## Embed in four steps

1. Copy the three `.js` files next to your pages.
2. Expose two endpoints on your own backend. The browser never holds a system key (design.md section 13):
   - `GET /consent/notices/onboarding?lang=hi` forwards to `GET /v1/notices/onboarding?lang=hi`.
   - `POST /consent/captures` forwards the JSON body and the `Idempotency-Key` header to `POST /v1/captures`, adding the key. Check that `principal` in the body is the signed-in person.
   - For `manage.html`, also `GET /consent/principals/{principal}` forwarding to `GET /v1/principals/{principal}`.
3. Add the element and the script:

   ```html
   <consent-notice notice-url="/consent/notices/onboarding" capture-url="/consent/captures" principal="CUST-0042871" lang="en" channel="web"></consent-notice>
   <script type="module" src="/consent-notice.js"></script>
   ```
4. Link "Manage consent" from every page footer (s.6(4)) to a page with `<consent-manage>`.

## Attributes

| Attribute | Meaning |
| --- | --- |
| `notice-url` | Your proxy of `GET /v1/notices/{id}`; `lang` is appended |
| `capture-url` | Your proxy of `POST /v1/captures` |
| `principal` | The person's ID (visitor ID for the banner; one is generated if omitted) |
| `lang` | Initial language, default `en` |
| `channel` | Capture channel, default `web` (`cookie` for the banner) |
| `languages` | Comma list for the switcher. Overrides `languages` in the notice response; without either, English and the 22 Eighth Schedule languages |
| `purposes` | Comma list: show and capture only these purposes (required on the banner). Purposes the notice response marks `legal_basis: legitimate_use` are never offered a choice |
| `actor` | JSON actor, default `{"type":"principal"}`; guardian or operator for assisted use |
| `recorded-by` | Staff identifier for staff-assisted captures |
| `child-or-ward` | `true` when a guardian acts |
| `child-name`, `original-consent-date` | Fill the display-time placeholders the notice declares |
| `custom` | JSON object sent as `custom` |
| `strings` | JSON overrides for interface text. Defaults are English only: supply your own translations |
| `state-url`, `notice-url` | `<consent-manage>`: proxy of `GET /v1/principals/{principal}` (`{principal}` is filled in) and of the notice for purpose names |

## Events

`consent-captured` (`detail.request`, `detail.response` with `events` and `artefact`) and `consent-error` (`detail.kind`, `status`, `problem`, `messages`). Both bubble and cross shadow roots.

## Cookie gating

`consent.granted('analytics')` is false until the person has chosen and the server recorded it. `consent.onChange(fn)` reports changes. A `<script type="text/plain" data-consent="analytics">` is activated on grant. Nothing optional loads earlier.

## CSS variables

`--consent-font`, `--consent-fg`, `--consent-bg`, `--consent-muted`, `--consent-border`, `--consent-accent`, `--consent-accent-fg`, `--consent-error`, `--consent-radius`. Dark mode follows `prefers-color-scheme`.

## Behaviour you do not have to build

The notice response drives the screen: `policy` decides pre-selection, `languages` fills the switcher, `legal_basis` decides which purposes take a choice. The `languages` and `purposes` attributes are overrides on top of it. Nothing is pre-selected unless the fetched notice carries `policy.preselect_optional: true`. In `<consent-manage>` a child or ward sees "Ask your parent or guardian to change this" (the `askGuardian` string) instead of Withdraw, and purpose names fall back to the artefact `label` when no `notice-url` is set. Accept and decline share one style. Refusals (`guardian_required`, `child_barred`, `notice_not_current`, `reask_too_soon`, `preselection_not_allowed`, `purpose_retired`) show as plain sentences. Urdu, Kashmiri and Sindhi render right to left. Withdrawal is one tap plus one confirm.

## Demo and tests

Run these from `frontend/`:

```
node web/demo/server.mjs      # http://127.0.0.1:8082 : notice, /demo/banner.html, /manage.html
node --test web/test          # under 10 s, no network
```

The tests include an XSS suite (`web/test/xss.test.mjs`) that mounts every component in jsdom with hostile
strings in every field and checks the parsed DOM. It needs the repository's dev dependencies:

```
npm ci            # once, in frontend/
npm run check     # type-check (tsc --checkJs), ESLint, Prettier
npm test          # web and console tests
```

Markup reaches a shadow root only through `setHtml()` in `consent-notice.js`; ESLint (`no-unsanitized`) rejects any other `innerHTML` use.
The files you copy have no dependencies and no build step.

Demo principals: `CUST-0042871` has consents to withdraw; `CHILD-0001` triggers `guardian_required`.
