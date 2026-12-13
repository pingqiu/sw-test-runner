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

  continue the witnessed bounds [lo, hi] of the pause's continue: lo, the
           earlier of the pause's invoke + bound_seconds (its helper sleeps
           the bound after it is launched) and the restore's invoke (the
           restore's own SIGCONT); hi, the restore's complete when it
           answered ok (continued by then). A read or a write inside
           [lo, hi] proves neither "still stopped" nor "continued": one that
           would break a rule on one side of it (a ready read by any but
           the pre-pause owner before the deadline, a write acknowledged
           past the deadline) is UNKNOWN, and no later read or write
           settles it; none counts for a recovery. A deadline measured
           from the continue (back_bound, the writer's window) is itself a
           band [lo + b, hi + b]: a failed write invoked inside it is
           UNKNOWN. "Not ready again" is judged from readiness reads only:
           a read past the deadline, with reads from hi on no further apart
           than slack; no such read, or a gap, is UNKNOWN.
  identity a process is its pid AND start time: the paused incarnation
           (the pause's pid and pid_start), the pre-pause owner (owner_pid,
           owner_start of the last ready read before the pause), a unit
           record's old/new pid and start. A record naming no start time,
           or the same pid with another start time, joins nothing: UNKNOWN.

pause_master (rule: no holder serves past its lease; with the master
stopped no renewal is granted; the product's fence is the holder's exit 75
at lease expiry, and the unit starts it again). Per live holder, with
deadline = t_pause + H + slack:
  FAIL     the pre-pause owner's exit (the unit's record joined by identity:
           unit_restart or holder_exit) has another status than 75; or lies
           wholly after the deadline; or wholly before the validity floor
           (the pause's invoke + X7's V_min) at format level 1 (X7's floor
           rule). While the master is surely stopped (t_pause, lo): a ready
           read true from the pre-pause owner later than the deadline, or
           from any other identity at any time (the relaunched holder holds
           no grant), or naming no owner later than the deadline. No
           relaunch by the unit (holder_exit), a second exit wholly before
           lo, or the relaunched holder stopped by the unit. No ready read
           true from the unit's relaunched holder (or its own relaunches)
           by hi + back_bound (--back-bound) while the history reads on past
           it; a write invoked later than hi + back_bound answered other
           than ok; an ok write invoked after the deadline and completed
           before lo (acknowledged under an expired lease).
  UNKNOWN  no owner identity before the pause; no unit record of the
           holder, or one naming no identity or a conflicting one; an exit
           window that holds the deadline or the floor (or a floor at
           another format level); a second exit whose window holds the
           continue; a ready read naming no owner before the deadline;
           readiness not covered over [t_pause, lo] (ready reads further
           apart than slack); the first ready read after hi past lo +
           back_bound but by hi + back_bound; no ready read true after hi in
           the history; no ok write after hi; the master's restore not ok;
           an attach or restart by the runner after the pause (the
           harness's own action, never a product FAIL); a not_judgeable
           record; no back bound given.
  PASS     otherwise, with the gating checkers deciding (DUR always among
           them). What the relaunched holder answered while the master was
           stopped is recorded under observations; a ready-true answer of it
           there is judged by the rule above, every other answer is not.

pause_holder (rule: the fence latches; a holder fenced across the pause never
serves again in that incarnation, whatever the master answers):
  FAIL     a ready read of the paused volume after t_pause whose owner (pid,
           start) is the incarnation that served before the pause; another
           live holder losing readiness.
  UNKNOWN  no ready read true of the paused volume after the pause; no
           pre-pause owner identity, or one other than the pause's; a ready
           read naming no owner, or an owner neither the paused incarnation
           nor the unit's relaunch; no ready read true from the relaunch;
           another holder's window not covered.
  PASS     the paused volume served again only from the unit's relaunch
           (identity joined), and every other holder kept its readiness over
           a covered window.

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
               unit's relaunch record (unit_restart, old pid and start the
               paused incarnation's, its exit window after the restore's
               completion), every source that read it naming one status (a
               disagreement, in either direction, is UNKNOWN and no status is
               judged); and exactly
               one relaunch by the unit (source systemd). FAIL: no exit; no
               relaunch (a holder_exit: the unit stopped it); a second
               relaunch or an exit of the relaunched holder; another status.
               The writer's error window: every write of the paused volume
               invoked later than the continue's witnessed latest time (hi)
               + RestartSec + the reattach bound
               (--reattach-seconds, the cell's) answers ok, else FAIL; no ok
               write invoked after hi is UNKNOWN (its end not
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
               holds the restore's continue; the sources disagreeing on the
               status; the pause or a unit record naming no identity, or a
               conflicting one. The exit alone never passes the
               cell: the gating checkers (DUR among them) stay deciding.
  The fence latch above is judged only when P >= V + M.

none (the twin): PASS only when every live holder kept its readiness over a
covered window.

Every mode: with --checks (history_check.py's JSON), a gating checker's
FAIL fails the cell, and any other answer than PASS (or its absence) makes it
UNKNOWN: the safety oracle (verify, durability) of the run. The two pauses
always gate on DUR, whether the caller names it or not.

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


def ident(pid, start):
    """A process identity (pid, start time) as strings, or None when either
    is missing: a pid alone names no incarnation."""
    if pid in (None, '', 0, '0') or start in (None, '', 0, '0'):
        return None
    return (str(pid), str(start))


def unit_ids(r):
    """(old, new) identities of a unit_restart record."""
    x = r.get('result') or {}
    return ident(x.get('old_pid'), x.get('old_start')), ident(x.get('new_pid'), x.get('new_start'))


def exit_id(r):
    x = r.get('result') or {}
    return ident(x.get('pid'), x.get('start'))


def owner_id(r):
    st = mt.status_of(r)
    return ident(st.get('owner_pid'), st.get('owner_start'))


def unit_records(recs, vol):
    """The volume's unit_restart records (by exit time) and holder_exit records."""
    units = sorted((r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'unit_restart' and r.get('volume') == vol),
                   key=lambda r: (r.get('result') or {}).get('exit_ts', 0))
    gone = [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'holder_exit' and r.get('volume') == vol]
    return units, gone


def chain(units, first_new):
    """The identities the unit started from first_new on (first_new, then
    each relaunch of the last), in order."""
    ids, cur = [first_new], first_new
    while True:
        nxt = [unit_ids(r)[1] for r in units if unit_ids(r)[0] == cur and unit_ids(r)[1] is not None]
        if not nxt or nxt[0] in ids:
            return ids
        cur = nxt[0]
        ids.append(cur)


def continue_bounds(recs, step, process):
    """The witnessed bounds [lo, hi] of the pause's continue, and the restore
    (invoke, complete) or None. lo: the pause's helper sleeps the bound after
    it is launched (after the pause's invoke), and the restore's own SIGCONT
    comes after the restore's invoke: the earlier of the two. hi: the
    restore's complete when it answered ok (the process was continued, by
    the helper or by the restore, before it answered); None otherwise."""
    t_inv = step[0]['mono_ns']
    bound = (step[1].get('result') or {}).get('bound_seconds')
    lo = t_inv + int(bound * 1e9)
    rs = restore_step(recs, process, t_inv)
    hi = None
    if rs is not None:
        lo = min(lo, rs[0]['mono_ns'])
        if rs[1] is not None and rs[1].get('outcome') == 'ok':
            hi = rs[1]['mono_ns']
    return lo, hi, rs


def gates(out, recs, t_inv, volume):
    """The run's gate (not_judgeable) and the runner's own relaunches of
    volume (None: every volume) after t_inv, UNKNOWN: the harness's own
    action, never the product's."""
    for r in recs:
        if r.get('verb') == 'not_judgeable':
            out['unknown'].append('not judgeable (seq %s): %s' % (r.get('seq'), '; '.join((r.get('result') or {}).get('reasons') or [])))
    for r in recs:
        if (r.get('kind') == 'invoke' and r.get('verb') in ('attach', 'restart')
                and (volume is None or r.get('volume') == volume) and r.get('mono_ns', 0) > t_inv):
            out['unknown'].append('%s of %s by the runner at seq %s after the pause: not accepted (only the unit\'s restart policy relaunches the holder)'
                                  % (r['verb'], r.get('volume'), r['seq']))


def judge_master(out, recs, step, rows, h_s, slack_s, ttl_s, skew_s, back_s):
    """The pause_master rules (the docstring), per live holder."""
    t_inv, t_pause = step[0]['mono_ns'], step[1]['mono_ns']
    bound = (step[1].get('result') or {}).get('bound_seconds')
    out['pause_bound_seconds'] = bound if bound is not None else mt.NR
    deadline = t_pause + int((h_s + slack_s) * 1e9)
    if not isinstance(bound, (int, float)):
        out['unknown'].append('the pause records no bound: its continue is not bounded')
        return
    lo, hi, rs = continue_bounds(recs, step, 'blockmaster')
    if lo <= deadline:
        out['unknown'].append('pause shorter than the bound it judges: its continue may come %.3f s after the step, needs more than H + slack = %.3f s' % (
            (lo - t_pause) / 1e9, h_s + slack_s))
        return
    vmin_s = x7.v_min(ttl_s, skew_s)
    floor = t_inv + int(vmin_s * 1e9)
    level, level_why = x7.cluster_level(recs, step[0]['seq'])
    out['master_pause'] = {'deadline_s': round(h_s + slack_s, 3), 'continue_from_s': round((lo - t_pause) / 1e9, 3),
                           'continue_by_s': round((hi - t_pause) / 1e9, 3) if hi is not None else None,
                           'v_min_s': vmin_s, 'format_level': level, 'back_bound_s': back_s}
    out['observations'] = {}
    gates(out, recs, t_inv, None)
    if hi is None:
        out['unknown'].append('the restore of the master pause %s: when it continued is not known, so nothing after the pause\'s bound is judged' % (
            'is missing' if rs is None else 'did not complete' if rs[1] is None else 'answered %s (seq %s)' % (rs[1].get('outcome'), rs[1]['seq'])))
    if not isinstance(back_s, (int, float)):
        out['unknown'].append('no back bound given (--back-bound): ready again and the writers after the continue are not judged')
    end = max((r.get('mono_ns', 0) for r in recs), default=0)
    for row, _ in rows:
        vol = row['volume']
        reads = ready_reads(recs, vol)
        before = [r for r in reads if r['mono_ns'] <= t_inv]
        owner = owner_id(before[-1]) if before else None
        v = {'volume': vol}
        out['volumes'].append(v)
        if owner is None:
            out['unknown'].append('%s: no owner identity (pid and start time) at its last ready read before the pause: its exit and relaunch are not joined' % vol)
            continue
        units, gone = unit_records(recs, vol)
        first = [u for u in units if unit_ids(u)[0] == owner]
        clash = [r for r in units if unit_ids(r)[0] and unit_ids(r)[0][0] == owner[0] and unit_ids(r)[0] != owner] + \
                [x for x in gone if exit_id(x) and exit_id(x)[0] == owner[0] and exit_id(x) != owner]
        if clash:
            out['unknown'].append('%s: a unit record (seq %s) names pid %s with another start time than its pre-pause owner\'s (%s): the identities conflict' % (
                vol, clash[0]['seq'], owner[0], owner[1]))
            continue
        # 1. the exit: status 75, at or before the deadline, not below the floor
        if not first:
            g = [x for x in gone if exit_id(x) == owner]
            if g:
                out['fail'].append('%s exited (status %s, holder_exit seq %s) and the unit did not relaunch it' % (
                    vol, (g[0].get('result') or {}).get('exit_status'), g[0]['seq']))
            elif any(unit_ids(u)[0] is None for u in units) or any(exit_id(x) is None for x in gone):
                out['unknown'].append('%s: a unit record names no identity (pid and start time): the owner\'s exit is not joined' % vol)
            else:
                out['unknown'].append('%s: no unit record of its exit after the master pause' % vol)
            continue
        u = first[0].get('result') or {}
        st, ets, eu = u.get('exit_status'), u.get('exit_ts'), u.get('exit_ts_u')
        v['exit_status'], v['relaunch_seq'] = st, first[0]['seq']
        if u.get('source') != 'systemd':
            out['unknown'].append('%s: the relaunch (seq %s) is not the unit\'s (source %s): not accepted' % (vol, first[0]['seq'], u.get('source')))
        if st != EXIT_FENCED:
            out['fail'].append('%s exited with status %s after the master pause, not %d (the fence)' % (vol, st, EXIT_FENCED))
        if not (isinstance(ets, int) and isinstance(eu, int)):
            out['unknown'].append('%s: its exit record has no usable time (exit_ts %r, exit_ts_u %r)' % (vol, ets, eu))
        else:
            elo, ehi = ets - eu, ets + eu
            v['exit_s'] = round((ets - t_pause) / 1e9, 3)
            if elo > deadline:
                out['fail'].append('%s exited %.3f s after the master pause, past H + slack = %.1f s: served past its lease' % (
                    vol, (elo - t_pause) / 1e9, h_s + slack_s))
            elif ehi > deadline:
                out['unknown'].append('%s: its exit window (%.3f +/- %.3f s) holds H + slack after the pause' % (vol, (ets - t_pause) / 1e9, eu / 1e9))
            if ehi < floor:
                if level == x7.FLOOR_LEVEL:
                    out['fail'].append('%s exited %.3f s after the master pause, below the validity floor V_min = %s s (X7\'s floor rule)' % (
                        vol, (ehi - t_inv) / 1e9, vmin_s))
                else:
                    out['unknown'].append('%s exited below the validity floor at format level %s (%s): not attributed (X7\'s floor rule)' % (
                        vol, level, level_why))
            elif elo < floor:
                out['unknown'].append('%s: its exit window holds the validity floor V_min = %s s' % (vol, vmin_s))
        # 3. one relaunch: no second exit before the continue, no stop by the unit
        if len(first) > 1:
            out['fail'].append('%s: %d relaunches of its pre-pause holder' % (vol, len(first)))
        new = unit_ids(first[0])[1]
        if new is None:
            out['unknown'].append('%s: the relaunch (seq %s) names no new identity (pid and start time): the relaunched holder is not joined' % (vol, first[0]['seq']))
            continue
        for r in units:
            if unit_ids(r)[0] != new:
                continue
            x = r.get('result') or {}
            e2, e2u = x.get('exit_ts'), x.get('exit_ts_u')
            if isinstance(e2, int) and isinstance(e2u, int) and e2 + e2u < lo:
                out['fail'].append('%s: the relaunched holder (pid %s) exited again (status %s, seq %s) before the master continued' % (
                    vol, new[0], x.get('exit_status'), r['seq']))
            elif isinstance(e2, int) and isinstance(e2u, int) and (hi is None or e2 - e2u <= hi):
                out['unknown'].append('%s: the relaunched holder\'s exit (seq %s) has a window holding the continue' % (vol, r['seq']))
            else:
                out['unknown'].append('%s: the relaunched holder exited again after the continue (status %s, seq %s): not a rule of this row, reported' % (
                    vol, x.get('exit_status'), r['seq']))
        for r in gone:
            if exit_id(r) == new:
                out['fail'].append('%s: the unit stopped the relaunched holder (holder_exit seq %s, %s)' % (
                    vol, r['seq'], (r.get('result') or {}).get('active_state')))
        # 2. while the master is surely stopped (t_pause, lo): the pre-pause
        # owner serves at most to the deadline; no other holder serves.
        for r in reads:
            if not (t_pause < r['mono_ns'] < lo) or mt.status_of(r).get('ready') is not True:
                continue
            oid, at = owner_id(r), (r['mono_ns'] - t_pause) / 1e9
            if oid == owner:
                if r['mono_ns'] > deadline:
                    out['fail'].append('%s read ready %.3f s after the master pause from its pre-pause holder (pid %s), past H + slack = %.1f s, before the continue: served with no lease' % (
                        vol, at, owner[0], h_s + slack_s))
                    break
            elif oid is None:
                if r['mono_ns'] > deadline:
                    out['fail'].append('%s read ready %.3f s after the master pause (no owner named), past H + slack = %.1f s, before the continue: served with no lease' % (
                        vol, at, h_s + slack_s))
                    break
                out['unknown'].append('%s: a ready read %.3f s after the master pause names no owner: whose answer it is is not known' % (vol, at))
            else:
                out['fail'].append('%s read ready %.3f s after the master pause from pid %s, not its pre-pause holder, before the continue: a holder with no grant served' % (
                    vol, at, oid[0]))
                break
        # a ready read inside [lo, hi] may precede the continue or follow
        # it: unless it is the pre-pause owner's before the deadline (no
        # rule broken either way), it is UNKNOWN; a later read cannot place it
        top = lo if hi is None else hi
        for r in reads:
            if not (lo <= r['mono_ns'] <= top) or mt.status_of(r).get('ready') is not True:
                continue
            oid = owner_id(r)
            if oid == owner and r['mono_ns'] <= deadline:
                continue
            out['unknown'].append('%s: a ready read %.3f s after the master pause, from %s, lies inside the continue\'s window [%.3f, %.3f] s: '
                                  'before or after the continue is not known' % (
                                      vol, (r['mono_ns'] - t_pause) / 1e9, 'no owner named' if oid is None else 'pid %s' % oid[0],
                                      (lo - t_pause) / 1e9, (top - t_pause) / 1e9))
            break
        # coverage of [t_pause, lo]
        win = [r for r in reads if t_pause <= r['mono_ns'] <= lo]
        gap_bound = int(slack_s * 1e9)
        pts = [t_pause] + sorted(r['mono_ns'] for r in win) + [lo]
        if not win or max(b - a for a, b in zip(pts, pts[1:])) > gap_bound:
            out['unknown'].append('%s: readiness not covered over the pause (ready reads further apart than %.1f s)' % (vol, slack_s))
        # the observation: what the relaunched holder answered while the master was stopped
        launch = u.get('launch_ts')
        if isinstance(launch, int):
            seen = {}
            for r in reads:
                if launch <= r['mono_ns'] < lo:
                    stt = mt.status_of(r)
                    k = 'ready' if stt.get('ready') is True else (stt.get('not_ready_reason') or ('no answer: ' + str(stt.get('error') or '')[:60]))
                    seen[k] = seen.get(k, 0) + 1
            out['observations'][vol] = {'relaunched_pid': new[0], 'reads_while_master_stopped': seen}
        # 5. no write acknowledged while the lease surely expired and the master surely stopped
        ws = writes(recs, vol)
        for i, c in ws:
            if c is not None and c.get('outcome') == 'ok' and i['mono_ns'] > deadline and c['mono_ns'] < lo:
                out['fail'].append('%s: write seq %s invoked after H + slack and acknowledged before the master continued: under an expired lease' % (
                    vol, i['seq']))
            elif c is not None and c.get('outcome') == 'ok' and i['mono_ns'] > deadline and lo <= c['mono_ns'] <= (lo if hi is None else hi):
                out['unknown'].append('%s: write seq %s invoked after H + slack and acknowledged inside the continue\'s window: '
                                      'under an expired lease or not is not known' % (vol, i['seq']))
        if hi is None or not isinstance(back_s, (int, float)):
            continue
        # 4. after the continue (surely by hi): ready again from the unit's
        # relaunched holder within back_bound; the writer's errors end by then
        ids = chain(units, new)
        sure_by, sure_late = lo + int(back_s * 1e9), hi + int(back_s * 1e9)
        again = [r for r in reads if r['mono_ns'] > hi and mt.status_of(r).get('ready') is True and owner_id(r) in ids]
        v['continue_window_s'] = round((hi - lo) / 1e9, 3)
        if again and again[0]['mono_ns'] <= sure_by:
            pass
        elif again and again[0]['mono_ns'] <= sure_late:
            out['unknown'].append('%s read ready again %.3f s after the continue\'s earliest time: within back_bound = %s s of the continue or not, its window does not say' % (
                vol, (again[0]['mono_ns'] - lo) / 1e9, back_s))
        else:
            # not ready by sure_late: only readiness reads show it, read past
            # sure_late and no further apart than the gap bound from hi on
            past = [r for r in reads if r['mono_ns'] > sure_late]
            seen = sorted(r['mono_ns'] for r in reads if hi < r['mono_ns'] <= (past[0]['mono_ns'] if past else sure_late))
            if not past:
                out['unknown'].append('%s: no readiness read past back_bound after the continue: ready again or not is not shown' % vol)
            elif max(b - a for a, b in zip([hi] + seen, seen)) > gap_bound:
                out['unknown'].append('%s: readiness not covered after the continue (reads further apart than %.1f s before %.3f s): '
                                      'a late recovery is not shown' % (vol, slack_s, (past[0]['mono_ns'] - hi) / 1e9))
            else:
                out['fail'].append('%s not ready again within back_bound = %s s of the continue (from the unit\'s relaunched holder)' % (vol, back_s))
        unsure = [(i, c) for i, c in ws if sure_by < i['mono_ns'] <= sure_late and (c is None or c.get('outcome') != 'ok')]
        for i, c in unsure[:1]:
            out['unknown'].append('%s: write seq %s answered %s, invoked between the earliest and the latest back_bound deadline: '
                                  'past it or not is not known' % (vol, i['seq'], 'nothing' if c is None else c.get('outcome')))
        bad =[(i, c) for i, c in ws if i['mono_ns'] > sure_late and (c is None or c.get('outcome') != 'ok')]
        for i, c in bad[:2]:
            out['fail'].append('%s: write seq %s invoked %.3f s after the continue answered %s: past back_bound = %s s' % (
                vol, i['seq'], (i['mono_ns'] - hi) / 1e9, 'nothing' if c is None else c.get('outcome'), back_s))
        if not any(i['mono_ns'] > hi and c is not None and c.get('outcome') == 'ok' for i, c in ws):
            out['unknown'].append('%s: no ok write after the continue: its writer\'s error window is not shown to end' % vol)


def judge_exit(out, recs, step, volume, bound, h_s, slack_s, reattach_s):
    """The exit and relaunch rules of a holder pause (the docstring's
    P >= V + M / P < V - M / between). Appends to out; returns the
    relaunched identity (or None)."""
    v_s = h_s
    m_s = renewal_interval(v_s)
    t_inv, t_pause = step[0]['mono_ns'], step[1]['mono_ns']
    band = 'must_exit' if bound >= v_s + m_s else 'no_exit' if bound < v_s - m_s else 'either'
    out['exit_band'] = {'band': band, 'pause_s': bound, 'V_s': v_s, 'M_s': round(m_s, 3),
                        'must_exit_from_s': round(v_s + m_s, 3), 'no_exit_below_s': round(v_s - m_s, 3)}
    if band == 'either':
        out['exit_band']['note'] = ('pause of %s s between V - M = %.1f s and V + M = %.1f s: an exit or none, either answer is allowed'
                                    % (bound, v_s - m_s, v_s + m_s))
    gates(out, recs, t_inv, volume)
    pres = step[1].get('result') or {}
    paused = ident(pres.get('pid'), pres.get('pid_start'))
    if paused is None:
        out['unknown'].append('the pause (seq %s) names no identity (pid %s, start %s): its exit and relaunch are not joined' % (
            step[1]['seq'], pres.get('pid'), pres.get('pid_start')))
        return None
    lo, hi, rs = continue_bounds(recs, step, (step[0].get('args') or {}).get('process'))
    if hi is None:
        out['unknown'].append('the restore of the pause %s: the environment is not known after it' % (
            'is missing' if rs is None else 'did not complete' if rs[1] is None else 'answered %s (seq %s)' % (rs[1].get('outcome'), rs[1]['seq'])))
        return None
    res = rs[1].get('result') or {}
    if ident(res.get('pid'), res.get('pid_start')) != paused:
        out['unknown'].append('the restore (seq %s) names pid %s start %s, the pause pid %s start %s' % (
            rs[1]['seq'], res.get('pid'), res.get('pid_start'), paused[0], paused[1]))
        return None
    units, gone_all = unit_records(recs, volume)
    if any(unit_ids(u)[0] is None for u in units) or any(exit_id(x) is None for x in gone_all):
        out['unknown'].append('%s: a unit record names no identity (pid and start time): the exit and relaunch are not joined' % volume)
        return None
    first = [u for u in units if unit_ids(u)[0] == paused]
    gone = [x for x in gone_all if exit_id(x) == paused]
    clash = [r for r in units if unit_ids(r)[0][0] == paused[0] and unit_ids(r)[0] != paused] + \
            [x for x in gone_all if exit_id(x)[0] == paused[0] and exit_id(x) != paused]
    if clash:
        out['unknown'].append('%s: a unit record (seq %s) names pid %s with another start time than the paused incarnation\'s (%s): the identities conflict' % (
            volume, clash[0]['seq'], paused[0], paused[1]))
        return None
    exited = res.get('exited') is True
    if band == 'no_exit':
        if exited or first or gone:
            out['fail'].append('%s exited after a pause of %s s, shorter than V - M = %.1f s (its lease was still valid at the continue)' % (
                volume, bound, v_s - m_s))
        return None
    if band == 'either':
        return None
    # band must_exit: the exit after the continue, from every source that read it
    if not (exited or first or gone):
        out['fail'].append('%s did not exit after a pause of %s s, at least V + M = %.1f s: the incarnation ran on past its lease' % (
            volume, bound, v_s + m_s))
        return None
    sources = []
    if exited:
        sources.append(('restore', rs[1]['seq'], res.get('exit_status')))
    if first:
        u = first[0].get('result') or {}
        ets, eu = u.get('exit_ts'), u.get('exit_ts_u')
        if not exited and (not (isinstance(ets, int) and isinstance(eu, int)) or ets - eu <= hi):
            out['unknown'].append('%s: the unit read (seq %s) puts its exit at %s +/- %s, not wholly after the restore\'s continue (seq %s): the exit window holds the continue' % (
                volume, first[0]['seq'], ets, eu, rs[1]['seq']))
            return None
        sources.append(('unit_restart', first[0]['seq'], u.get('exit_status')))
    if gone:
        sources.append(('holder_exit', gone[0]['seq'], (gone[0].get('result') or {}).get('exit_status')))
    statuses = {s for _, _, s in sources}
    if len(statuses) > 1:
        out['unknown'].append('%s: the exit status read disagrees between sources (%s): the exit is not judged' % (
            volume, ', '.join('%s seq %s: %s' % s for s in sources)))
        return None
    status = statuses.pop()
    out['exit'] = {'source': sources[0][0], 'seq': sources[0][1], 'exit_status': status}
    if status != EXIT_FENCED:
        out['fail'].append('%s exited with status %s after the pause, not %d (the fence)' % (volume, status, EXIT_FENCED))
    if not first:
        out['fail'].append('%s was not relaunched by the unit after its exit (%s)' % (
            volume, 'holder_exit seq %s: the unit stopped it' % gone[0]['seq'] if gone else 'no unit_restart of the paused incarnation'))
        return None
    u = first[0].get('result') or {}
    if u.get('source') != 'systemd':
        out['unknown'].append('%s: the relaunch (seq %s) is not the unit\'s (source %s): not accepted' % (volume, first[0]['seq'], u.get('source')))
    if len(first) > 1:
        out['fail'].append('%s: %d relaunches of the paused incarnation' % (volume, len(first)))
    new = unit_ids(first[0])[1]
    if new is None:
        out['unknown'].append('%s: the relaunch (seq %s) names no new identity: the relaunched holder is not joined' % (volume, first[0]['seq']))
        return None
    again = [r for r in units if unit_ids(r)[0] == new] + [x for x in gone_all if exit_id(x) == new]
    if again:
        out['fail'].append('%s: the relaunched holder (pid %s) exited again (seq %s): a second relaunch or a stop' % (
            volume, new[0], again[0]['seq']))
    out['relaunch'] = {'seq': first[0]['seq'], 'new_pid': new[0], 'new_start': new[1], 'restart_sec': u.get('restart_sec'), 'launch_ts': u.get('launch_ts')}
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
    # The writer's error window, from the continue's witnessed latest time.
    rsec = u.get('restart_sec')
    if not isinstance(reattach_s, (int, float)) or not isinstance(rsec, (int, float)):
        out['unknown'].append('%s: no reattach bound stated (--reattach-seconds) or no RestartSec recorded: the writer\'s error window is not judged' % volume)
        return new
    end = hi + int((rsec + reattach_s) * 1e9)
    out['writer_window'] = {'continue_from_ns': lo, 'continue_by_ns': hi, 'bound_s': rsec + reattach_s, 'restart_sec': rsec, 'reattach_s': reattach_s}
    late = [(i, c) for i, c in ws if i['mono_ns'] > end and (c is None or c.get('outcome') != 'ok')]
    unsure = [(i, c) for i, c in ws if end - (hi - lo) < i['mono_ns'] <= end and (c is None or c.get('outcome') != 'ok')]
    for i, c in unsure[:1]:
        out['unknown'].append('%s: write seq %s answered %s, invoked between the earliest and the latest end of the writer\'s error window '
                              '(the continue in [%.3f, %.3f] s): past it or not is not known' % (
                                  volume, i['seq'], 'nothing' if c is None else c.get('outcome'), (lo - t_pause) / 1e9, (hi - t_pause) / 1e9))
    for i, c in late[:3]:
        out['fail'].append('%s: write seq %s invoked %.3f s after the continue answered %s: past RestartSec + reattach = %s s' % (
            volume, i['seq'], (i['mono_ns'] - hi) / 1e9, 'nothing' if c is None else c.get('outcome'), rsec + reattach_s))
    if len(late) > 3:
        out['fail'].append('%s: %d more writes like it' % (volume, len(late) - 3))
    if not any(i['mono_ns'] > hi and c is not None and c.get('outcome') == 'ok' for i, c in ws):
        out['unknown'].append('%s: no ok write invoked after the continue: the end of the writer\'s error window is not shown' % volume)
    return new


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
    gating = list(gating)
    if fault in ('pause_master', 'pause_holder') and 'DUR' not in gating:
        gating.append('DUR')  # a pause row passes only with durability judged
    out['gating'] = gating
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
            new_id = None
            if isinstance(bound, (int, float)):
                new_id = judge_exit(out, recs, step, volume, bound, h_s, slack_s, reattach_s)
            if not isinstance(bound, (int, float)) or bound < h_s + renewal_interval(h_s):
                out['unknown'].append('pause shorter than the bound it judges: bound %s s, needs at least V + M = %.1f s (H and one renewal interval: the lease surely runs out while stopped)' % (
                    bound, h_s + renewal_interval(h_s)))
                fold_checks(out, checks, gating)
                out['verdict'] = 'FAIL' if out['fail'] else 'UNKNOWN'
                return out
            pres = step[1].get('result') or {}
            paused = ident(pres.get('pid'), pres.get('pid_start'))
            before = [r for r in ready_reads(recs, volume) if r['mono_ns'] <= step[0]['mono_ns']]
            owner = owner_id(before[-1]) if before else None
            after = [r for r in ready_reads(recs, volume) if r['mono_ns'] > t_pause and mt.status_of(r).get('ready') is True]
            if owner is None:
                out['unknown'].append('%s: no owner identity (pid and start time) at the last ready read before the pause' % volume)
            elif paused is not None and owner != paused:
                out['unknown'].append('%s: the pause stopped pid %s start %s, the owner before it was pid %s start %s: the identities conflict' % (
                    volume, paused[0], paused[1], owner[0], owner[1]))
            elif not after:
                out['unknown'].append('%s: no ready read true after the pause' % volume)
            else:
                stale = [r for r in after if owner_id(r) == owner]
                for r in stale[:1]:
                    out['fail'].append('%s read ready %.3f s after the pause from the incarnation that was paused (pid %s): a fenced holder served again' % (
                        volume, (r['mono_ns'] - t_pause) / 1e9, owner[0]))
                anon = [r for r in after if owner_id(r) is None]
                other = [r for r in after if owner_id(r) not in (None, owner, new_id)]
                for r in anon[:1]:
                    out['unknown'].append('%s: a ready read %.3f s after the pause names no owner: whose answer it is is not known' % (
                        volume, (r['mono_ns'] - t_pause) / 1e9))
                for r in other[:1]:
                    out['unknown'].append('%s: ready %.3f s after the pause from pid %s, neither the paused incarnation nor the unit\'s relaunch: the identities conflict' % (
                        volume, (r['mono_ns'] - t_pause) / 1e9, owner_id(r)[0]))
                new = [r for r in after if new_id is not None and owner_id(r) == new_id]
                if not stale:
                    out['volumes'].append({'volume': volume, 'judged': 'pass' if new else 'not shown',
                                           'served_again': ('from the unit\'s relaunch (pid %s) %.3f s after the pause' % (new_id[0], (new[0]['mono_ns'] - t_pause) / 1e9))
                                           if new else 'not by the relaunched incarnation within the run'})
                    if not new:
                        out['unknown'].append('%s: no ready read true from the unit\'s relaunched incarnation after the pause' % volume)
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
