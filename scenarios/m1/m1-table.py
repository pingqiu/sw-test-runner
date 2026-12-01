#!/usr/bin/env python3
"""M1 filer metadata table, from the driver's history alone (cmd/m1-filer).

  m1-table.py HISTORY [--md OUT.md] [--json OUT.json] [--project-n 30000000]

Rows, per point (a ladder point nN, cold, postdelete-*) and concurrency:
p50, p99 and p99.9 of each operation, RECOMPUTED here from the raw cpl
records by nearest rank (the driver's integer rule: rank ceil(q*n/10000)).
The driver's own summary records are only cross-checked: one that disagrees
with its samples is flagged. The ladder's log-log exponent (least squares of
log value on log N, with r^2) needs at least 3 ladder points.

The prediction column is the plan's text (M1-FILER-PLAN r0 and r1, fixed
before any run), never edited here. A value is flagged OFF when it lies more
than 25% outside its predicted range or bound, and CEILING when a p99 passes
100 ms. A source the history lacks reads "not reported", never 0.
"""
import argparse
import json
import math
import re
import sys

NR = 'not reported'
MS = 1_000_000
CEILING_NS = 100 * MS
TOL = 0.25
QUANTILES = (('p50', 5000), ('p99', 9900), ('p999', 9990))

# (label, op, phase, variant, field)
MEASURES = [
    ('create (whole, with the needle)', 'LayoutStore.Create', 'fill', '', 'dur_ns'),
    ('create (metadata, CreateEntry)', 'LayoutStore.Create', 'fill', '', 'Filer.CreateEntry'),
    ('lookup', 'LayoutStore.Stat', 'measure', '', 'dur_ns'),
    ('HEAD read', 'LayoutStore.ReadHead', 'measure', '', 'dur_ns'),
    ('HEAD conditional update', 'LayoutStore.UpdateHead', 'measure', '', 'dur_ns'),
    ('HEAD update, stale gen (refused path)', 'LayoutStore.UpdateHead', 'measure', 'stale', 'dur_ns'),
    ('list, a 1000-entry page', 'LayoutStore.ListChunkCandidates', 'measure', 'page', 'dur_ns'),
    ('list, a full shard', 'LayoutStore.ListChunkCandidates', 'measure', 'full', 'dur_ns'),
]
LABEL = {m[0]: m for m in MEASURES}

# The ceiling (p99 > 100 ms) is per FILER CALL, for every row: a row's
# whole operation is reported, and its filer calls (each Filer.* sub-call,
# timed alone, of the row's outcome) are judged. Composite rows are those
# whose operation is more than one call; their total is never a filer call:
COMPOSITE = {
    'list, a full shard': 'one ListEntries per page',
    'create (whole, with the needle)': 'Blobs.Put (an assign and a volume-server POST, not one filer call) and CreateEntry',
}

# The plan names some values at an N ("at 30 M"; the cold point is "at 30 M"
# too): such a value is judged only when the top step is that N.
AT_30M = 30_000_000

# The plan's predictions, its text copied. where: 'top' (the largest ladder
# point: values are judged at the top step, ruling 239-a(4)), 'cold' (the
# cold point, judged only when its residency typed it cold, 239-a(3)).
# kind: 'range' (lo..hi), 'max' (< hi). c None: any concurrency.
R0 = 'r0 table'
R1A1 = 'r1 addition 1'
R1A2 = 'r1 addition 2 (cold, 2 GiB)'
VALUE_PREDICTIONS = [
    ('create (metadata, CreateEntry)', None, 'top', 'p50', 'range', 1 * MS, 3 * MS, R0, 'p50 1 to 3 ms; p99 < 20 ms (at 30 M)'),
    ('create (metadata, CreateEntry)', None, 'top', 'p99', 'max', None, 20 * MS, R0, 'p50 1 to 3 ms; p99 < 20 ms (at 30 M)'),
    ('create (whole, with the needle)', None, 'top', 'p50', 'range', 2 * MS, 6 * MS, R0, 'p50 2 to 6 ms (at 30 M)'),
    ('lookup', 1, 'top', 'p50', 'range', 200_000, 1 * MS, R0, 'p50 0.2 to 1 ms; p99 < 20 ms while the store fits in page cache (at 30 M)'),
    ('lookup', 1, 'top', 'p99', 'max', None, 20 * MS, R0, 'p50 0.2 to 1 ms; p99 < 20 ms while the store fits in page cache (at 30 M)'),
    ('HEAD conditional update', None, 'top', 'p50', 'range', 1 * MS, 3 * MS, R0, 'p50 1 to 3 ms; p99 < 20 ms; the refused path no slower (at 30 M)'),
    ('HEAD conditional update', None, 'top', 'p99', 'max', None, 20 * MS, R0, 'p50 1 to 3 ms; p99 < 20 ms; the refused path no slower (at 30 M)'),
    ('list, a 1000-entry page', None, 'top', 'p50', 'range', 10 * MS, 30 * MS, R0, 'p50 10 to 30 ms (at 30 M)'),
    ('lookup', 1, 'top', 'p50', 'range', 200_000, 1 * MS, R1A1, 'c = 1: lookup p50 0.2 to 1 ms, p99 < 5 ms'),
    ('lookup', 1, 'top', 'p99', 'max', None, 5 * MS, R1A1, 'c = 1: lookup p50 0.2 to 1 ms, p99 < 5 ms'),
    ('HEAD conditional update', 1, 'top', 'p50', 'range', 1 * MS, 3 * MS, R1A1, 'c = 1: HEAD update p50 1 to 3 ms, p99 < 10 ms'),
    ('HEAD conditional update', 1, 'top', 'p99', 'max', None, 10 * MS, R1A1, 'c = 1: HEAD update p50 1 to 3 ms, p99 < 10 ms'),
    ('lookup', 64, 'top', 'p50', 'range', 2 * MS, 10 * MS, R1A1, 'c = 64: lookup p50 2 to 10 ms, p99 < 50 ms (queueing on one filer, 8 cores)'),
    ('lookup', 64, 'top', 'p99', 'max', None, 50 * MS, R1A1, 'c = 64: lookup p50 2 to 10 ms, p99 < 50 ms (queueing on one filer, 8 cores)'),
    ('lookup', 1, 'cold', 'p50', 'range', 1 * MS, 3 * MS, R1A2, 'lookup p50 1 to 3 ms and p99 < 30 ms at c = 1'),
    ('lookup', 1, 'cold', 'p99', 'max', None, 30 * MS, R1A2, 'lookup p50 1 to 3 ms and p99 < 30 ms at c = 1'),
    ('list, a 1000-entry page', None, 'cold', 'p50', 'range', 30 * MS, 100 * MS, R1A2, 'a list page p50 30 to 100 ms'),
    ('HEAD conditional update', None, 'cold', 'p99', 'max', None, 30 * MS, R1A2, 'HEAD update p99 < 30 ms'),
]
TEXT_NOTES = [
    ('HEAD conditional update', 64, 'ladder', R1A1, 'HEAD updates at c = 64 are spread over the volumes\' HEADs, so CAS conflicts are expected: '
     'their refusal share is recorded as a result, and the refused path\'s latency is no higher than the ok path\'s'),
    ('HEAD update, stale gen (refused path)', None, 'ladder', R0, 'the refused path no slower'),
]
# Shapes: (label, c or None, stat, kind, lo, hi, source, text). 'flat' is read
# as the exponent bound the plan gives every flat row (< 0.1).
SHAPE_PREDICTIONS = [
    ('create (metadata, CreateEntry)', 'max', None, 0.1, R0, 'flat or O(log N): exponent < 0.1'),
    ('create (whole, with the needle)', 'max', None, 0.1, R0, 'flat: exponent < 0.1'),
    ('lookup', 'max', None, 0.1, R0, 'O(log N): exponent < 0.1'),
    ('HEAD conditional update', 'max', None, 0.1, R0, 'flat (one key) [read as exponent < 0.1]'),
    ('list, a 1000-entry page', 'max', None, 0.1, R0, 'flat (a shard is at most 10 k) [read as exponent < 0.1]'),
    ('filer store disk', 'range', 1.0, 1.0, R0, 'linear: exponent 1.0'),
    ('filer RSS', 'max', None, 0.3, R0, 'sublinear: exponent < 0.3'),
]
ENV_VALUE_PREDICTIONS = [
    ('filer store disk', 'store_bytes', 'range', 6e9, 15e9, R0, '6 to 15 GB (200 to 500 B per entry) (at 30 M)'),
    ('filer RSS', 'filer_rss_kb', 'max', None, 2 * 1024 * 1024, R0, '< 2 GiB (at 30 M)'),
]
DELETE_PREDICTION = (2500.0, 3000.0, 'r1 addition 3', 'a delete rate of 2.5 to 3 k/s (V0: 2.7 k/s), so about 21 to 25 min')
POSTDELETE_TEXT = ('r1 addition 3', 'Lookup and list in the REMAINING volumes are unchanged within 25%, both right away and at 10 min')
ENV_FIELDS = ['weed_version', 'filer_store', 'filer_toml_absent', 'filer_rss_kb', 'filer_hwm_kb', 'filer_cpu_ticks',
              'filer_memory_max', 'filer_memory_current', 'store_bytes', 'store_files', 'volume_needles', 'volume_rss_kb']
LADDER = re.compile(r'^n(\d+)$')


def load(path):
    out = []
    with open(path, encoding='utf-8') as f:
        for i, line in enumerate(f, 1):
            line = line.strip()
            if not line:
                continue
            try:
                out.append(json.loads(line))
            except ValueError as e:
                raise SystemExit('%s:%d: not JSON: %s' % (path, i, e))
    return out


def nearest_rank(sorted_vals, q):
    """The value at rank ceil(q*n/10000), 1-based; None for no samples."""
    n = len(sorted_vals)
    if n == 0:
        return None
    return sorted_vals[max(1, (n * q + 9999) // 10000) - 1]


def fit_loglog(points):
    """Least squares of log(y) on log(x): (exponent, r^2)."""
    xs = [math.log(x) for x, _ in points]
    ys = [math.log(y) for _, y in points]
    n = len(xs)
    mx, my = sum(xs) / n, sum(ys) / n
    sxx = sum((x - mx) ** 2 for x in xs)
    sxy = sum((x - mx) * (y - my) for x, y in zip(xs, ys))
    syy = sum((y - my) ** 2 for y in ys)
    b = sxy / sxx
    r2 = 1.0 if syy == 0 else (sxy * sxy) / (sxx * syy)
    return b, r2


def ms(ns):
    return NR if ns is None else '%.3f' % (ns / MS)


def outside(v, kind, lo, hi):
    """True when v is more than 25% outside the predicted range or bound."""
    if kind == 'range':
        return v < lo * (1 - TOL) or v > hi * (1 + TOL)
    return v > hi * (1 + TOL)


def ladder_n(point):
    m = LADDER.match(point or '')
    return int(m.group(1)) if m else None


OUTCOMES = ('ok', 'refused', 'unknown')


def samples(cpls, field, outcome):
    """One distribution per outcome: an operation's durations by its own
    outcome; a sub-call field, each call by the call's own outcome."""
    if field == 'dur_ns':
        return [c['dur_ns'] for c in cpls if c.get('outcome') == outcome]
    return [x.get('ns', 0) for c in cpls for x in (c.get('sub') or []) if x.get('m') == field and x.get('o') == outcome]


def outcomes_of(cpls, field):
    if field == 'dur_ns':
        return {c.get('outcome') for c in cpls}
    return {x.get('o') for c in cpls for x in (c.get('sub') or []) if x.get('m') == field}


KEY_FIELDS = ('op', 'phase', 'point', 'n', 'c', 'variant')
JUDGED_PHASES = ('fill', 'measure', 'delete')


def examine(inv, rs):
    """One invocation's evidence: its phase and point (from its run record)
    and every reason it is not complete and coherent."""
    v = {'inv': inv, 'recs': rs, 'problems': [], 'phase': None, 'point': None}
    prob = v['problems']
    runs = [r for r in rs if r.get('k') == 'run']
    ends = [r for r in rs if r.get('k') == 'end']
    if len(runs) != 1:
        prob.append('%d run records' % len(runs))
    else:
        v['phase'], v['point'] = runs[0].get('phase'), runs[0].get('point')
    if not ends:
        prob.append('no end record (truncated)')
    elif len(ends) > 1:
        prob.append('%d end records' % len(ends))
    elif not ends[0].get('ok'):
        prob.append('ended with an error: %s' % ends[0].get('err', ''))
    invs, cpls = {}, {}
    for r in rs:
        k = r.get('k')
        if k in ('inv', 'cpl'):
            m = invs if k == 'inv' else cpls
            if r.get('id') in m:
                prob.append('duplicate %s id %s' % (k, r.get('id')))
            m[r.get('id')] = r
    lone = sorted(set(invs) ^ set(cpls), key=str)
    if lone:
        prob.append('%d unmatched inv/cpl ids (first %s)' % (len(lone), lone[0]))
    for i in set(invs) & set(cpls):
        if any(invs[i].get(f, '') != cpls[i].get(f, '') for f in KEY_FIELDS):
            prob.append('inv and cpl %s disagree on their operation' % i)
            break
    # summaries reconcile with the completions they cover
    for sm in rs:
        if sm.get('k') != 'sum' or sm.get('source') != 'cpl' or sm.get('field') != 'dur_ns':
            continue
        n = sum(1 for c in cpls.values() if all(c.get(f, '') == sm.get(f, '') for f in KEY_FIELDS)
                and ('outcome' not in sm or c.get('outcome') == sm.get('outcome')))
        if n != sm.get('count'):
            prob.append('summary count %s, %d completions (%s c=%s)' % (sm.get('count'), n, sm.get('op'), sm.get('c')))
    if v['phase'] == 'fill':
        steps = [r for r in rs if r.get('k') == 'step']
        hists = [r for r in rs if r.get('k') == 'hist' and r.get('field') == 'dur_ns']
        rates = [r for r in rs if r.get('k') == 'rate']
        if len(steps) != 1 or len(hists) != 1:
            prob.append('%d step and %d histogram records' % (len(steps), len(hists)))
        else:
            st, hi = steps[0], hists[0]
            outs = hi.get('outcomes') or {}
            if hi.get('count') != st.get('attempted') or any(outs.get(o, 0) != st.get(o, 0) for o in ('ok', 'refused', 'unknown')):
                prob.append('step (%s attempted, %s/%s/%s) and histogram (%s, %s) disagree' % (
                    st.get('attempted'), st.get('ok'), st.get('refused'), st.get('unknown'), hi.get('count'), outs))
            if not rates or rates[-1].get('done') != st.get('attempted'):
                prob.append('final rate %s, step %s attempted' % (rates[-1].get('done') if rates else None, st.get('attempted')))
            if not st.get('established'):
                prob.append('target not established (%s of %s present)' % (st.get('present_after'), st.get('target')))
    if v['phase'] == 'measure':
        adm = [r for r in rs if r.get('k') == 'admission']
        if not adm or not adm[-1].get('admitted'):
            prob.append('not admitted (no established fill of its N)')
    return v


def select_invocations(recs):
    """The records of the one complete invocation of each judged (phase,
    point), and why the others' points are not judged. Attempts are never
    pooled: a point with two complete attempts is not judged."""
    by = {}
    for r in recs:
        if r.get('inv') is not None:
            by.setdefault(r['inv'], []).append(r)
    invs = [examine(i, rs) for i, rs in by.items()]
    groups = {}
    for v in invs:
        groups.setdefault((v['phase'], v['point']), []).append(v)
    selected, status, chosen = [], {}, {}
    for (phase, point), vs in groups.items():
        good = [v for v in vs if not v['problems']]
        if phase not in JUDGED_PHASES:
            for v in good:
                selected += v['recs']
            continue
        if len(good) == 1:
            selected += good[0]['recs']
            status[(phase, point)] = None
            chosen[(phase, point)] = good[0]
        elif good:
            status[(phase, point)] = 'not judged: %d complete attempts at this point (not pooled)' % len(good)
        else:
            status[(phase, point)] = 'not judged: no complete invocation (%s)' % ' | '.join('; '.join(v['problems']) for v in vs)
    return selected, status, invs, chosen


COLD_MAX = 0.05


def cold_evidence(v):
    """The cold type of one measure invocation v, from its own residency
    record alone: read before its first operation, a non-empty store, the
    resident bytes within it, the fraction their ratio, at most COLD_MAX.
    Anything missing, stale or contradictory is cold_unmeasured (why)."""
    if v is None:
        return 'cold_unmeasured (no complete measure invocation)'
    res = [r for r in v['recs'] if r.get('k') == 'residency' and r.get('when') == 'before-measure']
    if len(res) != 1:
        return 'cold_unmeasured (%d residency records in its invocation)' % len(res)
    r = res[0]
    first = min((x.get('t_ns', 0) for x in v['recs'] if x.get('k') == 'inv'), default=None)
    b, res_b, fr = r.get('bytes'), r.get('resident_bytes'), r.get('fraction')
    if first is None or r.get('t_ns') is None or r['t_ns'] >= first:
        return 'cold_unmeasured (stale: the residency was not read before the measure)'
    if not isinstance(b, int) or b <= 0 or not isinstance(res_b, int) or not 0 <= res_b <= b:
        return 'cold_unmeasured (bytes %s, resident %s)' % (b, res_b)
    if fr is None or abs(fr - res_b / b) > 1e-9:
        return 'cold_unmeasured (contradictory: fraction %s, resident %s of %s)' % (fr, res_b, b)
    typed = 'cold' if fr <= COLD_MAX else 'cold_not_cold'
    if r.get('typed') != typed:
        return 'cold_unmeasured (contradictory: typed %s, fraction %.4f)' % (r.get('typed'), fr)
    return typed


def build(recs, project_n=30_000_000, ladder=None):
    """ladder: the intended ladder's N values (the scenario's); every ladder
    point any invocation names is intended as well."""
    flags = []
    intended = {ladder_n(r.get('point')) for r in recs if r.get('k') == 'run' and r.get('phase') in ('fill', 'measure')} | set(ladder or [])
    intended = sorted(n for n in intended if n is not None)
    recs, status, invs, chosen = select_invocations(recs)
    cpl = {}       # (point, op, variant, c, phase) -> [cpl]
    nval = {}      # point -> n
    fill_points, measure_points = set(), set()
    concs = {'fill': set(), 'measure': set()}
    for r in recs:
        k = r.get('k')
        if k == 'cpl':
            if r.get('phase') not in ('fill', 'measure'):
                continue
            key = (r.get('point'), r.get('op'), r.get('variant', ''), r.get('c'), r.get('phase'))
            cpl.setdefault(key, []).append(r)
            nval.setdefault(r.get('point'), r.get('n'))
            (fill_points if r['phase'] == 'fill' else measure_points).add(r.get('point'))
            concs[r['phase']].add(r.get('c'))
            if r.get('violation'):
                flags.append('VIOLATION: %s %s at %s c=%s was %s, expected %s' % (r.get('op'), r.get('variant', ''), r.get('point'), r.get('c'), r.get('outcome'), r.get('expect')))
        elif k == 'step':
            fill_points.add(r.get('point'))
            nval.setdefault(r.get('point'), r.get('target'))
        elif k == 'env' and r.get('phase') == 'measure':
            measure_points.add(r.get('point'))
    # the cold point's type: its own measure invocation's residency evidence
    cold_type = {'cold': cold_evidence(chosen.get(('measure', 'cold')))}
    for (phase, point), why in status.items():
        if why and phase in ('fill', 'measure'):
            (fill_points if phase == 'fill' else measure_points).add(point)
    expect_c = {
        'fill': sorted(concs['fill']) or [64],
        'measure': sorted(concs['measure'] | {1, 64}),
    }
    ladder = sorted((p for p in measure_points | fill_points if ladder_n(p) is not None), key=ladder_n)
    top = ladder[-1] if ladder else None
    points = sorted(fill_points | measure_points, key=lambda p: (ladder_n(p) is None, ladder_n(p) or 0, p))

    rows = []
    for p in points:
        for label, op, phase, variant, field in MEASURES:
            if p not in (fill_points if phase == 'fill' else measure_points):
                continue
            if variant in ('page', 'full'):
                cs = sorted({c for (pp, o, v, c, ph) in cpl if o == op and v == variant} | {1})
            elif variant == 'stale':
                cs = [1]
            else:
                cs = expect_c[phase]
            for c in cs:
                group = cpl.get((p, op, variant, c, phase), [])
                # the expected outcome's row always (a stale update's is
                # refused); every other outcome's row when it has samples
                want = 'refused' if variant == 'stale' else 'ok'
                for o in OUTCOMES:
                    if o != want and o not in outcomes_of(group, field):
                        continue
                    r = make_row(p, nval.get(p, ladder_n(p)), label, op, phase, variant, field, c, group, o)
                    if status.get((phase, p)):
                        r['unjudged'] = status[(phase, p)]
                    if p == 'cold':
                        r['cold'] = cold_type.get(p, NR)
                    rows.append(r)
    # Summaries are cross-checked against the samples.
    byrow = {(r['point'], r['op'], r['variant'], r['c'], r['phase'], r['field'], r['outcome']): r for r in rows}
    for s in recs:
        if s.get('k') != 'sum' or s.get('source') != 'cpl':
            continue
        r = byrow.get((s.get('point'), s.get('op'), s.get('variant', ''), s.get('c'), s.get('phase'), s.get('field'), s.get('outcome', 'ok')))
        if r is None:
            continue
        for name, _ in QUANTILES:
            if s.get(name + '_ns') != r[name + '_ns']:
                flags.append('summary disagrees with its samples: %s %s c=%s %s: summary %s, samples %s' % (
                    r['point'], r['measure'], r['c'], name, s.get(name + '_ns'), r[name + '_ns']))
        if s.get('count') != (r['count'] if r['count'] != NR else 0):
            flags.append('summary disagrees with its samples: %s %s c=%s count %s vs %s' % (r['point'], r['measure'], r['c'], s.get('count'), r['count']))
    judge_rows(rows, top, flags)
    ceilings = ceiling_rows(rows, flags, intended)
    env = env_rows(recs, points)
    fits = ladder_fits(rows, env, intended, flags)
    judge_env(env, top, flags)
    rates = rate_rows(recs, project_n, flags)
    residency = [r for r in recs if r.get('k') == 'residency']
    report = [{'inv': v['inv'], 'phase': v['phase'], 'point': v['point'], 'problems': v['problems']} for v in invs]
    for (phase, point), why in sorted(status.items(), key=str):
        if why:
            flags.append('%s %s: %s' % (phase, point, why))
    return {'rows': rows, 'fits': fits, 'ceilings': ceilings, 'env': env, 'rates': rates, 'residency': residency,
            'invocations': report, 'flags': flags, 'top': top, 'ladder': ladder, 'intended': intended}


def make_row(point, n, label, op, phase, variant, field, c, cpls, outcome):
    vals = samples(cpls, field, outcome)
    r = {'point': point, 'n': n if n is not None else NR, 'measure': label, 'op': op, 'phase': phase, 'variant': variant,
         'field': field, 'c': c, 'outcome': outcome, 'prediction': [], 'judged': [], 'composite': label in COMPOSITE}
    outs = [x.get('outcome') for x in cpls]
    # the whole group's outcome counts, as a result (the CAS refusal share at c > 1)
    r['ops_ok'], r['ops_refused'], r['ops_unknown'] = outs.count('ok'), outs.count('refused'), outs.count('unknown')
    r['refused_share'] = '%.4f' % (r['ops_refused'] / len(outs)) if outs else NR
    r['per_call_count'], r['per_page_mean_ns'] = NR, None
    for name, _ in QUANTILES:
        r['per_call_' + name + '_ns'] = None
    if not vals:
        r['count'] = NR
        for name, _ in QUANTILES:
            r[name + '_ns'], r[name] = None, NR
        return r
    r['count'] = len(vals)
    s = sorted(vals)
    for name, q in QUANTILES:
        r[name + '_ns'] = nearest_rank(s, q)
        r[name] = ms(r[name + '_ns'])
    # the row's filer calls: its own samples when they are a filer call's,
    # else every Filer.* sub-call of its operations, by the call's own outcome
    if field.startswith('Filer.'):
        calls = s
    else:
        calls = sorted(x.get('ns', 0) for cp in cpls if cp.get('outcome') == outcome
                       for x in (cp.get('sub') or []) if str(x.get('m', '')).startswith('Filer.') and x.get('o') == outcome)
    if calls:
        r['per_call_count'] = len(calls)
        for name, q in QUANTILES:
            r['per_call_' + name + '_ns'] = nearest_rank(calls, q)
    mine = [cp for cp in cpls if cp.get('outcome') == outcome]
    pages = sum(cp.get('pages') or 0 for cp in mine)
    if variant == 'full' and pages:
        r['per_page_mean_ns'] = sum(cp['dur_ns'] for cp in mine) // pages
    return r


def ceiling_p99(r):
    """The p99 the ceiling judges: the row's filer calls' (None: none timed)."""
    return r.get('per_call_p99_ns')


def named_n(src, text):
    """The N a predicted value names, or None."""
    return AT_30M if ('(at 30 M)' in text or src == R1A2) else None


def judge_rows(rows, top, flags):
    def flag(r, msg):
        r['judged'].append(msg)
        flags.append('%s: %s c=%s (N %s): %s' % (r['point'], r['measure'], r['c'], r['n'], msg))
    for r in rows:
        if r.get('unjudged'):
            r['judged'].append(r['unjudged'])
            continue
        if r['outcome'] == 'unknown':
            r['judged'].append('unknown outcomes (the answer was lost): reported, not judged')
            continue
        where = 'top' if r['point'] == top else 'cold' if r['point'] == 'cold' else 'ladder' if ladder_n(r['point']) is not None else 'other'
        if where == 'cold' and r.get('cold') != 'cold':
            # not shown cold by its residency: shown, never judged as cold
            r['judged'].append('%s: not judged as cold' % r.get('cold'))
            where = 'other'
        for label, c, w, stat, kind, lo, hi, src, text in VALUE_PREDICTIONS:
            if label != r['measure'] or (c is not None and c != r['c']) or r['outcome'] != 'ok':
                continue
            if w != where:
                continue
            note = '%s: %s' % (src, text)
            if note not in r['prediction']:
                r['prediction'].append(note)
            v = r.get(stat + '_ns')
            at = named_n(src, text)
            if at is not None and r['n'] != at:
                msg = 'not judged (top step N=%s): %s' % (r['n'], text)
                if msg not in r['judged']:
                    r['judged'].append(msg)
            elif v is None:
                r['judged'].append('%s %s' % (stat, NR))
            elif outside(v, kind, lo, hi):
                flag(r, 'OFF >25%%: %s %s ms vs %s' % (stat, ms(v), text))
        for label, c, w, src, text in TEXT_NOTES:
            if label == r['measure'] and (c is None or c == r['c']) and where in ('ladder', 'top') and r['outcome'] != 'ok':
                r['prediction'].append('%s: %s' % (src, text))
        p99 = ceiling_p99(r)
        if p99 is None:
            if r['count'] != NR:
                r['judged'].append('no filer call timed: the ceiling is not judged')
        elif p99 > CEILING_NS:
            flag(r, 'CEILING: filer call p99 %s ms > 100 ms (the per-filer limit, at this N)' % ms(p99))
    idx = {(r['point'], r['measure'], r['c']): r for r in rows if r['outcome'] == 'ok'}
    for r in rows:
        if r.get('unjudged'):
            continue
        # the refused path no slower: a refused row (the stale path, the CAS
        # losers at c > 1) against the ok row of the conditional update
        if r['outcome'] == 'refused' and r['measure'] in ('HEAD update, stale gen (refused path)', 'HEAD conditional update'):
            base = idx.get((r['point'], 'HEAD conditional update', r['c']))
            note = 'the refused path no slower: refused p50 %s ms vs ok p50 %s ms' % (r['p50'], base['p50'] if base else NR)
            if base and base['p50_ns'] and r['p50_ns'] is not None and r['p50_ns'] > base['p50_ns'] * (1 + TOL):
                flag(r, 'OFF >25%%: ' + note)
            else:
                r['judged'].append(note)
        if r['measure'] == 'HEAD update, stale gen (refused path)' and r['outcome'] == 'ok' and r['count'] != NR:
            flag(r, 'VIOLATION: %d stale-gen updates were not refused' % r['count'])
        if r['point'].startswith('postdelete') and r['measure'] in ('lookup', 'list, a 1000-entry page') and top and r['outcome'] == 'ok':
            r['prediction'].append('%s: %s' % POSTDELETE_TEXT)
            # the reference: the same filer right before the delete, else the top ladder point
            base = 'predelete' if (('predelete', r['measure'], r['c']) in idx) else top
            ref = idx.get((base, r['measure'], r['c']))
            for stat in ('p50', 'p99'):
                v, b = r.get(stat + '_ns'), ref.get(stat + '_ns') if ref else None
                if v is None or not b:
                    r['judged'].append('%s vs %s: %s' % (stat, base, NR))
                elif abs(v / b - 1) > TOL:
                    flag(r, 'OFF >25%%: %s %s ms vs %s ms at %s (unchanged within 25%%)' % (stat, ms(v), ms(b), base))


def ceiling_rows(rows, flags, intended):
    """The ceiling at every intended ladder step: for each measure,
    concurrency and outcome (ok, refused), the steps whose filer-call p99
    passed 100 ms, and the first N where it did. A first crossing needs every
    earlier intended step present, and "none" needs every step present;
    otherwise the conclusion is not available and the missing steps are
    named."""
    by = {}
    for r in rows:
        n = ladder_n(r['point'])
        if n is None or r['outcome'] == 'unknown' or r.get('unjudged'):
            continue
        by.setdefault((r['measure'], r['c'], r['outcome']), {})[n] = ceiling_p99(r)
    out = []
    for (measure, c, outcome), vals in by.items():
        e = {'measure': measure, 'c': c, 'outcome': outcome, 'crossed': [], 'missing': [], 'steps': 0}
        first = None
        for n in intended:
            v = vals.get(n)
            if v is None:
                e['missing'].append('n%d' % n)
                continue
            e['steps'] += 1
            if v > CEILING_NS:
                e['crossed'].append('n%d' % n)
                if first is None:
                    first = (n, list(e['missing']), v)
        if first is not None:
            n, before, v = first
            e['first_n'] = n if not before else 'not available (missing %s before n%d)' % (', '.join(before), n)
            flags.append('CEILING: %s c=%s %s crossed at N=%d (filer call p99 %s ms)%s' % (
                measure, c, outcome, n, ms(v), '' if not before else '; first crossing not available: missing ' + ', '.join(before)))
            if not before:
                flags[-1] = 'CEILING: %s c=%s %s first crossed at N=%d (filer call p99 %s ms)' % (measure, c, outcome, n, ms(v))
        elif e['missing']:
            e['first_n'] = 'not available (missing %s)' % ', '.join(e['missing'])
        else:
            e['first_n'] = 'none'
        out.append(e)
    return out


def env_rows(recs, points):
    out = []
    for p in points:
        cands = [r for r in recs if r.get('k') == 'env' and r.get('point') == p]
        pick = [r for r in cands if r.get('phase') == 'measure' and r.get('when') == 'before'] or [r for r in cands if r.get('when') == 'before'] or cands
        e = {'point': p}
        src = pick[0] if pick else {}
        for f in ENV_FIELDS:
            v = src.get(f)
            if f == 'weed_version' and v is None:
                v = next((r.get(f) for r in cands if r.get(f)), None)
            e[f] = NR if v is None or v == '' else v
        b = [r for r in cands if r.get('phase') == 'measure' and r.get('when') == 'before' and r.get('filer_cpu_ticks') is not None]
        a = [r for r in cands if r.get('phase') == 'measure' and r.get('when') == 'after' and r.get('filer_cpu_ticks') is not None]
        e['measure_cpu_ticks'] = (a[-1]['filer_cpu_ticks'] - b[0]['filer_cpu_ticks']) if a and b else NR
        out.append(e)
    return out


def ladder_fits(rows, env, intended, flags):
    """The log-log exponent over the intended ladder: available only with a
    value at every intended point (and at least 3); the missing points are
    named."""
    fits = []
    shape = {s[0]: s for s in SHAPE_PREDICTIONS}
    series = {}
    for r in rows:
        n = ladder_n(r['point'])
        if n is None or r['measure'] not in shape or r['variant'] == 'stale' or r['outcome'] != 'ok':
            continue
        for stat in ('p50', 'p99'):
            series.setdefault((r['measure'], r['c'], stat), {})[n] = None if r.get('unjudged') else r[stat + '_ns']
    for e in env:
        n = ladder_n(e['point'])
        if n is None:
            continue
        for label, f in (('filer store disk', 'store_bytes'), ('filer RSS', 'filer_rss_kb')):
            series.setdefault((label, NR, f), {})[n] = e[f] if e[f] != NR else None
    for (label, c, stat), vals in sorted(series.items(), key=lambda kv: (kv[0][0], str(kv[0][1]), kv[0][2])):
        good = [(n, vals[n]) for n in intended if vals.get(n)]
        missing = ['n%d' % n for n in intended if not vals.get(n)]
        f = {'measure': label, 'c': c, 'stat': stat, 'points': '%d of %d' % (len(good), len(intended)), 'missing': missing, 'judged': []}
        _, kind, lo, hi, src, text = shape[label]
        f['prediction'] = '%s: %s' % (src, text)
        if missing:
            f['exponent'] = f['r2'] = 'not available (missing %s)' % ', '.join(missing)
            f['judged'].append('the ladder is incomplete: missing %s' % ', '.join(missing))
        elif len(good) < 3:
            f['exponent'] = f['r2'] = NR
            f['judged'].append('%d ladder points; 3 needed' % len(good))
        else:
            e, r2 = fit_loglog(good)
            f['exponent'], f['r2'] = round(e, 4), round(r2, 4)
            if outside(e, kind, lo, hi):
                f['judged'].append('OFF >25%%: exponent %.3f vs %s' % (e, text))
                flags.append('fit %s c=%s %s: exponent %.3f (r2 %.3f) vs %s' % (label, c, stat, e, r2, text))
        fits.append(f)
    return fits


def judge_env(env, top, flags):
    for e in env:
        e['judged'] = []
        if e['point'] != top:
            continue
        for label, f, kind, lo, hi, src, text in ENV_VALUE_PREDICTIONS:
            v = e.get(f)
            if named_n(src, text) is not None and ladder_n(top) != named_n(src, text):
                e['judged'].append('not judged (top step N=%s): %s %s' % (ladder_n(top), label, text))
            elif v == NR:
                e['judged'].append('%s %s' % (label, NR))
            elif outside(float(v), kind, lo, hi):
                e['judged'].append('OFF >25%%: %s %s vs %s' % (label, v, text))
                flags.append('%s: %s %s vs %s' % (top, label, v, text))


def rate_rows(recs, project_n, flags):
    out = []
    steps = [r for r in recs if r.get('k') == 'step']
    for s in steps:
        wall = s.get('wall_ns') or 0
        rate = s.get('ok', 0) / (wall / 1e9) if wall else None
        out.append({'what': 'ingest', 'point': s.get('point'), 'target': s.get('target'), 'present': s.get('present'), 'created_ok': s.get('ok'),
                    'refused': s.get('refused'), 'unknown': s.get('unknown'), 'c': s.get('c'), 'wall_s': round(wall / 1e9, 3) if wall else NR,
                    'per_s': round(rate, 1) if rate else NR})
    if steps:
        last = out[-1]
        if last['per_s'] != NR:
            secs = project_n / last['per_s']
            out.append({'what': 'projected ingest', 'point': last['point'], 'target': project_n, 'per_s': last['per_s'],
                        'projected_s': round(secs), 'projected_h': round(secs / 3600, 2),
                        'basis': 'PROJECTED: %d creates at the last step\'s rate (%s/s, c=%s)' % (project_n, last['per_s'], last['c'])})
    else:
        out.append({'what': 'ingest', 'point': NR, 'per_s': NR})
    dels = [r for r in recs if r.get('op') == 'BCatalog.DeleteVolume']
    invs = [r['t_ns'] for r in dels if r.get('k') == 'inv']
    fin = [r for r in dels if r.get('k') == 'rate']
    if invs and fin:
        last = fin[-1]
        secs = (last['t_ns'] - min(invs)) / 1e9
        rate = last['done'] / secs if secs > 0 else None
        row = {'what': 'delete', 'point': last.get('point'), 'objects': last['done'], 'listed': last.get('total', NR),
               'wall_s': round(secs, 3), 'per_s': round(rate, 1) if rate else NR, 'prediction': '%s: %s' % DELETE_PREDICTION[2:], 'judged': []}
        if rate is not None and outside(rate, 'range', DELETE_PREDICTION[0], DELETE_PREDICTION[1]):
            row['judged'].append('OFF >25%%: %.0f/s' % rate)
            flags.append('delete: %.0f objects/s vs %s' % (rate, DELETE_PREDICTION[3]))
        out.append(row)
    else:
        out.append({'what': 'delete', 'per_s': NR, 'prediction': '%s: %s' % DELETE_PREDICTION[2:]})
    return out


def render_md(t):
    L = ['# M1 filer metadata', '', 'Every percentile is recomputed from the raw records (nearest rank), one distribution per '
         'outcome: a prediction for a successful operation reads its ok samples only; refused and unknown have their own rows '
         '(unknown: reported, never judged). Times in ms. '
         'OFF: more than 25%% outside the plan\'s prediction; CEILING: a p99 over 100 ms. "%s": the history lacks the source.' % NR, '']
    L += ['The ceiling (p99 > 100 ms) is per filer call, for every row: each row reports its whole operation (p50, p99, '
          'p99.9) and is judged on its "filer call" column (each Filer.* call timed alone, of the row\'s outcome). Composite '
          'rows, whose operation is more than one call: %s; a full shard also shows its mean per page (total / pages). Values '
          'the plan names at 30 M (and the cold point, named at 30 M) are judged only when the top step is 30 M.' % (
              '; '.join('%s (%s)' % kv for kv in COMPOSITE.items())), '']
    L += ['## Operations', '', '| point | N | measure | c | outcome | count | operations ok / refused / unknown | p50 | p99 | p99.9 | filer call p50 / p99 / p99.9 (calls) | prediction | judged |',
          '|---|---|---|---|---|---|---|---|---|---|---|---|---|']
    for r in t['rows']:
        oru = '%s / %s / %s' % (r['ops_ok'], r['ops_refused'], r['ops_unknown'])
        point = r['point'] + (' (%s)' % r['cold'] if 'cold' in r else '')
        pc = '%s / %s / %s (%s)' % (ms(r['per_call_p50_ns']), ms(r['per_call_p99_ns']), ms(r['per_call_p999_ns']), r['per_call_count'])
        if r.get('per_page_mean_ns'):
            pc += '; mean per page %s' % ms(r['per_page_mean_ns'])
        L.append('| %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |' % (
            point, r['n'], r['measure'] + (' (composite)' if r.get('composite') else ''), r['c'], r['outcome'], r['count'], oru, r['p50'], r['p99'], r['p999'], pc,
            '<br>'.join(r['prediction']) or '-', '<br>'.join(r['judged']) or '-'))
    L += ['', '## Ladder fits (log-log, least squares)', '', '| measure | c | stat | points | exponent | r2 | prediction | judged |', '|---|---|---|---|---|---|---|---|']
    for f in t['fits']:
        L.append('| %s | %s | %s | %s | %s | %s | %s | %s |' % (f['measure'], f['c'], f['stat'], f['points'], f['exponent'], f['r2'], f['prediction'], '<br>'.join(f['judged']) or '-'))
    L += ['', '## Ceiling (filer call p99 > 100 ms), every intended step (%s)' % ', '.join('n%d' % n for n in t['intended']), '',
          '| measure | c | outcome | steps present | missing | first crossing N | crossed at |', '|---|---|---|---|---|---|---|']
    for c in t['ceilings']:
        L.append('| %s | %s | %s | %s | %s | %s | %s |' % (c['measure'], c['c'], c['outcome'], c['steps'], ', '.join(c['missing']) or '-',
                                                       c['first_n'], ', '.join(c['crossed']) or '-'))
    L += ['', '## Store residency (page cache, mincore)', '']
    for r in t['residency']:
        L.append('- %s %s: %s of %s bytes resident (fraction %s)%s' % (r.get('point'), r.get('when'), r.get('resident_bytes', NR), r.get('bytes', NR),
                 NR if r.get('fraction') is None else '%.4f' % r['fraction'], ', typed ' + r['typed'] if r.get('typed') else ''))
    if not t['residency']:
        L.append('- ' + NR)
    L += ['', '## Environment (before each measure)', '', '| point | ' + ' | '.join(ENV_FIELDS) + ' | measure_cpu_ticks | judged |', '|' + '---|' * (len(ENV_FIELDS) + 3)]
    for e in t['env']:
        L.append('| %s | %s | %s | %s |' % (e['point'], ' | '.join(str(e[f]) for f in ENV_FIELDS), e['measure_cpu_ticks'], '<br>'.join(e.get('judged') or []) or '-'))
    L += ['', '## Rates', '']
    for r in t['rates']:
        L.append('- ' + ', '.join('%s: %s' % (k, v) for k, v in r.items()))
    L += ['', '## Invocations (joined by invocation and op id)', '', '| inv | phase | point | problems |', '|---|---|---|---|']
    for v in t.get('invocations', []):
        L.append('| %s | %s | %s | %s |' % (v['inv'], v['phase'], v['point'], '; '.join(v['problems']) or 'complete'))
    L += ['', '## Flags', '']
    L += ['- ' + f for f in t['flags']] or ['- none']
    return '\n'.join(L) + '\n'


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('history')
    ap.add_argument('--md')
    ap.add_argument('--json')
    ap.add_argument('--project-n', type=int, default=30_000_000)
    ap.add_argument('--ladder', default='', help='the intended ladder, N values separated by spaces (the scenario\'s)')
    a = ap.parse_args(argv)
    t = build(load(a.history), a.project_n, [int(x) for x in a.ladder.split()])
    md = render_md(t)
    if a.md:
        with open(a.md, 'w', encoding='utf-8') as f:
            f.write(md)
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump(t, f, indent=1)
    if not a.md and not a.json:
        sys.stdout.write(md)
    return 0


if __name__ == '__main__':
    sys.exit(main())
