"""Checker of one chunk volume's cut, attempt by attempt.

python3 -I cut_attempts.py SAMPLES.jsonl CLI.progress HOLDER.log VOLUME [--written-chunks N] [--table OUT.md] [--json OUT.json]

Inputs, each validated whole; anything that does not parse makes every check UNKNOWN:
  SAMPLES.jsonl  the sampler's lines (v3_sample_cut), one GET /status/durable each: {"t": <unix s>, "CurrentCut":
                 null | {"attempt": n, "phase": s, "attempt_started_at": iso, "started_at": iso}, "StagedChunks": n,
                 "DirtyChunks": n, ...}. The first line must be taken before the cut (CurrentCut null): that line is
                 the measured baseline. StagedChunks and DirtyChunks must be present, non-negative integers on every
                 line, and StagedChunks must never decrease (a decrease is a counter reset: UNKNOWN).
  CLI.progress   the cut command's stderr, every non-empty line "<unix s> <text>". "request N ended: CODE ..." lines
                 must number 1, 2, ... without a gap. A cut that answers in its first request has none.
  HOLDER.log     the holder's log or only its "storage: cut phases" lines. Each such line of VOLUME must carry its
                 time, its candidates and a terminated err="..." field.
  VOLUME         the volume name in the holder's lines.
  --written-chunks N  chunks the guest wrote during the cut (a concurrent load): CA2's bound grows by N.

Attempts and lines are matched one to one. A sampled attempt's interval runs from its start (the holder's own
attempt_started_at) to the next sampled attempt's start; a cut-phases line belongs to the attempt whose interval holds
its time. A second line in one interval, or a line before the first sampled attempt, is an attempt no sample saw: it
gets its own row ("unsampled"), and its line still counts for every check. A sampled attempt with no line is "no
line" (the run ended, or its line was lost).

Per row: the request it ran in (the first request that ended after its start) and that request's end with the time it
had left; the attempt's start (holder time) and its phases' first sightings (sampled, every few seconds); the dirty set
at its first sample (the candidates; a cut-phases line's own candidates count is shown beside it but is not used: a
request-bound attempt logs 0 there, and a completed one may log the barrier's count); stage time = attempt start to the
last StagedChunks increase within it (sampled); chunks staged in it; whether its request ended while staging still rose;
how it ended (request bound, refused, published, unsampled, no line).

Checks, each PASS, FAIL or UNKNOWN:
  CA1  no commit is refused for naming an object "not written yet" (a cut's own earlier upload must be adopted);
       every line counts, sampled or not
  CA2  no chunk is staged twice: StagedChunks from the pre-cut baseline to the last sample <= the dirty set the
       first attempt started with + --written-chunks
  CA3  the cut published: some line has an empty err. With no published line it is FAIL when the last attempt has
       its line, UNKNOWN when it has none (the evidence ends before the cut did)
The exit code is 0 only when every check passes.
"""
import argparse
import datetime as dt
import json
import re
import sys

NOT_WRITTEN = "commit names an object not written yet"
CUT_LINE = "cut phases phase_scope=publication"
CHECKS = ("CA1", "CA2", "CA3")


class Unreadable(ValueError):
    pass


def utc(t):
    return dt.datetime.fromtimestamp(t, dt.timezone.utc).strftime("%H:%M:%S") if t is not None else "-"


def parse_iso(s, where):
    if not isinstance(s, str) or not s:
        raise Unreadable("%s: no time" % where)
    head, _, frac = s.rstrip("Z").partition(".")
    try:
        t = dt.datetime.strptime(head, "%Y-%m-%dT%H:%M:%S").replace(tzinfo=dt.timezone.utc).timestamp()
    except ValueError:
        raise Unreadable("%s: time %r" % (where, s))
    return t + (float("0." + frac[:6]) if frac else 0.0)


def count(r, k, where):
    v = r.get(k)
    if not isinstance(v, int) or isinstance(v, bool) or v < 0:
        raise Unreadable("%s: %s is %r, not a non-negative integer" % (where, k, v))
    return v


def read_samples(text):
    rows = []
    for n, line in enumerate(text.splitlines(), 1):
        if not line.strip():
            continue
        where = "samples line %d" % n
        try:
            r = json.loads(line)
        except ValueError:
            raise Unreadable("%s: not JSON" % where)
        if not isinstance(r, dict) or not isinstance(r.get("t"), (int, float)):
            raise Unreadable("%s: no time" % where)
        c = r.get("CurrentCut")
        att = None
        if c is not None:
            if not isinstance(c, dict) or not isinstance(c.get("attempt"), int) or not isinstance(c.get("phase"), str):
                raise Unreadable("%s: CurrentCut without attempt and phase" % where)
            att = {"attempt": c["attempt"], "phase": c["phase"], "start": parse_iso(c.get("attempt_started_at"), where),
                   "phase_start": parse_iso(c.get("started_at"), where)}
        rows.append({"t": float(r["t"]), "staged": count(r, "StagedChunks", where), "dirty": count(r, "DirtyChunks", where), "cut": att})
    if not rows:
        raise Unreadable("no samples")
    if rows[0]["cut"] is not None:
        raise Unreadable("the first sample is inside an attempt: no measured pre-cut baseline")
    for a, b in zip(rows, rows[1:]):
        if b["t"] < a["t"]:
            raise Unreadable("samples out of time order at %s" % utc(b["t"]))
        if b["staged"] < a["staged"]:
            raise Unreadable("StagedChunks decreased %d -> %d at %s: a counter reset" % (a["staged"], b["staged"], utc(b["t"])))
    return rows


def read_requests(text):
    reqs = []
    lines = []
    for n, line in enumerate(text.splitlines(), 1):
        if not line.strip():
            continue
        m = re.match(r"(\d+(?:\.\d+)?) (.*)$", line)
        if not m:
            raise Unreadable("CLI line %d: no timestamp" % n)
        lines.append((float(m.group(1)), m.group(2)))
    for i, (t, text_) in enumerate(lines):
        r = re.search(r"request (\d+) ended: ([a-z_]+)", text_)
        if r:
            # a refusal's message may wrap: the rest of the request's line ("..., 1h55m4s left ...") is then the next
            rest = text_ if ", " in text_ and " left" in text_ else text_ + " " + (lines[i + 1][1] if i + 1 < len(lines) else "")
            left = re.search(r", ([0-9hms.]+) left", rest)
            reqs.append({"t": t, "n": int(r.group(1)), "code": r.group(2), "left": left.group(1) if left else None})
    for i, r in enumerate(reqs, 1):
        if r["n"] != i:
            raise Unreadable("CLI: request %d ended where request %d was due" % (r["n"], i))
    return reqs


ERR = re.compile(r' err="((?:[^"\\]|\\.)*)"\s*$')


def read_cuts(text, volume):
    out = []
    for n, line in enumerate(text.splitlines(), 1):
        if CUT_LINE not in line or ('volume="%s"' % volume) not in line:
            continue
        m = re.match(r"(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d+)", line)
        c = re.search(r"\bcandidates=(\d+)", line)
        e = ERR.search(line)
        if not (m and c and e):
            raise Unreadable("holder line %d: a cut-phases line without its time, candidates or a terminated err" % n)
        t = dt.datetime.strptime(m.group(1), "%Y/%m/%d %H:%M:%S.%f").replace(tzinfo=dt.timezone.utc).timestamp()
        out.append({"t": t, "candidates": int(c.group(1)), "err": e.group(1)})
    return out


def ending(err):
    if not err:
        return "published"
    if "context canceled" in err:
        return "request bound"
    return "refused: " + err


def attempts(samples, reqs, cuts):
    sampled = {}
    for s in samples:
        a = s["cut"]
        if a is None:
            continue
        e = sampled.setdefault(a["attempt"], {"attempt": a["attempt"], "start": a["start"], "phases": {}, "samples": []})
        e["phases"].setdefault(a["phase"], a["phase_start"])
        e["samples"].append(s)
    order = sorted(sampled.values(), key=lambda e: e["start"])
    rows = []
    lines = sorted(cuts, key=lambda c: c["t"])
    li = 0
    # lines before the first sampled attempt: attempts no sample saw
    first = order[0]["start"] if order else float("inf")
    while li < len(lines) and lines[li]["t"] < first:
        rows.append(unsampled(lines[li], reqs))
        li += 1
    for k, e in enumerate(order):
        end = order[k + 1]["start"] if k + 1 < len(order) else float("inf")
        mine = []
        while li < len(lines) and lines[li]["t"] < end:
            mine.append(lines[li])
            li += 1
        ss = e["samples"]
        last_inc, prev = e["start"], ss[0]["staged"]
        for s in ss:
            if s["staged"] > prev:
                last_inc = s["t"]
            prev = s["staged"]
        req = next((r for r in reqs if r["t"] >= e["start"]), None)
        line = mine[0] if mine else None
        end_text = ending(line["err"]) if line else "no line"
        rising = len(ss) > 1 and ss[-1]["staged"] > ss[-2]["staged"]
        rows.append({
            "attempt": str(e["attempt"]), "start": e["start"],
            "phases": sorted(e["phases"].items(), key=lambda kv: kv[1]),
            "request": req["n"] if req else None, "request_end": req["t"] if req else None,
            "request_code": req["code"] if req else None, "request_left": req["left"] if req else None,
            "candidates": ss[0]["dirty"], "line_candidates": line["candidates"] if line else None,
            "stage_s": round(last_inc - e["start"], 1), "staged": ss[-1]["staged"] - ss[0]["staged"],
            "staging_cut_off": bool(rising and end_text == "request bound"), "end": end_text, "err": line["err"] if line else None,
        })
        rows.extend(unsampled(x, reqs) for x in mine[1:])
    rows.extend(unsampled(x, reqs) for x in lines[li:])
    return rows


def unsampled(line, reqs):
    req = next((r for r in reqs if r["t"] >= line["t"]), None)
    return {"attempt": "unsampled", "start": None, "phases": [], "request": req["n"] if req else None,
            "request_end": req["t"] if req else None, "request_code": req["code"] if req else None,
            "request_left": req["left"] if req else None, "candidates": None, "line_candidates": line["candidates"],
            "stage_s": None, "staged": None, "staging_cut_off": False, "end": ending(line["err"]), "err": line["err"],
            "line_t": line["t"]}


def judge(rows, samples, written):
    v = {}
    refused = [r for r in rows if r["err"] and NOT_WRITTEN in r["err"]]
    v["CA1"] = ("FAIL", ["attempt %s: %s" % (r["attempt"], r["err"][:160]) for r in refused]) if refused else ("PASS", [])
    sampled = [r for r in rows if r["attempt"] != "unsampled"]
    if not sampled:
        v["CA2"] = ("UNKNOWN", ["no sampled attempt: the dirty set the cut started with is unknown"])
    else:
        dirty0 = sampled[0]["candidates"]
        staged = samples[-1]["staged"] - samples[0]["staged"]
        bound = dirty0 + written
        if staged > bound:
            v["CA2"] = ("FAIL", ["%d chunks staged from the pre-cut baseline for a dirty set of %d%s: %d staged again"
                                 % (staged, dirty0, (" + %d written during the cut" % written) if written else "", staged - bound)])
        else:
            v["CA2"] = ("PASS", ["%d staged, bound %d" % (staged, bound)])
    pub = [r for r in rows if r["err"] == ""]
    if pub:
        v["CA3"] = ("PASS", ["attempt %s" % pub[0]["attempt"]])
    elif rows and rows[-1]["end"] != "no line":
        v["CA3"] = ("FAIL", ["no attempt published"])
    else:
        v["CA3"] = ("UNKNOWN", ["the evidence ends before the cut did: the last attempt has no line"])
    return v


def table(rows, every=None):
    lines = ["| attempt | request (end, left) | start | phases (sampled%s) | candidates (samples / line) | stage s | staged | staging cut off | end |"
             % ((" every %s s" % every) if every else ""), "|---|---|---|---|---|---|---|---|---|"]
    for r in rows:
        req = "-" if r["request"] is None else "%d (%s, %s, %s left)" % (r["request"], utc(r["request_end"]), r["request_code"], r["request_left"] or "?")
        cand = "%s / %s" % ("-" if r["candidates"] is None else r["candidates"], "-" if r["line_candidates"] is None else r["line_candidates"])
        lines.append("| %s | %s | %s | %s | %s | %s | %s | %s | %s |" % (
            r["attempt"], req, utc(r["start"]) if r["start"] else ("line " + utc(r.get("line_t"))),
            ", ".join("%s %s" % (p, utc(t)) for p, t in r["phases"]), cand,
            "-" if r["stage_s"] is None else "%.0f" % r["stage_s"], "-" if r["staged"] is None else r["staged"],
            "yes" if r["staging_cut_off"] else "no", r["end"][:120]))
    return "\n".join(lines) + "\n"


def run(samples_text, cli_text, holder_text, volume, written=0):
    try:
        samples = read_samples(samples_text)
        reqs = read_requests(cli_text)
        cuts = read_cuts(holder_text, volume)
    except Unreadable as e:
        return [], {k: ("UNKNOWN", ["input: %s" % e]) for k in CHECKS}
    rows = attempts(samples, reqs, cuts)
    if not rows:
        return [], {k: ("UNKNOWN", ["no attempt sampled and no cut-phases line"]) for k in CHECKS}
    return rows, judge(rows, samples, written)


def main(argv):
    p = argparse.ArgumentParser(description="per-attempt table and checks of one chunk volume's cut")
    p.add_argument("samples")
    p.add_argument("cli")
    p.add_argument("holder")
    p.add_argument("volume")
    p.add_argument("--written-chunks", type=int, default=0)
    p.add_argument("--table")
    p.add_argument("--json")
    a = p.parse_args(argv)
    texts = []
    for f in (a.samples, a.cli, a.holder):
        try:
            with open(f, encoding="utf-8") as fh:
                texts.append(fh.read())
        except (OSError, UnicodeDecodeError) as e:
            print("%s UNKNOWN: input %s: %s" % ("/".join(CHECKS), f, e))
            return 1
    if a.written_chunks < 0:
        print("usage: --written-chunks must not be negative")
        return 2
    rows, verdicts = run(texts[0], texts[1], texts[2], a.volume, a.written_chunks)
    if a.table:
        with open(a.table, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(table(rows))
    if a.json:
        with open(a.json, "w", encoding="utf-8", newline="\n") as fh:
            json.dump({"attempts": rows, "verdicts": {k: {"verdict": x, "findings": f} for k, (x, f) in verdicts.items()}}, fh, indent=1)
    for k in CHECKS:
        x, f = verdicts[k]
        print("%s %s%s" % (k, x, (": " + "; ".join(f)) if f else ""))
    return 0 if all(verdicts[k][0] == "PASS" for k in CHECKS) else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
