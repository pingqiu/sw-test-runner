"""Controls of pause_flatness: the cut's guest write pause (BarrierPauseNs - SyncNs, CA5's per-class maximum) is flat
across volume sizes, idle and loaded. Each defect must be caught, its absence must pass, and a class a run did not
measure must be UNKNOWN."""
import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path

import pause_flatness as pf

GIB = 1 << 30
MS = 1000000


def summary(cls, net, sync=300000, visits=4, complete=True, verdict="PASS"):
    """One window's CA5 summary, as cut_attempts.py --write-pause-out writes it."""
    net = int(round(net))
    classes = {cls: {"cuts": 1, "max_pause_minus_sync_ns": net, "max_sync_ns": sync, "max_pause_ns": net + sync,
                     "max_pause_candidate_ops": 0, "max_candidate_visits": visits}} if complete else {}
    return {"check": "CA5", "verdict": verdict, "class": cls, "complete": complete, "budget_ns": 4 * MS, "classes": classes}


def run_of(size_gib, loaded, idle, **kw):
    return (size_gib * GIB, [summary("loaded", loaded, **kw), summary("idle", idle, **kw)])


def verdicts(v):
    return {k: x[0] for k, x in v.items()}


class Flatness(unittest.TestCase):
    def test_the_tolerance_is_fixed(self):
        self.assertEqual(pf.FLAT_TOLERANCE_NS, 500000)

    def test_growth_from_1_to_2_85_ms_fails(self):
        _, v = pf.run([run_of(64, 1.0 * MS, 1.0 * MS), run_of(256, 2.85 * MS, 1.1 * MS)])
        self.assertEqual(verdicts(v), {"loaded": "FAIL", "idle": "PASS"})
        self.assertIn("1000000 ns at 64 GiB -> 2850000 ns at 256 GiB: +1850000 ns > 500000 ns", v["loaded"][1][0])

    def test_growth_from_1_to_1_3_ms_passes(self):
        _, v = pf.run([run_of(64, 1.0 * MS, 1.0 * MS), run_of(256, 1.3 * MS, 1.3 * MS)])
        self.assertEqual(verdicts(v), {"loaded": "PASS", "idle": "PASS"})

    def test_the_boundary(self):
        self.assertEqual(verdicts(pf.run([run_of(64, MS, MS), run_of(256, MS + 500000, MS)])[1])["loaded"], "PASS")
        self.assertEqual(verdicts(pf.run([run_of(64, MS, MS), run_of(256, MS + 500001, MS)])[1])["loaded"], "FAIL")

    def test_the_smallest_and_largest_sizes_are_compared(self):
        # a larger middle row does not decide: the rule compares the end rows (it is printed)
        rows = [run_of(1024, MS, MS), run_of(64, MS, MS), run_of(256, 3 * MS, MS)]
        report, v = pf.run(rows)
        self.assertEqual(verdicts(v), {"loaded": "PASS", "idle": "PASS"})
        self.assertTrue(any("256 GiB" in l and "3000000" in l for l in report), report)

    def test_a_missing_class_is_unknown(self):
        only_loaded = (256 * GIB, [summary("loaded", MS)])
        _, v = pf.run([run_of(64, MS, MS), only_loaded])
        self.assertEqual(verdicts(v), {"loaded": "PASS", "idle": "UNKNOWN"})
        self.assertIn("256 GiB", v["idle"][1][0])

    def test_an_incomplete_window_is_a_missing_class(self):
        rows = [run_of(64, MS, MS), (256 * GIB, [summary("loaded", MS), summary("idle", 0, complete=False, verdict="UNKNOWN")])]
        self.assertEqual(verdicts(pf.run(rows)[1])["idle"], "UNKNOWN")

    def test_one_size_is_no_comparison(self):
        for rows in ([run_of(64, MS, MS)], [run_of(64, MS, MS), run_of(64, MS, MS)]):
            self.assertEqual(set(verdicts(pf.run(rows)[1]).values()), {"UNKNOWN"}, rows)

    def test_a_malformed_summary_is_unknown(self):
        for bad in ({"check": "CA5"}, dict(summary("loaded", MS), classes={"loaded": {"max_pause_minus_sync_ns": -1}}),
                    dict(summary("loaded", MS), check="CA4")):
            _, v = pf.run([run_of(64, MS, MS), (256 * GIB, [bad, summary("idle", MS)])])
            self.assertEqual(set(verdicts(v).values()), {"UNKNOWN"}, bad)

    def test_each_runs_numbers_are_printed(self):
        report, _ = pf.run([run_of(64, MS, MS, visits=16), run_of(256, MS, MS, visits=64)])
        text = "\n".join(report)
        self.assertIn("64 GiB (68719476736 B) loaded: pause-sync 1000000 ns, sync 300000 ns, pause 1300000 ns, "
                      "CandidateVisits 16 (0.25 per GiB)", text)
        self.assertIn("256 GiB (274877906944 B) idle", text)

    def test_a_growing_sync_is_a_finding_not_a_fail(self):
        # the in-pause sync max of a class grows from the smallest size to the largest: a named finding, the verdict
        # stays that of pause minus sync
        rows = [(64 * GIB, [summary("loaded", MS, sync=900000), summary("idle", MS, sync=900000)]),
                (256 * GIB, [summary("loaded", MS, sync=1050000), summary("idle", MS, sync=900000)])]
        _, v = pf.run(rows)
        self.assertEqual(verdicts(v), {"loaded": "PASS", "idle": "PASS"})
        self.assertIn("sync grows with size in loaded: 900000 ns at 64 GiB -> 1050000 ns at 256 GiB", v["loaded"][1])
        # flat or falling sync: no such line
        self.assertFalse([f for f in v["idle"][1] if "sync grows" in f], v["idle"])
        falling = [(64 * GIB, [summary("loaded", MS, sync=1050000), summary("idle", MS)]),
                   (256 * GIB, [summary("loaded", MS, sync=900000), summary("idle", MS)])]
        _, v = pf.run(falling)
        self.assertFalse([f for k in v for f in v[k][1] if "sync grows" in f], v)
        # beside a FAIL the line is still given, and the FAIL stays
        grown = [(64 * GIB, [summary("loaded", MS, sync=900000), summary("idle", MS)]),
                 (256 * GIB, [summary("loaded", 3 * MS, sync=1000000), summary("idle", MS)])]
        _, v = pf.run(grown)
        self.assertEqual(v["loaded"][0], "FAIL")
        self.assertIn("sync grows with size in loaded: 900000 ns at 64 GiB -> 1000000 ns at 256 GiB", v["loaded"][1])

    def test_the_command_line(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            def write(name, s):
                (d / name).write_text(json.dumps(s), encoding="utf-8")
                return str(d / name)
            small = ["--run", str(64 * GIB), write("a", summary("loaded", MS)), write("b", summary("idle", MS))]
            flat = ["--run", str(256 * GIB), write("c", summary("loaded", 1.3 * MS)), write("d", summary("idle", MS))]
            grown = ["--run", str(256 * GIB), write("e", summary("loaded", 2.85 * MS)), write("f", summary("idle", MS))]
            with contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(pf.main(small + flat), 0)
            self.assertIn("loaded PASS", out.getvalue())
            with contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(pf.main(small + grown), 1)
            self.assertIn("loaded FAIL", out.getvalue())
            with contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(pf.main(small + ["--run", str(256 * GIB), str(d / "absent.json")]), 1)
            self.assertIn("UNKNOWN", out.getvalue())


if __name__ == "__main__":
    unittest.main()
