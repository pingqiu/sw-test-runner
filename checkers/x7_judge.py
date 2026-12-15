#!/usr/bin/env python3
"""X7 judge: listening is not serving (a master restart with live holders).

Reads the history alone, through the master-restart table
(scenarios/v3block/mr-table.py), and answers PASS, FAIL or UNKNOWN for the
rule "the master's not-serving window is shorter than the holders' minimum
remaining validity", with the reasons.

  W        the restart's complete minus the stop's invoke (the
           blockmaster's kill record), seconds. The restart completes at the
           first answered resolve (a gRPC call, polled every 500 ms; a TCP
           connect is never an answer). The master serves no call before its
           Start, which runs after the cluster-spec import (gRPC Serve is
           started there), so an answered call is a serving master. W
           measures the first answer; serving is judged by the holders'
           readiness (after Start a renewal can still take the regrant path,
           so the first answer is not proof of the first granted renewal).
  V_min    the holders' minimum remaining validity, a model floor derived
           from the run's lease settings (the holder's status shows no lease
           expiry while the lease is held). The host validity a renewal
           grants is min(TTL, TTL - skew/2) (authority deadlineValidity:
           the grant minus half the clock-skew bound, capped at the TTL),
           anchored at the request's start; a reply after the full 2 s
           renewal call timeout leaves that minus 2 s; the holder then sleeps
           a third of what remains (renewDelay) before the next attempt, so
           when it would go out a third has gone:
             V_min = (2/3) x (min(TTL, TTL - skew/2) - 2 s)
           TTL and skew are the run header's workspace_ttl_ns and
           workspace_max_clock_skew_ns; a header without them gets the
           product's defaults (TTL 30 s, skew 20 s: V_min 12 s), by the same
           formula, and the verdict says so.
  B        the restart budget: V_min less the holder link's reconnect
           back-off (base 1 s, x1.6, cap 2 s, jitter 0.2: up to 2.4 s after
           the master answers again, core/rpc/link/link.go:73), assuming a
           prompt connect: a restarted master queues connections and serves
           them once Serve starts. Where the port accepts but no handshake
           completes (a stopped master, an accept backlog overflow) an
           attempt can hang up to MinConnectTimeout, 5 s (link.go:74), and B
           is 5 s lower; this B is for a restart only. The history does not
           record connect durations, so the verdict states the assumption.
           The renewal after the reconnect must still fit, and the renewal
           in flight during the connect burns its round trip too:
           (2/3)(V_min - W - 2.4 - R) >= R, R the renewal's round trip. B is
           the R ~ 0 budget (9.6 s at the defaults); budget_slow, R = the 2 s
           renewal timeout, is 4.6 s. With a stalled connect (+5 s) there is
           no safe restart time at R = 2 s. Only a fence with W < budget_slow is called a product
           defect; with budget_slow <= W < B it is past the budget at a slow
           renewal. The floor holds at format level 1 only (level 0 caps a
           renewal at the persisted horizon): at any other level, or none
           shown at the stop, a fence is not attributed. B only
           attributes a fence; it moves no verdict.
  C1       the bound on W (CAP C1: 10 s at 999 declared volumes on an
           isolated filesystem), when the cell declares one.

  FAIL     the master did not answer within its restart bound; or W >= V_min
           (the rule is violated); or W > C1; or a live holder lost readiness
           in [stop, answered + margin] (with W < B: fenced inside the
           restart budget, a product defect, a prompt connect assumed; with
           B <= W: fenced past the restart budget, the master too slow for
           the holder's reconnect).
  UNKNOWN  no stop, no restart or no live holder in the history; or a holder
           whose window is not covered from the stop to answered + margin
           (coverage complete, every try readable, none ambiguous, the largest
           gap within the await's gap bound); or a holder not ready at its
           start; or readiness lost only after answered + margin.
  PASS     otherwise: every live holder kept its readiness over a covered
           window and W is below V_min (and C1).

  x7_judge.py HISTORY [--c1 SECONDS] [--margin 5] [--json OUT]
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
sys.path.insert(0, str(Path(__file__).resolve().parent))
import history_check as hc   # noqa: E402  the product reader's format level

DEFAULT_TTL_S = 30.0     # core/authority/authority.go workspaceTTL
DEFAULT_SKEW_S = 20.0    # cmd/blockmaster --workspace-max-clock-skew default
RENEW_RPC_S = 2.0        # core/host/volume/workspace_lease.go renewalRPCTimeout
MARGIN_S = 5.0
FLOOR_LEVEL = 1          # V_min holds at format level 1 only: level 0 caps a renewal at the persisted horizon
RECONNECT_S = 2.4        # core/rpc/link/link.go:73 back-off: base 1 s, x1.6, cap 2 s, jitter 0.2
CONNECT_ASSUMPTION = ('a prompt connect (core/rpc/link/link.go:73-74): a restart queues connections and serves them once '
                      'Serve starts. Where the port accepts but no handshake completes (a stopped master, an accept '
                      'backlog overflow) an attempt can hang up to the 5 s MinConnectTimeout and B is 5 s lower; '
                      'connect durations are not recorded')


def v_min(ttl_s, skew_s):
    """The holders' minimum remaining validity when the next renewal would go
    out after a renewal answered at its timeout (see the module doc)."""
    return round((2.0 / 3.0) * (min(ttl_s, ttl_s - skew_s / 2.0) - RENEW_RPC_S), 3)


def lease_settings(recs):
    """(ttl_s, skew_s, source) from the run header, else the defaults."""
    for r in recs:
        if r.get('verb') == 'run_header':
            res = r.get('result') or {}
            ttl, skew = res.get('workspace_ttl_ns'), res.get('workspace_max_clock_skew_ns')
            if isinstance(ttl, (int, float)) and isinstance(skew, (int, float)) and ttl > 0 and skew > 0:
                return ttl / 1e9, skew / 1e9, 'run header'
    return DEFAULT_TTL_S, DEFAULT_SKEW_S, 'product defaults (the run header records no lease settings)'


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


def cluster_level(recs, seq):
    """(the cluster's format level at record seq or None, why), from the
    product reader (history_check.format_levels over checks.json)."""
    try:
        if getattr(hc, 'PRODUCT', None) is None or not hasattr(hc.PRODUCT, 'format_levels'):
            hc.load_product(hc.DEFAULT_PRODUCT)
        return hc.format_levels(recs)(seq)
    except Exception as e:   # the reader failing is no level, stated
        return None, 'the format level could not be read: %r' % (e,)


def judge(recs, c1_s=None, margin_s=MARGIN_S):
    t = mt.table(recs)
    ttl_s, skew_s, source = lease_settings(recs)
    v_min_s = v_min(ttl_s, skew_s)
    budget_s = round(v_min_s - RECONNECT_S, 3)
    budget_slow_s = round(v_min_s - RECONNECT_S - 2.5 * RENEW_RPC_S, 3)
    out = {'verdict': None, 'w_s': t['restart']['answered_s'], 'v_min_s': v_min_s, 'budget_s': budget_s,
           'budget_slow_s': budget_slow_s, 'format_level': None, 'format_level_why': '',
           'connect_assumption': CONNECT_ASSUMPTION, 'ttl_s': ttl_s, 'skew_s': skew_s,
           'lease_source': source, 'c1_s': c1_s, 'margin_s': margin_s, 'fail': [], 'unknown': [], 'volumes': []}
    stops = mt.master_ops(recs, 'kill')
    if stops:
        out['format_level'], out['format_level_why'] = cluster_level(recs, stops[-1][0]['seq'])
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
                    if out['format_level'] != FLOOR_LEVEL and w < v_min_s:
                        kind = ('fenced, format level %s at the stop (%s): the floor holds at level 1 only, '
                                'so not attributed' % (out['format_level'], out['format_level_why']))
                    elif w < budget_slow_s:
                        kind = 'fenced inside the restart budget (a product defect, a prompt connect assumed)'
                    elif w < budget_s:
                        kind = ('fenced past the restart budget at a slow renewal (W >= %s s: a renewal answered '
                                'at its %g s timeout leaves too little; not attributed to the product)' % (budget_slow_s, RENEW_RPC_S))
                    elif w < v_min_s:
                        kind = 'fenced past the restart budget (W >= B = %s s: the master too slow for the reconnect)' % budget_s
                    else:
                        kind = 'lost readiness'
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
    ap.add_argument('--c1', type=float)
    ap.add_argument('--margin', type=float, default=MARGIN_S)
    ap.add_argument('--json')
    a = ap.parse_args(argv)
    j = judge(mt.load(a.history), a.c1, a.margin)
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump(j, f, indent=1)
    sys.stdout.write('X7 %s: W = %s s, V_min = %s s (TTL %s s, skew %s s: %s), B = %s s, C1 = %s\n' % (
        j['verdict'], j['w_s'], j['v_min_s'], j['ttl_s'], j['skew_s'], j['lease_source'], j['budget_s'], j['c1_s']))
    sys.stdout.write('  assumes %s\n' % j['connect_assumption'])
    for r in j['fail']:
        sys.stdout.write('  FAIL: %s\n' % r)
    for r in j['unknown']:
        sys.stdout.write('  UNKNOWN: %s\n' % r)
    return 0 if j['verdict'] == 'PASS' else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
