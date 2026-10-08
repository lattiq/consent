"""Offline verification of a signed evidence export (design section 11).

Needs the ``cryptography`` package for Ed25519: ``pip install lattiq-consent[verify]``.
"""

from __future__ import annotations

import base64
import hashlib
import json
from collections.abc import Callable
from datetime import datetime
from typing import Any

from .jcs import canonicalize

try:
    from cryptography.exceptions import InvalidSignature
    from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey
except ImportError as exc:  # pragma: no cover
    raise ImportError(
        "lattiq_consent.evidence needs the 'cryptography' package: "
        "pip install lattiq-consent[verify]"
    ) from exc

CHECKS = [
    "signature",
    "event_hashes",
    "chain_links",
    "chain_head",
    "artefact_signature",
    "notice_hashes",
]
_SCHEMA = "consent-evidence/1"

Fail = Callable[..., None]


def verify(document: dict[str, Any], jwks: dict[str, Any]) -> dict[str, Any]:
    """Verify an evidence export against a JWK set, with no network access.

    Runs the six checks of design section 11, in the order of ``CHECKS``. It does not replay the
    events to re-derive the artefact; that is server-side: ``consent evidence verify`` or
    ``POST /v1/evidence/verify``.
    Returns ``{"ok": bool, "checks": [...], "failures": [{"check", "message", "event_id"?}]}``.
    """
    failures: list[dict[str, str]] = []

    def fail(check: str, message: str, event_id: str | None = None) -> None:
        failures.append(
            {"check": check, "message": message, **({"event_id": event_id} if event_id else {})}
        )

    if document.get("schema") != _SCHEMA:
        fail("signature", f'schema "{document.get("schema")}" is not {_SCHEMA}')
    _signature("signature", document, document["exported_at"], jwks, fail)
    hashes = _event_hashes(document, fail)
    _chain(document, hashes, fail)
    _signature(
        "artefact_signature", document["artefact"], document["artefact"]["as_of"], jwks, fail
    )
    _notices(document, fail)
    return {"ok": not failures, "checks": CHECKS, "failures": failures}


def _signature(
    check: str, obj: dict[str, Any], when: str, jwks: dict[str, Any], fail: Fail
) -> None:
    """Verify the detached JWS over ``obj`` without its signature.

    Also checks that ``when`` is inside the key's validity window.
    """
    try:
        payload = canonicalize({k: v for k, v in obj.items() if k != "signature"})
    except ValueError as e:
        fail(check, f"canonicalise: {e}")
        return
    parts = str(obj.get("signature", "")).split(".")
    if len(parts) != 3 or parts[1] != "" or not parts[0] or not parts[2]:
        fail(check, "not a detached compact JWS")
        return
    try:
        header = json.loads(_b64d(parts[0]))
    except ValueError:
        fail(check, "malformed protected header")
        return
    if header.get("alg") != "EdDSA":
        fail(check, f'alg "{header.get("alg")}", want EdDSA')
        return
    if header.get("b64") is not False:
        fail(check, "b64 must be false")
        return
    if header.get("crit") != ["b64"]:
        fail(check, 'crit must be ["b64"]')
        return
    key = next((k for k in jwks.get("keys", []) if k.get("kid") == header.get("kid")), None)
    if key is None:
        fail(check, f'unknown kid "{header.get("kid")}"')
        return
    at = _time(when)
    if at < _time(key["created_at"]) or ("retired_at" in key and at >= _time(key["retired_at"])):
        fail(check, f'key "{key["kid"]}" is not valid at {when}')
        return
    try:
        Ed25519PublicKey.from_public_bytes(_b64d(key["x"])).verify(
            _b64d(parts[2]), parts[0].encode("ascii") + b"." + payload
        )
    except (InvalidSignature, ValueError):
        fail(check, f'signature invalid for kid "{key["kid"]}"')


def _event_hashes(doc: dict[str, Any], fail: Fail) -> list[str | None]:
    hashes: list[str | None] = []
    for i, ev in enumerate(doc["events"], start=1):
        if ev.get("n") != i:
            fail("event_hashes", f"event at position {i} carries n = {ev.get('n')}", ev.get("id"))
        if ev.get("principal") != doc["principal"]:
            fail(
                "event_hashes", f'event belongs to principal "{ev.get("principal")}"', ev.get("id")
            )
        try:
            hashes.append(_sha256(canonicalize(ev)))
        except ValueError as e:
            hashes.append(None)
            fail("event_hashes", str(e), ev.get("id"))
    return hashes


def _chain(doc: dict[str, Any], hashes: list[str | None], fail: Fail) -> None:
    for i, ev in enumerate(doc["events"]):
        if i == 0 and ev.get("prev") is not None:
            fail("chain_links", "first event carries prev", ev.get("id"))
        elif i > 0 and (hashes[i - 1] is None or ev.get("prev") != hashes[i - 1]):
            fail("chain_links", f"prev does not match the hash of event {i}", ev.get("id"))
    chain, events = doc["chain"], doc["events"]
    if chain["n"] != len(events):
        fail("chain_head", f"chain.n is {chain['n']} but the document holds {len(events)} events")
    if not hashes and chain["head"] is not None:
        fail("chain_head", "head set on an empty chain")
    if hashes and chain["head"] != hashes[-1]:
        fail("chain_head", "head does not match the hash of the last event")
    if doc["artefact"]["chain"] != chain:
        fail("chain_head", "artefact chain differs from the document chain")


def _notices(doc: dict[str, Any], fail: Fail) -> None:
    for n in doc["notices"]:
        if _sha256(n["text"].encode("utf-8")) != n["hash"]:
            fail(
                "notice_hashes",
                f"notice {n['id']} version {n['version']} ({n['language']}) "
                f"does not hash to {n['hash']}",
            )
    for ev in doc["events"]:
        ref = ev.get("notice")
        if ref is None:
            continue
        pph = ref.get("privacy_policy_hash")
        found = any(
            all(n[f] == ref[f] for f in ("id", "version", "language", "hash"))
            and (not pph or n.get("privacy_policy_hash") == pph)
            for n in doc["notices"]
        )
        if not found:
            fail(
                "notice_hashes",
                f"event references notice {ref['id']} version {ref['version']} "
                f"({ref['language']}) {ref['hash']}, which the document does not carry",
                ev.get("id"),
            )


def _sha256(data: bytes) -> str:
    return "sha256:" + hashlib.sha256(data).hexdigest()


def _b64d(s: str) -> bytes:
    return base64.urlsafe_b64decode(s + "=" * (-len(s) % 4))


def _time(s: str) -> datetime:
    return datetime.fromisoformat(s)
