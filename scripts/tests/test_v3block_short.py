import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]
COMMAND = ROOT / "scripts" / "test-v3block-short.sh"
# The merge qualification for runner PR 338 measured 637 s for the full
# package. Its short run was censored at 600 s, so use the completed run.
MEASURED_SECONDS = 637


@unittest.skipIf(os.name == "nt" or not shutil.which("bash"), "requires POSIX Bash")
class ShortV3Block(unittest.TestCase):
    def test_launches_short_pack_with_twice_measured_budget(self):
        with tempfile.TemporaryDirectory() as root:
            stub = Path(root) / "go"
            stub.write_text('#!/bin/sh\nprintf "%s\\n" "$PWD" "$@"\n', encoding="utf-8")
            stub.chmod(0o755)
            result = subprocess.run(
                ["bash", str(COMMAND)],
                cwd=root,
                env={**os.environ, "PATH": root + os.pathsep + os.environ["PATH"]},
                text=True, capture_output=True, timeout=5, check=True,
            )
        cwd, *args = result.stdout.splitlines()
        self.assertEqual(Path(cwd), ROOT)
        self.assertEqual(args[:3], ["test", "-short", "-count=1"])
        self.assertEqual(args[-1], "./packs/v3block/")
        self.assertEqual(len(args), 5)
        bound = re.fullmatch(r"-timeout=([1-9][0-9]*)m", args[3])
        self.assertIsNotNone(bound, args[3])
        self.assertGreaterEqual(int(bound.group(1)) * 60, 2 * MEASURED_SECONDS)
