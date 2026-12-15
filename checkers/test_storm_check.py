"""Controls of the storm's checkers (storm_check.py): a synthetic step that
passes every line, then one breach of each line, each failing that line alone;
integrity failures; and too little data answering UNKNOWN, never PASS."""
import copy
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import storm_check as sc

TOOL = Path(__file__).resolve().parent / "storm_check.py"
S = 10**9
T0 = 1_733_280_000 * S
MIB = 2**20

BUDGETS = {"step": 25, "min_samples": 60, "p99_ratio_max": 5, "p99_ms_max": 50, "p999_ms_max": 500, "stall_s_max": 5,
           "cut_wall_p99_s_max": 60, "rss_mib_max": 128, "host_mem_pct_max": 80, "host_cpu_pct_max": 85, "host_cpu_minutes": 5,
           "filer_p99_ms_max": 1000, "busy_clear_s_max": 600, "full_retry_s_max": 300, "master_start_s_max": 60, "rss_slope_mib_h_max": 2}


def good_step():
    """15 min idle then 60 min of storm, two volumes, all within every line."""
    storm0 = T0 + 900 * S
    ledgers = {}
    for v in ("v001", "v002"):
        recs = [{"k": "file", "p": "block.dat", "n": 4096 * 64, "s": T0, "a": T0 + 1000}]
        t = T0
        while t < storm0 + 3600 * S:
            lat = 3 * 10**6  # 3 ms
            recs.append({"k": "block", "p": "block.dat", "o": 4096, "h": "x", "s": t, "a": t + lat})
            recs.append({"k": "file", "p": "d000/f00001", "h": "y", "s": t + 10**7, "a": t + 10**7 + lat})
            t += 2 * S
        recs.append({"k": "end", "op": "exited", "s": t + S})  # the supervisor's, after the reap
        ledgers[v] = recs
    events = []
    for i in range(200):
        inv = storm0 + i * 18 * S
        events.append({"kind": "snapshot", "volume": "v00%d" % (i % 2 + 1), "name": "st%06d" % i, "invoke": inv, "complete": inv + 2 * S, "result": "ok"})
    for i in range(30):
        inv = storm0 + (i * 120 + 5) * S
        events.append({"kind": "restore", "volume": "v001", "name": "st%06d" % i, "target": "vr%03d" % i, "invoke": inv, "complete": inv + 2 * S, "result": "ok"})
    for i in range(4):
        inv = storm0 + (i * 900 + 60) * S
        events.append({"kind": "master_restart", "invoke": inv, "complete": inv + 8 * S, "result": "ok"})
    samples = []
    for k in range(360):
        t = storm0 + k * 10 * S
        samples.append({"t": t, "tick": k, "host": {"cpu_busy_pct": 40.0, "mem_total": 128 * 2**30, "mem_available": 100 * 2**30},
                        "holders": {"v001": {"rss_bytes": 40 * MIB}, "v002": {"rss_bytes": 42 * MIB}},
                        "filer": {"SeaweedFS_filerStore_request_seconds": {"buckets": {"0.01": 50 * k, "0.1": 99 * k, "1": 100 * k, "+Inf": 100 * k}}}})
    return {"ledgers": ledgers, "events": events, "samples": samples, "budgets": dict(BUDGETS)}


def run(step, final_refused=0, final_unknown=0, final_volumes=2):
    with tempfile.TemporaryDirectory() as d:
        led = os.path.join(d, "ledgers")
        os.mkdir(led)
        for v, recs in step["ledgers"].items():
            Path(led, v + ".jsonl").write_text("".join(json.dumps(r) + "\n" for r in recs))
        for name in ("events", "samples"):
            Path(d, name + ".jsonl").write_text("".join(json.dumps(r) + "\n" for r in step[name]))
        Path(d, "budgets.json").write_text(json.dumps(step["budgets"]))
        args = [sys.executable, "-I", str(TOOL), "--events", os.path.join(d, "events.jsonl"), "--samples", os.path.join(d, "samples.jsonl"),
                "--ledgers", led, "--budgets", os.path.join(d, "budgets.json")]
        if final_refused is not None:
            args += ["--final-refused", str(final_refused), "--final-unknown", str(final_unknown), "--final-volumes", str(final_volumes)]
        p = subprocess.run(args, capture_output=True, text=True)
        if p.returncode == 2:
            raise AssertionError(p.stderr)
        return p.returncode, json.loads(p.stdout)["checks"]


class StormCheckTest(unittest.TestCase):
    def assertOnly(self, checks, name, want=sc.FAIL):
        self.assertEqual(checks[name]["verdict"], want, checks[name])
        others = {k: c["verdict"] for k, c in checks.items() if k != name and c["verdict"] != sc.PASS}
        self.assertEqual(others, {}, "other lines moved: %s" % others)

    def test_a_good_step_passes_every_line(self):
        code, checks = run(good_step())
        self.assertEqual({k: c["verdict"] for k, c in checks.items() if c["verdict"] != sc.PASS}, {})
        self.assertEqual(code, 0)

    def test_each_breach_fails_its_own_line(self):
        def lat(step, ms):  # the storm's block writes slower
            storm0 = T0 + 900 * S
            for recs in step["ledgers"].values():
                for r in recs:
                    if r["k"] == "block" and r["s"] >= storm0:
                        r["a"] = r["s"] + ms * 10**6

        def rss(step):
            step["samples"][100]["holders"]["v002"]["rss_bytes"] = 200 * MIB

        def mem(step):
            step["samples"][50]["host"]["mem_available"] = 10 * 2**30

        def cpu(step):
            for s in step["samples"][100:140]:
                s["host"]["cpu_busy_pct"] = 95.0

        def filer(step):
            for k, s in enumerate(step["samples"]):
                s["filer"]["SeaweedFS_filerStore_request_seconds"]["buckets"] = {"0.01": 10 * k, "0.1": 20 * k, "1": 50 * k, "+Inf": 100 * k}

        def cut(step):
            for e in step["events"]:
                if e["kind"] == "snapshot":
                    e["complete"] = e["invoke"] + 90 * S

        def stall(step):
            recs = step["ledgers"]["v001"]
            blocks = [r for r in recs if r["k"] == "block"]
            del recs[recs.index(blocks[300]):recs.index(blocks[304])]  # 10 s with no acknowledged block write

        def unknown(step):
            step["events"][3]["result"], step["events"][3]["detail"] = "unknown", "outcome_unknown"

        def busy(step):
            for e in step["events"]:
                if e["kind"] == "snapshot" and e["volume"] == "v002":
                    e["result"], e["detail"] = "refused", "cut_busy: every host slot held"

        def master(step):
            for e in step["events"]:
                if e["kind"] == "master_restart":
                    e["complete"] = e["invoke"] + 90 * S

        def growth(step):
            for k, s in enumerate(step["samples"]):
                # +18 MiB/h with +-3 MiB noise: a real leak whose quarters overlap.
                s["holders"]["v001"]["rss_bytes"] = (40 + k * 0.05 + (3 if k % 2 else -3)) * MIB

        cases = {
            "WRITE-P99": lambda st: lat(st, 60),
            "WRITE-P999": None,
            "STALL": stall,
            "CUT-WALL": cut,
            "REFUSALS": unknown,
            "MASTER-RESTART": master,
            "RSS": rss,
            "RSS-GROWTH": growth,
            "HOST-MEM": mem,
            "HOST-CPU": cpu,
            "FILER-P99": filer,
        }
        for name, breach in cases.items():
            if breach is None:
                continue
            with self.subTest(name):
                step = good_step()
                breach(step)
                code, checks = run(step)
                self.assertOnly(checks, name)
                self.assertEqual(code, 1)
        with self.subTest("WRITE-P99 by ratio alone"):  # 20 ms under the 50 ms line, but 6.7x the idle 3 ms
            step = good_step()
            lat(step, 20)
            code, checks = run(step)
            self.assertOnly(checks, "WRITE-P99")
            self.assertGreater(checks["WRITE-P99"]["value"]["ratio"], 5)
        with self.subTest("WRITE-P999"):  # a tail of 1 in 400 writes at 900 ms: p99 unchanged, p999 over
            step = good_step()
            storm0 = T0 + 900 * S
            for recs in step["ledgers"].values():
                for i, r in enumerate(r for r in recs if r["k"] == "block" and r["s"] >= storm0):
                    if i % 400 == 0:
                        r["a"] = r["s"] + 900 * 10**6
            code, checks = run(step)
            self.assertOnly(checks, "WRITE-P999")
        with self.subTest("REFUSALS cut_busy that never clears"):
            step = good_step()
            busy(step)
            code, checks = run(step)
            self.assertEqual(checks["REFUSALS"]["verdict"], sc.FAIL, checks["REFUSALS"])
            self.assertGreater(checks["REFUSALS"]["value"]["cut_busy_longest_s"], 600)

    def test_integrity(self):
        step = good_step()
        step["events"].append({"kind": "restore", "volume": "v002", "name": "st000009", "target": "vr099", "result": "refused", "step": "verify"})
        code, checks = run(step)
        self.assertOnly(checks, "STORM-INT")
        self.assertEqual(code, 1)
        code, checks = run(good_step(), final_refused=1)
        self.assertOnly(checks, "STORM-INT")
        # A product refusal at an earlier restore step is not an integrity failure.
        step = good_step()
        step["events"].append({"kind": "restore", "volume": "v002", "target": "vr099", "result": "refused", "step": "restore", "detail": "target_exists"})
        code, checks = run(step)
        self.assertEqual(checks["STORM-INT"]["verdict"], sc.PASS, checks["STORM-INT"])

    def test_too_little_is_unknown_never_pass(self):
        step = good_step()
        step["samples"] = step["samples"][:30]
        step["events"] = [e for e in step["events"] if e["kind"] != "restore"]
        code, checks = run(step, final_refused=None)
        for name in ("RSS", "HOST-MEM", "HOST-CPU", "FILER-P99", "RSS-GROWTH", "STORM-INT"):
            self.assertEqual(checks[name]["verdict"], sc.UNKNOWN, (name, checks[name]))
        self.assertEqual(code, 3, "UNKNOWN exits 3, never 0")
        step = good_step()
        storm0 = T0 + 900 * S
        for v, recs in step["ledgers"].items():
            step["ledgers"][v] = [r for r in recs if r["s"] >= storm0 or r["p"] == "block.dat" and r["k"] == "file"]
        _, checks = run(step)
        self.assertEqual(checks["WRITE-P99"]["verdict"], sc.UNKNOWN)

    def test_a_restore_not_judged_makes_integrity_unknown(self):
        for st in ("resolve", "attach", "mount", "verify"):
            with self.subTest(st):
                step = good_step()
                step["events"].append({"kind": "restore", "volume": "v002", "name": "st000009", "target": "vr099", "result": "unknown", "step": st, "detail": "EIO"})
                code, checks = run(step)
                # Integrity judged nothing for it; the unknown outcome itself is a REFUSALS finding.
                self.assertEqual(checks["STORM-INT"]["verdict"], sc.UNKNOWN, checks["STORM-INT"])
                self.assertIn("vr099", checks["STORM-INT"]["detail"])
                self.assertEqual(checks["REFUSALS"]["verdict"], sc.FAIL, checks["REFUSALS"])
                self.assertEqual(code, 1)

    def test_the_final_check_must_cover_every_volume(self):
        code, checks = run(good_step(), final_volumes=1)
        self.assertOnly(checks, "STORM-INT", sc.UNKNOWN)
        code, checks = run(good_step(), final_unknown=1)
        self.assertOnly(checks, "STORM-INT", sc.UNKNOWN)
        self.assertEqual(code, 3)

    def test_rss_that_grows_then_flattens_passes(self):
        step = good_step()
        for k, s in enumerate(step["samples"]):  # +18 MiB/h for the first half, then flat: a warm cache, not a leak
            s["holders"]["v001"]["rss_bytes"] = (40 + min(k, 180) * 0.05) * MIB
        code, checks = run(step)
        self.assertEqual(checks["RSS-GROWTH"]["verdict"], sc.PASS, checks["RSS-GROWTH"])

    def test_an_operation_that_never_returned_fails_the_stall_line(self):
        for name, extra in [("the guest was killed", [{"k": "end", "op": "killed", "s": T0 + 4100 * S}]),
                            ("an intent without an outcome", [{"k": "begin", "id": 99999, "op": "block", "p": "block.dat", "o": 8192, "h": "x", "s": T0 + 4000 * S},
                                                              {"k": "end", "op": "exited", "s": T0 + 4100 * S}])]:
            with self.subTest(name):
                step = good_step()
                step["ledgers"]["v002"].pop()  # the end record: the case brings its own
                step["ledgers"]["v002"] += extra
                _, checks = run(step)
                self.assertOnly(checks, "STALL")

    def test_a_line_written_twice_is_one_event(self):
        step = good_step()
        for i, e in enumerate(step["events"]):
            e["seq"] = i + 1
        dup = dict(step["events"][5], result="unknown", detail="x", seq=len(step["events"]) + 1)
        step["events"] += [dup, dict(dup)]  # a retried append wrote it twice
        _, checks = run(step)
        self.assertEqual(checks["REFUSALS"]["value"]["unknown"], 1, checks["REFUSALS"])

    def test_unreadable_evidence_makes_every_line_unknown(self):
        # The same seq on two different events (exit 3, never a verdict).
        step = good_step()
        for i, e in enumerate(step["events"]):
            e["seq"] = i + 1
        step["events"].append(dict(step["events"][5], result="unknown", detail="another event"))
        code, checks = run(step)
        self.assertEqual(code, 3)
        self.assertEqual({c["verdict"] for c in checks.values()}, {sc.UNKNOWN}, checks)
        self.assertEqual(set(checks), set(sc.CHECKS))
        self.assertIn("written twice with different content", checks["STORM-INT"]["detail"])
        # A broken line inside the event record (a chunk cut, then retried).
        with tempfile.TemporaryDirectory() as d:
            p = os.path.join(d, "events.jsonl")
            Path(p).write_text('{"seq":1,"kind":"snapshot"}\n{"seq":2,"ki{"seq":2,"kind":"delete"}\n{"seq":3,"kind":"restore"}\n')
            with self.assertRaises(sc.Unreadable):
                sc.jsonl(p)
            Path(p).write_text('{"seq":1,"kind":"snapshot"}\n{"seq":2,"ki')  # only the last line cut: dropped
            self.assertEqual(len(sc.jsonl(p)), 1)

    def test_a_ledger_without_its_end_is_not_final(self):
        step = good_step()
        step["ledgers"]["v002"].pop()  # no end record: the guest may still write
        _, checks = run(step)
        self.assertOnly(checks, "STALL", sc.UNKNOWN)
        step = good_step()
        step["ledgers"]["v002"][-1]["op"] = "killed"
        _, checks = run(step)
        self.assertOnly(checks, "STALL", sc.FAIL)

    def test_a_pinned_snapshot_and_a_full_volume_are_typed_refusals(self):
        step = good_step()
        step["events"] += [{"kind": "delete", "volume": "v001", "name": "st000001", "result": "refused",
                            "detail": "pinned: layout_refused: layout: a snapshot has dependents"},
                           {"kind": "snapshot_skipped", "volume": "v001", "result": "refused", "detail": "at_limit: 1 kept and 9 pinned"}]
        _, checks = run(step)
        self.assertEqual(checks["REFUSALS"]["verdict"], sc.PASS, checks["REFUSALS"])
        self.assertEqual(checks["REFUSALS"]["value"]["codes"], {"delete/pinned": 1, "snapshot_skipped/at_limit": 1})

    def test_restores_must_cover_the_storm(self):
        step = good_step()
        step["events"].append({"kind": "restore_skipped", "result": "refused", "detail": "no spare left"})
        code, checks = run(step)
        self.assertOnly(checks, "RESTORE-COVERAGE")
        step = good_step()
        for e in step["events"]:
            if e["kind"] == "restore":
                e["result"], e["step"], e["detail"] = "refused", "restore", "target_exists"
        _, checks = run(step)
        self.assertEqual(checks["RESTORE-COVERAGE"]["verdict"], sc.UNKNOWN, checks["RESTORE-COVERAGE"])

    def test_budgets_must_name_every_line(self):
        step = good_step()
        del step["budgets"]["stall_s_max"]
        with self.assertRaises(AssertionError):
            run(step)


if __name__ == "__main__":
    unittest.main()
