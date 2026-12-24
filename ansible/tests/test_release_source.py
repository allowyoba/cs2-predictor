"""A rewritten historical tag still has to identify the original signed build."""

import hashlib
import runpy
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


SCRIPT = Path(__file__).resolve().parents[2] / "scripts/verify-release-source.py"
TOOLS = runpy.run_path(str(SCRIPT))
TAG = "v1.2.3"
OLD = "a" * 40
CLEAN = "b" * 40
OTHER = "c" * 40
PROOF = hashlib.sha256(f"{TAG}\n{OLD}\n".encode("ascii")).hexdigest()
MAPPING = {TAG: (CLEAN, PROOF)}


class ReleaseSourceTest(unittest.TestCase):
    def test_build_identity_before_and_after_the_rewrite(self):
        verify = TOOLS["verify"]
        release = {"version": TAG, "commit": OLD}
        for source in (OLD, CLEAN):
            self.assertTrue(verify(MAPPING, TAG, source, release))
            self.assertTrue(verify(MAPPING, TAG, source, None))
            for invalid in [OTHER, CLEAN, None, "", "bad", OLD.upper()]:
                self.assertFalse(verify(MAPPING, TAG, source, {**release, "commit": invalid}))
            self.assertFalse(verify(MAPPING, TAG, source, {**release, "version": "v1.2.4"}))
        self.assertFalse(verify(MAPPING, TAG, OTHER, release))
        self.assertFalse(verify(MAPPING, TAG, OTHER, None))

    def test_historical_checkout_is_validated_before_deployment(self):
        check = TOOLS["valid_source"]
        self.assertTrue(check(MAPPING, TAG, OLD))
        self.assertTrue(check(MAPPING, TAG, CLEAN))
        self.assertTrue(check(MAPPING, "v1.2.4", OTHER))
        self.assertFalse(check(MAPPING, TAG, OTHER))
        self.assertFalse(check(MAPPING, TAG, "not-a-revision"))
        self.assertFalse(check(MAPPING, "v1.2.3-rc", OTHER))

    def test_new_releases_require_an_exact_match(self):
        verify = TOOLS["verify"]
        release = {"version": TAG, "commit": OTHER}
        self.assertTrue(verify({}, TAG, OTHER, release))
        self.assertFalse(verify({}, TAG, OTHER, None))
        self.assertFalse(verify({}, TAG, CLEAN, release))
        self.assertFalse(verify({}, "", OTHER, release))
        self.assertFalse(verify({}, TAG, "", {"version": TAG, "commit": ""}))

    def test_ledger_rejects_malformed_and_duplicate_records(self):
        parse = TOOLS["ledger"]
        actual = parse(SCRIPT.with_name("release-sources.tsv"))
        self.assertIn("v1.60.0", actual)
        valid = f"{TAG}\t{CLEAN}\t{PROOF}\n"
        with tempfile.TemporaryDirectory() as root:
            file = Path(root) / "sources.tsv"
            file.write_text(valid)
            self.assertEqual(MAPPING, parse(file))
            for bad in ["", valid + valid, valid.replace(TAG, "v1"), valid.replace(CLEAN, ""), valid.replace(PROOF, "x")]:
                file.write_text(bad)
                with self.assertRaises(ValueError):
                    parse(file)

    def test_deploy_never_accepts_an_empty_or_malformed_version(self):
        tag = "v1.60.0"
        source = TOOLS["ledger"](SCRIPT.with_name("release-sources.tsv"))[tag][0]
        for body in ["null", "", "[]", "{}", "bad"]:
            p = subprocess.run(
                [sys.executable, str(SCRIPT), "deploy", tag, source],
                input=body, text=True, capture_output=True, check=False,
            )
            self.assertNotEqual(p.returncode, 0)
            self.assertEqual("", p.stdout + p.stderr)
