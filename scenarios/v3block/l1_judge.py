#!/usr/bin/env python3
"""Run the overload judge with the reviewed L-1 BUSY exception."""

import argparse
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "checkers"))

import overload_judge as oj


REQUIRED_LATENCY = ("write", "read", "cut", "snapshot")


def step_l4(records, step, lo, hi):
    next_start = min(
        (r["mono_ns"] for r in records if r["mono_ns"] > hi and r["kind"] == "observe"
         and r.get("verb") == "load_step" and (r.get("result") or {}).get("edge") == "start"),
        default=float("inf"),
    )
    until = min(hi + int(oj.RECOVERY_S * 1e9), next_start - 1)
    prefixes = [
        (r.get("result") or {}).get("name_prefix") for r in records
        if r["kind"] == "observe" and r.get("verb") == "load_summary" and lo <= r["mono_ns"] <= hi
        and r["result"].get("step") == step and r["result"].get("load") == "snapshot"
    ]
    starts = [
        r for r in records if r["kind"] == "observe" and r.get("verb") == "drain_start"
        and hi < r["mono_ns"] <= until and (r.get("result") or {}).get("step") == step
    ]
    start = None
    if len(prefixes) == len(starts) == 1 and prefixes[0] and starts[0]["result"].get("name_prefix") == prefixes[0]:
        start = starts[0]
    keep = set()
    stuck = []
    if start is not None:
        for inv, comp in oj.product_ops(records):
            if (inv["verb"] == "snapshot_delete" and start["seq"] < inv["seq"] and inv["mono_ns"] <= until
                    and inv["volume"] in start["result"].get("volumes", ())
                    and str((inv.get("args") or {}).get("name", "")).startswith(prefixes[0] + "-")):
                keep.add(inv["seq"])
                if comp is not None and comp["mono_ns"] <= until:
                    keep.add(comp["seq"])
                    code = oj.code_of(comp)
                    if code in oj.STUCK_CODES:
                        stuck.append(f'intent of {inv["volume"]}: delete seq {comp["seq"]} answered {code}')
    # Give the existing L4 probe and busy/stuck checks only the current drain's
    # delete evidence. A late reply is left open inside this recovery window.
    scoped = [r for r in records if r.get("verb") != "snapshot_delete" or r["mono_ns"] <= hi or r["seq"] in keep]
    line, _ = oj.l4(scoped, lo, hi, None, oj.probe_series(records, hi), cell="snapshot")
    # The shared judge stops at the first settled name per volume. A typed
    # stuck reply on any other name in this drain still violates L4.
    additional = [finding for finding in stuck if finding not in line["findings"]]
    return oj.merge_line(line, additional, [])


def require_latency(line, records, lo, hi, baseline, product_dir=oj.DEFAULT_PRODUCT):
    ops = oj.product_ops(records)
    base = oj.settled_latency_records(ops, *baseline[1], product_dir) if baseline else {}
    rated = oj.settled_latency_records(ops, lo, hi, product_dir)
    parts = oj.latency_parts(product_dir)

    def count(samples, verb):
        field = parts.get(verb, {}).get("io")
        return sum(not field or oj.duration(result, field) is not None
                   for _, _, result in samples.get(verb, []))

    missing = []
    for verb in REQUIRED_LATENCY:
        before, after = count(base, verb), count(rated, verb)
        if before < oj.MIN_BASELINE or not after:
            missing.append(f"required latency of {verb}: {before} usable baseline OK, "
                           f"{after} usable 2x OK (need {oj.MIN_BASELINE} and 1)")
    if missing:
        return {**line, "verdict": oj.worst([line["verdict"], oj.UNKNOWN]),
                "findings": line["findings"] + missing}
    return line


def judge_l1(lines, step, budgets, product_dir=oj.DEFAULT_PRODUCT, safety=oj.run_safety):
    result = oj.judge(lines, step, budgets, product_dir=product_dir, safety=safety, cell="snapshot")
    known = []
    result["known_issues"] = {"regrant_writer_busy": {"count": 0, "seqs": known}}
    if "window" not in result:
        return result

    records = oj.hc.read_history(lines)
    lo, hi = result["window"]
    baseline = None
    if step == oj.LATENCY_STEP:
        try:
            baseline = (records, oj.step_window(records, oj.BASELINE_STEP))
        except oj.Unjudged:
            pass

    raw = result["lines"]["L3"]
    contradicted = []
    line = oj.l3(records, lo, hi, step, oj.load_outcomes(product_dir), baseline, contradicted, known=known,
                 product_dir=product_dir)
    result["known_issues"]["regrant_writer_busy"]["count"] = len(known)
    if known:
        result["raw_l3"] = raw
    if step == oj.LATENCY_STEP:
        line = require_latency(line, records, lo, hi, baseline, product_dir)
    result["lines"]["L3"] = line
    result["outcomes_row_contradicted"] = contradicted
    result["raw_l4"] = result["lines"]["L4"]
    result["lines"]["L4"] = step_l4(records, step, lo, hi)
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
