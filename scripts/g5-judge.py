"""Judge a completed G5 runner bundle, never a log substring."""
import json
from pathlib import Path
import sys
import subprocess
import yaml  # PyYAML, also required by the scenario tooling

# Five-minute smoke: 122 iterations / 291.509713682 cycle seconds.
# Half of that rate over twelve hours, rounded down; at least ten snapshot rounds.
MIN_ITERATIONS = 9039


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
    phases = {}
    last = None
    snapshots = conflicts = 0
    with (root / "history.jsonl").open(encoding="utf-8") as history:
        for line in history:
            row = json.loads(line)
            if not isinstance(row, dict):
                raise ValueError("history record is not an object")
            if last is not None and last.get("kind") == "end":
                raise ValueError("history continues after end")
            last = row
            if row.get("kind") == "complete" and row.get("verb") == "snapshot":
                snapshots += 1
                if row.get("result", {}).get("detail", "").startswith("head_conflict: "):
                    conflicts += 1
            if row.get("client") == "loop" and row.get("verb") == "loop_phase":
                phase = row["result"]["phase"]
                if phase in phases:
                    raise ValueError("duplicate loop phase")
                phases[phase] = row["mono_ns"]
    if last is None or last.get("kind") != "end":
        raise ValueError("history is not closed")
    if phases["sweep"] - phases["cycle"] < 12 * 3600 * 10**9:
        raise ValueError("less than twelve hours in the workload cycle")
    if coverage["declared_never_run"] != [] or type(coverage["iterations"]) is not int or coverage["iterations"] < MIN_ITERATIONS:
        raise ValueError("incomplete workload coverage")
    counts = json.loads((root / "answer-counts.json").read_text())
    ratio = counts["snapshot_head_conflict"]
    if type(ratio["conflicts"]) is not int or ratio["conflicts"] != 0:
        raise ValueError("snapshot head_conflict must be zero")
    if type(ratio["attempts"]) is not int or ratio["attempts"] <= 0:
        raise ValueError("no snapshot attempts")
    if ratio != {"attempts": snapshots, "conflicts": conflicts}:
        raise ValueError("snapshot counts differ from history")
    # Re-run the existing oracle on this exact history: sidecars alone cannot
    # establish that operations survived collection. Preserve the regenerated verdict.
    runner = Path(__file__).resolve().parent.parent
    recomputed = root / "artifacts/g5-rechecked.json"
    subprocess.run([sys.executable, "-I", str(runner / "checkers/history_check.py"),
                    str(root / "history.jsonl"), "--product", str(runner / "packs/v3block/product"),
                    "--checkers", "C0,C1", "--json", str(recomputed)],
                   check=True, timeout=900, capture_output=True, text=True)
    fresh = json.loads(recomputed.read_text())
    checks = json.loads((root / "artifacts/checks.json").read_text())
    for name in ("C0", "C1"):
        row = checks[name]
        if row != fresh[name]:
            raise ValueError(f"{name}: stale checker evidence")
        if row["verdict"] != "PASS" or type(row["judged"]) is not int or row["judged"] <= 0:
            raise ValueError(f"{name}: missing passing coverage")
    return ratio


if __name__ == "__main__":
    try:
        print(json.dumps({"G5": "PASS", "snapshots": judge(sys.argv[1])}))
    except (ValueError, KeyError, OSError, IndexError, TypeError, yaml.YAMLError, subprocess.SubprocessError) as exc:
        print(f"G5 REFUSED: {exc}", file=sys.stderr)
        sys.exit(1)
