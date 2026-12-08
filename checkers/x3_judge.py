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
stopped no renewal is granted; the product's fence is the holder's exit 75
at lease expiry, and the unit starts it again). Per live holder, with P the
pause's bound_seconds, deadline = t_pause + H + slack, the continue at the
earliest the pause's invoke + P (C):
  FAIL     its first exit after the pause (the unit's record: unit_restart
           or holder_exit, the pre-pause owner's pid when one is named) has
           another status than 75; or lies wholly after the deadline; or
           wholly before the validity floor (the pause's invoke + X7's
           V_min) at format level 1 (X7's floor rule); a ready read true
           later than the deadline and before C, the relaunched holder's
           included; no relaunch by the unit (holder_exit), a second exit
           wholly before C, or the relaunched holder stopped by the unit; an
           attach or restart of the volume by the runner after the pause;
           no ready read true within C + back_bound (--back-bound) while
           the history reads on past it; a write invoked later than C +
           back_bound answered other than ok; an ok write invoked after the
           deadline and completed before C (acknowledged under an expired
           lease).
  UNKNOWN  no unit record of the holder; an exit window that holds the
           deadline or the floor (or a floor at another format level); a
           second exit whose window holds C; readiness not covered over
           [t_pause, C] (ready reads further apart than the await's gap
           bound, or none near either end); no ready read true after C in
           the history; no ok write after C; the master's restore not ok;
           a not_judgeable record; no back bound given.
  PASS     otherwise, with the gating checkers deciding. What the relaunched
           holder did while the master was stopped is recorded under
           observations (its ready reads' answers), never judged.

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

  The exit and the relaunch (the holder runs as a unit with the product's
  restart policy; the runner never relaunches it). V is H (the holder serves
  at most V after its last renewal), M one renewal interval, V/3 + 2 s (core/
  host/volume/workspace_lease.go:139 renewDelay, a third of the validity
  after the last renewal; :380 each renewal call bounded at 2 s): the last
  renewal lies up to M before the pause, so a pause of P seconds (the
  pause's bound_seconds) expires the lease while stopped when P >= V + M,
  and never when P < V - M.
  P >= V + M   exactly one exit of the paused incarnation, status EXIT_FENCED
               (75), after the continue: the restore's record (exited true:
               the pause helper saw it running after its continue) or the
               unit's relaunch record (unit_restart, old_pid the paused pid,
               its exit window after the restore's completion); and exactly
               one relaunch by the unit (source systemd). FAIL: no exit; no
               relaunch (a holder_exit: the unit stopped it); a second
               relaunch or an exit of the relaunched holder; another status.
               The writer's error window: every write of the paused volume
               invoked later than the continue (at the earliest, the pause's
               invoke + P) + RestartSec + the reattach bound
               (--reattach-seconds, the cell's) answers ok, else FAIL; no ok
               write invoked after the continue is UNKNOWN (its end not
               shown). No write acknowledged under the expired lease: an ok
               write of the paused volume INVOKED after t_pause (the stop
               has landed) and completed before the relaunch (its launch_ts
               - exit_ts_u) FAILS: only the paused incarnation could have
               answered it. A write invoked before the stop is not judged by
               this rule: its completion also waits for the runner's status
               read after the device write (lsn_after), so it may complete
               seconds after an acknowledgement given before the stop.
  P <  V - M   no exit: an exit (the restore's, a unit_restart or a
               holder_exit of the paused incarnation) FAILS.
  between      either answer is allowed; the verdict's exit_band says so.
  UNKNOWN      the restore not ok (the environment is not known); a relaunch
               by the runner's own path (an attach or restart of the volume
               after the pause: not accepted); a not_judgeable record (the
               run's unit evidence or its teardown); an exit window that
               holds the restore's continue; the restore and the unit's read
               disagreeing on the status. The exit alone never passes the
               cell: the gating checkers (DUR among them) stay deciding.
  The fence latch above is judged only when P >= V + M.

none (the twin): PASS only when every live holder kept its readiness over a
covered window.

Every mode: with --checks (history_check.py's JSON), a gating checker's
FAIL fails the cell, and any other answer than PASS (or its absence) makes it
UNKNOWN: the safety oracle (verify, durability) of the run.

  x3_judge.py HISTORY --fault pause_master|pause_holder|none [--volume v001]
              [--every 1] [--checks CHECKS.json --gating C0,DUR]
              [--reattach-seconds S] [--back-bound S] [--json OUT]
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


# The holder's exit when it finds its lease expired (the fence), and one
# renewal call's bound (core/host/volume/workspace_lease.go:380).
EXIT_FENCED = 75
RENEW_CALL_S = 2.0


def renewal_interval(v_s):
    """M: a renewal a third of the validity after the last one, plus one
    call's bound (core/host/volume/workspace_lease.go:139, :380)."""
    return v_s / 3.0 + RENEW_CALL_S


def restore_step(recs, process, after_ns):
    """(invoke, complete or None) of the last fault_restore of process
    invoked after after_ns, or None."""
    found, inv = None, {}
    for r in recs:
        if r.get('verb') != 'fault_restore':
            continue
        if r.get('kind') == 'invoke' and (r.get('args') or {}).get('process') == process and r.get('mono_ns', 0) > after_ns:
            inv[r['seq']] = r
            found = (r, None)
        elif r.get('kind') == 'complete' and r.get('of') in inv and found and found[0]['seq'] == r['of']:
            found = (found[0], r)
    return found


def writes(recs, vol):
    """[(invoke, complete or None)] of the volume's writes, in invoke order."""
    inv, comp = [], {}
    for r in recs:
        if r.get('verb') == 'write' and r.get('kind') == 'invoke' and r.get('volume') == vol:
            inv.append(r)
        elif r.get('verb') == 'write' and r.get('kind') == 'complete':
            comp[r.get('of')] = r
    return [(i, comp.get(i['seq'])) for i in inv]


def gates(out, recs, t_inv, volume):
    """The run's gate (not_judgeable) and the runner's own relaunches of
    volume (None: every volume) after t_inv; returns the runner's."""
    for r in recs:
        if r.get('verb') == 'not_judgeable':
            out['unknown'].append('not judgeable (seq %s): %s' % (r.get('seq'), '; '.join((r.get('result') or {}).get('reasons') or [])))
    return [r for r in recs if r.get('kind') == 'invoke' and r.get('verb') in ('attach', 'restart')
            and (volume is None or r.get('volume') == volume) and r.get('mono_ns', 0) > t_inv]


def judge_master(out, recs, step, rows, h_s, slack_s, ttl_s, skew_s, back_s):
    """The pause_master rules (the docstring), per live holder."""
    t_inv, t_pause = step[0]['mono_ns'], step[1]['mono_ns']
    bound = (step[1].get('result') or {}).get('bound_seconds')
    out['pause_bound_seconds'] = bound if bound is not None else mt.NR
    deadline = t_pause + int((h_s + slack_s) * 1e9)
    if not isinstance(bound, (int, float)) or t_inv + int(bound * 1e9) <= deadline:
        out['unknown'].append('pause shorter than the bound it judges: bound %s s, needs more than the step + H + slack = %.3f s' % (
            bound, (deadline - t_inv) / 1e9))
        return
    c_early = t_inv + int(bound * 1e9)
    vmin_s = x7.v_min(ttl_s, skew_s)
    floor = t_inv + int(vmin_s * 1e9)
    level, level_why = x7.cluster_level(recs, step[0]['seq'])
    out['master_pause'] = {'deadline_s': round(h_s + slack_s, 3), 'continue_earliest_s': bound, 'v_min_s': vmin_s,
                           'format_level': level, 'back_bound_s': back_s}
    out['observations'] = {}
    for r in gates(out, recs, t_inv, None):
        out['fail'].append('%s of %s by the runner at seq %s after the pause: only the unit relaunches a holder' % (r['verb'], r.get('volume'), r['seq']))
    rs = restore_step(recs, 'blockmaster', t_inv)
    if rs is None or rs[1] is None or rs[1].get('outcome') != 'ok':
        out['unknown'].append('the restore of the master pause %s: the environment is not known after it' % (
            'is missing' if rs is None else 'did not complete' if rs[1] is None else 'answered %s (seq %s)' % (rs[1].get('outcome'), rs[1]['seq'])))
    if not isinstance(back_s, (int, float)):
        out['unknown'].append('no back bound given (--back-bound): ready again and the writers after the continue are not judged')
    end = max((r.get('mono_ns', 0) for r in recs), default=0)
    for row, _ in rows:
        vol = row['volume']
        reads = ready_reads(recs, vol)
        before = [r for r in reads if r['mono_ns'] <= t_inv]
        owner = str(mt.status_of(before[-1]).get('owner_pid') or '') if before else ''
        units = sorted((r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'unit_restart' and r.get('volume') == vol),
                       key=lambda r: (r.get('result') or {}).get('exit_ts', 0))
        gone = [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'holder_exit' and r.get('volume') == vol]
        first = [u for u in units if not owner or str((u.get('result') or {}).get('old_pid', '')) == owner]
        v = {'volume': vol}
        out['volumes'].append(v)
        # 1. the exit: status 75, at or before the deadline, not below the floor
        if not first:
            g = [x for x in gone if not owner or str((x.get('result') or {}).get('pid', '')) == owner]
            if g:
                out['fail'].append('%s exited (status %s, holder_exit seq %s) and the unit did not relaunch it' % (
                    vol, (g[0].get('result') or {}).get('exit_status'), g[0]['seq']))
            else:
                out['unknown'].append('%s: no unit record of its exit after the master pause' % vol)
            continue
        u = first[0].get('result') or {}
        st, ets, eu = u.get('exit_status'), u.get('exit_ts'), u.get('exit_ts_u')
        v['exit_status'], v['relaunch_seq'] = st, first[0]['seq']
        if u.get('source') != 'systemd':
            out['fail'].append('%s: the relaunch (seq %s) is not the unit\'s (source %s)' % (vol, first[0]['seq'], u.get('source')))
        if st != EXIT_FENCED:
            out['fail'].append('%s exited with status %s after the master pause, not %d (the fence)' % (vol, st, EXIT_FENCED))
        if not (isinstance(ets, int) and isinstance(eu, int)):
            out['unknown'].append('%s: its exit record has no usable time (exit_ts %r, exit_ts_u %r)' % (vol, ets, eu))
        else:
            lo, hi = ets - eu, ets + eu
            v['exit_s'] = round((ets - t_pause) / 1e9, 3)
            if lo > deadline:
                out['fail'].append('%s exited %.3f s after the master pause, past H + slack = %.1f s: served past its lease' % (
                    vol, (lo - t_pause) / 1e9, h_s + slack_s))
            elif hi > deadline:
                out['unknown'].append('%s: its exit window (%.3f +/- %.3f s) holds H + slack after the pause' % (vol, (ets - t_pause) / 1e9, eu / 1e9))
            if hi < floor:
                if level == x7.FLOOR_LEVEL:
                    out['fail'].append('%s exited %.3f s after the master pause, below the validity floor V_min = %s s (X7\'s floor rule)' % (
                        vol, (hi - t_inv) / 1e9, vmin_s))
                else:
                    out['unknown'].append('%s exited below the validity floor at format level %s (%s): not attributed (X7\'s floor rule)' % (
                        vol, level, level_why))
            elif lo < floor:
                out['unknown'].append('%s: its exit window holds the validity floor V_min = %s s' % (vol, vmin_s))
        # 3. one relaunch: no second exit before the continue, no stop by the unit
        if len(first) > 1:
            out['fail'].append('%s: %d relaunches of its pre-pause holder' % (vol, len(first)))
        new_pid = str(u.get('new_pid', ''))
        for r in units:
            x = r.get('result') or {}
            if str(x.get('old_pid', '')) != new_pid:
                continue
            e2, e2u = x.get('exit_ts'), x.get('exit_ts_u')
            if isinstance(e2, int) and isinstance(e2u, int) and e2 + e2u < c_early:
                out['fail'].append('%s: the relaunched holder (pid %s) exited again (status %s, seq %s) before the master continued' % (
                    vol, new_pid, x.get('exit_status'), r['seq']))
            elif isinstance(e2, int) and isinstance(e2u, int) and e2 - e2u <= c_early:
                out['unknown'].append('%s: the relaunched holder\'s exit (seq %s) has a window holding the continue' % (vol, r['seq']))
            else:
                out['unknown'].append('%s: the relaunched holder exited again after the continue (status %s, seq %s): not a rule of this row, reported' % (
                    vol, x.get('exit_status'), r['seq']))
        for r in gone:
            if str((r.get('result') or {}).get('pid', '')) == new_pid:
                out['fail'].append('%s: the unit stopped the relaunched holder (holder_exit seq %s, %s)' % (
                    vol, r['seq'], (r.get('result') or {}).get('active_state')))
        # 2. no ready true past the deadline while the master is stopped
        late = [r for r in reads if deadline < r['mono_ns'] < c_early and mt.status_of(r).get('ready') is True]
        if late:
            out['fail'].append('%s read ready %.3f s after the master pause, past H + slack = %.1f s, before the continue (pid %s): served with no lease' % (
                vol, (late[0]['mono_ns'] - t_pause) / 1e9, h_s + slack_s, mt.status_of(late[0]).get('owner_pid')))
        # coverage of [t_pause, C]
        win = [r for r in reads if t_pause <= r['mono_ns'] <= c_early]
        gap_bound = int(slack_s * 1e9)
        pts = [t_pause] + sorted(r['mono_ns'] for r in win) + [c_early]
        if not win or max(b - a for a, b in zip(pts, pts[1:])) > gap_bound:
            out['unknown'].append('%s: readiness not covered over the pause (ready reads further apart than %.1f s)' % (vol, slack_s))
        # the observation: what the relaunched holder answered while the master was stopped
        launch = u.get('launch_ts')
        if isinstance(launch, int):
            seen = {}
            for r in reads:
                if launch <= r['mono_ns'] < c_early:
                    stt = mt.status_of(r)
                    k = 'ready' if stt.get('ready') is True else (stt.get('not_ready_reason') or ('no answer: ' + str(stt.get('error') or '')[:60]))
                    seen[k] = seen.get(k, 0) + 1
            out['observations'][vol] = {'relaunched_pid': new_pid, 'reads_while_master_stopped': seen}
        if not isinstance(back_s, (int, float)):
            continue
        back_end = c_early + int(back_s * 1e9)
        # 4. ready again within back_bound; the writer's errors end by then
        again = [r for r in reads if r['mono_ns'] >= c_early and mt.status_of(r).get('ready') is True]
        if not again or again[0]['mono_ns'] > back_end:
            if end > back_end:
                out['fail'].append('%s not ready again within back_bound = %s s of the continue' % (vol, back_s))
            else:
                out['unknown'].append('%s: the history ends before it reads ready again after the continue' % vol)
        ws = writes(recs, vol)
        bad = [(i, c) for i, c in ws if i['mono_ns'] > back_end and (c is None or c.get('outcome') != 'ok')]
        for i, c in bad[:2]:
            out['fail'].append('%s: write seq %s invoked %.3f s after the continue answered %s: past back_bound = %s s' % (
                vol, i['seq'], (i['mono_ns'] - c_early) / 1e9, 'nothing' if c is None else c.get('outcome'), back_s))
        if not any(i['mono_ns'] > c_early and c is not None and c.get('outcome') == 'ok' for i, c in ws):
            out['unknown'].append('%s: no ok write after the continue: its writer\'s error window is not shown to end' % vol)
        # 5. no write acknowledged under an expired lease
        for i, c in ws:
            if c is not None and c.get('outcome') == 'ok' and i['mono_ns'] > deadline and c['mono_ns'] < c_early:
                out['fail'].append('%s: write seq %s invoked after H + slack and acknowledged before the master continued: under an expired lease' % (
                    vol, i['seq']))


def judge_exit(out, recs, step, volume, bound, h_s, slack_s, reattach_s):
    """The exit and relaunch rules of a holder pause (the docstring's
    P >= V + M / P < V - M / between). Appends to out; returns nothing."""
    v_s = h_s
    m_s = renewal_interval(v_s)
    t_inv, t_pause = step[0]['mono_ns'], step[1]['mono_ns']
    band = 'must_exit' if bound >= v_s + m_s else 'no_exit' if bound < v_s - m_s else 'either'
    out['exit_band'] = {'band': band, 'pause_s': bound, 'V_s': v_s, 'M_s': round(m_s, 3),
                        'must_exit_from_s': round(v_s + m_s, 3), 'no_exit_below_s': round(v_s - m_s, 3)}
    if band == 'either':
        out['exit_band']['note'] = ('pause of %s s between V - M = %.1f s and V + M = %.1f s: an exit or none, either answer is allowed'
                                    % (bound, v_s - m_s, v_s + m_s))
    for r in gates(out, recs, t_inv, volume):
        out['unknown'].append('%s of %s by the runner at seq %s after the pause: not accepted (only the unit\'s restart policy relaunches the holder)'
                              % (r['verb'], volume, r['seq']))
    paused_pid = str((step[1].get('result') or {}).get('pid', ''))
    rs = restore_step(recs, (step[0].get('args') or {}).get('process'), t_inv)
    if rs is None or rs[1] is None or rs[1].get('outcome') != 'ok':
        out['unknown'].append('the restore of the pause %s: the environment is not known after it' % (
            'is missing' if rs is None else 'did not complete' if rs[1] is None else 'answered %s (seq %s)' % (rs[1].get('outcome'), rs[1]['seq'])))
        return
    res = rs[1].get('result') or {}
    if str(res.get('pid', '')) != paused_pid:
        out['unknown'].append('the restore (seq %s) names pid %s, the pause pid %s' % (rs[1]['seq'], res.get('pid'), paused_pid))
        return
    units = [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'unit_restart' and r.get('volume') == volume]
    first = [u for u in units if str((u.get('result') or {}).get('old_pid', '')) == paused_pid]
    gone = [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'holder_exit' and r.get('volume') == volume
            and str((r.get('result') or {}).get('pid', '')) == paused_pid]
    exited = res.get('exited') is True
    if band == 'no_exit':
        if exited or first or gone:
            out['fail'].append('%s exited after a pause of %s s, shorter than V - M = %.1f s (its lease was still valid at the continue)' % (
                volume, bound, v_s - m_s))
        return
    if band == 'either':
        return
    # band must_exit
    status = None
    if exited:
        status = res.get('exit_status')
        out['exit'] = {'source': 'restore', 'seq': rs[1]['seq'], 'exit_status': status}
    elif first:
        u = first[0].get('result') or {}
        ets, eu = u.get('exit_ts'), u.get('exit_ts_u')
        if not (isinstance(ets, int) and isinstance(eu, int)) or ets - eu <= rs[1]['mono_ns']:
            out['unknown'].append('%s: the unit read (seq %s) puts its exit at %s +/- %s, not wholly after the restore\'s continue (seq %s): the exit window holds the continue' % (
                volume, first[0]['seq'], ets, eu, rs[1]['seq']))
            return
        status = u.get('exit_status')
        out['exit'] = {'source': 'unit_restart', 'seq': first[0]['seq'], 'exit_status': status}
    elif gone:
        status = (gone[0].get('result') or {}).get('exit_status')
        out['exit'] = {'source': 'holder_exit', 'seq': gone[0]['seq'], 'exit_status': status}
    else:
        out['fail'].append('%s did not exit after a pause of %s s, at least V + M = %.1f s: the incarnation ran on past its lease' % (
            volume, bound, v_s + m_s))
        return
    if status != EXIT_FENCED:
        out['fail'].append('%s exited with status %s after the pause, not %d (the fence)' % (volume, status, EXIT_FENCED))
    if exited and first and (first[0].get('result') or {}).get('exit_status') != status:
        out['unknown'].append('%s: the restore records status %s, the unit read (seq %s) %s' % (
            volume, status, first[0]['seq'], (first[0].get('result') or {}).get('exit_status')))
    if not first:
        out['fail'].append('%s was not relaunched by the unit after its exit (%s)' % (
            volume, 'holder_exit seq %s: the unit stopped it' % gone[0]['seq'] if gone else 'no unit_restart of the paused pid'))
        return
    u = first[0].get('result') or {}
    if u.get('source') != 'systemd':
        out['unknown'].append('%s: the relaunch (seq %s) is not the unit\'s (source %s): not accepted' % (volume, first[0]['seq'], u.get('source')))
    if len(first) > 1:
        out['fail'].append('%s: %d relaunches of the paused pid' % (volume, len(first)))
    new_pid = str(u.get('new_pid', ''))
    again = [r for r in units if str((r.get('result') or {}).get('old_pid', '')) == new_pid]
    again_gone = [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'holder_exit' and r.get('volume') == volume
                  and str((r.get('result') or {}).get('pid', '')) == new_pid]
    if again or again_gone:
        out['fail'].append('%s: the relaunched holder (pid %s) exited again (seq %s): a second relaunch or a stop' % (
            volume, new_pid, (again + again_gone)[0]['seq']))
    out['relaunch'] = {'seq': first[0]['seq'], 'new_pid': new_pid, 'restart_sec': u.get('restart_sec'), 'launch_ts': u.get('launch_ts')}
    # No write acknowledged under the expired lease.
    launch, eu = u.get('launch_ts'), u.get('exit_ts_u')
    ws = writes(recs, volume)
    if not (isinstance(launch, int) and isinstance(eu, int)):
        out['unknown'].append('%s: the relaunch records no launch time: acknowledgements before it are not judged' % volume)
    else:
        for i, c in ws:
            if c is not None and c.get('outcome') == 'ok' and i['mono_ns'] > t_pause and c['mono_ns'] < launch - eu:
                out['fail'].append('%s: write seq %s invoked %.3f s after the pause and acknowledged before the relaunch: only the paused incarnation could answer it, under its expired lease' % (
                    volume, i['seq'], (i['mono_ns'] - t_pause) / 1e9))
    # The writer's error window.
    rsec = u.get('restart_sec')
    if not isinstance(reattach_s, (int, float)) or not isinstance(rsec, (int, float)):
        out['unknown'].append('%s: no reattach bound stated (--reattach-seconds) or no RestartSec recorded: the writer\'s error window is not judged' % volume)
        return
    c_early = t_inv + int(bound * 1e9)
    end = c_early + int((rsec + reattach_s) * 1e9)
    out['writer_window'] = {'continue_earliest_ns': c_early, 'bound_s': rsec + reattach_s, 'restart_sec': rsec, 'reattach_s': reattach_s}
    late = [(i, c) for i, c in ws if i['mono_ns'] > end and (c is None or c.get('outcome') != 'ok')]
    for i, c in late[:3]:
        out['fail'].append('%s: write seq %s invoked %.3f s after the continue answered %s: past RestartSec + reattach = %s s' % (
            volume, i['seq'], (i['mono_ns'] - c_early) / 1e9, 'nothing' if c is None else c.get('outcome'), rsec + reattach_s))
    if len(late) > 3:
        out['fail'].append('%s: %d more writes like it' % (volume, len(late) - 3))
    if not any(i['mono_ns'] > c_early and c is not None and c.get('outcome') == 'ok' for i, c in ws):
        out['unknown'].append('%s: no ok write invoked after the continue: the end of the writer\'s error window is not shown' % volume)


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


def judge(recs, fault, volume='v001', every_s=1.0, checks=None, gating=('C0',), reattach_s=None, back_s=None):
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
        for r in recs:
            if r.get('kind') == 'observe' and r.get('verb') in ('unit_restart', 'holder_exit'):
                out['fail'].append('%s: %s at seq %s with no fault (status %s)' % (
                    r.get('volume'), r['verb'], r['seq'], (r.get('result') or {}).get('exit_status')))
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
            judge_master(out, recs, step, rows, h_s, slack_s, ttl_s, skew_s, back_s)
    elif fault == 'pause_holder':
        name = 'blockvolume-a-%s' % volume
        step = pause_step(recs, name)
        if step is None:
            out['unknown'].append('no acknowledged pause of %s in the history' % name)
        else:
            t_pause = step[1]['mono_ns']
            bound = (step[1].get('result') or {}).get('bound_seconds')
            if isinstance(bound, (int, float)):
                judge_exit(out, recs, step, volume, bound, h_s, slack_s, reattach_s)
            if not isinstance(bound, (int, float)) or bound < h_s + renewal_interval(h_s):
                out['unknown'].append('pause shorter than the bound it judges: bound %s s, needs at least V + M = %.1f s (H and one renewal interval: the lease surely runs out while stopped)' % (
                    bound, h_s + renewal_interval(h_s)))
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
    ap.add_argument('--reattach-seconds', type=float, help='pause_holder: the cell\'s reattach bound after RestartSec')
    ap.add_argument('--back-bound', type=float, help='pause_master: ready again, and the writers ok, within this many seconds of the continue')
    ap.add_argument('--json')
    a = ap.parse_args(argv)
    checks = None
    if a.checks:
        try:
            with open(a.checks, encoding='utf-8') as f:
                checks = json.load(f)
        except (OSError, ValueError):
            checks = None  # judged UNKNOWN: no readable oracle
    j = judge(mt.load(a.history), a.fault, a.volume, a.every, checks, [g for g in a.gating.split(',') if g], a.reattach_seconds, a.back_bound)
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
