"""The cut's guest write pause is flat in the volume's size and candidates, across runs, idle and loaded.

python3 -I pause_flatness.py --run SIZE_BYTES PAUSE.json [PAUSE.json ...] --run SIZE_BYTES PAUSE.json [...] [--json OUT]
python3 -I pause_flatness.py --row1-gate RUN_DIR RUN_DIR RUN_DIR [--json OUT]
(either with --sync-flat: the in-pause sync judged too)

Each run is one run of a scenario at one size, with the CA5 summaries its windows wrote (cut_attempts.py --write-pause
--write-pause-out PAUSE.json; one per window, each of one class, "idle" or "loaded"). A run's value of a class is the
max over its complete windows (every cut read) of max_pause_minus_sync_ns (BarrierPauseNs - SyncNs, the guest pause
less the device sync inside it).

Per class: FAIL when the value at the largest size exceeds the value at the smallest size by more than
FLAT_TOLERANCE_NS and no unread window can undo it (every run at the smallest size has the class measured and no
incomplete window of it: an unread window there may hold a larger value, one at a larger size only raises it).
Otherwise UNKNOWN when any run has no complete window of the class, any run has an incomplete window of it (it may hold
the largest pause; a window whose class is not known counts for every class), or the runs span fewer than two sizes;
PASS otherwise. Several runs at one size: the largest value there. Sizes between the end rows are printed, not
compared. Each run's numbers are printed: pause minus sync, sync, pause and CandidateVisits (also per GiB of the size),
and beside them, informational only, the barrier's release and pause + release (max_barrier_release_ns,
max_pause_plus_release_ns; "not reported" when a window lacks them or a value is not a non-negative integer, and,
with the count, when the run has an incomplete window of the class, or one whose class is not known, which may hold
the largest release): no verdict reads them.
When a class's in-pause sync max grows from the smallest size to the largest, a finding says so ("sync grows with size
in <class>: ..."): the sync is the device's, outside the rule, so it is never a FAIL. With --sync-flat (the rerun after
the product bounds the pre-barrier tail, so the in-pause sync must not grow with the size) a check "<class>-sync" judges
the in-pause sync max the same way, instead of the finding line. With every run carrying a valid flush calibration (in
--run mode a file among its summaries with check "flush-calibration"; with --row1-gate its artifacts'
flush-calibration.json), the tolerance is the cohort's largest p99 + IDLE_SYNC_SPREAD_NS: FAIL above it (proven as for
the pause). A calibration counts only bound to the WAL's filesystem: the run's identified durable roots (check
"durable-root"; with --row1-gate its artifacts' durable-root.*.json) must all be on the calibrated filesystem (st_dev
and device), the calibrated directory one of them, and it must have measured 1 MiB blocks. With any run uncalibrated, a growth above SYNC_FLAT_TOLERANCE_NS is UNKNOWN, never FAIL. UNKNOWN on the
same unread or missing windows; PASS otherwise.

--run SIZE_BYTES names a run's size on the command line. A summary that records its run (cut_attempts.py --history
--build: "run": {"size_bytes", "product", ...}) and contradicts that size is a relabelled run: the "cohort" check FAILs.

--row1-gate binds the cohort to the runs' own records instead: each RUN_DIR is a run's results (or artifacts)
directory, holding its *.pause.json summaries, and each summary's run block gives the run's size (the size its history
says the volume was created at) and product (the commit its build receipt names). The "cohort" check:
  FAIL      the records prove the cohort is not the row's: two product commits (mixed builds), a size outside
            ROW1_SIZES_GIB, or one size in two runs (e.g. a relabelled run);
  UNKNOWN   the records cannot bind it: a run with no summary, a summary without its run block, a size or product the
            records did not establish, a dirty product build, one run's summaries disagreeing, or a row size with no
            run;
  PASS      exactly the sizes of ROW1_SIZES_GIB, one run each, one clean product commit across them.
The flatness of each class is then judged as above on the recorded sizes.

An input that does not read (absent, not JSON, not a CA5 summary, a value that is not a non-negative integer) makes
every class UNKNOWN. The exit code is 0 only when every check passes.
"""
import argparse
import json
import os
import re
import sys

# The allowed growth of pause minus sync (BarrierPauseNs - SyncNs) from the smallest size to the largest, once
# per-candidate work is out of the pause: more is not flat. Its measurements: on one product build from before the
# pause did O(1) work, the idle barrier pause was 1.0 ms at 64 GiB, 1.4 ms at 256 GiB and 2.85 ms at 1 TiB, of which
# the in-pause sync was 0.9 to 1.05 ms; the band is set from those numbers and from the run-to-run spread of the
# in-pause sync at one size. A fixed bound of the rule, not an input.
FLAT_TOLERANCE_NS = 500000
# --sync-flat, once the pre-barrier sync bounds what the pause flushes to the product's 1 MiB tail: a tail anywhere
# between 0 and 1 MiB is legal at any size, so the in-pause sync max may grow from the smallest size to the largest by
# the device's flush of 1 MiB plus the idle sync's own spread. The flush is measured on each run's device (its flush
# calibration, scenarios/v3block/flush-calibration.sh): with every run calibrated, the tolerance is the largest p99 of
# the cohort + IDLE_SYNC_SPREAD_NS. Without a calibration the device's flush cost is not known (a slower device flushes
# a legal 1 MiB tail in about 5 ms), so a growth over SYNC_FLAT_TOLERANCE_NS is UNKNOWN, never FAIL; a smaller one
# PASSes. Its basis: before the bound the loaded first cut's sync grew from 0.12 ms at 64 GiB to 4.75 ms at 256 GiB
# (+4.63 ms, the defect) and a build with the bound measured 0.14 ms at 64 GiB. Fixed bounds of the rule, not inputs.
SYNC_FLAT_TOLERANCE_NS = 1000000
# The idle in-pause sync's measured spread: 0.71 to 0.82 ms at every size (0.11 ms apart).
IDLE_SYNC_SPREAD_NS = 110000
# A calibration counts only with at least this many timed runs (the scenario takes 50).
CALIBRATION_MIN_RUNS = 50
# A calibration measures the flush of the pre-barrier tail bound: blocks of the product's preSyncTailBound, 1 MiB.
CALIBRATION_BLOCK_BYTES = 1 << 20
GIB = 1 << 30
FIELDS = ("max_pause_minus_sync_ns", "max_sync_ns", "max_pause_ns")
# CA5's barrier release (outside the guest pause) and pause + release: printed beside the figures, never judged.
RELEASE_FIELDS = ("max_barrier_release_ns", "max_pause_plus_release_ns")
CLASSES = ("idle", "loaded")
# The release gate's row-1 cohort: one run at each of these sizes, of one product build.
ROW1_SIZES_GIB = (64, 256, 1024)
SHA = re.compile(r"[0-9a-f]{40}$")


class Unreadable(ValueError):
    pass


def nonneg(x):
    return isinstance(x, int) and not isinstance(x, bool) and x >= 0


def read_summary(s, where):
    """(its classes' maxima, the classes it left unread, its run block or None)."""
    if not isinstance(s, dict) or s.get("check") != "CA5" or not isinstance(s.get("classes"), dict) or \
            not isinstance(s.get("complete"), bool):
        raise Unreadable("%s: not a CA5 summary" % where)
    run = s.get("run") if isinstance(s.get("run"), dict) else None
    if not s["complete"]:
        # an unread window may hold the largest pause of its class; one whose class is not known, of every class
        return {}, ({s["class"]} if s.get("class") in CLASSES else set(CLASSES)), run
    out = {}
    for cls, m in s["classes"].items():
        if cls not in CLASSES or not isinstance(m, dict) or not all(nonneg(m.get(k)) for k in FIELDS):
            raise Unreadable("%s: class %r without its maxima (non-negative integers)" % (where, cls))
        v = m.get("max_candidate_visits")
        if v is not None and not nonneg(v):
            raise Unreadable("%s: class %r: max_candidate_visits %r" % (where, cls, v))
        out[cls] = {k: m[k] for k in FIELDS}
        out[cls]["visits"] = v
        # the barrier's release and pause + release (informational, never judged): a value that is not a
        # non-negative integer, or absent (an older build), is not reported, and never makes the input unreadable
        for k in RELEASE_FIELDS:
            out[cls][k] = m.get(k) if nonneg(m.get(k)) else None
    return out, set(), run


def read_calibration(c, roots):
    """(p99 in ns, None) of a run's flush calibration (check "flush-calibration"), its p99 recomputed from its samples
    (nearest rank), or (None, why) when it does not count: not CALIBRATION_BLOCK_BYTES blocks, fewer than
    CALIBRATION_MIN_RUNS samples, a sample that is not a positive integer, a count or a recorded p99 its samples do not
    give; or not bound to the WAL's filesystem: roots are the durable roots the run identified after each holder's
    start (check "durable-root": path, st_dev, device), and every one must be on the calibrated filesystem (the same
    st_dev and device), the calibrated directory one of them."""
    if not isinstance(c, dict) or c.get("check") != "flush-calibration":
        return None, "no flush calibration"
    if c.get("block_bytes") != CALIBRATION_BLOCK_BYTES:
        return None, "the calibration's blocks are %r bytes, not %d" % (c.get("block_bytes"), CALIBRATION_BLOCK_BYTES)
    samples = c.get("samples_ns")
    if not isinstance(samples, list) or len(samples) < CALIBRATION_MIN_RUNS or c.get("n") != len(samples) or \
            not all(nonneg(x) and x > 0 for x in samples):
        return None, "the calibration's samples are not at least %d positive integers counted by n" % CALIBRATION_MIN_RUNS
    p99 = sorted(samples)[(len(samples) * 99 + 99) // 100 - 1]
    if c.get("p99_ns") != p99:
        return None, "the calibration's p99 %r is not its samples' %d" % (c.get("p99_ns"), p99)
    ident = (c.get("st_dev"), c.get("device"))
    if not isinstance(c.get("dir"), str) or not nonneg(ident[0]) or not isinstance(ident[1], str) or not ident[1]:
        return None, "the calibration records no filesystem identity (dir, st_dev, device)"
    if not roots:
        return None, "the run identified no durable root: the calibration is not bound to the WAL's filesystem"
    # every identified root must be a whole identity: one that did not read leaves its filesystem unknown
    broken = [r.get("unreadable") or str(r.get("path")) for r in roots
              if r.get("unreadable") or not isinstance(r.get("path"), str) or not r.get("path") or not nonneg(r.get("st_dev"))
              or not isinstance(r.get("device"), str) or not r.get("device")]
    if broken:
        return None, "a durable root's identity does not read (%s): its filesystem is unknown" % ", ".join(broken)
    off = [r.get("path") for r in roots if (r.get("st_dev"), r.get("device")) != ident]
    if off:
        return None, "the calibration (st_dev %s, %s) is not on the durable root's filesystem of %s" % (ident[0], ident[1], ", ".join(map(str, off)))
    if c["dir"] not in [r.get("path") for r in roots]:
        return None, "the calibration measured %s, not a durable root of the run (%s)" % (c["dir"], ", ".join(str(r.get("path")) for r in roots))
    return p99, None


def is_calibration(x):
    return isinstance(x, dict) and x.get("check") in ("flush-calibration", "durable-root")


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
            for k in RELEASE_FIELDS:
                o[k] = None if None in (o[k], m[k]) else max(o[k], m[k])
    return out


def gib(size):
    return ("%d" % (size // GIB)) if size % GIB == 0 else ("%.2f" % (size / GIB))


def run(runs, sync_flat=False):
    """runs: [(size_bytes, [summary dict, ...]), ...]. Returns (report lines, {check: (verdict, findings)}): one check
    per class, "<class>-sync" per class with sync_flat, and "cohort" when a summary's recorded size contradicts its
    run's size."""
    try:
        if any(not nonneg(size) or size == 0 for size, _ in runs):
            raise Unreadable("a size is not a positive integer")
        rows, relabelled, p99s, unread_n = [], [], [], []
        for i, (size, sums) in enumerate(runs):
            # a run's flush calibration travels with its summaries: exactly one valid one calibrates it
            cals = [x for x in sums if isinstance(x, dict) and x.get("check") == "flush-calibration"]
            roots = [x for x in sums if isinstance(x, dict) and x.get("check") == "durable-root"]
            p99, why = read_calibration(cals[0], roots) if len(cals) == 1 else (None, "%d flush calibrations" % len(cals))
            p99s.append((size, p99, why))
            sums = [x for x in sums if not is_calibration(x)]
            read = [read_summary(s, "run %d (%s GiB) summary %d" % (i + 1, gib(size), j + 1)) for j, s in enumerate(sums)]
            rows.append((size, merge(c for c, _, _ in read), set().union(*[u for _, u, _ in read]) if read else set()))
            # per class, how many of the run's windows were not read whole (an unknown class counts for every class):
            # the release maxima are informational and are not reported for a class with any such window
            unread_n.append({c: sum(1 for _, u, _ in read if c in u) for c in CLASSES})
            for _, _, r in read:
                recorded = (r or {}).get("size_bytes")
                if nonneg(recorded) and recorded > 0 and recorded != size:
                    relabelled.append("run %d is labelled %s GiB but its records say %s GiB" % (i + 1, gib(size), gib(recorded)))
    except Unreadable as e:
        return ["input: %s" % e], {c: ("UNKNOWN", ["input: %s" % e]) for c in CLASSES}
    report = []
    for (size, classes, unread), n_unread in sorted(zip(rows, unread_n), key=lambda r: r[0][0]):
        for cls in sorted(classes):
            m = classes[cls]
            visits = "-" if m["visits"] is None else "%d (%.2f per GiB)" % (m["visits"], m["visits"] / (size / GIB))
            if n_unread[cls]:
                # an unread window may hold the largest release: its class's release maxima are not reported
                rel = "release not reported (%d incomplete %s window%s: not every cut read)" % (
                    n_unread[cls], cls, "" if n_unread[cls] == 1 else "s")
            elif m["max_barrier_release_ns"] is None or m["max_pause_plus_release_ns"] is None:
                rel = "release not reported"
            else:
                rel = "release %d ns, pause+release %d ns (informational)" % (
                    m["max_barrier_release_ns"], m["max_pause_plus_release_ns"])
            report.append("%s GiB (%d B) %s: pause-sync %d ns, sync %d ns, pause %d ns, CandidateVisits %s, %s" % (
                gib(size), size, cls, m["max_pause_minus_sync_ns"], m["max_sync_ns"], m["max_pause_ns"], visits, rel))
        for cls in sorted(unread):
            report.append("%s GiB (%d B) %s: an incomplete window (not every cut read)" % (gib(size), size, cls))
        if not classes and not unread:
            report.append("%s GiB (%d B): no complete window" % (gib(size), size))
    for size, p99, why in sorted(p99s, key=lambda r: r[0]):
        report.append("%s GiB (%d B): flush calibration %s" % (gib(size), size, "p99 %d ns" % p99 if p99 is not None else "not counted: " + why))
    uncalibrated = [size for size, p99, _ in p99s if p99 is None]
    sync_tol = max(p99 for _, p99, _ in p99s) + IDLE_SYNC_SPREAD_NS if p99s and not uncalibrated else None
    verdicts = {}
    sizes = sorted({size for size, _, _ in rows})
    for cls in CLASSES:
        missing = [size for size, classes, _ in rows if cls not in classes]
        unread = [size for size, _, u in rows if cls in u]
        unknown = []
        if missing:
            unknown.append("no complete %s window in the run%s at %s GiB" % (cls, "" if len(missing) == 1 else "s",
                                                                               ", ".join(gib(s) for s in missing)))
        if unread:
            unknown.append("an incomplete %s window (not every cut read) in the run%s at %s GiB: it may hold the largest "
                           "pause" % (cls, "" if len(unread) == 1 else "s", ", ".join(gib(s) for s in unread)))
        key = cls + "-sync"
        if len(sizes) < 2:
            verdicts[cls] = ("UNKNOWN", unknown + ["the runs span one size (%s GiB): flatness needs two" % gib(sizes[0])
                                                   if sizes else "no run"])
            if sync_flat:
                verdicts[key] = ("UNKNOWN", list(verdicts[cls][1]))
            continue
        lo_size, hi_size = sizes[0], sizes[-1]
        at = lambda size, k="max_pause_minus_sync_ns": max([classes[cls][k] for s, classes, _ in rows if s == size and cls in classes],
                                                         default=None)
        lo, hi = at(lo_size), at(hi_size)
        if lo is None or hi is None:
            verdicts[cls] = ("UNKNOWN", unknown)
            if sync_flat:
                verdicts[key] = ("UNKNOWN", list(unknown))
            continue
        note = "%d ns at %s GiB -> %d ns at %s GiB: %+d ns" % (lo, gib(lo_size), hi, gib(hi_size), hi - lo)
        # proven only when no unread value can lower the growth: every run at the smallest size measured, none unread
        lo_whole = not [s for s in missing + unread if s == lo_size]
        if hi - lo > FLAT_TOLERANCE_NS and lo_whole:
            verdicts[cls] = ("FAIL", [note + " > %d ns: the pause grows with the size" % FLAT_TOLERANCE_NS] + unknown)
        elif unknown:
            verdicts[cls] = ("UNKNOWN", unknown + ["measured: " + note])
        else:
            verdicts[cls] = ("PASS", [note + " <= %d ns" % FLAT_TOLERANCE_NS])
        slo, shi = at(lo_size, "max_sync_ns"), at(hi_size, "max_sync_ns")
        if sync_flat:
            # --sync-flat: the in-pause sync is judged like the pause minus sync, against the calibrated tolerance;
            # uncalibrated, a growth over SYNC_FLAT_TOLERANCE_NS is UNKNOWN (the device's flush cost is not known)
            snote = "%d ns at %s GiB -> %d ns at %s GiB: %+d ns" % (slo, gib(lo_size), shi, gib(hi_size), shi - slo)
            if sync_tol is not None:
                basis = " (calibrated: the cohort's largest flush p99 %d ns + the idle spread %d ns)" % (sync_tol - IDLE_SYNC_SPREAD_NS, IDLE_SYNC_SPREAD_NS)
                if shi - slo > sync_tol and lo_whole:
                    verdicts[key] = ("FAIL", [snote + " > %d ns%s: the in-pause sync grows with the size" % (sync_tol, basis)] + unknown)
                elif unknown:
                    verdicts[key] = ("UNKNOWN", unknown + ["measured: " + snote])
                else:
                    verdicts[key] = ("PASS", [snote + " <= %d ns%s" % (sync_tol, basis)])
            elif shi - slo > SYNC_FLAT_TOLERANCE_NS:
                verdicts[key] = ("UNKNOWN", [snote + " > %d ns, but the cohort has no flush calibration in every run (none at %s "
                                             "GiB): the device's flush of a legal 1 MiB tail is not known, so the growth is not "
                                             "judged" % (SYNC_FLAT_TOLERANCE_NS, ", ".join(gib(x) for x in uncalibrated))] + unknown)
            elif unknown:
                verdicts[key] = ("UNKNOWN", unknown + ["measured: " + snote])
            else:
                verdicts[key] = ("PASS", [snote + " <= %d ns (uncalibrated)" % SYNC_FLAT_TOLERANCE_NS])
        # by default the in-pause sync is reported, never judged: its growth with the size is a finding
        elif shi > slo:
            verdicts[cls][1].append("sync grows with size in %s: %d ns at %s GiB -> %d ns at %s GiB" % (
                cls, slo, gib(lo_size), shi, gib(hi_size)))
    if relabelled:
        verdicts["cohort"] = ("FAIL", relabelled)
    return report, verdicts


def load(path):
    with open(path, encoding="utf-8") as fh:
        return json.load(fh)


def gate(dirs, sync_flat=False):
    """--row1-gate: the cohort from each run's own records, then the flatness on the recorded sizes."""
    fails, unknown, runs, report = [], [], [], []
    products, by_size = {}, {}
    for d in dirs:
        art = os.path.join(d, "artifacts") if os.path.isdir(os.path.join(d, "artifacts")) else d
        names = sorted(n for n in os.listdir(art) if n.endswith(".pause.json")) if os.path.isdir(art) else []
        if not names:
            unknown.append("%s: no CA5 summary (*.pause.json)" % d)
            continue
        try:
            sums = [load(os.path.join(art, n)) for n in names]
        except (OSError, UnicodeDecodeError, ValueError) as e:
            unknown.append("%s: %s" % (d, e))
            continue
        blocks = [s.get("run") if isinstance(s, dict) and isinstance(s.get("run"), dict) else None for s in sums]
        if None in blocks:
            unknown.append("%s: %s records no run (cut_attempts.py --history --build)" % (d, names[blocks.index(None)]))
            continue
        ids = {(b.get("size_bytes"), b.get("product"), b.get("product_dirty")) for b in blocks}
        if len(ids) != 1:
            unknown.append("%s: its summaries disagree on the run: %s" % (d, sorted(map(str, ids))))
            continue
        size, product, dirty = ids.pop()
        why = [e for b in blocks for e in (b.get("errors") or [])]
        if not (nonneg(size) and size > 0):
            unknown.append("%s: the run's size is not established (%s)" % (d, "; ".join(why) or "size %r" % (size,)))
            continue
        if not (isinstance(product, str) and SHA.match(product)):
            unknown.append("%s: the run's product is not established (%s)" % (d, "; ".join(why) or "product %r" % (product,)))
            continue
        if dirty != 0:
            unknown.append("%s: the product build was not clean (dirty=%r): no identity" % (d, dirty))
            continue
        products.setdefault(product, []).append(d)
        by_size.setdefault(size, []).append(d)
        # the run's flush calibration and the durable roots it identified, from its artifacts. A durable-root file
        # that does not read, or is not a durable-root record, is an identity the run could not establish: it stays in
        # the run as an unreadable root, so the calibration cannot be bound (never silently dropped)
        for n in ["flush-calibration.json"] + sorted(x for x in os.listdir(art) if x.startswith("durable-root.") and x.endswith(".json")):
            if not os.path.isfile(os.path.join(art, n)):
                continue
            try:
                x = load(os.path.join(art, n))
                why = None if n == "flush-calibration.json" or isinstance(x, dict) and x.get("check") == "durable-root" else "not a durable-root record"
            except (OSError, UnicodeDecodeError, ValueError) as e:
                x, why = None, str(e)
            if why is None:
                sums = sums + [x]
            elif n != "flush-calibration.json":
                sums = sums + [{"check": "durable-root", "unreadable": "%s: %s" % (n, why)}]
                report.append("%s: %s does not read (%s): the run is uncalibrated" % (d, n, why))
            else:
                report.append("%s: %s does not read (%s): the run is uncalibrated" % (d, n, why))
        runs.append((size, sums))
        report.append("%s: %s GiB (%d B), product %s" % (d, gib(size), size, product))
    if len(products) > 1:
        fails.append("mixed builds: " + "; ".join("%s (%s)" % (p[:12], ", ".join(ds)) for p, ds in sorted(products.items())))
    row = [g * GIB for g in ROW1_SIZES_GIB]
    for size, ds in sorted(by_size.items()):
        if size not in row:
            fails.append("%s GiB is not a row-1 size (%s GiB): %s" % (gib(size), "/".join(map(str, ROW1_SIZES_GIB)), ", ".join(ds)))
        elif len(ds) > 1:
            fails.append("%s GiB %s by the runs' own records: %s" % (gib(size), "twice" if len(ds) == 2 else "%d times" % len(ds), ", ".join(ds)))
    for size in row:
        if size not in by_size:
            unknown.append("no %s GiB run in the cohort" % gib(size))
    if fails:
        cohort = ("FAIL", fails + unknown)
    elif unknown:
        cohort = ("UNKNOWN", unknown)
    else:
        cohort = ("PASS", ["%s GiB, one run each, product %s" % ("/".join(map(str, ROW1_SIZES_GIB)), next(iter(products))[:12])])
    flat_report, verdicts = run(runs, sync_flat) if runs else ([], {c: ("UNKNOWN", ["no run with its records"]) for c in CLASSES})
    verdicts["cohort"] = cohort
    return report + flat_report, verdicts


def main(argv):
    p = argparse.ArgumentParser(description="the cut's guest write pause is flat across sizes, idle and loaded")
    mode = p.add_mutually_exclusive_group(required=True)
    mode.add_argument("--run", nargs="+", action="append", metavar=("SIZE_BYTES", "PAUSE.json"),
                      help="one run: its size_bytes, then the CA5 summaries of its windows")
    mode.add_argument("--row1-gate", nargs="+", metavar="RUN_DIR",
                      help="the row-1 cohort: each run's results directory; sizes and product from the runs' own records")
    p.add_argument("--sync-flat", action="store_true",
                   help="judge the in-pause sync's growth too (SYNC_FLAT_TOLERANCE_NS): the rerun after the bounded pre-barrier sync")
    p.add_argument("--json")
    a = p.parse_args(argv)
    if a.row1_gate:
        report, verdicts = gate(a.row1_gate, a.sync_flat)
    else:
        runs, err = [], None
        for r in a.run:
            if len(r) < 2 or not r[0].isdigit():
                p.error("--run SIZE_BYTES PAUSE.json [PAUSE.json ...]")
            sums = []
            for f in r[1:]:
                try:
                    sums.append(load(f))
                except (OSError, UnicodeDecodeError, ValueError) as e:
                    err = err or "input %s: %s" % (f, e)
            runs.append((int(r[0]), sums))
        if err:
            report, verdicts = ["input: " + err], {c: ("UNKNOWN", [err]) for c in CLASSES}
        else:
            report, verdicts = run(runs, a.sync_flat)
    for line in report:
        print(line)
    for k in sorted(verdicts):
        x, f = verdicts[k]
        print("%s %s: %s" % (k, x, "; ".join(f)))
    if a.json:
        with open(a.json, "w", encoding="utf-8", newline="\n") as fh:
            json.dump({"report": report, "verdicts": {k: {"verdict": x, "findings": f} for k, (x, f) in verdicts.items()}}, fh, indent=1)
    return 0 if all(x == "PASS" for x, _ in verdicts.values()) else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
