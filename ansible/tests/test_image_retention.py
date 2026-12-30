"""No Docker daemon or registry is used by these tests."""
import json
from pathlib import Path
import runpy
import unittest


clean = runpy.run_path(str(Path(__file__).resolve().parents[1] /
                           "roles/application_deploy/files/retain_bot_images.py"))["clean"]


def ref(key):
    return "ghcr.io/example/bot@sha256:" + key * 64


class RetentionTest(unittest.TestCase):
    def setUp(self):
        self.record = {"image": ref("a"), "rollback_image": ref("b")}
        self.rows = [
            {"Repository": "ghcr.io/example/bot", "Tag": "<none>",
             "ID": k, "Digest": "sha256:" + k * 64}
            for k in "abcdef"
        ]
        self.rows[4]["Tag"] = "manual"
        self.rows[5]["Repository"] = "ghcr.io/example/bot-other"
        self.removed = []

    def docker(self, *args):
        if args[:2] == ("ps", "-q"):
            return "live"
        if args[:2] == ("ps", "-aq"):
            return "live\nstopped"
        if args[0] == "inspect":
            return "a\nd" if "stopped" in args else "a"
        if args[:2] == ("image", "ls"):
            return "\n".join(map(json.dumps, self.rows))
        self.assertEqual(args[:3], ("image", "rm", "--no-prune"))
        self.removed.append(args[-1])
        return ""

    def test_only_unused_bot_digests_are_removed(self):
        self.assertEqual(clean(self.record, self.docker), 1)
        self.assertEqual(self.removed, [ref("c")])

    def test_no_valid_rollback_no_cleanup(self):
        for rollback in ("", "untagged", ref("a"), ref("b").replace("bot", "other")):
            self.record["rollback_image"] = rollback
            self.assertEqual(clean(self.record, self.docker), 0)
        self.assertFalse(self.removed)

    def test_missing_rollback_or_unexpected_container_aborts(self):
        for current, previous in [("a", "f"), ("c", "a")]:
            with self.assertRaises(ValueError):
                clean({"image": ref(current), "rollback_image": ref(previous)}, self.docker)
        self.assertFalse(self.removed)

    def test_keep_all_aliases_of_a_protected_image(self):
        self.rows[2]["ID"] = "b"
        self.assertEqual(clean(self.record, self.docker), 0)
        self.assertFalse(self.removed)

    def test_rename_protects_previous_package_through_first_release(self):
        old = "ghcr.io/allowyoba/cs2-predictor"
        new = "ghcr.io/allowyoba/cybersport-predictor"
        for row in self.rows[:4]:
            row["Repository"] = new if row["ID"] == "a" else old
        self.record = {"image": new + "@sha256:" + "a" * 64,
                       "rollback_image": old + "@sha256:" + "b" * 64}
        self.assertEqual(clean(self.record, self.docker), 1)
        self.assertEqual(self.removed, [old + "@sha256:" + "c" * 64])
