import gzip
import json
import os
from pathlib import Path
import shlex
import subprocess
import tempfile
import unittest

from jinja2 import Environment, StrictUndefined


class ScheduledBackup(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = root = Path(tmp.name)
        env = Environment(undefined=StrictUndefined)
        env.filters["quote"] = shlex.quote
        template = Path(__file__).resolve().parents[1] / "roles/scheduled_backup/templates/backup.sh.j2"
        script = env.from_string(template.read_text()).render(
            scheduled_backup_app_dir=str(root),
            scheduled_backup_container_service="postgres",
            scheduled_backup_database_user="test",
            scheduled_backup_database_name="test",
            scheduled_backup_s3_region="test",
            scheduled_backup_s3_endpoint="https://example.invalid",
            scheduled_backup_s3_bucket="test",
            scheduled_backup_s3_prefix="db/",
            scheduled_backup_retention_count=2,
        )
        (root / "backup.sh").write_text(script)
        (root / "deployment.json").write_text(json.dumps({"image": "test"}))
        for name in ("aws_access_key_id", "aws_secret_access_key"):
            (root / name).write_text("private-fixture")
        docker = root / "docker"
        docker.write_text(r"""#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
args = sys.argv[1:]
mode = os.environ["MODE"]
assert "private-fixture" not in str(args)
if args[0] == "compose":
    print("dump")
    sys.exit(int(mode == "dump"))
assert os.environ["AWS_SECRET_ACCESS_KEY"] == "private-fixture"
print("sensitive-diagnostic", file=sys.stderr)
if "cp" in args:
    key = args[args.index("cp")+2].split("test/")[1]
    staging = args[args.index("-v")+1].split(":")[0]
    size = (Path(staging)/Path(key).name).stat().st_size
    Path("upload").write_text(json.dumps(dict(Key=key, Size=size, LastModified="3")))
    sys.exit(int(mode in ["lost", "missing"]))
if "list-objects-v2" in args:
    item = json.loads(Path("upload").read_text())
    rows = [dict(Key="db/db-v1.0.0-2026010%dT000000Z.dump.gz" % i,
                 Size=10, LastModified=str(i)) for i in [1,2]]
    rows.append(dict(Key="db/unrelated", Size=11, LastModified="0"))
    if mode != "missing":
        item["Size"] += int(mode == "size")
        rows.append(item)
    print(json.dumps(dict(IsTruncated=mode == "partial", Contents=rows if mode != "first" else [item])))
    sys.exit(int(mode == "list"))
if "rm" in args:
    with open("deleted", "a") as f:
        print(args[args.index("rm")+1], file=f)
    sys.exit(0)
sys.exit(2)
""")
        docker.chmod(0o700)
        self.latest = root / "backups/scheduled/latest.dump.gz"

    def invoke(self, mode, ok):
        result = subprocess.run(
            ["bash", "backup.sh"], cwd=self.root, capture_output=True,
            env=dict(os.environ, MODE=mode, CREDENTIALS_DIRECTORY=str(self.root),
                     PATH=str(self.root)+os.pathsep+os.environ["PATH"]),
        )
        self.assertNotIn(b"sensitive-diagnostic", result.stderr)
        self.assertNotIn(b"private-fixture", result.stdout + result.stderr)
        self.assertEqual(result.returncode == 0, ok, result.stderr)
        self.assertEqual(list(self.latest.parent.glob("run.*")), [])

    def test_confirmed_upload_and_lost_ack(self):
        for mode in ["success", "lost"]:
            self.invoke(mode, True)
            deleted = self.root / "deleted"
            self.assertEqual(deleted.read_text(), "s3://test/db/db-v1.0.0-20260101T000000Z.dump.gz\n")
            deleted.unlink()

    def test_no_pruning_without_verified_upload(self):
        for mode in ["missing", "size", "list", "partial", "first"]:
            self.invoke(mode, mode == "first")
            self.assertFalse((self.root / "deleted").exists())
            self.assertEqual(gzip.decompress(self.latest.read_bytes()), b"dump\n")
            self.assertEqual(self.latest.stat().st_mode & 0o777, 0o600)

    def test_failed_dump_preserves_previous(self):
        self.invoke("first", True)
        before = self.latest.stat().st_ino
        self.invoke("dump", False)
        self.assertEqual(self.latest.stat().st_ino, before)
