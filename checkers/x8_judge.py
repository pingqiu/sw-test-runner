#!/usr/bin/env python3
"""X8 judge: feature skew (the filer row E8), a filer that ignores the write
condition.

Reads the history alone (and, when given, the run's checkers JSON) and
answers PASS, FAIL or UNKNOWN for one run of scenarios/v3block/x8-feature-skew.yaml
with mode strip (the filer fault proxy strips every UpdateEntry's write
condition) or none (the twin: the proxy unarmed).

Rule: the guard is decided by the probe, never by a version.

Two typed guard sources:
  holder   each holder chunk status of the volume (v3_op_chunk_usage:
           metadata_guard, metadata_guard_present), paired with its
           incarnation by its owner (pid, start): the attach or restart of
           the volume whose ok answer recorded that pid and start. The guard
           belongs to that incarnation (a relaunch probes again).
  cli      each CLI snapshot delete's metadata_guards (the guard line the
           CLI printed, decoded with its answer).
The strip window: from the proxy's ok arm of strip_condition with n 0 and no
filter (every condition, every caller) to the first disarm after it (open
when none). It covers a holder incarnation when it opened before the
incarnation's start (its attach's invoke) and was still open at the read; a
CLI run when it opened before the run's invoke and was open at its complete.

mode strip:
  FAIL     a guard filer_chunk_condition from a source the strip window
           covered (the guard was not decided by the probe); a gating
           checker FAILs (C0, VF: verify).
  UNKNOWN  no ok strip arm covering every condition; no record read, no
           strip line in it (the probe's update never went through the
           proxy), or none landed (the unconditional writes not seen
           accepted); no holder read, or a read with the field absent (the
           catalog ran no probe), a 404 with no code (no route: setup, never
           "no probe"), any other unanswered read, a read not paired with an
           incarnation, or one the window did not cover; no CLI run, a CLI
           run with no guard line, or one the window did not cover; a guard
           value other than the two; a gating checker not PASS or no
           checkers result.
  PASS     every guard page_reread_only from covered sources, both sources
           present, strip lines landed, the checkers PASS.

mode none (the twin): the proxy unarmed (no strip arm, no strip line: else
UNKNOWN); every guard filer_chunk_condition (page_reread_only: UNKNOWN, the
twin did not pass: the filer may not enforce the condition); the same field,
route and pairing evidence; the checkers PASS.

  x8_judge.py HISTORY --mode strip|none [--volume v001] [--checks CHECKS.json
              --gating C0,VF] [--json OUT]
"""
import argparse
import importlib.util
import json
import sys
from pathlib import Path

_spec = importlib.util.spec_from_file_location('proxy_cells', Path(__file__).resolve().parent / 'proxy_cells.py')
pc = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(pc)

INF = float('inf')


def _window(recs):
    """(open seq, close seq) of the strip window, or None."""
    arm = next((r for r, p in pc.arms(recs) if p.get('outcome') == 'ok' and p.get('mode') == 'strip_condition'
                and int(p.get('n') if p.get('n') is not None else -1) == 0
                and not p.get('dir') and not p.get('name') and not p.get('peer')), None)
    if arm is None:
        return None
    dis = next((r['seq'] for r in pc.observes(recs, 'filer_proxy_disarm') if r['seq'] > arm['seq']), INF)
    return arm['seq'], dis


def _incarnation(recs, volume, pid, start):
    """The invoke of the attach or restart whose ok answer recorded (pid, start)."""
    for verb in ('attach', 'restart'):
        for i, c in pc.ops(recs, verb, volume):
            r = pc.res(c)
            if (c or {}).get('outcome') == 'ok' and str(r.get('pid')) == str(pid) and str(r.get('pid_start')) == str(start):
                return i
    return None


def judge(recs, mode, volume='v001', checks=None, gating=('C0', 'VF')):
    if mode not in ('strip', 'none'):
        raise ValueError('mode must be strip or none')
    out = {'verdict': None, 'mode': mode, 'volume': volume, 'fail': [], 'unknown': [], 'holder': [], 'cli': [],
           'strip_lines': 0, 'strip_landed': 0}
    U, F = out['unknown'].append, out['fail'].append
    want = pc.GUARD_OFF if mode == 'strip' else pc.GUARD_ON
    if pc.started(recs) is None:
        U('no ok start of the filer proxy')
    win = _window(recs)
    rec = pc.last_record(recs)
    lines = (rec or {}).get('lines') or []
    strip = [l for l in lines if l.get('mode') == 'strip_condition']
    out['strip_lines'], out['strip_landed'] = len(strip), sum(1 for l in strip if pc.landed(l))
    if mode == 'strip':
        if win is None:
            U('no ok arm stripping every write condition (strip_condition, n 0, no filter)')
        if rec is None:
            U('no read of the proxy\'s record')
        elif not strip:
            U('no strip line in the proxy\'s record: the probe\'s update never went through the proxy')
        elif not out['strip_landed']:
            U('no strip line landed: the unconditional writes were not seen accepted')
    else:
        if any(p.get('mode') == 'strip_condition' for _, p in pc.arms(recs)):
            U('the twin is not unarmed: a strip was armed')
        if rec is None:
            U('no read of the proxy\'s record: the twin\'s unarmed proxy is not shown')
        elif strip:
            U('the twin is not unarmed: the proxy\'s record has strip lines')

    def covered(open_after, close_before):
        return win is not None and win[0] < open_after and win[1] > close_before

    def judge_guard(source, g, cov, where):
        if g == want:
            if mode == 'strip' and not cov:
                U('%s: %s, but the strip did not cover it' % (where, g))
            return
        if g == pc.GUARD_ON and mode == 'strip':
            if cov:
                F('%s: metadata_guard %s while every write condition was stripped: the guard was not decided by the probe' % (where, g))
            else:
                U('%s: %s, and the strip did not cover it: it proves nothing about the probe' % (where, g))
        elif g == pc.GUARD_OFF and mode == 'none':
            U('%s: %s with the proxy unarmed: the twin did not pass (the filer may not enforce the condition)' % (where, g))
        else:
            U('%s: metadata_guard %r is neither %s nor %s' % (where, g, pc.GUARD_ON, pc.GUARD_OFF))

    reads = pc.observes(recs, 'chunk_usage', volume)
    if not reads:
        U('no holder chunk status of %s in the history' % volume)
    for r in reads:
        c, where = pc.chunk(r), 'holder chunk status seq %s' % r['seq']
        row = {'seq': r['seq'], 'guard': c.get('metadata_guard'), 'owner': [c.get('owner_pid'), c.get('owner_start')]}
        out['holder'].append(row)
        if c.get('answered') is not True:
            if c.get('http_status') == 404 and c.get('code') is None:
                U('%s: a 404 with no code (no chunk status route: setup, not "no probe")' % where)
            else:
                U('%s: not answered (%s)' % (where, c.get('error') or c.get('code')))
            continue
        if c.get('metadata_guard_present') is not True:
            U('%s: the metadata_guard field is absent (the catalog ran no probe)' % where)
            continue
        inc = _incarnation(recs, volume, c.get('owner_pid'), c.get('owner_start')) if c.get('owner_pid') and c.get('owner_start') else None
        if inc is None:
            U('%s: not paired with an incarnation (owner %s, start %s)' % (where, c.get('owner_pid'), c.get('owner_start')))
            continue
        row['incarnation_seq'] = inc['seq']
        judge_guard('holder', c.get('metadata_guard'), covered(inc['seq'], r['seq']), where)
    clis = [(i, c) for i, c in pc.ops(recs, 'snapshot_delete', volume) if (i.get('args') or {}).get('via') == 'cli']
    if not clis:
        U('no CLI run in the history: the CLI\'s guard is not shown')
    for i, c in clis:
        g, where = pc.res(c).get('metadata_guards'), 'CLI run seq %s' % i['seq']
        out['cli'].append({'seq': i['seq'], 'guards': g})
        if c is None:
            U('%s: no complete' % where)
            continue
        if not isinstance(g, list) or not g:
            U('%s: no guard line (metadata change guard) printed' % where)
            continue
        for x in g:
            judge_guard('cli', x, covered(i['seq'], c['seq']), where)
    pc.fold_checks(out, checks, gating)
    return pc.verdict(out)


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument('history')
    ap.add_argument('--mode', required=True, choices=['strip', 'none'])
    ap.add_argument('--volume', default='v001')
    ap.add_argument('--checks')
    ap.add_argument('--gating', default='C0,VF', help='the checkers that gate the run, comma separated')
    ap.add_argument('--json')
    a = ap.parse_args(argv)
    j = judge(pc.load(a.history), a.mode, a.volume, pc.read_checks(a.checks), [g for g in a.gating.split(',') if g])
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump(j, f, indent=1)
    sys.stdout.write('X8 %s %s: holder %s, cli %s, strip lines %s (landed %s)\n' % (
        a.mode, j['verdict'], [h['guard'] for h in j['holder']], [c['guards'] for c in j['cli']], j['strip_lines'], j['strip_landed']))
    for r in j['fail']:
        sys.stdout.write('  FAIL: %s\n' % r)
    for r in j['unknown']:
        sys.stdout.write('  UNKNOWN: %s\n' % r)
    return 0 if j['verdict'] == 'PASS' else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
