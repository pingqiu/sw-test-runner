"""V0's baseline table, from run histories alone.

    v0-table.py HISTORY [HISTORY ...] [--json OUT] [--md OUT]
                [--project-size BYTES] [--project-pattern PATTERN]
                [--before TABLE.json]

One row per operation of each history (an invoke and its complete), one per
verify (an observation timed from its start to its record), one per
cleaning (a snapshot delete through the holder and the await of the pass it
kicks) and one per maintenance probe (op maintenance#N: the runner's timing
of the pass a snapshot delete kicked, v3_op_await_maintenance). Every value comes from a typed record of that history, never from a
log. The observations are the scenario's v3_op_observe of the row's volume
right before and right after the operation; an operation with no volume (a
master restart) takes the first observation after it, of any volume, and the
last before it of that volume.

  S, C, N, V    the formula's variables: S the create's args.size_bytes of the
                row's volume (a restore target: its source's); C the dirty
                chunks when the operation starts (Chunk.Stats.DirtyChunks of
                the observation before); N the snapshots present then (the
                observation before: HEAD's snapshot names); V the volumes
                that exist then (ok creates and restores, less ok deletes)
  pattern, measures
                the run header's scale_pattern, the WORKLOAD pattern (not an
                observed state; the after column keeps the operation's
                phase), and what it measures: zero (nothing written before
                the first cut) exercises only the loops over chunk indices;
                perchunk (one block in every chunk) also the manifests,
                commit checks and HEAD's chunk map. One never stands in for
                the other.
  holder_memory_limit_mib
                the Go soft memory limit (MiB) of the holder serving the
                row's volume, from ESTABLISHED launches only: an attach of
                the volume that completed ok sets its args.holder_memory_limit_mib
                ("default" when it passed none: the product's own default;
                0 only when 0 was passed, GOMEMLIMIT kept); an attach
                refused started nothing and keeps the limit before it; an
                attach that completed unknown (or refused_effect), or is
                still open at the row, makes it "unknown" until a later ok
                attach (the running holder is then not known); a restart
                keeps its holder's command line, so its limit. Read at the
                row's completion (an attach's own row: what it established).
                "no holder" before the first established launch. A row whose
                limit is unknown or not reported enters no fit
  window        proved when no other operation's work interval (an
                operation's invoke to its completion, open or unknown: to the
                end; a verify's or an await's start to its record) overlaps
                the window from the observation before's start to the end of
                the one after, and no background cleaning pass of the holder
                ran in it (typed evidence: either observation shows a pass
                running, maintenance inProgress or currentStartNs; the same
                holder's passes_ok rose between the two observations, by
                more than the one pass a cleaning row awaited; or its
                lastPass ended, atNs, inside the window's wall-clock span);
                otherwise "shared
                with: ..." naming the overlapping work ("cleaning pass", or
                the operations), every measure of the window (filer
                requests, peaks, cleaning, a LastCut) is not reported for
                the row, it is not this operation's alone, and the row is
                left out of the fits. Values from the operation's own answer
                (a cut's stats) are kept
  wall_ms       the complete's mono_ns minus the invoke's (a verify: its
                record's mono_ns minus its from_mono_ns; a cleaning: from the
                snapshot delete's invoke to the await's record, polled); a
                guest write whose ok answer records its timed parts: the
                write alone, write_ns (the dd's own run time on the node)
  wall_measure  what wall_ms measures: "operation" (as above), "write alone"
                (a write with its parts), or "composite (parts not
                recorded)" (a write without them: an older history, or a
                write that was not ok, keeping the composite under its old
                name). Rows that differ in it never share a fit or a
                before/after pair
  composite_ms, resolve_ms, status_before_ms, write_wait_ms, status_after_ms
                a guest write only: composite_ms its invoke to its complete
                (the composite, whatever the history); the parts its ok
                answer records, each measured by the runner around its part
                (resolve_ns the device lookup, status_before_ns the holder
                status read before the write, write_wait_ns the runner's wait
                for the dd from its launch to the poll that saw it end, the
                poll interval included, status_after_ns the status read
                after); "parts not recorded" when the answer has none.
                Clock domains: write_ns (wall_ms of a "write alone" row) is
                the node's wall clock (date +%s%N around the dd's session);
                the other parts and composite_ms are the runner's monotonic
                clock. A node clock step during a write is not detected, and
                wall_ms <= write_wait_ms is not guaranteed on a real node
  candidates, uploaded, pause_ms
                a cut: the ok answer's stats (candidateChunks,
                uploadedChunks, barrierPauseNs); any operation (a cut without
                them too): the holder's Chunk.Stats.LastCut in the
                observation after it, when its CutSeq rose from the
                observation before it in the same holder process; "no cut"
                when CutSeq did not move
  delete_to_end_ms, observed_start_to_end_ms, started_after_invoke
                a maintenance probe's row only (every other row: not reported),
                its observations, claiming no single pass and no cause:
                delete_to_end_ms its invoke_to_end_observed_ns, from the
                snapshot delete's invoke to the poll that saw a pass end (the
                probe's every_ms its resolution); observed_start_to_end_ms its
                observed_start_to_end_ns, from a start seen running to an end
                seen: it may span more than one attempt (the status records no
                pass start), never a pass's duration, not reported when no poll
                saw a start; started_after_invoke the record's temporal flag
                (whether the pass that ended began after the invoke: true on
                runner order, a poll that saw the holder idle before the end;
                not reported when unknown, the holder's clock never compared
                with the runner's), order and never cause: a periodic pass may
                start after the invoke too.
                planned_chunks, removed_chunks, removed_roots, removed_segments
                and pass_error_names_deadline: the pass that ended, as its
                record states it (its counts, and whether its error names a
                deadline: the product's pass bound or a per-call deadline
                inside the pass, never a claim that the pass bound was hit), to
                compare a run's passes; not in any fit. delete_to_end_ms,
                observed_start_to_end_ms and these are not reported unless
                started_after_invoke is true: with no runner evidence that the
                pass began after the invoke (a periodic pass that ended between
                the baseline observation and the delete is new at the first
                poll) they are not the delete's pass's.
                Not reported when the probe saw no pass end. The row carries no
                other measure, no window and enters no fit or comparison; the
                probe is no work interval of the other rows (a status read)
  head_bytes    the observation after: HEAD's FileSize in the filer listing
  heap_mib, rss_mib
                the observation after: the holder's /status Memory
                (HeapAllocBytes, RSSBytes), at that point in time
  holder_peak_mib, master_peak_mib
                the peak resident memory during the operation: VmHWM of the
                observation after, when the observation before reset it for
                the SAME owned identity (pid and start), or the process was
                launched after the observation before (its start later than
                that reading's now_ticks); an unknown or changed identity
                alone proves nothing
  cleaning      the observation after: Maintenance.lastPass planned (chunks,
                roots, segments), when the SAME holder process counted a new
                completed pass (passes_ok rose); "no pass" when it did not
  filer_store, filer_store_total, filer_http_total
                filer requests: the filer's own counters
                (SeaweedFS_filerStore_request_total by type: find, insert,
                update, delete, list; SeaweedFS_filer_request_total), read
                last by the observation before and first by the one after;
                their difference is the operation's (plus a cleaning's
                polling observations). A series counts only when both
                readings report it, a total only when every series of its
                family is in both. These are the filer's counts, not the
                product's segment or manifest counts.
  segment_reads, segment_writes, manifest_reads, manifest_writes
                not reported by the product: always "not reported"

A value the history does not hold reads "not reported", never 0 (a 0 in the
table is a 0 the product reported).

V0 runs with the holder's scheduled cuts and scheduled snapshots off (the
attach's chunk_capture_interval 0 and chunk_snapshot_schedule off); its
maintenance loop stays on (its 1 h interval, and the snapshot probe that
re-runs a pass a delete kicked), so a background pass can land in any
window: the window check above finds it.

--project-size adds, for --project-pattern (default perchunk), one row per
cohort measured at two or more sizes and not at BYTES. A cohort is one
operation (op, after) at one N, V, build, holder memory limit, C
relationship to S and wall measure (a write's composite is never fitted with
its write alone); only
completed ok work with a timing enters it (a refusal, an unknown, an open
invocation or a verify that did not exit 0 stays a diagnostic row). Each
numeric measure is fitted as a power of S (least squares on log S, log
value), its exponent printed in the fit column (1 linear, 2 quadratic, 0
constant) with the successive ratios over increasing S (so curvature
shows) and WEAK when r2 is below 0.99, and evaluated at BYTES; the row's
basis says "projected" and the sizes it came from. A measure with a value
of 0 or less is not fitted. A projected row never replaces a measured one.
Beside each power fit the same points are fitted as a + b*S (least squares,
at three or more sizes; fewer: "not fitted (k points)"), because a power fit
of points sitting on a constant floor reads flat: a is the floor, b the
slope above it.

Each history's builds are its run header's product_sha, runner_sha and
build_tags ("not reported" when the header does not hold one): the JSON's
provenance, one entry per run, and the markdown's Builds table.

--before takes the JSON table an earlier invocation wrote, as it is (runs on
an earlier build), and prints it beside this invocation's rows (the after
runs): the JSON's comparison and the markdown's Before and after table. One
comparison row is every field that makes two rows the same work at the same
size (pattern, op, after, volume, N, V, holder memory limit, C relationship,
wall measure, S, measured or projected), all but the build. A before table
written before the wall_measure column measured each operation's wall, a
guest write's the composite. A limit the runner did not
set is one key, "not set by the runner": an attach that passed none
("default"), no holder yet, and a before table written before the
holder_memory_limit_mib column (its runs set none: the product default);
a limit that was set (2048, 0) never pairs with it. Per row and numeric measure:
each side's value (measured: the mean of its eligible rows, the ones the
fits take; "not eligible (why)" when none is; projected: the projected
value), the ratio after/before ("before is 0", "not comparable" when either
is not a number), and each side's power and affine fits of that cohort over
its own sizes ("not fitted (builds differ: ...)" when one side's points come
from more than one build). A row on one side only shows "not in before" or
"not in after" on the other, never dropped, never paired with another row.
Each side keeps its own builds: the before table's provenance (or, for a
table that records none, its rows' build_tags with the shas not reported)
and this invocation's. The rows, fits and their fields are this
invocation's alone, as without --before.
"""

import argparse
import json
import math
import re
import sys

NR = 'not reported'
NO_CUT = 'no cut'
NO_PASS = 'no pass'
MEASURES = {
    'zero': 'workload pattern zero (the run writes no data before its first cut: chunks absent), not an observed state: exercises the loops over chunk indices (scans, per-chunk slice, presence file, maps sized by S); not a stand-in for perchunk',
    'perchunk': 'workload pattern perchunk (one block written in every chunk by the fill), not an observed state: present chunks, so manifests, commit checks and HEAD chunk map grow with S, plus the index loops',
}
COLUMNS = ('run', 'S', 'C', 'N', 'V', 'pattern', 'measures', 'build_tags', 'holder_memory_limit_mib', 'op', 'after', 'volume', 'outcome', 'window', 'wall_ms',
           'wall_measure', 'composite_ms', 'resolve_ms', 'status_before_ms', 'write_wait_ms', 'status_after_ms',
           'candidates', 'uploaded', 'pause_ms', 'cut_source', 'head_bytes', 'heap_mib', 'rss_mib',
           'holder_peak_mib', 'master_peak_mib', 'cleaning', 'filer_store', 'filer_store_total', 'filer_http_total',
           'segment_reads', 'segment_writes', 'manifest_reads', 'manifest_writes', 'delete_to_end_ms', 'observed_start_to_end_ms', 'started_after_invoke', 'planned_chunks', 'removed_chunks', 'removed_roots',
           'removed_segments', 'pass_error_names_deadline', 'basis', 'fit')
NUMERIC = ('wall_ms', 'composite_ms', 'resolve_ms', 'status_before_ms', 'write_wait_ms', 'status_after_ms', 'candidates', 'uploaded', 'pause_ms', 'head_bytes', 'heap_mib', 'rss_mib',
           'holder_peak_mib', 'master_peak_mib', 'filer_store_total', 'filer_http_total')
NEVER_REPORTED = ('segment_reads', 'segment_writes', 'manifest_reads', 'manifest_writes')
STORE = 'SeaweedFS_filerStore_request_total'
HTTP = 'SeaweedFS_filer_request_total'
CHUNK = 4 << 20
WEAK_R2 = 0.99
MIN_AFFINE = 3
NOT_IN_BEFORE = 'not in before'
NOT_IN_AFTER = 'not in after'
PROVED = 'proved'
DEFAULT_LIMIT = 'default'
NO_HOLDER = 'no holder'
UNKNOWN_LIMIT = 'unknown'
# What a row's wall_ms measures. A guest write's operation wall is a
# composite (the device lookup, a status read, the write, a status read);
# with its parts recorded its wall_ms is the write alone.
WALL_OPERATION = 'operation'
WALL_WRITE_ALONE = 'write alone'
WALL_COMPOSITE = 'composite (parts not recorded)'
PARTS_NOT_RECORDED = 'parts not recorded'
# A write's timed parts: (result field, table column).
WRITE_PARTS = (('resolve_ns', 'resolve_ms'), ('status_before_ns', 'status_before_ms'),
               ('write_wait_ns', 'write_wait_ms'), ('status_after_ns', 'status_after_ms'))
PART_COLUMNS = ('composite_ms',) + tuple(c for _, c in WRITE_PARTS)
# The comparison's key for a limit the runner did not set: an attach that
# passed none ("default"), no holder yet, or a before table written before
# the column existed (the runner set no limit then).
NOT_SET = 'not set by the runner'
# A maintenance probe's pass, as its record states it: compared across the passes of a run, never fitted.
PASS_COUNTS = ('planned_chunks', 'removed_chunks', 'removed_roots', 'removed_segments', 'pass_error_names_deadline')


def _int(v):
    """v as an int when it is one (a JSON integer, never a bool), else None."""
    if isinstance(v, bool) or not isinstance(v, int):
        return None
    return v


def _num(v):
    return v if isinstance(v, (int, float)) and not isinstance(v, bool) else None


def load(path):
    recs = []
    with open(path, encoding='utf-8') as f:
        for line in f:
            line = line.strip()
            if line:
                recs.append(json.loads(line))
    return recs


def _res(obs):
    return (obs or {}).get('result') or {}


def _volume_of(inv):
    if inv.get('volume'):
        return inv['volume']
    v = (inv.get('args') or {}).get('volume')
    return v if isinstance(v, str) and v else ''


def _cut_seq(obs):
    st = _res(obs).get('chunk_stats')
    return _int(st.get('CutSeq')) if isinstance(st, dict) else None


def _process(obs):
    h = _res(obs).get('holder')
    p = h.get('process_id') if isinstance(h, dict) else None
    return p if isinstance(p, str) and p else None


def _pass_value(res, c):
    """A maintenance probe's pass column from its record: pass_error_names_deadline a boolean, a count an integer; else None."""
    v = res.get(c)
    if c == 'pass_error_names_deadline':
        return v if isinstance(v, bool) else None
    return _int(v)


def _ms(ns):
    n = _num(ns)
    return None if n is None else round(n / 1e6, 3)


def _mib(b):
    n = _int(b)
    return None if n is None else round(n / 1048576.0, 1)


def _write_columns(verb, comp, wall):
    """(wall_ms, wall_measure, {part column: value}) of an operation whose
    operation wall is wall. A guest write whose ok answer records its parts:
    wall_ms the write alone (write_ns; its write_ns_unread when the node did
    not report it), each part beside it and the composite in composite_ms;
    a write without them keeps the composite as wall_ms, its parts "parts
    not recorded". Any other operation: its wall, no parts."""
    if verb != 'write':
        return wall, WALL_OPERATION, {}
    res = (comp or {}).get('result') or {}
    names = [f for f, _ in WRITE_PARTS] + ['write_ns', 'write_ns_unread']
    if not isinstance(res, dict) or not any(k in res for k in names):
        cols = {c: PARTS_NOT_RECORDED for _, c in WRITE_PARTS}
        cols['composite_ms'] = wall
        return wall, WALL_COMPOSITE, cols
    cols = {c: _ms(res.get(f)) if _int(res.get(f)) is not None else None for f, c in WRITE_PARTS}
    cols['composite_ms'] = wall
    if _int(res.get('write_ns')) is not None:
        alone = _ms(res['write_ns'])
    else:
        why = res.get('write_ns_unread')
        alone = 'write_ns not recorded: %s' % (why if isinstance(why, str) and why else 'no reason given')
    return alone, WALL_WRITE_ALONE, cols


def _cut_columns(verb, comp, before, after):
    """(candidates, uploaded, pause_ms, source)."""
    stats = ((comp or {}).get('result') or {}).get('stats') if verb == 'cut' else None
    if isinstance(stats, dict):
        return (_int(stats.get('candidateChunks')), _int(stats.get('uploadedChunks')),
                _ms(stats.get('barrierPauseNs')), 'answer')
    sb, sa = _cut_seq(before), _cut_seq(after)
    if sb is None or sa is None or _process(before) is None or _process(before) != _process(after):
        return None, None, None, NR
    if sa == sb:
        return NO_CUT, NO_CUT, NO_CUT, 'CutSeq unchanged'
    last = _res(after)['chunk_stats'].get('LastCut')
    if sa < sb or not isinstance(last, dict):
        return None, None, None, NR
    return (_int(last.get('CandidateChunks')), _int(last.get('UploadedChunks')),
            _ms(last.get('BarrierPauseNs')), 'LastCut')


def _cleaning(before, after):
    """A pass in the window, proved: the SAME holder process before and
    after, and its completed passes counted up; "no pass" when they did not
    move; None otherwise (no before reading, another holder, a count that
    went back, or a last pass without its fields)."""
    ha, hb = _res(after).get('holder'), _res(before).get('holder')
    if not isinstance(ha, dict) or not isinstance(hb, dict):
        return None
    pa, pb = ha.get('process_id'), hb.get('process_id')
    na, nb = _int(ha.get('passes_ok')), _int(hb.get('passes_ok'))
    if not isinstance(pa, str) or not pa or pa != pb or na is None or nb is None or na < nb:
        return None
    if na == nb:
        return NO_PASS
    last = ha.get('last_pass')
    if not isinstance(last, dict):
        return None
    parts = [_int(last.get(k)) for k in ('planned', 'plannedChunks', 'plannedRoots', 'plannedSegments')]
    if any(p is None for p in parts):
        return None
    return {'planned': parts[0], 'chunks': parts[1], 'roots': parts[2], 'segments': parts[3]}


def _wall_span(before, after):
    """The window's wall-clock span: the observation before's reading start
    to the observation after's end; (None, None) when not recorded."""
    ws, as_ = _int((before or {}).get('from_wall_ns')), _int((after or {}).get('from_wall_ns'))
    af, am = _int((after or {}).get('from_mono_ns')), _int((after or {}).get('mono_ns'))
    if ws is None or as_ is None or af is None or am is None:
        return None, None
    return ws, as_ + (am - af)


def _running(obs, end):
    """Whether an observation shows a holder pass running: inProgress true,
    or a currentStartNs set (not 0) before the window's end."""
    h = _res(obs).get('holder')
    run = h.get('running') if isinstance(h, dict) else None
    if not isinstance(run, dict):
        return False
    if run.get('inProgress') is True:
        return True
    cs = _int(run.get('currentStartNs'))
    return cs is not None and cs != 0 and (end is None or cs < end)


def _background_pass(before, after, own=0):
    """Whether a holder cleaning pass besides the row's own ran in the
    window, by typed evidence: either observation shows a pass running (one
    still running at the observation after, or spanning the whole window,
    moves neither passes_ok nor lastPass); the same holder process's
    completed passes (passes_ok) rose by more than own (a cleaning row's one
    awaited pass); or, for a row with no pass of its own, the observation
    after's lastPass ended (atNs, wall clock) inside the window's wall-clock
    span and is not the pass the observation before already showed."""
    ws, we = _wall_span(before, after)
    if _running(before, we) or _running(after, we):
        return True
    ha, hb = _res(after).get('holder'), _res(before).get('holder')
    if not isinstance(ha, dict):
        return False
    pa = ha.get('process_id')
    if isinstance(hb, dict) and isinstance(pa, str) and pa and pa == hb.get('process_id'):
        na, nb = _int(ha.get('passes_ok')), _int(hb.get('passes_ok'))
        if na is not None and nb is not None and na - nb > own:
            return True
    if own:
        return False
    last = ha.get('last_pass')
    at = _int(last.get('atNs')) if isinstance(last, dict) else None
    if at is None or ws is None:
        return False
    lb = hb.get('last_pass') if isinstance(hb, dict) else None
    if isinstance(lb, dict) and _int(lb.get('atNs')) == at:
        return False
    return ws < at <= we


def _peak(before, after, key):
    """The peak resident memory (MiB) during the window, or None. Proved
    only by the SAME owned identity (pid and start) reset by the observation
    before, or by a process launched after that observation's reading (its
    start, in clock ticks since boot, later than the reading's now_ticks).
    An unknown or changed identity alone proves nothing."""
    pa, pb = _res(after).get(key), _res(before).get(key)
    if not isinstance(pa, dict) or not isinstance(pb, dict) or _int(pa.get('VmHWMBytes')) is None or _int(pa.get('pid')) is None:
        return None
    if _int(pb.get('pid')) is not None and (pa.get('pid'), pa.get('start')) == (pb.get('pid'), pb.get('start')):
        return _mib(pa['VmHWMBytes']) if pb.get('reset') is True else None
    try:
        launched = int(pa.get('start'))
    except (TypeError, ValueError):
        return None
    since = _int(pb.get('now_ticks'))
    if since is None or launched <= since:
        return None
    return _mib(pa['VmHWMBytes'])


def _family(fb, fa, name):
    """(total, by type, incomparable types) of one counter family over the
    window: a series counts only when both readings report it; the total
    only when every series of the family that either reports is in both.
    (None, ...) when neither reports the family, or a series went back."""
    keys = sorted(k for k in set(fb) | set(fa) if k.split('{', 1)[0] == name)
    if not keys:
        return None, None, None
    total, by, incomparable, ok = 0, {}, [], True
    for k in keys:
        t = re.search(r'type="([^"]*)"', k)
        t = t.group(1) if t else '?'
        a, b = _num(fa.get(k)), _num(fb.get(k))
        if a is None or b is None:
            incomparable.append(t)
            ok = False
            continue
        if a < b:
            return None, None, None   # the filer restarted: its counters began again
        by[t] = by.get(t, 0) + (a - b)
        total += a - b
    return (total if ok else None), by, sorted(set(incomparable))


def _filer(before, after):
    """(store by type, store total, http total) of the window; each None
    when not reported by both readings."""
    fb, fa = _res(before).get('filer_counters_end'), _res(after).get('filer_counters_start')
    if not isinstance(fb, dict) or not isinstance(fa, dict):
        return None, None, None
    store, by, inc = _family(fb, fa, STORE)
    http, _, _ = _family(fb, fa, HTTP)
    if by is not None and inc:
        by = dict(by, **{'not comparable (one reading only)': ', '.join(inc)})
    return (dict(sorted(by.items())) if by is not None else None), store, http


def _n(obs):
    s = _res(obs).get('snapshots')
    return len(s) if isinstance(s, list) else None


def _c(obs):
    st = _res(obs).get('chunk_stats')
    return _int(st.get('DirtyChunks')) if isinstance(st, dict) else None


INF = float('inf')


def intervals(recs):
    """(seq, label, start, end) of every operation and timed observation of
    the history, in its runner clock (mono_ns): an operation from its invoke
    to its completion, its end open (infinite) when it never completed or
    completed unknown (the work may go on); a verify from its from_mono_ns to
    its record; an await from the start of its first try (the observations
    of its volume right before it) to its record."""
    comps = {r['of']: r for r in recs if r.get('kind') == 'complete'}
    out = []
    for i, r in enumerate(recs):
        if r.get('kind') == 'invoke':
            c = comps.get(r['seq'])
            end = INF if c is None or c.get('outcome') == 'unknown' else c.get('mono_ns', INF)
            out.append((r['seq'], r.get('verb') or '?', r.get('mono_ns', 0), end))
        elif r.get('kind') == 'observe' and r.get('verb') == 'verify':
            frm = _int(r.get('from_mono_ns'))
            out.append((r['seq'], 'verify', r.get('mono_ns', 0) if frm is None else frm, r.get('mono_ns', 0)))
        elif r.get('kind') == 'observe' and r.get('verb') == 'await':
            start, j = r.get('mono_ns', 0), i - 1
            while j >= 0 and recs[j].get('kind') == 'observe' and recs[j].get('verb') == 'observe' and recs[j].get('volume') == r.get('volume'):
                t = recs[j]
                start = _int(t.get('from_mono_ns')) or t.get('mono_ns', start)
                j -= 1
            out.append((r['seq'], 'await', start, r.get('mono_ns', 0)))
    return out


def _header(recs):
    """The run header's result, or None when the history has none."""
    return next((_res(r) for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'run_header'), None)


def provenance_of(recs, run):
    """The builds one history ran: the run header's product_sha, runner_sha
    and build_tags, each "not reported" when the header does not hold it
    as a non-empty string."""
    header = _header(recs)
    out = {'run': run}
    for k in ('product_sha', 'runner_sha', 'build_tags'):
        v = (header or {}).get(k)
        out[k] = v if isinstance(v, str) and v else NR
    out['from'] = 'run header' if header is not None else 'no run header'
    return out


def rows_of(recs, run):
    header = _header(recs) or {}
    pattern = header.get('scale_pattern') or None
    tags = header.get('build_tags')
    comps = {r['of']: r for r in recs if r.get('kind') == 'complete'}
    observes = [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'observe']
    spans = intervals(recs)
    sizes = {}
    for r in recs:
        if r.get('kind') != 'invoke':
            continue
        c = comps.get(r['seq'])
        if not c or c.get('outcome') != 'ok':
            continue
        a = r.get('args') or {}
        if r.get('verb') == 'create' and _int(a.get('size_bytes')) is not None:
            sizes[r['volume']] = a['size_bytes']
        elif r.get('verb') == 'restore' and a.get('source') in sizes:
            sizes[r['volume']] = sizes[a['source']]

    def limit_at(vol, seq):
        # The limit of the volume's holder as of seq, from established
        # launches only: an ok attach sets it, a refused one keeps it, an
        # unknown (or refused_effect) one, or one still open, makes it
        # unknown until a later ok attach.
        cur, open_ = NO_HOLDER, {}
        for r in recs:
            if r['seq'] > seq:
                break
            if r.get('kind') == 'invoke' and r.get('verb') == 'attach' and r.get('volume') == vol:
                a = r.get('args') or {}
                open_[r['seq']] = DEFAULT_LIMIT if 'holder_memory_limit_mib' not in a else _int(a['holder_memory_limit_mib'])
            elif r.get('kind') == 'complete' and r.get('of') in open_:
                limit = open_.pop(r['of'])
                if r.get('outcome') == 'ok':
                    cur = limit
                elif r.get('outcome') != 'refused':
                    cur = UNKNOWN_LIMIT
        return UNKNOWN_LIMIT if open_ else cur

    def volumes_at(seq):
        n = set()
        for r in recs:
            if r['seq'] >= seq:
                break
            if r.get('kind') != 'complete' or r.get('outcome') != 'ok':
                continue
            if r.get('verb') in ('create', 'restore'):
                n.add(r.get('volume'))
            elif r.get('verb') == 'delete':
                n.discard(r.get('volume'))
        return len(n)

    def before_of(vol, seq):
        b = [o for o in observes if o.get('volume') == vol and o['seq'] < seq]
        return b[-1] if b else None

    def after_of(vol, seq):
        a = [o for o in observes if (o.get('volume') == vol or not vol) and o['seq'] > seq]
        return a[0] if a else None

    def window(before, after, own, cleaning_own=False):
        # The window is the observation before's reading start to the
        # observation after's end; any other operation's work interval that
        # overlaps it (an open or unknown one never ends) combines it.
        if before is None or after is None:
            return 'no boundary observation'
        ws = _int(before.get('from_mono_ns'))
        ws = before.get('mono_ns', 0) if ws is None else ws
        we = after.get('mono_ns', 0)
        overlap = [v for q, v, a, b in spans if q not in own and a < we and b > ws]
        if _background_pass(before, after, own=1 if cleaning_own else 0):
            overlap.append('cleaning pass')
        return PROVED if not overlap else 'shared with: ' + ', '.join(overlap)

    out, count, last_verb = [], {}, {}
    for r in recs:
        start = r['seq']
        if r.get('kind') == 'invoke':
            comp = comps.get(r['seq'])
            vol = _volume_of(r)
            end = comp['seq'] if comp else r['seq']
            after = after_of(vol, end)
            if not vol and after:
                vol = after.get('volume') or ''
            before = before_of(vol, r['seq'])
            verb = r.get('verb') or '?'
            wall = None if not comp else _ms(comp.get('mono_ns', 0) - r.get('mono_ns', 0))
            outcome = comp.get('outcome') if comp else 'open'
            cand, upl, pause, src = _cut_columns(verb, comp, before, after)
            wall, measure, parts = _write_columns(verb, comp, wall)
            own = {r['seq']}
            lim_seq = end
        elif r.get('kind') == 'observe' and r.get('verb') == 'verify':
            vol, verb = r.get('volume') or '', 'verify'
            v = _res(r).get('verify')
            ex = _int(v.get('exit')) if isinstance(v, dict) else None
            outcome = NR if ex is None else 'exit %d' % ex
            depth = _res(r).get('verify_depth')
            if isinstance(depth, str) and depth:
                verb = 'verify(%s)' % depth
            frm = _int(r.get('from_mono_ns'))
            wall = None if frm is None else _ms(r.get('mono_ns', 0) - frm)
            measure, parts = WALL_OPERATION, {}
            before, after = before_of(vol, r['seq']), after_of(vol, r['seq'])
            cand, upl, pause, src = _cut_columns('verify', None, before, after)
            own = {r['seq']}
            lim_seq = r['seq']
        elif r.get('kind') == 'observe' and r.get('verb') == 'await_maintenance':
            # The runner's probe of one maintenance pass: its own row, its own measures, nothing else.
            vol, res = r.get('volume') or '', _res(r)
            key = (vol, 'maintenance')
            count[key] = count.get(key, 0) + 1
            seen = res.get('outcome') == 'ok'
            # the pass's values only with runner evidence that it began after the invoke (else not the delete's pass's)
            ordered = seen and res.get('started_after_invoke') is True
            out.append(finish({
                'run': run, 'S': sizes.get(vol), 'pattern': pattern, 'measures': MEASURES.get(pattern), 'build_tags': tags,
                'holder_memory_limit_mib': limit_at(vol, r['seq']), 'op': 'maintenance#%d' % count[key], 'after': last_verb.get(vol, '-'), 'volume': vol or '-',
                'outcome': res.get('outcome') or NR,
                'delete_to_end_ms': _ms(res.get('invoke_to_end_observed_ns')) if ordered else None,
                'observed_start_to_end_ms': _ms(res.get('observed_start_to_end_ns')) if ordered else None,
                'started_after_invoke': res.get('started_after_invoke') if seen and isinstance(res.get('started_after_invoke'), bool) else None,
                # the pass's own counts and whether it ended on its deadline: the passes compared (F12), never fitted
                **{c: _pass_value(res, c) if ordered else None for c in PASS_COUNTS},
                'basis': 'measured', 'fit': None,
            }))
            continue
        elif r.get('kind') == 'observe' and r.get('verb') == 'await' and _res(r).get('field') == 'holder.passes_ok':
            # A cleaning: the snapshot delete that kicked the pass, then its wait.
            vol, verb = r.get('volume') or '', 'clean'
            sd = [i for i in recs if i.get('kind') == 'invoke' and i.get('verb') == 'snapshot_delete' and i.get('volume') == vol and i['seq'] < r['seq']]
            if not sd:
                continue
            start = sd[-1]['seq']
            outcome = _res(r).get('outcome') or NR
            wall = _ms(r.get('mono_ns', 0) - sd[-1].get('mono_ns', 0))
            measure, parts = WALL_OPERATION, {}
            before = before_of(vol, start)
            tries = [o for o in observes if o.get('volume') == vol and start < o['seq'] < r['seq']]
            after = tries[-1] if tries else None
            cand, upl, pause, src = _cut_columns('clean', None, before, after)
            own = {start, r['seq']}
            lim_seq = r['seq']
        else:
            continue
        win = window(before, after, own, cleaning_own=(verb == 'clean'))
        key = (vol, verb.split('(')[0])
        count[key] = count.get(key, 0) + 1
        ra = _res(after)
        mem = ra.get('memory') if isinstance(ra.get('memory'), dict) else {}
        store_by, store, http = _filer(before, after)
        hpeak, mpeak, clean = _peak(before, after, 'holder_proc'), _peak(before, after, 'master_proc'), _cleaning(before, after)
        if win != PROVED:
            # Only a proved window is one operation's: what spans others is not its.
            store_by = store = http = hpeak = mpeak = clean = None
            if src != 'answer':
                cand = upl = pause = None
                src = NR
        row = {
            'run': run, 'S': sizes.get(vol), 'C': _c(before), 'N': _n(before), 'V': volumes_at(start),
            'pattern': pattern, 'measures': MEASURES.get(pattern), 'build_tags': tags, 'holder_memory_limit_mib': limit_at(vol, lim_seq),
            'op': '%s#%d' % (verb, count[key]), 'after': last_verb.get(vol, '-'), 'volume': vol or '-',
            'outcome': outcome, 'window': win, 'wall_ms': wall, 'wall_measure': measure, 'candidates': cand, 'uploaded': upl, 'pause_ms': pause,
            'cut_source': src, 'head_bytes': _int(ra.get('head_bytes')),
            'heap_mib': _mib(mem.get('HeapAllocBytes')), 'rss_mib': _mib(mem.get('RSSBytes')),
            'holder_peak_mib': hpeak, 'master_peak_mib': mpeak,
            'cleaning': clean, 'filer_store': store_by, 'filer_store_total': store, 'filer_http_total': http,
            'basis': 'measured', 'fit': None,
        }
        row.update(parts)
        out.append(finish(row))
        last_verb[vol] = verb
    return out


def finish(row):
    """Every absent value as NR: a missing source never reads 0."""
    return {k: (NR if row.get(k) is None else row[k]) for k in COLUMNS}


def power_fit(pts):
    """(exponent, coefficient, r2) of y = c * x^b by least squares on the
    logs; None when fewer than two distinct x or a value is not positive."""
    if len({x for x, _ in pts}) < 2 or any(x <= 0 or y <= 0 for x, y in pts):
        return None
    lx = [math.log(x) for x, _ in pts]
    ly = [math.log(y) for _, y in pts]
    n = float(len(pts))
    mx, my = sum(lx) / n, sum(ly) / n
    sxx = sum((x - mx) ** 2 for x in lx)
    sxy = sum((x - mx) * (y - my) for x, y in zip(lx, ly))
    syy = sum((y - my) ** 2 for y in ly)
    b = sxy / sxx
    a = my - b * mx
    r2 = 1.0 if syy == 0 else (sxy * sxy) / (sxx * syy)
    return b, math.exp(a), r2


def affine_fit(pts):
    """(a, b, r2) of y = a + b*S by least squares over every point; None
    when the points are at fewer than MIN_AFFINE distinct sizes. Beside the
    power fit because a power fit of points sitting on a constant floor
    reads flat: a is the floor, b the slope above it."""
    if len({x for x, _ in pts}) < MIN_AFFINE:
        return None
    n = float(len(pts))
    mx, my = sum(x for x, _ in pts) / n, sum(y for _, y in pts) / n
    sxx = sum((x - mx) ** 2 for x, _ in pts)
    sxy = sum((x - mx) * (y - my) for x, y in pts)
    syy = sum((y - my) ** 2 for _, y in pts)
    b = sxy / sxx
    r2 = 1.0 if syy == 0 else (sxy * sxy) / (sxx * syy)
    return my - b * mx, b, r2


def _sig(x):
    """x to nine significant digits (a slope per byte is far below 1e-4,
    so a fixed number of decimals would erase it)."""
    return float('%.9g' % x)


def _affine(pts):
    """The affine fit as recorded: {a, b, r2}, or "not fitted (k points)"."""
    f = affine_fit(pts)
    if f is None:
        return 'not fitted (%d points)' % len({x for x, _ in pts})
    return {'a': _sig(f[0]), 'b': _sig(f[1]), 'r2': round(f[2], 4)}


def fit_summary(pts, tags):
    """One side's fits of one measure of one cohort, over its (S, value)
    points: the power fit (exponent, r2, weak) and the affine one (a, b,
    r2), each "not fitted (...)" when it cannot be; points from more than
    one build are not one S slope."""
    k = len({x for x, _ in pts})
    if len(tags) > 1:
        why = 'not fitted (builds differ: %s)' % ', '.join(tags)
        return {'power': why, 'affine': why, 'sizes': sorted({x for x, _ in pts})}
    p = power_fit(pts)
    if p is not None:
        power = {'exponent': round(p[0], 4), 'r2': round(p[2], 4), 'weak': p[2] < WEAK_R2}
    elif k < 2:
        power = 'not fitted (%d points)' % k
    else:
        power = 'not fitted (a value of 0 or less)'
    return {'power': power, 'affine': _affine(pts), 'sizes': sorted({x for x, _ in pts})}


def ratios(pts):
    """Successive ratios over increasing S, of the per-size mean values:
    ["x<size ratio>: x<value ratio>", ...], so curvature shows."""
    by = {}
    for x, y in pts:
        by.setdefault(x, []).append(y)
    xs = sorted(by)
    ys = [sum(by[x]) / len(by[x]) for x in xs]
    return ['x%g: x%.2f' % (round(xs[i + 1] / float(xs[i]), 2), ys[i + 1] / ys[i]) for i in range(len(xs) - 1)]


def eligible(r):
    """A row a successful-work projection may use: measured, completed ok
    (a verify: exit 0), with a timing, in a proved window (a shared one,
    overlapped by other work or a background cleaning pass, is not this
    operation's alone); a cleaning only with its new pass proved (the same
    holder counted one); its holder's memory limit known (not unknown,
    not "not reported"). Any other row stays a diagnostic row."""
    if r['basis'] != 'measured' or r['outcome'] not in ('ok', 'exit 0') or _num(r['wall_ms']) is None or r['window'] != PROVED:
        return False
    if r['holder_memory_limit_mib'] in (UNKNOWN_LIMIT, NR):
        return False
    if str(r['op']).startswith('maintenance#'):
        return False  # the probe's row: its own measures, never a fit
    if str(r['op']).startswith('clean#'):
        return isinstance(r['cleaning'], dict)
    return True


def c_relation(r):
    """How a row's C relates to S: the workload's declared relationship,
    kept in the cohort rather than erased."""
    c, s = r['C'], r['S']
    if _int(c) is None:
        return 'C not reported'
    if _int(s) is not None and s >= 2 * CHUNK and c == s // CHUNK:
        return 'C = S/4MiB'
    return 'C = %d' % c


def project(rows, size, pattern):
    """Projected rows at size, and the fits they came from. A cohort is one
    operation (op, after) at one N, V, build, holder memory limit, C
    relationship and wall measure: rows that differ in any of them are not
    one S slope (a write's composite wall is never fitted with its write
    alone)."""
    groups = {}
    for r in rows:
        if not eligible(r) or r['pattern'] != pattern or _int(r['S']) is None:
            continue
        key = (r['op'], r['after'], r['N'], r['V'], r['build_tags'], r['holder_memory_limit_mib'], c_relation(r), r['wall_measure'])
        groups.setdefault(key, []).append(r)
    out, fits = [], []
    for key in sorted(groups, key=lambda k: tuple(str(x) for x in k)):
        op, after, n, v, tags, limit, crel, measure = key
        rs = sorted(groups[key], key=lambda r: (r['S'], r['run']))
        sizes = sorted({r['S'] for r in rs})
        if size in sizes or len(sizes) < 2:
            continue
        c = size // CHUNK if crel == 'C = S/4MiB' else (int(crel.split('= ')[1]) if crel.startswith('C = ') else None)
        row = {'run': 'projected', 'S': size, 'C': c, 'N': n, 'V': v, 'pattern': pattern,
               'measures': MEASURES.get(pattern), 'build_tags': tags, 'holder_memory_limit_mib': limit, 'op': op, 'after': after,
               'volume': rs[0]['volume'], 'outcome': 'projected', 'window': 'projected', 'cut_source': 'projected', 'wall_measure': measure}
        notes = []
        for col in NUMERIC:
            pts = [(r['S'], r[col]) for r in rs if _num(r[col]) is not None]
            f = power_fit(pts)
            if f is None:
                row[col] = None
                if pts:
                    notes.append('%s not fitted (%s)' % (col, 'a value of 0 or less' if any(y <= 0 for _, y in pts) else 'one size'))
                continue
            b, k, r2 = f
            row[col] = round(k * size ** b, 3)
            rat = ratios(pts)
            weak = r2 < WEAK_R2
            notes.append('%s ~ S^%.2f (r2 %.3f%s, %d sizes; %s)' % (col, b, r2, ', WEAK' if weak else '', len({x for x, _ in pts}), ', '.join(rat)))
            fits.append({'pattern': pattern, 'op': op, 'after': after, 'N': n, 'V': v, 'build_tags': tags, 'holder_memory_limit_mib': limit, 'C': crel,
                         'wall_measure': measure, 'measure': col, 'exponent': round(b, 4), 'r2': round(r2, 4), 'weak': weak, 'ratios': rat,
                         'sizes': sorted({x for x, _ in pts}), 'projected_at': size, 'projected': row[col], 'affine': _affine(pts)})
        row['basis'] = 'projected: power fit over sizes %s' % ', '.join(str(s) for s in sizes)
        row['fit'] = '; '.join(notes) or None
        out.append(finish(row))
    return out, fits


# One comparison row: what makes two rows the same work at the same size,
# all but the build (the one thing the two sides differ in by design).
KEY_FIELDS = ('pattern', 'op', 'after', 'volume', 'N', 'V', 'holder_memory_limit_mib', 'C', 'wall_measure', 'S', 'basis')


def _key(r):
    basis = 'projected' if str(r['basis']).startswith('projected') else 'measured'
    limit = r['holder_memory_limit_mib']
    if limit in (DEFAULT_LIMIT, NO_HOLDER, NOT_SET):
        limit = NOT_SET
    return tuple(str(x) if isinstance(x, (dict, list)) else x for x in (
        r['pattern'], r['op'], r['after'], r['volume'], r['N'], r['V'], limit, c_relation(r), r['wall_measure'], r['S'], basis))


def _before_row(r):
    """A before table's row with every column: one written before the
    holder memory limit column existed ran with no limit set by the runner
    (the product's default), so its limit is NOT_SET, not "not reported";
    one written before the wall_measure column measured each operation's
    wall, a guest write's the composite (its parts not recorded)."""
    n = finish(r)
    if 'holder_memory_limit_mib' not in r:
        n['holder_memory_limit_mib'] = NOT_SET
    if 'wall_measure' not in r:
        write = str(r.get('op', '')).startswith('write#')
        n['wall_measure'] = WALL_COMPOSITE if write else WALL_OPERATION
        if write:
            for _, c in WRITE_PARTS:
                n[c] = PARTS_NOT_RECORDED
            n['composite_ms'] = r.get('wall_ms', NR)
    return n


def _why(r):
    """Why a measured row is not eligible, in a few words."""
    if r['outcome'] not in ('ok', 'exit 0'):
        return 'outcome %s' % r['outcome']
    if _num(r['wall_ms']) is None:
        return 'no timing'
    if r['window'] != PROVED:
        return 'window %s' % r['window']
    if r['holder_memory_limit_mib'] in (UNKNOWN_LIMIT, NR):
        return 'holder memory limit %s' % r['holder_memory_limit_mib']
    return 'cleaning pass not proved'


def side_value(rows, col):
    """(value, n) of one side's rows of one comparison row, for measure col.
    Measured rows count only when eligible (the rows the fits take: ok work
    in a proved window); several (runs at the same size) give their mean, n
    of them. A projected row gives its projected value. No eligible row:
    "not eligible (why)"; values that are not all numbers: the value when
    they agree (a "no cut", a "not reported"), else "mixed: ..."."""
    use = [r for r in rows if r['basis'] != 'measured' or eligible(r)]
    if not use:
        return 'not eligible (%s)' % '; '.join(sorted({_why(r) for r in rows})), 0
    nums = [r[col] for r in use if _num(r[col]) is not None]
    if len(nums) == len(use):
        return round(sum(nums) / float(len(nums)), 3), len(nums)
    vals = sorted({_cell(r[col]) for r in use})
    if len(vals) == 1:
        return use[0][col], 0
    return 'mixed: ' + ', '.join(vals), 0


def ratio_of(before, after):
    """after / before when both are numbers and before is not 0."""
    if _num(before) is None or _num(after) is None:
        return 'not comparable'
    if before == 0:
        return 'before is 0'
    return round(after / float(before), 3)


def side_fits(rows):
    """{(cohort, measure): fit_summary} of one side: its eligible measured
    rows grouped by every comparison field but S (and basis)."""
    groups = {}
    for r in rows:
        if eligible(r) and _int(r['S']) is not None:
            groups.setdefault(_key(r)[:-2], []).append(r)
    out = {}
    for k, rs in groups.items():
        tags = sorted({_cell(r['build_tags']) for r in rs})
        for col in NUMERIC:
            out[(k, col)] = fit_summary([(r['S'], r[col]) for r in rs if _num(r[col]) is not None], tags)
    return out


def compare(before_rows, after_rows):
    """One entry per comparison row and measure: each side's value (or
    "not in before" / "not in after"), the ratio after/before, and each
    side's fits of the row's cohort. Rows on one side only are kept."""
    bs = [_before_row(r) for r in before_rows]
    bg, ag = {}, {}
    for r in bs:
        bg.setdefault(_key(r), []).append(r)
    for r in after_rows:
        ag.setdefault(_key(r), []).append(r)
    bf, af = side_fits(bs), side_fits(after_rows)
    out = []
    def order(k):
        # Sizes in numeric order within a cohort, measured before projected.
        s = k[-2]
        return tuple(str(x) for x in k[:-2]) + ((0, s, '') if _int(s) is not None else (1, 0, str(s)), k[-1])
    for k in sorted(set(bg) | set(ag), key=order):
        for col in NUMERIC:
            e = dict(zip(KEY_FIELDS, k))
            e['measure'] = col
            sides = []
            for rows, fits, missing in ((bg.get(k), bf, NOT_IN_BEFORE), (ag.get(k), af, NOT_IN_AFTER)):
                if not rows:
                    sides.append((missing, 0, missing))
                    continue
                v, n = side_value(rows, col)
                sides.append((v, n, fits.get((k[:-2], col)) or fit_summary([], [])))
            (bv, bn, bfit), (av, an, afit) = sides
            missing = [m for m, rows in ((NOT_IN_BEFORE, bg.get(k)), (NOT_IN_AFTER, ag.get(k))) if not rows]
            e.update({'before_value': bv, 'before_n': bn, 'after_value': av, 'after_n': an,
                      'ratio_after_before': missing[0] if missing else ratio_of(bv, av),
                      'before_fit': bfit, 'after_fit': afit})
            out.append(e)
    return out


def before_provenance(table):
    """The before table's builds: its own provenance when it records one,
    else its runs' build_tags from its rows, the shas not reported."""
    p = table.get('provenance')
    if isinstance(p, list) and p:
        return p
    runs = {}
    for r in table['rows']:
        if isinstance(r, dict) and r.get('run') not in (None, 'projected'):
            runs.setdefault(r['run'], r.get('build_tags') or NR)
    return [{'run': run, 'product_sha': NR, 'runner_sha': NR, 'build_tags': tags,
             'from': 'rows (the before table records no provenance)'} for run, tags in sorted(runs.items())]


def _fit_text(f, kind):
    if not isinstance(f, dict):
        return str(f)
    g = f[kind]
    if not isinstance(g, dict):
        return str(g)
    if kind == 'power':
        return 'S^%.2f (r2 %.3f%s)' % (g['exponent'], g['r2'], ', WEAK' if g['weak'] else '')
    return 'a %.4g, b %.4g (r2 %.3f)' % (g['a'], g['b'], g['r2'])


def _side_cell(v, n):
    return '%s (mean of %d)' % (v, n) if n > 1 else _cell(v)


def _cell(v):
    if isinstance(v, dict):
        return ', '.join('%s %s' % (k, v[k]) for k in v)
    return str(v)


def markdown(rows, fits, provenance=None, comparison=None, before_prov=()):
    lines = []
    for p in sorted({r['pattern'] for r in rows if isinstance(r['pattern'], str) and r['pattern'] in MEASURES}):
        lines.append('Pattern %s: %s.' % (p, MEASURES[p]))
    if lines:
        lines.append('')
    lines += ['| ' + ' | '.join(COLUMNS) + ' |', '|' + '---|' * len(COLUMNS)]
    for r in rows:
        lines.append('| ' + ' | '.join(_cell(r[c]).replace('|', '/') for c in COLUMNS) + ' |')
    if fits:
        lines += ['', 'Fits (projected values are labelled projected; r2 below %.2f is WEAK):' % WEAK_R2, '',
                  '| pattern | op | wall_measure | after | N | V | build_tags | holder_memory_limit_mib | C | measure | exponent | r2 | successive ratios | sizes | projected at | projected | a + b*S |',
                  '|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|']
        for f in fits:
            lines.append('| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %.2f | %.3f%s | %s | %s | %d | %s | %s |' % (
                f['pattern'], f['op'], f.get('wall_measure', WALL_OPERATION), f['after'], f['N'], f['V'], f['build_tags'], f['holder_memory_limit_mib'], f['C'], f['measure'], f['exponent'], f['r2'],
                ' WEAK' if f['weak'] else '', ', '.join(f['ratios']), ', '.join(map(str, f['sizes'])), f['projected_at'], f['projected'],
                _fit_text({'affine': f.get('affine', NR)}, 'affine')))
    if comparison is not None:
        lines += ['', 'Before and after: the --before table (runs on an earlier build) beside this table\'s runs, per row and size. '
                  'A measured value is the mean of the eligible rows (ok work in a proved window); a ratio is after/before; '
                  'each side\'s fits are over its own sizes (power: the exponent; affine: a + b*S, from %d sizes).' % MIN_AFFINE, '',
                  '| ' + ' | '.join(KEY_FIELDS) + ' | measure | value before | value after | after/before | before S^b | after S^b | before a + b*S | after a + b*S |',
                  '|' + '---|' * (len(KEY_FIELDS) + 9)]
        for e in comparison:
            cells = [_cell(e[k]) for k in KEY_FIELDS] + [e['measure'], _side_cell(e['before_value'], e['before_n']), _side_cell(e['after_value'], e['after_n']),
                                                         _cell(e['ratio_after_before']), _fit_text(e['before_fit'], 'power'), _fit_text(e['after_fit'], 'power'),
                                                         _fit_text(e['before_fit'], 'affine'), _fit_text(e['after_fit'], 'affine')]
            lines.append('| ' + ' | '.join(c.replace('|', '/') for c in cells) + ' |')
    if provenance is not None:
        sides = ([('before', p) for p in before_prov] + [('after', p) for p in provenance]) if comparison is not None else [('this table', p) for p in provenance]
        lines += ['', 'Builds (each run\'s header: product sha, runner sha, build tags):', '',
                  '| side | run | product_sha | runner_sha | build_tags | from |', '|---|---|---|---|---|---|']
        for side, p in sides:
            p = p if isinstance(p, dict) else {}
            lines.append('| ' + ' | '.join([side] + [_cell(p.get(k, NR)).replace('|', '/') for k in ('run', 'product_sha', 'runner_sha', 'build_tags', 'from')]) + ' |')
    return '\n'.join(lines) + '\n'


def main(argv):
    p = argparse.ArgumentParser(description='V0 baseline table from run histories')
    p.add_argument('histories', nargs='+')
    p.add_argument('--json')
    p.add_argument('--md')
    p.add_argument('--project-size', type=int)
    p.add_argument('--project-pattern', default='perchunk')
    p.add_argument('--before', help='the JSON table an earlier invocation wrote (runs on an earlier build), printed beside these runs')
    a = p.parse_args(argv)
    before = None
    if a.before:
        with open(a.before, encoding='utf-8') as f:
            before = json.load(f)
        if not isinstance(before, dict) or not isinstance(before.get('rows'), list) or not all(isinstance(r, dict) for r in before['rows']):
            sys.stderr.write('%s: not a v0-table JSON (no list of rows)\n' % a.before)
            return 2
    rows, prov = [], []
    for i, h in enumerate(a.histories):
        recs = load(h)
        rows += rows_of(recs, 'r%d' % (i + 1))
        prov.append(provenance_of(recs, 'r%d' % (i + 1)))
    fits = []
    if a.project_size:
        proj, fits = project(rows, a.project_size, a.project_pattern)
        rows += proj
    out = {'columns': list(COLUMNS), 'measures': MEASURES, 'rows': rows, 'fits': fits, 'provenance': prov}
    if before is not None:
        out['before_provenance'] = before_provenance(before)
        out['comparison'] = compare(before['rows'], rows)
    md = markdown(rows, fits, prov, out.get('comparison'), out.get('before_provenance', ()))
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump(out, f, indent=1)
    if a.md:
        with open(a.md, 'w', encoding='utf-8') as f:
            f.write(md)
    if not a.json and not a.md:
        sys.stdout.write(md)
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
