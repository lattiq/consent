import json
import unittest
from pathlib import Path

from lattiq_consent import verify

DATA = Path(__file__).resolve().parents[2] / "testdata"
EVIDENCE = (DATA / "evidence.json").read_text(encoding="utf-8")
JWKS = json.loads((DATA / "jwks.json").read_text(encoding="utf-8"))


class VerifyTest(unittest.TestCase):
    def test_fixture_export_verifies(self):
        report = verify(json.loads(EVIDENCE), JWKS)
        self.assertEqual(report["failures"], [])
        self.assertTrue(report["ok"])

    def test_report_names_the_six_checks_in_order(self):
        self.assertEqual(
            verify(json.loads(EVIDENCE), JWKS)["checks"],
            [
                "signature",
                "event_hashes",
                "chain_links",
                "chain_head",
                "artefact_signature",
                "notice_hashes",
            ],
        )

    def test_tampered_artefact_fails_its_own_signature(self):
        doc = json.loads(EVIDENCE)
        doc["artefact"]["config_version"] += 1
        self.assertIn("artefact_signature", {f["check"] for f in verify(doc, JWKS)["failures"]})

    def test_notice_text_that_does_not_hash_is_rejected(self):
        doc = json.loads(EVIDENCE)
        doc["notices"][0]["text"] += " "
        self.assertIn("notice_hashes", {f["check"] for f in verify(doc, JWKS)["failures"]})

    def test_one_byte_mutation_is_rejected(self):
        mutated = EVIDENCE.replace('"channel": "app"', '"channel": "apq"', 1)
        self.assertNotEqual(mutated, EVIDENCE)
        report = verify(json.loads(mutated), JWKS)
        self.assertFalse(report["ok"])
        checks = {f["check"] for f in report["failures"]}
        self.assertIn("signature", checks)
        self.assertTrue(checks & {"event_hashes", "chain_links"})

    def test_truncated_chain_fails_head_check(self):
        doc = json.loads(EVIDENCE)
        doc["events"].pop()
        self.assertIn("chain_head", {f["check"] for f in verify(doc, JWKS)["failures"]})

    def test_retired_key_is_rejected(self):
        retired = {"keys": [{**k, "retired_at": "2026-10-08T04:00:00Z"} for k in JWKS["keys"]]}
        self.assertIn(
            "not valid at", verify(json.loads(EVIDENCE), retired)["failures"][0]["message"]
        )

    def test_unknown_kid_is_rejected(self):
        self.assertIn(
            "unknown kid", verify(json.loads(EVIDENCE), {"keys": []})["failures"][0]["message"]
        )


if __name__ == "__main__":
    unittest.main()
