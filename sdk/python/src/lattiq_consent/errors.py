from __future__ import annotations

from typing import Any

_PREFIX = "urn:lattiq:consent:problem:"


class ConsentError(Exception):
    """Raised for every non-2xx response; carries the RFC 9457 problem fields.

    Network failures and timeouts are not wrapped: they surface as ``urllib.error.URLError``
    or ``TimeoutError``.
    """

    def __init__(
        self,
        status: int,
        problem: dict[str, Any] | None = None,
        retry_after: float | None = None,
    ) -> None:
        problem = problem or {}
        self.status: int = problem.get("status", status)
        self.type: str = problem.get("type", "about:blank")
        self.title: str = problem.get("title") or f"HTTP {status}"
        self.detail: str | None = problem.get("detail")
        self.instance: str | None = problem.get("instance")
        self.errors: list[dict[str, Any]] = problem.get("errors") or []
        # Seconds the server asked to wait in Retry-After, as on a 429 rate_limited.
        self.retry_after: float | None = retry_after
        super().__init__(f"{self.title}: {self.detail}" if self.detail else self.title)

    @property
    def code(self) -> str:
        """The problem slug, such as ``capture_refused``; empty if the type is not ours."""
        return self.type.removeprefix(_PREFIX) if self.type.startswith(_PREFIX) else ""
