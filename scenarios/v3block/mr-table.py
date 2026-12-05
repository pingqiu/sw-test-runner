#!/usr/bin/env python3
"""The master-restart scale table (scenarios/v3block/master-restart-scale.yaml),
read from the run's history alone, every value from a typed record:

  stop        the blockmaster's kill record (verb kill, args process
              blockmaster): its invoke is the reference, t = 0; its outcome;
  answered    the restart's complete (verb restart, args process blockmaster),
              seconds after the stop: the master answered a call (ok), or
              did not within its bound (its outcome and detail);
  per volume  its await of the holder's readiness (verb await, observe
              v3_op_ready, field status.ready): fenced yes when the field
              moved from true to false; the fence lies in
              (change.last_before.from_mono_ns, change.first.mono_ns],
              printed as seconds after the stop (lo, hi); why, from the
              ready observation at change.first.seq (status.not_ready_reason;
              answered false reads "not answering", with the unit's exit
              record of the holder after the fence, verb unit_restart: its
              exit status and when); back: back.first the same way, or that
              it did not come back within back.within_seconds.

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


def reason(recs, vol, seq, obs, ref):
    """Why the holder read not ready at the fence: its own not_ready_reason
    when it answered; "not answering" when it did not, with the unit's exit
    record of it (verb unit_restart naming the volume, the first after the
    fence's observation): its exit status, and by when it exited (the
    record's mono_ns less exited_ms_before, in seconds after the stop: an
    upper bound, since the record is stamped after the relaunch, and about,
    since exited_ms_before is the host's clock). The holder's exit reason is
    in no typed record (its log only)."""
    if obs.get('answered') is not False:
        return obs.get('not_ready_reason', NR)
    for u in recs:
        res = u.get('result') or {}
        if (u.get('kind') == 'observe' and u.get('verb') == 'unit_restart' and res.get('volume') == vol
                and u['seq'] > (seq if seq is not None else -1) and 'exit_status' in res):
            at = NR
            if ref is not None and isinstance(res.get('exited_ms_before'), (int, float)):
                at = round((u['mono_ns'] - res['exited_ms_before'] * 1e6 - ref) / 1e9, 1)
            return 'not answering; exited status %s by about %s s after the stop (unit_restart seq %d)' % (
                res['exit_status'], at, u['seq'])
    return 'not answering'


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
        row = {'volume': r.get('volume'), 'from': res.get('from', NR), 'tries': res.get('tries', NR)}
        ch = res.get('change') or {}
        first, lb = ch.get('first'), ch.get('last_before')
        fenced = res.get('outcome') == 'ok' and res.get('from') == 'true' and res.get('to') == 'false'
        row['fenced'] = 'yes' if fenced else 'no'
        if not fenced:
            row['why'] = res.get('why', NR)
        if first:
            row['fence_s_lo'] = secs(lb.get('from_mono_ns'), ref) if lb else NR
            row['fence_s_hi'] = secs(first.get('mono_ns'), ref)
            obs = (by_seq.get(first.get('seq')) or {}).get('result', {}).get('status') or {}
            row['answered'] = obs.get('answered', NR)
            row['not_ready_reason'] = obs.get('not_ready_reason', NR)
            row['reason'] = reason(recs, r.get('volume'), first.get('seq'), obs, ref)
        back = res.get('back')
        if back is None:
            row['back'] = NR
        elif back.get('outcome') == 'ok':
            bf, bl = back.get('first') or {}, back.get('last_before') or {}
            row['back'] = 'yes'
            row['back_s_lo'] = secs(bl.get('from_mono_ns'), ref)
            row['back_s_hi'] = secs(bf.get('mono_ns'), ref)
        else:
            row['back'] = 'no within %s s' % back.get('within_seconds', NR)
        out['volumes'].append(row)
    return out


def markdown(t):
    lines = ['# Master restart at scale', '',
             'stop (t = 0): %s; restart: %s, answered at %s s %s' % (
                 t['stop']['outcome'], t['restart']['outcome'], t['restart']['answered_s'],
                 ('(' + t['restart']['detail'] + ')') if t['restart']['detail'] not in ('', NR) else ''),
             '',
             '| volume | fenced | fence s (lo, hi] | reason | back | back s (lo, hi] |',
             '|---|---|---|---|---|---|']
    for v in t['volumes']:
        lines.append('| %s | %s | %s | %s | %s | %s |' % (
            v['volume'], v['fenced'],
            '(%s, %s]' % (v.get('fence_s_lo', NR), v.get('fence_s_hi', NR)) if 'fence_s_hi' in v else NR,
            v.get('reason', v.get('why', NR)), v['back'],
            '(%s, %s]' % (v.get('back_s_lo', NR), v.get('back_s_hi', NR)) if 'back_s_hi' in v else NR))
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
