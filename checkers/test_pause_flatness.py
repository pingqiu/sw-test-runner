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


def summary(cls, net, sync=300000, visits=4, complete=True, verdict="PASS", run=None):
    """One window's CA5 summary, as cut_attempts.py --write-pause-out writes it (run: its --history/--build block)."""
    net = int(round(net))
    classes = {cls: {"cuts": 1, "max_pause_minus_sync_ns": net, "max_sync_ns": sync, "max_pause_ns": net + sync,
                     "max_pause_candidate_ops": 0, "max_candidate_visits": visits}} if complete else {}
    s = {"check": "CA5", "verdict": verdict, "class": cls, "complete": complete, "budget_ns": 4 * MS, "classes": classes}
    if run is not None:
        s["run"] = run
    return s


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



def incomplete(cls):
    return summary(cls, 0, complete=False, verdict="UNKNOWN")


class IncompleteWindows(unittest.TestCase):
    """A window that did not read every cut may hold the largest pause: its class is UNKNOWN in every run it is in,
    unless the growth already measured proves a FAIL that no unread window can undo."""

    def test_an_incomplete_twin_of_a_measured_class_is_unknown(self):
        rows = [run_of(64, MS, MS), (256 * GIB, [summary("loaded", MS), incomplete("loaded"), summary("idle", MS)])]
        _, v = pf.run(rows)
        self.assertEqual(verdicts(v), {"loaded": "UNKNOWN", "idle": "PASS"})
        self.assertIn("incomplete", v["loaded"][1][0])
        with tempfile.TemporaryDirectory() as d:
            files = []
            for i, x in enumerate([summary("loaded", MS), summary("idle", MS), summary("loaded", MS), incomplete("loaded"), summary("idle", MS)]):
                (Path(d) / str(i)).write_text(json.dumps(x), encoding="utf-8")
                files.append(str(Path(d) / str(i)))
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(pf.main(["--run", str(64 * GIB)] + files[:2] + ["--run", str(256 * GIB)] + files[2:]), 1)

    def test_a_measured_growth_still_fails_beside_an_unread_window_at_the_largest_size(self):
        # an unread window at the largest size can only raise that size's value: the measured growth is a proven FAIL
        rows = [run_of(64, MS, MS), (256 * GIB, [summary("loaded", 3 * MS), incomplete("loaded"), summary("idle", MS)])]
        self.assertEqual(verdicts(pf.run(rows)[1])["loaded"], "FAIL")

    def test_an_unread_window_at_the_smallest_size_leaves_the_growth_unproven(self):
        # there it may hold a larger smallest-size value, which would shrink the growth
        rows = [(64 * GIB, [summary("loaded", MS), incomplete("loaded"), summary("idle", MS)]), run_of(256, 3 * MS, MS)]
        self.assertEqual(verdicts(pf.run(rows)[1])["loaded"], "UNKNOWN")

    def test_an_unread_window_of_no_class_makes_every_class_unknown(self):
        unread = {"check": "CA5", "verdict": "UNKNOWN", "class": None, "complete": False, "budget_ns": 4 * MS, "classes": {}, "cuts": []}
        rows = [run_of(64, MS, MS), (256 * GIB, [summary("loaded", MS), summary("idle", MS), unread])]
        self.assertEqual(verdicts(pf.run(rows)[1]), {"loaded": "UNKNOWN", "idle": "UNKNOWN"})


SHA_A = "a" * 40
SHA_B = "b" * 40


def run_block(size_gib, product=SHA_A, dirty=0, size=None):
    return {"volume": "src", "size_bytes": size if size is not None else size_gib * GIB, "product": product,
            "product_dirty": dirty, "errors": []}


def run_dir(root, name, size_gib, loaded=MS, idle=MS, tgt_run=None, **kw):
    """A run's artifacts: its two first snapshots' summaries, each with the run's recorded size and product."""
    art = Path(root) / name / "artifacts"
    art.mkdir(parents=True)
    src_run = run_block(size_gib, **kw)
    (art / "src.first.pause.json").write_text(json.dumps(summary("loaded", loaded, run=src_run)), encoding="utf-8")
    (art / "tgt.first.pause.json").write_text(json.dumps(summary("idle", idle, run=tgt_run if tgt_run is not None else dict(src_run, volume="tgt"))),
                                               encoding="utf-8")
    return str(Path(root) / name)


class Row1Gate(unittest.TestCase):
    """--row1-gate: the cohort is bound to each run's own records (the size its history says the source was created at,
    the product its build receipt names): exactly 64, 256 and 1024 GiB, one clean product build across them."""

    def gate(self, *dirs):
        with contextlib.redirect_stdout(io.StringIO()) as out:
            rc = pf.main(["--row1-gate"] + list(dirs))
        return rc, out.getvalue()

    def test_three_sizes_of_one_build_pass(self):
        with tempfile.TemporaryDirectory() as d:
            rc, out = self.gate(run_dir(d, "a", 64), run_dir(d, "b", 256), run_dir(d, "c", 1024))
            self.assertEqual(rc, 0, out)
            self.assertIn("cohort PASS", out)
            self.assertIn("loaded PASS", out)
            # the run's artifacts directory itself is accepted as well
            rc, _ = self.gate(str(Path(d) / "a" / "artifacts"), str(Path(d) / "b"), str(Path(d) / "c"))
            self.assertEqual(rc, 0)

    def test_mixed_builds_fail(self):
        with tempfile.TemporaryDirectory() as d:
            rc, out = self.gate(run_dir(d, "a", 64), run_dir(d, "b", 256, product=SHA_B), run_dir(d, "c", 1024))
            self.assertEqual(rc, 1)
            self.assertIn("cohort FAIL", out)
            self.assertIn(SHA_B[:12], out)

    def test_a_relabelled_size_fails(self):
        # the directory says 1024 GiB, the run's own records say 256 GiB: the records decide, and the cohort has no
        # 1024 GiB run and two 256 GiB ones
        with tempfile.TemporaryDirectory() as d:
            rc, out = self.gate(run_dir(d, "run64", 64), run_dir(d, "run256", 256), run_dir(d, "run1024", 256))
            self.assertEqual(rc, 1)
            self.assertIn("cohort FAIL", out)
            self.assertIn("256 GiB twice", out)

    def test_missing_256_is_unknown(self):
        with tempfile.TemporaryDirectory() as d:
            rc, out = self.gate(run_dir(d, "a", 64), run_dir(d, "c", 1024))
            self.assertEqual(rc, 1)
            self.assertIn("cohort UNKNOWN", out)
            self.assertIn("no 256 GiB run", out)

    def test_a_size_outside_the_row_fails(self):
        with tempfile.TemporaryDirectory() as d:
            rc, out = self.gate(run_dir(d, "a", 64), run_dir(d, "b", 256), run_dir(d, "c", 1024), run_dir(d, "e", 512))
            self.assertEqual(rc, 1)
            self.assertIn("cohort FAIL", out)

    def test_a_run_without_its_records_is_unknown(self):
        with tempfile.TemporaryDirectory() as d:
            for name, kw in (("no size", dict(size=0)), ("no product", dict(product=None)), ("a dirty build", dict(dirty=2))):
                sub = Path(d) / name.replace(" ", "-")
                rc, out = self.gate(run_dir(sub, "a", 64), run_dir(sub, "b", 256, **kw), run_dir(sub, "c", 1024))
                self.assertEqual(rc, 1, name)
                self.assertIn("cohort UNKNOWN", out, name)
            sub = Path(d) / "no-block"
            a = run_dir(sub, "a", 64)
            (Path(a) / "artifacts" / "src.first.pause.json").write_text(json.dumps(summary("loaded", MS)), encoding="utf-8")
            rc, out = self.gate(a, run_dir(sub, "b", 256), run_dir(sub, "c", 1024))
            self.assertIn("cohort UNKNOWN", out)
            rc, out = self.gate(str(Path(d) / "absent"), run_dir(sub, "b2", 256), run_dir(sub, "c2", 1024))
            self.assertIn("cohort UNKNOWN", out)

    def test_one_runs_summaries_must_agree(self):
        with tempfile.TemporaryDirectory() as d:
            b = run_dir(d, "b", 256, tgt_run=run_block(1024, product=SHA_A))
            rc, out = self.gate(run_dir(d, "a", 64), b, run_dir(d, "c", 1024))
            self.assertEqual(rc, 1)
            self.assertIn("cohort UNKNOWN", out)

    def test_flatness_is_judged_from_64_to_1024(self):
        with tempfile.TemporaryDirectory() as d:
            rc, out = self.gate(run_dir(d, "a", 64), run_dir(d, "b", 256, loaded=1.4 * MS), run_dir(d, "c", 1024, loaded=2.85 * MS))
            self.assertEqual(rc, 1)
            self.assertIn("cohort PASS", out)
            self.assertIn("loaded FAIL", out)

    def test_the_generic_mode_refuses_a_label_its_records_contradict(self):
        with tempfile.TemporaryDirectory() as d:
            a, b = run_dir(d, "a", 64), run_dir(d, "b", 256)
            arts = lambda r: [str(Path(r) / "artifacts" / n) for n in ("src.first.pause.json", "tgt.first.pause.json")]
            with contextlib.redirect_stdout(io.StringIO()) as out:
                rc = pf.main(["--run", str(64 * GIB)] + arts(a) + ["--run", str(1024 * GIB)] + arts(b))
            self.assertEqual(rc, 1)
            self.assertIn("cohort FAIL", out.getvalue())
            with contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(pf.main(["--run", str(64 * GIB)] + arts(a) + ["--run", str(256 * GIB)] + arts(b)), 0, out.getvalue())



def calibration(p99_ns, n=50, max_ns=None):
    """A run's flush calibration, as scenarios/v3block/flush-calibration.sh writes it: n timed 1 MiB O_DIRECT writes
    with fdatasync; its p99 (nearest rank) is p99_ns."""
    k = (n * 99 + 99) // 100  # the p99's rank
    samples = [p99_ns // 2] * (k - 1) + [p99_ns] * (n - k + 1)
    if max_ns is not None:
        samples[-1] = max_ns
    return {"check": "flush-calibration", "n": n, "block_bytes": 1 << 20, "dir": ROOT_DIR, "path": ROOT_DIR + "/flushcal",
            "st_dev": 2049, "device": "/dev/x", "p50_ns": sorted(samples)[(n * 50 + 99) // 100 - 1],
            "p99_ns": sorted(samples)[k - 1], "max_ns": max(samples), "samples_ns": samples, "samples_from": "dd"}


ROOT_DIR = "/w/vol/a-src"  # the source holder's durable root


def durable_root(path=ROOT_DIR, st_dev=2049, device="/dev/x"):
    """The identity of a holder's durable root, as flush-calibration.sh --identify-only records it after the start."""
    return {"check": "durable-root", "path": path, "st_dev": st_dev, "device": device}


def sync_rows(lo_sync, hi_sync, idle_lo=710000, idle_hi=820000, cal=(None, None)):
    """64 and 256 GiB runs whose pause minus sync is flat; the loaded sync max lo_sync -> hi_sync, idle as measured;
    cal: each run's calibration p99 (None: the run has none)."""
    rows = [(64 * GIB, [summary("loaded", MS, sync=lo_sync), summary("idle", MS, sync=idle_lo)]),
            (256 * GIB, [summary("loaded", MS, sync=hi_sync), summary("idle", MS, sync=idle_hi)])]
    for (_, sums), c in zip(rows, cal):
        if c is not None:
            sums.append(calibration(c) if isinstance(c, int) else c)
            sums.append(durable_root())  # the holder's root, on the calibrated filesystem
    return rows


class SyncFlatness(unittest.TestCase):
    """--sync-flat (the rerun after the bounded pre-barrier sync): the in-pause sync max of a class growing from the
    smallest size to the largest is judged in a check "<class>-sync". With every run calibrated (its device's measured
    p99 flush of 1 MiB), a growth above the largest p99 + IDLE_SYNC_SPREAD_NS is a FAIL; without, a growth above
    SYNC_FLAT_TOLERANCE_NS is UNKNOWN, never FAIL (a slower device flushes a legal 1 MiB tail in more). The default
    mode is unchanged."""

    def test_the_constants(self):
        self.assertEqual((pf.SYNC_FLAT_TOLERANCE_NS, pf.IDLE_SYNC_SPREAD_NS), (1000000, 110000))

    def test_the_measured_growth_fails_on_a_calibrated_cohort(self):
        # the loaded first cut before the fix: 0.12 ms at 64 GiB, 4.75 ms at 256 GiB; a device flushing 1 MiB in 0.3 ms
        _, v = pf.run(sync_rows(120000, 4750000, cal=(300000, 300000)), sync_flat=True)
        self.assertEqual(verdicts(v), {"loaded": "PASS", "idle": "PASS", "loaded-sync": "FAIL", "idle-sync": "PASS"})
        self.assertIn("120000 ns at 64 GiB -> 4750000 ns at 256 GiB: +4630000 ns > 410000 ns", v["loaded-sync"][1][0])
        self.assertIn("calibrated", v["loaded-sync"][1][0])

    def test_a_growth_within_the_calibrated_tolerance_passes(self):
        # p99 0.9 ms: the tolerance is 1.01 ms, a 1.0 ms growth passes
        _, v = pf.run(sync_rows(100000, 1100000, cal=(900000, 900000)), sync_flat=True)
        self.assertEqual(verdicts(v)["loaded-sync"], "PASS", v["loaded-sync"])
        self.assertIn("<= 1010000 ns", v["loaded-sync"][1][0])

    def test_the_same_growth_with_p99_0_8_ms_fails(self):
        # the tolerance is p99 + 0.11 ms = 0.91 ms: a 1.0 ms growth is above it
        self.assertEqual(verdicts(pf.run(sync_rows(100000, 1100000, cal=(800000, 800000)), sync_flat=True)[1])["loaded-sync"], "FAIL")

    def test_a_growth_over_a_fast_devices_tolerance_fails(self):
        # p99 0.5 ms: the tolerance is 0.61 ms, a 1.0 ms growth fails
        _, v = pf.run(sync_rows(100000, 1100000, cal=(500000, 500000)), sync_flat=True)
        self.assertEqual(verdicts(v)["loaded-sync"], "FAIL", v["loaded-sync"])
        self.assertIn("> 610000 ns", v["loaded-sync"][1][0])

    def test_the_largest_p99_of_the_cohort_counts(self):
        # p99 0.5 and 0.95 ms: the tolerance is 1.06 ms, a 1.0 ms growth passes
        self.assertEqual(verdicts(pf.run(sync_rows(100000, 1100000, cal=(500000, 950000)), sync_flat=True)[1])["loaded-sync"], "PASS")

    def test_uncalibrated_growth_over_1_ms_is_unknown(self):
        _, v = pf.run(sync_rows(100000, 1600000), sync_flat=True)
        self.assertEqual(verdicts(v)["loaded-sync"], "UNKNOWN", v["loaded-sync"])
        self.assertIn("no flush calibration", v["loaded-sync"][1][0])
        # and within 1 ms it passes uncalibrated
        self.assertEqual(verdicts(pf.run(sync_rows(100000, 1100000), sync_flat=True)[1])["loaded-sync"], "PASS")
        self.assertEqual(verdicts(pf.run(sync_rows(100000, 1100001), sync_flat=True)[1])["loaded-sync"], "UNKNOWN")

    def test_one_run_missing_its_calibration_is_uncalibrated(self):
        for cal in ((500000, None), (None, 500000)):
            _, v = pf.run(sync_rows(100000, 1600000, cal=cal), sync_flat=True)
            self.assertEqual(verdicts(v)["loaded-sync"], "UNKNOWN", (cal, v["loaded-sync"]))

    def test_an_invalid_calibration_is_none(self):
        for name, bad in (("too few runs", calibration(500000, n=10)),
                          ("a p99 its samples do not give", dict(calibration(500000), p99_ns=100)),
                          ("no samples", {k: x for k, x in calibration(500000).items() if k != "samples_ns"}),
                          ("a sample that is not a positive integer", dict(calibration(500000), samples_ns=[0] * 50))):
            _, v = pf.run(sync_rows(100000, 1600000, cal=(bad, 500000)), sync_flat=True)
            self.assertEqual(verdicts(v)["loaded-sync"], "UNKNOWN", (name, v["loaded-sync"]))

    def test_a_flat_sync_passes(self):
        _, v = pf.run(sync_rows(120000, 140000), sync_flat=True)
        self.assertEqual(set(verdicts(v).values()), {"PASS"}, v)

    def test_the_default_mode_keeps_the_finding(self):
        _, v = pf.run(sync_rows(120000, 4750000, cal=(300000, 300000)))
        self.assertEqual(verdicts(v), {"loaded": "PASS", "idle": "PASS"})
        self.assertTrue(any("sync grows with size in loaded" in f for f in v["loaded"][1]))

    def test_an_unread_window_leaves_the_sync_check_unknown(self):
        # both runs calibrated and bound to their durable roots: the complete twin FAILs on the measured growth, so
        # only the incomplete window turns it UNKNOWN
        def rows(unread):
            return [(64 * GIB, [summary("loaded", MS, sync=120000)] + ([incomplete("loaded")] if unread else []) +
                     [summary("idle", MS), calibration(300000), durable_root()]),
                    (256 * GIB, [summary("loaded", MS, sync=4750000), summary("idle", MS), calibration(300000), durable_root()])]
        self.assertEqual(verdicts(pf.run(rows(False), sync_flat=True)[1])["loaded-sync"], "FAIL")
        self.assertEqual(verdicts(pf.run(rows(True), sync_flat=True)[1])["loaded-sync"], "UNKNOWN")
        rows = [run_of(64, MS, MS), (256 * GIB, [summary("idle", MS)])]
        self.assertEqual(verdicts(pf.run(rows, sync_flat=True)[1])["loaded-sync"], "UNKNOWN")

    def test_the_command_line_and_the_gate(self):
        with tempfile.TemporaryDirectory() as d:
            files = []
            for i, x in enumerate([summary("loaded", MS, sync=120000), summary("idle", MS), calibration(300000), durable_root(),
                                   summary("loaded", MS, sync=4750000), summary("idle", MS), calibration(300000), durable_root()]):
                (Path(d) / str(i)).write_text(json.dumps(x), encoding="utf-8")
                files.append(str(Path(d) / str(i)))
            argv = ["--run", str(64 * GIB)] + files[:4] + ["--run", str(256 * GIB)] + files[4:]
            with contextlib.redirect_stdout(io.StringIO()):
                self.assertEqual(pf.main(argv), 0)
            with contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(pf.main(argv + ["--sync-flat"]), 1)
            self.assertIn("loaded-sync FAIL", out.getvalue())
            # the gate reads each run's calibration from its artifacts (flush-calibration.json)
            g = Path(d) / "g"
            dirs = [run_dir(g, n, size) for n, size in (("a", 64), ("b", 256), ("c", 1024))]
            art = lambda r: Path(r) / "artifacts"
            for r, sync in zip(dirs, (120000, 200000, 4750000)):
                x = json.loads((art(r) / "src.first.pause.json").read_text(encoding="utf-8"))
                x["classes"]["loaded"]["max_sync_ns"] = sync
                (art(r) / "src.first.pause.json").write_text(json.dumps(x), encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(pf.main(["--row1-gate"] + dirs + ["--sync-flat"]), 1)
            self.assertIn("loaded-sync UNKNOWN", out.getvalue())  # uncalibrated: a 4.63 ms growth is not judged
            for r in dirs:
                (art(r) / "flush-calibration.json").write_text(json.dumps(calibration(300000)), encoding="utf-8")
                (art(r) / "durable-root.src.json").write_text(json.dumps(durable_root()), encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()) as out:
                self.assertEqual(pf.main(["--row1-gate"] + dirs + ["--sync-flat"]), 1)
            self.assertIn("loaded-sync FAIL", out.getvalue())
            self.assertIn("idle-sync PASS", out.getvalue())
            self.assertIn("cohort PASS", out.getvalue())



def bound_rows(cal_src, roots, lo=100000, hi=1200000, p99=500000):
    """64 and 256 GiB runs, the 256 GiB one calibrated with p99 0.5 ms; the 64 GiB run's calibration is cal_src (a
    dict or None) and its durable-root records roots. The loaded sync grows by 1.1 ms: FAIL when both runs are bound
    (tolerance 0.61 ms), UNKNOWN when the 64 GiB run is not (uncalibrated, over 1 ms)."""
    rows = sync_rows(lo, hi, cal=(None, p99))
    rows[0][1].extend(([cal_src] if cal_src is not None else []) + list(roots))
    return rows


class CalibrationBinding(unittest.TestCase):
    """A calibration counts only for the filesystem the run's WAL is on: the run records each holder's durable root
    identity after its start (path, st_dev, device), and the calibration (made in the source holder's durable root)
    must be on that filesystem for every root, its directory one of them. And it measured 1 MiB writes."""

    def judged(self, rows):
        return verdicts(pf.run(rows, sync_flat=True)[1])["loaded-sync"]

    def test_the_same_root_is_accepted(self):
        self.assertEqual(self.judged(bound_rows(calibration(500000), [durable_root()])), "FAIL")
        # a second holder's root (the target's) on the same filesystem keeps it bound
        self.assertEqual(self.judged(bound_rows(calibration(500000), [durable_root(), durable_root(path="/w/vol/a-tgt")])), "FAIL")

    def test_a_root_on_another_filesystem_is_not(self):
        for name, roots in (("another st_dev", [durable_root(st_dev=2050)]),
                            ("another device", [durable_root(device="/dev/y")]),
                            ("the target's root elsewhere", [durable_root(), durable_root(path="/mnt/b/a-tgt", st_dev=2050, device="/dev/y")])):
            _, v = pf.run(bound_rows(calibration(500000), roots), sync_flat=True)
            self.assertEqual(verdicts(v)["loaded-sync"], "UNKNOWN", (name, v["loaded-sync"]))

    def test_an_overridden_root_is_not(self):
        # the calibration measured a directory that is not a holder's durable root of the run
        self.assertEqual(self.judged(bound_rows(calibration(500000), [durable_root(path="/srv/other/a-src")])), "UNKNOWN")
        c = dict(calibration(500000), dir="/w/io", path="/w/io/flushcal")
        self.assertEqual(self.judged(bound_rows(c, [durable_root()])), "UNKNOWN")

    def test_no_recorded_root_is_unbound(self):
        self.assertEqual(self.judged(bound_rows(calibration(500000), [])), "UNKNOWN")
        # and the report names why: no durable root was identified (not a mismatch of one)
        report, _ = pf.run(bound_rows(calibration(500000), []), sync_flat=True)
        self.assertTrue(any("64 GiB" in l and "identified no durable root" in l for l in report), report)
        for k in ("st_dev", "device", "dir"):
            c = {x: y for x, y in calibration(500000).items() if x != k}
            self.assertEqual(self.judged(bound_rows(c, [durable_root()])), "UNKNOWN", k)

    def test_the_block_must_be_1_mib(self):
        for name, c in (("4096", dict(calibration(500000), block_bytes=4096)),
                        ("missing", {x: y for x, y in calibration(500000).items() if x != "block_bytes"})):
            self.assertEqual(self.judged(bound_rows(c, [durable_root()])), "UNKNOWN", name)
        self.assertEqual(pf.CALIBRATION_BLOCK_BYTES, 1 << 20)

    def test_the_reason_is_reported(self):
        report, _ = pf.run(bound_rows(calibration(500000), [durable_root(st_dev=2050)]), sync_flat=True)
        self.assertTrue(any("64 GiB" in l and "not on the durable root's filesystem" in l for l in report), report)



class GateIdentityRecords(unittest.TestCase):
    """--row1-gate reads each run's durable-root.*.json: one that does not read, or is not a durable-root identity,
    leaves that run's filesystem unknown, so the run is uncalibrated, whatever its other records say."""

    def gate(self, tgt_text):
        """64, 256 and 1024 GiB runs of one build, each calibrated (p99 0.5 ms) with a matching source root; the 256 GiB
        run's target root file is tgt_text (None: none written). The loaded sync grows 1.1 ms from 64 to 1024 GiB."""
        with tempfile.TemporaryDirectory() as d:
            dirs = []
            for n, size, sync in (("a", 64, 100000), ("b", 256, 100000), ("c", 1024, 1200000)):
                r = run_dir(d, n, size)
                art = Path(r) / "artifacts"
                x = json.loads((art / "src.first.pause.json").read_text(encoding="utf-8"))
                x["classes"]["loaded"]["max_sync_ns"] = sync
                (art / "src.first.pause.json").write_text(json.dumps(x), encoding="utf-8")
                (art / "flush-calibration.json").write_text(json.dumps(calibration(500000)), encoding="utf-8")
                (art / "durable-root.src.json").write_text(json.dumps(durable_root()), encoding="utf-8")
                if n == "b" and tgt_text is not None:
                    (art / "durable-root.tgt.json").write_text(tgt_text, encoding="utf-8")
                dirs.append(r)
            with contextlib.redirect_stdout(io.StringIO()) as out:
                rc = pf.main(["--row1-gate"] + dirs + ["--sync-flat"])
            text = out.getvalue()
            v = [l.split(":")[0] for l in text.splitlines() if l.startswith("loaded-sync ")]
            return rc, v[0] if v else None, text

    def test_a_readable_matching_target_keeps_the_calibration(self):
        for tgt in (None, json.dumps(durable_root(path="/w/vol/a-tgt"))):
            rc, v, text = self.gate(tgt)
            self.assertEqual((rc, v), (1, "loaded-sync FAIL"), text)

    def test_a_target_on_another_filesystem_is_unknown(self):
        rc, v, text = self.gate(json.dumps(durable_root(path="/mnt/b/a-tgt", st_dev=2050, device="/dev/y")))
        self.assertEqual((rc, v), (1, "loaded-sync UNKNOWN"), text)

    def test_an_unreadable_or_corrupt_target_makes_the_run_uncalibrated(self):
        for name, tgt in (("not JSON", "{not json"), ("an empty object", "{}"), ("another record", json.dumps({"check": "flush-calibration"})),
                          ("a list", "[1]"), ("no st_dev", json.dumps({"check": "durable-root", "path": "/w/vol/a-tgt", "device": "/dev/x"})),
                          ("no path", json.dumps({"check": "durable-root", "st_dev": 2049, "device": "/dev/x"}))):
            rc, v, text = self.gate(tgt)
            self.assertEqual((rc, v), (1, "loaded-sync UNKNOWN"), (name, text))
            self.assertIn("256 GiB", [l for l in text.splitlines() if l.startswith("loaded-sync ")][0], name)

    def test_the_run_mode_too(self):
        # --run: a durable-root record among a run's files that is not a whole identity unbinds its calibration
        with tempfile.TemporaryDirectory() as d:
            def files(name, root):
                out = []
                for i, x in enumerate([summary("loaded", MS, sync=100000 if name == "a" else 1200000), summary("idle", MS), calibration(500000),
                                       durable_root(), root]):
                    f = Path(d) / ("%s%d" % (name, i))
                    f.write_text(json.dumps(x), encoding="utf-8")
                    out.append(str(f))
                return out
            good = durable_root(path="/w/vol/a-tgt")
            bad = {"check": "durable-root", "path": "/w/vol/a-tgt"}
            for root, want in ((good, "loaded-sync FAIL"), (bad, "loaded-sync UNKNOWN")):
                argv = ["--run", str(64 * GIB)] + files("a", good) + ["--run", str(256 * GIB)] + files("b", root) + ["--sync-flat"]
                with contextlib.redirect_stdout(io.StringIO()) as out:
                    self.assertEqual(pf.main(argv), 1)
                self.assertIn(want, out.getvalue(), root)


class Release(unittest.TestCase):
    """The barrier's release (CA5's max_barrier_release_ns, outside the guest pause) is printed beside each run's
    numbers with pause + release, informational only: no verdict reads it, and a summary without it (an older build)
    prints "not reported", never 0."""

    def with_release(self, rows, release):
        out = []
        for size, sums in rows:
            ss = []
            for s in sums:
                s = json.loads(json.dumps(s))
                for m in s["classes"].values():
                    if release is not None:
                        m["max_barrier_release_ns"] = release
                        m["max_pause_plus_release_ns"] = m["max_pause_ns"] + release
                ss.append(s)
            out.append((size, ss))
        return out

    def test_release_printed_beside_the_figures(self):
        rows = self.with_release([run_of(64, MS, MS), run_of(256, MS, MS)], 250000)
        report, _ = pf.run(rows)
        line = next(l for l in report if l.startswith("64 GiB") and " loaded:" in l)
        self.assertIn("release 250000 ns", line)
        self.assertIn("pause+release %d ns" % (MS + 300000 + 250000), line)

    def test_absent_release_is_not_reported(self):
        report, _ = pf.run([run_of(64, MS, MS), run_of(256, MS, MS)])
        line = next(l for l in report if l.startswith("64 GiB") and " loaded:" in l)
        self.assertIn("release not reported", line)

    def test_the_verdicts_are_the_same_with_and_without_release(self):
        for rows in ([run_of(64, MS, MS), run_of(256, 2.85 * MS, 1.1 * MS)], [run_of(64, MS, MS), run_of(256, 1.3 * MS, MS)],
                     [run_of(64, MS, MS)]):
            base = pf.run(rows)[1]
            for release in (0, 5 * MS, 100 * MS):
                self.assertEqual(pf.run(self.with_release(rows, release))[1], base, release)
            bad = self.with_release(rows, 1)
            for _, sums in bad:
                for s in sums:
                    for m in s["classes"].values():
                        m["max_barrier_release_ns"] = "x"
            self.assertEqual(pf.run(bad)[1], base)

    def test_a_window_without_release_makes_the_run_not_reported(self):
        a = self.with_release([run_of(64, MS, MS)], 250000)[0][1]
        b = [summary("loaded", MS), summary("idle", MS)]
        report, _ = pf.run([(64 * GIB, a + b), run_of(256, MS, MS)])
        line = next(l for l in report if l.startswith("64 GiB") and " loaded:" in l)
        self.assertIn("release not reported", line)

    @staticmethod
    def line_of(report, size, cls):
        return next(l for l in report if l.startswith("%d GiB" % size) and " %s: pause-sync" % cls in l)

    @staticmethod
    def old_part(line):
        """The line's figures before the release ones: pause-sync, sync, pause, CandidateVisits."""
        return line.split(", release")[0]

    def test_an_incomplete_window_of_the_class_makes_release_not_reported(self):
        # 64 GiB: complete loaded and idle windows with release, and one incomplete loaded window (it may hold the
        # largest release): loaded's release maxima are not reported, with the count; idle's stay numeric.
        rows = self.with_release([run_of(64, MS, MS), run_of(256, MS, MS)], 250000)
        mixed = [(rows[0][0], rows[0][1] + [incomplete("loaded")]), rows[1]]
        report, v = pf.run(mixed)
        loaded = self.line_of(report, 64, "loaded")
        self.assertIn("release not reported (1 incomplete loaded window: not every cut read)", loaded)
        self.assertNotIn("250000", loaded)
        self.assertIn("release 250000 ns", self.line_of(report, 64, "idle"))
        self.assertIn("release 250000 ns", self.line_of(report, 256, "loaded"))
        # the old figures and the verdicts are exactly those without any release field
        bare = [(rows[0][0], [summary("loaded", MS), summary("idle", MS), incomplete("loaded")]), run_of(256, MS, MS)]
        report0, v0 = pf.run(bare)
        self.assertEqual(v, v0)
        self.assertEqual(self.old_part(loaded), self.old_part(self.line_of(report0, 64, "loaded")))
        self.assertEqual([l for l in report if ", release" not in l], [l for l in report0 if ", release" not in l])

    def test_two_incomplete_windows_are_counted(self):
        rows = self.with_release([run_of(64, MS, MS), run_of(256, MS, MS)], 250000)
        report, _ = pf.run([(rows[0][0], rows[0][1] + [incomplete("idle"), incomplete("idle")]), rows[1]])
        self.assertIn("release not reported (2 incomplete idle windows: not every cut read)", self.line_of(report, 64, "idle"))

    def test_an_unknown_class_window_makes_both_classes_not_reported(self):
        rows = self.with_release([run_of(64, MS, MS), run_of(256, MS, MS)], 250000)
        unknown = summary("loaded", 0, complete=False, verdict="UNKNOWN")
        unknown["class"] = None   # a window whose class is not known counts for every class
        report, v = pf.run([(rows[0][0], rows[0][1] + [unknown]), rows[1]])
        for cls in ("loaded", "idle"):
            self.assertIn("release not reported (1 incomplete %s window" % cls, self.line_of(report, 64, cls))
        bare = [(rows[0][0], [summary("loaded", MS), summary("idle", MS), dict(unknown)]), run_of(256, MS, MS)]
        self.assertEqual(v, pf.run(bare)[1])

    def test_all_complete_windows_keep_release_numeric(self):
        rows = self.with_release([run_of(64, MS, MS), run_of(256, MS, MS)], 250000)
        report, _ = pf.run(rows)
        for size in (64, 256):
            for cls in ("loaded", "idle"):
                self.assertIn("release 250000 ns, pause+release %d ns" % (MS + 300000 + 250000), self.line_of(report, size, cls))


if __name__ == "__main__":
    unittest.main()
