"""Same-tick record order at the RG checker boundary."""

import unittest

import test_rg
from test_rg import H, RGHist, merge_in, rg


class RGIdleRecordOrder(unittest.TestCase):
    def judge(self, records, *, end_h=20, last_h=None):
        case = test_rg.RGIdleVolume()
        h = RGHist().run(
            24, volumes=("v01", "v02"),
            load={"v01": lambda t: 1, "v02": lambda t: 1 if t < 6 else 0},
            per_owner={"v02": {"objects": lambda t: 50}}, **case.base,
        )
        at = end_h * H + 1000
        template = next(r for r in h.recs if r.get("verb") == "resource_sample"
                        and r.get("volume") == "v02")
        extra = RGHist()
        custom_times = set()
        open_seq = None
        for kind, offset, value in records:
            t = at + offset
            if kind == "sample":
                custom_times.add(t)
                extra._add(dict(template, mono_ns=t, result=dict(template["result"], objects=value)))
            elif kind == "invoke":
                extra._add({"kind": "invoke", "client": "gen", "op": "Volume." + value.title(),
                            "verb": value, "volume": "v02", "mono_ns": t})
                open_seq = extra.recs[-1]["seq"]
            else:
                inv = next(r for r in extra.recs if r["seq"] == open_seq)
                extra._add({"kind": "complete", "client": "gen", "op": inv["op"], "verb": inv["verb"],
                            "volume": "v02", "of": open_seq, "mono_ns": t, "outcome": "ok"})
        limit = (last_h if last_h is not None else end_h) * H + 1000
        h.recs = [r for r in h.recs if not (r.get("verb") == "resource_sample"
                  and r.get("volume") == "v02" and (r["mono_ns"] > limit or r["mono_ns"] in custom_times))]
        merge_in(h, extra.recs)
        result = rg(h.end())
        return result["verdict"], case.objects_v02(result).get("idle")

    def test_before_invoke_value_is_kept_when_during_value_is_lower(self):
        verdict, idle = self.judge([
            ("sample", 0, 51), ("invoke", 0, "delete"),
            ("sample", 0, 50), ("complete", 1, None),
        ])
        self.assertEqual((verdict, idle and idle["last"]), ("FAIL", 51))

    def test_sample_before_completion_at_its_tick_is_during(self):
        verdict, idle = self.judge([
            ("sample", -1, 50), ("invoke", 0, "delete"),
            ("sample", 1, 900), ("complete", 1, None),
        ])
        self.assertEqual((verdict, idle and idle["last"]), ("PASS", 50))

    def test_sample_after_completion_at_its_tick_disqualifies_delete(self):
        verdict, idle = self.judge([
            ("sample", -1, 50), ("invoke", 0, "delete"),
            ("complete", 1, None), ("sample", 1, 50),
        ])
        self.assertEqual((verdict, idle), ("UNKNOWN", None))

    def test_first_sample_after_operation_completion_is_baseline_even_at_same_tick(self):
        verdict, idle = self.judge([
            ("sample", 6 * H, 80), ("invoke", 6 * H, "write"),
            ("sample", 6 * H, 85), ("sample", 6 * H + 1, 90),
            ("complete", 6 * H + 1, None),
            ("sample", 6 * H + 1, 40), ("sample", 6 * H + 1, 35),
        ], end_h=0, last_h=24)
        self.assertEqual((verdict, idle and idle["baseline"], idle and idle["last"]), ("FAIL", 40, 50))

    def test_both_preinvoke_samples_are_kept_with_last_and_max_in_record_order(self):
        verdict, idle = self.judge([
            ("sample", 0, 70), ("sample", 0, 51), ("invoke", 0, "delete"),
            ("sample", 0, 50), ("complete", 1, None),
        ])
        self.assertEqual((verdict, idle and idle["last"], idle and idle["max"]), ("FAIL", 51, 70))

    def test_open_invoke_same_tick_straddles_sample_only_if_recorded_first(self):
        for before_sample in (True, False):
            with self.subTest(before_sample=before_sample):
                events = [("invoke", 0, "write"), ("sample", 0, 50)]
                verdict, idle = self.judge(events if before_sample else events[::-1], end_h=24)
                self.assertEqual((verdict, idle is not None),
                                 ("UNKNOWN", False) if before_sample else ("PASS", True))
