"""The storm's checkers: integrity (STORM-INT) and each budget line (STORM-BUDGET).

Inputs, all files the storm's actions wrote on the host:
  --events   v3_vs_storm's event record (JSON lines)
  --samples  v3_vs_sample's samples (JSON lines)
  --ledgers  the directory of the guests' ledgers (<volume>.jsonl)
  --budgets  the step's budget lines (JSON, see BUDGET_KEYS)
  --final-failed / --final-volumes  v3_vs_guest verify's not-ok and total counts

Every check answers PASS, FAIL or UNKNOWN. UNKNOWN is never a PASS: a window with
fewer than min_samples values, or an input that is missing, judges nothing.
The result is one JSON object on stdout; the exit code is 1 when any check
FAILs, 2 on a bad invocation, else 0.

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


def jsonl(path):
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
            raise ValueError("%s line %d is not JSON" % (path, i + 1))
    return out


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


def check_integrity(events, final_failed, final_volumes):
    restores = [e for e in events if e.get("kind") == "restore"]
    bad = [e for e in restores if e.get("result") == "refused" and e.get("step", "verify") == "verify"]
    ok = [e for e in restores if e.get("result") == "ok"]
    if bad:
        return verdict(False, len(bad), 0, "restores that do not hold their source's acknowledged writes: %s" %
                       ", ".join("%s<-%s@%s" % (e.get("target"), e.get("volume"), e.get("name")) for e in bad[:10]))
    if final_failed is not None and final_failed > 0:
        return verdict(False, final_failed, 0, "volumes that do not hold their guest's acknowledged writes at the end")
    if final_failed is None or not final_volumes:
        return unknown("the final ledger check's counts were not given")
    if not ok:
        return unknown("no restore was verified")
    return verdict(True, len(ok), 0, "%d restores verified, %d volumes verified at the end" % (len(ok), final_volumes))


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
    worst, at, stuck = 0.0, "", []
    for vol, recs in ledgers.items():
        for kinds in (("block",), ("file", "delete")):
            ops = [r for r in recs if (r.get("k") in kinds or (r.get("k") in ("failed", "stuck") and r.get("op") in kinds))
                   and not (r.get("k") == "file" and r.get("p") == "block.dat")]
            stuck += ["%s %s" % (vol, r.get("p")) for r in ops if r.get("k") == "stuck"]
            acked = [r for r in ops if r.get("a")]
            for prev, nxt in zip(acked, acked[1:]):
                gap = (nxt["a"] - prev["s"]) / 1e9
                if gap > worst:
                    worst, at = gap, "%s %s" % (vol, kinds[0])
    if stuck:
        return verdict(False, None, b["stall_s_max"], "operations that never returned: %s" % ", ".join(stuck[:10]))
    if not any(ledgers.values()):
        return unknown("no ledger")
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
            code = next((c for c in ("cut_busy", "handles_full", "queue_full") if c in (e.get("detail") or "")), "other")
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


def rss_growth(rss, b):
    """A holder's RSS is unbounded when, after the first fifth (warm-up), its
    least-squares slope is above the line AND its last quarter is above every
    earlier quarter (no plateau)."""
    worst = None
    for vol, xs in rss.items():
        xs = xs[len(xs) // 5:]
        if len(xs) < 8:
            continue
        t0 = xs[0][0]
        ts = [(t - t0) / 3.6e12 for t, _ in xs]  # hours
        ys = [y for _, y in xs]
        mt, my = sum(ts) / len(ts), sum(ys) / len(ys)
        den = sum((t - mt) ** 2 for t in ts)
        slope = sum((t - mt) * (y - my) for t, y in zip(ts, ys)) / den if den else 0.0
        q = len(ys) // 4
        last, earlier = ys[3 * q:], [ys[i * q:(i + 1) * q] for i in range(3)]
        rising = all(min(last) > max(e) for e in earlier if e)
        if worst is None or slope > worst[1]:
            worst = (vol, slope, rising)
    if worst is None:
        return unknown("too few RSS samples after warm-up")
    vol, slope, rising = worst
    return verdict(not (slope > b["rss_slope_mib_h_max"] and rising), slope, b["rss_slope_mib_h_max"],
                   "%s%s" % (vol, " rising past every earlier quarter" if rising else ""))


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


def filer_p99(ticks, window, b):
    with_b = [s for s in ticks if (s.get("filer") or {}).get("buckets")]
    if window:
        with_b = [s for s in with_b if window[0] <= s["t"] <= window[1]]
    if len(with_b) < 2:
        return unknown("no filer histogram over the storm")
    first, last = with_b[0]["filer"]["buckets"], with_b[-1]["filer"]["buckets"]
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
    ap.add_argument("--final-failed", type=int)
    ap.add_argument("--final-volumes", type=int)
    a = ap.parse_args(argv)
    with open(a.budgets, encoding="utf-8") as f:
        b = json.load(f)
    missing = [k for k in BUDGET_KEYS if k not in b]
    if missing:
        print("budgets lack: " + ", ".join(missing), file=sys.stderr)
        return 2
    events, samples, ledgers = jsonl(a.events), jsonl(a.samples), ledger_records(a.ledgers)
    window = storm_window(events)
    checks = {"STORM-INT": check_integrity(events, a.final_failed, a.final_volumes)}
    if window is None:
        u = unknown("no snapshot in the event record")
        checks.update({"WRITE-P99": u, "WRITE-P999": u})
    else:
        checks["WRITE-P99"], checks["WRITE-P999"] = check_latency(ledgers, window, b)
    checks["STALL"] = check_stall(ledgers, b)
    checks["CUT-WALL"] = check_cut_wall(events, b)
    checks["REFUSALS"] = check_refusals(events, b)
    checks["MASTER-RESTART"] = check_master(events, b)
    checks.update(check_samples(samples, window, b))
    print(json.dumps({"step": b.get("step"), "window": window, "checks": checks}, sort_keys=True))
    return 1 if any(c["verdict"] == FAIL for c in checks.values()) else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
