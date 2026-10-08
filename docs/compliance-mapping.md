# Compliance mapping: DPDP Act 2023 and DPDP Rules 2025

**Audience:** compliance owners, legal counsel and auditors of a fiduciary that runs this product.  
**Scope:** which provisions of the Digital Personal Data Protection Act 2023 ("Act") and the DPDP Rules 2025 ("Rules") the product supports, how, and which it does not cover. It is not legal advice.

This product supports a fiduciary's compliance work. It is not a certification and does not make a fiduciary compliant. Compliance depends on how you configure and run it, what your notices say and what the rest of your organisation does. Check the current text of the Act and Rules with your counsel, and treat clause references here as pointers. The product makes no claim about RBI, PCI DSS, SOC 2, ISO 27001 or any other framework.

Requirement IDs (CAP, MAN and so on) are defined in [requirements.md](requirements.md). Tests are in [traceability.md](traceability.md).

## Notice

| Provision | What it asks | What the product does | Your part |
| --- | --- | --- | --- |
| Act s.5(1), Rules R.3 | A notice with the itemised personal data, the purpose of each, how to withdraw and use rights, and how to complain to the Board | The config validator refuses a notice that lacks the required parts. The server renders the notice per language, hashes it and serves it (DEF-5, DEF-7, CAP-1). | Write accurate notice text and mark the contact points |
| Act s.5(3), s.6(3) | Notice available in English or any Eighth Schedule language | Notices in English and the 22 Eighth Schedule languages, each with its own hash | Provide the translations |
| Act s.5(2) | A notice for consent obtained before the Act | `notice_pending` on imported consents; `POST /v1/principals/{id}/notice-sent` records that it was sent | Send the notice |
| Act s.6(10) | The fiduciary must be able to prove the notice given | A capture carries the hash of the notice the person saw; the event binds to the exact text (CAP-1, STO-7) | Show the notice before the choice |

## Consent

| Provision | What it asks | What the product does | Your part |
| --- | --- | --- | --- |
| Act s.6(1) | Free, specific, informed, unconditional, unambiguous, clear affirmative action | Accept and decline per purpose; no pre-selection by default (the server refuses `preselected: true` under the default policy); mandatory purposes shown apart (CAP-2, CAP-3) | Build screens that do not hide decline or pre-tick. The checklists in [docs/checklists](checklists/web.md) help. |
| Act s.6(1) | Consent limited to what is necessary | Consent is per purpose with named data items (DEF-1) | Define purposes narrowly |
| Act s.6(10) | Proof of consent | Append-only events with a hash chain and signed artefacts and exports; verifiable offline ([evidence.md](guides/evidence.md)) | Keep exports outside the database ([security.md](security.md) R1) |
| Act s.4(1)(b), s.7 | Legitimate uses without consent | A purpose with basis `legitimate_use` checks as valid with the clause recorded (DEF-1) | Decide when a legitimate use applies |
| Act s.6(7), Rules R.4 | Consent managers | Not supported. The product is the fiduciary's own store. | Not applicable |

## Withdrawal

| Provision | What it asks | What the product does | Your part |
| --- | --- | --- | --- |
| Act s.6(4) | Withdrawal as easy as giving consent | Withdrawal is the same capture call with `choice: decline`, so the call takes no more steps than giving (WDR-1, WDR-2). The web components show a manage screen with a withdraw button. | Place a visible manage link in every channel |
| Act s.6(6) | Stop processing within a reasonable time, and have processors stop | A withdrawal is checked as `withdrawn` at once by every instance. It appears on the feed with `ack_required`; the console shows unacknowledged stops, and an alert fires after an hour (WDR-3 to WDR-6). | Downstream systems must read the feed and stop, then acknowledge |
| Act s.6(6) | Consequences of withdrawal are the person's | A purpose can continue after withdrawal where the law requires; the reason is shown to the person (DEF-3) | Use `continues_after_withdrawal` only where a law requires it |

## Children

| Provision | What it asks | What the product does | Your part |
| --- | --- | --- | --- |
| Act s.9(1), Rules R.10, R.11 | Verifiable consent of a parent or lawful guardian | A capture for a child or ward needs a guardian actor and records the guardian id and your verification reference. A child cannot consent as the principal (CAP-4, WDR-4). | Verify the guardian and the age. The product does not. |
| Act s.9(3) | No tracking, behavioural monitoring or targeted advertising directed at children | Purposes in those categories default to `child_barred`, and accepting one for a child is refused (DEF-4, USE-3) | Set the `category` on purposes correctly |

## Records and accountability

| Provision | What the product does | Your part |
| --- | --- | --- |
| Act s.8(1) | Every check is logged before the answer is returned and anchored daily. Only systems mapped to a purpose can check it. | Map systems to purposes truthfully |
| Act s.8(5), Rules R.6 | The product gives you integrity controls (append-only role, signing), logs without personal data and an insert-only evidence design ([security.md](security.md)). Encryption at rest, access control and network controls are yours. | Follow the [production checklist](guides/operate.md#production-checklist) |
| Act s.8(9), Rules R.9 | Contact point for questions: held in the config and shown in the notice | Name a person |
| Act s.13 | Grievance redressal: the notice carries the means to complain | Run the grievance process |
| Evidence for a regulator | A signed export per person with events, notice texts and the artefact, verifiable without the server | Export on request |

## Gaps

The product does not cover these. Plan other tools or processes for them.

- **Erasure and retention.** There is no workflow to erase a person's data or to apply retention periods (Act s.8(7), Rules R.8). Events are append-only by design. [ADR 0011](adr/0011-opaque-principal-ids.md) keeps personal details out of the evidence so that erasing the link in your systems leaves the evidence verifiable. That reduces the problem. It does not remove the obligation, and ids remain personal data while you can link them.
- **Breach notification.** No breach detection, workflow or notification to the Board or to people (Act s.8(6), Rules R.7).
- **Grievance handling.** The notice names the channel. There is no case management.
- **Identity and age verification.** The product records the fiduciary's reference. It verifies nobody (CAP-4).
- **Rights beyond consent.** Access, correction and nomination requests (Act s.11 to s.14) are not handled.
- **Consent manager registration.** Not supported.
- **Cross-border and significant data fiduciary duties** (Act s.10, s.16): out of scope.
- **Delivery of acknowledgements.** The product writes message events; your own sender delivers them ([ADR 0007](adr/0007-messages-on-feed.md)).
- **Encryption of stored identifiers at application level.** None; protect the database volume and backups.
