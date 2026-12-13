"""L-1's exact BUSY exception must never mask another L3 failure."""

import json
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "checkers"))

import overload_judge as oj
from test_overload_judge import BASE, STEP2X, VOLS, BUDGETS, S, MS, Seed, run_seed, safety_pass
from l1_judge import judge_l1, require_latency


def add_drains(seed, missing=None, delay=4 * S, stuck=False):
    old_deletes = {e[3] for e in seed.ev if e[2]["kind"] == "invoke" and e[2]["verb"] == "snapshot_delete"}
    seed.ev = [e for e in seed.ev if e[3] not in old_deletes and e[4] not in old_deletes]
    for step, (lo, hi) in (("baseline", BASE), ("2x", STEP2X)):
        prefix = "snap-" + step
        seed.observe(hi - S, "load_summary", {"step": step, "name_prefix": prefix, "load": "snapshot"})
        if step == missing:
            continue
        seed.observe(hi + S, "drain_start", {"step": step, "name_prefix": prefix, "volumes": list(VOLS)})
        for i, vol in enumerate(VOLS):
            outcome = "refused" if stuck and step == "baseline" else "ok"
            code = {"code": sorted(oj.STUCK_CODES)[0]} if outcome == "refused" else {}
            seed.op(hi + delay + i * MS, "snapshot_delete", vol, MS, outcome, code,
                    args={"name": prefix + "-" + vol}, op="SnapshotRemoval.DeleteSnap")


def add_latency(seed, verbs=("cut", "snapshot"), baseline_count=100, rated_count=1):
    for step, count in ((BASE, baseline_count), (STEP2X, rated_count)):
        for verb in verbs:
            for i in range(count):
                seed.op(step[0] + S + i * MS * 2, verb, "v001", MS)


class CoverageTest(unittest.TestCase):
    def judge(self, step, edit):
        return judge_l1([json.dumps(r) for r in run_seed(edit=edit)], step, BUDGETS, safety=safety_pass)

    def test_later_drain_does_not_settle_baseline(self):
        result = self.judge("baseline", lambda seed: add_drains(seed, missing="baseline"))
        self.assertEqual(result["lines"]["L4"]["verdict"], oj.UNKNOWN)
        self.assertEqual(result["raw_l4"]["verdict"], oj.PASS)

    def test_matching_drain_must_finish_in_window(self):
        for delay, stuck, expected in ((4 * S, False, oj.PASS), (65 * S, False, oj.UNKNOWN),
                                        (4 * S, True, oj.FAIL)):
            with self.subTest(delay=delay, stuck=stuck):
                result = self.judge("baseline", lambda seed: add_drains(seed, delay=delay, stuck=stuck))
                self.assertEqual(result["lines"]["L4"]["verdict"], expected)

    def test_success_cannot_mask_a_stuck_second_name(self):
        cases = (
            ("success only", None, 0, oj.PASS),
            ("same drain", "snap-baseline-second", 10, oj.FAIL),
            ("foreign name", "other-drain-second", 10, oj.PASS),
            ("outside window", "snap-baseline-second", 65, oj.PASS),
        )
        for label, name, delay, expected in cases:
            with self.subTest(label=label):
                def edit(seed):
                    add_drains(seed)
                    if name is not None:
                        seed.op(BASE[1] + delay * S, "snapshot_delete", "v001", MS,
                                "refused", {"code": "delete_intent_stuck"},
                                args={"name": name}, op="SnapshotRemoval.DeleteSnap")
                result = self.judge("baseline", edit)
                self.assertEqual(result["lines"]["L4"]["verdict"], expected)
                self.assertEqual(result["verdict"], expected)

    def test_required_latency_counts_a_snapshot_settled_after_stop(self):
        seed = Seed()
        for verb in ("write", "read", "cut", "snapshot"):
            for i in range(oj.MIN_BASELINE):
                seed.op(BASE[0] + S + i * MS * 2, verb, "v001", MS)
        for verb in ("write", "read", "cut"):
            seed.op(STEP2X[0] + S, verb, "v001", MS)
        args = {"name": "snap", "request": "v001-snap"}
        for attempt, when in ((1, STEP2X[1] - S), (2, STEP2X[1] + S)):
            outcome = "unknown" if attempt == 1 else "ok"
            result = {"code": "no_progress"} if attempt == 1 else {}
            seed.op(when, "snapshot", "v001", MS, outcome, result, {**args, "attempt": attempt})
        recs = seed.records()
        line = require_latency(oj.line(oj.PASS, []), recs, *STEP2X, (recs, BASE))
        self.assertEqual(line["verdict"], oj.PASS, line)

    def test_missing_device_time_does_not_count_toward_required_coverage(self):
        seed = Seed()
        add_latency(seed, verbs=("write", "cut", "snapshot"))
        for i in range(oj.MIN_BASELINE):
            seed.op(BASE[0] + S + i * MS * 2, "read", "v001", MS)
        seed.op(STEP2X[0] + S, "read", "v001", MS, result={"read_ns_unread": "missing clock"})
        recs = seed.records()
        result = require_latency(oj.line(oj.PASS, []), recs, *STEP2X, (recs, BASE))
        self.assertEqual(result["verdict"], oj.UNKNOWN, result)
        self.assertTrue(any("read: 100 usable baseline OK, 0 usable 2x OK" in f
                            for f in result["findings"]), result)

    def test_required_cut_needs_both_latency_series(self):
        for base, rated, expected in ((100, 0, oj.UNKNOWN), (99, 1, oj.UNKNOWN), (100, 1, oj.PASS)):
            with self.subTest(base=base, rated=rated):
                def edit(seed):
                    add_latency(seed, verbs=("snapshot",))
                    add_latency(seed, verbs=("cut",), baseline_count=base, rated_count=rated)
                result = self.judge("2x", edit)
                self.assertEqual(result["lines"]["L3"]["verdict"], expected)


class BusyVerdictTest(unittest.TestCase):
    def run_with(self, *details, latency=15 * MS, missing_reply=False):
        def edit(seed):
            add_drains(seed)
            add_latency(seed)
            for i, detail in enumerate(details):
                seed.op((440 + i) * S, "write", "v001", MS, "refused", {"detail": detail}, args={"lba": 3})
            if missing_reply:
                seed.op(480 * S, "write", "v001", None, args={"lba": 3})

        records = run_seed(lat2x=latency, edit=edit)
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

    def test_busy_preserves_missing_completion_and_latency_failures(self):
        for kw in ({"latency": 22 * MS}, {"missing_reply": True}):
            with self.subTest(**kw):
                result = self.run_with(oj.REGRANT_BUSY, **kw)
                self.assertEqual(result["lines"]["L3"]["verdict"], oj.FAIL)
                self.assertEqual(result["known_issues"]["regrant_writer_busy"]["count"], 1)

    def test_no_busy_preserves_pass(self):
        result = self.run_with()
        self.assertEqual(result["lines"]["L3"]["verdict"], oj.PASS)
        self.assertEqual(result["known_issues"]["regrant_writer_busy"]["count"], 0)


if __name__ == "__main__":
    unittest.main()
