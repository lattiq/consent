"""Client and offline evidence verifier for the Consent Lifecycle Manager."""

from typing import Any

from ._version import __version__
from .client import Client, Feed
from .errors import ConsentError
from .jcs import canonicalize

__all__ = ["Client", "ConsentError", "Feed", "__version__", "canonicalize", "verify"]


def verify(document: dict[str, Any], jwks: dict[str, Any]) -> dict[str, Any]:
    """See :func:`lattiq_consent.evidence.verify`.

    Imported lazily so the client needs no dependency.
    """
    from .evidence import verify as _verify

    return _verify(document, jwks)
