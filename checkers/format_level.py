"""Checker of the cluster's store format level over one run, from the run's history.

python3 -I format_level.py HISTORY.jsonl [--json OUT.json]

The run reads the level with v3_op_format_level (`sw-block cluster format-level --master ADDR`) at its start (after
the master is up, before any volume is created: the level the stores are created at) and at its end. Each reading is
an observation of the model's state FormatGate.level (the master's durable, raise-only cluster level), not an action:
{"kind": "observe", "verb": "format_level", "result": {"observes": "FormatGate.level", "at": "start" | "end",
"answer": "ok" | "unknown", "format_level": N (ok only), "exit": code, "detail": ...}}, with no op.

  FL1  the level read at the start and at the end is EXPECTED_FORMAT_LEVEL on every reading. FAIL when an ok reading
       names another level (FAIL wins); UNKNOWN, never PASS, when a point has no reading, a reading is unknown or its
       level is not a non-negative integer, a reading names another point, or the history does not read (a line that
       is not a JSON record, or no end record: not the whole run); PASS otherwise.
The exit code is 0 only when FL1 passes.
"""
import argparse
import json
import sys

# A new cluster starts at format level 1: a master with no prior state assigns level 1 to every store it creates. A
# fixed expectation of the gate, not an input: no scenario or flag changes it.
EXPECTED_FORMAT_LEVEL = 1
POINTS = ("start", "end")


def level_of(r):
    v = r.get("format_level")
    return v if isinstance(v, int) and not isinstance(v, bool) and v >= 0 else None


def judge(text):
    """(verdict, findings) of FL1 over the history's text."""
    recs = []
    for n, line in enumerate(text.splitlines(), 1):
        if not line.strip():
            continue
        try:
            r = json.loads(line)
        except ValueError:
            return "UNKNOWN", ["history line %d: not JSON" % n]
        if not isinstance(r, dict) or not isinstance(r.get("kind"), str):
            return "UNKNOWN", ["history line %d: not a record" % n]
        recs.append(r)
    if not recs or recs[-1]["kind"] != "end":
        return "UNKNOWN", ["the history has no end record: it is not the whole run"]
    readings = [r.get("result") if isinstance(r.get("result"), dict) else {} for r in recs
                if r["kind"] == "observe" and r.get("verb") == "format_level"]
    fails, unknown = [], []
    for res in readings:
        at = res.get("at")
        if at not in POINTS:
            unknown.append("a format-level reading at %r, not the run's start or end" % (at,))
            continue
        lv = level_of(res)
        if res.get("answer") != "ok":
            unknown.append("%s: the level was not read (%s): %s" % (at, res.get("answer"), res.get("detail", "")))
        elif lv is None:
            unknown.append("%s: an ok reading without a level (a non-negative integer): %r" % (at, res.get("format_level")))
        elif lv != EXPECTED_FORMAT_LEVEL:
            fails.append("%s: format level %d, want %d (a new cluster starts at level %d)" % (at, lv, EXPECTED_FORMAT_LEVEL, EXPECTED_FORMAT_LEVEL))
    for at in POINTS:
        if not any(r.get("at") == at for r in readings):
            unknown.append("no format-level reading at the run's %s" % at)
    if fails:
        return "FAIL", fails + unknown
    if unknown:
        return "UNKNOWN", unknown
    return "PASS", ["%s: format level %d" % (at, EXPECTED_FORMAT_LEVEL) for at in POINTS]


def main(argv):
    p = argparse.ArgumentParser(description="the cluster's store format level at the run's start and end")
    p.add_argument("history")
    p.add_argument("--json")
    a = p.parse_args(argv)
    try:
        with open(a.history, encoding="utf-8") as fh:
            v, f = judge(fh.read())
    except (OSError, UnicodeDecodeError) as e:
        v, f = "UNKNOWN", ["input %s: %s" % (a.history, e)]
    if a.json:
        with open(a.json, "w", encoding="utf-8", newline="\n") as fh:
            json.dump({"verdicts": {"FL1": {"verdict": v, "findings": f}}}, fh, indent=1)
    print("FL1 %s: %s" % (v, "; ".join(f)))
    return 0 if v == "PASS" else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
