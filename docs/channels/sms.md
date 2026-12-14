# Channel: SMS

Checklist: docs/checklists/sms.md. SMS cannot hold the notice, so it sits behind a full link. Use `channel: sms`, `method: api`. One keyword per purpose.

## Messages (keep within the length budget of backend/content/check.py for the language)

Ask, one message per purpose, in the person's language:

> Acme Lending: offers by SMS using your mobile number and credit bureau score. Notice: https://acme.example/n/onboarding/hi
> Reply YES1 to accept or NO1 to decline.

The second purpose uses YES2 and NO2, and so on. Accept and decline are always offered together and are equally easy. Use the full link, never a shortened or masked one. The link target must not pre-tick anything (s.6(1)).

Confirm after every change:

> Acme Lending: Offers by SMS: accepted. To withdraw reply STOP1. Rights and complaints: https://acme.example/rights

## Rules

- A keyword counts only as a reply to the message that asked for it. Match the keyword to the pending question for that principal; a reply to an unrelated message is no choice.
- No reply is no choice and never consent. Do not send promotional SMS under a purpose that is declined or withdrawn (s.6(1), s.6(6)).
- `STOP1` withdraws purpose 1 only. `STOP` alone withdraws nothing and gets: "Reply STOP1, STOP2 ... to choose, or STOPALL to withdraw everything." Say exactly what each keyword ends (practice).
- `STOPALL` sends one `decline` per active purpose in one capture.
- Run the capture after the person's reply, using the notice id, version and hash you recorded when you sent the link.

## Refusals (reply by SMS)

| Code | Message |
| --- | --- |
| guardian_required | A parent or guardian must reply for this account. |
| child_barred | This purpose cannot be used with a child's data. |
| notice_not_current | The notice changed. See the new link, then reply again. |
| reask_too_soon | You said no recently. We will ask again after {date}. |

## Record in custom

Message ID and delivery status of the request, sender ID, registered template ID, the keyword received and the time of the reply (s.6(10)).

## Capture JSON (reply YES1 and NO2)

```json
{
  "principal": "CUST-0042871",
  "actor": { "type": "principal" },
  "channel": "sms",
  "method": "api",
  "notice": { "id": "onboarding", "version": 5, "language": "hi", "hash": "sha256:9f2c4a1b0e7d6c5b4a3928170f6e5d4c3b2a19087f6e5d4c3b2a19087f6e41a0" },
  "choices": [
    { "purpose": "loan-offers-sms", "choice": "accept", "preselected": false },
    { "purpose": "partner-cross-sell", "choice": "decline", "preselected": false }
  ],
  "custom": { "sms_msg_id": "m-88213", "sender_id": "ACMELN", "template_id": "1107160", "keywords": ["YES1", "NO2"] }
}
```
