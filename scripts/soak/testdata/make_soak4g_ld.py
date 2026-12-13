#!/usr/bin/env python3
"""Build soak4g-ld.jsonl.gz from the 24 h soak's history of record
(results/20261212-012018-2ccb/history.jsonl): the load volume's own calls
(create, attach, write, cut) and observations up to END_SEQ, which lies 20
records past the history's first overlap of two data calls on one volume
(write seq 41780 while write seq 41760 on ld was open). Other volumes, the
resource samples and the run's environment records are left out; seq is
renumbered 1.. and each completion's `of` follows. No record is altered
otherwise.

Usage: make_soak4g_ld.py HISTORY OUT.jsonl.gz
"""
import gzip
import json
import sys

LOAD = 'ld'
END_SEQ = 41800
KEEP = ('create', 'attach', 'write', 'cut', 'observe')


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
            elif not (r['kind'] == 'observe' and r.get('volume') == LOAD):
                continue
            new[r['seq']] = len(keep) + 1
            r['seq'] = len(keep) + 1
            if r['kind'] == 'complete':
                r['of'] = new[r['of']]
            keep.append(r)
    body = ''.join(json.dumps(r, sort_keys=True) + '\n' for r in keep).encode('utf-8')
    with open(dst, 'wb') as raw, gzip.GzipFile(filename='', mode='wb', fileobj=raw, mtime=0) as f:
        f.write(body)   # mtime 0 and no name: the same history gives the same bytes
    print(len(keep), 'records')


if __name__ == '__main__':
    main(*sys.argv[1:3])
