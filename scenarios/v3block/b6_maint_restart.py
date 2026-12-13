"""Add the measured dirty-start cut column from the B6 holder restart logs."""
import argparse
from datetime import datetime
import json
from pathlib import Path
import re

# MaintRestart r1 considers the 4g holder restart cadence of 2–6 minutes.
SHORTEST_INTERVAL_MS = 120_000
LONGEST_INTERVAL_MS = 360_000
LOG_RESOLUTION_MS = 1_000

LOG_TIME = re.compile(r"^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d(?:\.\d{1,6})?")
CUT_PHASE = "storage: cut phases phase_scope=publication work_scope=attempt "


def timestamp(line):
    match = LOG_TIME.match(line)
    return datetime.fromisoformat(match.group().replace("/", "-")) if match else None


def measure(lines, volume):
    """Pair a single kick and its return, with one substantive cut in between."""
    prefix = f"durable: maintenance volume={volume}: "
    started = prefix + "kicked during the startup wait: attempting the first cut now"
    returned = prefix + "first cut attempt after the kick returned (err="
    start = end = outcome = None
    phases = []
    for line in lines:
        if started in line:
            if start is not None:
                return {"why": "multiple first-cut starts in the same restarted holder log"}
            start = timestamp(line)
            if start is None:
                return {"why": "first-cut start has no readable timestamp"}
        elif returned in line:
            if start is None or end is not None:
                return {"why": "first-cut return has no unique matching start"}
            end = timestamp(line)
            if end is None:
                return {"why": "first-cut return has no readable timestamp"}
            outcome = line.partition(returned)[2].strip().removesuffix(")")
        elif start is not None and end is None and CUT_PHASE in line:
            phases.append(line)
    if start is None:
        return {"why": "no dirty-start kick observed in this holder life"}
    if end is None:
        return {"why": "no return observed before holder log ended"}
    if len(phases) != 1:
        return {"why": "first-cut bracket has no unique cut phase", "cut_return": outcome}

    phase = phases[0]
    candidates = re.search(r"\bcandidates=(\d+)\b", phase)
    total = re.search(r"\btotal_ms=(\d+(?:\.\d+)?)\b", phase)
    if " noop=false " not in phase or not candidates or int(candidates[1]) == 0 or not total:
        return {"why": "cut phase does not show a non-noop attempt with dirty candidates",
                "cut_return": outcome}
    elapsed = int((end - start).total_seconds() * 1000)
    attempt = float(total[1])
    if elapsed < 0 or attempt > elapsed + LOG_RESOLUTION_MS:
        return {"why": "holder timestamps disagree with the cut timer", "cut_return": outcome}

    return {
        "dirty_start_cut_ms": elapsed,
        "holder_log_resolution_ms": LOG_RESOLUTION_MS,
        "cut_engine_ms": attempt,
        "candidates": int(candidates[1]),
        "cut_return": "ok" if outcome == "<nil>" else outcome,
        "margin_at_2_min_ms": SHORTEST_INTERVAL_MS - elapsed,
        "margin_at_6_min_ms": LONGEST_INTERVAL_MS - elapsed,
    }


def restart_rows(history, holder_logs):
    invokes = {}
    with history.open(encoding="utf-8") as stream:
        for record in map(json.loads, stream):
            if record.get("verb") != "restart":
                continue
            if record["kind"] == "invoke":
                args = record.get("args", {})
                if args.get("process", "").startswith("blockvolume:") and args.get("volume"):
                    invokes[record["seq"]] = args["volume"]
                continue
            volume = invokes.pop(record.get("of"), None)
            if record["kind"] != "complete" or not volume or record.get("outcome") != "ok":
                continue
            result = record.get("result", {})
            name = Path(result.get("log") or "").name
            row = {
                "label": {"scenario": "maint_restart", "volume": volume},
                "restart_seq": record["seq"],
                "holder_pid": result.get("pid"),
                "holder_log": name or None,
                "dirty_start_cut_ms": None,
            }
            try:
                with (holder_logs / name).open(encoding="utf-8", errors="replace") as log:
                    row.update(measure(log, volume))
            except OSError:
                row["why"] = "restarted holder log is unavailable"
            yield row


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("history", type=Path)
    parser.add_argument("holder_logs", type=Path)
    args = parser.parse_args()
    label = {"scenario": "maint_restart"}
    try:
        rows = list(restart_rows(args.history, args.holder_logs))
    except (OSError, ValueError, KeyError, TypeError) as error:
        rows = [{"label": label, "dirty_start_cut_ms": None, "why": str(error)}]
    if not rows:
        rows = [{"label": label, "dirty_start_cut_ms": None, "why": "no successful holder restart"}]
    for row in rows:
        print(json.dumps(row))


if __name__ == "__main__":
    main()
