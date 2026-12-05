#!/usr/bin/env python3
"""The master-restart scale table (scenarios/v3block/master-restart-scale.yaml),
read from the run's history alone, every value from a typed record:

  stop        the blockmaster's kill record (verb kill, args process
              blockmaster): its invoke is the reference, t = 0; its outcome;
  answered    the restart's complete (verb restart, args process blockmaster),
              seconds after the stop: the master answered a call (ok), or
              did not within its bound (its outcome and detail);
  per volume  its await of the holder's readiness (verb await, observe
              v3_op_ready, field status.ready), what was OBSERVED apart
              from what is PROVEN:
              readiness  lost (a read of true, then of false: in
                         (change.last_before.from_mono_ns,
                         change.first.mono_ns], seconds after the stop),
                         kept (the whole window, termination elapsed and
                         coverage complete, every try readable, none
                         ambiguous), kept (n/m readable) (readable reads,
                         all true, that did not cover it: sampled, left out
                         of the no-fence total), or no evidence (readable
                         0); totals count each;
              at the change  the ready read at change.first.seq: answered
                         not ready with its not_ready_reason, or not
                         answering with its error (one failed request is
                         this too);
              fence      proven only by the same holder's own answer for
                         the volume naming its lease (lease_not_held),
                         else not proven;
              exit       the unit's exit record (verb unit_restart) of the
                         same holder (old_pid, old_start against the
                         status port's owner at the last ready read) in the
                         same episode (no ready read of it in between), its
                         status and by when; its status is shared by
                         several exits: never a proven cause; else unbound;
              back       back.first the same way; "no within W" only when
                         readable polls covered the return window (its
                         coverage complete), else unknown with its why.

A value the history lacks reads "not reported", never 0. Nothing here is a
verdict: the table states what the records say.

  mr-table.py HISTORY [--json OUT.json] [--md OUT.md]
"""
import argparse
import json
import sys

NR = 'not reported'


def load(path):
    recs = []
    with open(path, encoding='utf-8') as f:
        for line in f:
            line = line.strip()
            if line:
                recs.append(json.loads(line))
    return recs


def secs(ns, ref):
    if ns is None or ref is None:
        return NR
    return round((ns - ref) / 1e9, 3)


def master_ops(recs, verb):
    """[(invoke, complete)] of the blockmaster's operations of verb, in order."""
    inv = {r['seq']: r for r in recs if r.get('kind') == 'invoke' and r.get('verb') == verb
           and (r.get('args') or {}).get('process') == 'blockmaster'}
    out = []
    for r in recs:
        if r.get('kind') == 'complete' and r.get('of') in inv:
            out.append((inv[r['of']], r))
    return out


def status_of(rec):
    return ((rec or {}).get('result') or {}).get('status') or {}


def exit_bound(recs, vol, before_seq, change_seq, ref):
    """The unit's exit record bound to the holder that stopped answering at
    change_seq, or 'unbound'. Bound only by identity and episode: the holder
    is the status port's owner at the last ready read before the change
    (before_seq: owner_pid, owner_start); the exit is the first unit_restart
    of the volume after the change whose old_pid and old_start are that
    holder's; and no ready read of that same holder answered ready in
    between (it had recovered: a later exit is another episode). The exit
    status is shared by several of the product's exits: it is never a
    proven cause."""
    st = status_of(next((r for r in recs if r.get('seq') == before_seq), None))
    pid, start = st.get('owner_pid'), st.get('owner_start')
    if not pid or not start or change_seq is None:
        return 'unbound'
    for u in recs:
        if u.get('seq', -1) <= change_seq:
            continue
        if u.get('kind') == 'observe' and u.get('verb') == 'ready' and u.get('volume') == vol:
            us = status_of(u)
            if us.get('answered') is True and us.get('ready') is True and (us.get('owner_pid'), us.get('owner_start')) == (pid, start):
                return 'unbound'  # the same holder serving again: recovered
        res = u.get('result') or {}
        if u.get('kind') == 'observe' and u.get('verb') == 'unit_restart' and res.get('volume') == vol and 'exit_status' in res:
            if (str(res.get('old_pid')), str(res.get('old_start'))) != (str(pid), str(start)):
                continue
            at = NR
            if ref is not None and isinstance(res.get('exited_ms_before'), (int, float)):
                at = round((u['mono_ns'] - res['exited_ms_before'] * 1e6 - ref) / 1e9, 1)
            return ('pid %s exited status %s by about %s s after the stop (unit_restart seq %d; '
                    'a status several exits share: not a proven cause)' % (pid, res['exit_status'], at, u['seq']))
    return 'unbound'


def proven_fence(recs, vol, before_seq, first_seq, back_seq):
    """A fence is proven only by the holder's own answer for this volume
    naming its lease: a ready read answered for the volume, not ready, with
    not_ready_reason lease_not_held, from the change to the return (or the
    end), by the SAME holder that served before the change (the status
    port's owner, pid and start, at the last ready read before it: a
    relaunched holder waiting for its first lease is another process).
    Anything else is not proven: a holder not answering, an exit status, a
    transition alone, an answer whose owner is not named."""
    st0 = status_of(next((r for r in recs if r.get('seq') == before_seq), None))
    holder = (st0.get('owner_pid'), st0.get('owner_start'))
    if not holder[0] or not holder[1]:
        return 'not proven'
    for r in recs:
        if r.get('kind') != 'observe' or r.get('verb') != 'ready' or r.get('volume') != vol:
            continue
        if r['seq'] < first_seq or (back_seq is not None and r['seq'] >= back_seq):
            continue
        st = status_of(r)
        if st.get('answered') is True and st.get('volume_id') == vol and st.get('ready') is False and \
                st.get('not_ready_reason') == 'lease_not_held' and (st.get('owner_pid'), st.get('owner_start')) == holder:
            return 'proven: lease_not_held'
    return 'not proven'


def whole_window(w):
    """An await's window (or its return wait's) answers for the whole window
    only with the evidence of one: it ran the window (termination elapsed),
    its coverage complete, every try readable (readable == tries, both
    counted) and none ambiguous. Anything missing or contradictory is not."""
    readable, tries = w.get('readable'), w.get('tries')
    return (w.get('termination') == 'elapsed' and w.get('coverage') == 'complete' and isinstance(readable, int)
            and isinstance(tries, int) and 0 < readable == tries and w.get('ambiguous') == 0)


def sampled_why(w, what):
    """What a window without a whole-window answer sampled, in the table's
    own words."""
    readable, tries = w.get('readable'), w.get('tries')
    if not isinstance(readable, int):
        return 'the await records no readable count: no whole-window answer'
    if 'coverage' not in w:
        return 'the await records no coverage: no whole-window answer'
    return 'sampled: %s of %s %s readable, %s ambiguous, coverage %s, ended %s: no whole-window answer' % (
        readable, tries if isinstance(tries, int) else NR, what, w.get('ambiguous', NR), w.get('coverage', NR),
        w.get('termination', NR))


def table(recs):
    by_seq = {r['seq']: r for r in recs}
    stops = master_ops(recs, 'kill')
    restarts = master_ops(recs, 'restart')
    stop = stops[-1] if stops else None
    ref = stop[0]['mono_ns'] if stop else None
    restart = None
    for inv, comp in restarts:
        if stop and inv['seq'] > stop[1]['seq']:
            restart = (inv, comp)
            break
    out = {
        'stop': {'outcome': stop[1].get('outcome') if stop else NR,
                 'invoke_mono_ns': ref if stop else NR,
                 'complete_s': secs(stop[1]['mono_ns'], ref) if stop else NR},
        'restart': {'outcome': restart[1].get('outcome') if restart else NR,
                    'invoke_s': secs(restart[0]['mono_ns'], ref) if restart else NR,
                    'answered_s': (secs(restart[1]['mono_ns'], ref)
                                   if restart and restart[1].get('outcome') == 'ok' else NR),
                    'detail': ((restart[1].get('result') or {}).get('detail', '') if restart else NR)},
        'volumes': [],
    }
    for r in recs:
        res = r.get('result') or {}
        if not (r.get('kind') == 'observe' and r.get('verb') == 'await'
                and res.get('observe') == 'v3_op_ready' and res.get('field') == 'status.ready'):
            continue
        vol = r.get('volume')
        row = {'volume': vol, 'from': res.get('from', NR), 'tries': res.get('tries', NR), 'readable': res.get('readable', NR)}
        ch = res.get('change') or {}
        first, lb = ch.get('first'), ch.get('last_before')
        back = res.get('back') or {}
        # Observed: the readiness lost (a read of true, then of false); kept
        # only when the await ran its whole window (termination elapsed,
        # coverage complete), every try was readable (readable == tries) and
        # none was ambiguous; otherwise, with readable reads all true, "kept
        # (n/m readable)": sampled, not the window, and not counted in the
        # no-fence total; no evidence (no read of the field).
        readable, tries = res.get('readable'), res.get('tries')
        if res.get('outcome') == 'ok' and res.get('from') == 'true' and res.get('to') == 'false' and first:
            row['readiness'] = 'lost'
        elif res.get('from') == 'true' and whole_window(res):
            row['readiness'] = 'kept'
        elif res.get('from') == 'true' and isinstance(readable, int) and readable > 0:
            row['readiness'] = 'kept (%d/%s readable)' % (readable, tries if isinstance(tries, int) else NR)
        else:
            row['readiness'] = 'no evidence'
        row['coverage'] = res.get('coverage', NR)
        row['termination'] = res.get('termination', NR)
        if row['readiness'] == 'kept' or row['readiness'] == 'no evidence' and readable == 0:
            # the producer's own words: a covered window, or no try read
            row['why'] = res.get('why', NR)
        elif row['readiness'] != 'lost':
            # Downgraded: the table never repeats a whole-window claim it did
            # not grant; it says what was sampled (the producer's words kept
            # apart, producer_why).
            row['why'] = sampled_why(res, 'tries')
            row['producer_why'] = res.get('why', NR)
        row['fence'] = 'not proven'
        row['exit'] = 'unbound'
        if row['readiness'] == 'lost':
            row['lost_s_lo'] = secs(lb.get('from_mono_ns'), ref) if lb else NR
            row['lost_s_hi'] = secs(first.get('mono_ns'), ref)
            st = status_of(by_seq.get(first.get('seq')))
            if st.get('answered') is True:
                row['at_change'] = 'answered not ready: %s' % (st.get('not_ready_reason') or NR)
            else:
                row['at_change'] = 'not answering: %s' % (st.get('error') or NR)
                row['exit'] = exit_bound(recs, vol, lb.get('seq') if lb else None, first.get('seq'), ref)
            row['fence'] = proven_fence(recs, vol, lb.get('seq') if lb else None, first.get('seq'), (back.get('first') or {}).get('seq'))
        back = res.get('back')
        if back is None:
            row['back'] = NR
        elif back.get('outcome') == 'ok':
            bf, bl = back.get('first') or {}, back.get('last_before') or {}
            row['back'] = 'yes'
            row['back_s_lo'] = secs(bl.get('from_mono_ns'), ref)
            row['back_s_hi'] = secs(bf.get('mono_ns'), ref)
        elif whole_window(back):
            # Readable polls covered the return window: an observed non-return.
            row['back'] = 'no within %s s' % back.get('within_seconds', NR)
        else:
            row['back'] = 'unknown: %s' % sampled_why(back, 'return polls')
            row['back_producer_why'] = back.get('why', NR)
        out['volumes'].append(row)
    rows = out['volumes']
    out['totals'] = {
        'volumes': len(rows),
        # the no-fence total: readiness kept over a covered window only
        'kept': sum(1 for v in rows if v['readiness'] == 'kept'),
        'lost': sum(1 for v in rows if v['readiness'] == 'lost'),
        'kept_sampled': sum(1 for v in rows if v['readiness'].startswith('kept (')),
        'no_evidence': sum(1 for v in rows if v['readiness'] == 'no evidence'),
        'fence_proven': sum(1 for v in rows if v.get('fence', '').startswith('proven')),
    }
    return out


def markdown(t):
    lines = ['# Master restart at scale', '',
             'stop (t = 0): %s; restart: %s, answered at %s s %s' % (
                 t['stop']['outcome'], t['restart']['outcome'], t['restart']['answered_s'],
                 ('(' + t['restart']['detail'] + ')') if t['restart']['detail'] not in ('', NR) else ''),
             '',
             'readiness: what the holder\'s own status showed (lost; kept, only over a covered window with '
             'every try readable; kept (n/m readable), sampled; no evidence); fence: proven only by '
             'its answer naming its lease (lease_not_held); exit: the unit\'s exit record of the same holder in '
             'the same episode, its status shared by several exits (not a proven cause).',
             '',
             'no lost readiness over a covered window (kept): %d of %d; readiness lost: %d; kept but sampled '
             '(n/m readable, not counted as kept): %d; no evidence: %d; fence proven: %d' % (
                 t['totals']['kept'], t['totals']['volumes'], t['totals']['lost'], t['totals']['kept_sampled'],
                 t['totals']['no_evidence'], t['totals']['fence_proven']),
             '',
             '| volume | readiness s (lo, hi] | at the change | fence | exit | ready again s (lo, hi] |',
             '|---|---|---|---|---|---|']
    for v in t['volumes']:
        rd = v['readiness']
        if rd == 'lost':
            rd = 'lost (%s, %s]' % (v.get('lost_s_lo', NR), v.get('lost_s_hi', NR))
        else:
            rd = '%s (%s)' % (rd, v.get('why', NR))
        bk = v['back']
        if 'back_s_hi' in v:
            bk = 'yes (%s, %s]' % (v.get('back_s_lo', NR), v.get('back_s_hi', NR))
        lines.append('| %s | %s | %s | %s | %s | %s |' % (
            v['volume'], rd, v.get('at_change', NR), v['fence'], v['exit'], bk))
    return '\n'.join(lines) + '\n'


def main(argv):
    ap = argparse.ArgumentParser()
    ap.add_argument('history')
    ap.add_argument('--json')
    ap.add_argument('--md')
    a = ap.parse_args(argv)
    t = table(load(a.history))
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as f:
            json.dump(t, f, indent=1)
    md = markdown(t)
    if a.md:
        with open(a.md, 'w', encoding='utf-8') as f:
            f.write(md)
    sys.stdout.write(md)
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
