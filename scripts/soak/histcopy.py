#!/usr/bin/env python3
"""A judgeable copy of a running (or ended) soak's history.

The live history.jsonl is appended to while the run goes on: its last line can
be cut mid-record, and it has no end record until the run ends. The checkers
refuse both (an incomplete history; a seq that does not follow). This writes a
copy that ends at the last whole record and, unless the history already ended,
carries a synthetic end record after it (this copy only, never the run's file).

--drop-volume V removes V's invoke and complete records (for example a load
volume whose overlapping operations the one-at-a-time checkers refuse) and
renumbers seq contiguously, remapping every history-seq reference: a record's
"of" and a result's kill_seq and restart_seq. A reference to a dropped record
is counted and reported; such a copy is evidence only, never a judge of record.

Reads only the source; writes only the destination.
"""
import argparse
import json
import sys

SEQ_REFS = ('kill_seq', 'restart_seq')


def read_whole(path):
    recs = []
    with open(path, encoding='utf-8') as f:
        for line in f:
            if not line.endswith('\n'):
                break  # a record still being written
            try:
                recs.append(json.loads(line))
            except ValueError:
                break
    return recs


def drop_volume(recs, volume):
    keep = [r for r in recs if not (r.get('volume') == volume and r.get('kind') in ('invoke', 'complete'))]
    dropped = len(recs) - len(keep)
    if not keep:
        return keep, dropped, 0
    base = keep[0]['seq']
    m = {r['seq']: base + i for i, r in enumerate(keep)}
    unmapped = 0
    out = []
    for r in keep:
        r = dict(r)
        r['seq'] = m[r['seq']]
        if 'of' in r:
            if r['of'] in m:
                r['of'] = m[r['of']]
            else:
                unmapped += 1
        res = r.get('result')
        if isinstance(res, dict) and any(isinstance(res.get(k), int) for k in SEQ_REFS):
            res = dict(res)
            for k in SEQ_REFS:
                if isinstance(res.get(k), int):
                    if res[k] in m:
                        res[k] = m[res[k]]
                    else:
                        unmapped += 1
            r['result'] = res
        out.append(r)
    return out, dropped, unmapped


def copy(src, dst, drop=None):
    recs = read_whole(src)
    if not recs:
        raise SystemExit('histcopy: %s has no whole record' % src)
    info = {'source_records': len(recs), 'dropped': 0, 'unmapped_refs': 0, 'end_added': False}
    if drop:
        recs, info['dropped'], info['unmapped_refs'] = drop_volume(recs, drop)
    if recs[-1].get('kind') != 'end':
        last = recs[-1]
        recs.append({'seq': last['seq'] + 1, 'kind': 'end', 'mono_ns': last.get('mono_ns', 0) + 1,
                     'result': {'open_invocations': 0, 'synthetic': 'histcopy'}})
        info['end_added'] = True
    with open(dst, 'w', encoding='utf-8') as o:
        for r in recs:
            o.write(json.dumps(r, separators=(',', ':')) + '\n')
    info['records'] = len(recs)
    info['last_seq'] = recs[-1]['seq']
    return info


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    p.add_argument('src')
    p.add_argument('dst')
    p.add_argument('--drop-volume')
    a = p.parse_args(argv)
    print(json.dumps(copy(a.src, a.dst, a.drop_volume), sort_keys=True))


if __name__ == '__main__':
    sys.exit(main())
