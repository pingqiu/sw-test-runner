"""The cut's guest write pause is flat in the volume's size and candidates, across runs, idle and loaded.

python3 -I pause_flatness.py --run SIZE_BYTES PAUSE.json [PAUSE.json ...] --run SIZE_BYTES PAUSE.json [...] [--json OUT]

Each --run is one run of a scenario at one size: its size_bytes and the CA5 summaries its windows wrote
(cut_attempts.py --write-pause --write-pause-out PAUSE.json; one per window, each of one class, "idle" or "loaded").
A run's value of a class is the max over its windows of max_pause_minus_sync_ns (BarrierPauseNs - SyncNs, the guest
pause less the device sync inside it). A summary counts only when its window read every cut (complete); a window that
did not is no value of its class.

Per class: FAIL when the value at the largest size exceeds the value at the smallest size by more than
FLAT_TOLERANCE_NS; UNKNOWN when any run has no value of the class, or the runs span fewer than two sizes; PASS
otherwise. Several runs at one size: the largest value there. Sizes between the end rows are printed, not compared.
Each run's numbers are printed: pause minus sync, sync, pause and CandidateVisits (also per GiB of the size). When a
class's in-pause sync max grows from the smallest size to the largest, a finding says so ("sync grows with size in
<class>: ..."): the sync is the device's, outside the rule, so it is never a FAIL.
An input that does not read (absent, not JSON, not a CA5 summary, a value that is not a non-negative integer) makes
every class UNKNOWN. The exit code is 0 only when every class passes.
"""
import argparse
import json
import sys

# The allowed growth of pause minus sync (BarrierPauseNs - SyncNs) from the smallest size to the largest, once
# per-candidate work is out of the pause: more is not flat. Its measurements: on one product build from before the
# pause did O(1) work, the idle barrier pause was 1.0 ms at 64 GiB, 1.4 ms at 256 GiB and 2.85 ms at 1 TiB, of which
# the in-pause sync was 0.9 to 1.05 ms; the band is set from those numbers and from the run-to-run spread of the
# in-pause sync at one size. A fixed bound of the rule, not an input.
FLAT_TOLERANCE_NS = 500000
GIB = 1 << 30
FIELDS = ("max_pause_minus_sync_ns", "max_sync_ns", "max_pause_ns")


class Unreadable(ValueError):
    pass


def nonneg(x):
    return isinstance(x, int) and not isinstance(x, bool) and x >= 0


def read_summary(s, where):
    if not isinstance(s, dict) or s.get("check") != "CA5" or not isinstance(s.get("classes"), dict) or \
            not isinstance(s.get("complete"), bool):
        raise Unreadable("%s: not a CA5 summary" % where)
    if not s["complete"]:
        return {}
    out = {}
    for cls, m in s["classes"].items():
        if cls not in ("idle", "loaded") or not isinstance(m, dict) or not all(nonneg(m.get(k)) for k in FIELDS):
            raise Unreadable("%s: class %r without its maxima (non-negative integers)" % (where, cls))
        v = m.get("max_candidate_visits")
        if v is not None and not nonneg(v):
            raise Unreadable("%s: class %r: max_candidate_visits %r" % (where, cls, v))
        out[cls] = {k: m[k] for k in FIELDS}
        out[cls]["visits"] = v
    return out


def merge(classes_list):
    """A run's classes from its windows: per class the largest of each number (visits: None if any is unknown)."""
    out = {}
    for classes in classes_list:
        for cls, m in classes.items():
            if cls not in out:
                out[cls] = dict(m)
                continue
            o = out[cls]
            for k in FIELDS:
                o[k] = max(o[k], m[k])
            o["visits"] = None if None in (o["visits"], m["visits"]) else max(o["visits"], m["visits"])
    return out


def gib(size):
    return ("%d" % (size // GIB)) if size % GIB == 0 else ("%.2f" % (size / GIB))


def run(runs):
    """runs: [(size_bytes, [summary dict, ...]), ...]. Returns (report lines, {class: (verdict, findings)})."""
    try:
        if any(not nonneg(size) or size == 0 for size, _ in runs):
            raise Unreadable("a size is not a positive integer")
        rows = [(size, merge(read_summary(s, "run %d (%s GiB) summary %d" % (i + 1, gib(size), j + 1))
                             for j, s in enumerate(sums))) for i, (size, sums) in enumerate(runs)]
    except Unreadable as e:
        return ["input: %s" % e], {c: ("UNKNOWN", ["input: %s" % e]) for c in ("idle", "loaded")}
    report = []
    for size, classes in sorted(rows, key=lambda r: r[0]):
        for cls in sorted(classes):
            m = classes[cls]
            visits = "-" if m["visits"] is None else "%d (%.2f per GiB)" % (m["visits"], m["visits"] / (size / GIB))
            report.append("%s GiB (%d B) %s: pause-sync %d ns, sync %d ns, pause %d ns, CandidateVisits %s" % (
                gib(size), size, cls, m["max_pause_minus_sync_ns"], m["max_sync_ns"], m["max_pause_ns"], visits))
        if not classes:
            report.append("%s GiB (%d B): no complete window" % (gib(size), size))
    verdicts = {}
    sizes = sorted({size for size, _ in rows})
    for cls in ("idle", "loaded"):
        missing = [size for size, classes in rows if cls not in classes]
        if missing:
            verdicts[cls] = ("UNKNOWN", ["no complete %s window in the run%s at %s GiB" % (
                cls, "" if len(missing) == 1 else "s", ", ".join(gib(s) for s in missing))])
            continue
        if len(sizes) < 2:
            verdicts[cls] = ("UNKNOWN", ["the runs span one size (%s GiB): flatness needs two" % gib(sizes[0]) if sizes else
                                         "no run"])
            continue
        at = lambda size, k="max_pause_minus_sync_ns": max(classes[cls][k] for s, classes in rows if s == size)
        lo, hi = at(sizes[0]), at(sizes[-1])
        note = "%d ns at %s GiB -> %d ns at %s GiB: %+d ns" % (lo, gib(sizes[0]), hi, gib(sizes[-1]), hi - lo)
        if hi - lo > FLAT_TOLERANCE_NS:
            verdicts[cls] = ("FAIL", [note + " > %d ns: the pause grows with the size" % FLAT_TOLERANCE_NS])
        else:
            verdicts[cls] = ("PASS", [note + " <= %d ns" % FLAT_TOLERANCE_NS])
        # the in-pause sync is reported, never judged: its growth with the size is a finding
        slo, shi = at(sizes[0], "max_sync_ns"), at(sizes[-1], "max_sync_ns")
        if shi > slo:
            verdicts[cls][1].append("sync grows with size in %s: %d ns at %s GiB -> %d ns at %s GiB" % (
                cls, slo, gib(sizes[0]), shi, gib(sizes[-1])))
    return report, verdicts


def main(argv):
    p = argparse.ArgumentParser(description="the cut's guest write pause is flat across sizes, idle and loaded")
    p.add_argument("--run", nargs="+", action="append", required=True, metavar=("SIZE_BYTES", "PAUSE.json"),
                   help="one run: its size_bytes, then the CA5 summaries of its windows")
    p.add_argument("--json")
    a = p.parse_args(argv)
    runs, err = [], None
    for r in a.run:
        if len(r) < 2 or not r[0].isdigit():
            p.error("--run SIZE_BYTES PAUSE.json [PAUSE.json ...]")
        sums = []
        for f in r[1:]:
            try:
                with open(f, encoding="utf-8") as fh:
                    sums.append(json.load(fh))
            except (OSError, UnicodeDecodeError, ValueError) as e:
                err = err or "input %s: %s" % (f, e)
        runs.append((int(r[0]), sums))
    if err:
        report, verdicts = ["input: " + err], {c: ("UNKNOWN", [err]) for c in ("idle", "loaded")}
    else:
        report, verdicts = run(runs)
    for line in report:
        print(line)
    for cls in sorted(verdicts):
        x, f = verdicts[cls]
        print("%s %s: %s" % (cls, x, "; ".join(f)))
    if a.json:
        with open(a.json, "w", encoding="utf-8", newline="\n") as fh:
            json.dump({"report": report, "verdicts": {k: {"verdict": x, "findings": f} for k, (x, f) in verdicts.items()}}, fh, indent=1)
    return 0 if all(x == "PASS" for x, _ in verdicts.values()) else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
