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
           the launch wrapper's exit file: the restart's own record or the
           holder_exit record of that pid. The exit code decides, whatever
           the reason (the product exits 75 with assignment_timeout or
           lease_expired, among others). The reason, from the holder's
           final exiting line (holder_exit), is an observation: recorded in
           the output (start, cycles, notes), never a FAIL or an UNKNOWN,
           and none recorded is no UNKNOWN. Every unit relaunch of the
           volume after the kill (unit_restart) up to the start limit
           (record 4) follows an exit 75, by its exit code alone.
  record 4 no restart loop by the shipped unit
           (deploy/systemd/sw-blockvolume.service:
           StartLimitIntervalSec=600 :10, StartLimitBurst=10 :11,
           RestartSec=5s :79): a loop is the unit's start limit reached,
           StartLimitBurst starts (the start after the kill and the unit's
           relaunches) inside one StartLimitIntervalSec. A relaunch counts
           at its launch time when launched at its due time (exit +
           RestartSec, within the runner's launch allowance
           UNIT_LAUNCH_ALLOWANCE_S of checkers/history_check.py; each
           relaunch record's launch timing read by
           history_check.unit_timing). Relaunches after the start that
           reached the limit are the runner's unit emulation past the
           unit's limit: not judged, and named in the notes as an
           emulation deviation with the time the limit was reached. The
           watch covers the unit's interval: after a start that exited 75
           and no limit reached, the last healthy look after the kill is at
           least StartLimitIntervalSec after the last start (the limit
           counts any window), unless a healthy look after the last start
           shows the holder served. Each start's and exit's time (seconds
           after the kill) is in the output (cycles), so the verdict shows
           the cadence. The holder's /status capacity field is an
           observation only; it decides nothing.
  build    the run header's product_sha and runner_sha are recorded in the
           output (build); they decide nothing.

  FAIL     untyped_cut: a cut of record 1, or the first cut after a start
           that served, untyped; ok_cut_unreadable: an ok cut whose next
           verify has findings or with DUR FAIL; read_failed: a read of an
           acknowledged block not ok or with other content; verify_findings:
           a verify of the volume after the window start with findings (a
           verify an ok cut was judged by counts under ok_cut_unreadable);
           other_exit: the start's exit code other than 75, or a judged
           relaunch after an exit code other than 75; restart_loop: the
           unit's start limit reached at the RestartSec cadence inside its
           interval.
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
           not recorded); a judged relaunch record with no or an
           inconsistent launch timing, or a RestartSec other than the
           shipped unit's; the start limit reached only when the runner's
           late launches are counted (a runner defect, never the
           product's FAIL); a start that exited 75 with the watch
           short of the unit's interval (above). Mode none: a cut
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
# The shipped unit, deploy/systemd/sw-blockvolume.service.
RESTART_SEC = 5                     # :79 RestartSec=5s
START_LIMIT_BURST = 10              # :11 StartLimitBurst=10
START_LIMIT_INTERVAL = 600          # :10 StartLimitIntervalSec=600 (seconds)
X5_FULL_WINDOW_S = 900              # the cell's window after the first full answer (product/bounds.json: unmeasured)
MORE_CUTS = 4                       # the cuts asked after the store filled (the cell's injection)
BLOCK = 4096
S = 10**9
SAMPLE_VERBS = ('resource_sample', 'resource_sampling_start', 'resource_sampling_end', 'step_skipped')
# The runner's own tally of the answers (declared/tally.go), written when the
# run ends, after the cell's last sampler stopped: not a step of the cell.
RUN_END_VERBS = ('answer_counts',)

FAIL_RULES = ('untyped_cut', 'ok_cut_unreadable', 'read_failed', 'verify_findings', 'other_exit', 'restart_loop', 'cut_handles_bound')
# The product's manual cut handles: at most four per volume, each held until
# its cut's end + the cut's window (timeout_seconds, else 5 min) + 5 s, with
# no eviction (core/host/volume/manual_cut.go:12-13, 59-61, 75;
# INV-CUT-HANDLE-LIFETIME-001). A cut refused cut_busy handles_full is
# judged against them: fewer than four earlier admitted cuts (any answer
# but cut_busy) of the same, provably unchanged, holder incarnation that may
# still hold a handle is a FAIL (refused inside the bound); four or more is
# UNKNOWN (the cell paced its cuts wrong).
HANDLES_MAX = 4
HANDLE_GRACE_S = 5
HANDLE_WINDOW_DEFAULT_S = 300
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


def _build(recs):
    """The builds of record from the run header (none when absent)."""
    res = _res(next((r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'run_header'), None))
    return {'product_sha': res.get('product_sha') or None, 'runner_sha': res.get('runner_sha') or None}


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
    elif dur.get('verdict') == 'FAIL' and dur.get('fail_kind') == 'coverage':
        U('%s (seq %d) answered ok and DUR judged nothing (coverage: %s)' % (what, comp['seq'], '; '.join(map(str, (dur.get('findings') or [])[:2]))))
    elif dur.get('verdict') == 'FAIL':
        _fail(out, 'ok_cut_unreadable', '%s (seq %d) answered ok and DUR FAILs: %s' % (what, comp['seq'], '; '.join(map(str, (dur.get('findings') or [])[:3]))))
    elif dur.get('verdict') != 'PASS':
        U('%s (seq %d) answered ok and DUR is %s' % (what, comp['seq'], dur.get('verdict')))


def handles_full(comp):
    """A cut refused for the handle bound (code cut_busy, its answer's
    detail naming handles_full)."""
    r = _res(comp)
    return comp is not None and comp.get('outcome') != 'ok' and r.get('code') == 'cut_busy' and 'handles_full' in str(r.get('detail') or '')


def live_handles(recs, volume, cuts, inv):
    """The seqs of the earlier cuts of the volume's current holder
    incarnation that may still hold a handle when the cut invoked at inv
    was decided. Every admitted cut holds its handle to its end + window +
    grace whatever its answer (remote_full and the other refusals
    included); only an admission refusal (cut_busy) holds none, and a cut
    never answered may hold one still. The incarnation changes only on a
    proven change: a kill or restart answered ok before inv was invoked. A
    refused, unknown or unanswered one, or one answered after inv, proves
    no smaller count."""
    since = max((c['mono_ns'] for i, c in hc.operations(recs)
                 if c is not None and c.get('outcome') == 'ok' and c['mono_ns'] < inv['mono_ns']
                 and i.get('verb') in ('kill', 'restart')
                 and (_vol_of(i) == volume or (i.get('args') or {}).get('volume') == volume)), default=-1)
    live = []
    for i, c in cuts:
        if i['seq'] >= inv['seq'] or i['mono_ns'] <= since:
            continue
        if c is not None and c.get('outcome') != 'ok' and _res(c).get('code') == 'cut_busy':
            continue
        w = (i.get('args') or {}).get('timeout_seconds')
        w = w if isinstance(w, int) and not isinstance(w, bool) and w > 0 else HANDLE_WINDOW_DEFAULT_S
        if c is None or c['mono_ns'] + (w + HANDLE_GRACE_S) * S >= inv['mono_ns']:
            live.append(i['seq'])
    return live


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
    out = {'verdict': None, 'mode': mode, 'volume': volume, 'fail': [], 'unknown': [], 'notes': [], 'build': _build(recs),
           'window': None, 'cuts': [], 'start': None, 'relaunches': 0, 'cycles': [], 'max_sample_gap_s': None, 'ok_cut_verifies': []}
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
        if handles_full(comp):
            live = live_handles(recs, volume, cuts, inv)
            out['cuts'].append({'seq': inv['seq'], 'answer': 'handles_full', 'live_handles': live})
            if len(live) < HANDLES_MAX:
                _fail(out, 'cut_handles_bound', 'the cut invoked at seq %d answered handles_full with %d earlier cut(s) of this holder incarnation '
                      'inside their handle lifetime (seq %s), fewer than %d: refused inside the bound' % (inv['seq'], len(live), live, HANDLES_MAX))
            else:
                U('the cut invoked at seq %d answered handles_full with %d earlier cuts of this holder incarnation inside their handle '
                  'lifetime (seq %s): the cell paced its cuts wrong, not judged' % (inv['seq'], len(live), live))
            continue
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
    first = _record3(out, recs, volume, kill, cuts, codes, checks, mode)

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
        _record4(out, recs, volume, kill[0], first)

    # Coverage: the samples and the window after the first full answer.
    cell = [r for r in recs if r['kind'] in ('invoke', 'complete', 'observe') and r.get('verb') not in SAMPLE_VERBS + RUN_END_VERBS]
    begin = fills[0][0]['mono_ns'] if fills else t0
    end = max(r['mono_ns'] for r in cell) if cell else t0
    _gaps(out, recs, samples, begin, end)
    if mode == 'fill' and end - t0 > X5_FULL_WINDOW_S * S:
        U('the cell ended %.0f s after the first full answer, past the %d s (15 min) window: the filer metadata stall after a full '
          'store is the environment\'s, not judged' % ((end - t0) / S, X5_FULL_WINDOW_S))
    return _verdict(out)


def _record3(out, recs, volume, kill, cuts, codes, checks, mode):
    """Judge the start after the kill; return it for record 4 (None when
    nothing started): its time, pid, exit code and reason."""
    U = out['unknown'].append
    if kill is None:
        U('no ok kill of %s\'s holder after the window start: the start half did not run' % volume)
        return None
    kinv, kcomp = kill
    if (kcomp or {}).get('outcome') != 'ok':
        U('the kill of %s\'s holder (seq %d) answered %s, not ok' % (volume, kinv['seq'], (kcomp or {}).get('outcome', 'nothing')))
        return None
    rs = [(i, c) for i, c in hc.operations(recs) if i.get('verb') == 'restart' and (i.get('args') or {}).get('volume') == volume
          and i['seq'] > kcomp['seq']]
    if not rs:
        U('no restart of %s after the kill' % volume)
        return None
    rinv, rcomp = rs[0]
    st = out['start'] = {'seq': rinv['seq'], 'outcome': (rcomp or {}).get('outcome')}
    if rcomp is None:
        U('the restart of %s (seq %d) never answered' % (volume, rinv['seq']))
        return None
    o = rcomp.get('outcome')
    if o == 'refused':
        U('the restart of %s (seq %d) was refused (%s): nothing started' % (volume, rinv['seq'], _res(rcomp).get('detail')))
        return None
    pid = str(_res(rcomp).get('pid', ''))
    first = {'start_ns': rinv['mono_ns'], 'pid': pid, 'exit_status': None, 'reason': None, 'exited_retry': False}
    if o == 'ok':
        st['pid'] = pid
        nxt = next(((i, c) for i, c in cuts if i['seq'] > rcomp['seq']), None)
        if nxt is None:
            U('the start served (seq %d) and no cut follows it' % rcomp['seq'])
            return first
        kind, why = answer(nxt[1], codes)
        st['next_cut'] = {'seq': nxt[0]['seq'], 'answer': kind, 'code': why if kind == 'typed' else None}
        if kind == 'untyped':
            _fail(out, 'untyped_cut', 'the first cut after the start that served (seq %d) answered untyped: %s' % (nxt[0]['seq'], why))
        elif kind == 'ok':
            _judge_ok_cut(out, recs, volume, nxt[1], checks, 'the first cut after the start (seq %d)' % nxt[0]['seq'])
        elif mode == 'none':
            U('the twin did not pass: the first cut after the start answered %s, not ok' % why)
        return first
    # unknown: the start did not serve; its exit code decides, its reason is noted.
    exits = [r for r in _obs(recs, 'holder_exit', volume) if r['seq'] > rcomp['seq'] and str(_res(r).get('pid', '')) == pid]
    ex = _res(exits[0]) if exits else {}
    status = _res(rcomp).get('exit_status')
    if not isinstance(status, int):
        status = ex.get('exit_status')
    reason = ex.get('reason')
    st.update(pid=pid, exit_status=status, reason=reason)
    first.update(exit_status=status, reason=reason)
    if not isinstance(status, int) or isinstance(status, bool):
        if ex.get('still_running'):
            U('the start (seq %d) neither served nor exited: pid %s still running at the exit record (seq %d)' % (rinv['seq'], pid, exits[0]['seq']))
        else:
            U('the start (seq %d) did not serve and its exit code was not recorded (%s)' % (rinv['seq'], ex.get('detail') or _res(rcomp).get('detail')))
        return first
    out['notes'].append('the start (seq %d) exited %d, reason %s (the holder\'s final exiting line: recorded, not judged)' % (
        rinv['seq'], status, reason if reason is not None else 'none recorded (%s)' % (ex.get('log_detail') or ex.get('detail') or 'no exit record')))
    if status != EXIT_RETRY:
        _fail(out, 'other_exit', 'the start (seq %d) exited %d, not %d' % (rinv['seq'], status, EXIT_RETRY))
        return first
    first['exited_retry'] = True
    if mode == 'none':
        U('the twin did not pass: the start exited %d, it did not serve' % status)
    return first


def _limit(ts):
    """The time of the start that reached the unit's start limit
    (StartLimitBurst starts inside StartLimitIntervalSec), or None."""
    ts = sorted(ts)
    for j in range(START_LIMIT_BURST - 1, len(ts)):
        if ts[j] - ts[j - START_LIMIT_BURST + 1] <= START_LIMIT_INTERVAL * S:
            return ts[j]
    return None


def _record4(out, recs, volume, kinv, first):
    U = out['unknown'].append
    k_ns = kinv['mono_ns']
    rl = [r for r in _obs(recs, 'unit_restart') if r['seq'] > kinv['seq'] and _res(r).get('volume') == volume]
    out['relaunches'] = len(rl)
    allowance = hc.UNIT_LAUNCH_ALLOWANCE_S * S
    exits = _obs(recs, 'holder_exit', volume)

    def reason_of(pid):
        return next((_res(x).get('reason') for x in exits if str(_res(x).get('pid', '')) == pid and _res(x).get('reason') is not None), None)

    def rel(ns):
        return None if ns is None else round((ns - k_ns) / S, 3)

    # Each relaunch placed in time: its launch when its timing is whole, else its record.
    placed = []
    for r in rl:
        res = _res(r)
        timing, bad = hc.unit_timing(r)
        p = {'r': r, 't': r['mono_ns'], 'launch': None, 'exit': None, 'bad': None, 'on_time': False}
        if timing is None:
            p['bad'] = bad or 'no launch timing (exit_ts, due_ts, launch_ts) recorded'
        else:
            ex, due, launch = timing
            p.update(t=launch, launch=launch, exit=ex)
            if res.get('restart_sec') != RESTART_SEC:
                p['bad'] = 'the emulated unit read RestartSec %s, not the shipped unit\'s %d s' % (res.get('restart_sec'), RESTART_SEC)
            else:
                p['on_time'] = launch - due <= allowance
        placed.append(p)
    starts = ([first['start_ns']] if first else []) + [p['launch'] for p in placed if p['launch'] is not None]
    on_time = ([first['start_ns']] if first else []) + [p['launch'] for p in placed if p['on_time']]
    cutoff = _limit(starts)         # the limit reached, counting every start
    reached = _limit(on_time)       # the limit reached at the unit's own cadence

    # The cycles: each start, its exit, its exit code and reason.
    cycles = []
    if first:
        cycles.append({'by': 'restart', 'pid': first['pid'], 'start_s': rel(first['start_ns']), 'exit_s': None,
                       'exit_status': first['exit_status'], 'reason': first['reason'], 'judged': True})
    for p in placed:
        res = _res(p['r'])
        judged = cutoff is None or p['t'] <= cutoff
        old = str(res.get('old_pid', ''))
        prev = next((c for c in reversed(cycles) if c['pid'] == old), cycles[-1] if cycles else None)
        if prev is not None:
            prev['exit_s'] = rel(p['exit'])
            if prev['exit_status'] is None:
                prev['exit_status'] = res.get('exit_status')
        new = str(res.get('new_pid', ''))
        cycles.append({'by': 'unit', 'pid': new, 'start_s': rel(p['launch']), 'exit_s': None, 'exit_status': None,
                       'reason': reason_of(new), 'judged': judged})
        if not judged:
            continue
        status = res.get('exit_status')
        if status != EXIT_RETRY:
            _fail(out, 'other_exit', 'the unit relaunched %s (seq %d) after an exit code %s, not %d' % (volume, p['r']['seq'], status, EXIT_RETRY))
        if p['bad']:
            U('the relaunch at seq %d: %s' % (p['r']['seq'], p['bad']))
    out['cycles'] = cycles
    past = sum(1 for c in cycles if not c['judged'])
    if past:
        out['notes'].append('emulation deviation: the emulated unit made %d relaunches of %s past the start limit reached at +%.1f s after the '
                            'kill, where systemd would have stopped the unit; not judged' % (past, volume, (cutoff - k_ns) / S))

    if reached is not None:
        _fail(out, 'restart_loop', 'the start limit of %s reached: %d starts inside %d s at the RestartSec cadence, the %dth at +%.1f s after the kill '
              '(the unit\'s StartLimitBurst %d, StartLimitIntervalSec %d)' % (volume, START_LIMIT_BURST, START_LIMIT_INTERVAL, START_LIMIT_BURST,
                                                                             (reached - k_ns) / S, START_LIMIT_BURST, START_LIMIT_INTERVAL))
        return
    if cutoff is not None:
        U('the start limit of %s reached only with the runner\'s late launches counted (at +%.1f s after the kill): a runner defect '
          '(the late launch is the finding to fix), not the product\'s' % (volume, (cutoff - k_ns) / S))
        return
    # The watch covers the unit's interval after a start that exited 75.
    if first and first['exited_retry']:
        last = max(starts)
        looks = [h for h in _obs(recs, 'healthy') if h['seq'] > kinv['seq']]
        if any(_res(h).get('healthy') is True and h['mono_ns'] >= last for h in looks):
            return
        end = max((h['mono_ns'] for h in looks), default=None)
        # The limit counts any window of StartLimitIntervalSec: a burst
        # under way at the last start is ruled out only a whole interval on.
        if end is None or end - last < START_LIMIT_INTERVAL * S:
            U('the watch of %s ended %s after the last start, short of the unit\'s StartLimitIntervalSec %d s, no holder serving: '
              'a start limit is not ruled out' % (volume, 'with no healthy look' if end is None else '%.0f s' % ((end - last) / S),
                                                  START_LIMIT_INTERVAL))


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
    b = j.get('build') or {}
    sys.stdout.write('  build: product %s runner %s\n' % (b.get('product_sha') or 'not recorded', b.get('runner_sha') or 'not recorded'))
    sec = lambda x: '-' if x is None else '+%.1f s' % x
    for k, c in enumerate(j.get('cycles') or []):
        sys.stdout.write('  cycle %d (%s, pid %s): start %s exit %s status %s reason %s%s\n' % (
            k, c['by'], c['pid'], sec(c['start_s']), sec(c['exit_s']), c['exit_status'], c['reason'], '' if c['judged'] else ' (past the start limit: not judged)'))
    for r in j.get('notes') or []:
        sys.stdout.write('  NOTE: %s\n' % r)
    for r in j['fail']:
        sys.stdout.write('  FAIL: %s\n' % r)
    for r in j['unknown']:
        sys.stdout.write('  UNKNOWN: %s\n' % r)
    return 0 if j['verdict'] == 'PASS' else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
