#!/usr/bin/env python3
"""A chaos cell's verdict: its fault run paired with its twin.

Every X cell runs twice: once with the fault and once as its twin (the same
steps, the fault not applied). Each run is judged by the cell's own judge
(x2_judge.py, x3_judge.py, ...), which reads that run's history alone and
writes one record with --json:

  verdict  PASS, FAIL or UNKNOWN
  mode     the fault, or none for the twin (x3_judge.py writes it as fault)
  fail     the findings that make it FAIL
  unknown  the findings that make it UNKNOWN
  notes    observations that never decide (optional)
  run      the run's identity (run_identity.py, from the run header):
           product_sha, runner_sha, scenario, scenario_sha256, seed,
           box_class

This combines the two records, and nothing else: it reads no history and
decides no finding of its own beyond the pairing.

Rule of the pairing: a fault run's PASS says the product kept the cell's
rule under the fault only when the same steps without the fault pass too;
a FAIL in either run is a FAIL (the twin's is a defect without the fault).

  FAIL     the fault run FAILs, or the twin FAILs.
  UNKNOWN  either record is not what it claims: not of this cell's fault
           (or twin) mode, a verdict outside the three, a PASS that carries
           findings or a FAIL that carries none; a record without the run's
           identity, or with one of product_sha, runner_sha, scenario,
           scenario_sha256 or box_class empty; a twin from another run (any
           identity field, seed included, not equal to the fault run's: an
           old build or another scenario cannot validate a fault run); no
           twin run for a cell that
           has one, or a twin given to a cell without one; the fault run
           UNKNOWN; the twin not PASS.
  PASS     both PASS.

The findings of each run are carried with their run named (fault run: /
twin:); notes likewise, and they never decide.

  cell_verdict.py --cell X2 --fault FAULT.json [--twin TWIN.json] [--json OUT]
"""
import argparse
import json
import os
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
from run_identity import FIELDS as IDENTITY  # noqa: E402

# The identity fields a run must record (the seed may be empty: a cell with
# no generator has none; it must still be equal).
IDENTITY_REQUIRED = tuple(f for f in IDENTITY if f != 'seed')

TWIN = 'none'

# The cells, their fault modes and the rule each mode judges (from each
# judge's own statement). X7 has no twin: its run is the master restart
# itself, judged against the holders' validity.
CELLS = {
    'X2': {'twin': TWIN, 'rule': {
        'hold': 'a timed-out mutation is UNKNOWN until a typed read; a resume is idempotent or conditional'}},
    'X3': {'twin': TWIN, 'rule': {
        'pause_master': 'no holder serves past its lease; with the master stopped no renewal is granted',
        'pause_holder': 'the fence latches; a holder fenced across the pause never serves again in that incarnation'}},
    'X5': {'twin': TWIN, 'rule': {
        'fill': 'a capacity refusal is typed and retryable, on the write path and at holder start; no restart loop'}},
    'X7': {'twin': None, 'rule': {
        None: "the master's not-serving window is shorter than the holders' minimum remaining validity"}},
    'X8': {'twin': TWIN, 'rule': {
        'strip': 'the guard is decided by the probe, never by a version'}},
}

VERDICTS = ('PASS', 'FAIL', 'UNKNOWN')

# The checks of the pairing, by name; the tests switch each off in turn to
# show a control depends on it.
CHECKS = ('record', 'mode', 'identity', 'same_run', 'fault_fail', 'twin_fail', 'twin_missing', 'twin_extra', 'fault_unknown',
          'twin_not_pass')
DISABLED = {}


def _on(name):
    return not DISABLED.get(name)


def mode_of(j):
    return j.get('mode', j.get('fault'))


def _consistent(j):
    """None when the record is a well-formed verdict, else why not."""
    if not isinstance(j, dict):
        return 'not a judge record'
    v, fail, unknown = j.get('verdict'), j.get('fail'), j.get('unknown')
    if v not in VERDICTS:
        return 'verdict %r is not one of %s' % (v, ', '.join(VERDICTS))
    if not isinstance(fail, list) or not isinstance(unknown, list):
        return 'no fail and unknown lists'
    if v == 'PASS' and (fail or unknown):
        return 'a PASS that carries findings'
    if v == 'FAIL' and not fail:
        return 'a FAIL that carries no finding'
    return None


def combine(cell, fault, twin):
    if cell not in CELLS:
        raise ValueError('unknown cell %r (cells: %s)' % (cell, ', '.join(sorted(CELLS))))
    spec = CELLS[cell]
    out = {'cell': cell, 'rule': None, 'verdict': None, 'run': None, 'fault': None, 'twin': None,
           'fail': [], 'unknown': [], 'notes': []}
    U, F = out['unknown'].append, out['fail'].append

    def take(label, j, want):
        why = _consistent(j)
        if why is not None and _on('record'):
            U('%s: inconsistent record (%s)' % (label, why))
        m = mode_of(j) if isinstance(j, dict) else None
        if _on('mode'):
            if want == 'fault' and (m == spec['twin'] and m is not None or m not in spec['rule']):
                U('%s: mode %r is not a fault run of %s (%s)' % (label, m, cell, ', '.join(str(k) for k in spec['rule'])))
            if want == 'twin' and m != spec['twin']:
                U('%s: mode %r is not the twin of %s (%s)' % (label, m, cell, spec['twin']))
        row = {'mode': m, 'verdict': j.get('verdict') if isinstance(j, dict) else None}
        ident = j.get('run') if isinstance(j, dict) else None
        if _on('identity'):
            if not isinstance(ident, dict):
                U("%s: the run's identity not recorded" % label)
            else:
                empty = [f for f in IDENTITY_REQUIRED if not ident.get(f)]
                if empty:
                    U("%s: the run's identity not recorded in full (%s empty)" % (label, ', '.join(empty)))
        row['run'] = ident if isinstance(ident, dict) else None
        if isinstance(j, dict):
            for x in j.get('notes') or []:
                out['notes'].append('%s: %s' % (label, x))
        return row

    out['fault'] = take('fault run', fault, 'fault')
    out['run'] = out['fault']['run']
    out['rule'] = spec['rule'].get(out['fault']['mode'])
    fv = out['fault']['verdict']
    if fv == 'FAIL' and _on('fault_fail'):
        for x in fault.get('fail') or []:
            F('fault run: %s' % x)
    if fv == 'UNKNOWN' and _on('fault_unknown'):
        for x in fault.get('unknown') or ['UNKNOWN with no finding']:
            U('fault run: %s' % x)
    if spec['twin'] is None:
        if twin is not None and _on('twin_extra'):
            U('%s has no twin: a twin run was given' % cell)
    elif twin is None:
        if _on('twin_missing'):
            U('no twin run: the fault run\'s verdict is not attributable to the fault')
    else:
        out['twin'] = take('twin', twin, 'twin')
        fr, tr = out['fault']['run'], out['twin']['run']
        if fr is not None and tr is not None and _on('same_run'):
            diff = [f for f in IDENTITY if (fr.get(f) or '') != (tr.get(f) or '')]
            if diff:
                U('twin from another run: %s' % '; '.join("%s %r, the fault run's %r" % (f, tr.get(f), fr.get(f)) for f in diff))
        tv = out['twin']['verdict']
        if tv == 'FAIL' and _on('twin_fail'):
            for x in twin.get('fail') or []:
                F('twin: %s' % x)
        elif tv != 'PASS' and _on('twin_not_pass'):
            U('the twin did not pass (%s): %s' % (tv, '; '.join(twin.get('unknown') or []) or 'no finding'))
    out['verdict'] = 'FAIL' if out['fail'] else 'UNKNOWN' if out['unknown'] else 'PASS'
    return out


def _load(path):
    if path is None:
        return None
    with open(path, encoding='utf-8') as f:
        return json.load(f)


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument('--cell', required=True, choices=sorted(CELLS))
    ap.add_argument('--fault', required=True, help="the fault run's judge record (--json of its judge)")
    ap.add_argument('--twin', help="the twin's judge record")
    ap.add_argument('--json')
    a = ap.parse_args(argv)
    out = combine(a.cell, _load(a.fault), _load(a.twin))
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump(out, f, indent=1)
    print('%s %s: %s (fault run %s, twin %s)' % (a.cell, out['fault']['mode'], out['verdict'], out['fault']['verdict'],
                                                (out['twin'] or {}).get('verdict')))
    for x in out['fail']:
        print('  FAIL    %s' % x)
    for x in out['unknown']:
        print('  UNKNOWN %s' % x)
    return 0 if out['verdict'] == 'PASS' else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
