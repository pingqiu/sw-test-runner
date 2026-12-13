#!/usr/bin/env python3
"""Build c0-store-pause-window.jsonl from a 1 h soak's history of record
(results/20261213-060009-0a20/history.jsonl, seq FIRST..LAST): the store
pause the generator applied around a snapshot of v02 and what C0 reads to
judge that snapshot's unknown answer.

Kept, in file order: the store fault's fault_apply and fault_restore (and
their completions); every operation of VOLUME and its completion; every
observation of VOLUME (verb observe); and the healthy records that were
healthy points in the WHOLE history (healthy true, no operation of the whole
history in flight): a healthy record with another volume's operation open
is left out, so the cut places nothing the whole history would not. Other
volumes, the generator's and sampler's records and the run's environment
records are left out; seq is renumbered 1.. and each completion's `of`
follows; an end record closes it. Each record keeps only the allowlisted
fields (TOP, ARGS, RESULT): no path, device, layout, server, process id or
host of the run (a completion's detail is dropped: it names the store
path).

Usage: make_c0_store_pause.py HISTORY OUT.jsonl
"""
import json
import sys

VOLUME = 'v02'
FIRST, LAST = 14028, 15669
FAULTS = ('fault_apply', 'fault_restore')
TOP = ('seq', 'kind', 'verb', 'op', 'client', 'volume', 'mono_ns', 'of', 'outcome', 'args', 'result')
ARGS = ('attempt', 'name', 'request', 'expect', 'expect_row', 'lba', 'fault_key', 'bound_seconds', 'snapshot', 'source')
RESULT = ('code', 'healthy', 'snapshots')


def allowed(r):
    out = {k: r[k] for k in TOP if k in r}
    if 'args' in out:
        out['args'] = {k: v for k, v in (out['args'] or {}).items() if k in ARGS}
    if 'result' in out:
        out['result'] = {k: v for k, v in (out['result'] or {}).items() if k in RESULT}
    return out


def main(src, dst):
    keep, new, mine, open_ = [], {}, set(), set()
    with open(src, encoding='utf-8') as f:
        for line in f:
            r = json.loads(line)
            # In flight over the whole history (every operation, kept or not).
            if r['kind'] == 'invoke':
                open_.add(r['seq'])
            elif r['kind'] == 'complete':
                open_.discard(r['of'])
            if r['seq'] < FIRST:
                continue
            if r['seq'] > LAST:
                break
            if r['kind'] == 'invoke':
                take = r.get('volume') == VOLUME or r.get('verb') in FAULTS
                if take:
                    mine.add(r['seq'])
            elif r['kind'] == 'complete':
                take = r['of'] in mine
            elif r.get('verb') == 'observe':
                take = r.get('volume') == VOLUME
            elif r.get('verb') == 'healthy':
                take = (r.get('result') or {}).get('healthy') is True and not open_
            else:
                take = False
            if not take:
                continue
            new[r['seq']] = len(keep) + 1
            r['seq'] = len(keep) + 1
            if r['kind'] == 'complete':
                r['of'] = new[r['of']]
            keep.append(allowed(r))
    keep.append({'seq': len(keep) + 1, 'kind': 'end', 'mono_ns': keep[-1]['mono_ns'] + 1})
    with open(dst, 'w', encoding='utf-8', newline='\n') as f:
        f.write(''.join(json.dumps(r, sort_keys=True) + '\n' for r in keep))
    print(len(keep), 'records')


if __name__ == '__main__':
    main(*sys.argv[1:3])
