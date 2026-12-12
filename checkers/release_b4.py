"""Release B4 receipts from the runner's closed per-operation history."""
import argparse
import collections
import json
import math
from pathlib import Path
import re


def operations(path, wanted):
    live = {}
    ended = False
    with path.open(encoding="utf-8") as stream:
        for raw in stream:
            rec = json.loads(raw)
            if ended:
                raise ValueError("history contains records after its end")
            kind = rec["kind"]
            if kind == "end":
                if rec["result"].get("open_invocations") != 0:
                    raise ValueError("history has open invocations")
                ended = True
            elif kind == "invoke" and rec.get("verb") in wanted:
                live[rec["seq"]] = rec
            elif kind == "complete" and rec.get("of") in live:
                start = live.pop(rec["of"])
                if start["verb"] != rec.get("verb") or start["volume"] != rec.get("volume"):
                    raise ValueError(f"invoke/completion identity disagrees at {rec['seq']}")
                elapsed = rec["mono_ns"] - start["mono_ns"]
                if elapsed < 0:
                    raise ValueError(f"operation completed before invocation at {rec['seq']}")
                yield start, rec, elapsed
    if not ended or live:
        raise ValueError("operations require a closed history")


def upgrade(path):
    blocks = 1024
    stages = [("v113_written", "write"), ("v113_baseline_read", "read"),
              ("v114_reads_v113", "read"), ("v114_written", "write"),
              ("v114_reads_v114", "read"), ("rollback_reads_v114", "read")]
    expected = {}
    observed = [set() for _ in stages]
    count = 0
    failures = []
    for invoke, done, _ in operations(path, {"read", "write"}):
        stage = count // blocks
        count += 1
        if stage >= len(stages):
            failures.append(f"extra block operation at {invoke['seq']}")
            continue
        name, verb = stages[stage]
        lba = invoke["args"].get("lba")
        if invoke["volume"] != "v1" or not isinstance(lba, int) or not 0 <= lba < blocks or lba in observed[stage]:
            failures.append(f"{name}: unexpected or duplicate block {lba} at {invoke['seq']}")
            continue
        observed[stage].add(lba)
        digest = (invoke["args"] if verb == "write" else done.get("result", {})).get("sha256")
        if invoke["verb"] != verb or done.get("outcome") != "ok" or not isinstance(digest, str) or not re.fullmatch("[0-9a-f]{64}", digest):
            failures.append(f"{name}: unsuccessful or unverified {verb} at block {lba}")
        elif verb == "write":
            expected[lba] = digest
        elif expected.get(lba) != digest:
            failures.append(f"{name}: hash mismatch at block {lba}")
    coverage = {name: len(got) for (name, _), got in zip(stages, observed)}
    if any(value != blocks for value in coverage.values()):
        failures.append("incomplete per-stage block coverage")
    return {"verdict": "FAIL" if failures else "PASS", "block_bytes": 4096,
            "blocks_per_stage": blocks, "coverage": coverage, "failures": failures}


def upgrade_control(path, scratch):
    """The mismatch control: this run's own history with the last
    rollback read's digest changed must fail, naming that block."""
    rows = [json.loads(raw) for raw in path.read_text(encoding="utf-8").splitlines()]
    reads = {rec["seq"]: rec for rec in rows if rec.get("kind") == "invoke" and rec.get("verb") == "read"}
    done = [rec for rec in rows if rec.get("kind") == "complete" and rec.get("of") in reads]
    if not done or not isinstance(done[-1].get("result", {}).get("sha256"), str):
        raise ValueError("the history has no read digest to change")
    last = done[-1]
    lba = reads[last["of"]]["args"].get("lba")
    digest = last["result"]["sha256"]
    last["result"]["sha256"] = ("1" if digest[0] == "0" else "0") + digest[1:]
    scratch.write_text("".join(json.dumps(rec) + "\n" for rec in rows), encoding="utf-8")
    want = f"rollback_reads_v114: hash mismatch at block {lba}"
    report = upgrade(scratch)
    rejected = report["verdict"] == "FAIL" and want in report["failures"]
    return {"control": "rollback read digest changed", "block": lba, "rejected": rejected,
            "control_failures": report["failures"],
            "failures": [] if rejected else [f"the control was not rejected: want {want!r}"]}


def density(path):
    intended = {f"v{i:02}" for i in range(1, 17)}
    by_verb = collections.defaultdict(dict)
    failures = []
    for invoke, done, elapsed in operations(path, {"create", "attach", "snapshot"}):
        verb, volume = invoke["verb"], invoke["volume"]
        if volume not in intended or volume in by_verb[verb] or done.get("outcome") != "ok":
            failures.append(f"{verb}: unexpected, duplicate or unsuccessful {volume} at {invoke['seq']}")
            continue
        by_verb[verb][volume] = elapsed / 1_000_000
    summary = {}
    for verb in ("create", "attach", "snapshot"):
        durations = by_verb[verb]
        ranks = sorted(durations.values())
        if set(durations) != intended:
            failures.append(f"{verb}: missing successful measurements for {sorted(intended-set(durations))}")
        summary[verb] = {"samples": len(ranks), "by_volume_ms": durations}
        if ranks:
            summary[verb].update({f"p{rank}_ms": ranks[math.ceil(len(ranks)*rank/100)-1]
                                  for rank in (50, 95, 99)})
    return {"status": "incomplete" if failures else "measured",
            "volume_size_bytes": 4194304, "volumes": len(by_verb["attach"]),
            "snapshots": len(by_verb["snapshot"]), "latency": summary, "failures": failures}


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("mode", choices=("upgrade", "upgrade-control", "density"))
    parser.add_argument("history", type=Path)
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    try:
        if args.mode == "upgrade-control":
            receipt = upgrade_control(args.history, args.output.with_suffix(".history.jsonl"))
        else:
            receipt = {"upgrade": upgrade, "density": density}[args.mode](args.history)
    except (OSError, ValueError, KeyError, TypeError) as error:
        receipt = {"failures": [str(error)]}
    tmp = args.output.with_suffix(".pending")
    tmp.write_text(json.dumps(receipt, indent=2) + "\n", encoding="utf-8")
    tmp.replace(args.output)
    return bool(receipt["failures"])


if __name__ == "__main__":
    raise SystemExit(main())
