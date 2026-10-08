from __future__ import annotations

import json
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid
from collections.abc import Callable, Iterable, Iterator
from typing import Any

from ._version import __version__
from .errors import ConsentError

Json = dict[str, Any]

# The longest Retry-After, in seconds, the client sleeps through.
_MAX_RETRY_WAIT = 30.0


class Client:
    """Synchronous client for the Consent Lifecycle Manager API.

    ``base_url`` is the server origin; ``/v1`` is added. ``token`` is a system key
    (``ck_<id>_<secret>``) or an OIDC bearer token. Methods take and return plain dicts that
    follow ``api/openapi.yaml``.

    A request answered 429 is sent again after the server's ``Retry-After`` wait, up to
    ``max_retries`` times (0 turns retrying off). A 429 is refused before the server does any
    work, so a retry is always safe. A wait over 30 seconds is not taken: ``ConsentError`` is
    raised with ``retry_after`` set. ``sleep`` replaces ``time.sleep``, for tests.
    """

    def __init__(
        self,
        base_url: str,
        token: str | None = None,
        *,
        timeout: float = 10.0,
        user_agent: str | None = None,
        max_retries: int = 2,
        sleep: Callable[[float], None] = time.sleep,
    ) -> None:
        self._base = base_url.rstrip("/") + "/v1"
        self._token = token
        self._timeout = timeout
        self._max_retries = max(max_retries, 0)
        self._sleep = sleep
        agent = f"lattiq-consent-py/{__version__}"
        self._user_agent = f"{agent} {user_agent}" if user_agent else agent

    def capture(self, request: Json, *, idempotency_key: str | None = None) -> Json:
        """Record choices. Returns ``{"events": [...], "artefact": {...}}``.

        A fresh Idempotency-Key is sent unless given.
        """
        return self._request("POST", "/captures", body=request, write=idempotency_key or True)

    def check(self, principals: list[str], purposes: list[str]) -> list[Json]:
        """Check every principal against every purpose. Results come back in request order."""
        res = self._request(
            "POST", "/checks", body={"principals": principals, "purposes": purposes}
        )
        results: list[Json] = res["results"]
        return results

    def artefact(self, principal: str) -> Json:
        return self._request("GET", f"/principals/{_quote(principal)}")

    def history(self, principal: str, *, limit: int | None = None) -> Iterator[Json]:
        """Yield a principal's events in chain order, following cursors."""
        cursor = None
        while True:
            page = self._request(
                "GET",
                f"/principals/{_quote(principal)}/events",
                query={"cursor": cursor, "limit": limit},
            )
            yield from page["items"]
            cursor = page["next_cursor"]
            if cursor is None:
                return

    def notice_sent(
        self, principal: str, request: Json, *, idempotency_key: str | None = None
    ) -> Json:
        """Record that the s.5(2) notice was sent. Returns ``{"event": ..., "cleared": [...]}``."""
        return self._request(
            "POST",
            f"/principals/{_quote(principal)}/notice-sent",
            body=request,
            write=idempotency_key or True,
        )

    def notice(self, notice_id: str, language: str, version: int | None = None) -> Json:
        """Fetch the notice text and the hash a capture must submit.

        Defaults to the current version.
        """
        return self._request(
            "GET", f"/notices/{_quote(notice_id)}", query={"lang": language, "version": version}
        )

    def read_feed(self, cursor: int = 0, limit: int | None = None) -> Json:
        """Read one page of the change feed after ``cursor``."""
        return self._request("GET", "/feed", query={"cursor": cursor, "limit": limit})

    def feed(self, cursor: int = 0, limit: int | None = None) -> Feed:
        """Iterate the feed from ``cursor`` until caught up. The caller persists ``Feed.cursor``."""
        return Feed(lambda c: self.read_feed(c, limit), cursor)

    def ack(self, event_ids: list[str], *, idempotency_key: str | None = None) -> Json:
        """Acknowledge that processing stopped.

        Returns ``{"acknowledged": n, "rejected": [...]}``.
        """
        return self._request(
            "POST", "/feed/acks", body={"events": event_ids}, write=idempotency_key or True
        )

    def follow(
        self,
        handler: Callable[[Json], None],
        *,
        cursor: int = 0,
        interval: float = 2.0,
        stop: threading.Event | None = None,
    ) -> None:
        """Poll the feed and call ``handler(entry)`` for each entry in order.

        A stop event (``entry["ack_required"]``) is acknowledged only after the handler returns.
        If the handler raises, ``follow`` re-raises and the entry stays unacknowledged. Nothing is
        persisted: store ``entry["seq"]`` yourself. Returns when ``stop`` is set.
        """
        stop = stop or threading.Event()
        feed = self.feed(cursor)
        while not stop.is_set():
            for entry in feed:
                handler(entry)
                if entry["ack_required"]:
                    self.ack([entry["event"]["id"]])
                if stop.is_set():
                    return
            stop.wait(interval)

    def evidence(self, principal: str, *, checks: bool = False) -> Json:
        """Export the signed evidence document for a principal."""
        return self._request(
            "GET",
            f"/principals/{_quote(principal)}/evidence",
            query={"checks": "true" if checks else None},
        )

    def jwks(self) -> Json:
        """The public signing keys. Needs no credentials."""
        return self._request("GET", "/jwks")

    def _request(
        self,
        method: str,
        path: str,
        *,
        body: Any = None,
        query: dict[str, Any] | None = None,
        write: str | bool = False,
    ) -> Json:
        url = self._base + path
        params = {k: v for k, v in (query or {}).items() if v is not None}
        if params:
            url += "?" + urllib.parse.urlencode(params)
        headers = {
            "Accept": "application/json, application/problem+json",
            "User-Agent": self._user_agent,
        }
        if self._token:
            headers["Authorization"] = f"Bearer {self._token}"
        data = None
        if body is not None:
            data = json.dumps(body).encode("utf-8")
            headers["Content-Type"] = "application/json"
        if write:
            headers["Idempotency-Key"] = write if isinstance(write, str) else str(uuid.uuid4())
        tries = 0
        while True:
            try:
                return self._send(url, data, headers, method)
            except ConsentError as e:
                wait = 1.0 if e.retry_after is None else max(e.retry_after, 1.0)
                if e.status != 429 or tries >= self._max_retries or wait > _MAX_RETRY_WAIT:
                    raise
                tries += 1
                self._sleep(wait)

    def _send(self, url: str, data: bytes | None, headers: dict[str, str], method: str) -> Json:
        req = urllib.request.Request(url, data=data, headers=headers, method=method)
        try:
            with urllib.request.urlopen(req, timeout=self._timeout) as res:
                result: Json = json.loads(res.read())
                return result
        except urllib.error.HTTPError as e:
            with e:
                raw = e.read()
            try:
                problem = json.loads(raw)
                if not isinstance(problem, dict):
                    raise ValueError
            except ValueError:
                problem = {
                    "title": e.reason or None,
                    "detail": raw[:200].decode("utf-8", "replace") or None,
                }
            raise ConsentError(
                e.code, problem, _retry_after(e.headers.get("Retry-After"))
            ) from None


def _retry_after(value: str | None) -> float | None:
    """Seconds in a Retry-After header (the only form the server sends), else None."""
    try:
        seconds = float(value) if value is not None else None
    except ValueError:
        return None
    return seconds if seconds is not None and seconds >= 0 else None


class Feed(Iterable[Json]):
    """Iterator over the change feed.

    ``cursor`` is the ``seq`` of the last entry yielded, or the server's ``next_cursor`` once a
    page is consumed; persist it to resume. Iteration ends when the cursor reaches the feed head.
    """

    def __init__(self, read: Callable[[int], Json], cursor: int) -> None:
        self._read = read
        self.cursor = cursor

    def __iter__(self) -> Iterator[Json]:
        while True:
            page = self._read(self.cursor)
            for entry in page["items"]:
                self.cursor = entry["seq"]
                yield entry
            self.cursor = page["next_cursor"]
            if self.cursor >= page["head"]:
                return


def _quote(segment: str) -> str:
    return urllib.parse.quote(segment, safe="")
