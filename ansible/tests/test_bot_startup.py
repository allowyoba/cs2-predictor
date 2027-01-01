from pathlib import Path
import runpy
import unittest


check = runpy.run_path(str(Path(__file__).resolve().parents[1] /
                           "roles/application_deploy/files/check_bot_startup.py"))["check"]
RETURNED = 'scheduled_job_runs_total{job="crest-emoji",result="returned"} 1'


class StartupTest(unittest.TestCase):
    def probe(self, metrics, restart=None):
        elapsed = 0

        def sleep(seconds):
            nonlocal elapsed
            elapsed += seconds

        def run(action, *args):
            if action == "inspect":
                return "healthy 1" if restart is not None and elapsed >= restart else "healthy 0"
            return metrics(elapsed)

        result = check("a" * 64, run, sleep, lambda: elapsed)
        return result, elapsed

    def test_waits_for_callback(self):
        self.assertEqual(self.probe(lambda t: RETURNED if t >= 125 else ""), (True, 125))

    def test_rejects_restart_even_after_health_recovers(self):
        self.assertEqual(self.probe(lambda t: RETURNED if t >= 125 else "", 125), (False, 125))

    def test_zero_and_other_jobs_cannot_pass(self):
        metrics = RETURNED[:-1] + "0\n" + RETURNED.replace("crest-emoji", "crest-cache")
        self.assertEqual(self.probe(lambda _: metrics), (False, 300))
