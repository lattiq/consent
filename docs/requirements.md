# Requirements

**Audience:** product and engineering readers checking what v1 must do.  
**Scope:** the requirement IDs cited by the code, tests and traceability table. It is not the PRD.

The requirement IDs that [traceability.md](traceability.md) and the code comments cite. Each ID is a one-line requirement for the product; the IDs group by area: DEF (define), CAP (capture), STO (store), USE (use), MAN (manage), WDR (withdraw).


## Define (DEF)

| ID | Actor | Requirement |
|---|---|---|
| DEF-1 | Compliance owner | A purpose has an ID, a description, the personal data items it uses, a legal basis (consent or legitimate use), and a validity (a duration, or until withdrawn). |
| DEF-2 | Compliance owner | A purpose is mandatory or optional. A mandatory purpose is required for the service; an optional one is not. |
| DEF-3 | Compliance owner | A purpose can be marked as continuing after withdrawal where the law requires it, with the reason shown to the person. |
| DEF-4 | Compliance owner | A purpose can be barred for children. Tracking, behavioural monitoring and targeted advertising are barred by default. |
| DEF-5 | Compliance owner | A notice has text in English and any of the 22 Eighth Schedule languages, and carries the itemised data, the purposes, and the means to withdraw, exercise rights and complain to the Board. |
| DEF-6 | Compliance owner | A purpose is mapped to the downstream systems and processors that use it. Only mapped systems may check or receive changes for that purpose. |
| DEF-7 | Compliance owner | Purposes and notices are versioned. Publishing a change creates a new version; every past version is kept, unchanged, forever. |
| DEF-8 | Compliance owner | Each new version is marked as needing re-consent or not. Re-consent is required when the data, purpose or legal basis changes; wording-only changes do not require it. |
| DEF-9 | Compliance owner | A purpose can be retired. Retired purposes accept no new consent; existing records stay. |

## Capture (CAP)

| ID | Actor | Requirement |
|---|---|---|
| CAP-1 | Data principal | Sees current notice version in chosen language before choosing. |
| CAP-2 | Data principal | Accepts or declines each purpose separately. Pre-selecting optional purposes is a policy setting (default off). Record shows if a choice was pre-selected and if the person changed it. |
| CAP-3 | Data principal | Sees mandatory purposes apart from optional ones. Explicit acceptance of mandatory purposes is a policy setting (default on). |
| CAP-4 | Data principal | Guardian consents for a child or ward. Record marks the child or ward and carries guardian ID and fiduciary's verification reference (method, place, reference ID). Product does not verify. |
| CAP-5 | Operator | Sees person's current consents, presents or reads notice in person's language, records each choice. |
| CAP-6 | Developer | All channels use one API. Channel is a label (app, web, branch, call centre, WhatsApp, SMS, IVR, cookie, or fiduciary-defined). |
| CAP-7 | Developer | Imports prior consents with original date, channel and source, marked imported and flagged until the fiduciary records the s.5(2) notice as sent. |

## Store (STO)

| ID | Actor | Requirement |
|---|---|---|
| STO-1 | Developer | Every consent action is an event: given, declined, changed, renewed, withdrawn, expired, superseded, imported. |
| STO-2 | Developer | Event records: UUID, purpose and version, notice version and language, choice, channel, method (screen, read aloud, API, import), time, actor (person, guardian, operator), submitting system key. |
| STO-3 | Developer | Fiduciary adds own event fields without changing core. |
| STO-4 | Developer | Events are append-only. No API alters or deletes one. Tampering is detectable. |
| STO-5 | Developer | Checks (2.5) and config changes (2.2) are recorded as events too. |
| STO-6 | Operator | Every operator action records operator identity. |
| STO-7 | Compliance owner | Event records a fingerprint of the exact notice text shown. |
| STO-8 | Compliance owner | Exports a person's signed consent history for a dispute. |

## Use (USE)

| ID | Actor | Requirement |
|---|---|---|
| USE-1 | Downstream system | Checks one or more UUIDs against one or more purposes; gets valid or not valid per UUID per purpose. |
| USE-2 | Downstream system | Not-valid carries a reason: never asked, declined, withdrawn, expired, superseded, barred for child, purpose retired, system not mapped. |
| USE-3 | Downstream system | Legitimate-use purposes are always valid. Child-barred purposes are never valid for a child or ward. |
| USE-4 | Downstream system | Checks only mapped purposes (DEF-6). Policy setting (default on). |

## Manage (MAN)

| ID | Actor | Requirement |
|---|---|---|
| MAN-1 | Data principal | Sees all their consents by state, with the notice version agreed and the date. |
| MAN-2 | Data principal | Changes any one purpose without affecting the others. |
| MAN-3 | Data principal | A new version needing re-consent (DEF-8) supersedes existing consents. Person is asked again at next interaction. Superseded consents stay valid for a grace period (policy setting, default 30 days). |
| MAN-4 | Data principal | Duration consents expire at end. Reminder before expiry (default 30 days, per purpose). Person can renew. |
| MAN-5 | Compliance owner | Sees who still needs re-consent under an old version. |
| MAN-6 | Operator | Records a change on the person's behalf. |

## Withdraw (WDR)

| ID | Actor | Requirement |
|---|---|---|
| WDR-1 | Data principal | Withdraws any one purpose without affecting the others. |
| WDR-2 | Data principal | Withdrawing takes no more steps than consenting did, on the same channel. |
| WDR-3 | Data principal | Purposes continuing by law (DEF-3) keep running after withdrawal; person is told why. |
| WDR-4 | Data principal | Guardian withdraws for a child or ward. |
| WDR-5 | Operator | Records a withdrawal on the person's behalf. |
| WDR-6 | Downstream system | Learns of every withdrawal and acknowledges the stop. Compliance owner sees which systems have not. |
