# Channel: mobile app

Pattern for Android and iOS. Checklist: docs/checklists/app.md. Clause references are as in that file.

## Flow

1. First run, or first use of a feature that needs data: fetch the notice from your backend (it proxies `GET /v1/notices/{id}?lang=`). Do not collect personal data before this screen (s.5(1)).
2. Show the notice text as is, then one accept and one decline control per purpose. Same size, weight and position (practice). No control starts selected (s.6(1)).
3. Mandatory purposes sit in their own group (BRD 4.1.1). Declining an optional purpose never blocks the app (s.6(1)).
4. Language picker lists English and the Eighth Schedule languages; refetch the notice on change (s.5(3), s.6(3)).
5. On save, your app sends the body below to your backend; the backend adds the system key and calls `POST /v1/captures`. The app never holds a system key.
6. Show the returned artefact state as the confirmation. Do not show a success screen on any error.
7. Ask for the OS permission only after the in-app choice, with the reason. An OS grant is never consent for a purpose (s.6(1)).
8. Settings has a "Manage consent" row that opens the same screen with current state from `GET /v1/principals/{id}`. Withdraw is one tap plus one confirm, never more than giving consent took (s.6(4)).

## Refusals to render (HTTP 409 capture_refused)

| Code | Say |
| --- | --- |
| guardian_required | A parent or guardian must give consent for this account. |
| child_barred | This purpose cannot be used with a child's data. |
| notice_not_current | The notice was updated. Read it again and choose again. |
| reask_too_soon | You said no recently. We will ask again after the date given in `reask_after`. |
| preselection_not_allowed | Choose yourself; nothing may be filled in for you. |

Do not re-ask on every launch after a decline (practice).

## WebView fallback

If the native screen is not ready, open a WebView on a page that embeds `<consent-notice>` from frontend/web/. Pass `principal` and `channel="app"` as attributes and keep the proxy on your own origin. Listen for `consent-captured` through a JS bridge, then close the WebView. Do not let the page load third-party scripts.

## Record

Channel `app`. Put app version and platform in `custom`. Timestamps are set by the server in UTC.

## Capture JSON

```json
{
  "principal": "CUST-0042871",
  "actor": { "type": "principal" },
  "channel": "app",
  "method": "screen",
  "notice": { "id": "onboarding", "version": 5, "language": "hi", "hash": "sha256:9f2c4a1b0e7d6c5b4a3928170f6e5d4c3b2a19087f6e5d4c3b2a19087f6e41a0" },
  "choices": [
    { "purpose": "loan-offers-sms", "choice": "accept", "preselected": false },
    { "purpose": "partner-cross-sell", "choice": "decline", "preselected": false }
  ],
  "custom": { "app_version": "4.12.0", "platform": "android" }
}
```
