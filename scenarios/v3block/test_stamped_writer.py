"""Tests of stamped-writer.py's pure parts and, where the OS has preadv, verify."""
import importlib.util
import json
import os
import pathlib
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("sdw", HERE / "stamped-writer.py")
sdw = importlib.util.module_from_spec(spec)
os.environ["STAMPED_WRITER_NO_DIRECT"] = "1"
spec.loader.exec_module(sdw)


class Block(unittest.TestCase):
    def test_gen0_is_zeros_and_gens_differ(self):
        self.assertEqual(sdw.block("s", 3, 0), bytes(4096))
        a, b = sdw.block("s", 3, 1), sdw.block("s", 3, 2)
        self.assertEqual(len(a), 4096)
        self.assertNotEqual(a, b)
        self.assertNotEqual(a, sdw.block("s", 4, 1))
        self.assertNotEqual(a, sdw.block("t", 3, 1))


class Expected(unittest.TestCase):
    def test_last_completed_generation_and_pending(self):
        gens, pending = sdw.expected(["I 1 1", "C 1 1", "I 2 1", "C 2 1", "I 1 2", "C 1 2", "I 3 1", "\n"], 8)
        self.assertEqual(gens, {1: 2, 2: 1})
        self.assertEqual(pending, [3])

    def test_settled_lines_then_writes(self):
        gens, pending = sdw.expected(["S 1 4", "I 1 5", "C 1 5", "I 1 6"], 8)
        self.assertEqual((gens, pending), ({1: 5}, [1]))

    def test_malformed_journals_refused(self):
        for bad in (["I 8 1"], ["I -1 1"], ["I 1 0"], ["X 1 1"],
                    ["C 1 1"],                  # completion without intent
                    ["I 1 2"],                  # intent skips a generation
                    ["I 1 1", "C 1 2"],         # completion of another gen
                    ["I 1 1", "S 1 1"]):        # settled after writes
            with self.assertRaises(ValueError, msg=bad):
                sdw.expected(bad, 8)


@unittest.skipUnless(hasattr(os, "preadv") and hasattr(os, "pwritev"), "needs preadv/pwritev")
class Verify(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp()
        self.dev = os.path.join(self.dir, "dev")
        with open(self.dev, "wb") as f:
            f.truncate(16 * 4096)

    def put(self, lba, data):
        with open(self.dev, "r+b") as f:
            f.seek(lba * 4096)
            f.write(data)

    def test_matching_image(self):
        self.put(1, sdw.block("s", 1, 2))
        self.put(2, sdw.block("s", 2, 1))
        r = sdw.verify(self.dev, "s", {"1": 2, "2": 1}, [])
        self.assertTrue(r["ok"], r)
        self.assertEqual(r["blocks_compared"], 2)

    def test_a_wrong_block_is_named(self):
        self.put(1, sdw.block("s", 1, 1))  # older than expected
        r = sdw.verify(self.dev, "s", {"1": 2}, [])
        self.assertFalse(r["ok"])
        self.assertEqual(r["mismatched"], [1])

    def test_a_pending_lba_may_be_one_ahead_and_no_other(self):
        self.put(5, sdw.block("s", 5, 3))           # pending, landed
        r = sdw.verify(self.dev, "s", {"5": 2}, [5])
        self.assertTrue(r["ok"], r)
        self.assertEqual((r["pending"], r["pending_ahead"]), (1, 1))
        self.put(6, sdw.block("s", 6, 3))           # not pending, ahead
        r = sdw.verify(self.dev, "s", {"5": 2, "6": 2}, [5])
        self.assertEqual(r["mismatched"], [6])

    def test_a_first_write_pending_reads_zero_or_gen1(self):
        r = sdw.verify(self.dev, "s", {}, [7])     # never landed: zeros
        self.assertTrue(r["ok"], r)
        self.put(7, sdw.block("s", 7, 1))           # landed
        self.assertTrue(sdw.verify(self.dev, "s", {}, [7])["ok"])

    def test_settle_keeps_acked_writes_and_resolves_pending(self):
        j = os.path.join(self.dir, "journal")
        with open(j, "w") as f:
            f.write("I 1 1\nC 1 1\nI 2 1\nC 2 1\nI 1 2\nI 3 1\n")
        self.put(1, sdw.block("s", 1, 2))           # pending gen 2 landed
        self.put(2, sdw.block("s", 2, 1))           # acked, survives
        r = sdw.settle(self.dev, "s", j, 8)          # 3 never landed: zeros
        self.assertTrue(r["ok"], r)
        self.assertEqual(r["pending_landed"], 1)
        with open(j) as f:
            self.assertEqual(f.read(), "S 1 2\nS 2 1\n")
        gens, pending = sdw.expected(open(j), 8)
        self.assertEqual((gens, pending), ({1: 2, 2: 1}, []))

    def test_settle_fails_on_a_lost_acked_write(self):
        j = os.path.join(self.dir, "journal")
        with open(j, "w") as f:
            f.write("I 2 1\nC 2 1\n")              # acked, never on device
        r = sdw.settle(self.dev, "s", j, 8)
        self.assertFalse(r["ok"])
        self.assertEqual(r["mismatched"], [2])
        with open(j) as f:                           # journal untouched
            self.assertEqual(f.read(), "I 2 1\nC 2 1\n")

    def test_a_read_error_fails(self):
        # a directory opens read-only but cannot be read: EISDIR
        r = sdw.verify(self.dir, "s", {"1": 1}, [])
        self.assertFalse(r["ok"], r)
        self.assertEqual(r["read_errors"], 1)


@unittest.skipUnless(os.path.exists("/dev/full") and hasattr(os, "pwritev"), "needs /dev/full")
class RunOrder(unittest.TestCase):
    def test_intent_before_the_write_and_no_completion_when_it_fails(self):
        import subprocess
        import sys
        d = tempfile.mkdtemp()
        j = os.path.join(d, "journal")
        env = dict(os.environ, STAMPED_WRITER_NO_DIRECT="1")
        p = subprocess.run([sys.executable, "-I", str(HERE / "stamped-writer.py"), "run", "/dev/full", j, "s", "8"],
                           env=env, capture_output=True, timeout=30)
        self.assertNotEqual(p.returncode, 0)  # the first write fails (ENOSPC)
        with open(j) as f:
            lines = f.read().split()
        self.assertEqual(lines[0], "I")          # the intent was journaled
        self.assertNotIn("C", lines)             # no completion for a failed write
        gens, pending = sdw.expected(open(j), 8)
        self.assertEqual((gens, len(pending)), ({}, 1))


if __name__ == "__main__":
    unittest.main()
