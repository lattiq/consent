import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any

from lattiq_consent import Client, ConsentError, canonicalize

STOP_EVENT = {
    "id": "019254f0-1a2b-7c3d-8e4f-0a1b2c3d4e5f",
    "type": "withdrawn",
    "at": "2026-10-08T10:15:00+05:30",
    "principal": "CUST-0099120",
    "n": 3,
    "prev": "sha256:0e1d2c3b4a5f6e7d8c9b0a1f2e3d4c5b6a7f8e9d0c1b2a3f4e5d6c7b8a9f0e1d",
    "config_version": 7,
    "system": "mobile-app",
    "purpose": "loan-offers-sms",
    "choice": "decline",
}


class Server:
    """A local HTTP server that replays queued responses and records requests."""

    def __init__(self):
        self.replies: list[tuple[int, str, Any, dict[str, str]]] = []
        self.calls: list[dict[str, Any]] = []
        outer = self

        class Handler(BaseHTTPRequestHandler):
            def _serve(self):
                length = int(self.headers.get("Content-Length") or 0)
                body = json.loads(self.rfile.read(length)) if length else None
                outer.calls.append(
                    {
                        "method": self.command,
                        "path": self.path,
                        "headers": self.headers,
                        "body": body,
                    }
                )
                status, ctype, payload, extra = outer.replies.pop(0)
                raw = payload if isinstance(payload, bytes) else json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("Content-Type", ctype)
                for name, value in extra.items():
                    self.send_header(name, value)
                self.send_header("Content-Length", str(len(raw)))
                self.end_headers()
                self.wfile.write(raw)

            do_GET = do_POST = _serve  # noqa: N815

            def log_message(self, *args):
                pass

        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        threading.Thread(target=self.httpd.serve_forever, args=(0.01,), daemon=True).start()
        self.url = f"http://127.0.0.1:{self.httpd.server_port}"

    def reply(self, payload, status=200, ctype="application/json", headers=None):
        self.replies.append((status, ctype, payload, headers or {}))

    def close(self):
        self.httpd.shutdown()
        self.httpd.server_close()


class ClientTest(unittest.TestCase):
    def setUp(self):
        self.server = Server()
        self.addCleanup(self.server.close)
        self.client = Client(self.server.url + "/", "ck_k1_secret")

    def test_check_sends_body_and_returns_results_in_order(self):
        self.server.reply(
            {
                "results": [
                    {
                        "principal": "CUST-0042871",
                        "purpose": "loan-offers-sms",
                        "valid": True,
                        "basis": "consent",
                        "until": "2027-09-01T09:00:00+05:30",
                    },
                    {
                        "principal": "CUST-0099120",
                        "purpose": "loan-offers-sms",
                        "valid": False,
                        "reason": "withdrawn",
                    },
                ]
            }
        )
        results = self.client.check(["CUST-0042871", "CUST-0099120"], ["loan-offers-sms"])
        self.assertTrue(results[0]["valid"])
        self.assertEqual(results[1]["reason"], "withdrawn")
        call = self.server.calls[0]
        self.assertEqual(call["path"], "/v1/checks")
        self.assertEqual(call["headers"]["Authorization"], "Bearer ck_k1_secret")
        self.assertTrue(call["headers"]["User-Agent"].startswith("lattiq-consent-py/"))
        self.assertEqual(
            call["body"],
            {"principals": ["CUST-0042871", "CUST-0099120"], "purposes": ["loan-offers-sms"]},
        )
        self.assertIsNone(call["headers"]["Idempotency-Key"])

    def test_capture_adds_idempotency_key_unless_given(self):
        for _ in range(2):
            self.server.reply({"events": [], "artefact": {}}, status=201)
        self.client.capture({"principal": "p"})
        self.client.capture({"principal": "p"}, idempotency_key="retry-1")
        self.assertEqual(len(self.server.calls[0]["headers"]["Idempotency-Key"]), 36)
        self.assertEqual(self.server.calls[1]["headers"]["Idempotency-Key"], "retry-1")

    def test_problem_json_becomes_consent_error(self):
        self.server.reply(
            {
                "type": "urn:lattiq:consent:problem:capture_refused",
                "title": "Capture refused",
                "status": 409,
                "errors": [
                    {
                        "purpose": "partner-cross-sell",
                        "code": "reask_too_soon",
                        "reask_after": "2026-12-01T00:00:00+05:30",
                    }
                ],
            },
            status=409,
            ctype="application/problem+json",
        )
        with self.assertRaises(ConsentError) as cm:
            self.client.capture({"principal": "p"})
        e = cm.exception
        self.assertEqual((e.status, e.code), (409, "capture_refused"))
        self.assertEqual(e.errors[0]["code"], "reask_too_soon")
        self.assertEqual(e.errors[0]["purpose"], "partner-cross-sell")

    def test_non_problem_failure_still_raises_consent_error(self):
        self.server.reply(b"bad gateway", status=502, ctype="text/plain")
        with self.assertRaises(ConsentError) as cm:
            self.client.jwks()
        self.assertEqual((cm.exception.status, cm.exception.code), (502, ""))

    def test_history_follows_next_cursor(self):
        self.server.reply({"items": [{**STOP_EVENT, "n": 1}], "next_cursor": "c2"})
        self.server.reply({"items": [{**STOP_EVENT, "n": 2}], "next_cursor": None})
        self.assertEqual([e["n"] for e in self.client.history("CUST-0099120", limit=1)], [1, 2])
        self.assertTrue(self.server.calls[0]["path"].endswith("/events?limit=1"))
        self.assertTrue(self.server.calls[1]["path"].endswith("/events?cursor=c2&limit=1"))

    def test_notice_passes_language_and_version(self):
        self.server.reply(
            {
                "id": "onboarding",
                "version": 5,
                "language": "hi",
                "hash": "sha256:x",
                "text": "t",
                "current": True,
            }
        )
        self.assertEqual(self.client.notice("onboarding", "hi", 5)["version"], 5)
        self.assertEqual(self.server.calls[0]["path"], "/v1/notices/onboarding?lang=hi&version=5")

    def test_feed_iterates_pages_and_exposes_cursor(self):
        def entry(seq):
            return {"seq": seq, "ack_required": False, "event": {**STOP_EVENT, "id": f"e{seq}"}}

        self.server.reply({"items": [entry(1), entry(2)], "next_cursor": 2, "head": 5})
        self.server.reply({"items": [entry(5)], "next_cursor": 5, "head": 5})
        feed = self.client.feed(0, 2)
        seen = []
        for e in feed:
            seen.append(e["seq"])
            self.assertEqual(feed.cursor, e["seq"])
        self.assertEqual(seen, [1, 2, 5])
        self.assertEqual(feed.cursor, 5)
        self.assertIn("cursor=2", self.server.calls[1]["path"])

    def test_quiet_feed_still_advances(self):
        self.server.reply({"items": [], "next_cursor": 100000, "head": 100000})
        feed = self.client.feed()
        self.assertEqual(list(feed), [])
        self.assertEqual(feed.cursor, 100000)

    def test_follow_acks_stop_events_after_handler_succeeds(self):
        stop = {"seq": 7, "ack_required": True, "event": STOP_EVENT}
        info = {
            "seq": 8,
            "ack_required": False,
            "event": {**STOP_EVENT, "id": "other", "type": "config_published"},
        }
        self.server.reply({"items": [stop, info], "next_cursor": 8, "head": 8})
        self.server.reply({"acknowledged": 1, "rejected": []})
        done, handled = threading.Event(), []

        def handler(entry):
            handled.append(entry["event"]["id"])
            if entry["seq"] == 8:
                done.set()

        self.client.follow(handler, stop=done)
        self.assertEqual(handled, [STOP_EVENT["id"], "other"])
        self.assertEqual(self.server.calls[1]["path"], "/v1/feed/acks")
        self.assertEqual(self.server.calls[1]["body"], {"events": [STOP_EVENT["id"]]})

    def test_follow_does_not_ack_when_handler_raises(self):
        self.server.reply(
            {
                "items": [{"seq": 7, "ack_required": True, "event": STOP_EVENT}],
                "next_cursor": 7,
                "head": 7,
            }
        )

        def handler(entry):
            raise RuntimeError("downstream down")

        with self.assertRaisesRegex(RuntimeError, "downstream down"):
            self.client.follow(handler)
        self.assertEqual(len(self.server.calls), 1)


RATE_LIMITED = {
    "type": "urn:lattiq:consent:problem:rate_limited",
    "title": "Rate limited",
    "status": 429,
}


class RetryAfterTest(unittest.TestCase):
    def setUp(self):
        self.server = Server()
        self.addCleanup(self.server.close)
        self.waits: list[float] = []

    def client(self, **kw):
        return Client(self.server.url, "ck_k1_secret", sleep=self.waits.append, **kw)

    def limited(self, retry_after="7"):
        headers = {"Retry-After": retry_after} if retry_after else {}
        self.server.reply(RATE_LIMITED, 429, "application/problem+json", headers)

    def test_429_is_retried_after_retry_after(self):
        self.limited()
        self.limited()
        self.server.reply({"results": []})
        self.assertEqual(self.client().check(["A"], ["p"]), [])
        self.assertEqual(len(self.server.calls), 3)
        self.assertEqual(self.waits, [7.0, 7.0])

    def test_429_is_raised_when_retries_run_out(self):
        self.limited(None)
        self.limited(None)
        with self.assertRaises(ConsentError) as cm:
            self.client(max_retries=1).check(["A"], ["p"])
        self.assertEqual((cm.exception.status, cm.exception.code), (429, "rate_limited"))
        self.assertEqual(len(self.server.calls), 2)
        self.assertEqual(self.waits, [1.0])

    def test_a_wait_over_30_seconds_is_not_taken(self):
        self.limited("120")
        with self.assertRaises(ConsentError) as cm:
            self.client().check(["A"], ["p"])
        self.assertEqual(cm.exception.retry_after, 120.0)
        self.assertEqual((len(self.server.calls), self.waits), (1, []))

    def test_retrying_off_and_other_statuses(self):
        self.limited("1")
        with self.assertRaises(ConsentError):
            self.client(max_retries=0).check(["A"], ["p"])
        self.server.reply(
            {"type": "urn:lattiq:consent:problem:storage_unavailable", "status": 503},
            503,
            "application/problem+json",
            {"Retry-After": "1"},
        )
        with self.assertRaises(ConsentError):
            self.client().check(["A"], ["p"])
        self.assertEqual((len(self.server.calls), self.waits), (2, []))


class CanonicalTest(unittest.TestCase):
    def test_sorts_keys_by_utf16_units_and_rejects_floats(self):
        got = canonicalize({"b": 1, "a": [True, None, "x\n"], "\U0001f600": 0, "～": 2})
        self.assertEqual(got.decode(), '{"a":[true,null,"x\\n"],"b":1,"\U0001f600":0,"～":2}')
        with self.assertRaises(ValueError):
            canonicalize({"a": 1.5})
        with self.assertRaises(ValueError):
            canonicalize({"a": 2**53})


if __name__ == "__main__":
    unittest.main()


class VersionTest(unittest.TestCase):
    def test_version_comes_from_package_metadata(self):
        from importlib.metadata import version

        import lattiq_consent

        self.assertEqual(lattiq_consent.__version__, version("lattiq-consent"))

    def test_user_agent_carries_the_version(self):
        import lattiq_consent

        self.assertIn(lattiq_consent.__version__, Client("http://x")._user_agent)
