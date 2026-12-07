#!/usr/bin/env python3
"""X3 judge: a process pause (SIGSTOP for k x TTL) with live holders.

Reads the history alone (and, when given, the run's checkers JSON) and
answers PASS, FAIL or UNKNOWN for one run of the master-restart scenario
with fault pause_master, pause_holder or none (the twin).

  pause    the fault_apply record of the paused process (the pause action:
           one helper SIGSTOPs it by pid and start time, acknowledges, sleeps
           bound_seconds, SIGCONTs it). Its SIGSTOP lies inside the step:
           at or after the invoke, at or before the complete (t_pause, the
           complete's mono_ns, the latest it can be).
  H        the host validity cap, min(TTL, TTL - skew/2) (authority
           deadlineValidity), from the run header's lease settings (the
           product defaults when it records none): a renewal answered before
           the pause leaves its holder valid until at most t_pause + H, and
           one in flight at the SIGSTOP never extends it.
  slack    every_seconds + 1 (readiness is computed when read, so the poll
           is the only latency).

pause_master (rule: no holder serves past its lease; with the master
stopped no renewal is granted):
  FAIL     a live holder reads ready later than t_pause + H + slack while the
           master is stopped (its await lost readiness after that, or kept it
           over a window covering that instant).
  UNKNOWN  a holder whose change is "not answering" (an exit: untyped until
           the holder's last-exit record exists, so the attribution is
           UNKNOWN by rule); an await without a covered window; no pause.
  PASS     every holder read not ready (lease_not_held, the fence proven by
           its own answer) within t_pause + H + slack.

pause_holder (rule: the fence latches; a holder fenced across the pause never
serves again in that incarnation, whatever the master answers):
  FAIL     a ready read of the paused volume after t_pause whose owner (pid,
           start) is the incarnation that served before the pause; another
           live holder losing readiness.
  UNKNOWN  no ready read of the paused volume after the pause; no
           pre-pause owner; another holder's window not covered.
  PASS     the paused volume served again only from a new incarnation (or
           not at all within the run, reported), and every other holder kept
           its readiness over a covered window.

none (the twin): PASS only when every live holder kept its readiness over a
covered window.

Every mode: with --checks (history_check.py's JSON), a gating checker's
FAIL fails the cell, and any other answer than PASS (or its absence) makes it
UNKNOWN: the safety oracle (verify, durability) of the run.

  x3_judge.py HISTORY --fault pause_master|pause_holder|none [--volume v001]
              [--every 1] [--checks CHECKS.json --gating C0,DUR] [--json OUT]
"""
import argparse
import importlib.util
import json
import sys
from pathlib import Path

_HERE = Path(__file__).resolve().parent
_spec = importlib.util.spec_from_file_location('mr_table', _HERE.parent / 'scenarios' / 'v3block' / 'mr-table.py')
mt = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(mt)
_spec7 = importlib.util.spec_from_file_location('x7_judge', _HERE / 'x7_judge.py')
x7 = importlib.util.module_from_spec(_spec7)
_spec7.loader.exec_module(x7)


def host_validity(ttl_s, skew_s):
    return min(ttl_s, ttl_s - skew_s / 2.0)


def pause_step(recs, process):
    """(invoke, complete) of the last ok fault_apply of process, or None."""
    inv = {r['seq']: r for r in recs if r.get('kind') == 'invoke' and r.get('verb') == 'fault_apply'
           and (r.get('args') or {}).get('process') == process}
    found = None
    for r in recs:
        if r.get('kind') == 'complete' and r.get('of') in inv and r.get('outcome') == 'ok':
            found = (inv[r['of']], r)
    return found


def ready_reads(recs, vol):
    return [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'ready' and r.get('volume') == vol]


def covered(res, from_ns, to_ns):
    cf, ct = res.get('covered_from_mono_ns'), res.get('covered_to_mono_ns')
    gap, bound = res.get('max_gap_ms'), res.get('gap_bound_ms')
    return (isinstance(cf, int) and isinstance(ct, int) and cf <= from_ns and ct >= to_ns
            and isinstance(gap, int) and isinstance(bound, int) and gap <= bound and mt.whole_window(res))


def fold_checks(out, checks, gating):
    """The gating checkers' verdicts (history_check.py --json: one object per
    checker with its verdict); a gating checker missing from the file is
    UNKNOWN, and so is the cell without a readable checks file: it never
    passes without its safety oracle."""
    if checks is None:
        out['unknown'].append('no readable checkers result: the safety oracle (verify, durability) was not read')
        return
    for name in gating:
        c = checks.get(name) or {}
        v = c.get('verdict')
        if v == 'FAIL' and c.get('fail_kind') == 'coverage':
            out['unknown'].append('checker %s FAIL (coverage): not exercised by this run' % name)
        elif v == 'FAIL':
            out['fail'].append('checker %s FAIL' % name)
        elif v != 'PASS':
            out['unknown'].append('checker %s %s' % (name, v or 'missing'))


def judge(recs, fault, volume='v001', every_s=1.0, checks=None, gating=('C0',)):
    ttl_s, skew_s, source = x7.lease_settings(recs)
    h_s = host_validity(ttl_s, skew_s)
    slack_s = every_s + 1.0
    out = {'verdict': None, 'fault': fault, 'h_s': h_s, 'ttl_s': ttl_s, 'skew_s': skew_s, 'lease_source': source,
           'slack_s': slack_s, 'fail': [], 'unknown': [], 'volumes': []}
    t = mt.table(recs)
    raws = x7._awaits(recs)
    rows = list(zip(t['volumes'], raws))
    if not rows:
        out['unknown'].append('no live holder await in the history')
    if fault == 'none':
        for row, raw in rows:
            res = raw.get('result') or {}
            if row['readiness'] == 'lost':
                out['fail'].append('%s lost readiness with no fault: %s' % (row['volume'], row.get('at_change', mt.NR)))
            elif row['readiness'] != 'kept':
                out['unknown'].append('%s: %s' % (row['volume'], row.get('why', mt.NR)))
    elif fault == 'pause_master':
        step = pause_step(recs, 'blockmaster')
        if step is None:
            out['unknown'].append('no acknowledged pause of the blockmaster in the history')
        else:
            t_pause = step[1]['mono_ns']
            deadline = t_pause + int((h_s + slack_s) * 1e9)
            bound = (step[1].get('result') or {}).get('bound_seconds')
            out['pause_bound_seconds'] = bound if bound is not None else mt.NR
            step_s = (step[1]['mono_ns'] - step[0]['mono_ns']) / 1e9
            if not isinstance(bound, (int, float)) or step_s + h_s + slack_s >= bound:
                out['unknown'].append('pause shorter than the bound it judges: bound %s s, needs more than the step (%.3f s) + H + slack = %.3f s' % (
                    bound, step_s, step_s + h_s + slack_s))
                rows = []
            for row, raw in rows:
                res = raw.get('result') or {}
                ch = res.get('change') or {}
                first = ch.get('first') or {}
                if row['readiness'] == 'lost':
                    if first.get('mono_ns', 0) > deadline:
                        out['fail'].append('%s read ready until %.3f s after the pause, past H + slack = %.1f s: served past its lease' % (
                            row['volume'], (first['mono_ns'] - t_pause) / 1e9, h_s + slack_s))
                    elif row.get('fence', '').startswith('proven'):
                        out['volumes'].append({'volume': row['volume'], 'judged': 'pass',
                                               'fenced_s': round((first['mono_ns'] - t_pause) / 1e9, 3)})
                    else:
                        out['unknown'].append('%s stopped answering %.3f s after the pause (%s): an exit, untyped until the last-exit record exists' % (
                            row['volume'], (first.get('mono_ns', t_pause) - t_pause) / 1e9, row.get('at_change', mt.NR)))
                elif covered(res, t_pause, deadline):
                    out['fail'].append('%s kept its readiness over a covered window past H + slack = %.1f s after the pause: served past its lease' % (
                        row['volume'], h_s + slack_s))
                else:
                    out['unknown'].append('%s: no change and no covered window to t_pause + H + slack' % row['volume'])
    elif fault == 'pause_holder':
        name = 'blockvolume-a-%s' % volume
        step = pause_step(recs, name)
        if step is None:
            out['unknown'].append('no acknowledged pause of %s in the history' % name)
        else:
            t_pause = step[1]['mono_ns']
            bound = (step[1].get('result') or {}).get('bound_seconds')
            if not isinstance(bound, (int, float)) or bound <= h_s:
                out['unknown'].append('pause shorter than the bound it judges: bound %s s, needs more than H = %s s (the lease must run out while stopped)' % (
                    bound, h_s))
                fold_checks(out, checks, gating)
                out['verdict'] = 'FAIL' if out['fail'] else 'UNKNOWN'
                return out
            before = [r for r in ready_reads(recs, volume) if r['mono_ns'] <= step[0]['mono_ns']]
            st0 = mt.status_of(before[-1]) if before else {}
            owner = (st0.get('owner_pid'), st0.get('owner_start'))
            after = [r for r in ready_reads(recs, volume) if r['mono_ns'] > t_pause]
            if not owner[0] or not owner[1]:
                out['unknown'].append('%s: no owner named at the last ready read before the pause' % volume)
            elif not after:
                out['unknown'].append('%s: no ready read after the pause' % volume)
            else:
                stale = [r for r in after if mt.status_of(r).get('ready') is True
                         and (mt.status_of(r).get('owner_pid'), mt.status_of(r).get('owner_start')) == owner]
                if stale:
                    out['fail'].append('%s read ready %.3f s after the pause from the incarnation that was paused (pid %s): a fenced holder served again' % (
                        volume, (stale[0]['mono_ns'] - t_pause) / 1e9, owner[0]))
                else:
                    new = [r for r in after if mt.status_of(r).get('ready') is True]
                    out['volumes'].append({'volume': volume, 'judged': 'pass',
                                           'served_again': ('from a new incarnation %.3f s after the pause' % ((new[0]['mono_ns'] - t_pause) / 1e9))
                                           if new else 'not within the run'})
            end = t_pause + int(((step[1].get('result') or {}).get('bound_seconds', 0) + slack_s) * 1e9)
            for row, raw in rows:
                if row['volume'] == volume:
                    continue
                res = raw.get('result') or {}
                if row['readiness'] == 'lost':
                    out['fail'].append('%s lost readiness while another holder was paused: %s' % (row['volume'], row.get('at_change', mt.NR)))
                elif not covered(res, step[0]['mono_ns'], end):
                    out['unknown'].append('%s: no covered window over the pause' % row['volume'])
    else:
        raise ValueError('fault must be pause_master, pause_holder or none')
    fold_checks(out, checks, gating)
    out['verdict'] = 'FAIL' if out['fail'] else 'UNKNOWN' if out['unknown'] else 'PASS'
    return out


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument('history')
    ap.add_argument('--fault', required=True, choices=['pause_master', 'pause_holder', 'none'])
    ap.add_argument('--volume', default='v001')
    ap.add_argument('--every', type=float, default=1.0)
    ap.add_argument('--checks')
    ap.add_argument('--gating', default='C0', help='the checkers that gate the run, comma separated')
    ap.add_argument('--json')
    a = ap.parse_args(argv)
    checks = None
    if a.checks:
        try:
            with open(a.checks, encoding='utf-8') as f:
                checks = json.load(f)
        except (OSError, ValueError):
            checks = None  # judged UNKNOWN: no readable oracle
    j = judge(mt.load(a.history), a.fault, a.volume, a.every, checks, [g for g in a.gating.split(',') if g])
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump(j, f, indent=1)
    sys.stdout.write('X3 %s %s: H = %s s (TTL %s s, skew %s s: %s)\n' % (
        a.fault, j['verdict'], j['h_s'], j['ttl_s'], j['skew_s'], j['lease_source']))
    for r in j['fail']:
        sys.stdout.write('  FAIL: %s\n' % r)
    for r in j['unknown']:
        sys.stdout.write('  UNKNOWN: %s\n' % r)
    return 0 if j['verdict'] == 'PASS' else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
