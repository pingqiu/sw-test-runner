#!/usr/bin/env python3
"""X5 judge: store full (the filer row E5).

Reads the history alone (and, when given, the run's checkers JSON) and
answers PASS, FAIL or UNKNOWN for one run of scenarios/v3block/x5-store-full.yaml
with mode fill (the store is filled) or none (the twin: filled to half).

Rule: a capacity refusal is typed and retryable, on the write path and at
holder start; no restart loop.

  typed    an answer that carries a code of the outcomes table
           (packs/v3block/product/outcomes.json) for the cut (action cut or
           *, path ops chunk cut or *), whatever its class: remote_full is
           the holder's 503 (core/host/volume/chunk_control.go:459-460),
           classed unknown with its code. An answer with no code, a code
           not in the table, or a cut never answered is untyped.
  window   the judged window starts at the first of: a cut's answer with
           code remote_full; a store sample (resource_sample kind store)
           with writable_volumes 0. Free volume slots 0 alone does not start
           it (a writable volume still takes writes to its size limit, and
           a sample can be one interval old). Under mode none it starts at
           the answer of the first cut after the last fill.
  ok cut   an ok cut is judged by DUR and verify: the first verify of the
           volume after its answer is clean (checkers/product_block.py
           verify_result) and the checkers JSON's DUR is PASS.
  acked    a block an ok fill wrote (lba k x lba_stride, k < chunks; its
           content the fill's round tag, scripts/chunk_fill.py): the last
           ok fill's round, or the round of an unknown fill after it.

  record 1 each cut invoked after the window start and before the kill is
           typed or ok; at least four of them after the one that started
           the window.
  record 2 every read of an acknowledged block invoked after the window
           start and before the kill answers ok with the block's content
           (at least one); every verify of the volume after the window start
           is clean (at least one).
  record 3 the first ok kill of the volume's holder after the window
           start, then the first restart of the volume after it: ok (the
           start served) and its first cut after it typed or ok (an ok cut
           judged as above); or unknown with the exit code 75
           (exitWorkspaceRetry, cmd/blockvolume/process_exit.go:19), from
           the restart's own record or the holder_exit record of that pid,
           and the reason startup_probe_timeout from the holder_exit record
           (the holder's final exiting line). Every unit relaunch of the
           volume after the kill (unit_restart) follows an exit 75, and a
           holder_exit record of the pid it replaced, if any, names
           startup_probe_timeout.
  record 4 no restart loop by the shipped unit
           (deploy/systemd/sw-blockvolume.service at the product pin:
           StartLimitIntervalSec=600 :10, StartLimitBurst=10 :11,
           RestartSec=5s :77): a loop is more than StartLimitBurst unit
           relaunches launched at their due time (exit + RestartSec, within
           the runner's launch allowance UNIT_LAUNCH_ALLOWANCE_S of
           checkers/history_check.py) inside one StartLimitIntervalSec. Each
           relaunch record's launch timing is read by
           history_check.unit_timing. The holder's /status capacity field
           is an observation only; it decides nothing.

  FAIL     untyped_cut: a cut of record 1, or the first cut after a start
           that served, untyped; ok_cut_unreadable: an ok cut whose next
           verify has findings or with DUR FAIL; read_failed: a read of an
           acknowledged block not ok or with other content; verify_findings:
           a verify of the volume after the window start with findings (a
           verify an ok cut was judged by counts under ok_cut_unreadable);
           other_exit: the start's exit other than 75, or 75 with a reason
           other than startup_probe_timeout, or a relaunch after an exit
           other than 75 (or a recorded reason other than
           startup_probe_timeout); restart_loop: relaunches beyond the burst
           inside the interval.
  UNKNOWN  no cut answering remote_full and no store sample with no
           writable volume (the store did not fill: the cell did not run);
           a store sample gap above 2 x every (the sampler's recorded
           interval) between the first fill and the cell's last record (a
           sample whose writable_volumes was not read is no sample); the
           cell's last record later than X5_FULL_WINDOW_S after the first full
           answer (the filer's metadata stall about 16 min after the store
           fills, an environment fact); fewer than four cuts after the window
           start; no read of an acknowledged block or no verify after the
           window start; an ok cut with no verify after it, a verify not
           complete, or DUR not PASS or not given; no ok kill, no restart,
           or a restart refused or never answered; a start that neither
           served nor exited with a recorded code (an exit whose code was
           not recorded); exit 75 with no reason recorded; a relaunch
           record with no or an inconsistent launch timing, or a RestartSec
           other than the shipped unit's; relaunches beyond the burst only
           when the runner's late launches are counted. Mode none: a cut
           answering remote_full or a sample with no writable volume (the
           twin filled the store), a typed cut that is not ok, or a start
           that did not serve, or its first cut not ok (the twin did not
           pass).
  PASS     otherwise.

  x5_judge.py HISTORY --mode fill|none [--volume v001] [--checks CHECKS.json]
              [--json OUT]
"""
import argparse
import hashlib
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import history_check as hc   # noqa: E402  the record reader, verify's typed answer, the unit's launch timing

OUTCOMES = Path(__file__).resolve().parent.parent / 'packs' / 'v3block' / 'product' / 'outcomes.json'
CUT_PATH = 'ops chunk cut'
FULL_CODE = 'remote_full'           # core/host/volume/chunk_control.go:459-460
EXIT_RETRY = 75                     # cmd/blockvolume/process_exit.go:19 exitWorkspaceRetry
START_REASON = 'startup_probe_timeout'
# The shipped unit, deploy/systemd/sw-blockvolume.service at the product pin.
RESTART_SEC = 5                     # :77 RestartSec=5s
START_LIMIT_BURST = 10              # :11 StartLimitBurst=10
START_LIMIT_INTERVAL = 600          # :10 StartLimitIntervalSec=600 (seconds)
X5_FULL_WINDOW_S = 900              # the cell's window after the first full answer (product/bounds.json: unmeasured)
MORE_CUTS = 4                       # the cuts asked after the store filled (the cell's injection)
BLOCK = 4096
S = 10**9
SAMPLE_VERBS = ('resource_sample', 'resource_sampling_start', 'resource_sampling_end', 'step_skipped')

FAIL_RULES = ('untyped_cut', 'ok_cut_unreadable', 'read_failed', 'verify_findings', 'other_exit', 'restart_loop')
# The mutation test's switch: a rule named here records no FAIL. Empty in a run.
_MUTED = frozenset()


def cut_codes(path=OUTCOMES):
    """The codes the outcomes table has a row for on the cut."""
    with open(path, encoding='utf-8') as f:
        rows = json.load(f)['rows']
    return {r['code'] for r in rows if r.get('action') in ('cut', '*') and r.get('path') in (CUT_PATH, '*')}


def block_sha(vol, rnd, lba):
    t = ('%s|%s|%d|' % (vol, rnd, lba)).encode()
    return hashlib.sha256((t * (BLOCK // len(t) + 1))[:BLOCK]).hexdigest()


def _res(r):
    return (r or {}).get('result') or {}


def _vol_of(inv):
    return inv.get('volume') or (inv.get('args') or {}).get('volume') or ''


def _ops(recs, verb, volume):
    return [(i, c) for i, c in hc.operations(recs) if i.get('verb') == verb and _vol_of(i) == volume]


def _obs(recs, verb, volume=None):
    return [r for r in recs if r['kind'] == 'observe' and r.get('verb') == verb
            and (volume is None or r.get('volume') == volume or _res(r).get('volume') == volume)]


def _writable(r):
    w = _res(r).get('writable_volumes')
    return w if isinstance(w, int) and not isinstance(w, bool) else None


def answer(comp, codes):
    """('ok' | 'typed' | 'untyped', the code or why)."""
    if comp is None:
        return 'untyped', 'never answered'
    o, code = comp.get('outcome'), _res(comp).get('code')
    if o == 'ok':
        return 'ok', None
    if not code:
        return 'untyped', '%s with no code (%s)' % (o, _res(comp).get('detail') or 'no detail')
    if code not in codes:
        return 'untyped', '%s with code %r, not in the outcomes table for the cut' % (o, code)
    return 'typed', code


def _fail(out, rule, msg):
    if rule not in _MUTED:
        out['fail'].append('%s: %s' % (rule, msg))


def _verify_after(recs, volume, seq):
    v = [r for r in _obs(recs, 'verify', volume) if r['seq'] > seq]
    return v[0] if v else None


def _judge_ok_cut(out, recs, volume, comp, checks, what):
    U = out['unknown'].append
    v = _verify_after(recs, volume, comp['seq'])
    if v is None:
        U('%s (seq %d) answered ok and no verify of %s follows it' % (what, comp['seq'], volume))
    else:
        state, why = hc.PRODUCT.verify_result(v)
        out['ok_cut_verifies'].append(v['seq'])
        if state == 'findings':
            _fail(out, 'ok_cut_unreadable', '%s (seq %d) answered ok; the next verify (seq %d) has findings: %s' % (what, comp['seq'], v['seq'], why))
        elif state != 'clean':
            U('%s (seq %d) answered ok; the next verify (seq %d) is not evidence: %s' % (what, comp['seq'], v['seq'], why))
    dur = (checks or {}).get('DUR') if isinstance(checks, dict) else None
    if not isinstance(dur, dict):
        U('%s (seq %d) answered ok and no checkers result shows DUR' % (what, comp['seq']))
    elif dur.get('verdict') == 'FAIL':
        _fail(out, 'ok_cut_unreadable', '%s (seq %d) answered ok and DUR FAILs: %s' % (what, comp['seq'], '; '.join(map(str, (dur.get('findings') or [])[:3]))))
    elif dur.get('verdict') != 'PASS':
        U('%s (seq %d) answered ok and DUR is %s' % (what, comp['seq'], dur.get('verdict')))


def _acked(fills, volume, lba, before_seq):
    """The rounds a read of lba invoked at before_seq may return, or None
    when no ok fill acknowledged lba."""
    rounds = None
    for inv, comp in fills:
        if inv['seq'] >= before_seq:
            break
        a = inv.get('args') or {}
        stride, chunks = a.get('lba_stride'), a.get('chunks')
        if not (isinstance(stride, int) and isinstance(chunks, int)) or stride <= 0 or lba % stride or lba // stride >= chunks:
            continue
        o = (comp or {}).get('outcome')
        if o == 'ok':
            rounds = [a.get('round')]
        elif rounds is not None:
            rounds.append(a.get('round'))
    return rounds


def judge(recs, mode, volume='v001', checks=None, codes=None):
    if mode not in ('fill', 'none'):
        raise ValueError('mode must be fill or none')
    codes = cut_codes() if codes is None else codes
    out = {'verdict': None, 'mode': mode, 'volume': volume, 'fail': [], 'unknown': [], 'window': None, 'cuts': [],
           'start': None, 'relaunches': 0, 'max_sample_gap_s': None, 'ok_cut_verifies': []}
    U = out['unknown'].append
    cuts = _ops(recs, 'cut', volume)
    fills = _ops(recs, 'fill', volume)
    samples = [r for r in _obs(recs, 'resource_sample') if _res(r).get('kind') == 'store']
    kills = [(i, c) for i, c in hc.operations(recs) if i.get('verb') == 'kill' and (i.get('args') or {}).get('volume') == volume]
    full_cut = next((c for _, c in sorted(((i, c) for i, c in cuts if c), key=lambda x: x[1]['seq'])
                     if c.get('outcome') != 'ok' and _res(c).get('code') == FULL_CODE), None)
    empty = next((r for r in samples if _writable(r) == 0), None)

    # The window.
    if mode == 'fill':
        starts = [x for x in (full_cut, empty) if x is not None]
        if not starts:
            U('the store did not fill: no cut answered %s and no store sample shows no writable volume (the cell did not run)' % FULL_CODE)
            return _verdict(out)
        w = min(starts, key=lambda r: r['seq'])
        out['window'] = {'seq': w['seq'], 'mono_ns': w['mono_ns'], 'by': 'cut' if w is full_cut else 'sample'}
    else:
        if full_cut is not None or empty is not None:
            U('the twin filled the store: %s' % ('a cut answered %s (seq %d)' % (FULL_CODE, full_cut['seq']) if full_cut
                                                  else 'a store sample shows no writable volume (seq %d)' % empty['seq']))
        done_fills = [c for _, c in fills if c]
        if not done_fills:
            U('the twin has no fill')
            return _verdict(out)
        first = next(((i, c) for i, c in cuts if i['seq'] > done_fills[-1]['seq'] and c), None)
        if first is None:
            U('the twin has no answered cut after its fill')
            return _verdict(out)
        out['window'] = {'seq': first[1]['seq'], 'mono_ns': first[1]['mono_ns'], 'by': 'twin fill'}
    w_seq, t0 = out['window']['seq'], out['window']['mono_ns']
    kill = next(((i, c) for i, c in kills if i['seq'] > w_seq), None)
    k_seq = kill[0]['seq'] if kill else float('inf')

    # Record 1: the cuts after the window start, before the kill.
    # (the cut whose answer started the window is judged with them)
    judged = [(i, c) for i, c in cuts if i['seq'] < k_seq and (i['seq'] > w_seq or (c or {}).get('seq') == w_seq)]
    more = [x for x in judged if (x[1] or {}).get('seq') != w_seq]
    if len(more) < MORE_CUTS:
        U('%d cut(s) after the window start, not the four the cell asks' % len(more))
    for inv, comp in judged:
        kind, why = answer(comp, codes)
        out['cuts'].append({'seq': inv['seq'], 'answer': kind, 'code': why if kind == 'typed' else None})
        if kind == 'untyped':
            _fail(out, 'untyped_cut', 'the cut invoked at seq %d after the store filled answered untyped: %s' % (inv['seq'], why))
        elif kind == 'ok':
            _judge_ok_cut(out, recs, volume, comp, checks, 'the cut invoked at seq %d' % inv['seq'])
        elif mode == 'none':
            U('the twin did not pass: the cut invoked at seq %d answered %s, not ok' % (inv['seq'], why))

    # Record 2: reads of acknowledged blocks, and the verify.
    nreads = 0
    for inv, comp in _ops(recs, 'read', volume):
        if not (w_seq < inv['seq'] < k_seq):
            continue
        lba = (inv.get('args') or {}).get('lba')
        rounds = _acked(fills, volume, lba, inv['seq']) if isinstance(lba, int) else None
        if not rounds:
            continue
        nreads += 1
        if comp is None or comp.get('outcome') != 'ok':
            _fail(out, 'read_failed', 'the read of acknowledged lba %s (seq %d) answered %s (%s)' % (
                lba, inv['seq'], (comp or {}).get('outcome', 'nothing'), _res(comp).get('detail') or _res(comp).get('code') or 'no detail'))
        elif _res(comp).get('sha256') not in {block_sha(volume, r, lba) for r in rounds}:
            _fail(out, 'read_failed', 'the read of acknowledged lba %s (seq %d) returned content of no round of %s' % (lba, inv['seq'], rounds))
    if not nreads:
        U('no read of an acknowledged block after the window start')

    # Record 3: the start after the kill.
    _record3(out, recs, volume, kill, cuts, codes, checks, mode)

    # Record 2's verify: every verify after the window start, those an ok
    # cut was judged by already counted there.
    verifies = [r for r in _obs(recs, 'verify', volume) if r['seq'] > w_seq]
    if not verifies:
        U('no verify of %s after the window start' % volume)
    for v in verifies:
        if v['seq'] in out['ok_cut_verifies']:
            continue
        state, why = hc.PRODUCT.verify_result(v)
        if state == 'findings':
            _fail(out, 'verify_findings', 'the verify of %s at seq %d has findings: %s' % (volume, v['seq'], why))
        elif state != 'clean':
            U('the verify of %s at seq %d is not evidence: %s' % (volume, v['seq'], why))

    # Record 4: the unit's relaunches.
    if kill is not None:
        _record4(out, recs, volume, kill[0]['seq'])

    # Coverage: the samples and the window after the first full answer.
    cell = [r for r in recs if r['kind'] in ('invoke', 'complete', 'observe') and r.get('verb') not in SAMPLE_VERBS]
    begin = fills[0][0]['mono_ns'] if fills else t0
    end = max(r['mono_ns'] for r in cell) if cell else t0
    _gaps(out, recs, samples, begin, end)
    if mode == 'fill' and end - t0 > X5_FULL_WINDOW_S * S:
        U('the cell ended %.0f s after the first full answer, past the %d s (15 min) window: the filer metadata stall after a full '
          'store is the environment\'s, not judged' % ((end - t0) / S, X5_FULL_WINDOW_S))
    return _verdict(out)


def _record3(out, recs, volume, kill, cuts, codes, checks, mode):
    U = out['unknown'].append
    if kill is None:
        U('no ok kill of %s\'s holder after the window start: the start half did not run' % volume)
        return
    kinv, kcomp = kill
    if (kcomp or {}).get('outcome') != 'ok':
        U('the kill of %s\'s holder (seq %d) answered %s, not ok' % (volume, kinv['seq'], (kcomp or {}).get('outcome', 'nothing')))
        return
    rs = [(i, c) for i, c in hc.operations(recs) if i.get('verb') == 'restart' and (i.get('args') or {}).get('volume') == volume
          and i['seq'] > kcomp['seq']]
    if not rs:
        U('no restart of %s after the kill' % volume)
        return
    rinv, rcomp = rs[0]
    st = out['start'] = {'seq': rinv['seq'], 'outcome': (rcomp or {}).get('outcome')}
    if rcomp is None:
        U('the restart of %s (seq %d) never answered' % (volume, rinv['seq']))
        return
    o = rcomp.get('outcome')
    if o == 'refused':
        U('the restart of %s (seq %d) was refused (%s): nothing started' % (volume, rinv['seq'], _res(rcomp).get('detail')))
        return
    if o == 'ok':
        nxt = next(((i, c) for i, c in cuts if i['seq'] > rcomp['seq']), None)
        if nxt is None:
            U('the start served (seq %d) and no cut follows it' % rcomp['seq'])
            return
        kind, why = answer(nxt[1], codes)
        st['next_cut'] = {'seq': nxt[0]['seq'], 'answer': kind, 'code': why if kind == 'typed' else None}
        if kind == 'untyped':
            _fail(out, 'untyped_cut', 'the first cut after the start that served (seq %d) answered untyped: %s' % (nxt[0]['seq'], why))
        elif kind == 'ok':
            _judge_ok_cut(out, recs, volume, nxt[1], checks, 'the first cut after the start (seq %d)' % nxt[0]['seq'])
        elif mode == 'none':
            U('the twin did not pass: the first cut after the start answered %s, not ok' % why)
        return
    # unknown: the start did not serve; its exit.
    pid = str(_res(rcomp).get('pid', ''))
    exits = [r for r in _obs(recs, 'holder_exit', volume) if r['seq'] > rcomp['seq'] and str(_res(r).get('pid', '')) == pid]
    ex = _res(exits[0]) if exits else {}
    status = _res(rcomp).get('exit_status')
    if not isinstance(status, int):
        status = ex.get('exit_status')
    st.update(pid=pid, exit_status=status, reason=ex.get('reason'))
    if not isinstance(status, int) or isinstance(status, bool):
        if ex.get('still_running'):
            U('the start (seq %d) neither served nor exited: pid %s still running at the exit record (seq %d)' % (rinv['seq'], pid, exits[0]['seq']))
        else:
            U('the start (seq %d) did not serve and its exit code was not recorded (%s)' % (rinv['seq'], ex.get('detail') or _res(rcomp).get('detail')))
        return
    if status != EXIT_RETRY:
        _fail(out, 'other_exit', 'the start (seq %d) exited %d, not %d %s' % (rinv['seq'], status, EXIT_RETRY, START_REASON))
        return
    reason = ex.get('reason')
    if reason is None:
        U('the start (seq %d) exited %d and no reason is recorded for pid %s' % (rinv['seq'], status, pid))
        return
    if reason != START_REASON:
        _fail(out, 'other_exit', 'the start (seq %d) exited %d with reason %s, not %s' % (rinv['seq'], status, reason, START_REASON))
        return
    if mode == 'none':
        U('the twin did not pass: the start exited %d %s, it did not serve' % (status, reason))


def _record4(out, recs, volume, after):
    U = out['unknown'].append
    rl = [r for r in _obs(recs, 'unit_restart') if r['seq'] > after and _res(r).get('volume') == volume]
    out['relaunches'] = len(rl)
    allowance = hc.UNIT_LAUNCH_ALLOWANCE_S * S
    on_time, late = [], []
    for r in rl:
        res = _res(r)
        status = res.get('exit_status')
        if status != EXIT_RETRY:
            _fail(out, 'other_exit', 'the unit relaunched %s (seq %d) after an exit of status %s, not %d' % (volume, r['seq'], status, EXIT_RETRY))
        old = str(res.get('old_pid', ''))
        why = next((_res(x).get('reason') for x in _obs(recs, 'holder_exit', volume) if str(_res(x).get('pid', '')) == old
                    and _res(x).get('reason') is not None), None)
        if why is not None and why != START_REASON:
            _fail(out, 'other_exit', 'pid %s, relaunched at seq %d, exited with reason %s, not %s' % (old, r['seq'], why, START_REASON))
        timing, bad = hc.unit_timing(r)
        if timing is None:
            U('the relaunch at seq %d: %s' % (r['seq'], bad or 'no launch timing (exit_ts, due_ts, launch_ts) recorded'))
            continue
        if res.get('restart_sec') != RESTART_SEC:
            U('the relaunch at seq %d: the emulated unit read RestartSec %s, not the shipped unit\'s %d s' % (r['seq'], res.get('restart_sec'), RESTART_SEC))
            continue
        _, due, launch = timing
        (late if launch - due > allowance else on_time).append(launch)

    def loop(ts):
        ts = sorted(ts)
        return max((sum(1 for u in ts if t <= u <= t + START_LIMIT_INTERVAL * S) for t in ts), default=0)

    n = loop(on_time)
    if n > START_LIMIT_BURST:
        _fail(out, 'restart_loop', '%d relaunches of %s at the RestartSec cadence inside %d s, beyond the unit\'s StartLimitBurst %d' % (
            n, volume, START_LIMIT_INTERVAL, START_LIMIT_BURST))
    elif late and loop(on_time + late) > START_LIMIT_BURST:
        U('%d relaunches of %s inside %d s beyond the burst %d only with %d launched late by the runner' % (
            loop(on_time + late), volume, START_LIMIT_INTERVAL, START_LIMIT_BURST, len(late)))


def _gaps(out, recs, samples, begin, end):
    U = out['unknown'].append
    every = {_res(r).get('interval_seconds') for r in _obs(recs, 'resource_sampling_start')}
    if len(every) != 1 or not isinstance(next(iter(every)), int):
        U('the capacity sampling interval is not one recorded value (%s)' % sorted(map(str, every)))
        return
    every = next(iter(every))
    ts = sorted(r['mono_ns'] for r in samples if _writable(r) is not None and begin <= r['mono_ns'] <= end)
    if not ts:
        U('no store sample read between the fill and the cell\'s end')
        return
    pts = [begin] + ts + [end]
    gap = max(b - a for a, b in zip(pts, pts[1:]))
    out['max_sample_gap_s'] = gap / S
    if gap > 2 * every * S:
        U('a store sample gap of %.1f s, above 2 x every (%d s)' % (gap / S, every))


def _verdict(out):
    out['verdict'] = 'FAIL' if out['fail'] else 'UNKNOWN' if out['unknown'] else 'PASS'
    return out


def read_checks(path):
    if not path:
        return None
    try:
        with open(path, encoding='utf-8') as f:
            return json.load(f)
    except (OSError, ValueError):
        return None


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument('history')
    ap.add_argument('--mode', required=True, choices=['fill', 'none'])
    ap.add_argument('--volume', default='v001')
    ap.add_argument('--checks')
    ap.add_argument('--json')
    a = ap.parse_args(argv)
    with open(a.history, encoding='utf-8') as f:
        lines = f.read().splitlines()
    try:
        recs = hc.read_history(lines)
    except hc.Malformed as e:
        j = {'verdict': 'UNKNOWN', 'mode': a.mode, 'fail': [], 'unknown': ['history unreadable: %s' % e]}
    else:
        if not recs or recs[-1]['kind'] != 'end':
            j = {'verdict': 'UNKNOWN', 'mode': a.mode, 'fail': [], 'unknown': ['the history has no end record: incomplete evidence']}
        else:
            j = judge(recs, a.mode, a.volume, read_checks(a.checks))
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump(j, f, indent=1)
    sys.stdout.write('X5 %s %s: window %s, cuts %d, start %s, relaunches %s, max sample gap %s s\n' % (
        a.mode, j['verdict'], j.get('window'), len(j.get('cuts') or []), j.get('start'), j.get('relaunches'), j.get('max_sample_gap_s')))
    for r in j['fail']:
        sys.stdout.write('  FAIL: %s\n' % r)
    for r in j['unknown']:
        sys.stdout.write('  UNKNOWN: %s\n' % r)
    return 0 if j['verdict'] == 'PASS' else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
