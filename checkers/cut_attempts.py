"""Checker of one chunk volume's cut, attempt by attempt, inside the cut's own window.

python3 -I cut_attempts.py SAMPLES.jsonl CLI.progress HOLDER.log VOLUME [--pace-log LOG] [--stop HISTORY.jsonl]
                           [--write-pause [--tail-bound] [--write-pause-out PAUSE.json [--history HISTORY] [--build BUILD.txt]]]
                           [--table OUT.md] [--json OUT.json]

Inputs, each validated whole; anything that does not parse makes every check UNKNOWN:
  CLI.progress   the cut command's bracket (v3block withProgress): exactly one "<unix s> BEGIN", the command's stderr
                 lines each "<unix s> <text>", and exactly one "<unix s> END exit=<status>" after it. [BEGIN, END] is
                 the cut's window, END's status its completion. "request N ended: CODE" lines number 1, 2, ... with
                 no gap (a cut that answers in its first request has none).
  SAMPLES.jsonl  the sampler's lines (v3_sample_cut): {"t": <unix s>, "CurrentCut": null | {"attempt", "phase",
                 "attempt_started_at", "started_at"}, "StagedChunks": n, "DirtyChunks": n, ...}. StagedChunks and
                 DirtyChunks must be present, non-negative integers on every line, and StagedChunks never decreases (a
                 decrease is a reset). The window needs a BASELINE (the last sample at or before BEGIN, with no cut in
                 progress) and a TERMINAL sample (the first at or after END, with no cut in progress). CA5 reads more
                 fields of the holder's status, each optional here (absent is no reading, never 0): CutSeq (the
                 holder's count of successful cuts) and the last successful cut's own record LastCut {"BarrierPauseNs",
                 "SyncNs", "PauseCandidateOps", "CandidateVisits", "BarrierReleaseNs"}.
  HOLDER.log     the holder's log(s). Only "storage: cut phases" lines of VOLUME inside the window count; each must
                 carry its time, its candidates and a terminated err="...". Its HEAD writes of VOLUME (directory
                 "VOLUME-<layout>") with head_write=snapshot-unchanged inside the window are read too: an unchanged root
                 publishes its snapshot with that one write and runs no cut, so it has no cut-phases line.
  --pace-log     the guest load's log (stage2io pace: "start_ns write_ns flush_ns lba result" per write), when one
                 ran during the cut: its acknowledged writes (result ok) from the baseline to END are CA2's allowance.
  --stop         the cut was a stop (v3_op_stop: the plain detach); HISTORY.jsonl is the run's history. A stop's holder
                 fences and exits after its commit, so a stop has no terminal sample, and its completion is the typed,
                 independent fact read after it: the volume's exactly one stop (complete, ok, result sealed_gen G),
                 the last observation of the volume before that stop's invoke (HEAD live: epoch E, holder H, claim
                 C) and the first after its complete, whose HEAD must be the product's detached proof (DetachedBy):
                 state detached, activity idle, gen G, epoch E, holder H, claim C. Every generation and epoch must be
                 a positive integer (absent, zero or a boolean is no evidence). The stop's record must name this
                 bracket (result bracket_begin = BEGIN's time), and the CLI's own "sealed HEAD generation: N" lines
                 inside [BEGIN, END] must be exactly one, naming G. The holder's "head_write=commit" line in the
                 window is detail only.

Attempts and lines are matched one to one inside the window. A sampled attempt's interval runs from its start (the
holder's own attempt_started_at) to the next sampled attempt's start, the last one to END; a line belongs to the
attempt whose interval holds its time. A second line in an interval, or one before the first sampled attempt, is an
attempt no sample saw: its own row ("unsampled"), still counted. A sampled attempt with no line is "no line".

Per row: the request it ran in (the first request that ended after its start, or the final answer at END) and that
request's end with the time it had left; the attempt's start (holder time) and its phases' first sightings (sampled);
the dirty set at its first sample (the candidates: sampled DirtyChunks, not a census of the captured set; the line's
own count is shown beside it); stage time (sampled) and chunks staged in it; whether its request ended while staging
still rose; how it ended.

Checks, each PASS, FAIL or UNKNOWN:
  CA1  no commit is refused for naming an object "not written yet" (a cut's own earlier upload must be adopted):
       FAIL on any such line in the window; otherwise UNKNOWN while a sampled attempt has no line, unless the
       window has no cut-phases line at all and the holder published the snapshot unchanged (no cut, so no commit
       to refuse: PASS), else PASS
  CA2  no chunk is staged twice: StagedChunks from the BASELINE to the TERMINAL sample <= the BASELINE's dirty set
       + the acknowledged guest writes from the baseline to END (each can make one chunk dirty again)
  CA3  the cut completed: END exit=0 with a publication line in the window, or an unchanged snapshot the holder
       published in the window (a head_write=snapshot-unchanged write leaving snapshots >= 1 and activity idle), or a
       no-op the holder itself counted (no line, no attempt, and from the baseline to the terminal sample CutsNoop
       rose, CutsOK did not, nothing staged);
       FAIL when END's status is not 0; UNKNOWN otherwise (quiet counters are not a proven no-op). With --stop:
       PASS on the detached proof above with exit 0; FAIL when an observation read after the stop contradicts it;
       UNKNOWN when HEAD was not read on either side ("stop judged without HEAD")
       With --stop, CA2 has no terminal sample (the holder exits): the chunks staged are the holder's own count, the
       sum of "staged=N" over its cut-phases lines in the window, bounded as above. It needs positive evidence: at
       least one line, the last one the publication; UNKNOWN when there is none, when a sampled attempt has no line,
       or when a line carries no staged count. An attempt that neither a sample nor a line saw is not detectable
       without a terminal counter (a limit, README)
  CA4  (with --pace-log) the guest load acknowledged at least one write inside [BEGIN, END]
  CA5  (with --write-pause) every cut the holder counted from the BASELINE to the TERMINAL sample is judged on its own
       record. A cut is counted where CutSeq rises from one sample to the next; its record is that sample's LastCut
       (the product sets LastCut and CutSeq together when a cut succeeds, a no-op cut included). Per cut:
       (a) PauseCandidateOps (per-candidate operations done while the guest was paused) is 0: more is FAIL;
       (b) BarrierPauseNs - SyncNs (the guest pause less its in-pause device sync) <= PAUSE_BUDGET_NS: more is FAIL;
       (c) SyncNs is reported per cut and as the class max; a BarrierPauseNs over the budget whose excess is all
       SyncNs is a named finding ("total over W by the in-pause sync only"), not a FAIL;
       (d) with --tail-bound, the pre-barrier tail: TailBytes (the store-file bytes the pause's own sync flushes) is at
       most TAIL_BOUND_BYTES and TailOverBound (the product's own flag) is false; more, or the flag set, is FAIL; a cut
       without either field (a build without the bounded pre-barrier sync) leaves (d) UNKNOWN, never PASS; PreSyncRounds
       and TailBytes are reported per cut and as the class max. An unread tail does not make the window incomplete
       (flatness reads the timing); the summary's class gains max_tail_bytes, any_tail_over_bound, max_pre_sync_rounds.
       The window is "loaded" when the pace log holds an acknowledged write inside [BEGIN, END], else "idle" (no pace
       log: no guest load ran). FAIL when any cut read breaks (a) or (b) (naming the cut's CutSeq, its attempt and the
       class). The two predicates of a cut are judged apart, each on its own fields: (b) needs BarrierPauseNs and
       SyncNs, (a) needs PauseCandidateOps; a field absent leaves only its own predicate unknown, and a FAIL the other
       proves still stands. Otherwise UNKNOWN, never PASS, when a cut cannot be read: no baseline or terminal sample,
       CutSeq absent or falling (a restart) on any sample between them, a rise whose sample lacks BarrierPauseNs,
       SyncNs or PauseCandidateOps (or has a SyncNs above its pause), a rise of more than one between two samples (the
       cuts before the last one are unmeasured), or no rise at all; PASS otherwise, with the maxima per class. With
       --stop it is UNKNOWN: the holder exits after its commit, so no sample can read the stop's own cut.
       BarrierReleaseNs (the barrier's release: the Unlock's wakes, the flusher hold's release and the flusher's
       wake, outside the guest pause, which ends at the Unlock) is reported per cut (barrier_release_ns and
       pause_plus_release_ns) and per class (max_barrier_release_ns, max_pause_plus_release_ns), informational only:
       no predicate reads it and it is never added to pause - sync. Absent (an older build) or not a non-negative
       integer it is null, "not reported", never 0; a class max needs every cut's reading.
       --write-pause-out writes the window's CA5 summary (its class, its maxima of BarrierPauseNs - SyncNs, SyncNs,
       BarrierPauseNs, PauseCandidateOps and CandidateVisits, each cut's record), the input of pause_flatness.py. With
       --history and --build it also records the run: "run": {"size_bytes" (VOLUME's one create with outcome ok in
       the history; a restore target's, its source's), "product" and "product_dirty" (the build receipt's one line
       "product <sha> dirty=<n>"), "errors"}; a record missing or ambiguous leaves its field null with the reason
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
# The write-pause budget of one cut, from the v1.1 cost table: the guest's writes wait at most 4 ms at a cut's capture
# barrier, less the device sync inside it (the product's LastCut.BarrierPauseNs, from the barrier's lock request to its
# release, minus LastCut.SyncNs). A fixed bound of the gate, not an input: no scenario or flag loosens it.
PAUSE_BUDGET_NS = 4000000
# The pre-barrier tail bound: the product's preSyncTailBound (1 MiB), the store-file bytes its last pre-barrier sync
# pass may leave for the pause's own sync to flush (LastCut.TailBytes; LastCut.TailOverBound when above it). A fixed
# bound of the gate, not an input: no scenario or flag loosens it.
TAIL_BOUND_BYTES = 1 << 20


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


def optional_count(r, k):
    v = r.get(k)
    return v if isinstance(v, int) and not isinstance(v, bool) and v >= 0 else None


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
        if "CurrentCut" not in r:
            raise Unreadable("%s: no CurrentCut (absent is not inactive)" % where)
        c = r["CurrentCut"]
        att = None
        if c is not None:
            if not isinstance(c, dict) or not isinstance(c.get("attempt"), int) or not isinstance(c.get("phase"), str):
                raise Unreadable("%s: CurrentCut without attempt and phase" % where)
            att = {"attempt": c["attempt"], "phase": c["phase"], "start": parse_iso(c.get("attempt_started_at"), where),
                   "phase_start": parse_iso(c.get("started_at"), where)}
        rows.append({"t": float(r["t"]), "staged": count(r, "StagedChunks", where), "dirty": count(r, "DirtyChunks", where), "cut": att,
                     # the product's own cut counters, when sampled: the evidence a no-op needs
                     "noop": optional_count(r, "CutsNoop"), "ok": optional_count(r, "CutsOK"),
                     # CA5's reading, when sampled: the holder's cut count and its last cut's guest write pause
                     "seq": optional_count(r, "CutSeq"), "pause": last_cut(r, "BarrierPauseNs"), "sync": last_cut(r, "SyncNs"),
                     "pops": last_cut(r, "PauseCandidateOps"), "visits": last_cut(r, "CandidateVisits"),
                     # the barrier's release, outside the guest pause: reported, never judged
                     "release": last_cut(r, "BarrierReleaseNs"),
                     # the bounded pre-barrier sync (--tail-bound): its passes and the tail the pause flushes
                     "presync": last_cut(r, "PreSyncNs"), "rounds": last_cut(r, "PreSyncRounds"), "tail": last_cut(r, "TailBytes"),
                     "over": last_cut_flag(r, "TailOverBound")})
    if not rows:
        raise Unreadable("no samples")
    for a, b in zip(rows, rows[1:]):
        if b["t"] < a["t"]:
            raise Unreadable("samples out of time order at %s" % utc(b["t"]))
        if b["staged"] < a["staged"]:
            raise Unreadable("StagedChunks decreased %d -> %d at %s: a counter reset" % (a["staged"], b["staged"], utc(b["t"])))
    return rows


def last_cut(r, k):
    lc = r.get("LastCut")
    return optional_count(lc, k) if isinstance(lc, dict) else None


def last_cut_flag(r, k):
    """A boolean of the last cut's record; anything else (absent, a number, a string) is no reading."""
    lc = r.get("LastCut")
    v = lc.get(k) if isinstance(lc, dict) else None
    return v if isinstance(v, bool) else None


def read_cli(text):
    lines = []
    for n, line in enumerate(text.splitlines(), 1):
        if not line.strip():
            continue
        m = re.match(r"(\d+(?:\.\d+)?) (.*)$", line)
        if not m:
            raise Unreadable("CLI line %d: no timestamp" % n)
        lines.append((float(m.group(1)), m.group(2)))
    begins = [t for t, x in lines if x == "BEGIN"]
    ends = [(t, x) for t, x in lines if re.fullmatch(r"END exit=\d+", x)]
    if len(begins) != 1 or len(ends) != 1 or ends[0][0] < begins[0]:
        raise Unreadable("the CLI bracket needs one BEGIN and one later END exit=N (found %d and %d)" % (len(begins), len(ends)))
    window = {"begin": begins[0], "end": ends[0][0], "exit": int(ends[0][1].split("=")[1])}
    reqs = []
    for i, (t, x) in enumerate(lines):
        r = re.search(r"request (\d+) ended: ([a-z_]+)", x)
        if r:
            rest = x if ", " in x and " left" in x else x + " " + (lines[i + 1][1] if i + 1 < len(lines) else "")
            left = re.search(r", ([0-9hms.]+) left", rest)
            reqs.append({"t": t, "n": int(r.group(1)), "code": r.group(2), "left": left.group(1) if left else None})
    for i, r in enumerate(reqs, 1):
        if r["n"] != i:
            raise Unreadable("CLI: request %d ended where request %d was due" % (r["n"], i))
        if not window["begin"] <= r["t"] <= window["end"] or (i > 1 and r["t"] < reqs[i - 2]["t"]):
            raise Unreadable("CLI: request %d ended outside the bracket or out of order" % r["n"])
    # the final answer is the last request; it ends at END
    reqs.append({"t": window["end"], "n": len(reqs) + 1, "code": "exit=%d" % window["exit"], "left": None})
    return window, reqs


ERR = re.compile(r' err="((?:[^"\\]|\\.)*)"\s*$')


def read_cuts(text, volume, window):
    out = []
    for n, line in enumerate(text.splitlines(), 1):
        if CUT_LINE not in line or ('volume="%s"' % volume) not in line:
            continue
        m = re.match(r"(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d+)", line)
        c = re.search(r"\bcandidates=(\d+)", line)
        s = re.search(r"\bstaged=(\d+)", line)
        e = ERR.search(line)
        if not (m and c and e):
            raise Unreadable("holder line %d: a cut-phases line without its time, candidates or a terminated err" % n)
        t = dt.datetime.strptime(m.group(1), "%Y/%m/%d %H:%M:%S.%f").replace(tzinfo=dt.timezone.utc).timestamp()
        if window["begin"] <= t <= window["end"]:  # another cut's line, even an adjacent one, is not this cut's evidence
            out.append({"t": t, "candidates": int(c.group(1)), "staged": int(s.group(1)) if s else None, "err": e.group(1)})
    return out


def read_pace(text):
    """The guest load's acknowledged writes, each by the time its flush returned (start + write + flush). Records must
    start in order and never repeat (a duplicated record is no second mutation)."""
    acks, seen, last = [], set(), -1
    for n, line in enumerate(text.splitlines(), 1):
        if not line.strip():
            continue
        f = line.split(" ")
        if len(f) != 5 or not all(x.isdigit() for x in f[:4]) or not f[4]:
            raise Unreadable("pace log line %d: not start_ns write_ns flush_ns lba result" % n)
        start, wr, fl, lba = (int(x) for x in f[:4])
        if start < last:
            raise Unreadable("pace log line %d: out of order" % n)
        if (start, lba) in seen:
            raise Unreadable("pace log line %d: a duplicated record" % n)
        seen.add((start, lba))
        last = start
        if f[4] == "ok":
            acks.append((start + wr + fl) / 1e9)
    return acks


def ending(err):
    if not err:
        return "published"
    if "context canceled" in err:
        return "request bound"
    return "refused: " + err


def attempts(samples, reqs, cuts, window):
    sampled = {}
    for s in samples:
        a = s["cut"]
        if a is None or not (window["begin"] <= s["t"] <= window["end"]):
            continue
        e = sampled.setdefault(a["attempt"], {"attempt": a["attempt"], "start": a["start"], "phases": {}, "samples": []})
        e["phases"].setdefault(a["phase"], a["phase_start"])
        e["samples"].append(s)
    order = sorted(sampled.values(), key=lambda e: e["start"])
    rows, lines, li = [], sorted(cuts, key=lambda c: c["t"]), 0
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
            "attempt": str(e["attempt"]), "start": e["start"], "phases": sorted(e["phases"].items(), key=lambda kv: kv[1]),
            "request": req["n"], "request_end": req["t"], "request_code": req["code"], "request_left": req["left"],
            "candidates": ss[0]["dirty"], "line_candidates": line["candidates"] if line else None,
            "stage_s": round(last_inc - e["start"], 1), "staged": ss[-1]["staged"] - ss[0]["staged"],
            "staging_cut_off": bool(rising and end_text == "request bound"), "end": end_text, "err": line["err"] if line else None,
        })
        rows.extend(unsampled(x, reqs) for x in mine[1:])
    rows.extend(unsampled(x, reqs) for x in lines[li:])
    return rows


def unsampled(line, reqs):
    req = next((r for r in reqs if r["t"] >= line["t"]), reqs[-1])
    return {"attempt": "unsampled", "start": None, "phases": [], "request": req["n"], "request_end": req["t"],
            "request_code": req["code"], "request_left": req["left"], "candidates": None, "line_candidates": line["candidates"],
            "stage_s": None, "staged": None, "staging_cut_off": False, "end": ending(line["err"]), "err": line["err"], "line_t": line["t"]}


SEALED = re.compile(r"sealed HEAD generation: (\d+)$")
COMMIT = re.compile(r"gen=(\d+)->(\d+) head_write=commit\b")
UNCHANGED = re.compile(r"gen=(\d+)->(\d+) head_write=snapshot-unchanged\b")


def of_volume(line, volume):
    """A holder line of exactly VOLUME: its label is "VOLUME-<layout id>" (hex); a prefix neighbour ("VOLUME-other-...")
    is another volume."""
    return re.search(r'\bvolume="%s-[0-9a-f]+"' % re.escape(volume), line) is not None


def read_stop(history_text, volume):
    """The volume's one stop and the HEAD read on each side of it (by sequence), from the run's history."""
    recs = []
    for n, line in enumerate(history_text.splitlines(), 1):
        if line.strip():
            try:
                r = json.loads(line)
            except ValueError:
                raise Unreadable("history line %d: not JSON" % n)
            if not isinstance(r, dict) or not posint(r.get("seq")) or not isinstance(r.get("kind"), str):
                raise Unreadable("history line %d: a record without its seq and kind" % n)
            recs.append(r)
    stops = [r for r in recs if r.get("kind") == "invoke" and r.get("verb") == "stop" and r.get("volume") == volume]
    if len(stops) != 1:
        raise Unreadable("history: %d stops of %s (exactly one is judged)" % (len(stops), volume))
    inv = stops[0]
    done = [r for r in recs if r.get("kind") == "complete" and r.get("of") == inv.get("seq")]
    if len(done) != 1:
        raise Unreadable("history: the stop of %s has %d completions" % (volume, len(done)))
    obs = [r for r in recs if r.get("kind") == "observe" and r.get("volume") == volume]
    before = [r for r in obs if r["seq"] < inv["seq"]]
    after = [r for r in obs if r["seq"] > done[0]["seq"]]
    head = lambda r: ((r or {}).get("result") or {}).get("head")
    return {"stop": inv, "done": done[0], "before": head(before[-1]) if before else None, "after": head(after[0]) if after else None}


def posint(x):
    return isinstance(x, int) and not isinstance(x, bool) and x > 0


def stop_proof(stop, window, sealed_lines):
    """CA3 of a stop: (verdict, findings) from the stop's record and the HEAD read on each side."""
    done = stop["done"]
    if done.get("outcome") != "ok":
        return "FAIL", ["the stop answered %s" % done.get("outcome")]
    res = done.get("result") if isinstance(done.get("result"), dict) else {}
    g = res.get("sealed_gen")
    if not posint(g):
        return "UNKNOWN", ["the stop's record holds no sealed generation (a positive integer): %r" % (g,)]
    try:
        bound = float(res["bracket_begin"]) == window["begin"]
    except (KeyError, TypeError, ValueError):
        return "UNKNOWN", ["the stop's record names no bracket: it is not bound to this window"]
    if not bound:
        return "UNKNOWN", ["the stop's record names the bracket begun at %s, not this one (%s): another window's stop" % (res["bracket_begin"], window["begin"])]
    stop_epoch = (stop["stop"].get("args") or {}).get("epoch") if isinstance(stop["stop"].get("args"), dict) else None
    if not posint(stop_epoch):
        return "UNKNOWN", ["the stop's record holds no epoch (a positive integer): %r" % (stop_epoch,)]
    if sealed_lines != [g]:
        return "FAIL", ["the CLI's sealed generation lines %s do not name the stop's sealed_gen %d" % (sealed_lines, g)]
    pre, post = stop["before"], stop["after"]
    if not isinstance(pre, dict) or not isinstance(post, dict):
        return "UNKNOWN", ["stop judged without HEAD: %s" % ", ".join(
            w for w, h in (("no HEAD read before the stop", pre), ("no HEAD read after it", post)) if not isinstance(h, dict))]
    if pre.get("state") != "" or not isinstance(pre.get("holder"), str) or not pre.get("holder") or \
            not isinstance(pre.get("claim_id"), str) or not pre.get("claim_id") or not posint(pre.get("epoch")):
        return "UNKNOWN", ["the HEAD read before the stop is not a live HEAD naming its holder, claim and epoch: %s" % json.dumps(pre, sort_keys=True)]
    malformed = [k for k in ("gen", "epoch") if not posint(post.get(k))]
    if malformed:
        return "UNKNOWN", ["the HEAD read after the stop has no %s (a positive integer): %s" % (" or ".join(malformed), json.dumps(post, sort_keys=True))]
    want = {"state": "detached", "activity": "idle", "gen": g, "epoch": pre.get("epoch"), "holder": pre["holder"], "claim_id": pre["claim_id"]}
    off = ["%s %r (want %r)" % (k, post.get(k), w) for k, w in want.items() if post.get(k) != w]
    if stop_epoch != pre["epoch"]:
        off.append("the stop ran at epoch %r, HEAD was at %r" % (stop_epoch, pre["epoch"]))
    if off:
        return "FAIL", ["the HEAD read after the stop is not its detach: " + "; ".join(off)]
    return "PASS", ["HEAD read after the stop: detached, idle, gen %d = the sealed generation, epoch %s, holder %s, claim %s; exit 0"
                    % (g, pre.get("epoch"), pre["holder"], pre["claim_id"][:8])]


def judge(rows, baseline, terminal, window, acks, stop=None, cuts=None, holder_commits=None, sealed_lines=None,
          unchanged=None):
    v = {}
    # an unchanged root's snapshot, published by the holder in the window: one HEAD write, no cut, no cut-phases line.
    # It is credited only to the lineless attempt whose interval holds it, and only when that attempt had no dirty
    # candidate (nothing to cut); with no sampled attempt at all, only when the baseline had nothing dirty.
    credit = unchanged_credit(rows, unchanged, window, baseline)
    since = baseline["t"] if baseline else window["begin"]
    acked = sum(1 for t in acks if since <= t <= window["end"]) if acks is not None else 0
    refused = [r for r in rows if r["err"] and NOT_WRITTEN in r["err"]]
    lineless = [r for r in rows if r["end"] == "no line"]
    if refused:
        v["CA1"] = ("FAIL", ["attempt %s: %s" % (r["attempt"], r["err"][:160]) for r in refused])
    elif [r for r in lineless if r["attempt"] not in credit["rows"]]:
        v["CA1"] = ("UNKNOWN", ["attempt %s has no line: whether its commit was refused is unknown" % r["attempt"]
                                for r in lineless if r["attempt"] not in credit["rows"]])
    elif lineless:
        v["CA1"] = ("PASS", ["attempt %s: no commit, the snapshot was published unchanged (snapshot-unchanged gen %d->%d) with no "
                             "dirty candidate, so no cut ran" % (a, u["gen_from"], u["gen_to"]) for a, u in sorted(credit["rows"].items())])
    else:
        v["CA1"] = ("PASS", [])
    if baseline is None:
        v["CA2"] = ("UNKNOWN", ["no baseline: no sample at or before BEGIN with no cut in progress"])
    elif stop is not None:
        lineless_rows = [r for r in rows if r["end"] == "no line"]
        counts = [c["staged"] for c in cuts or []]
        if not counts or cuts[-1]["err"] != "":
            v["CA2"] = ("UNKNOWN", ["the stop has no terminal sample and no staging evidence: %s" % (
                "no cut-phases line of the volume in the window" if not counts else "its last line in the window is not the publication")])
        elif lineless_rows or None in counts:
            v["CA2"] = ("UNKNOWN", ["the stop has no terminal sample and its holder's staged count is incomplete: %s" % (
                "%d sampled attempts without a line" % len(lineless_rows) if lineless_rows else "a cut-phases line without staged=")])
        else:
            staged, bound = sum(counts), baseline["dirty"] + acked
            note = "%d staged by the holder's own count over %d lines (no terminal sample: the holder exits), bound %d (dirty %d%s)" % (
                staged, len(counts), bound, baseline["dirty"], (" + %d acknowledged guest writes" % acked) if acked else "")
            v["CA2"] = ("FAIL", [note + ": %d staged again" % (staged - bound)]) if staged > bound else ("PASS", [note])
    elif terminal is None:
        v["CA2"] = ("UNKNOWN", ["no terminal sample: none at or after END with no cut in progress (the final staging is not covered)"])
    else:
        staged = terminal["staged"] - baseline["staged"]
        bound = baseline["dirty"] + acked
        note = "%d staged from the baseline to the terminal sample, bound %d (dirty %d%s)" % (
            staged, bound, baseline["dirty"], (" + %d acknowledged guest writes" % acked) if acked else "")
        v["CA2"] = ("FAIL", [note + ": %d staged again" % (staged - bound)]) if staged > bound else ("PASS", [note])
    pub = [r for r in rows if r["err"] == ""]
    if window["exit"] != 0:
        v["CA3"] = ("FAIL", ["the command exited %d" % window["exit"]])
    elif stop is not None:
        verdict, findings = stop_proof(stop, window, sealed_lines)
        commits = holder_commits or []
        findings.append("detail: the holder logged %s" % (", ".join("commit gen %d->%d" % c for c in commits) if commits
                                                          else "no head_write=commit line in the window"))
        v["CA3"] = (verdict, findings)
    elif pub:
        v["CA3"] = ("PASS", ["attempt %s published; exit 0" % pub[0]["attempt"]])
    elif credit["published"] is not None:
        u = credit["published"]
        v["CA3"] = ("PASS", ["exit 0; the holder published the snapshot unchanged (head_write=snapshot-unchanged gen %d->%d, "
                             "snapshots %d, activity idle) with no dirty candidate: an unchanged root runs no cut, so it has "
                             "no cut-phases line" % (u["gen_from"], u["gen_to"], u["snapshots"])])
    elif not rows and noop_proven(baseline, terminal):
        v["CA3"] = ("PASS", ["exit 0, no attempt and no line; the holder counted a no-op cut (CutsNoop %d -> %d, CutsOK unchanged)"
                             % (baseline["noop"], terminal["noop"])])
    elif not rows:
        v["CA3"] = ("UNKNOWN", ["exit 0 with no line, and no no-op counted by the holder: work may have run without its evidence"])
    else:
        v["CA3"] = ("UNKNOWN", ["exit 0, an attempt ran, but no publication line is in the window"])
    if acks is not None:
        during = sum(1 for t in acks if window["begin"] <= t <= window["end"])
        v["CA4"] = (("PASS", ["%d guest writes acknowledged during the cut" % during]) if during
                    else ("FAIL", ["the guest load acknowledged no write during the cut: the under-load row was not exercised"]))
    return v


def write_pause_check(samples, baseline, terminal, window, acks, tail_bound=False):
    """CA5: (verdict, findings) of the guest write pause of every cut counted from the baseline to the terminal sample."""
    during = sum(1 for t in acks if window["begin"] <= t <= window["end"]) if acks is not None else 0
    cls = "loaded" if during else "idle"
    why = ("%d guest writes acknowledged inside the window" % during if during else
           "no guest write acknowledged inside the window" if acks is not None else "no guest load ran")
    if baseline is None or terminal is None:
        return pause_verdict(cls, why, [], ["no %s sample: the cuts of the window are not bounded, their pauses unmeasured" % (
            "baseline" if baseline is None else "terminal")], tail_bound=tail_bound)
    i0 = next(i for i, s in enumerate(samples) if s is baseline)
    i1 = next(i for i, s in enumerate(samples) if s is terminal)
    span = samples[i0:i1 + 1]
    # every sample is read, and every finding kept: an unreadable sample or pair never stops the scan, so a pause over
    # the budget read anywhere in the span is a FAIL, and an earlier unknown is never forgotten by a later reading
    cuts, unknown, tail_unknown, last_att, a = [], [], [], None, None
    for b in span:
        if b["seq"] is None:
            # compared across: the next readable sample is judged against the last readable one
            unknown.append("CutSeq absent on the sample at %s: the cuts of the window cannot all be counted" % utc(b["t"]))
        elif a is not None and b["seq"] < a["seq"]:
            unknown.append("CutSeq fell %d -> %d at %s: a counter reset (a restart), its cuts unmeasured" % (a["seq"], b["seq"], utc(b["t"])))
        elif a is not None and b["seq"] > a["seq"]:
            d = b["seq"] - a["seq"]
            if d > 1:
                unknown.append("CutSeq rose %d -> %d between the samples at %s and %s: %d cuts the samples never read" % (
                    a["seq"], b["seq"], utc(a["t"]), utc(b["t"]), d - 1))
            # the cut this sample reads: the attempt last seen in progress before it (none: no sample saw it run)
            name = "cut CutSeq %d (attempt %s)" % (b["seq"], last_att or "unsampled")
            last_att = None
            # two predicates, each on its own fields: the timing (b) on BarrierPauseNs and SyncNs, the candidate work
            # (a) on PauseCandidateOps. A field absent leaves only its own predicate unknown; the other is still judged
            absent = [k for k, f in (("BarrierPauseNs", "pause"), ("SyncNs", "sync")) if b[f] is None]
            timed = not absent and b["sync"] <= b["pause"]
            if absent:
                unknown.append("%s: no LastCut.%s (a non-negative integer) on the sample at %s: its timing is unread" % (
                    name, " or LastCut.".join(absent), utc(b["t"])))
            elif not timed:
                unknown.append("%s: SyncNs %d ns above its BarrierPauseNs %d ns on the sample at %s: the sync is inside the "
                               "pause, so this is no reading of it" % (name, b["sync"], b["pause"], utc(b["t"])))
            if b["pops"] is None:
                unknown.append("%s: no LastCut.PauseCandidateOps (a non-negative integer) on the sample at %s: its candidate "
                               "work is unread" % (name, utc(b["t"])))
            # (c) with --tail-bound, the pre-barrier tail: its own predicate on TailBytes and TailOverBound
            if tail_bound and (b["tail"] is None or b["over"] is None):
                tail_unknown.append("%s: no LastCut.%s on the sample at %s: its tail is unread (a build without the bounded "
                                    "pre-barrier sync reports none)" % (name, " or LastCut.".join(
                                        k for k, f in (("TailBytes (a non-negative integer)", "tail"),
                                                       ("TailOverBound (a boolean)", "over")) if b[f] is None), utc(b["t"])))
            cuts.append({"cut": name, "pause_ns": b["pause"] if timed else None, "sync_ns": b["sync"] if timed else None,
                         "pause_candidate_ops": b["pops"], "candidate_visits": b["visits"], "pre_sync_ns": b["presync"],
                         "pre_sync_rounds": b["rounds"], "tail_bytes": b["tail"], "tail_over_bound": b["over"],
                         # a metric only: no predicate reads it, and it is never added to the budget's pause - sync
                         "barrier_release_ns": b["release"],
                         "pause_plus_release_ns": b["pause"] + b["release"] if timed and b["release"] is not None else None})
        if b["seq"] is not None:
            a = b
        if b["cut"] is not None:
            last_att = str(b["cut"]["attempt"])
    if not cuts and not unknown:
        unknown.append("CutSeq did not rise from the baseline to the terminal sample (%d): no cut's pause was measured" % a["seq"])
    return pause_verdict(cls, why, cuts, unknown, tail_unknown, tail_bound)


def pause_verdict(cls, why, cuts, unknown, tail_unknown=(), tail_bound=False):
    """CA5's verdict, findings and summary from the cuts read (each its own record) and the unknowns met. The tail's
    unknowns (tail_unknown) leave CA5 UNKNOWN but not the window incomplete: flatness reads the timing only."""
    read = [c for c in cuts if c["pause_ns"] is not None]
    fails = []
    for c in cuts:
        if tail_bound and c["tail_bytes"] is not None and c["tail_bytes"] > TAIL_BOUND_BYTES:
            fails.append("%s, %s: TailBytes %d > %d: the pause's own sync flushes more than the pre-barrier tail bound%s" % (
                c["cut"], cls, c["tail_bytes"], TAIL_BOUND_BYTES, " (TailOverBound set)" if c["tail_over_bound"] else ""))
        elif tail_bound and c["tail_over_bound"] is True:
            fails.append("%s, %s: TailOverBound set (TailBytes %s): the product left a tail above its bound" % (
                c["cut"], cls, "-" if c["tail_bytes"] is None else c["tail_bytes"]))
        if c["pause_candidate_ops"]:
            fails.append("%s, %s: PauseCandidateOps %d > 0: per-candidate work inside the guest pause (it grows with the "
                         "candidates)" % (c["cut"], cls, c["pause_candidate_ops"]))
        if c["pause_ns"] is not None and c["pause_ns"] - c["sync_ns"] > PAUSE_BUDGET_NS:
            fails.append("%s, %s: barrier pause %d ns minus in-pause sync %d ns = %d ns > %d ns (%s)" % (
                c["cut"], cls, c["pause_ns"], c["sync_ns"], c["pause_ns"] - c["sync_ns"], PAUSE_BUDGET_NS, why))
    sync_only = ["%s, %s: total over W by the in-pause sync only: pause %d ns, sync %d ns, pause-sync %d ns (W %d ns)" % (
        c["cut"], cls, c["pause_ns"], c["sync_ns"], c["pause_ns"] - c["sync_ns"], PAUSE_BUDGET_NS)
        for c in read if c["pause_ns"] > PAUSE_BUDGET_NS >= c["pause_ns"] - c["sync_ns"]]
    dash = lambda x: "-" if x is None else x
    release = lambda c: ("release not reported" if c["barrier_release_ns"] is None else
                         "release %d ns, pause+release %d ns (informational)" % (c["barrier_release_ns"], c["pause_plus_release_ns"]))
    per_cut = ["%s: pause %d ns, sync %d ns, pause-sync %d ns, PauseCandidateOps %s, CandidateVisits %s, %s%s" % (
        c["cut"], c["pause_ns"], c["sync_ns"], c["pause_ns"] - c["sync_ns"], dash(c["pause_candidate_ops"]),
        dash(c["candidate_visits"]), release(c),
        ", PreSyncRounds %s, TailBytes %s" % (dash(c["pre_sync_rounds"]), dash(c["tail_bytes"])) if tail_bound else "") for c in read]
    complete = not unknown and bool(read)
    summary = {"check": "CA5", "class": cls, "complete": complete, "budget_ns": PAUSE_BUDGET_NS, "classes": {}, "cuts": cuts}
    if complete:
        visits = [c["candidate_visits"] for c in read]
        summary["classes"][cls] = {
            "cuts": len(read), "max_pause_minus_sync_ns": max(c["pause_ns"] - c["sync_ns"] for c in read),
            "max_sync_ns": max(c["sync_ns"] for c in read), "max_pause_ns": max(c["pause_ns"] for c in read),
            "max_pause_candidate_ops": max(c["pause_candidate_ops"] for c in read),
            "max_candidate_visits": None if None in visits else max(visits)}
        # the barrier's release, informational (never in a predicate): the class max only when every cut gave it
        rel = [c["barrier_release_ns"] for c in read]
        summary["classes"][cls].update({
            "max_barrier_release_ns": None if None in rel else max(rel),
            "max_pause_plus_release_ns": None if None in rel else max(c["pause_plus_release_ns"] for c in read)})
    if complete and tail_bound:
        # the pre-barrier tail (--tail-bound), when every cut gave it (else null)
        tails, overs, rounds = ([c[k] for c in read] for k in ("tail_bytes", "tail_over_bound", "pre_sync_rounds"))
        summary["classes"][cls].update({"max_tail_bytes": None if None in tails else max(tails),
                                        "any_tail_over_bound": None if None in overs else any(overs),
                                        "max_pre_sync_rounds": None if None in rounds else max(rounds)})
    if fails:
        verdict, findings = "FAIL", fails + unknown + list(tail_unknown) + sync_only + per_cut
    elif unknown or tail_unknown:
        verdict, findings = "UNKNOWN", unknown + list(tail_unknown) + sync_only + per_cut
    else:
        net = max(read, key=lambda c: c["pause_ns"] - c["sync_ns"])
        sync = max(read, key=lambda c: c["sync_ns"])
        m = summary["classes"][cls]
        verdict, findings = "PASS", ["%s: max %d ns over %d cut%s (%s), pause minus in-pause sync, budget %d ns; max in-pause "
                                     "sync %d ns (%s); max pause %d ns; PauseCandidateOps 0 on every cut; max "
                                     "CandidateVisits %s; %s" % (
                                         cls, m["max_pause_minus_sync_ns"], len(read), "" if len(read) == 1 else "s",
                                         net["cut"], PAUSE_BUDGET_NS, m["max_sync_ns"], sync["cut"], m["max_pause_ns"],
                                         "-" if m["max_candidate_visits"] is None else m["max_candidate_visits"], why)
                                     ] + sync_only + per_cut
        if tail_bound:
            tail = max(read, key=lambda c: c["tail_bytes"])
            findings[0] += "; max TailBytes %d (%s), max PreSyncRounds %s, bound %d" % (
                tail["tail_bytes"], tail["cut"], dash(m["max_pre_sync_rounds"]), TAIL_BOUND_BYTES)
    summary["verdict"] = verdict
    return verdict, findings, summary


def unchanged_credit(rows, unchanged, window, baseline):
    """Which lineless attempts an unchanged-snapshot HEAD write accounts for: {"rows": {attempt: write}, "published":
    the crediting write or None}. A write is a publication when it leaves snapshots >= 1 and activity idle. It credits
    the lineless sampled attempt whose half-open interval ([its start, the next sampled attempt's start); the last one
    through END) holds
    it, when that attempt's dirty candidates were 0. With no sampled attempt, it is the publication only when the
    baseline had nothing dirty."""
    pubs = [u for u in (unchanged or []) if u["activity"] == "idle" and u["snapshots"] >= 1]
    sampled = sorted((r for r in rows if r.get("start") and r["attempt"] != "unsampled"), key=lambda r: r["start"])
    out = {"rows": {}, "published": None}
    for k, r in enumerate(sampled):
        until = sampled[k + 1]["start"] if k + 1 < len(sampled) else window["end"]
        if r["end"] != "no line" or r["candidates"] != 0:
            continue
        # half-open, [start, next start): a write at the next attempt's start is that attempt's; the last runs through END
        last = k + 1 == len(sampled)
        mine = [u for u in pubs if r["start"] <= u["t"] and (u["t"] <= until if last else u["t"] < until)]
        if mine:
            out["rows"][r["attempt"]] = mine[0]
            out["published"] = out["published"] or mine[0]
    if not sampled and pubs and baseline is not None and baseline["dirty"] == 0:
        out["published"] = pubs[0]
    return out


def noop_proven(baseline, terminal):
    """A no-op is the holder's own count, never an inference from quiet counters: from the baseline to the terminal
    sample CutsNoop rose, CutsOK did not, and nothing was staged."""
    if baseline is None or terminal is None or None in (baseline["noop"], terminal["noop"], baseline["ok"], terminal["ok"]):
        return False
    return terminal["noop"] > baseline["noop"] and terminal["ok"] == baseline["ok"] and terminal["staged"] == baseline["staged"]


def table(rows):
    lines = ["| attempt | request (end, left) | start | phases (sampled) | candidates (samples / line) | stage s | staged | staging cut off | end |",
             "|---|---|---|---|---|---|---|---|---|"]
    for r in rows:
        req = "%d (%s, %s, %s left)" % (r["request"], utc(r["request_end"]), r["request_code"], r["request_left"] or "?")
        cand = "%s / %s" % ("-" if r["candidates"] is None else r["candidates"], "-" if r["line_candidates"] is None else r["line_candidates"])
        lines.append("| %s | %s | %s | %s | %s | %s | %s | %s | %s |" % (
            r["attempt"], req, utc(r["start"]) if r["start"] else ("line " + utc(r.get("line_t"))),
            ", ".join("%s %s" % (p, utc(t)) for p, t in r["phases"]), cand,
            "-" if r["stage_s"] is None else "%.0f" % r["stage_s"], "-" if r["staged"] is None else r["staged"],
            "yes" if r["staging_cut_off"] else "no", r["end"][:120]))
    return "\n".join(lines) + "\n"


def read_holder_commits(text, volume, window):
    """The holder's own HEAD commit lines of VOLUME (its directory "VOLUME-<layout>") inside the window: detail only."""
    out = []
    for line in text.splitlines():
        if not of_volume(line, volume):
            continue
        m = re.match(r"(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d+)", line)
        c = COMMIT.search(line)
        if m and c:
            t = dt.datetime.strptime(m.group(1), "%Y/%m/%d %H:%M:%S.%f").replace(tzinfo=dt.timezone.utc).timestamp()
            if window["begin"] <= t <= window["end"]:
                out.append((int(c.group(1)), int(c.group(2))))
    return out


def read_unchanged(text, volume, window):
    """The holder's head_write=snapshot-unchanged writes of VOLUME (its directory "VOLUME-<layout>") inside the window,
    each with its generations, the activity it left and the snapshot count it recorded."""
    out = []
    for line in text.splitlines():
        if not of_volume(line, volume):
            continue
        m = re.match(r"(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d\.\d+)", line)
        u = UNCHANGED.search(line)
        a = re.search(r"\bactivity=(\S*)", line)
        s = re.search(r"\bsnapshots=(\d+)", line)
        if not (m and u and a and s):
            continue
        t = dt.datetime.strptime(m.group(1), "%Y/%m/%d %H:%M:%S.%f").replace(tzinfo=dt.timezone.utc).timestamp()
        if window["begin"] <= t <= window["end"]:
            out.append({"t": t, "gen_from": int(u.group(1)), "gen_to": int(u.group(2)), "activity": a.group(1),
                        "snapshots": int(s.group(1))})
    return out


def run(samples_text, cli_text, holder_text, volume, pace_text=None, history_text=None, write_pause=False, summary=None,
        tail_bound=False):
    """rows and verdicts; with write_pause and a dict as summary, CA5's summary is put in it (--write-pause-out)."""
    out = summary if summary is not None else {}
    out.update(unread_summary())
    try:
        samples = read_samples(samples_text)
        window, reqs = read_cli(cli_text)
        before = [s for s in samples if s["t"] <= window["begin"]]
        after = [s for s in samples if s["t"] >= window["end"]]
        # the baseline and the terminal sample bound CA2 only: their absence leaves CA2 UNKNOWN, never CA1 or CA3
        baseline = before[-1] if before and before[-1]["cut"] is None else None
        terminal = after[0] if after and after[0]["cut"] is None else None
        cuts = read_cuts(holder_text, volume, window)
        acks = read_pace(pace_text) if pace_text is not None else None
        stop = read_stop(history_text, volume) if history_text is not None else None
        # the CLI's sealed generation, from the bracket's own timestamped lines inside [BEGIN, END] only
        sealed = []
        for line in cli_text.splitlines():
            m = re.match(r"(\d+(?:\.\d+)?) (.*)$", line)
            s = SEALED.search(m.group(2)) if m else None
            if s and window["begin"] <= float(m.group(1)) <= window["end"]:
                sealed.append(int(s.group(1)))
    except Unreadable as e:
        return [], {k: ("UNKNOWN", ["input: %s" % e]) for k in checks(pace_text is not None, write_pause)}
    rows = attempts(samples, reqs, cuts, window)
    if stop is None:
        v = judge(rows, baseline, terminal, window, acks, unchanged=read_unchanged(holder_text, volume, window))
    else:
        v = judge(rows, baseline, terminal, window, acks, stop=stop, cuts=cuts,
                  holder_commits=read_holder_commits(holder_text, volume, window), sealed_lines=sealed)
    if write_pause and stop is None:
        verdict, findings, s = write_pause_check(samples, baseline, terminal, window, acks, tail_bound=tail_bound)
        v["CA5"] = (verdict, findings)
        out.update(s)
    elif write_pause:
        v["CA5"] = ("UNKNOWN", ["a stop: its holder exits after the commit, so no sample reads the stop's own LastCut"])
    return rows, v


def unread_summary():
    """The CA5 summary of a window whose cuts were not read: no class to compare."""
    return {"check": "CA5", "verdict": "UNKNOWN", "class": None, "complete": False, "budget_ns": PAUSE_BUDGET_NS,
            "classes": {}, "cuts": []}


def checks(paced, write_pause):
    return CHECKS + (("CA4",) if paced else ()) + (("CA5",) if write_pause else ())


def read_text(path):
    """A file's text, or the reason it cannot be read (an Unreadable), or None when no path was given."""
    if path is None:
        return None
    try:
        with open(path, encoding="utf-8") as fh:
            return fh.read()
    except (OSError, UnicodeDecodeError) as e:
        return Unreadable("%s: %s" % (path, e))


PRODUCT = re.compile(r"product ([0-9a-f]{40}) dirty=\s*(\d+)$")


def run_identity(history_text, build_text, volume):
    """The run's own records of what it ran, for the cross-run cohort (pause_flatness.py --row1-gate): the size VOLUME
    was created at (its one create with outcome ok in the history: the size the action passed to the product; a restore
    target's is its source's) and the product commit of the run's build receipt (exactly one line "product <sha>
    dirty=<n>"). A record that is missing, ambiguous or unreadable leaves its field None and says why in errors."""
    run = {"volume": volume, "size_bytes": None, "size_from": None, "product": None, "product_dirty": None, "errors": []}
    if history_text is None or isinstance(history_text, Unreadable):
        run["errors"].append("no history: %s" % (history_text or "not given"))
    else:
        recs = []
        for n, line in enumerate(history_text.splitlines(), 1):
            if line.strip():
                try:
                    r = json.loads(line)
                except ValueError:
                    r = None
                if not isinstance(r, dict):
                    run["errors"].append("history line %d: not a record" % n)
                    recs = None
                    break
                recs.append(r)
        if recs is not None:
            done = {r.get("of"): r for r in recs if r.get("kind") == "complete"}
            ok = lambda verb, vol: [r for r in recs if r.get("kind") == "invoke" and r.get("verb") == verb and r.get("volume") == vol
                                    and (done.get(r.get("seq")) or {}).get("outcome") == "ok"]
            source, how = volume, "create of %s" % volume
            if not ok("create", volume):
                restores = ok("restore", volume)
                if len(restores) == 1 and isinstance((restores[0].get("args") or {}).get("source"), str):
                    source = restores[0]["args"]["source"]
                    how = "restore of %s from %s, create of %s" % (volume, source, source)
            creates = ok("create", source)
            size = (creates[0].get("args") or {}).get("size_bytes") if len(creates) == 1 else None
            if len(creates) != 1:
                run["errors"].append("%d creates of %s with outcome ok (exactly one gives the size)" % (len(creates), source))
            elif not posint(size):
                run["errors"].append("the create of %s records no size (a positive integer): %r" % (source, size))
            else:
                run["size_bytes"], run["size_from"] = size, how
    if build_text is None or isinstance(build_text, Unreadable):
        run["errors"].append("no build receipt: %s" % (build_text or "not given"))
    else:
        lines = [l.strip() for l in build_text.splitlines() if l.startswith("product ")]
        m = PRODUCT.match(lines[0]) if len(lines) == 1 else None
        if m is None:
            run["errors"].append("the build receipt has %s, not one line \"product <40-hex sha> dirty=<n>\"" % (
                "%d product lines" % len(lines) if len(lines) != 1 else repr(lines[0])))
        else:
            run["product"], run["product_dirty"] = m.group(1), int(m.group(2))
    return run


def main(argv):
    p = argparse.ArgumentParser(description="per-attempt table and checks of one chunk volume's cut")
    p.add_argument("samples")
    p.add_argument("cli")
    p.add_argument("holder")
    p.add_argument("volume")
    p.add_argument("--pace-log")
    p.add_argument("--stop", metavar="HISTORY", help="the cut was a stop: judge its completion from the HEAD read after it")
    p.add_argument("--write-pause", action="store_true", help="judge CA5: every cut's guest write pause within PAUSE_BUDGET_NS")
    p.add_argument("--write-pause-out", metavar="PAUSE.json", help="with --write-pause: write CA5's summary (pause_flatness.py's input)")
    p.add_argument("--tail-bound", action="store_true", help="with --write-pause: each cut's pre-barrier tail within TAIL_BOUND_BYTES")
    p.add_argument("--history", metavar="HISTORY", help="with --write-pause-out: the run's history, for the size its volume was created at")
    p.add_argument("--build", metavar="BUILD.txt", help="with --write-pause-out: the run's build receipt, for its product commit")
    p.add_argument("--table")
    p.add_argument("--json")
    a = p.parse_args(argv)
    if a.write_pause_out and not a.write_pause:
        p.error("--write-pause-out needs --write-pause")
    if a.tail_bound and not a.write_pause:
        p.error("--tail-bound is a part of CA5: it needs --write-pause")
    if (a.history or a.build) and not a.write_pause_out:
        p.error("--history and --build record the run in CA5's summary: they need --write-pause-out")
    summary = {}

    def write_summary():
        if a.write_pause_out:
            out = dict(summary or unread_summary())
            if a.history or a.build:
                out["run"] = run_identity(read_text(a.history), read_text(a.build), a.volume)
            with open(a.write_pause_out, "w", encoding="utf-8", newline="\n") as fh:
                json.dump(out, fh, indent=1)
    texts = []
    for f in [a.samples, a.cli, a.holder] + ([a.pace_log] if a.pace_log else []) + ([a.stop] if a.stop else []):
        try:
            with open(f, encoding="utf-8") as fh:
                texts.append(fh.read())
        except (OSError, UnicodeDecodeError) as e:
            print("%s UNKNOWN: input %s: %s" % ("/".join(checks(bool(a.pace_log), a.write_pause)), f, e))
            write_summary()
            return 1
    rows, verdicts = run(texts[0], texts[1], texts[2], a.volume, texts[3] if a.pace_log else None, texts[-1] if a.stop else None,
                         write_pause=a.write_pause, summary=summary, tail_bound=a.tail_bound)
    write_summary()
    if a.table:
        with open(a.table, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(table(rows))
    if a.json:
        with open(a.json, "w", encoding="utf-8", newline="\n") as fh:
            json.dump({"attempts": rows, "verdicts": {k: {"verdict": x, "findings": f} for k, (x, f) in verdicts.items()}}, fh, indent=1)
    for k in sorted(verdicts):
        x, f = verdicts[k]
        print("%s %s%s" % (k, x, (": " + "; ".join(f)) if f else ""))
    return 0 if all(x == "PASS" for x, _ in verdicts.values()) else 1


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
