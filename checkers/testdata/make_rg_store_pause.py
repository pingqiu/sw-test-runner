#!/usr/bin/env python3
"""Build rg-store-pause-window.jsonl from a 1 h soak's history of record
(results/20261213-165853-941f/history.jsonl): the store pause the generator
declared and the volume samples RG judges the listings of v01, v02 and v03
by. The listing of each of the three went unread once, in the sweep the
pause fell on (tick 18): the listing reads the paused store.

Kept, in file order: the sampler's start and end records; the declared
store fault's fault_apply and fault_restore (fault_key starting KEY) and
their completions; every resource sample of kind volume of VOLUMES (their
whole series over the run: active, absent and unread); and the end records
of the activities the sampler waited for (gen_coverage, session_end), which
RG's capped rule reads. The holders' samples are left out: RG judges a
volume's listing on the volume's own samples, and a holder's samples carry
its process identity. Everything else is left out; seq is renumbered 1..
and each completion's `of` follows; an end record closes it.

Each record keeps only the allowlisted fields (TOP, ARGS, RESULT): no path,
store directory, wall clock, process id or host of the run. The sampler's
start_token (it holds a process id and a wall clock) becomes a constant;
an absent reason is kept only when it is plain words (SAFE), else it reads
"scrubbed". The output is checked for any string holding a slash or an
address before it is written.

Usage: make_rg_store_pause.py HISTORY OUT.jsonl
"""
import json
import re
import sys

VOLUMES = ('v01', 'v02', 'v03')
KEY = 'store_pause:'
SAMPLE, START, END = 'resource_sample', 'resource_sampling_start', 'resource_sampling_end'
FAULTS = ('fault_apply', 'fault_restore')
UNTIL = ('gen_coverage', 'session_end')
TOP = ('seq', 'kind', 'verb', 'op', 'client', 'volume', 'mono_ns', 'of', 'outcome', 'args', 'result')
ARGS = ('fault_key', 'bound_seconds')
RESULT = ('kind', 'volume', 'objects', 'state', 'tick', 'slot', 'unread', 'absent', 'until', 'stopped_by', 'samples',
          'interval_seconds', 'start_token', 'outcome', 'bound_seconds')
SAFE = re.compile(r"[A-Za-z ,:()'-]*\Z")
TOKEN = 'token-1'
BAD = re.compile(r'/|\\|\b\d{1,3}(\.\d{1,3}){3}\b')


def allowed(r):
    out = {k: r[k] for k in TOP if k in r}
    if 'args' in out:
        out['args'] = {k: v for k, v in (out['args'] or {}).items() if k in ARGS}
    if 'result' in out:
        res = {k: v for k, v in (out['result'] or {}).items() if k in RESULT}
        if 'start_token' in res:
            res['start_token'] = TOKEN
        if isinstance(res.get('absent'), dict):
            res['absent'] = {k: (v if isinstance(v, str) and SAFE.match(v) else 'scrubbed') for k, v in res['absent'].items()}
        out['result'] = res
    return out


def strings(x):
    if isinstance(x, str):
        yield x
    elif isinstance(x, dict):
        for k, v in x.items():
            yield k
            yield from strings(v)
    elif isinstance(x, list):
        for v in x:
            yield from strings(v)


def main(src, dst):
    keep, new, mine = [], {}, set()
    with open(src, encoding='utf-8') as f:
        for line in f:
            r = json.loads(line)
            res = r.get('result') or {}
            if r['kind'] == 'invoke':
                take = r.get('verb') in FAULTS and str((r.get('args') or {}).get('fault_key') or '').startswith(KEY)
                if take:
                    mine.add(r['seq'])
            elif r['kind'] == 'complete':
                take = r['of'] in mine
            elif r['kind'] == 'observe':
                take = (r.get('verb') in (START, END) + UNTIL
                        or (r.get('verb') == SAMPLE and res.get('kind') == 'volume' and res.get('volume') in VOLUMES))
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
    bad = sorted({s for r in keep for s in strings(r) if BAD.search(s)})
    if bad:
        raise SystemExit('not written: strings with a path or an address: %s' % bad[:5])
    with open(dst, 'w', encoding='utf-8', newline='\n') as f:
        f.write(''.join(json.dumps(r, sort_keys=True) + '\n' for r in keep))
    print(len(keep), 'records')


if __name__ == '__main__':
    main(*sys.argv[1:3])
