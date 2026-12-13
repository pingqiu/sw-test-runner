#!/usr/bin/env python3
"""Build soak4g-ld.jsonl.gz from the 24 h soak's history of record
(results/20261212-012018-2ccb/history.jsonl): the load volume's own calls
(create, attach, write, cut) up to END_SEQ, which lies 20 records past the
history's first overlap of two data calls on one volume (write seq 41780
while write seq 41760 on ld was open). Other volumes, observations, the
resource samples and the run's environment records are left out; seq is
renumbered 1.. and each completion's `of` follows. Each record keeps only
the allowlisted fields (TOP, ARGS, RESULT): no path, device, layout,
server, process or pid of the run.

Usage: make_soak4g_ld.py HISTORY OUT.jsonl.gz
"""
import gzip
import json
import sys

LOAD = 'ld'
END_SEQ = 41800
KEEP = ('create', 'attach', 'write', 'cut')
TOP = ('seq', 'kind', 'verb', 'op', 'client', 'volume', 'mono_ns', 'of', 'outcome', 'args', 'result')
ARGS = ('lba', 'round', 'sha256', 'size_bytes', 'expect_row')
RESULT = ('lsn_before', 'lsn_after')


def allowed(r):
    out = {k: r[k] for k in TOP if k in r}
    if 'args' in out:
        out['args'] = {k: v for k, v in (out['args'] or {}).items() if k in ARGS}
    if 'result' in out:
        out['result'] = {k: v for k, v in (out['result'] or {}).items() if k in RESULT}
    return out


def main(src, dst):
    keep, new = [], {}
    ld_invokes = set()
    with open(src, encoding='utf-8') as f:
        for line in f:
            r = json.loads(line)
            if r['seq'] > END_SEQ:
                break
            if r.get('verb') not in KEEP:
                continue
            if r['kind'] == 'invoke' and r.get('volume') == LOAD:
                ld_invokes.add(r['seq'])
            elif r['kind'] == 'complete' and r.get('of') in ld_invokes:
                pass
            else:
                continue
            new[r['seq']] = len(keep) + 1
            r['seq'] = len(keep) + 1
            if r['kind'] == 'complete':
                r['of'] = new[r['of']]
            keep.append(allowed(r))
    body = ''.join(json.dumps(r, sort_keys=True) + '\n' for r in keep).encode('utf-8')
    with open(dst, 'wb') as raw, gzip.GzipFile(filename='', mode='wb', fileobj=raw, mtime=0) as f:
        f.write(body)   # mtime 0 and no name: the same history gives the same bytes
    print(len(keep), 'records')


if __name__ == '__main__':
    main(*sys.argv[1:3])
