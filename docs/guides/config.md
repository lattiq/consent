# Config

**Audience:** the person who writes the fiduciary config.  
**Scope:** the config file, notice files, validation and publishing.

The config is one YAML or JSON file you own, plus a notice text file per notice and language. It says who you are, which data you use, which systems you run, which purposes you ask for and what you tell people. `backend/examples/lending/` is a complete one. The JSON Schema is `backend/schema/config.schema.json`.

## Write it

Top-level sections, in the order the example uses:

| Section | What it holds |
|---|---|
| `fiduciary` | id, name, rights link, contact |
| `policy` | `defaults: dpdpa` and the settings you may loosen: `preselect_optional`, `explicit_accept_mandatory`, `old_notice_capture`, `mapped_systems_only`, `reask_after_decline_days`, `superseded_grace_days`, `expiry_reminder_days`, and `principal_id_pattern`, an RE2 expression every principal id must match in full (unset accepts any id of `[A-Za-z0-9._:@-]{1,128}`; see [ADR 0011](../adr/0011-opaque-principal-ids.md)) |
| `messages` | the system that sends notifications |
| `data_items` | the data you collect, with a label per language |
| `systems` | every downstream system, by id |
| `purposes` | what you use data for (see [concepts](concepts.md)) |
| `notices` | the text people read, per language, and the purposes it covers |

Each notice file is a template. It follows the repository-wide convention: `{{name}}` variables and one `{{#purposes}} ... {{/purposes}}` block repeated per purpose. Copy a shipped template from `backend/content/notices/` and edit it. Placeholders are filled when you publish, so the stored text is exactly what people see.

## Validate offline

```
./consent config validate backend/examples/lending/config.yaml
```

```
backend/examples/lending/config.yaml is valid: 4 purposes, 1 notices
```

This checks the schema, the references (every system, data item and purpose exists), the notice templates in every language and the notice rules from the DPDPA defaults. It needs no server.

Only the English notice and message text is human-written. The other 22 languages are machine drafts that need native review before use; see [backend/content/TRANSLATIONS.md](../../backend/content/TRANSLATIONS.md).

## Publish

```
./consent config publish backend/examples/lending/config.yaml --server http://localhost:8080 --token "$STAFF_TOKEN"
```

```
published version 2 (sha256:a65bfe12...)
```

The token needs the role `compliance_owner` or `administrator`. The command renders every notice in every language, then asks the server to store the result as the next version. The server checks it again and compares it with the version in force. A first config can also be loaded at start with `serve --config`, which publishes it only if no version exists yet.

Versions are immutable and kept for ever. Every event records the config version in force when it was written. All running instances pick up a new version within a few seconds; they also poll every 30 seconds in case a notification is missed.

## Versions and re-consent

You write the `version` of each purpose and each notice yourself, and the validator holds you to it. Compared with the version in force:

- A purpose whose data items, basis, clause, mandatory flag, validity, `child_barred` or `continues_after_withdrawal` changed needs a higher version. An unchanged purpose keeps its version.
- If the data items, legal basis or clause changed, you must also set `needs_reconsent: true`.
- A notice whose text, purposes, purpose versions or links changed needs a higher version.
- A retired purpose stays retired and keeps its last version.

An example from a real run: adding `pan` to the data items of `loan-offers-sms` without a version bump.

```
consent: cfg2/config.yaml: 1 problem(s)
  /purposes/2/version: data_items changed since version 3; version must increase and needs_reconsent must be true
```

After bumping the purpose to version 4 the next error was on the notice, because it lists that purpose:

```
  /notices/0/version: purpose versions changed since version 5; version must increase
```

After bumping the notice to 6 it published as version 3.

What happens to people when a purpose needs re-consent:

1. Existing consents to the old purpose version become `superseded` at once. They stay valid until `superseded_grace_days` after the publish time, so services do not stop overnight.
2. When the grace ends, a background job writes a `superseded` event for each of them. It reaches the feed with `ack_required`: that is the signal to stop processing.
3. A capture that quotes the old notice is refused with `notice_not_current`. The person is shown the new notice and chooses again. A new consent restores `active`.
4. After the grace ends, checks return `superseded` and not valid.

The compliance console Overview shows the counts by state, including how many people need re-consent and how many are about to expire.

## Retiring a purpose

Set `status: retired`. Checks for it return `purpose_retired` and nobody can be asked again. Existing events and evidence are kept.
