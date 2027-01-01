from pathlib import Path
import runpy
import unittest


check = runpy.run_path(str(Path(__file__).resolve().parents[1] /
                           "roles/application_deploy/files/check_cpu.py"))["check"]


class CpuTest(unittest.TestCase):
    def probe(self, *samples):
        def counters():
            total = stolen = 0
            yield (0,) * 8
            for value in samples:
                total += 100
                stolen += value
                yield (total - stolen,) + (0,) * 6 + (stolen,)
        return check(iter(counters()).__next__, lambda _: None)

    def test_pressure(self):
        self.assertFalse(self.probe(91, 88, 77))
        self.assertFalse(self.probe(50, 0, 50))
        self.assertTrue(self.probe(0, 90, *([0] * 13)))
        self.assertTrue(self.probe(*([49] * 15)))

    def test_transient_recovery(self):
        self.assertFalse(self.probe(1, 1, 26, 92, 46, 19, 1, 22, 92, 92, 93, 90, 90, 59, 90))
        self.assertFalse(self.probe(*([90, 0, 0] * 5)))
        self.assertFalse(self.probe(*([0] * 12), 90, 0, 90))
        self.assertTrue(self.probe(*([0] * 15)))

    def test_invalid(self):
        with self.assertRaises(ValueError):
            self.probe(-1)
        with self.assertRaises(ValueError):
            check(lambda: (0,) * 8, lambda _: None)
