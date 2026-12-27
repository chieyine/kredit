"""Synthetic validator tests, not provider certification evidence."""
import copy
import hashlib
import os
import tempfile
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path
from evidence_files import load_manifest
from verify_provider_evidence import CONTRACTS, validate


class EvidenceTests(unittest.TestCase):
    def setUp(self):
        self.folder = tempfile.TemporaryDirectory()
        self.addCleanup(self.folder.cleanup)
        self.root = Path(self.folder.name)
        data = b"synthetic validator fixture, not a provider response"
        (self.root / "case.json").write_bytes(data)
        self.pack = {
            "schema_version": 1, "provider": "mono-sweep", "environment": "mono-sandbox",
            "adapter_commit": "a" * 40, "completed_at": (datetime.now(timezone.utc) - timedelta(days=1)).isoformat(),
            "sweep_access_confirmed": True, "partial_sweep_access_confirmed": True,
            "human_review_complete": True, "reviewer": "test-reviewer",
            "provider_confirmation_reference": "restricted-test-reference",
            "contract_confirmations": {key: True for key in CONTRACTS},
            "scenarios": [{"id": i, "status": "passed", "source": "actual_mono_sandbox",
                           "assertions_verified": True, "expected": "test assertion",
                           "actual": "test assertion", "evidence": [{"path": "case.json", "sha256": hashlib.sha256(data).hexdigest()}]}
                          for i in range(1, 22)],
        }

    def test_complete_manifest(self):
        self.assertEqual(validate(self.pack, self.root), [])

    def test_candidate_commit_must_match(self):
        self.assertEqual(validate(self.pack, self.root, "a" * 40), [])
        self.assertTrue(validate(self.pack, self.root, "b" * 40))
        self.assertTrue(validate(self.pack, self.root, "invalid"))

    def test_incomplete_and_synthetic_evidence_rejected(self):
        for mutate in (
            lambda p: p.update(human_review_complete=False),
            lambda p: p.update(environment="local-fixture"),
            lambda p: p.update(completed_at="2999-01-01T00:00:00Z"),
            lambda p: p.update(completed_at="2020-01-01T00:00:00Z"),
            lambda p: p.update(reviewer="  "),
            lambda p: p.update(reviewer=["someone"]),
            lambda p: p["scenarios"][0].update(actual=" "),
            lambda p: p["scenarios"].pop(),
            lambda p: p["scenarios"][0].update(status="pending"),
            lambda p: p["scenarios"][0].update(source="synthetic"),
            lambda p: p["scenarios"][0].update(id=2),
            lambda p: p["scenarios"][0].update(assertions_verified=False),
        ):
            pack = copy.deepcopy(self.pack)
            mutate(pack)
            self.assertTrue(validate(pack, self.root))

    def test_hash_and_path_guard(self):
        for path, digest in (("../outside", "a" * 64), ("case.json", "a" * 64), ("/etc/passwd", "a" * 64)):
            pack = copy.deepcopy(self.pack)
            pack["scenarios"][0]["evidence"] = [{"path": path, "sha256": digest}]
            self.assertTrue(validate(pack, self.root))

    def test_empty_file_rejected(self):
        (self.root / "empty.json").write_bytes(b"")
        self.pack["scenarios"][0]["evidence"] = [{"path": "empty.json", "sha256": hashlib.sha256(b"").hexdigest()}]
        self.assertTrue(validate(self.pack, self.root))

    def test_manifest_reader_refuses_repeated_keys_pipes_and_large_files(self):
        manifest = self.root / "manifest.json"
        manifest.write_text('{"findings": ["open"], "findings": []}')
        pipe = self.root / "pipe"
        os.mkfifo(pipe)
        for path, limit in ((manifest, 1024), (manifest, 4), (pipe, 1024)):
            with self.subTest(path=path.name, limit=limit), self.assertRaises(ValueError):
                load_manifest(path, limit)

    def test_malformed_manifest(self):
        for pack in ([], None, {"scenarios": [None]}, {"scenarios": "invalid"}):
            self.assertTrue(validate(pack, self.root))


if __name__ == "__main__":
    unittest.main()
