# ADR 0006: Config is published as an immutable bundle with author-declared versions

**Status:** Accepted  
**Date:** 2026-10-08  
**Related:** DEF-7, DEF-8, STO-5, STO-7

## Context

Purposes and notices must be versioned with every past version kept, each event must bind to the exact notice text shown, and instances must not read the fiduciary's filesystem. Someone has to decide when a purpose or notice version changes.

## Decision

- The CLI reads the config file and content files, renders every notice and every message in every language, and posts a bundle: the config plus rendered texts and hashes. The server stores the bundle as `config_versions.version = previous + 1`, never updates it, and serves notice texts from it. The server holds rendered texts, not templates; it never runs the template renderer and never reads a content file.
- Notices are rendered per language. Messages are rendered per language, template and purpose, with `fiduciary_name`, `purpose_name` and `link` resolved at publish; `expiry_date` is the one value the engine substitutes when it writes a message event.
- `purposes[].version` and `notices[].version` are declared by the author. The validator refuses a publish where a changed purpose or notice keeps its version, where an unchanged one bumps it, or where a data, legal-basis or clause change is not marked `needs_reconsent`.
- A notice version pins the versions of the purposes it covers. Capturing against notice `(id, version)` stamps those purpose versions.

## Consequences

- Every config change is one row and one event; the history is complete and hashed.
- Authors must bump versions by hand; the validator makes a wrong bump impossible rather than guessing. Error messages name the field and the previous value.
- Bundles grow with languages, notices and purposes; at 23 languages, a few notices and a few purposes they are hundreds of kilobytes, loaded once per version per instance.
- The server trusts the CLI's rendering only after re-hashing each rendered text and re-running the notice checks on it; a bundle that does not hash to what it claims is refused.

## Alternatives considered

- **Server reads the config directory.** Couples instances to a filesystem and breaks with more than one instance.
- **Server renders templates.** The server would need the renderer and content files; rendering once in the CLI keeps hashes fixed at publish.
- **Server assigns versions automatically.** It would have to guess whether a change is material. Author-declared versions with a validator make a wrong bump impossible.
