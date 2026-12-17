"""Place beside checkers/test_rg_late_receipt.py and run with python -B."""

import unittest

from test_rg_late_receipt import H, M, Run

OTHERS = ("sv", "ld")


class ReviewReds(unittest.TestCase):
    def test_undeclared_delete_is_judged(self):
        receipt = Run(quiet=True)
        receipt.op(23 * H, "delete", "undeclared", step=False)
        self.assertIn("quiet_tail", receipt.judge(others=OTHERS))

    def test_delete_after_same_volume_read_is_judged(self):
        receipt = Run(quiet=True)
        receipt.op(23 * H + 40 * M + 5, "delete", "a", step=False)
        self.assertIn("quiet_tail", receipt.judge(others=OTHERS))

    def test_restore_cannot_exempt_its_steady_source(self):
        receipt = Run(quiet=True)
        receipt.op(23 * H, "restore", "ld", step=False,
                   args={"source": "a", "snapshot": "a-s1"})
        self.assertIn("quiet_tail", receipt.judge(others=OTHERS))


if __name__ == "__main__":
    unittest.main(verbosity=2)
