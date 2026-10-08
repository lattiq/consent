# Channel: IVR

Checklist: docs/checklists/ivr.md. Use `channel: ivr`, `method: read_aloud` (the notice is spoken). Prompts are recorded per language from the notice text, at a pace a person can follow (R.3(1)).

## Prompt script

1. Language: "For English press 1. Hindi press 2. ..." Timeout repeats once, then ends the call with no capture.
2. Recording notice where the call is recorded (practice).
3. Notice: spoken summary of the notice, then "Press 8 to hear the full notice, or to get the link by SMS press 7." Repeat is key 0 and a human is key 9, at every step.
4. For each purpose, mandatory ones first and announced as needed for the service:
   "Loan offers by SMS. We use your mobile number and credit bureau score to send pre-approved offers. Press 1 to accept, press 2 to decline."
   Yes and no are one press each and are announced together, in that order for every purpose. Never bundle purposes in one press (s.6(1)).
5. Close: "To withdraw any choice, call this number and press 5. For your rights and to complain to the Data Protection Board, press 6 or see the SMS we are sending." Send the confirmation SMS with the same information.

## Rules

- Hanging up, a timeout or silence is no choice. Re-prompt once, then record nothing for that purpose and end. Never default to yes.
- Withdrawal: key 5 reads the person's active purposes, one per press; the chosen one is sent as a `decline`. It must not take more presses than consenting did (s.6(4)).
- Child or ward: do not take consent on the IVR. Route to a human for the guardian check (s.9(1); R.10, R.11).
- Do not ask for sensitive details by keypad without a stated purpose.

## Refusals (spoken)

| Code | Say |
| --- | --- |
| guardian_required | A parent or guardian must give consent. Connecting you to an agent. |
| child_barred | This purpose cannot be used with a child's data. |
| notice_not_current | The notice changed. We are sending the new one by SMS. |
| reask_too_soon | You said no recently. We will ask again later. |

## Record in custom

Call ID, prompt set ID, the key pressed per purpose, timeouts and re-prompts (recorded as no choice), and the recording reference where used (s.6(10)).

## Capture JSON (keys 1 then 2)

```json
{
  "principal": "CUST-0042871",
  "actor": { "type": "principal" },
  "channel": "ivr",
  "method": "read_aloud",
  "notice": { "id": "onboarding", "version": 5, "language": "hi", "hash": "sha256:9f2c4a1b0e7d6c5b4a3928170f6e5d4c3b2a19087f6e5d4c3b2a19087f6e41a0" },
  "choices": [
    { "purpose": "loan-offers-sms", "choice": "accept", "preselected": false },
    { "purpose": "partner-cross-sell", "choice": "decline", "preselected": false }
  ],
  "custom": { "call_id": "c-20931", "prompt_set": "onboarding-v5-hi", "keys": ["1", "2"], "reprompts": 0 }
}
```
