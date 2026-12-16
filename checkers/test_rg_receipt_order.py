"""Receipt completion order in the RG slope check."""

import unittest

import test_rg
from test_rg import H, RGHist, merge_in, rg


class RGReceiptRecordOrder(unittest.TestCase):
    def verdict(self, receipt_before_sample):
        tick = 24 * H + 1000
        case = test_rg.RGIdleVolume()
        h = RGHist().run(
            24, volumes=("v01", "v02"), load={"v01": lambda hour: 1, "v02": lambda hour: 1},
            per_owner={"v02": {"objects": lambda hour: 50 + round(20 * hour) + (hour == 24)}},
            **case.base,
        )
        receipt = RGHist().op(tick - 1, "v02", verb="snapshot", args={"name": "s1"})
        receipt.recs[-1]["mono_ns"] = tick
        if receipt_before_sample:
            sample = next(r for r in h.recs if r.get("verb") == "resource_sample"
                          and r.get("volume") == "v02" and r["mono_ns"] == tick)
            h.recs.remove(sample)
            receipt._add(sample.copy())
        merge_in(h, receipt.recs)
        result = rg(h.end())
        self.assertNotIn("idle", case.objects_v02(result))
        return result

    def test_receipt_completion_after_same_tick_sample_does_not_mask_growth(self):
        result = self.verdict(False)
        self.assertEqual(result["verdict"], "FAIL", case_findings(result))
        self.assertTrue(any(item.startswith("UNBOUNDED: objects v02")
                            for item in result["findings"]), result["findings"])

    def test_receipt_completion_before_same_tick_sample_accounts_for_last_object(self):
        result = self.verdict(True)
        self.assertEqual(result["verdict"], "PASS", case_findings(result))


def case_findings(result):
    return [item for item in result["findings"] if "objects v02" in item]
