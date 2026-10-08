# Channel: WhatsApp

Checklist: docs/checklists/whatsapp.md. Your bot is the fiduciary's code; it calls the capture API through your backend. Use `channel: whatsapp`, `method: api`.

## Flow

1. Person opens the chat. That is not consent (s.6(1)). Send the language choice first: "1 English, 2 Hindi, ..." and wait.
2. Send the notice link in the person's language (the full text must be readable at the link, R.3(1)). Send the notice id, version and hash to your backend and keep them.
3. Ask one purpose per message, with its data items named, as reply buttons. Order and wording are the same for both:

   > Loan offers by SMS. We use your mobile number and credit bureau score to send pre-approved offers. Optional.
   > 1 Accept   2 Decline

   Mandatory purposes are asked first, apart from optional ones. Never put several purposes in one yes or no (s.6(1)).
4. Map the numbered reply to the purpose just asked. Any other text, an emoji, a read receipt or no reply means no choice: ask again once, then stop. Never default to yes.
5. After the last purpose, call the capture API once with all choices, then send a confirmation: what was recorded, "Reply 9 at any time to withdraw", the rights link and the Board complaint link (R.3(1)(b)).
6. Withdrawal: reply `9` lists the person's active purposes numbered; the number picked sends a `decline` capture for that purpose. Two messages at most, never longer than consenting took (s.6(4)).

## Refusals

| Code | Message |
| --- | --- |
| guardian_required | A parent or guardian must reply for this account. |
| child_barred | This purpose cannot be used with a child's data. |
| notice_not_current | The notice changed. Here is the new link; please answer again. |
| reask_too_soon | You said no recently. We will ask again after {date}. |
| preselection_not_allowed | Never send a pre-filled answer. |

## Record in custom

`custom` carries the WhatsApp message IDs of the notice, the question and the reply, and the platform event time (s.6(10)). Do not ask for documents or identifiers in chat.

## Capture JSON

```json
{
  "principal": "CUST-0042871",
  "actor": { "type": "principal" },
  "channel": "whatsapp",
  "method": "api",
  "notice": { "id": "onboarding", "version": 5, "language": "hi", "hash": "sha256:9f2c4a1b0e7d6c5b4a3928170f6e5d4c3b2a19087f6e5d4c3b2a19087f6e41a0" },
  "choices": [
    { "purpose": "loan-offers-sms", "choice": "accept", "preselected": false },
    { "purpose": "partner-cross-sell", "choice": "decline", "preselected": false }
  ],
  "custom": { "wa_notice_msg": "wamid.HBg1", "wa_question_msgs": ["wamid.HBg2", "wamid.HBg3"], "wa_reply_msgs": ["wamid.HBg4", "wamid.HBg5"] }
}
```
