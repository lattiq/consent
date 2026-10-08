# Evidence

**Audience:** compliance staff, auditors and engineers who verify evidence.  
**Scope:** exporting, verifying and reading evidence and artefacts.

Evidence answers one question for one person: what did they choose, when, on what words, and has the record been altered since? It is one JSON document, signed by the server, that anyone can verify without the server or the database.

## Export

Staff with the role `compliance_owner`, `auditor` or `administrator` export a person's evidence:

```
./consent evidence export CUST-1001 --server http://localhost:8080 --token "$STAFF_TOKEN" --checks -o evidence.json
```

`--checks` adds the log of every check made about that person. The console Person screen has the same button. The document holds the person's events in order, every config version and notice text they refer to, the current artefact, and a detached signature over all of it. It contains personal data: store it like any other record of that kind.

## Verify offline

Fetch the public keys once and keep them. The file is public:

```
curl -s localhost:8080/v1/jwks > jwks.json
./consent evidence verify evidence.json --jwks jwks.json
```

```
ev2.json verified: 10 events, chain head sha256:6f780a357a7b19f4fc2c8fd048b0db1391bfe87b0a521694192caa6c63a7fcc9
```

The command needs no network and no database. It exits 1 and prints one line per failed check. Changing one event's purpose in a copy of the export:

```
FAIL signature: sign: signature invalid: kid "4b406ec53214e915"
FAIL chain_links: prev does not match the hash of event 2
consent: tamper.json failed verification (2 problem(s))
```

Adding a space to a notice text:

```
FAIL signature: sign: signature invalid: kid "4b406ec53214e915"
FAIL notice_hashes: notice onboarding version 5 (en) does not hash to sha256:d55694c4...
```

The SDKs verify too (`verify` in Python and TypeScript, `Verify` in Go, `Verifier.verify` in Java), so an auditor can check evidence from their own code. The SDKs run six checks. `POST /v1/evidence/verify` runs the same six plus `artefact_derivation`, seven in all, and returns `{"ok":true,"checks":[...],"failures":[]}`.

## What the checks prove

| Check | What it proves | What it does not |
|---|---|---|
| `signature` | The document was signed by a key in the JWKS, which was valid at the export time. | That the key's holder told the truth. |
| `event_hashes` | Each event's number matches its position, belongs to this person, and hashes to its recorded hash. | |
| `chain_links` | Each event names the hash of the one before it: none removed from the middle, none inserted. | |
| `chain_head` | The chain length and head match the document's claim, so nothing was cut off the end of this export. | That the person has no later events. |
| `artefact_signature` | The artefact was signed by a valid key. | |
| `notice_hashes` | Each notice text in the document hashes to the hash each event quotes, so the words the person saw are the words stored. | That the person read them. |
| `artefact_derivation` | The artefact equals the state replayed from the events and the config versions in the file. Run by the server and the CLI, not by the SDKs. | |

## Limits

Say these out loud to an auditor.

- A signed export proves the record is internally consistent and was signed by your key. It cannot prove the signing key was never misused.
- Someone with write access to the database can rewrite a person's chain consistently, including the stored head. The next export would then verify. The defence is to keep older signed exports somewhere that person cannot write (an object store with retention, an auditor's archive) and compare: an event altered, removed or inserted after an earlier export is caught by comparing chains.
- Checks are logged but not chained. A background job writes one `checks_digest` event per closed day, a hash of that day's check rows. `consent checks verify <YYYY-MM-DD>` recomputes it from the database and compares it with the chain. The current day is not covered until the day closes.
- The server's clock sets event times.
- A verifier that knows nothing else cannot tell that the person gave consent knowingly. The record shows what the system received from your channel. Channel controls are in [docs/checklists](../checklists).

## Routine

1. Export a sample of people on a schedule and store the files outside the database host.
2. Run `consent evidence verify` on each, with the current JWKS file, and alert on a non-zero exit.
3. Run `consent checks verify <day>` for a recent closed day. It needs `--db-url` and the digest job must have written that day's digest, an hour after the day closes.
4. After a restore from backup, repeat steps 2 and 3 on a sample before opening traffic.
5. When you rotate the signing key (see [operate.md](operate.md)), keep the old public key in the JWKS: old exports must keep verifying.
