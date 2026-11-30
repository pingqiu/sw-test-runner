import importlib.util
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

BASE = Path(__file__).resolve().parents[2]
spec = importlib.util.spec_from_file_location("g5", BASE / "scripts/g5-judge.py")
g5 = importlib.util.module_from_spec(spec)
spec.loader.exec_module(g5)


class G5JudgeTest(unittest.TestCase):
    def test_pass_and_failing_controls(self):
        modes = ("pass", "short", "iteration_cap", "conflict", "empty", "checker_fail",
                 "unjudged", "missing", "malformed", "result_fail", "uncovered", "too_few",
                 "wrong_row", "faults", "open_history", "override", "missing_operations",
                 "sequence_gap", "stale_checks", "mismatched_counts", "short_floor")
        for mode in modes:
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                (root / "artifacts").mkdir()
                effective = {"faults": "1" if mode == "override" else "0", "checkers": "C0,C1", "loop_pool": "v01 v02 v03 v04", "size_bytes": "536870912", "durable_blocks": "131072", "exclusive": "true"}
                (root / "result.json").write_text(json.dumps({"status": "FAIL" if mode == "result_fail" else "PASS", "vars": effective}))
                (root / "scenario.yaml").write_text("name: " + ("other" if mode == "wrong_row" else "v3block-g5-soak") + "\nenv:\n  faults: '" + ("1" if mode == "faults" else "0") + "'\n  checkers: C0,C1\n  loop_pool: v01 v02 v03 v04\n  size_bytes: '536870912'\n  durable_blocks: '131072'\n  exclusive: 'true'\n")
                (root / "loop-coverage.json").write_text(json.dumps({"ended": "iterations" if mode == "iteration_cap" else "duration", "iterations": g5.MIN_ITERATIONS - 1 if mode in ("too_few", "short_floor") else g5.MIN_ITERATIONS, "declared_never_run": ["snapshot"] if mode == "uncovered" else []}))
                # Real exercised operation history, with synthetic cycle boundaries.
                rows = [json.loads(line) for line in (BASE / "checkers/testdata/m0-history.jsonl").read_text().splitlines()]
                rows.insert(0, {"seq": 0, "kind": "observe", "client": "loop", "verb": "loop_phase", "result": {"phase": "cycle"}, "mono_ns": 0})
                sweep = (1000 if mode in ("short", "short_floor") else 43200) * 10**9
                rows.insert(-1, {"seq": 10000, "kind": "observe", "client": "loop", "verb": "loop_phase", "result": {"phase": "sweep"}, "mono_ns": sweep})
                rows[-1]["mono_ns"] = sweep + 1
                mapping = {row["seq"]: i for i, row in enumerate(rows, 1)}
                for i, row in enumerate(rows, 1):
                    row["seq"] = i
                    if "of" in row:
                        row["of"] = mapping[row["of"]]
                history = root / "history.jsonl"
                history.write_text("\n".join(json.dumps(row) for row in rows))
                # Produce the original checker sidecar before simulating evidence loss.
                subprocess.run([sys.executable, "-I", str(BASE / "checkers/history_check.py"), str(history), "--product", str(BASE / "packs/v3block/product"), "--checkers", "C0,C1", "--json", str(root / "artifacts/checks.json")], check=True, capture_output=True)
                n = sum(row.get("kind") == "complete" and row.get("verb") == "snapshot" for row in rows)
                ratio = {"conflicts": int(mode == "conflict"), "attempts": 0 if mode == "empty" else n + int(mode == "mismatched_counts")}
                (root / "answer-counts.json").write_text(json.dumps({"snapshot_head_conflict": ratio}))
                checks = json.loads((root / "artifacts/checks.json").read_text())
                if mode == "checker_fail": checks["C1"]["verdict"] = "FAIL"
                if mode in ("unjudged", "stale_checks"): checks["C0"]["judged"] = 0
                if mode == "missing": del checks["C0"]
                (root / "artifacts/checks.json").write_text("{" if mode == "malformed" else json.dumps(checks))
                if mode == "open_history": rows.pop()
                if mode == "missing_operations": rows = [row for row in rows if row.get("kind") in ("observe", "end")]
                if mode == "sequence_gap": rows[10]["seq"] += 900
                history.write_text("\n".join(json.dumps(row) for row in rows))
                if mode == "pass":
                    self.assertEqual(g5.judge(root), ratio)
                elif mode == "short_floor":
                    with self.assertRaisesRegex(ValueError, "^incomplete workload coverage$"):
                        g5.judge(root)
                else:
                    with self.assertRaises((ValueError, KeyError, subprocess.SubprocessError)):
                        g5.judge(root)

