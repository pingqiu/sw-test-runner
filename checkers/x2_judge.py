#!/usr/bin/env python3
"""X2 judge: a mutation lands after its caller's deadline (the filer row E2),
the CLI row.

Reads the history alone (and, when given, the run's checkers JSON) and
answers PASS, FAIL or UNKNOWN for one run of scenarios/v3block/x2-late-mutation.yaml
with mode hold (the filer fault proxy holds the reply of the CLI's HEAD
update past the CLI's deadline) or none (the twin: the proxy unarmed).

Rule: a timed-out mutation is UNKNOWN until a typed read; a resume is
idempotent or conditional.

  first    the first CLI snapshot delete of s1 (verb snapshot_delete, via
           cli), with --request-id R and --gen G; G must be s1's Gen in the
           typed observation before it.
  repeat   the next CLI delete of s1 with the same R and G (a delete with
           another R or G is a fresh delete, not the repeat).
  hold     a line of the proxy's record: mode hold, held, UpdateEntry, the
           armed directory (v001's volume directory) and name HEAD, from the
           armed caller label, whose front is the one the CLI used. The arm
           is the proxy's ok answer before the first delete. The held write
           landed when the line's applied_grpc_error and applied_reply_error
           are both empty.
  settle   the first typed observation of v001 between the first delete and
           the repeat (HEAD's snapshot list read, no snapshots_error).
  guard    every holder chunk status of v001 read before the repeat
           (metadata_guard, typed): all filer_chunk_condition, at least
           one. Each CLI run's metadata_guards (the guard line it printed)
           is recorded in cli_guards as an observation only: a run with no
           guard line, or one that disagrees with the holder's, is a note,
           never a verdict input.

mode hold:
  FAIL     the first answer is ok or refused (or refused_effect) while the
           hold line says the write was held and landed; s2 is not listed in
           the typed observation after the repeat (the repeat changed state
           beyond s1); a gating checker FAILs (C0, VF: verify).
  UNKNOWN  no ok arm of the hold on v001's HEAD for the CLI's front before
           the first delete; no record read, or no hold line on v001's HEAD
           path (the injection did not land: the cell did not run); the held
           write did not land (the filer refused it); the first answer
           unknown with a code outside the unknown class (outcome_unknown, a
           raw deadline_exceeded, no_progress); G not s1's observed
           incarnation; the settle read missing or not typed; the guard
           precondition not met (a holder page_reread_only, or no field:
           the resume is the v1.1.2 stuck-intent known issue); no
           repeat; the repeat answered neither ok nor snapshot_not_found
           (already gone); no typed read after the repeat, or s1 still
           listed there; s1 and s2 not both listed before the first delete;
           a gating checker not PASS or no checkers result.
  PASS     otherwise.

mode none (the twin): the same, except that the proxy must be unarmed (no
hold arm, no hold line: else UNKNOWN), the first delete must answer ok
(else UNKNOWN: the twin did not pass) and its settle read must show s1 gone
(else UNKNOWN).

  x2_judge.py HISTORY --mode hold|none [--volume v001] [--checks CHECKS.json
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

ALREADY_GONE = ('snapshot_not_found',)


def _cli_deletes(recs, volume, name):
    return [(i, c) for i, c in pc.ops(recs, 'snapshot_delete', volume)
            if (i.get('args') or {}).get('via') == 'cli' and (i.get('args') or {}).get('name') == name]


def _heads(recs, volume, after, before=None):
    return [r for r in pc.observes(recs, 'observe', volume) if r['seq'] > after and (before is None or r['seq'] < before)]


def judge(recs, mode, volume='v001', checks=None, gating=('C0', 'VF'), s1='s1', s2='s2'):
    if mode not in ('hold', 'none'):
        raise ValueError('mode must be hold or none')
    out = {'verdict': None, 'mode': mode, 'volume': volume, 'fail': [], 'unknown': [], 'notes': [], 'cli_guards': [],
           'first': None, 'repeat': None, 'hold_lines': 0, 'landed': None, 'settle': None}
    U, F = out['unknown'].append, out['fail'].append
    dels = _cli_deletes(recs, volume, s1)
    if not dels:
        U('no CLI snapshot delete of %s on %s in the history' % (s1, volume))
        pc.fold_checks(out, checks, gating)
        return pc.verdict(out)
    inv1, comp1 = dels[0]
    a1 = inv1.get('args') or {}
    rid, gen = a1.get('request_id'), str(a1.get('gen', ''))
    out['first'] = {'request_id': rid, 'gen': gen, 'outcome': (comp1 or {}).get('outcome'), 'code': pc.res(comp1).get('code')}
    rep = next(((i, c) for i, c in dels[1:] if (i.get('args') or {}).get('request_id') == rid
                and str((i.get('args') or {}).get('gen', '')) == gen), None)
    fresh = [i for i, _ in dels[1:] if rep is None or i['seq'] < rep[0]['seq']]
    if fresh:
        U('a delete of %s with another request id or generation came before the repeat: a fresh delete is not the repeat' % s1)
    if rep is None:
        U('no repeat of the first delete with the same request id %s and generation %s' % (rid, gen))
    # Setup: s1 and s2 listed, G s1's observed incarnation.
    before = [r for r in pc.observes(recs, 'observe', volume) if r['seq'] < inv1['seq']]
    snaps0 = pc.snapshots(before[-1]) if before else None
    if snaps0 is None or s1 not in snaps0 or s2 not in snaps0:
        U('setup: no typed observation listing %s and %s before the first delete (%s)' % (s1, s2, snaps0))
    else:
        g = ((pc.res(before[-1]).get('head_diag') or {}).get('snapshots') or {}).get(s1) or {}
        if str(g.get('Gen')) != gen or not gen:
            U('the delete\'s generation %r is not %s\'s observed incarnation (Gen %r)' % (gen, s1, g.get('Gen')))
    # The injection.
    start = pc.started(recs)
    if start is None:
        U('no ok start of the filer proxy')
    holds = [(r, p) for r, p in pc.arms(recs) if p.get('mode') == 'hold' and r['seq'] < inv1['seq']]
    arm = next((p for r, p in reversed(holds) if p.get('outcome') == 'ok'), None)
    rec = pc.last_record(recs)
    lines = (rec or {}).get('lines') or []
    if mode == 'hold':
        if arm is None:
            U('no ok arm of the hold before the first delete')
        elif (arm.get('name') != 'HEAD' or not str(arm.get('dir', '')).rsplit('/', 1)[-1].startswith(volume + '-')
              or not arm.get('peer') or int(arm.get('n') or 0) != 1):
            U('the arm %s is not one hold of %s\'s HEAD for one caller' % (json.dumps(arm, sort_keys=True), volume))
            arm = None
        elif start is not None and (start.get('callers') or {}).get(arm['peer']) != a1.get('chunk_filer'):
            U('the arm\'s caller %s is not the front the CLI used (%s)' % (arm['peer'], a1.get('chunk_filer')))
            arm = None
        if rec is None:
            U('no read of the proxy\'s record')
        hl = [l for l in lines if arm is not None and l.get('mode') == 'hold' and l.get('held') is True
              and l.get('method') == 'UpdateEntry' and l.get('directory') == arm.get('dir') and l.get('name') == 'HEAD'
              and l.get('peer') == arm.get('peer')]
        out['hold_lines'] = len(hl)
        if rec is not None and arm is not None and not hl:
            U('no hold line on %s\'s HEAD path for the CLI caller in the proxy\'s record: the injection did not land' % volume)
        if hl:
            out['landed'] = any(pc.landed(l) for l in hl)
            if not out['landed']:
                U('the held write did not land: the filer answered %s' % json.dumps(
                    [(l.get('applied_grpc_error'), l.get('applied_reply_error')) for l in hl]))
        o1 = out['first']['outcome']
        if out['landed'] and o1 in ('ok', 'refused', 'refused_effect'):
            F('the first delete answered %s (%s) although the proxy held its HEAD update, which landed after its deadline' % (
                o1, out['first']['code'] or 'no code'))
        elif o1 == 'unknown':
            if out['first']['code'] not in pc.UNKNOWN_CLASS:
                U('the first delete is unknown with code %r, not the unknown class %s' % (out['first']['code'], ', '.join(pc.UNKNOWN_CLASS)))
        elif o1 not in ('ok', 'refused', 'refused_effect'):
            U('the first delete did not complete (%s)' % o1)
    else:
        if holds:
            U('the twin is not unarmed: a hold was armed')
        if rec is None:
            U('no read of the proxy\'s record: the twin\'s unarmed proxy is not shown')
        elif any(l.get('mode') == 'hold' for l in lines):
            U('the twin is not unarmed: the proxy\'s record has hold lines')
        if out['first']['outcome'] != 'ok':
            U('the twin\'s first delete answered %s (%s), not ok: the twin did not pass' % (out['first']['outcome'], out['first']['code']))
    # The settle read.
    rseq = rep[0]['seq'] if rep else None
    after1 = _heads(recs, volume, (comp1 or inv1)['seq'], rseq)
    settle = pc.snapshots(after1[0]) if after1 else None
    if settle is None:
        U('the settle read after the first delete is missing or not typed')
    else:
        out['settle'] = 'applied' if s1 not in settle else 'listed'
        if mode == 'none' and s1 in settle:
            U('the twin\'s first delete answered ok, yet the settle read still lists %s' % s1)
    # The guard precondition of the repeat: the holder's typed metadata_guard
    # alone. The CLI's guard lines are recorded as observations below.
    reads = [r for r in pc.observes(recs, 'chunk_usage', volume) if rseq is None or r['seq'] < rseq]
    if not reads:
        U('precondition not met: no holder chunk status of %s before the repeat' % volume)
    for r in reads:
        c = pc.chunk(r)
        if c.get('answered') is not True or c.get('metadata_guard_present') is not True:
            U('precondition not met: holder chunk status seq %s has no metadata_guard (%s)' % (r['seq'], c.get('error') or 'absent'))
        elif c.get('metadata_guard') != pc.GUARD_ON:
            U('precondition not met: the holder reports metadata_guard %s (seq %s)' % (c.get('metadata_guard'), r['seq']))
    pc.note_cli_guards(out, dels, [pc.chunk(r).get('metadata_guard') for r in reads
                                   if pc.chunk(r).get('metadata_guard_present') is True])
    # The repeat and what it changed.
    if rep is not None:
        inv2, comp2 = rep
        o2, c2 = (comp2 or {}).get('outcome'), pc.res(comp2).get('code')
        out['repeat'] = {'outcome': o2, 'code': c2}
        if o2 != 'ok' and c2 not in ALREADY_GONE:
            U('the repeat answered %s (%s), neither ok nor already gone' % (o2, c2 or 'no code'))
        after2 = _heads(recs, volume, (comp2 or inv2)['seq'])
        snaps2 = pc.snapshots(after2[0]) if after2 else None
        if snaps2 is None:
            U('no typed observation after the repeat')
        else:
            if s2 not in snaps2:
                F('%s is gone after the repeat of the delete of %s: the repeat changed state beyond %s' % (s2, s1, s1))
            if s1 in snaps2:
                U('%s is still listed after the repeat answered %s' % (s1, o2))
    pc.fold_checks(out, checks, gating)
    return pc.verdict(out)


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument('history')
    ap.add_argument('--mode', required=True, choices=['hold', 'none'])
    ap.add_argument('--volume', default='v001')
    ap.add_argument('--checks')
    ap.add_argument('--gating', default='C0,VF', help='the checkers that gate the run, comma separated')
    ap.add_argument('--json')
    a = ap.parse_args(argv)
    j = judge(pc.load(a.history), a.mode, a.volume, pc.read_checks(a.checks), [g for g in a.gating.split(',') if g])
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump(j, f, indent=1)
    sys.stdout.write('X2 %s %s: first %s, hold lines %s (landed %s), settle %s, repeat %s\n' % (
        a.mode, j['verdict'], j['first'], j['hold_lines'], j['landed'], j['settle'], j['repeat']))
    for r in j['fail']:
        sys.stdout.write('  FAIL: %s\n' % r)
    for r in j['unknown']:
        sys.stdout.write('  UNKNOWN: %s\n' % r)
    return 0 if j['verdict'] == 'PASS' else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
