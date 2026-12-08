"""L-1's exact BUSY exception must never mask another L3 failure."""

import json
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "checkers"))

import overload_judge as oj
from test_overload_judge import BUDGETS, S, MS, run_seed, safety_pass
from l1_judge import judge_l1


class BusyVerdictTest(unittest.TestCase):
    def run_with(self, *details):
        def edit(seed):
            for i, detail in enumerate(details):
                seed.op((440 + i) * S, "write", "v001", MS, "refused", {"detail": detail})

        records = run_seed(edit=edit)
        return judge_l1([json.dumps(r) for r in records], "2x", BUDGETS, safety=safety_pass)

    def test_exact_busy_is_known_and_counted(self):
        result = self.run_with(oj.REGRANT_BUSY)
        self.assertEqual(result["lines"]["L3"]["verdict"], oj.KNOWN_ISSUE)
        self.assertEqual(result["verdict"], oj.KNOWN_ISSUE)
        self.assertEqual(result["known_issues"]["regrant_writer_busy"]["count"], 1)
        self.assertEqual(result["raw_l3"]["verdict"], oj.FAIL)

    def test_another_untyped_error_is_still_fail(self):
        for details in (("busy",), (oj.REGRANT_BUSY, oj.REGRANT_BUSY + " later")):
            with self.subTest(details=details):
                result = self.run_with(*details)
                self.assertEqual(result["lines"]["L3"]["verdict"], oj.FAIL)
                self.assertEqual(result["verdict"], oj.FAIL)

    def test_no_busy_preserves_pass(self):
        result = self.run_with()
        self.assertEqual(result["lines"]["L3"]["verdict"], oj.PASS)
        self.assertEqual(result["known_issues"]["regrant_writer_busy"]["count"], 0)


if __name__ == "__main__":
    unittest.main()
