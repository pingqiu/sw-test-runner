"""Judge a completed G5 runner bundle, never a log substring."""
import json
from pathlib import Path
import sys


def judge(bundle):
    root = Path(bundle)
    coverage = json.loads((root / "loop-coverage.json").read_text())
    if coverage["ended"] != "duration":
        raise ValueError("loop did not finish its duration")
    phases = {}
    for line in (root / "history.jsonl").read_text().splitlines():
        row = json.loads(line)
        if row.get("client") == "loop" and row.get("verb") == "loop_phase":
            phase = row["result"]["phase"]
            if phase in phases:
                raise ValueError("duplicate loop phase")
            phases[phase] = row["mono_ns"]
    if phases["sweep"] - phases["cycle"] < 12 * 3600 * 10**9:
        raise ValueError("less than twelve hours in the workload cycle")
    counts = json.loads((root / "answer-counts.json").read_text())
    ratio = counts["snapshot_head_conflict"]
    if type(ratio["conflicts"]) is not int or ratio["conflicts"] != 0:
        raise ValueError("snapshot head_conflict must be zero")
    if type(ratio["attempts"]) is not int or ratio["attempts"] <= 0:
        raise ValueError("no snapshot attempts")
    checks = json.loads((root / "artifacts/checks.json").read_text())
    for name in ("C0", "C1"):
        row = checks[name]
        if row["verdict"] != "PASS" or type(row["judged"]) is not int or row["judged"] <= 0:
            raise ValueError(f"{name}: missing passing coverage")
    return ratio


if __name__ == "__main__":
    try:
        print(json.dumps({"G5": "PASS", "snapshots": judge(sys.argv[1])}))
    except (ValueError, KeyError, OSError, IndexError, TypeError) as exc:
        print(f"G5 REFUSED: {exc}", file=sys.stderr)
        sys.exit(1)
