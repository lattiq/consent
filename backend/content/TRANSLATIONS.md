# Translations

Every notice and message exists in English plus the 22 Eighth Schedule languages (DPDP Act s.5(3), s.6(3)). English is the master. All other languages are machine-drafted by an AI model and have not been reviewed by a native speaker or a lawyer. Do not ship any of them to data principals before native review.

## Status by language

| Code | Language | Script | Direction | Status | Confidence |
| --- | --- | --- | --- | --- | --- |
| `en` | English | Latin | LTR | Master text, legal review pending | n/a |
| `as` | Assamese | Bengali-Assamese | LTR | machine-drafted, needs native review | Medium |
| `bn` | Bengali | Bengali | LTR | machine-drafted, needs native review | High |
| `brx` | Bodo | Devanagari | LTR | machine-drafted, needs native review | Very low |
| `doi` | Dogri | Devanagari | LTR | machine-drafted, needs native review | Low |
| `gu` | Gujarati | Gujarati | LTR | machine-drafted, needs native review | High |
| `hi` | Hindi | Devanagari | LTR | machine-drafted, needs native review | High |
| `kn` | Kannada | Kannada | LTR | machine-drafted, needs native review | High |
| `ks` | Kashmiri | Perso-Arabic | RTL | machine-drafted, needs native review | Low |
| `kok` | Konkani | Devanagari | LTR | machine-drafted, needs native review | Medium |
| `mai` | Maithili | Devanagari | LTR | machine-drafted, needs native review | Medium |
| `ml` | Malayalam | Malayalam | LTR | machine-drafted, needs native review | High |
| `mni` | Manipuri (Meiteilon) | Bengali script (see below) | LTR | machine-drafted, needs native review | Very low |
| `mr` | Marathi | Devanagari | LTR | machine-drafted, needs native review | High |
| `ne` | Nepali | Devanagari | LTR | machine-drafted, needs native review | High |
| `or` | Odia | Odia | LTR | machine-drafted, needs native review | Medium |
| `pa` | Punjabi | Gurmukhi | LTR | machine-drafted, needs native review | High |
| `sa` | Sanskrit | Devanagari | LTR | machine-drafted, needs native review | Medium |
| `sat` | Santali | Ol Chiki | LTR | machine-drafted, needs native review | Very low |
| `sd` | Sindhi | Perso-Arabic | RTL | machine-drafted, needs native review | Medium |
| `ta` | Tamil | Tamil | LTR | machine-drafted, needs native review | High |
| `te` | Telugu | Telugu | LTR | machine-drafted, needs native review | High |
| `ur` | Urdu | Perso-Arabic | RTL | machine-drafted, needs native review | High |

"High" means fluent, idiomatic output is likely; it still needs review. "Very low" means the draft may be partly unintelligible and should be rewritten by a native speaker rather than edited.

## Low-confidence languages

- **Bodo (`brx`), Santali (`sat`), Manipuri (`mni`):** Very low. Little reference text exists for legal vocabulary in these languages, and the draft leans on loanwords and guessed grammar. Treat as a placeholder for a translator's first pass.
- **Dogri (`doi`), Kashmiri (`ks`):** Low. Understandable in outline, but spelling conventions and verb forms are likely off.
- **Konkani, Maithili, Sanskrit, Odia, Assamese, Sindhi:** Medium. Sanskrit is formal and may read as stilted; for a consent notice, a simpler register may serve readers better.
- **Konkani** is written in Devanagari here, as in Goa's official use. Roman and Kannada scripts are also in use.

## Script choices

- **Santali:** Ol Chiki, the script recognised in the Constitution. Many handsets and fonts still render it poorly; test before use. Devanagari, Bengali and Odia are used locally and may reach more readers on older devices.
- **Manipuri:** Bengali script, not Meetei Mayek. Meetei Mayek is the script Manipur has moved to officially, but Meetei Mayek font support on handsets and SMS is still patchy and a draft in it could not be produced reliably. Replace with Meetei Mayek when a native translator is engaged and rendering is confirmed.
- **Kashmiri, Sindhi, Urdu:** Perso-Arabic, right to left. Notices are wrapped in `<div dir="rtl" lang="..">`. Placeholders stay in Latin and sit inside RTL text; check the rendered order in your template engine. Sindhi is also written in Devanagari in India; that variant is not provided.
- **Bodo, Dogri, Konkani, Maithili, Nepali, Sanskrit:** Devanagari.
- **Assamese:** Bengali-Assamese script (uses the extra letters ৰ and ৱ).

## Placeholders

Placeholders are identical in every language and are checked by `check.py`. Do not translate or reorder their spelling. Word order around them may differ.

| Placeholder | Used in | Notes |
| --- | --- | --- |
| `{{fiduciary_name}}` | all | Name of the data fiduciary. Inflected languages may need a case ending after it; keep names short. |
| `{{#purposes}} ... {{/purposes}}` | notices | Section repeated once per purpose. |
| `{{purpose_name}}`, `{{purpose_description}}`, `{{data_items}}`, `{{validity}}` | notices, messages | `data_items` is the itemised list of personal data for that purpose (Rules R.3). |
| `{{mandatory}}` | notices | The system supplies a localised short label (for example "Yes" or "No, optional"), not a boolean. The labels live in `labels.yaml`. |
| `{{withdraw_link}}`, `{{rights_link}}`, `{{board_link}}`, `{{link}}` | notices, messages | Full URLs. Not shortened by this system. |
| `{{contact_name}}`, `{{contact_email}}` | notices | Data protection officer or contact point (s.8(9), R.9). |
| `{{notice_version}}` | notices | Notice version bound to the consent record. |
| `{{child_name}}` | child notice | Child or ward's name. Filled by the screen at display time; never stored. |
| `{{verification_method}}` | child notice | How the guardian is verified (R.10, R.11). Filled at publish time from the notice config, so it is part of the hashed text. |
| `{{original_consent_date}}` | legacy notice | Date of the pre-Act consent (s.5(2)). Filled by the screen at display time from the import record. |
| `{{expiry_date}}` | messages | Formatted by the sender in the person's language. |

## SMS length

`check.py` replaces placeholders with worst-case sample lengths (fiduciary 20, purpose 20, link 24, date 11) and enforces a budget per script.

| Script | Budget | Why |
| --- | --- | --- |
| Latin | 160 characters | One GSM-7 segment. English messages are under this. |
| All others | 201 characters | UCS-2 encoding: 70 characters for one segment, 67 each when joined; budget is 3 segments. |

Most non-Latin messages are 2 to 3 segments, so they cost 2 to 3 times an English SMS. India's telecom rules generally require pre-registered message templates (DLT); register each language version separately. This was not verified against current TRAI rules.

## Legal points to confirm with counsel

- **Board complaint wording:** The notices say a person can complain to the Data Protection Board after the fiduciary fails to resolve a complaint, following s.13 (use the fiduciary's grievance route first). Confirm the exact preconditions and the Board's published contact once the Board is operational.
- **Rights list:** The notice names access, correction, updating, erasure, nomination and grievance (s.11 to s.14). Confirm the set required to be stated by R.3 matches.
- **Withdrawal consequence line (s.6(5)):** "You may lose a service that depends on it" is a plain-language paraphrase. Confirm it is acceptable beside the "as easy as giving it" claim (s.6(4)).
- **Message withdrawal wording:** The "unless law requires" line reflects s.6(6) and DEF-3 continuing purposes; a purpose that continues by law should use its own message with the reason (WDR-3).
- **Child notice:** Covers parent or lawful guardian of a child or a person with disability (s.9, R.10, R.11) with one text, using "child or ward". Confirm if separate wording is needed for persons with disability. It states that tracking, behavioural monitoring and targeted advertising are not done (s.9(3)); remove or adapt only if an exemption applies (R.12).
- **Legacy notice:** Follows s.5(2): it informs the person and says earlier consent stays valid until withdrawn. It does not claim consent for new purposes.
- **Mandatory purposes:** The notice lists mandatory and optional purposes in one block with a label. Confirm that no purpose labelled "needed for the service" goes beyond what the service needs (s.6(1)).

## Validation

```
python3 -I backend/content/check.py   # from the repository root
```

Checks that every language has every file, placeholders match English exactly, SMS fit their budgets, RTL wrapping is correct and no em dashes appear. Exits non-zero on failure.
