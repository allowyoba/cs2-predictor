"""Verify the release check's failure output using only a local Docker stub."""

import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[2] / "scripts/release-image-smoke.py"
MARKER = "private-fixture-marker"
ARGS = ["--baseline", MARKER, "--baseline-commit", MARKER, "--candidate", MARKER, "--commit", MARKER]


class ReleaseSmokeDiagnosticsTest(unittest.TestCase):
    def test_settlement_fixture_respects_baseline_schema(self):
        module = runpy.run_path(str(SCRIPT))
        fixture = module["baseline_fixture"]
        old = fixture({106, 110})
        recent = fixture({106, 111, 147})
        self.assertIn("INSERT INTO match_settlement", old)
        self.assertNotIn("exact_points", old)
        self.assertEqual(recent.count("INSERT INTO match_settlement"), 1)
        self.assertIn("exact_points", recent)
        self.assertIn(module["FINISHED_POLL"], recent.split("INSERT INTO match_settlement")[1])
        self.assertEqual(fixture({106, 110}), old)

    def invoke(self, mode, *extra):
        with tempfile.TemporaryDirectory() as root:
            script = Path(root) / "scripts" / SCRIPT.name
            script.parent.mkdir()
            script.write_bytes(SCRIPT.read_bytes())
            migrations = Path(root) / "internal/adapter/postgres/migrations"
            migrations.mkdir(parents=True)
            (migrations / "0001_fixture.sql").touch()
            docker = Path(root) / "docker"
            docker.write_text(f"""#!{sys.executable}
import os, sys
from pathlib import Path
mode = os.environ["MODE"]
cmd = sys.argv[1]
if cmd == "logs":
    Path("logs-read").touch()
if cmd == "network" and sys.argv[2] == "rm":
    Path("cleaned").touch()
if cmd == "run" and mode == "command" and sys.argv[-1] == "{MARKER}":
    print("{MARKER}", file=sys.stderr)
    sys.exit(12)
if cmd == "exec" and sys.argv[-1].endswith("/version"):
    print('{{"commit":"other","value":"{MARKER}"}}' if mode == "assert" else "{{{MARKER}")
""")
            docker.chmod(0o700)
            result = subprocess.run(
                [sys.executable, str(script), *ARGS, *extra], cwd=root,
                env={"PATH": root, "MODE": mode}, text=True, capture_output=True, timeout=15,
            )
            self.assertNotEqual(result.returncode, 0)
            self.assertFalse((Path(root) / "logs-read").exists())
            self.assertEqual((Path(root) / "cleaned").exists(), mode != "arguments")
        output = result.stdout + result.stderr
        for sensitive in (MARKER, "Traceback", "fixture-password", "TELEGRAM_BOT_TOKEN"):
            self.assertNotIn(sensitive, output)
        return output

    def test_subprocess_failure_and_bad_response(self):
        for mode, category in (("command", "subprocess exit 12"), ("assert", "unexpected result"),
                               ("invalid", "invalid response")):
            with self.subTest(mode=mode):
                output = self.invoke(mode)
                self.assertIn("baseline migration", output)
                self.assertIn(category, output)

    def test_arguments_and_timeouts(self):
        for extra in (["--requests", MARKER], ["--" + MARKER]):
            self.assertIn("invalid smoke-test arguments", self.invoke("arguments", *extra))
        stage = runpy.run_path(str(SCRIPT))["stage"]
        with self.assertRaises(SystemExit) as failed:
            with stage("calendar"):
                raise subprocess.TimeoutExpired([MARKER], 1, stderr=MARKER)
        self.assertEqual(str(failed.exception), "Release validation failed during calendar (timeout).")
