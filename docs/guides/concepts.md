# Concepts

**Audience:** everyone who integrates with or operates the product.  
**Scope:** the vocabulary: purpose, notice, principal, event, artefact, check, feed.

## Purpose

A purpose is one thing you use personal data for, such as "loan offers by SMS". It has an id, a version, the data items it uses, a legal basis (`consent` or `legitimate_use`), whether it is mandatory, how long a consent lasts, and the systems that carry it out. A purpose is the unit people accept or decline, and the unit your systems check.

Changing what a purpose does means a new version. If the change needs the person to agree again (new data items, a new basis), mark the new version `needs_reconsent`. See [config.md](config.md).

## Notice

A notice is the text a person sees, in each language, covering one or more purposes. The server renders it from your template when you publish a config and stores the text with its sha256 hash. A capture must carry the hash of the notice the person saw, so the record proves which words they agreed to. A hash that was never published is refused.

## Principal

The person, identified by an opaque id your systems already use (`CUST-1001`). The server stores no name, phone number or email, and you must not use one as the id: it is stored in clear in every table and export. Use an internal id or a keyed hash ([Integrate](integrate.md#choosing-the-principal-id)). For a child or a person with a guardian, the capture says `child_or_ward: true` and purposes marked `child_barred` are refused.

## Event

Everything that happens to a person's consent is an event: `given`, `declined`, `changed`, `renewed`, `withdrawn`, `expired`, `superseded`, `imported`, `notice_sent`, `message`, `config_published` and `checks_digest`. Events are append-only. Each carries the hash of the one before it, so each person has a chain. The database role the server runs as cannot update or delete them.

## Artefact

The artefact is the current state of one person, derived from their events, the config and the clock, then signed. It is what the console shows and what an evidence export carries. The server stores only a coarse base state per person and purpose. The visible state is computed on every read from that base, the config and the clock, so publishing a config rewrites nothing.

## Check

A downstream system asks: for these principals and these purposes, is processing valid for me? The answer is `valid: true` with a basis and an expiry, or `valid: false` with a reason. Every answer is logged before it is returned. The reasons are `never_asked`, `declined`, `withdrawn`, `expired`, `superseded`, `child_barred`, `purpose_retired` and `not_mapped` (the asking system is not mapped to that purpose).

## Feed

The feed is the ordered list of events a system must hear about, numbered 1, 2, 3 with no gaps. A system keeps a cursor and reads forward. Withdrawals, expiries and supersessions arrive with `ack_required: true`: the system stops processing, then acknowledges. The console turns red when an acknowledgement is overdue.

## States

```mermaid
stateDiagram-v2
    [*] --> never_asked
    never_asked --> active: accept
    never_asked --> declined: decline
    declined --> active: accept after the ask-again wait
    active --> withdrawn: decline or withdraw
    active --> expired: validity ends
    active --> superseded: new purpose version needs re-consent
    superseded --> active: accept the new version
    superseded --> expired: grace period ends
    expired --> active: accept again
    withdrawn --> active: accept again
```

A superseded consent stays valid until its grace period ends (`superseded_grace_days`), so a re-consent campaign does not switch services off overnight. A declined purpose cannot be asked again for `reask_after_decline_days`.

Purposes whose basis is `legitimate_use` have no consent state. A check returns valid with basis `legitimate_use`. A purpose with `continues_after_withdrawal` stays valid with basis `law` after a withdrawal, and the notice says so.

## Systems and keys

A system is a downstream tool or channel: the mobile app, a loan system, an SMS tool. Each has API keys with scopes (`capture`, `check`, `feed`, `read`). The system on the key is recorded on every event, check and acknowledgement, never taken from the request body. Staff (the compliance console, evidence export) use OIDC tokens with roles instead.
