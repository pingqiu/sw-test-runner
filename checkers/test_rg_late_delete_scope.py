"""Check late-delete exclusion at the public RG judgement boundary."""

import unittest

import test_rg
from test_rg import H, RGHist, merge_in, rg


class RGLateDeleteScope(unittest.TestCase):
    def assert_excluded(self, result, owner):
        self.assertEqual(result["verdict"], "UNKNOWN")
        coverage = result["coverage"]["objects"]
        self.assertEqual(coverage["excluded_late_delete"], 1)
        self.assertNotIn(owner, coverage["owners"])
        self.assertTrue(any(f.startswith(f"excluded: late delete: objects {owner}:")
                            for f in result["findings"]), result["findings"])

    def assert_short_not_judged(self, result):
        coverage = result["coverage"]["objects"]
        self.assertEqual(coverage["excluded_late_delete"], 0)
        self.assertGreaterEqual(coverage["not_judged"], 1)
        self.assertNotIn("v02", coverage["owners"])
        self.assertTrue(any(f.startswith("objects v02:") and "not judged" in f
                            for f in result["findings"]), result["findings"])

    def test_judgeable_series_is_excluded_before_conservation_dispatch(self):
        fixture = test_rg.RGConserved()
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        h = fixture.history()
        # A real late delete operation, even if refused. Retain the
        # conservation logs and an otherwise conserved series.
        delete = RGHist().op(7 * H, "sv", verb="delete")
        delete.recs[-1]["outcome"] = "refused"
        merge_in(h, delete.recs)
        self.assert_excluded(rg(h), "sv")

    def short_history(self, last_hour):
        case = test_rg.RGIdleVolume()
        h = RGHist().run(
            24, volumes=("v01", "v02"),
            load={"v01": lambda t: 1, "v02": lambda t: 1 if t < 0.25 else 0},
            per_owner={"v02": {"objects": lambda t: 50}}, **case.base,
        )
        last_sample = int(last_hour * H) + 1000
        h.recs = [r for r in h.recs if not (r.get("verb") == "resource_sample"
                  and r.get("volume") == "v02" and r["mono_ns"] > last_sample)]
        delete = RGHist().op(2 * H - 1, "v02", verb="delete")
        delete.recs[-1]["mono_ns"] = last_sample + 1
        merge_in(h, delete.recs)
        return rg(h.end())

    def test_untruncated_short_series_keeps_its_not_judged_note(self):
        self.assert_short_not_judged(self.short_history(2))

    def test_delete_does_not_requalify_a_short_series_or_truncate_an_eligible_one(self):
        # The same pre-delete samples and successful delete, with just the
        # numeric samples inside its span varying the untruncated lifetime.
        self.assert_short_not_judged(self.short_history(2.5))
        self.assert_excluded(self.short_history(4), "v02")
