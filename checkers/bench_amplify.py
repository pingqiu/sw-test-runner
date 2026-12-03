"""Upload-amplification replay: a measurement, not a checker.

Reads (a) a block trace of guest writes on a volume's device, as the default
text output of `blkparse` over a `blktrace` capture, and (b) the runner's
history.jsonl, whose ok checkpoint completions (the `snapshot` verb by
default) cut the trace into checkpoint intervals. For each interval and each
chunk size it reports:

  bytes written   the sum of the completed writes' lengths
  distinct bytes  the same writes after overlapping ranges are merged
  chunks touched  the distinct chunk indexes the writes cover
  would-upload    chunks touched x chunk size
  amplification   would-upload / distinct bytes

and the same over all intervals (totals) and over the whole trace without
intervals. It reports values only: no verdict, no cause.

Rules of the reading:
- Only completed writes are used: action C with an RWBS field containing W,
  `sector + length [error]` in 512-byte sectors, error 0. Every other line is
  counted by category (blank, other event, write with an error, write without
  a length, other device, blkparse summary, unparsed); none is dropped
  silently.
- blkparse times are seconds since the trace started. They are placed on the
  history's clock (mono_ns) only by an alignment given on the command line:
  the trace start on the history's monotonic clock, or on the runner's wall
  clock (converted through the nearest observation that records both).
  Without an alignment every per-interval value is UNKNOWN; the whole-trace
  values need none.
- A ratio over zero distinct bytes is "not defined" (never 0 or infinity).
- The measured column is the checkpoint answer's own uploaded count
  (`result.stats.uploadedChunks`, the field of the cut answer) times the
  product chunk size, labelled "measured, count x chunk size". An answer
  that does not carry the count reads "not reported".
- An interval runs from the previous ok checkpoint's boundary (exclusive) to
  this one's (inclusive); the boundary is the checkpoint's invocation by
  default, its completion with --boundary complete. Writes completed inside
  a checkpoint's own invocation-to-completion window are counted beside it,
  since their side of the cut is not known from the history.

Standard library only; runs as `python3 -I bench_amplify.py ...`.
"""
import argparse
import json
import re
import sys

SECTOR = 512
KIB = 1024
MIB = 1024 * KIB
DEFAULT_CHUNK_SIZES = (64 * KIB, 256 * KIB, 1 * MIB, 4 * MIB)
PRODUCT_CHUNK_SIZE = 4 * MIB

NOT_DEFINED = 'not defined'
NOT_REPORTED = 'not reported'
UNKNOWN = 'UNKNOWN'
MEASURED_LABEL = 'measured, count x chunk size'

COV_OPENS_AT_TRACE = 'opens at the trace start'
COV_BEFORE_TRACE = 'before the trace'
COV_AFTER_TRACE_END = 'ends after the last trace event'

RUNNER_CUT_VERBS = ('snapshot', 'cut', 'stop')
NOT_COMPUTED_OFF = 'not computed: --holder-cuts off'

COUNT_KEYS = ('write_completions', 'blank', 'other_event', 'write_error', 'write_no_length',
              'other_device', 'summary', 'unparsed')

# dev cpu seq secs.frac pid action rest
_EVENT = re.compile(r'^\s*(\d+,\d+)\s+(\d+)\s+(\d+)\s+(\d+)\.(\d+)\s+(\d+)\s+(\S+)\s*(.*)$')
_WRITE_RANGE = re.compile(r'^(\d+)\s+\+\s+(\d+)\s+\[(-?\d+)\]')
_NO_LENGTH = re.compile(r'^(?:\d+\s+)?\[(-?\d+)\]\s*$')
_SUMMARY_START = re.compile(r'^(?:CPU\d+|Total)\s*\(')
_SIZE = re.compile(r'^(\d+)\s*(K|KiB|M|MiB|G|GiB)?$')
_UNITS = {None: 1, 'K': KIB, 'KiB': KIB, 'M': MIB, 'MiB': MIB, 'G': 1024 * MIB, 'GiB': 1024 * MIB}


def parse_size(text):
    """'64K', '64KiB', '1M', '4MiB', '65536' -> bytes; positive integers only."""
    m = _SIZE.match((text or '').strip())
    if not m:
        raise ValueError('not a size: %r' % text)
    n = int(m.group(1)) * _UNITS[m.group(2)]
    if n <= 0:
        raise ValueError('not a positive size: %r' % text)
    return n


def size_label(n):
    for unit, name in ((1024 * MIB, 'GiB'), (MIB, 'MiB'), (KIB, 'KiB')):
        if n % unit == 0:
            return '%d %s' % (n // unit, name)
    return '%d B' % n


def merge_ranges(ranges):
    """Half-open byte ranges [s, e) merged where they overlap or touch."""
    out = []
    for s, e in sorted(ranges):
        if out and s <= out[-1][1]:
            if e > out[-1][1]:
                out[-1] = (out[-1][0], e)
        else:
            out.append((s, e))
    return out


def chunks_touched(merged, chunk_size):
    """Distinct chunk indexes covered by sorted, disjoint ranges."""
    n, last = 0, -1
    for s, e in merged:
        first, end = s // chunk_size, (e - 1) // chunk_size
        if end <= last:
            continue
        first = max(first, last + 1)
        n += end - first + 1
        last = end
    return n


def ratio(num, den):
    if den == 0:
        return NOT_DEFINED
    return round(num / den, 6)


# --- the trace -------------------------------------------------------------

def parse_trace(lines, device=None):
    """Completed writes of a blkparse default-format trace.

    Returns {'writes': [(t_ns, start_byte, nbytes)], 'counts': {...},
    'unparsed_lines': [line numbers], 'write_devices': [...],
    'last_event_ns': the latest event time seen on the device, or None}.
    t_ns is nanoseconds since the trace start, parsed exactly."""
    counts = dict.fromkeys(COUNT_KEYS, 0)
    writes, unparsed, devices = [], [], set()
    last_event = None
    in_summary = False
    n = 0
    for n, raw in enumerate(lines, 1):
        line = raw.rstrip('\r\n')
        if not line.strip():
            counts['blank'] += 1
            continue
        m = _EVENT.match(line)
        if not m:
            if _SUMMARY_START.match(line.strip()):
                in_summary = True
            if in_summary:
                counts['summary'] += 1
            else:
                counts['unparsed'] += 1
                unparsed.append(n)
            continue
        dev, _cpu, _seq, secs, frac, _pid, action, rest = m.groups()
        t_ns = int(secs) * 1000000000 + int((frac + '000000000')[:9])
        parts = rest.split(None, 1)
        rwbs = parts[0] if parts else ''
        payload = parts[1] if len(parts) > 1 else ''
        is_write = action == 'C' and 'W' in rwbs
        if device is not None and dev != device:
            counts['other_device'] += 1
            continue
        if last_event is None or t_ns > last_event:
            last_event = t_ns
        if not is_write:
            counts['other_event'] += 1
            continue
        w = _WRITE_RANGE.match(payload)
        if w:
            sector, nsect, err = int(w.group(1)), int(w.group(2)), int(w.group(3))
            if err != 0:
                counts['write_error'] += 1
            elif nsect == 0:
                counts['write_no_length'] += 1
            else:
                counts['write_completions'] += 1
                devices.add(dev)
                writes.append((t_ns, sector * SECTOR, nsect * SECTOR))
            continue
        nl = _NO_LENGTH.match(payload)
        if nl or not payload:
            if nl and int(nl.group(1)) != 0:
                counts['write_error'] += 1
            else:
                counts['write_no_length'] += 1
            continue
        counts['unparsed'] += 1
        unparsed.append(n)
    counts['lines'] = n
    return {'writes': writes, 'counts': counts, 'unparsed_lines': unparsed,
            'write_devices': sorted(devices), 'last_event_ns': last_event}


# --- the history -----------------------------------------------------------

def _records(lines):
    recs, bad = [], 0
    for raw in lines:
        raw = raw.strip()
        if not raw:
            continue
        try:
            r = json.loads(raw)
        except ValueError:
            bad += 1
            continue
        if not isinstance(r, dict) or not isinstance(r.get('mono_ns'), int):
            bad += 1
            continue
        recs.append(r)
    return recs, bad


def _uploaded(result):
    stats = result.get('stats') if isinstance(result, dict) else None
    if not isinstance(stats, dict):
        return NOT_REPORTED, NOT_REPORTED
    out = []
    for k in ('uploadedChunks', 'uploadedBytes'):
        v = stats.get(k)
        out.append(v if isinstance(v, int) and not isinstance(v, bool) and v >= 0 else NOT_REPORTED)
    return tuple(out)


def read_checkpoints(lines, verb='snapshot', volume=None):
    """The `verb` operations of the history, paired invoke -> complete.

    Returns {'checkpoints': ok ones in boundary order, 'not_ok': the others,
    'open': invocations never completed, 'unparsed': lines not read,
    'volumes': volumes with an ok checkpoint}. Raises ValueError when more
    than one volume has ok checkpoints and none is chosen."""
    recs, bad = _records(lines)
    inv = {}
    done = []
    for r in recs:
        if r.get('verb') != verb:
            continue
        if r.get('kind') == 'invoke':
            inv[r.get('seq')] = r
        elif r.get('kind') == 'complete' and r.get('of') in inv:
            i = inv.pop(r['of'])
            args = i.get('args') if isinstance(i.get('args'), dict) else {}
            up_chunks, up_bytes = _uploaded(r.get('result'))
            done.append({'seq': i.get('seq'), 'complete_seq': r.get('seq'), 'name': args.get('name', ''),
                         'volume': i.get('volume', ''), 'invoke_ns': i['mono_ns'], 'complete_ns': r['mono_ns'],
                         'outcome': r.get('outcome'), 'uploaded_chunks': up_chunks, 'uploaded_bytes': up_bytes})
    vols = sorted({c['volume'] for c in done if c['outcome'] == 'ok'})
    if volume is None and len(vols) > 1:
        raise ValueError('ok %s checkpoints on more than one volume (%s): choose one with --volume'
                         % (verb, ', '.join(vols)))
    if volume is not None:
        done = [c for c in done if c['volume'] == volume]
    ok = sorted((c for c in done if c['outcome'] == 'ok'), key=lambda c: (c['invoke_ns'], c['seq']))
    not_ok = [c for c in done if c['outcome'] != 'ok']
    open_n = sum(1 for i in inv.values() if volume is None or i.get('volume', '') == volume)
    return {'verb': verb, 'volume': volume if volume is not None else (vols[0] if vols else None),
            'checkpoints': ok, 'not_ok': not_ok, 'open': open_n, 'unparsed': bad, 'volumes': vols}


def align_from_wall(lines, wall_ns):
    """The trace start on the history's monotonic clock, from a wall-clock
    start: through the observation (from_wall_ns, from_mono_ns) nearest in
    wall time. Returns (mono_ns, seq of that observation) or (None, None)."""
    recs, _ = _records(lines)
    best = None
    for r in recs:
        fw, fm = r.get('from_wall_ns'), r.get('from_mono_ns')
        if isinstance(fw, int) and isinstance(fm, int) and fw > 0:
            d = abs(fw - wall_ns)
            if best is None or d < best[0]:
                best = (d, fm + (wall_ns - fw), r.get('seq'))
    if best is None:
        return None, None
    return best[1], best[2]


# --- the replay ------------------------------------------------------------

def _measure(ranges, chunk_sizes):
    merged = merge_ranges((s, s + n) for s, n in ranges)
    distinct = sum(e - s for s, e in merged)
    per = {}
    for cs in chunk_sizes:
        ch = chunks_touched(merged, cs)
        per[str(cs)] = {'chunks': ch, 'would_upload_bytes': ch * cs, 'amplification': ratio(ch * cs, distinct)}
    return {'writes': len(ranges), 'bytes_written': sum(n for _, n in ranges), 'distinct_bytes': distinct,
            'per_chunk': per}


def _measured(cp, mcs, distinct):
    up = cp['uploaded_chunks']
    if up == NOT_REPORTED:
        b, amp = NOT_REPORTED, NOT_REPORTED
    else:
        b = up * mcs
        amp = UNKNOWN if distinct == UNKNOWN else ratio(b, distinct)
    return {'label': MEASURED_LABEL, 'chunk_size': mcs, 'uploaded_chunks': up, 'bytes': b,
            'reported_bytes': cp['uploaded_bytes'], 'amplification': amp}


def read_holder_cuts(lines, volume, cut_verbs=RUNNER_CUT_VERBS):
    return None  # stub: the holder-cut controls come first


def replay(trace, checkpoints, chunk_sizes, trace_start_mono_ns=None, boundary='invoke',
           measured_chunk_size=PRODUCT_CHUNK_SIZE, holder_cuts=None, holder_evidence=None):
    if boundary not in ('invoke', 'complete'):
        raise ValueError('boundary is invoke or complete, not %r' % boundary)
    sizes = []
    for cs in chunk_sizes:
        if not isinstance(cs, int) or cs <= 0:
            raise ValueError('chunk size %r' % cs)
        if cs not in sizes:
            sizes.append(cs)
    cps = checkpoints['checkpoints']
    writes = trace['writes']
    aligned = trace_start_mono_ns is not None
    whole = _measure([(s, n) for _, s, n in writes], sizes)
    report = {
        'tool': 'bench_amplify', 'kind': 'measurement',
        'alignment': {'trace_start_mono_ns': trace_start_mono_ns},
        'boundary': boundary, 'chunk_sizes': sizes, 'measured_chunk_size': measured_chunk_size,
        'checkpoint_verb': checkpoints.get('verb'), 'volume': checkpoints.get('volume'),
        'history': {'ok_checkpoints': len(cps), 'not_ok_checkpoints': len(checkpoints['not_ok']),
                    'open_invocations': checkpoints['open'], 'unparsed_lines': checkpoints['unparsed']},
        'trace_whole': whole,
    }
    if aligned:
        abs_writes = sorted((trace_start_mono_ns + t, s, n) for t, s, n in writes)
        last_event = trace.get('last_event_ns')
        last_abs = None if last_event is None else trace_start_mono_ns + last_event
    bound = [c[boundary + '_ns'] for c in cps]
    intervals = []
    for i, cp in enumerate(cps):
        prev = bound[i - 1] if i > 0 else None
        end = bound[i]
        between = [c for c in checkpoints['not_ok']
                   if (prev is None or c['invoke_ns'] > prev) and c['invoke_ns'] <= end]
        iv = {'index': i + 1, 'checkpoint': {'seq': cp['seq'], 'name': cp['name'], 'invoke_ns': cp['invoke_ns'],
                                             'complete_ns': cp['complete_ns']},
              'end_ns': end, 'not_ok_checkpoints': len(between)}
        if not aligned:
            iv.update({'start_ns': prev, 'coverage': [], 'writes': UNKNOWN, 'bytes_written': UNKNOWN,
                       'distinct_bytes': UNKNOWN, 'per_chunk': UNKNOWN, 'in_checkpoint_window': UNKNOWN})
            iv['measured'] = _measured(cp, measured_chunk_size, UNKNOWN)
            intervals.append(iv)
            continue
        cov = []
        if end <= trace_start_mono_ns:
            iv.update({'start_ns': prev, 'coverage': [COV_BEFORE_TRACE], 'writes': UNKNOWN,
                       'bytes_written': UNKNOWN, 'distinct_bytes': UNKNOWN, 'per_chunk': UNKNOWN,
                       'in_checkpoint_window': UNKNOWN})
            iv['measured'] = _measured(cp, measured_chunk_size, UNKNOWN)
            intervals.append(iv)
            continue
        start = prev
        if prev is None or prev < trace_start_mono_ns:
            start = trace_start_mono_ns
            cov.append(COV_OPENS_AT_TRACE)
        if last_abs is None or end > last_abs:
            cov.append(COV_AFTER_TRACE_END)
        lo_incl = start == trace_start_mono_ns and COV_OPENS_AT_TRACE in cov
        mine = [(s, n) for t, s, n in abs_writes if (t >= start if lo_incl else t > start) and t <= end]
        win = [n for t, _, n in abs_writes if cp['invoke_ns'] < t <= cp['complete_ns']]
        iv.update({'start_ns': start, 'coverage': cov})
        iv.update(_measure(mine, sizes))
        iv['in_checkpoint_window'] = {'writes': len(win), 'bytes_written': sum(win)}
        iv['measured'] = _measured(cp, measured_chunk_size, iv['distinct_bytes'])
        intervals.append(iv)
    report['intervals'] = intervals
    if not aligned:
        report['totals'] = UNKNOWN
        report['after_last_checkpoint'] = UNKNOWN
        return report
    known = [iv for iv in intervals if iv['writes'] != UNKNOWN]
    distinct = sum(iv['distinct_bytes'] for iv in known)
    per = {}
    for cs in sizes:
        ch = sum(iv['per_chunk'][str(cs)]['chunks'] for iv in known)
        per[str(cs)] = {'chunks': ch, 'would_upload_bytes': ch * cs, 'amplification': ratio(ch * cs, distinct)}
    mb = [iv['measured']['bytes'] for iv in known]
    m_bytes = sum(mb) if known and all(b != NOT_REPORTED for b in mb) else NOT_REPORTED
    report['totals'] = {
        'intervals_counted': len(known), 'intervals_unknown': len(intervals) - len(known),
        'writes': sum(iv['writes'] for iv in known),
        'bytes_written': sum(iv['bytes_written'] for iv in known),
        'distinct_bytes': distinct, 'per_chunk': per,
        'measured': {'label': MEASURED_LABEL, 'bytes': m_bytes,
                     'amplification': NOT_REPORTED if m_bytes == NOT_REPORTED else ratio(m_bytes, distinct)},
    }
    tail = [n for t, _, n in abs_writes if bound and t > bound[-1]] if bound else [n for _, _, n in abs_writes]
    report['after_last_checkpoint'] = {'writes': len(tail), 'bytes_written': sum(tail)}
    return report


# --- output ----------------------------------------------------------------

def _fmt(v):
    if isinstance(v, float):
        return '%.2fx' % v
    return str(v)


def _cell(pc):
    if pc == UNKNOWN:
        return UNKNOWN
    return '%d ch, %d B, %s' % (pc['chunks'], pc['would_upload_bytes'], _fmt(pc['amplification']))


def _secs(ns, start):
    if ns is None:
        return '-'
    if start is None:
        return 'mono %d ns' % ns
    return '%.3f s' % ((ns - start) / 1e9)


def render_markdown(rep):
    sizes = rep['chunk_sizes']
    start = rep['alignment']['trace_start_mono_ns']
    mcs = rep['measured_chunk_size']
    out = ['# Upload amplification replay', '',
           'A measurement: values only, no verdict. Amplification = would-upload / distinct bytes changed; '
           'would-upload = distinct chunks touched x chunk size. "not defined": no bytes changed. '
           'UNKNOWN: the trace\'s clock alignment is missing or the interval lies before the trace.', '',
           '- checkpoints: verb `%s`, volume `%s`, ok %d, not ok %d, open %d, history lines unparsed %d'
           % (rep['checkpoint_verb'], rep['volume'], rep['history']['ok_checkpoints'],
              rep['history']['not_ok_checkpoints'], rep['history']['open_invocations'],
              rep['history']['unparsed_lines']),
           '- trace start on the history clock: %s'
           % (UNKNOWN if start is None else '%d ns (%s)' % (start, rep['alignment'].get('source', 'given'))),
           '- interval boundary: the checkpoint\'s %s' % rep['boundary'],
           '- times are seconds since the trace start' if start is not None else '- times are history mono_ns']
    tr = rep.get('trace')
    if tr:
        c = tr['counts']
        out.append('- trace lines: %s; device %s; unparsed line numbers (first 20): %s'
                   % (', '.join('%s %d' % (k, c[k]) for k in ('lines',) + COUNT_KEYS),
                      tr.get('device') or ', '.join(tr.get('write_devices') or []) or '-',
                      tr.get('unparsed_lines', [])[:20] or '-'))
    out += ['', '## Intervals', '',
            '| # | checkpoint | from | to | coverage | writes | bytes written | distinct bytes | '
            'writes in the checkpoint window | not-ok attempts | %s (%s) | measured amplification |'
            % (MEASURED_LABEL, size_label(mcs)),
            '|---|---|---|---|---|---|---|---|---|---|---|---|']
    for iv in rep['intervals']:
        w = iv['in_checkpoint_window']
        win = UNKNOWN if w == UNKNOWN else '%d (%d B)' % (w['writes'], w['bytes_written'])
        m = iv['measured']
        meas = m['bytes'] if m['bytes'] == NOT_REPORTED else '%d x %s = %d B' % (
            m['uploaded_chunks'], size_label(mcs), m['bytes'])
        out.append('| %d | %s | %s | %s | %s | %s | %s | %s | %s | %d | %s | %s |' % (
            iv['index'], iv['checkpoint']['name'], _secs(iv['start_ns'], start), _secs(iv['end_ns'], start),
            '; '.join(iv['coverage']) or 'full', iv['writes'], iv['bytes_written'], iv['distinct_bytes'], win,
            iv['not_ok_checkpoints'], meas, _fmt(m['amplification'])))
    t = rep['totals']
    if t == UNKNOWN:
        out.append('| total | | | | | %s | %s | %s | | | | |' % (UNKNOWN, UNKNOWN, UNKNOWN))
    else:
        out.append('| total (%d intervals, %d unknown) | | | | | %d | %d | %d | | | %s | %s |' % (
            t['intervals_counted'], t['intervals_unknown'], t['writes'], t['bytes_written'], t['distinct_bytes'],
            t['measured']['bytes'], _fmt(t['measured']['amplification'])))
    out += ['', '## Replay by chunk size (chunks touched, would-upload bytes, amplification)', '',
            '| # | checkpoint | distinct bytes | ' + ' | '.join(size_label(cs) for cs in sizes) + ' |',
            '|---|---|---|' + '---|' * len(sizes)]
    for iv in rep['intervals']:
        pcs = [UNKNOWN if iv['per_chunk'] == UNKNOWN else _cell(iv['per_chunk'][str(cs)]) for cs in sizes]
        out.append('| %d | %s | %s | %s |' % (iv['index'], iv['checkpoint']['name'], iv['distinct_bytes'],
                                             ' | '.join(pcs)))
    if t == UNKNOWN:
        out.append('| total | | %s | %s |' % (UNKNOWN, ' | '.join([UNKNOWN] * len(sizes))))
    else:
        out.append('| total | | %d | %s |' % (t['distinct_bytes'],
                                             ' | '.join(_cell(t['per_chunk'][str(cs)]) for cs in sizes)))
    wh = rep['trace_whole']
    out.append('| whole trace (no intervals) | | %d | %s |' % (
        wh['distinct_bytes'], ' | '.join(_cell(wh['per_chunk'][str(cs)]) for cs in sizes)))
    a = rep['after_last_checkpoint']
    out += ['', 'Writes after the last ok checkpoint (in no interval): %s' % (
        a if a == UNKNOWN else '%d (%d B)' % (a['writes'], a['bytes_written'])),
        'Whole trace: %d writes, %d B written, %d B distinct.' % (wh['writes'], wh['bytes_written'],
                                                                   wh['distinct_bytes']), '']
    return '\n'.join(out)


def main(argv=None):
    ap = argparse.ArgumentParser(description='Offline upload-amplification replay of a blkparse write trace '
                                             'against the history\'s checkpoints (a measurement, no verdict).')
    ap.add_argument('--trace', required=True, help='blkparse default text output of the volume device')
    ap.add_argument('--history', required=True, help='the runner history.jsonl')
    g = ap.add_mutually_exclusive_group()
    g.add_argument('--trace-start-mono-ns', type=int, help='the trace start on the history\'s mono_ns clock')
    g.add_argument('--trace-start-wall-ns', type=int,
                   help='the trace start on the runner\'s wall clock (Unix ns), converted through the nearest '
                        'observation recording from_wall_ns and from_mono_ns')
    ap.add_argument('--verb', default='snapshot', help='the checkpoint verb in the history (default snapshot)')
    ap.add_argument('--volume', help='the volume, when the history has checkpoints on more than one')
    ap.add_argument('--device', help='the blkparse device (major,minor), when the trace holds more than one')
    ap.add_argument('--chunk-sizes', default='64K,256K,1M,4M', help='comma separated (default 64K,256K,1M,4M)')
    ap.add_argument('--measured-chunk-size', default='4M',
                    help='the product chunk size for the measured column (default 4M)')
    ap.add_argument('--boundary', choices=('invoke', 'complete'), default='invoke',
                    help='which end of a checkpoint closes its interval (default invoke)')
    ap.add_argument('--out-json', help='write the JSON report here')
    ap.add_argument('--out-md', help='write the markdown report here (default stdout)')
    a = ap.parse_args(argv)
    try:
        sizes = [parse_size(s) for s in a.chunk_sizes.split(',') if s.strip()]
        mcs = parse_size(a.measured_chunk_size)
        if not sizes:
            raise ValueError('no chunk sizes')
        with open(a.trace, encoding='utf-8', errors='replace') as f:
            trace = parse_trace(f, device=a.device)
        with open(a.history, encoding='utf-8') as f:
            hist_lines = f.read().splitlines()
        if a.device is None and len(trace['write_devices']) > 1:
            raise ValueError('completed writes on more than one device (%s): choose one with --device'
                             % ', '.join(trace['write_devices']))
        cps = read_checkpoints(hist_lines, verb=a.verb, volume=a.volume)
    except (OSError, ValueError) as e:
        print('bench_amplify: %s' % e, file=sys.stderr)
        return 2
    start, source = a.trace_start_mono_ns, 'given on the history clock'
    if a.trace_start_wall_ns is not None:
        start, seq = align_from_wall(hist_lines, a.trace_start_wall_ns)
        source = ('from the wall clock through observation seq %s' % seq) if seq is not None else \
            'no observation records both clocks'
    rep = replay(trace, cps, sizes, trace_start_mono_ns=start, boundary=a.boundary, measured_chunk_size=mcs)
    rep['alignment']['source'] = source if start is not None or a.trace_start_wall_ns is not None else 'not given'
    rep['trace'] = {'counts': trace['counts'], 'unparsed_lines': trace['unparsed_lines'],
                    'write_devices': trace['write_devices'], 'device': a.device,
                    'last_event_ns': trace['last_event_ns']}
    md = render_markdown(rep)
    if a.out_json:
        with open(a.out_json, 'w', encoding='utf-8') as f:
            json.dump(rep, f, indent=1, sort_keys=True)
            f.write('\n')
    if a.out_md:
        with open(a.out_md, 'w', encoding='utf-8') as f:
            f.write(md)
    else:
        sys.stdout.write(md)
    return 0


if __name__ == '__main__':
    sys.exit(main())
