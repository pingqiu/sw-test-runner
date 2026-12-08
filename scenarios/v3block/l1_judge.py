#!/usr/bin/env python3
"""Run the unchanged overload judge with the reviewed L-1 BUSY exception."""

import argparse
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "checkers"))

import overload_judge as oj


def judge_l1(lines, step, budgets, product_dir=oj.DEFAULT_PRODUCT, safety=oj.run_safety):
    result = oj.judge(lines, step, budgets, product_dir=product_dir, safety=safety)
    known = []
    result["known_issues"] = {"regrant_writer_busy": {"count": 0, "seqs": known}}
    raw = result["lines"]["L3"]
    if raw["verdict"] != oj.FAIL or "window" not in result:
        return result

    records = oj.hc.read_history(lines)
    lo, hi = result["window"]
    baseline = None
    if step == oj.LATENCY_STEP:
        try:
            baseline = (records, oj.step_window(records, oj.BASELINE_STEP))
        except oj.Unjudged:
            pass
    contradicted = []
    # Supply the same exact-match collector as the shared failover judge.
    # Rejudge the unmodified history so missing replies, other untyped
    # errors, and p99 failures remain visible in the same L3 line.
    line = oj.l3(records, lo, hi, step, oj.load_outcomes(product_dir), baseline, contradicted, known=known)
    if known:
        result["raw_l3"] = raw
        result["known_issues"]["regrant_writer_busy"]["count"] = len(known)
        result["lines"]["L3"] = line
        result["outcomes_row_contradicted"] = contradicted
        result["verdict"] = oj.worst(v["verdict"] for v in result["lines"].values())
        if result["verdict"] == oj.KNOWN_ISSUE:
            result["summary"] = oj.KNOWN_ISSUE_SUMMARY
    return result


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("history", type=Path)
    p.add_argument("--step", required=True, choices=oj.STEPS)
    p.add_argument("--budgets", required=True, type=Path)
    p.add_argument("--product", default=oj.DEFAULT_PRODUCT)
    args = p.parse_args()
    oj.hc.load_product(args.product)
    try:
        result = judge_l1(
            args.history.read_text(encoding="utf-8").splitlines(),
            args.step,
            json.loads(args.budgets.read_text(encoding="utf-8")),
            product_dir=args.product,
        )
    except (OSError, ValueError) as exc:
        p.exit(2, f"{exc}\n")
    print(json.dumps(result, sort_keys=True))
    return {oj.PASS: 0, oj.FAIL: 1, oj.UNKNOWN: 3, oj.KNOWN_ISSUE: 4}[result["verdict"]]


if __name__ == "__main__":
    raise SystemExit(main())
