from pathlib import Path
import runpy
import unittest


cpu = runpy.run_path(str(Path(__file__).resolve().parents[1] /
                           "roles/application_deploy/files/check_cpu.py"))
check = cpu["check"]
ready = cpu["ready"]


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

    def test_bounded_recovery_before_lock(self):
        for samples, delays, allowed in (
            ([True], [], True),
            ([False, True, True], [15], True),
            ([False, True, False, False, True, True], [15, 30, 60], True),
            ([False] * 4, [15, 30, 60], False),
            ([False, False, False, True, False], [15, 30, 60], False),
        ):
            with self.subTest(samples=samples):
                slept = []
                self.assertEqual(ready(True, iter(samples).__next__, slept.append), allowed)
                self.assertEqual(slept, delays)

    def test_no_retry_at_cutover_or_invalid_counters(self):
        self.assertFalse(ready(False, iter([False]).__next__, self.fail))

        def invalid():
            raise ValueError

        with self.assertRaises(ValueError):
            ready(True, invalid, self.fail)
