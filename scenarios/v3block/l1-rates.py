#!/usr/bin/env python3
"""Compute independent Plan A rates from three completed L-1 calibration bundles."""

import argparse
import json
import math
from pathlib import Path
from statistics import median


def measured_rates(path):
    rates = {}
    closed = False
    with path.open(encoding="utf-8") as history:
        for line in history:
            rec = json.loads(line)
            if closed:
                raise ValueError(f"{path}: records after the history end")
            closed = rec["kind"] == "end"
            result = rec.get("result") or {}
            if rec.get("verb") != "load_summary":
                continue
            if result.get("step") != "baseline":
                raise ValueError(f"{path}: calibration contains a rated load")
            if result.get("mode") == "drain":
                continue
            kind = {"capacity": "write", None: "snapshot"}.get(result.get("load"))
            if kind is None or kind in rates or result.get("mode") != "inflight" or result.get("inflight") != 1:
                raise ValueError(f"{path}: unexpected or duplicate closed-loop load")
            rate = result.get("achieved_rate")
            by = result.get("by_outcome") or {}
            verbs = ("write", "cut") if kind == "write" else ("snapshot", "snapshot_delete")
            if (
                not isinstance(rate, (int, float)) or isinstance(rate, bool)
                or not math.isfinite(rate) or rate <= 0 or result.get("errors")
                or result.get("volumes") != ["v001"]
                or result.get("started") != result.get("completed")
                or any(by.get(verb, {}).get("ok", 0) < 1 for verb in verbs)
            ):
                raise ValueError(f"{path}: incomplete or unusable {kind} calibration")
            rates[kind] = rate
    if not closed or set(rates) != {"write", "snapshot"}:
        raise ValueError(f"{path}: expected a closed history with both calibration results")
    return rates


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("history", type=Path, nargs=3)
    args = parser.parse_args()
    try:
        if len({p.resolve() for p in args.history}) != 3:
            raise ValueError("provide three distinct calibration histories")
        samples = [measured_rates(p) for p in args.history]
        report = {}
        for kind in ("write", "snapshot"):
            rates = [run[kind] for run in samples]
            base = median(rates)
            report[kind] = {"samples": rates, "median": base, "spread": (max(rates) - min(rates)) / base}
        stable = all(x["spread"] <= 0.20 for x in report.values())
        print(json.dumps({"stable": stable, **report}, allow_nan=False))
        return 0 if stable else 3
    except (OSError, TypeError, KeyError, ValueError) as exc:
        parser.exit(2, f"{exc}\n")


if __name__ == "__main__":
    raise SystemExit(main())
