# Channel: assisted (branch, field agent, call centre)

An operator speaks with the person and records each answer. Checklist: docs/checklists/assisted.md.

## Before you start

1. Ask the person's language. Open the notice in that language on your screen (`GET /v1/notices/{id}?lang=`) or hand over the printed copy (s.5(3), s.6(3)).
2. Look up their current state (`GET /v1/principals/{id}`) so you do not ask what is already answered.
3. If the person is a child or ward, stop and follow the guardian steps at the end.

## Read aloud, in plain words, at a pace the person can follow

- "I am going to tell you how {fiduciary} uses your personal data. You decide each item separately."
- For each purpose, one at a time: its name, what data it uses, what it is for, and whether it is needed for the service.
- Ask: "Do you accept this, yes or no?" Wait for the answer. Yes and no are equal answers.
- Never say "I need all of these to proceed" for an optional purpose. Never repeat or press for a yes (s.6(1)).
- Close: "You can withdraw any of these at any time, here, by phone, or at {withdraw link}. You can use your rights at {rights link} and complain to the Data Protection Board at {board link}. Questions about your data: {contact}. My ID is {operator id} if you want it."

## What to type

| Field | Value |
| --- | --- |
| actor | `operator` with your ID. If the person told you the answer for themselves, still `operator`: you recorded it |
| method | `read_aloud` when you read the notice out; `screen` when the person read it on your screen |
| channel | `branch`, `call_centre`, or your own label |
| recorded_by | the staff identifier from your branch app login; the server defaults it to the actor id |
| custom | branch or team code, and the call recording or signed form reference where used |

Tick nothing without hearing the answer. Silence, a nod, or a signature on an unrelated form is not an answer (s.6(1)). Record a withdrawal the same way, immediately, and never delay it (s.6(4)).

## Guardian steps (s.9(1); R.10, R.11)

Take consent only from the guardian. Set `child_or_ward` true, set actor `guardian` with the guardian's ID, and record the verification you did (method, place, reference). The product does not verify.

## After

Give the person the notice reference and their choices on paper or by SMS. If a refusal comes back, tell the person in plain words: `reask_too_soon` means they said no recently and the question comes back after `reask_after`.

## Capture JSON

```json
{
  "principal": "CUST-0042871",
  "child_or_ward": false,
  "actor": { "type": "operator", "id": "OP-117" },
  "recorded_by": { "subject": "OP-117" },
  "channel": "branch",
  "method": "read_aloud",
  "notice": { "id": "onboarding", "version": 5, "language": "hi", "hash": "sha256:9f2c4a1b0e7d6c5b4a3928170f6e5d4c3b2a19087f6e5d4c3b2a19087f6e41a0" },
  "choices": [
    { "purpose": "loan-offers-sms", "choice": "accept", "preselected": false },
    { "purpose": "partner-cross-sell", "choice": "decline", "preselected": false }
  ],
  "custom": { "branch_code": "PUN-04", "form_ref": "F-20931" }
}
```
