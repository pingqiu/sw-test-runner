#!/usr/bin/env python3
"""X7 judge: listening is not serving (a master restart with live holders).

Reads the history alone, through the master-restart table
(scenarios/v3block/mr-table.py), and answers PASS, FAIL or UNKNOWN for the
rule "the master's not-serving window is shorter than the holders' minimum
remaining validity", with the reasons.

  W        the restart's complete (the runner records it when a master call
           answers, polled every 500 ms; a TCP connect is never an answer)
           minus the stop's invoke (the blockmaster's kill record), seconds.
  V_min    the holders' minimum remaining validity, a model floor, not a
           reading (the holder's status shows no lease expiry while the lease
           is held): the 30 s grant, minus the longest renewal sleep (a third
           of the remaining lease, at most 10 s), minus the 2 s renewal call
           timeout: 18 s. A different floor is passed in, never derived from
           the run.
  C1       the bound on W (CAP C1: 10 s at 999 declared volumes on an
           isolated filesystem), when the cell declares one.

  FAIL     the master did not answer within its restart bound; or W >= V_min
           (the rule is violated); or W > C1; or a live holder lost readiness
           in [stop, answered + margin] (with W < V_min: fenced inside its
           validity, a product defect).
  UNKNOWN  no stop, no restart or no live holder in the history; or a holder
           whose window is not covered from the stop to answered + margin
           (coverage complete, every try readable, none ambiguous, the largest
           gap within the await's gap bound); or a holder not ready at its
           start; or readiness lost only after answered + margin.
  PASS     otherwise: every live holder kept its readiness over a covered
           window and W is below V_min (and C1).

  x7_judge.py HISTORY [--v-min 18] [--c1 SECONDS] [--margin 5] [--json OUT]
"""
import argparse
import importlib.util
import json
import sys
from pathlib import Path

_TABLE = Path(__file__).resolve().parent.parent / 'scenarios' / 'v3block' / 'mr-table.py'
_spec = importlib.util.spec_from_file_location('mr_table', _TABLE)
mt = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(mt)

V_MIN_S = 18.0
MARGIN_S = 5.0


def _awaits(recs):
    return [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'await'
            and (r.get('result') or {}).get('observe') == 'v3_op_ready'
            and (r.get('result') or {}).get('field') == 'status.ready']


def _covered(res, from_ns, to_ns):
    """The await answers for [from_ns, to_ns] only with the evidence of it."""
    cf, ct = res.get('covered_from_mono_ns'), res.get('covered_to_mono_ns')
    gap, bound = res.get('max_gap_ms'), res.get('gap_bound_ms')
    if not (isinstance(cf, int) and isinstance(ct, int)):
        return 'the await records no covered interval'
    if cf > from_ns:
        return 'covered from %.3f s after the stop, not from the stop' % ((cf - from_ns) / 1e9)
    if ct < to_ns:
        return 'covered to %.3f s before answered + margin' % ((to_ns - ct) / 1e9)
    if not (isinstance(gap, int) and isinstance(bound, int)) or gap > bound:
        return 'largest gap %s ms against a bound of %s ms' % (gap, bound)
    if not mt.whole_window(res):
        return mt.sampled_why(res, 'tries')
    return ''


def judge(recs, v_min_s=V_MIN_S, c1_s=None, margin_s=MARGIN_S):
    t = mt.table(recs)
    out = {'verdict': None, 'w_s': t['restart']['answered_s'], 'v_min_s': v_min_s, 'c1_s': c1_s,
           'margin_s': margin_s, 'fail': [], 'unknown': [], 'volumes': []}
    stops = mt.master_ops(recs, 'kill')
    if not stops:
        out['unknown'].append('no stop of the blockmaster in the history')
    if t['restart']['outcome'] == mt.NR:
        out['unknown'].append('no restart of the blockmaster after the stop')
    elif t['restart']['outcome'] != 'ok':
        out['fail'].append('the master did not answer within its restart bound: %s %s' % (
            t['restart']['outcome'], t['restart']['detail']))
    w = t['restart']['answered_s']
    if isinstance(w, (int, float)):
        if w >= v_min_s:
            out['fail'].append('W = %s s is not below V_min = %s s: the rule is violated' % (w, v_min_s))
        if c1_s is not None and w > c1_s:
            out['fail'].append('W = %s s is above C1 = %s s' % (w, c1_s))
    rows = t['volumes']
    raws = _awaits(recs)
    if not rows:
        out['unknown'].append('no live holder await in the history')
    if stops and isinstance(w, (int, float)):
        stop_ns = stops[-1][0]['mono_ns']
        end_ns = stop_ns + int((w + margin_s) * 1e9)
        for row, raw in zip(rows, raws):
            res = raw.get('result') or {}
            v = {'volume': row['volume'], 'readiness': row['readiness']}
            if row['readiness'] == 'lost':
                lo = row.get('lost_s_lo')
                if isinstance(lo, (int, float)) and lo > w + margin_s:
                    v['judged'] = 'unknown'
                    out['unknown'].append('%s lost readiness at (%s, %s] s, after answered + margin' % (
                        row['volume'], lo, row.get('lost_s_hi')))
                else:
                    v['judged'] = 'fail'
                    kind = 'fenced inside its validity (a product defect)' if w < v_min_s else 'lost readiness'
                    out['fail'].append('%s %s at (%s, %s] s: %s; fence %s' % (
                        row['volume'], kind, lo, row.get('lost_s_hi'), row.get('at_change', mt.NR), row.get('fence')))
            elif res.get('from') != 'true':
                v['judged'] = 'unknown'
                out['unknown'].append('%s was not ready at its start (from %s)' % (row['volume'], res.get('from')))
            else:
                why = _covered(res, stop_ns, end_ns)
                if why:
                    v['judged'] = 'unknown'
                    out['unknown'].append('%s: %s' % (row['volume'], why))
                else:
                    v['judged'] = 'pass'
            out['volumes'].append(v)
    out['verdict'] = 'FAIL' if out['fail'] else 'UNKNOWN' if out['unknown'] else 'PASS'
    return out


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument('history')
    ap.add_argument('--v-min', type=float, default=V_MIN_S)
    ap.add_argument('--c1', type=float)
    ap.add_argument('--margin', type=float, default=MARGIN_S)
    ap.add_argument('--json')
    a = ap.parse_args(argv)
    j = judge(mt.load(a.history), a.v_min, a.c1, a.margin)
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump(j, f, indent=1)
    sys.stdout.write('X7 %s: W = %s s, V_min = %s s, C1 = %s\n' % (j['verdict'], j['w_s'], j['v_min_s'], j['c1_s']))
    for r in j['fail']:
        sys.stdout.write('  FAIL: %s\n' % r)
    for r in j['unknown']:
        sys.stdout.write('  UNKNOWN: %s\n' % r)
    return 0 if j['verdict'] == 'PASS' else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
