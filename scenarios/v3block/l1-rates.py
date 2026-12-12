#!/usr/bin/env python3
"""Compute independent Plan A rates from three completed L-1 calibration bundles."""

import argparse
import hashlib
import json
import math
from pathlib import Path
from statistics import median


CALIBRATION_SECONDS = 15 * 60
CALIBRATION_VERBS = {"write", "cut", "snapshot", "snapshot_delete"}


def measured_rates(path):
    rates = {}
    closed = False
    digest = hashlib.sha256()
    edges = []
    summaries = []
    pending = {}
    answered = []
    with path.open("rb") as history:
        for line in history:
            digest.update(line)
            rec = json.loads(line)
            if closed:
                raise ValueError(f"{path}: records after the history end")
            closed = rec["kind"] == "end"
            result = rec.get("result") or {}
            verb = rec.get("verb")
            if rec["kind"] == "invoke" and verb in CALIBRATION_VERBS and rec.get("volume") == "v001":
                if not (rec.get("args") or {}).get("probe"):
                    pending[rec["seq"]] = rec
            if rec["kind"] == "complete" and (inv := pending.pop(rec["of"], None)) is not None:
                if rec.get("outcome") == "ok":
                    answered.append((inv["verb"], inv["mono_ns"], rec["mono_ns"]))
            if verb == "load_step":
                edges.append((result.get("step"), result.get("edge"), rec["mono_ns"]))
            if verb != "load_summary":
                continue
            summaries.append(rec["mono_ns"])
            if result.get("step") != "baseline":
                raise ValueError(f"{path}: calibration contains a rated load")
            if result.get("mode") == "drain":
                continue
            kind = {"capacity": "write", "snapshot": "snapshot"}.get(result.get("load"))
            if kind is None or kind in rates or result.get("mode") != "inflight" or result.get("inflight") != 1:
                raise ValueError(f"{path}: unexpected or duplicate closed-loop load")
            rate = result.get("achieved_rate")
            by = result.get("by_outcome") or {}
            verbs = ("write", "cut") if kind == "write" else ("snapshot", "snapshot_delete")
            if (
                not isinstance(rate, (int, float)) or isinstance(rate, bool)
                or not math.isfinite(rate) or rate <= 0 or result.get("errors")
                or result.get("volumes") != ["v001"]
                or result.get("duration_seconds") != CALIBRATION_SECONDS
                or result.get("started") != result.get("completed")
                or any(by.get(verb, {}).get("ok", 0) < 1 for verb in verbs)
            ):
                raise ValueError(f"{path}: incomplete or unusable {kind} calibration")
            rates[kind] = rate
    if not closed or set(rates) != {"write", "snapshot"}:
        raise ValueError(f"{path}: expected a closed history with both calibration results")
    if [(step, edge) for step, edge, _ in edges] != [("baseline", "start"), ("baseline", "stop")]:
        raise ValueError(f"{path}: expected one baseline start and stop")
    lo, hi = edges[0][2], edges[1][2]
    if hi - lo < CALIBRATION_SECONDS * 10**9 or not all(lo <= t <= hi for t in summaries):
        raise ValueError(f"{path}: expected both summaries within a 15-minute baseline")
    verbs = {verb for verb, sent, done in answered if lo <= sent <= done <= hi}
    if verbs != CALIBRATION_VERBS:
        raise ValueError(f"{path}: missing successful baseline traffic: {sorted(CALIBRATION_VERBS - verbs)}")
    provenance = {"path": str(path), "sha256": digest.hexdigest(), "start_ns": lo, "stop_ns": hi}
    return rates, provenance


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("history", type=Path, nargs=3)
    args = parser.parse_args()
    try:
        if len({p.resolve() for p in args.history}) != 3:
            raise ValueError("provide three distinct calibration histories")
        samples, histories = zip(*(measured_rates(p) for p in args.history))
        if len({item["sha256"] for item in histories}) != 3:
            raise ValueError("calibration histories must come from three distinct runs")
        report = {}
        for kind in ("write", "snapshot"):
            rates = [run[kind] for run in samples]
            base = median(rates)
            report[kind] = {"samples": rates, "median": base, "spread": (max(rates) - min(rates)) / base}
        stable = all(x["spread"] <= 0.20 for x in report.values())
        print(json.dumps({"stable": stable, "histories": histories, **report}, allow_nan=False))
        return 0 if stable else 3
    except (OSError, TypeError, KeyError, ValueError) as exc:
        parser.exit(2, f"{exc}\n")


if __name__ == "__main__":
    raise SystemExit(main())
