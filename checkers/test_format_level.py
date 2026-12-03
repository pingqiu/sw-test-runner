"""Controls of format_level: the cluster's store format level, read at the run's start and at its end, is 1 on both (a
new cluster starts at level 1). A level other than 1 is FAIL; a reading that is missing or unknown is UNKNOWN, never
PASS. And chunk-lifecycle reads it at both points and judges it in its judge step."""
import contextlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import format_level as fl

ROOT = Path(__file__).resolve().parent.parent
SCENARIO = ROOT / "scenarios" / "public" / "chunk-lifecycle.yaml"
CHECKER = Path(__file__).resolve().parent / "format_level.py"


def reading(at, level=1, answer="ok"):
    r = {"at": at, "answer": answer, "exit": 0 if answer == "ok" else 1}
    if level is not None:
        r["format_level"] = level
    if answer != "ok":
        r["detail"] = "exit 1: unavailable"
    return r


def history(*readings, end=True):
    """A history with an operation and the format-level observations, as the runner writes them."""
    recs = [{"kind": "invoke", "op": "VolumeCreate.MarkReady", "verb": "create", "volume": "src", "client": "c1"},
            {"kind": "complete", "of": 1, "op": "VolumeCreate.MarkReady", "verb": "create", "volume": "src", "client": "c1", "outcome": "ok"}]
    recs += [{"kind": "observe", "verb": "format_level", "client": "c1", "result": r} for r in readings]
    if end:
        recs.append({"kind": "end"})
    for i, r in enumerate(recs, 1):
        r["seq"], r["mono_ns"] = i, i * 1000
    return "\n".join(json.dumps(r) for r in recs) + "\n"


def verdict(text):
    return fl.judge(text)


class FormatLevel(unittest.TestCase):
    def test_the_expected_level_is_fixed(self):
        self.assertEqual(fl.EXPECTED_FORMAT_LEVEL, 1)

    def test_level_1_at_both_points_passes(self):
        v, f = verdict(history(reading("start"), reading("end")))
        self.assertEqual(v, "PASS", f)
        self.assertIn("start: format level 1", f[0])

    def test_level_0_fails(self):
        for rs in ((reading("start", 0), reading("end")), (reading("start"), reading("end", 0)), (reading("start", 0), reading("end", 0))):
            v, f = verdict(history(*rs))
            self.assertEqual(v, "FAIL", f)
            self.assertTrue(any("format level 0" in x and "want 1" in x for x in f), f)
        v, f = verdict(history(reading("start", 2), reading("end")))
        self.assertEqual(v, "FAIL", f)

    def test_an_unknown_reading_is_unknown(self):
        v, f = verdict(history(reading("start", None, "unknown"), reading("end")))
        self.assertEqual(v, "UNKNOWN", f)
        self.assertIn("start", f[0])
        self.assertIn("unavailable", f[0])

    def test_a_missing_reading_is_unknown(self):
        for rs in ((reading("end"),), (reading("start"),), ()):
            v, f = verdict(history(*rs))
            self.assertEqual(v, "UNKNOWN", (rs, f))

    def test_an_ok_reading_without_a_level_is_unknown(self):
        for bad in (None, "1", True, -1, 1.0):
            r = reading("start", 1)
            if bad is None:
                del r["format_level"]
            else:
                r["format_level"] = bad
            self.assertEqual(verdict(history(r, reading("end")))[0], "UNKNOWN", bad)

    def test_fail_wins_over_unknown(self):
        v, f = verdict(history(reading("start", 0), reading("end", None, "unknown")))
        self.assertEqual(v, "FAIL", f)

    def test_every_reading_at_a_point_is_judged(self):
        v, _ = verdict(history(reading("start"), reading("start", 0), reading("end")))
        self.assertEqual(v, "FAIL")

    def test_a_reading_at_an_unknown_point_or_a_broken_history_is_unknown(self):
        self.assertEqual(verdict(history(reading("start"), reading("end"), reading("middle")))[0], "UNKNOWN")
        self.assertEqual(verdict(history(reading("start"), reading("end"), end=False))[0], "UNKNOWN")
        self.assertEqual(verdict("{not json\n")[0], "UNKNOWN")
        self.assertEqual(verdict("")[0], "UNKNOWN")

    def test_the_command_line(self):
        with tempfile.TemporaryDirectory() as d:
            h, out = Path(d) / "history.jsonl", Path(d) / "out.json"
            h.write_text(history(reading("start"), reading("end")), encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()) as o:
                self.assertEqual(fl.main([str(h), "--json", str(out)]), 0)
            self.assertIn("FL1 PASS", o.getvalue())
            self.assertEqual(json.loads(out.read_text(encoding="utf-8"))["verdicts"]["FL1"]["verdict"], "PASS")
            h.write_text(history(reading("start", 0), reading("end")), encoding="utf-8")
            with contextlib.redirect_stdout(io.StringIO()) as o:
                self.assertEqual(fl.main([str(h)]), 1)
            self.assertIn("FL1 FAIL", o.getvalue())
            with contextlib.redirect_stdout(io.StringIO()) as o:
                self.assertEqual(fl.main([str(Path(d) / "absent.jsonl")]), 1)
            self.assertIn("FL1 UNKNOWN", o.getvalue())


def lines():
    return SCENARIO.read_text(encoding="utf-8").splitlines()


def judge_step(text):
    """The chunk-lifecycle judge step that runs format_level.py: its cmd block, dedented."""
    ls = text.splitlines()
    at = [i for i, l in enumerate(ls) if l.strip() == 'env.CHECK: "{{ runner_src }}/checkers/format_level.py"']
    assert len(at) == 1, "exactly one judge step runs format_level.py, found %d" % len(at)
    i = next(j for j in range(at[0], len(ls)) if ls[j].strip().startswith("cmd:"))
    head = ls[i].strip()[len("cmd:"):].strip()
    if head and head != "|":
        return head.strip("'") + "\n"
    indent = len(ls[i]) - len(ls[i].lstrip())
    body = []
    for l in ls[i + 1:]:
        if l.strip() and len(l) - len(l.lstrip()) <= indent:
            break
        body.append(l)
    cut = min(len(l) - len(l.lstrip()) for l in body if l.strip())
    return "\n".join(l[cut:] for l in body) + "\n"


def git_bash():
    b = shutil.which("bash")
    if b is None or (os.name == "nt" and "system32" in b.lower()):
        return None
    return b


class ScenarioFormatLevel(unittest.TestCase):
    """chunk-lifecycle reads the format level (FormatGate.level, observed) after the master starts and before the
    source's create, again at the end before the teardown, and its judge step fails unless both are level 1."""

    def test_the_two_readings_are_in_place(self):
        ls = lines()
        idx = lambda pred: [i for i, l in enumerate(ls) if pred(l)]
        start = idx(lambda l: "action: v3_op_format_level" in l and "at: start" in l)
        end = idx(lambda l: "action: v3_op_format_level" in l and "at: end" in l)
        self.assertEqual((len(start), len(end)), (1, 1), "one reading at the start and one at the end")
        # the start reading shows the level the stores are created at: after the master is up, before the source's
        # create (a reading after the create or attach would pass a finalize in between)
        master = idx(lambda l: 'spawn "$WORK" "$TOK" blockmaster' in l)
        create = idx(lambda l: "action: v3_op_create" in l and "volume: src" in l)
        teardown = idx(lambda l: l.strip() == "- name: teardown")
        last_op = idx(lambda l: "action: v3_op_" in l and "v3_op_format_level" not in l and "volume:" in l)
        self.assertTrue(master and create and teardown)
        self.assertTrue(master[0] < start[0] < create[0], "the start reading is after the master starts and before the source's create")
        self.assertFalse([i for i in idx(lambda l: "action: v3_op_" in l and "volume:" in l) if i < start[0]],
                         "no volume operation before the start reading")
        self.assertTrue(max(i for i in last_op if i < teardown[0]) < end[0] < teardown[0],
                        "the end reading is after the last operation and before the teardown")

    @unittest.skipIf(git_bash() is None, "no POSIX bash to run the scenario's judge step")
    def test_the_judge_step_fails_unless_both_are_level_1(self):
        cmd = judge_step(SCENARIO.read_text(encoding="utf-8"))
        for name, hist, want_rc, want in (
                ("level 1 at both", history(reading("start"), reading("end")), 0, "FL1 PASS"),
                ("level 0 at the start", history(reading("start", 0), reading("end")), 1, "FL1 FAIL"),
                ("level 0 at the end", history(reading("start"), reading("end", 0)), 1, "FL1 FAIL"),
                ("unknown at the end", history(reading("start"), reading("end", None, "unknown")), 1, "FL1 UNKNOWN"),
                ("no end reading", history(reading("start")), 1, "FL1 UNKNOWN")):
            with tempfile.TemporaryDirectory() as d:
                d = Path(d)
                (d / "history.jsonl").write_text(hist, encoding="utf-8")
                shim = d / "bin"
                shim.mkdir()
                (shim / "python3").write_text('#!/bin/sh\nexec "%s" "$@"\n' % str(sys.executable).replace("\\", "/"), encoding="utf-8")
                os.chmod(shim / "python3", 0o755)
                env = dict(os.environ, HIST=str(d / "history.jsonl").replace("\\", "/"), OUT=str(d / "fl.json").replace("\\", "/"),
                           CHECK=str(CHECKER).replace("\\", "/"))
                env["PATH"] = str(shim) + os.pathsep + env.get("PATH", "")
                p = subprocess.run([git_bash(), "-c", cmd], env=env, capture_output=True, text=True, timeout=60)
                out = p.stdout + p.stderr
                self.assertEqual(p.returncode != 0, want_rc != 0, (name, out))
                self.assertIn(want, out, name)
                self.assertTrue((d / "fl.json").exists(), name)


if __name__ == "__main__":
    unittest.main()
