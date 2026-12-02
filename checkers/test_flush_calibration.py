"""Controls of the flush calibration: scenarios/v3block/flush-calibration.sh times N runs of a 1 MiB O_DIRECT write with
fdatasync on the run's work directory and writes their p50/p99/max (nearest rank) and every sample, the input that
calibrates pause_flatness --sync-flat; chunk-lifecycle runs it before any volume is created, into its artifacts."""
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import pause_flatness as pf

ROOT = Path(__file__).resolve().parent.parent
SCRIPT = ROOT / "scenarios" / "v3block" / "flush-calibration.sh"
SCENARIO = ROOT / "scenarios" / "public" / "chunk-lifecycle.yaml"


def git_bash():
    b = shutil.which("bash")
    if b is None or (os.name == "nt" and "system32" in b.lower()):
        return None
    return b


def posix(p):
    return str(p).replace("\\", "/")


@unittest.skipIf(git_bash() is None, "no POSIX bash to run the calibration script")
class Script(unittest.TestCase):
    def run_script(self, d, n="50", dd_code=0):
        # a recording dd: it checks the arguments the calibration needs, writes the file, prints GNU dd's statistics
        shim = d / "bin"
        shim.mkdir(exist_ok=True)
        (shim / "dd").write_text(
            '#!/bin/sh\n'
            'echo "$@" >> "%s"\n'
            'for a in "$@"; do case "$a" in of=*) : > "${a#of=}";; esac; done\n'
            'echo "1+0 records in" >&2; echo "1+0 records out" >&2\n'
            'echo "1048576 bytes (1.0 MB, 1.0 MiB) copied, 0.00125 s, 839 MB/s" >&2\n'
            'exit %d\n' % (posix(d / "dd.args"), dd_code), encoding="utf-8")
        os.chmod(shim / "dd", 0o755)
        work = d / "io"
        work.mkdir(exist_ok=True)
        env = dict(os.environ, PATH=str(shim) + os.pathsep + os.environ.get("PATH", ""))
        out = d / "art" / "flush-calibration.json"
        p = subprocess.run([git_bash(), posix(SCRIPT), posix(work), posix(out), n], env=env, capture_output=True, text=True, timeout=120)
        return p, out

    def test_the_calibration_file(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            p, out = self.run_script(d)
            self.assertEqual(p.returncode, 0, p.stderr)
            c = json.loads(out.read_text(encoding="utf-8"))
            self.assertEqual((c["check"], c["n"], c["block_bytes"], len(c["samples_ns"])), ("flush-calibration", 50, 1 << 20, 50))
            self.assertTrue(c["path"].endswith("/io/flushcal"), c["path"])
            srt = sorted(c["samples_ns"])
            self.assertEqual((c["p50_ns"], c["p99_ns"], c["max_ns"]), (srt[24], srt[49], srt[49]))
            self.assertEqual(c["dd_seconds"], [0.00125] * 50)
            self.assertIn("device", c)
            # each run is the 1 MiB O_DIRECT write with fdatasync of that one file
            args = (d / "dd.args").read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(args), 50)
            for want in ("if=/dev/zero", "bs=1M", "count=1", "oflag=direct", "conv=fdatasync", "of=" + posix(d / "io" / "flushcal")):
                self.assertIn(want, args[0].split())
            # pause_flatness reads it as a calibration, with the same p99
            self.assertEqual(pf.read_calibration(c), c["p99_ns"])

    def test_a_failed_write_fails_the_step(self):
        with tempfile.TemporaryDirectory() as d:
            p, out = self.run_script(Path(d), dd_code=1)
            self.assertNotEqual(p.returncode, 0)
            self.assertFalse(out.exists())

    def test_the_run_count_must_be_a_positive_integer(self):
        with tempfile.TemporaryDirectory() as d:
            for bad in ("0", "x", "-3", ""):
                p, _ = self.run_script(Path(d), n=bad)
                self.assertNotEqual(p.returncode, 0, bad)


class ScenarioStep(unittest.TestCase):
    """chunk-lifecycle measures the flush cost once, after the master starts and before the source's create, with 50
    runs, into its artifacts' flush-calibration.json."""

    def test_the_step_is_in_place(self):
        ls = SCENARIO.read_text(encoding="utf-8").splitlines()
        at = [i for i, l in enumerate(ls) if l.strip() == 'env.CAL: "{{ runner_src }}/scenarios/v3block/flush-calibration.sh"']
        self.assertEqual(len(at), 1, "one calibration step")
        i = at[0]
        step = []
        for l in ls[i - 4:i + 8]:
            step.append(l.strip())
        self.assertIn('env.OUT: "{{ artifacts_dir }}/flush-calibration.json"', step)
        self.assertIn('cmd: bash "$CAL" "$WORK/io" "$OUT" 50', step)
        master = [j for j, l in enumerate(ls) if 'spawn "$WORK" "$TOK" blockmaster' in l]
        create = [j for j, l in enumerate(ls) if "action: v3_op_create" in l and "volume: src" in l]
        self.assertTrue(master and create and master[0] < i < create[0], "after the master starts, before the source's create")


if __name__ == "__main__":
    unittest.main()
