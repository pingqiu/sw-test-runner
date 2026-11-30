import importlib.util
import json
from pathlib import Path
import tempfile
import unittest

spec = importlib.util.spec_from_file_location("g5", Path(__file__).parents[1] / "g5-judge.py")
g5 = importlib.util.module_from_spec(spec)
spec.loader.exec_module(g5)


class G5JudgeTest(unittest.TestCase):
    def test_pass_and_failing_controls(self):
        for mode in ("pass", "short", "iteration_cap", "conflict", "empty", "checker_fail", "unjudged", "missing", "malformed", "result_fail", "uncovered", "too_few", "wrong_row", "faults", "open_history", "override"):
            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                (root / "artifacts").mkdir()
                effective = {"faults": "1" if mode == "override" else "0", "checkers": "C0,C1", "loop_pool": "v01 v02 v03 v04", "size_bytes": "536870912", "durable_blocks": "131072", "exclusive": "true"}
                (root / "result.json").write_text(json.dumps({"status": "FAIL" if mode == "result_fail" else "PASS", "vars": effective}))
                (root / "scenario.yaml").write_text("name: " + ("other" if mode == "wrong_row" else "v3block-g5-soak") + "\nenv:\n  faults: '" + ("1" if mode == "faults" else "0") + "'\n  checkers: C0,C1\n  loop_pool: v01 v02 v03 v04\n  size_bytes: '536870912'\n  durable_blocks: '131072'\n  exclusive: 'true'\n")
                (root / "loop-coverage.json").write_text(json.dumps({"ended": "iterations" if mode == "iteration_cap" else "duration", "iterations": 1 if mode == "too_few" else 100, "declared_never_run": ["snapshot"] if mode == "uncovered" else []}))
                rows = [{"client": "loop", "verb": "loop_phase", "result": {"phase": phase}, "mono_ns": ns} for phase, ns in (("cycle", 0), ("sweep", (1 if mode == "short" else 43200) * 10**9))]
                if mode != "open_history": rows.append({"kind": "end"})
                (root / "history.jsonl").write_text("\n".join(json.dumps(row) for row in rows))
                ratio = {"conflicts": int(mode == "conflict"), "attempts": 0 if mode == "empty" else 8}
                (root / "answer-counts.json").write_text(json.dumps({"snapshot_head_conflict": ratio}))
                checks = {c: {"verdict": "PASS", "judged": 4} for c in ("C0", "C1")}
                if mode == "checker_fail": checks["C1"]["verdict"] = "FAIL"
                if mode == "unjudged": checks["C0"]["judged"] = 0
                if mode == "missing": del checks["C0"]
                (root / "artifacts/checks.json").write_text("{" if mode == "malformed" else json.dumps(checks))
                if mode == "pass": self.assertEqual(g5.judge(root), ratio)
                else:
                    with self.assertRaises((ValueError, KeyError)): g5.judge(root)
