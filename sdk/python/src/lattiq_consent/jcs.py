"""RFC 8785 canonical JSON for the value set the server writes."""

from __future__ import annotations

import json
from typing import Any

_MAX_SAFE = 2**53 - 1


def canonicalize(value: Any) -> bytes:
    """Return the canonical UTF-8 encoding of ``value``.

    Accepts dicts, lists, strings, booleans, None and integers within +-(2^53 - 1). Floats and
    larger integers raise ``ValueError``, so a document the server could not have signed is
    never silently canonicalised.
    """
    return _encode(value).encode("utf-8")


def _encode(value: Any) -> str:
    if value is None:
        return "null"
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, int):
        if abs(value) > _MAX_SAFE:
            raise ValueError(f"jcs: {value} is outside the 2^53 safe range")
        return str(value)
    if isinstance(value, str):
        return json.dumps(value, ensure_ascii=False)
    if isinstance(value, (list, tuple)):
        return "[" + ",".join(_encode(v) for v in value) + "]"
    if isinstance(value, dict):
        keys = sorted(value, key=lambda k: k.encode("utf-16-be"))
        return (
            "{"
            + ",".join(f"{json.dumps(k, ensure_ascii=False)}:{_encode(value[k])}" for k in keys)
            + "}"
        )
    raise ValueError(f"jcs: unsupported value of type {type(value).__name__}")
