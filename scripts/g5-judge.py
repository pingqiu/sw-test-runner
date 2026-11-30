"""Judge a completed G5 runner bundle, never a log substring."""
import json
from pathlib import Path
import sys
import yaml  # PyYAML, also required by the scenario tooling


def judge(bundle):
    root = Path(bundle)
    result = json.loads((root / "result.json").read_text())
    if result["status"] != "PASS":
        raise ValueError("runner result is not PASS")
    scenario = yaml.safe_load((root / "scenario.yaml").read_text())
    if scenario["name"] != "v3block-g5-soak":
        raise ValueError("not the G5 scenario")
    expected = {"faults": "0", "checkers": "C0,C1", "loop_pool": "v01 v02 v03 v04", "size_bytes": "536870912", "durable_blocks": "131072", "exclusive": "true"}
    if any(str(scenario["env"].get(k)) != v for k, v in expected.items()):
        raise ValueError("G5 scenario inputs differ")
    if any(str(result["vars"].get(k)) != v for k, v in expected.items()):
        raise ValueError("effective G5 inputs differ")
    coverage = json.loads((root / "loop-coverage.json").read_text())
    if coverage["ended"] != "duration":
        raise ValueError("loop did not finish its duration")
    # One hundred iterations ensure ten snapshot rounds and retention deletion.
    # The smoke must measure the rate; this is a structural minimum, not a rate claim.
    if coverage["declared_never_run"] != [] or type(coverage["iterations"]) is not int or coverage["iterations"] < 100:
        raise ValueError("incomplete workload coverage")
    phases = {}
    last = None
    with (root / "history.jsonl").open(encoding="utf-8") as history:
        for line in history:
            row = json.loads(line)
            if not isinstance(row, dict):
                raise ValueError("history record is not an object")
            if last is not None and last.get("kind") == "end":
                raise ValueError("history continues after end")
            last = row
            if row.get("client") == "loop" and row.get("verb") == "loop_phase":
                phase = row["result"]["phase"]
                if phase in phases:
                    raise ValueError("duplicate loop phase")
                phases[phase] = row["mono_ns"]
    if last is None or last.get("kind") != "end":
        raise ValueError("history is not closed")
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
    except (ValueError, KeyError, OSError, IndexError, TypeError, yaml.YAMLError) as exc:
        print(f"G5 REFUSED: {exc}", file=sys.stderr)
        sys.exit(1)
