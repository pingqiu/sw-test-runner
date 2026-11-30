"""Checker of one chunk volume's cut, attempt by attempt.

python3 -I cut_attempts.py SAMPLES.jsonl CLI.progress HOLDER.log VOLUME [--table OUT.md] [--json OUT.json]

Inputs:
  SAMPLES.jsonl  one JSON object per sample of the holder's GET /status/durable, as the sampler writes it:
                 {"t": <unix s>, "CurrentCut": {"attempt", "phase", "started_at", "attempt_started_at"} | null,
                  "StagedChunks": n, "DirtyChunks": n, ...}
  CLI.progress   the cut command's stderr, each line prefixed by "<unix s> " (one line per request that ended)
  HOLDER.log     the holder's log, or only its "storage: cut phases" lines
  VOLUME         the volume name in the holder's lines

One table row per cut attempt:
- the request it ran in, and that request's end;
- the attempt's start and the first sample of each phase;
- stage time: from the attempt's start to the last increase of StagedChunks within it;
- chunks staged in it, and whether its request ended while StagedChunks was still rising;
- how it ended (the request bound, a refusal, published).
An attempt that its request's bound ended logs candidates=0 in its cut-phases line: that 0 is not a measurement, and the
table says so; its numbers come from the samples.

Checks, each PASS, FAIL or UNKNOWN (UNKNOWN for all when an input does not parse or no attempt was sampled):
  CA1  no attempt's commit is refused for naming an object "not written yet": a cut's own upload, made by an earlier
       attempt of the same cut, must be adopted, not refused
  CA2  no chunk is staged twice for one cut: the chunks staged across all attempts do not exceed the dirty set the
       first attempt started with (StagedChunks counts every attempt's staging, failed ones included)
  CA3  the cut published: some attempt's cut-phases line has no error
The exit code is 0 only when every check passes.
"""
import argparse
import datetime as dt
import json
import re
import sys

NOT_WRITTEN = "commit names an object not written yet"


def utc(t):
    return dt.datetime.fromtimestamp(t, dt.timezone.utc).strftime("%H:%M:%S")


def parse_iso(s):
    if not s:
        return None
    s = s.rstrip("Z")
    head, _, frac = s.partition(".")
    try:
        t = dt.datetime.strptime(head, "%Y-%m-%dT%H:%M:%S").replace(tzinfo=dt.timezone.utc).timestamp()
    except ValueError:
        return None
    return t + (float("0." + frac[:6]) if frac else 0.0)


def read_samples(lines):
    att = {}
    first_dirty = None
    for n, line in enumerate(lines, 1):
        if not line.strip():
            continue
        r = json.loads(line)  # a line that does not parse makes the whole input unreadable
        c = r.get("CurrentCut") or {}
        a = c.get("attempt")
        if not a:
            continue
        if first_dirty is None:
            first_dirty = r.get("DirtyChunks")
        e = att.setdefault(a, {"start": parse_iso(c.get("attempt_started_at")), "phases": {}, "rows": []})
        ph = c.get("phase")
        if ph and ph not in e["phases"]:
            e["phases"][ph] = parse_iso(c.get("started_at"))
        e["rows"].append((float(r["t"]), int(r.get("StagedChunks") or 0)))
    return att, first_dirty


def read_requests(lines):
    out = []
    for line in lines:
        m = re.match(r"(\d+(?:\.\d+)?) .*request (\d+) ended: ([a-z_]+)", line)
        if m:
            out.append((float(m.group(1)), int(m.group(2)), m.group(3)))
    return out


def read_cuts(lines, volume):
    out = []
    for line in lines:
        if "cut phases phase_scope=publication" not in line or ('volume="%s"' % volume) not in line:
            continue
        m = re.match(r"(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d+)", line)
        if not m:
            continue
        t = dt.datetime.strptime(m.group(1), "%Y/%m/%d %H:%M:%S.%f").replace(tzinfo=dt.timezone.utc).timestamp()
        f = dict(re.findall(r"\b(candidates|uploaded|total_ms)=([0-9.]+)", line))
        err = re.search(r' err="(.*)"', line)
        out.append({"t": t, "fields": f, "err": err.group(1) if err else ""})
    return out


def attempts(att, reqs, cuts):
    rows = []
    for a in sorted(att):
        e = att[a]
        samples = sorted(e["rows"])
        t0 = e["start"] or samples[0][0]
        s0 = samples[0][1]
        last_inc, prev = t0, s0
        for t, s in samples:
            if s > prev:
                last_inc = t
            prev = s
        req = next((r for r in reqs if r[0] >= t0), None)
        # the line that ends this attempt is written at its end; the previous attempt's line is written at this
        # attempt's start, so the first line more than 1 s after the start is this attempt's
        cut = next((c for c in cuts if c["t"] > t0 + 1), None)
        if cut and cut["t"] <= samples[-1][0] + 15:
            if not cut["err"]:
                end = "published"
            elif "context canceled" in cut["err"]:
                end = "request bound"
            else:
                end = "refused: " + cut["err"]
            cand = cut["fields"].get("candidates")
        else:
            end, cand, cut = "no cut-phases line", None, None
        rising = len(samples) > 1 and samples[-1][1] > samples[-2][1]
        rows.append({
            "attempt": a, "request": req[1] if req else None, "request_end": req[0] if req else None,
            "request_code": req[2] if req else None, "start": t0,
            "phases": sorted(((p, t) for p, t in e["phases"].items() if t), key=lambda kv: kv[1]),
            "stage_s": round(last_inc - t0, 1), "staged": samples[-1][1] - s0,
            "staging_cut_off": rising and end == "request bound",
            "candidates": cand, "candidates_measured": not (cand == "0" and end == "request bound"),
            "end": end,
        })
    return rows


def judge(rows, first_dirty, total_staged):
    out = {}
    refused = [r for r in rows if NOT_WRITTEN in r["end"]]
    out["CA1"] = ("FAIL", ["attempt %d: %s" % (r["attempt"], r["end"][:160]) for r in refused]) if refused else ("PASS", [])
    if first_dirty is None:
        out["CA2"] = ("UNKNOWN", ["no sample carries DirtyChunks"])
    elif total_staged > first_dirty:
        out["CA2"] = ("FAIL", ["%d chunks staged across %d attempts for a dirty set of %d: %d staged again"
                               % (total_staged, len(rows), first_dirty, total_staged - first_dirty)])
    else:
        out["CA2"] = ("PASS", [])
    pub = [r for r in rows if r["end"] == "published"]
    out["CA3"] = ("PASS", ["attempt %d" % pub[0]["attempt"]]) if pub else ("FAIL", ["no attempt published"])
    return out


def table(rows):
    lines = ["| attempt | request (end) | start | phases | stage s | staged | staging cut off | candidates | end |",
             "|---|---|---|---|---|---|---|---|---|"]
    for r in rows:
        cand = "-" if r["candidates"] is None else (r["candidates"] + ("" if r["candidates_measured"] else " (not measured)"))
        lines.append("| %d | %s | %s | %s | %.0f | %d | %s | %s | %s |" % (
            r["attempt"], ("%d (%s, %s)" % (r["request"], utc(r["request_end"]), r["request_code"])) if r["request"] else "-",
            utc(r["start"]), ", ".join("%s %s" % (p, utc(t)) for p, t in r["phases"]), r["stage_s"], r["staged"],
            "yes" if r["staging_cut_off"] else "no", cand, r["end"][:120]))
    return "\n".join(lines) + "\n"


def run(samples_text, cli_text, holder_text, volume):
    try:
        att, first_dirty = read_samples(samples_text.splitlines())
        reqs = read_requests(cli_text.splitlines())
        cuts = read_cuts(holder_text.splitlines(), volume)
    except (ValueError, KeyError, TypeError) as e:
        why = "input does not parse: %s" % e
        return [], {k: ("UNKNOWN", [why]) for k in ("CA1", "CA2", "CA3")}
    if not att:
        return [], {k: ("UNKNOWN", ["no sample names a cut attempt"]) for k in ("CA1", "CA2", "CA3")}
    rows = attempts(att, reqs, cuts)
    # the counter's change over the whole cut: the per-attempt deltas miss what was staged between two samples
    counts = [s for a in sorted(att) for _, s in sorted(att[a]["rows"])]
    total = counts[-1] - counts[0]
    return rows, judge(rows, first_dirty, total)


def main(argv):
    p = argparse.ArgumentParser(description="per-attempt table and checks of one chunk volume's cut")
    p.add_argument("samples")
    p.add_argument("cli")
    p.add_argument("holder")
    p.add_argument("volume")
    p.add_argument("--table")
    p.add_argument("--json")
    a = p.parse_args(argv)
    texts = []
    for f in (a.samples, a.cli, a.holder):
        with open(f, encoding="utf-8", errors="replace") as fh:
            texts.append(fh.read())
    rows, verdicts = run(texts[0], texts[1], texts[2], a.volume)
    if a.table:
        with open(a.table, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(table(rows))
    if a.json:
        with open(a.json, "w", encoding="utf-8", newline="\n") as fh:
            json.dump({"attempts": rows, "verdicts": {k: {"verdict": v, "findings": f} for k, (v, f) in verdicts.items()}}, fh, indent=1)
    for k, (v, f) in sorted(verdicts.items()):
        print("%s %s%s" % (k, v, (": " + "; ".join(f)) if f and v != "PASS" else ""))
    return 0 if all(v == "PASS" for v, _ in verdicts.values()) else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
