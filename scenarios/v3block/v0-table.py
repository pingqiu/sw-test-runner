"""V0's baseline table, from run histories alone.

    v0-table.py HISTORY [HISTORY ...] [--json OUT] [--md OUT]
                [--project-size BYTES] [--project-pattern PATTERN]

One row per operation of each history (an invoke and its complete), one per
verify (an observation timed from its start to its record) and one per
cleaning (a snapshot delete through the holder and the await of the pass it
kicks). Every value comes from a typed record of that history, never from a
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
                the run header's scale_pattern, and what it measures: zero
                (every chunk absent) exercises only the loops over chunk
                indices; perchunk (every chunk present) also the manifests,
                commit checks and HEAD's chunk map. One never stands in for
                the other.
  wall_ms       the complete's mono_ns minus the invoke's (a verify: its
                record's mono_ns minus its from_mono_ns; a cleaning: from the
                snapshot delete's invoke to the await's record, polled)
  candidates, uploaded, pause_ms
                a cut: the ok answer's stats (candidateChunks,
                uploadedChunks, barrierPauseNs); any operation (a cut without
                them too): the holder's Chunk.Stats.LastCut in the
                observation after it, when its CutSeq rose from the
                observation before it in the same holder process; "no cut"
                when CutSeq did not move
  head_bytes    the observation after: HEAD's FileSize in the filer listing
  heap_mib, rss_mib
                the observation after: the holder's /status Memory
                (HeapAllocBytes, RSSBytes), at that point in time
  holder_peak_mib, master_peak_mib
                the peak resident memory during the operation: VmHWM of the
                observation after, when the observation before reset it in
                the same process, or the process is another one (started
                since: its whole life is in the window)
  cleaning      the observation after: Maintenance.lastPass planned (chunks,
                roots, segments), when its atNs moved from the observation
                before; "no pass" when it did not
  filer_store, filer_store_total, filer_http_total
                filer requests: the filer's own counters
                (SeaweedFS_filerStore_request_total by type: find, insert,
                update, delete, list; SeaweedFS_filer_request_total), read
                last by the observation before and first by the one after;
                their difference is the operation's (plus a cleaning's
                polling observations). These are the filer's counts, not the
                product's segment or manifest counts.
  segment_reads, segment_writes, manifest_reads, manifest_writes
                not reported by the product: always "not reported"

A value the history does not hold reads "not reported", never 0 (a 0 in the
table is a 0 the product reported).

--project-size adds, for --project-pattern (default perchunk), one row per
operation measured at two or more sizes and not at BYTES: each numeric
measure fitted as a power of S (least squares on log S, log value), its
exponent printed in the fit column (1 linear, 2 quadratic, 0 constant), and
evaluated at BYTES; the row's basis says "projected" and the sizes it came
from. A measure with a value of 0 or less is not fitted. A projected row
never replaces a measured one.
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
    'zero': 'chunk indices only: every chunk absent (scans, per-chunk slice, presence file, maps sized by S); not a stand-in for perchunk',
    'perchunk': 'present chunks: manifests, commit checks and HEAD chunk map grow with S, plus the index loops',
}
COLUMNS = ('run', 'S', 'C', 'N', 'V', 'pattern', 'measures', 'build_tags', 'op', 'after', 'volume', 'outcome', 'wall_ms',
           'candidates', 'uploaded', 'pause_ms', 'cut_source', 'head_bytes', 'heap_mib', 'rss_mib',
           'holder_peak_mib', 'master_peak_mib', 'cleaning', 'filer_store', 'filer_store_total', 'filer_http_total',
           'segment_reads', 'segment_writes', 'manifest_reads', 'manifest_writes', 'basis', 'fit')
NUMERIC = ('wall_ms', 'candidates', 'uploaded', 'pause_ms', 'head_bytes', 'heap_mib', 'rss_mib',
           'holder_peak_mib', 'master_peak_mib', 'filer_store_total', 'filer_http_total')
NEVER_REPORTED = ('segment_reads', 'segment_writes', 'manifest_reads', 'manifest_writes')
STORE = 'SeaweedFS_filerStore_request_total'
HTTP = 'SeaweedFS_filer_request_total'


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


def _ms(ns):
    n = _num(ns)
    return None if n is None else round(n / 1e6, 3)


def _mib(b):
    n = _int(b)
    return None if n is None else round(n / 1048576.0, 1)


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
    ha = _res(after).get('holder')
    if not isinstance(ha, dict) or 'last_pass' not in ha:
        return None
    pa = ha.get('last_pass')
    if pa is None:
        return NO_PASS
    if not isinstance(pa, dict):
        return None
    hb = _res(before).get('holder')
    pb = hb.get('last_pass') if isinstance(hb, dict) else None
    if isinstance(pb, dict) and pb.get('atNs') == pa.get('atNs'):
        return NO_PASS
    parts = [_int(pa.get(k)) for k in ('planned', 'plannedChunks', 'plannedRoots', 'plannedSegments')]
    if any(p is None for p in parts):
        return None
    return {'planned': parts[0], 'chunks': parts[1], 'roots': parts[2], 'segments': parts[3]}


def _peak(before, after, key):
    """The peak resident memory (MiB) during the window, or None."""
    pa, pb = _res(after).get(key), _res(before).get(key)
    if not isinstance(pa, dict) or not isinstance(pb, dict) or _int(pa.get('VmHWMBytes')) is None or _int(pa.get('pid')) is None:
        return None
    same = (pa.get('pid'), pa.get('start')) == (pb.get('pid'), pb.get('start'))
    if same and pb.get('reset') is not True:
        return None   # not reset in the window: the peak may be older
    return _mib(pa['VmHWMBytes'])


def _filer(before, after):
    """(by store type, store total, http total) of the window, or Nones."""
    fb, fa = _res(before).get('filer_counters_end'), _res(after).get('filer_counters_start')
    if not isinstance(fb, dict) or not isinstance(fa, dict):
        return None, None, None
    by, store, http = {}, 0, 0
    for k, v in fa.items():
        a, b = _num(v), _num(fb.get(k, 0))
        if a is None or b is None or a < b:
            return None, None, None   # a counter went back: the filer restarted
        d = a - b
        name = k.split('{', 1)[0]
        if name == STORE:
            t = re.search(r'type="([^"]*)"', k)
            t = t.group(1) if t else '?'
            by[t] = by.get(t, 0) + d
            store += d
        elif name == HTTP:
            http += d
    for k in fb:
        if k not in fa:
            return None, None, None   # a counter vanished: not one filer's run
    return dict(sorted(by.items())), store, http


def _n(obs):
    s = _res(obs).get('snapshots')
    return len(s) if isinstance(s, list) else None


def _c(obs):
    st = _res(obs).get('chunk_stats')
    return _int(st.get('DirtyChunks')) if isinstance(st, dict) else None


def rows_of(recs, run):
    header = next((_res(r) for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'run_header'), {})
    pattern = header.get('scale_pattern') or None
    tags = header.get('build_tags')
    comps = {r['of']: r for r in recs if r.get('kind') == 'complete'}
    observes = [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'observe']
    sizes, alive = {}, {}   # volume -> size; volume -> seq it came to exist (or None when deleted)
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
            before, after = before_of(vol, r['seq']), after_of(vol, r['seq'])
            cand, upl, pause, src = _cut_columns('verify', None, before, after)
        elif r.get('kind') == 'observe' and r.get('verb') == 'await' and _res(r).get('field') == 'holder.passes_ok':
            # A cleaning: the snapshot delete that kicked the pass, then its wait.
            vol, verb = r.get('volume') or '', 'clean'
            sd = [i for i in recs if i.get('kind') == 'invoke' and i.get('verb') == 'snapshot_delete' and i.get('volume') == vol and i['seq'] < r['seq']]
            if not sd:
                continue
            start = sd[-1]['seq']
            outcome = _res(r).get('outcome') or NR
            wall = _ms(r.get('mono_ns', 0) - sd[-1].get('mono_ns', 0))
            before = before_of(vol, start)
            tries = [o for o in observes if o.get('volume') == vol and start < o['seq'] < r['seq']]
            after = tries[-1] if tries else None
            cand, upl, pause, src = _cut_columns('clean', None, before, after)
        else:
            continue
        key = (vol, verb.split('(')[0])
        count[key] = count.get(key, 0) + 1
        ra = _res(after)
        mem = ra.get('memory') if isinstance(ra.get('memory'), dict) else {}
        store_by, store, http = _filer(before, after)
        row = {
            'run': run, 'S': sizes.get(vol), 'C': _c(before), 'N': _n(before), 'V': volumes_at(start),
            'pattern': pattern, 'measures': MEASURES.get(pattern), 'build_tags': tags,
            'op': '%s#%d' % (verb, count[key]), 'after': last_verb.get(vol, '-'), 'volume': vol or '-',
            'outcome': outcome, 'wall_ms': wall, 'candidates': cand, 'uploaded': upl, 'pause_ms': pause,
            'cut_source': src, 'head_bytes': _int(ra.get('head_bytes')),
            'heap_mib': _mib(mem.get('HeapAllocBytes')), 'rss_mib': _mib(mem.get('RSSBytes')),
            'holder_peak_mib': _peak(before, after, 'holder_proc'), 'master_peak_mib': _peak(before, after, 'master_proc'),
            'cleaning': _cleaning(before, after), 'filer_store': store_by, 'filer_store_total': store, 'filer_http_total': http,
            'basis': 'measured', 'fit': None,
        }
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


def project(rows, size, pattern):
    """Projected rows at size, and the fits they came from."""
    groups = {}
    for r in rows:
        if r['basis'] != 'measured' or r['pattern'] != pattern or not isinstance(r['S'], int):
            continue
        groups.setdefault((r['op'], r['after']), []).append(r)
    out, fits = [], []
    for (op, after), rs in sorted(groups.items()):
        sizes = sorted({r['S'] for r in rs})
        if size in sizes or len(sizes) < 2:
            continue
        last = rs[-1]
        row = {'run': 'projected', 'S': size, 'C': None, 'N': last['N'], 'V': last['V'], 'pattern': pattern,
               'measures': last['measures'], 'build_tags': last['build_tags'], 'op': op, 'after': after,
               'volume': last['volume'], 'outcome': 'projected', 'cut_source': 'projected'}
        notes = []
        for c in NUMERIC:
            pts = [(r['S'], r[c]) for r in rs if _num(r[c]) is not None]
            f = power_fit(pts)
            if f is None:
                row[c] = None
                if pts:
                    notes.append('%s not fitted (%s)' % (c, 'a value of 0 or less' if any(y <= 0 for _, y in pts) else 'one size'))
                continue
            b, k, r2 = f
            row[c] = round(k * size ** b, 3)
            notes.append('%s ~ S^%.2f (r2 %.3f, %d sizes)' % (c, b, r2, len({x for x, _ in pts})))
            fits.append({'pattern': pattern, 'op': op, 'after': after, 'measure': c, 'exponent': round(b, 4),
                         'r2': round(r2, 4), 'sizes': sorted({x for x, _ in pts}), 'projected_at': size, 'projected': row[c]})
        row['basis'] = 'projected: power fit over sizes %s' % ', '.join(str(s) for s in sizes)
        row['fit'] = '; '.join(notes) or None
        out.append(finish(row))
    return out, fits


def _cell(v):
    if isinstance(v, dict):
        return ', '.join('%s %s' % (k, v[k]) for k in v)
    return str(v)


def markdown(rows, fits):
    lines = []
    for p in sorted({r['pattern'] for r in rows if isinstance(r['pattern'], str) and r['pattern'] in MEASURES}):
        lines.append('Pattern %s measures: %s.' % (p, MEASURES[p]))
    if lines:
        lines.append('')
    lines += ['| ' + ' | '.join(COLUMNS) + ' |', '|' + '---|' * len(COLUMNS)]
    for r in rows:
        lines.append('| ' + ' | '.join(_cell(r[c]).replace('|', '/') for c in COLUMNS) + ' |')
    if fits:
        lines += ['', 'Fits (projected values are labelled projected):', '',
                  '| pattern | op | after | measure | exponent | r2 | sizes | projected at | projected |', '|---|---|---|---|---|---|---|---|---|']
        for f in fits:
            lines.append('| %s | %s | %s | %s | %.2f | %.3f | %s | %d | %s |' % (
                f['pattern'], f['op'], f['after'], f['measure'], f['exponent'], f['r2'], ', '.join(map(str, f['sizes'])), f['projected_at'], f['projected']))
    return '\n'.join(lines) + '\n'


def main(argv):
    p = argparse.ArgumentParser(description='V0 baseline table from run histories')
    p.add_argument('histories', nargs='+')
    p.add_argument('--json')
    p.add_argument('--md')
    p.add_argument('--project-size', type=int)
    p.add_argument('--project-pattern', default='perchunk')
    a = p.parse_args(argv)
    rows = []
    for i, h in enumerate(a.histories):
        rows += rows_of(load(h), 'r%d' % (i + 1))
    fits = []
    if a.project_size:
        proj, fits = project(rows, a.project_size, a.project_pattern)
        rows += proj
    md = markdown(rows, fits)
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump({'columns': list(COLUMNS), 'measures': MEASURES, 'rows': rows, 'fits': fits}, f, indent=1)
    if a.md:
        with open(a.md, 'w', encoding='utf-8') as f:
            f.write(md)
    if not a.json and not a.md:
        sys.stdout.write(md)
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
