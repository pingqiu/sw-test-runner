#!/usr/bin/env python3
"""Render every T1 row with its comparator label and sample count."""
import argparse
import collections
import json
import statistics
import sys

def summarize(results):
    groups=collections.defaultdict(list)
    kinds=set()
    counted=bool(results) and all(r.get('counted') is True for r in results)
    revisions={(r.get('product_revision'),r.get('runner_revision')) for r in results}
    if len(revisions)>1:raise ValueError('cannot combine different source revisions')
    for r in results:
        if r.get('status')!='PASS':raise ValueError('failed/incomplete participant result')
        label=r['label'];kinds.add(label)
        for cell in r.get('fio',[]):
            for metric in ('iops','bytes_per_second','fsync_p50_ms','fsync_p99_ms'):
                if metric in cell:groups[(label,cell['name'],metric)].append(cell[metric])
        for cell in r.get('workloads',[]):
            for metric in ('operation_seconds','final_flush_seconds','total_seconds'):
                groups[(label,cell['name'],metric)].append(cell[metric])
    rows=[dict(label=k[0],workload=k[1],metric=k[2],n=len(v),median=statistics.median(v),minimum=min(v),maximum=max(v)) for k,v in sorted(groups.items())]
    expected={'raw NVMe, read-only','file on ext4, O_DIRECT, not raw','release walstore-chunk, NVMe/TCP','release walstore-chunk, iSCSI'}
    counted=counted and kinds==expected and all(r['n']==3 for r in rows)
    return dict(schema='t1-summary/v1',counted=counted,rows=rows,
                raw_write='NOT RUN: raw NVMe cells are read-only',
                unsupported=['ublk'],labels=sorted(kinds))

def main():
    p=argparse.ArgumentParser(description=__doc__);p.add_argument('results',nargs='+');a=p.parse_args()
    try:print(json.dumps(summarize([json.load(open(f)) for f in a.results]),indent=2));return 0
    except Exception as e:print(str(e),file=sys.stderr);return 1
if __name__=='__main__':raise SystemExit(main())
