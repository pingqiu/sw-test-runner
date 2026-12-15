"""The storm's checkers: integrity (STORM-INT) and each budget line (STORM-BUDGET).

Inputs, all files the storm's actions wrote on the host:
  --events   v3_vs_storm's event record (JSON lines)
  --samples  v3_vs_sample's samples (JSON lines)
  --ledgers  the directory of the guests' ledgers (<volume>.jsonl)
  --budgets  the step's budget lines (JSON, see BUDGET_KEYS)
  --final-refused / --final-unknown / --final-volumes  v3_vs_guest verify's
             counts: volumes that returned other data, volumes not checked,
             volumes checked

Every check answers PASS, FAIL or UNKNOWN. UNKNOWN is never a PASS: a window with
fewer than min_samples values, or an input that is missing, judges nothing.
The result is one JSON object on stdout. Exit codes: 0 every check PASSed,
1 a check FAILed, 3 nothing FAILed but a check is UNKNOWN, 2 a bad invocation.

Standard library only; run with python3 -I.
"""
import argparse
import glob
import json
import math
import os
import sys

BUDGET_KEYS = {
    "min_samples": "values a window needs before it is judged",
    "p99_ratio_max": "storm p99 / idle p99 write latency",
    "p99_ms_max": "storm p99 write latency, ms",
    "p999_ms_max": "storm p999 write latency, ms",
    "stall_s_max": "longest gap from one operation's start to the next one's acknowledgement, per guest worker, s",
    "cut_wall_p99_s_max": "snapshot invoke to completion, p99, s",
    "rss_mib_max": "any holder's RSS, MiB",
    "host_mem_pct_max": "host memory in use, %",
    "host_cpu_pct_max": "host CPU busy, %",
    "host_cpu_minutes": "for this long in a row",
    "filer_p99_ms_max": "filer request p99 over the storm, ms",
    "busy_clear_s_max": "longest run of cut_busy refusals of one volume, s",
    "full_retry_s_max": "a handles_full or queue_full refusal followed by a completed snapshot of its volume within, s",
    "master_start_s_max": "master stop to started again, s",
    "rss_slope_mib_h_max": "a holder's RSS growth after warm-up, MiB/h",
}

PASS, FAIL, UNKNOWN = "PASS", "FAIL", "UNKNOWN"

# Every line the checker answers, in its output.
CHECKS = ("STORM-INT", "WRITE-P99", "WRITE-P999", "STALL", "CUT-WALL", "REFUSALS", "MASTER-RESTART", "RESTORE-COVERAGE",
          "RSS", "RSS-GROWTH", "HOST-MEM", "HOST-CPU", "FILER-P99")


class Unreadable(Exception):
    """Evidence that cannot be read whole: every line is UNKNOWN."""


def jsonl(path):
    """The JSON lines of path. Only a last line cut short is dropped; a line
    that is not JSON anywhere else makes the file unreadable."""
    out = []
    with open(path, encoding="utf-8") as f:
        lines = f.read().split("\n")
    for i, line in enumerate(lines):
        if not line.strip():
            continue
        try:
            out.append(json.loads(line))
        except ValueError:
            if i >= len(lines) - 2:  # a last line cut short
                break
            raise Unreadable("%s line %d is not JSON (a broken line inside the record)" % (path, i + 1))
    return out


def by_seq(events):
    """The event record by sequence number: a line written twice (a retried
    append) is one event, and the record's order is the sequence. The same
    sequence number on two different events makes the record unreadable."""
    seen, out = {}, []
    for e in events:
        k = e.get("seq")
        if k is not None and k in seen:
            if json.dumps(e, sort_keys=True) != seen[k]:
                raise Unreadable("event seq %s was written twice with different content" % k)
            continue
        if k is not None:
            seen[k] = json.dumps(e, sort_keys=True)
        out.append(e)
    return sorted(out, key=lambda e: (e.get("seq") is None, e.get("seq") or 0))


def pct(values, p):
    """Nearest-rank percentile; None when empty."""
    if not values:
        return None
    s = sorted(values)
    return s[max(0, math.ceil(p * len(s)) - 1)]


def verdict(ok, value, line, detail=""):
    return {"verdict": PASS if ok else FAIL, "value": value, "line": line, "detail": detail}


def unknown(why):
    return {"verdict": UNKNOWN, "value": None, "line": None, "detail": why}


def storm_window(events):
    snaps = [e for e in events if e.get("kind") == "snapshot" and e.get("invoke")]
    if not snaps:
        return None
    ends = [e.get("complete") or e.get("invoke") for e in events if e.get("complete") or e.get("invoke")]
    return min(e["invoke"] for e in snaps), max(ends)


# A restore that got past the restore command and then ended unknown judged
# nothing about its data: a file system too corrupt to mount, or a verify that
# died, is not a PASS.
UNJUDGED_RESTORE_STEPS = ("resolve", "attach", "mount", "verify")


def check_integrity(events, final, ledgers):
    """final: the final verify's refused, unknown and volumes counts (None
    when not given); ledgers: the number of guest ledgers (volumes that
    acknowledged writes)."""
    restores = [e for e in events if e.get("kind") == "restore"]
    bad = [e for e in restores if e.get("result") == "refused" and e.get("step", "verify") == "verify"]
    ok = [e for e in restores if e.get("result") == "ok"]
    unjudged = [e for e in restores if e.get("result") == "unknown" and e.get("step", "verify") in UNJUDGED_RESTORE_STEPS]
    if bad:
        return verdict(False, len(bad), 0, "restores that do not hold their source's acknowledged writes: %s" %
                       ", ".join("%s<-%s@%s" % (e.get("target"), e.get("volume"), e.get("name")) for e in bad[:10]))
    if final is not None and final["refused"] > 0:
        return verdict(False, final["refused"], 0, "volumes that do not hold their guest's acknowledged writes at the end")
    if unjudged:
        return unknown("restores not judged: %s" % ", ".join("%s<-%s@%s %s: %s" % (e.get("target"), e.get("volume"), e.get("name"), e.get("step", "verify"),
                                                                                (e.get("detail") or "")[:80]) for e in unjudged[:10]))
    if final is None:
        return unknown("the final ledger check's counts were not given")
    if final["unknown"] > 0:
        return unknown("%d volumes could not be checked at the end" % final["unknown"])
    if final["volumes"] != ledgers:
        return unknown("the final check covered %d volumes; %d guests acknowledged writes" % (final["volumes"], ledgers))
    if not ok:
        return unknown("no restore was verified")
    return verdict(True, len(ok), 0, "%d restores verified, %d volumes verified at the end" % (len(ok), final["volumes"]))


def ledger_records(ledgers):
    """Per volume, its ledger records."""
    out = {}
    for p in sorted(glob.glob(os.path.join(ledgers, "*.jsonl"))):
        out[os.path.basename(p)[:-6]] = jsonl(p)
    return out


def check_latency(ledgers, window, b):
    lo, hi = window
    idle, storm = [], []
    for recs in ledgers.values():
        for r in recs:
            if r.get("k") not in ("block", "file", "delete") or not r.get("a") or r.get("p") == "block.dat" and r.get("k") == "file":
                continue
            ms = (r["a"] - r["s"]) / 1e6
            if r["a"] < lo:
                idle.append(ms)
            elif lo <= r["s"] <= hi:
                storm.append(ms)
    n = b["min_samples"]
    if len(idle) < n or len(storm) < n:
        u = unknown("idle %d and storm %d write latencies; each needs %d" % (len(idle), len(storm), n))
        return u, u
    i99, s99, s999 = pct(idle, 0.99), pct(storm, 0.99), pct(storm, 0.999)
    ratio = s99 / i99 if i99 > 0 else float("inf")
    p99 = verdict(ratio <= b["p99_ratio_max"] and s99 <= b["p99_ms_max"], {"idle_p99_ms": i99, "storm_p99_ms": s99, "ratio": ratio},
                  {"ratio": b["p99_ratio_max"], "ms": b["p99_ms_max"]})
    p999 = verdict(s999 <= b["p999_ms_max"], s999, b["p999_ms_max"])
    return p99, p999


def check_stall(ledgers, b):
    """The longest gap from one operation's start to the next one's
    acknowledgement, per guest worker (block writes; file work). A guest the
    supervisor killed (its end record says killed), or a ledger with an
    intent that has no outcome, had an operation that never returned: FAIL.
    A ledger without its end record is not final (its guest may still
    write): UNKNOWN."""
    worst, at, stuck = 0.0, "", []
    open_ = [vol for vol, recs in ledgers.items() if not recs or recs[-1].get("k") != "end"]
    for vol, recs in ledgers.items():
        if any(r.get("k") == "end" and r.get("op") == "killed" for r in recs):
            stuck.append("%s (the guest was killed)" % vol)
        resolved = {r.get("id") for r in recs if r.get("k") in ("block", "file", "delete", "failed")}
        stuck += ["%s %s %s" % (vol, r.get("op"), r.get("p")) for r in recs if r.get("k") == "begin" and r.get("id") not in resolved]
        for kinds in (("block",), ("file", "delete")):
            acked = [r for r in recs if r.get("k") in kinds and r.get("a")]
            for prev, nxt in zip(acked, acked[1:]):
                gap = (nxt["a"] - prev["s"]) / 1e9
                if gap > worst:
                    worst, at = gap, "%s %s" % (vol, kinds[0])
    if stuck:
        return verdict(False, None, b["stall_s_max"], "operations that never returned: %s" % ", ".join(stuck[:10]))
    if not any(ledgers.values()):
        return unknown("no ledger")
    if open_:
        return unknown("ledgers without their end record (not final): %s" % ", ".join(open_[:10]))
    return verdict(worst <= b["stall_s_max"], worst, b["stall_s_max"], at)


def check_cut_wall(events, b):
    walls = [(e["complete"] - e["invoke"]) / 1e9 for e in events if e.get("kind") == "snapshot" and e.get("result") == "ok" and e.get("complete")]
    if len(walls) < b["min_samples"]:
        return unknown("%d completed snapshots; %d needed" % (len(walls), b["min_samples"]))
    return verdict(pct(walls, 0.99) <= b["cut_wall_p99_s_max"], {"p50_s": pct(walls, 0.5), "p99_s": pct(walls, 0.99), "max_s": max(walls)}, b["cut_wall_p99_s_max"])


def check_refusals(events, b):
    snaps = sorted((e for e in events if e.get("kind") == "snapshot" and e.get("invoke")), key=lambda e: e["invoke"])
    unknowns = [e for e in events if e.get("result") == "unknown"]
    codes = {}
    for e in events:
        if e.get("result") == "refused":
            d = e.get("detail") or ""
            # The driver's own refusals lead with their code; the product's are found in the detail.
            code = next((c for c in ("pinned", "at_limit") if d.startswith(c + ":")), None) or \
                next((c for c in ("cut_busy", "handles_full", "queue_full") if c in d), "other")
            codes[e.get("kind") + "/" + code] = codes.get(e.get("kind") + "/" + code, 0) + 1
    per = {}
    for e in snaps:
        per.setdefault(e.get("volume"), []).append(e)
    busy_worst, unretried = 0.0, []
    for vol, es in per.items():
        run_start = None
        for i, e in enumerate(es):
            d = e.get("detail") or ""
            if e.get("result") == "refused" and "cut_busy" in d:
                run_start = run_start or e["invoke"]
                busy_worst = max(busy_worst, (e.get("complete") or e["invoke"]) - run_start)
            else:
                run_start = None
            if e.get("result") == "refused" and ("handles_full" in d or "queue_full" in d):
                limit = e["invoke"] + b["full_retry_s_max"] * 1e9
                if not any(x.get("result") == "ok" and x["invoke"] <= limit for x in es[i + 1:]):
                    unretried.append("%s@%s" % (vol, e.get("name")))
    value = {"unknown": len(unknowns), "codes": codes, "cut_busy_longest_s": busy_worst / 1e9, "full_not_retried": len(unretried)}
    ok = not unknowns and busy_worst / 1e9 <= b["busy_clear_s_max"] and not unretried
    detail = "; ".join(x for x in [
        "unknown outcomes: " + ", ".join("%s %s %s" % (e.get("kind"), e.get("volume", ""), (e.get("detail") or "")[:80]) for e in unknowns[:5]) if unknowns else "",
        "not retried within the line: " + ", ".join(unretried[:5]) if unretried else ""] if x)
    return verdict(ok, value, {"busy_clear_s": b["busy_clear_s_max"], "full_retry_s": b["full_retry_s_max"], "unknown": 0}, detail)


def check_restore_coverage(events):
    """Restores keep running for the whole storm: a period that found no spare
    fails; fewer verified restores than half the restore periods judges
    nothing (UNKNOWN)."""
    restores = [e for e in events if e.get("kind") == "restore"]
    skipped = [e for e in events if e.get("kind") == "restore_skipped"]
    no_spare = [e for e in skipped if "no spare" in (e.get("detail") or "")]
    periods = len(restores) + len(skipped)
    verified = len([e for e in restores if e.get("result") in ("ok", "refused") and e.get("step", "verify") == "verify"])
    value = {"periods": periods, "verified": verified, "skipped": len(skipped), "no_spare": len(no_spare)}
    if no_spare:
        return verdict(False, value, {"no_spare": 0}, "restore periods found no spare left: the storm stopped restoring")
    if periods == 0 or verified * 2 < periods:
        return dict(unknown("%d of %d restore periods verified a restore" % (verified, periods)), value=value)
    return verdict(True, value, {"verified_share_min": 0.5})


def check_master(events, b):
    rs = [e for e in events if e.get("kind") == "master_restart"]
    if not rs:
        return unknown("no master restart in the step")
    bad = [e for e in rs if e.get("result") != "ok"]
    walls = [(e["complete"] - e["invoke"]) / 1e9 for e in rs if e.get("result") == "ok" and e.get("complete")]
    worst = max(walls) if walls else None
    return verdict(not bad and worst is not None and worst <= b["master_start_s_max"], {"restarts": len(rs), "not_ok": len(bad), "longest_s": worst},
                   b["master_start_s_max"], "; ".join((e.get("detail") or "")[:120] for e in bad[:3]))


def check_samples(samples, window, b):
    ticks = [s for s in samples if "holders" in s]
    out = {}
    n = b["min_samples"]
    if len(ticks) < n:
        u = unknown("%d samples; %d needed" % (len(ticks), n))
        return {"RSS": u, "RSS-GROWTH": u, "HOST-MEM": u, "HOST-CPU": u, "FILER-P99": u}
    rss = {}
    for s in ticks:
        for vol, h in s["holders"].items():
            if h.get("rss_bytes") is not None:
                rss.setdefault(vol, []).append((s["t"], h["rss_bytes"] / 2**20))
    if not rss:
        out["RSS"] = unknown("no holder RSS was read")
        out["RSS-GROWTH"] = out["RSS"]
    else:
        worst_vol, worst = max(((v, max(x for _, x in xs)) for v, xs in rss.items()), key=lambda p: p[1])
        out["RSS"] = verdict(worst <= b["rss_mib_max"], worst, b["rss_mib_max"], worst_vol)
        out["RSS-GROWTH"] = rss_growth(rss, b)
    mem = [100.0 * (1 - s["host"]["mem_available"] / s["host"]["mem_total"]) for s in ticks if s["host"].get("mem_total") and s["host"].get("mem_available") is not None]
    out["HOST-MEM"] = verdict(max(mem) <= b["host_mem_pct_max"], max(mem), b["host_mem_pct_max"]) if len(mem) >= n else unknown("%d memory samples" % len(mem))
    out["HOST-CPU"] = host_cpu(ticks, b)
    out["FILER-P99"] = filer_p99(ticks, window, b)
    return out


def slope(points):
    """Least-squares slope of (hours, MiB) points; 0 with fewer than two."""
    if len(points) < 2:
        return 0.0
    mt = sum(t for t, _ in points) / len(points)
    my = sum(y for _, y in points) / len(points)
    den = sum((t - mt) ** 2 for t, _ in points)
    return sum((t - mt) * (y - my) for t, y in points) / den if den else 0.0


def rss_growth(rss, b):
    """A holder's RSS is unbounded when, after the first fifth (warm-up), its
    least-squares slope is above the line AND its slope over the last quarter
    is still above half the line (it has not flattened)."""
    worst = None
    for vol, xs in rss.items():
        xs = xs[len(xs) // 5:]
        if len(xs) < 8:
            continue
        t0 = xs[0][0]
        pts = [((t - t0) / 3.6e12, y) for t, y in xs]  # hours, MiB
        overall, late = slope(pts), slope(pts[3 * len(pts) // 4:])
        growing = overall > b["rss_slope_mib_h_max"] and late > b["rss_slope_mib_h_max"] / 2
        if worst is None or (growing, overall) > (worst[3], worst[1]):
            worst = (vol, overall, late, growing)
    if worst is None:
        return unknown("too few RSS samples after warm-up")
    vol, overall, late, growing = worst
    return verdict(not growing, {"overall_mib_h": overall, "late_mib_h": late}, b["rss_slope_mib_h_max"], vol)


def host_cpu(ticks, b):
    vals = [(s["t"], s["host"].get("cpu_busy_pct")) for s in ticks if s["host"].get("cpu_busy_pct") is not None]
    if len(vals) < b["min_samples"]:
        return unknown("%d CPU samples" % len(vals))
    longest, start = 0.0, None
    for t, v in vals:
        if v > b["host_cpu_pct_max"]:
            start = t if start is None else start
            longest = max(longest, (t - start) / 6e10)
        else:
            start = None
    return verdict(longest < b["host_cpu_minutes"], {"max_pct": max(v for _, v in vals), "longest_above_min": longest},
                   {"pct": b["host_cpu_pct_max"], "minutes": b["host_cpu_minutes"]})


# The filer store's request latency (find, insert, update, delete, list):
# the family block storage's metadata traffic lands in (the filer's HTTP
# family misses its gRPC requests).
FILER_FAMILY = "SeaweedFS_filerStore_request_seconds"


def filer_buckets(sample):
    fam = (sample.get("filer") or {}).get(FILER_FAMILY)
    return (fam or {}).get("buckets")


def filer_p99(ticks, window, b):
    with_b = [s for s in ticks if filer_buckets(s)]
    if window:
        with_b = [s for s in with_b if window[0] <= s["t"] <= window[1]]
    if len(with_b) < 2:
        return unknown("no %s histogram over the storm" % FILER_FAMILY)
    first, last = filer_buckets(with_b[0]), filer_buckets(with_b[-1])
    edges = sorted(((float("inf") if le == "+Inf" else float(le)), last[le] - first.get(le, 0)) for le in last)
    total = edges[-1][1] if edges else 0
    if total < b["min_samples"]:
        return unknown("%d filer requests over the storm" % total)
    p99 = next(le for le, c in edges if c >= 0.99 * total)
    ms = p99 * 1000
    return verdict(ms <= b["filer_p99_ms_max"], ms, b["filer_p99_ms_max"], "bucket upper bound (Prometheus le)")


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument("--events", required=True)
    ap.add_argument("--samples", required=True)
    ap.add_argument("--ledgers", required=True)
    ap.add_argument("--budgets", required=True)
    ap.add_argument("--final-refused", type=int)
    ap.add_argument("--final-unknown", type=int)
    ap.add_argument("--final-volumes", type=int)
    a = ap.parse_args(argv)
    with open(a.budgets, encoding="utf-8") as f:
        b = json.load(f)
    missing = [k for k in BUDGET_KEYS if k not in b]
    if missing:
        print("budgets lack: " + ", ".join(missing), file=sys.stderr)
        return 2
    try:
        events, samples, ledgers = by_seq(jsonl(a.events)), jsonl(a.samples), ledger_records(a.ledgers)
    except Unreadable as e:
        print(json.dumps({"step": b.get("step"), "window": None, "checks": {k: unknown(str(e)) for k in CHECKS}}, sort_keys=True))
        return 3
    window = storm_window(events)
    final = None
    if None not in (a.final_refused, a.final_unknown, a.final_volumes):
        final = {"refused": a.final_refused, "unknown": a.final_unknown, "volumes": a.final_volumes}
    checks = {"STORM-INT": check_integrity(events, final, len(ledgers))}
    if window is None:
        u = unknown("no snapshot in the event record")
        checks.update({"WRITE-P99": u, "WRITE-P999": u})
    else:
        checks["WRITE-P99"], checks["WRITE-P999"] = check_latency(ledgers, window, b)
    checks["STALL"] = check_stall(ledgers, b)
    checks["CUT-WALL"] = check_cut_wall(events, b)
    checks["REFUSALS"] = check_refusals(events, b)
    checks["MASTER-RESTART"] = check_master(events, b)
    checks["RESTORE-COVERAGE"] = check_restore_coverage(events)
    checks.update(check_samples(samples, window, b))
    print(json.dumps({"step": b.get("step"), "window": window, "checks": checks}, sort_keys=True))
    if any(c["verdict"] == FAIL for c in checks.values()):
        return 1
    return 3 if any(c["verdict"] == UNKNOWN for c in checks.values()) else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
