"""Controls of the flush calibration: scenarios/v3block/flush-calibration.sh times N runs of a 1 MiB O_DIRECT write with
fdatasync in the holder's durable root (where its WAL lives), its samples from dd's own report of each run (the
runner's timing around each dd kept as a cross-check), and writes their p50/p99/max (nearest rank), every sample and
the directory's filesystem identity; with --identify-only it records only that identity. chunk-lifecycle calibrates in
the source holder's durable root before any volume is created and records each holder's root identity after its
start, into its artifacts; pause_flatness accepts the calibration only on that filesystem."""
import json
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

import pause_flatness as pf

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scenarios" / "v3block" / "flush-calibration.sh"
SCENARIO = ROOT / "scenarios" / "public" / "chunk-lifecycle.yaml"
STATS = 'echo "1048576 bytes (1.0 MB, 1.0 MiB) copied, 0.00125 s, 839 MB/s" >&2\n'


def git_bash():
    b = shutil.which("bash")
    if b is None or (os.name == "nt" and "system32" in b.lower()):
        return None
    return b


def posix(p):
    return str(p).replace("\\", "/")


@unittest.skipIf(git_bash() is None, "no POSIX bash to run the calibration script")
class Script(unittest.TestCase):
    def run_script(self, d, *args, dd_code=0, stats=STATS):
        # a recording dd: it records its arguments, writes the file, prints GNU dd's statistics (or none)
        shim = d / "bin"
        shim.mkdir(exist_ok=True)
        (shim / "dd").write_text(
            '#!/bin/sh\n'
            'echo "$@" >> "%s"\n'
            'for a in "$@"; do case "$a" in of=*) : > "${a#of=}";; esac; done\n'
            'echo "1+0 records in" >&2; echo "1+0 records out" >&2\n'
            '%s'
            'exit %d\n' % (posix(d / "dd.args"), stats, dd_code), encoding="utf-8")
        os.chmod(shim / "dd", 0o755)
        env = dict(os.environ, PATH=str(shim) + os.pathsep + os.environ.get("PATH", ""))
        return subprocess.run([git_bash(), posix(SCRIPT)] + [str(a) for a in args], env=env, capture_output=True, text=True, timeout=180)

    def dirs(self, d):
        root = d / "vol" / "a-src"
        root.mkdir(parents=True)
        return root, d / "art" / "flush-calibration.json", d / "art" / "durable-root.src.json"

    def test_the_calibration_file(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            root, out, ident = self.dirs(d)
            p = self.run_script(d, posix(root), posix(out), "50")
            self.assertEqual(p.returncode, 0, p.stderr)
            c = json.loads(out.read_text(encoding="utf-8"))
            self.assertEqual((c["check"], c["n"], c["block_bytes"], len(c["samples_ns"]), len(c["wall_ns"])),
                             ("flush-calibration", 50, 1 << 20, 50, 50))
            self.assertEqual((c["dir"], c["path"]), (posix(root), posix(root) + "/flushcal"))
            self.assertTrue(isinstance(c["st_dev"], int) and c["device"], c)
            # the samples are dd's own report of each run; the runner's timing around each dd is the cross-check
            self.assertEqual((c["samples_from"], c["samples_ns"]), ("dd", [1250000] * 50))
            self.assertTrue(all(isinstance(x, int) and x > 0 for x in c["wall_ns"]), c["wall_ns"])
            srt = sorted(c["samples_ns"])
            self.assertEqual((c["p50_ns"], c["p99_ns"], c["max_ns"]), (srt[24], srt[49], srt[49]))
            args = (d / "dd.args").read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(args), 50)
            for want in ("if=/dev/zero", "bs=1M", "count=1", "oflag=direct", "conv=fdatasync", "of=" + posix(root) + "/flushcal"):
                self.assertIn(want, args[0].split())
            # the holder's root, identified after its start, binds the calibration in pause_flatness
            p = self.run_script(d, "--identify-only", posix(root), posix(ident))
            self.assertEqual(p.returncode, 0, p.stderr)
            r = json.loads(ident.read_text(encoding="utf-8"))
            self.assertEqual((r["check"], r["path"], r["st_dev"], r["device"]), ("durable-root", posix(root), c["st_dev"], c["device"]))
            self.assertEqual(pf.read_calibration(c, [r]), (c["p99_ns"], None))

    def test_without_dds_report_the_runners_timing_is_the_sample(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            root, out, _ = self.dirs(d)
            p = self.run_script(d, posix(root), posix(out), "50", stats="")
            self.assertEqual(p.returncode, 0, p.stderr)
            c = json.loads(out.read_text(encoding="utf-8"))
            self.assertEqual(c["samples_from"], "runner")
            self.assertEqual(c["samples_ns"], c["wall_ns"])
            self.assertEqual(c["dd_seconds"], [None] * 50)

    def test_a_failed_write_fails_the_step(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            root, out, _ = self.dirs(d)
            p = self.run_script(d, posix(root), posix(out), "50", dd_code=1)
            self.assertNotEqual(p.returncode, 0)
            self.assertFalse(out.exists())

    def test_bad_arguments_are_refused(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            root, out, ident = self.dirs(d)
            for bad in ("0", "x", "-3", ""):
                self.assertNotEqual(self.run_script(d, posix(root), posix(out), bad).returncode, 0, bad)
            # identify needs the holder's directory to exist: it does not make it
            p = self.run_script(d, "--identify-only", posix(d / "absent"), posix(ident))
            self.assertNotEqual(p.returncode, 0)
            self.assertFalse(ident.exists())


class ScenarioSteps(unittest.TestCase):
    """chunk-lifecycle calibrates in the source holder's durable root after the master starts and before the source's
    create (50 runs, artifacts/flush-calibration.json), and records the source's and the target's durable root identity
    after each one's attach (artifacts/durable-root.<volume>.json)."""

    def test_the_steps_are_in_place(self):
        ls = SCENARIO.read_text(encoding="utf-8").splitlines()
        idx = lambda pred: [i for i, l in enumerate(ls) if pred(l)]
        script = 'script: "{{ runner_src }}/scenarios/v3block/flush-calibration.sh"'
        cal = idx(lambda l: "action: v3_flush_calibration" in l and "mode: calibrate" in l)
        self.assertEqual(len(cal), 1, "one calibration")
        c = ls[cal[0]]
        for want in ("volume: src", script, 'out: "{{ artifacts_dir }}/flush-calibration.json"', 'runs: "50"'):
            self.assertIn(want, c)
        master = idx(lambda l: 'spawn "$WORK" "$TOK" blockmaster' in l)
        create = idx(lambda l: "action: v3_op_create" in l and "volume: src" in l)
        self.assertTrue(master and create and master[0] < cal[0] < create[0], "after the master starts, before the source's create")
        for vol in ("src", "tgt"):
            ident = idx(lambda l: "action: v3_flush_calibration" in l and "mode: identify" in l and "volume: %s," % vol in l)
            self.assertEqual(len(ident), 1, vol)
            self.assertIn('out: "{{ artifacts_dir }}/durable-root.%s.json"' % vol, ls[ident[0]])
            self.assertIn(script, ls[ident[0]])
            attach = idx(lambda l: "action: v3_op_attach" in l and "volume: %s," % vol in l)
            self.assertTrue(attach and attach[0] < ident[0], "%s: identified after its attach" % vol)
            later = [i for i in idx(lambda l: "action: v3_op_" in l and "volume: %s," % vol in l) if attach[0] < i < ident[0]]
            self.assertFalse(later, "%s: identified right after its attach" % vol)


if __name__ == "__main__":
    unittest.main()
