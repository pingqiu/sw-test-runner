"""Review oracle for the late-window partition, consuming a normalized dispatch receipt.

The caller supplies independent dispatch targets and observed run end. A
crossing operation is late while it is in flight, even if invoked earlier.
Rates count actual dispatches in complete hours anchored at late start.
"""

from collections import Counter
from fractions import Fraction
import json
import sys

HOUR = 3_600_000_000_000
MAX_AGE = 9_000_000_000_000
RW = {"read", "write"}


def violations(e):
    start, end = e["late_start_ns"], e["run_end_ns"]
    idle, steady, pool = set(e["idle"]), e["steady"], e["pool"]
    errors = set()
    if end < e["planned_end_ns"]:
        errors.add("run_ended_early")
    if idle | steady.keys() != set(e["rg_population"]):
        errors.add("population_mismatch")
    if end <= start or len(steady) < 2 or idle & steady.keys() or idle & pool.keys() or steady.keys() & pool.keys():
        errors.add("manifest")
    if sum(Fraction(row["rate"]) for row in steady.values()) > Fraction(e["budget"]):
        errors.add("quota_budget")
    if any(Fraction(row["rate"]) <= 0 or Fraction(row["rate"]) != Fraction(row["early_rate"]) for row in steady.values()):
        errors.add("quota_early_rate")
    if type(e["excluded_late_delete"]) is not int or e["excluded_late_delete"] != 0:
        errors.add("rg_exclusion")

    operations = e["dispatched"]
    creates = {}
    for op in operations:
        if op["verb"] == "create" and op.get("outcome") == "ok" and len(op["targets"]) == 1 and op["complete_ns"] is not None:
            creates.setdefault(op["targets"][0], []).append(op)
    for volume, born in pool.items():
        proof = creates.get(volume, [])
        if (not start <= born <= end or end - born >= MAX_AGE or len(proof) != 1
                or proof[0]["invoke_ns"] < start or proof[0]["complete_ns"] != born):
            errors.add("pool_birth_or_age")

    counts = Counter()
    for op in operations:
        invoked, completed = op["invoke_ns"], op["complete_ns"]
        if invoked > end or (completed is not None and completed < start):
            continue
        targets = set(op["targets"])
        if not targets or targets - idle - steady.keys() - pool.keys():
            errors.add("unscoped_or_off_pool")
        if targets & idle:
            errors.add("idle_operation")
        on_steady = targets & steady.keys()
        if on_steady:
            if op["verb"] not in RW or len(targets) != 1:
                errors.add("steady_verb_or_scope")
            elif invoked >= start:
                counts[(invoked - start) // HOUR, next(iter(on_steady))] += 1
        for target in targets & pool.keys():
            if op["verb"] != "create" and invoked < pool[target]:
                errors.add("pool_operation_before_birth")
    for volume, row in steady.items():
        rate = Fraction(row["rate"])
        for hour in range(max(0, (end - start) // HOUR)):
            # Fractional rates use cumulative integer dispatch targets.
            if counts[hour, volume] != int(rate * (hour + 1)) - int(rate * hour):
                errors.add("steady_hour_rate")
    return sorted(errors)


if __name__ == "__main__":
    with open(sys.argv[1], encoding="utf-8") as receipt:
        failures = violations(json.load(receipt))
    print(json.dumps(failures))
    sys.exit(bool(failures))


