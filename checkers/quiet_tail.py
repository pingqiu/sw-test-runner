"""Extra quiet-tail assertion for the existing normalized dispatch receipt."""

import json
import sys


def violations(receipt):
    start, end = receipt["late_start_ns"], receipt["run_end_ns"]
    steady = receipt["steady"]
    forbidden = []
    for operation in receipt["dispatched"]:
        invoked, completed = operation["invoke_ns"], operation["complete_ns"]
        if invoked > end or (completed is not None and completed < start):
            continue
        targets = operation["targets"]
        if operation["verb"] not in {"read", "write"} or len(targets) != 1 or targets[0] not in steady:
            forbidden.append(operation)
    return forbidden


if __name__ == "__main__":
    with open(sys.argv[1], encoding="utf-8") as source:
        rejected = violations(json.load(source))
    print(json.dumps({"forbidden_late_count": len(rejected), "violations": rejected}))
    sys.exit(bool(rejected))
