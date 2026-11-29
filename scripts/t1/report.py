#!/usr/bin/env python3
"""Validate the complete T1 matrix before summarizing any counted suite."""
import argparse
import collections
import importlib.util
import json
import math
import pathlib
import statistics
import sys
spec=importlib.util.spec_from_file_location('t1_overhead',pathlib.Path(__file__).with_name('overhead.py'))
h=importlib.util.module_from_spec(spec);spec.loader.exec_module(h)


def validate(r):
    kind=r.get('kind')
    h.require(kind in h.LABELS and r.get('label')==h.LABELS[kind],'participant kind/label mismatch')
    names=['random-read-qd32','sequential-read']
    if kind!='raw-readonly':names=['write-fsync-qd1',*names,'random-write-qd32','sequential-write']
    expected={(name,repeat) for name in names for repeat in (1,2,3)}
    if kind!='raw-readonly':expected.add(('mixed-70r30w',1))
    actual=[]
    for cell in r.get('fio',[]):
        actual.append((cell['name'],cell['repeat']))
        metrics=h.metric_names(cell['name'])
        h.require(set(cell)=={'name','repeat','label',*metrics},'unexpected/missing fio metric')
        h.require(all(type(cell[k]) in (int,float) and math.isfinite(cell[k]) and cell[k]>=0 for k in metrics),'invalid fio metric')
    h.require(len(actual)==len(set(actual)) and set(actual)==expected,'missing/duplicate/unexpected fio job or repeat')
    expected={(name,repeat) for name in h.WORKLOADS for repeat in (1,2,3)} if kind!='raw-readonly' else set()
    actual=[]
    for cell in r.get('workloads',[]):
        actual.append((cell['name'],cell['repeat']))
        receipt=cell.get('receipt',{})
        h.require(receipt.get('verified') is True and receipt.get('name')==cell['name'] and receipt.get('items',0)>0,'workload verification missing')
        h.require(all(k in cell and type(cell[k]) in (int,float) and math.isfinite(cell[k]) and cell[k]>=0 for k in ('operation_seconds','final_flush_seconds','total_seconds')),'missing workload metric')
    h.require(len(actual)==len(set(actual)) and set(actual)==expected,'missing/duplicate/unexpected workload or repeat')
    h.require(r.get('physical',{}).get('model') and r['physical'].get('serial') and r['physical'].get('filesystem_uuid'),'physical disk/filesystem evidence missing')
    h.require(r.get('execution_scope') in ('host','private-guest'),'missing execution scope')
    if kind!='raw-readonly':h.require(r.get('filled_bytes',0)>0,'fill evidence missing')
    if kind in ('nvme-tcp','iscsi'):
        h.require(r.get('cuts_observed',0)>0,'mixed run observed no product cut')
        h.require(r.get('postfill_wait',{}).get('status')=='IDLE','post-fill idle proof missing')
        capability=r.get('status_capability',{})
        h.require(capability.get('typed_current_cut') is True and capability.get('product_revision')==r['product_revision'] and capability.get('holder_version')==r['product_revision']+' modified=false','typed status build proof missing/mismatch')
        windows=r.get('cut_windows',[])
        identities=[(w['name'],w['repeat']) for w in windows]
        h.require(len(identities)==len(set(identities)) and set(identities)=={(c['name'],c['repeat']) for c in r['fio']},'cut overlap evidence missing/duplicate')
        h.require(all(type(w.get('cut_overlap')) is bool for w in windows),'cut overlap must be known')


def summarize(results):
    groups=collections.defaultdict(list)
    comparators=[r for r in results if r.get('kind')!='raw-readonly' and r.get('label')!=h.LABELS['raw-readonly']]
    raw=[r for r in results if r not in comparators]
    h.require(len(raw)<=1 and all(r.get('counted') is not True and not r.get('fio') and not r.get('workloads') for r in raw),'raw reads/writes omitted this round; measured raw input refused')
    revisions={(r.get('product_revision'),r.get('runner_revision')) for r in comparators}
    if len(revisions)>1:raise ValueError('cannot combine different comparator source revisions')
    counted=bool(comparators) and all(r.get('counted') is True for r in comparators)
    if counted:
        for r in comparators:validate(r)
        h.require(len(comparators)==3 and {r['kind'] for r in comparators}==set(h.LABELS)-{'raw-readonly'},'complete comparator suite required')
        h.require(len({(r['physical']['serial'],r['physical']['model'],r['physical']['filesystem_uuid']) for r in comparators})==1,'baseline/product durable roots must share physical disk and filesystem')
        h.require(len({r['execution_scope'] for r in comparators})==1,'mixed host/guest execution refused')
        input_sets=[r.get('workload_inputs') for r in comparators]
        h.require(all(isinstance(v,dict) and set(v)==h.WORKLOADS for v in input_sets) and all(v==input_sets[0] for v in input_sets),'workload input sets differ/incomplete')
    for r in results:
        if r.get('status')!='PASS':
            if r in raw:continue
            raise ValueError('failed/incomplete participant result')
        label=r['label']
        for cell in r.get('fio',[]):
            for metric in h.metric_names(cell['name']):groups[(label,cell['name'],metric)].append(cell[metric])
        for cell in r.get('workloads',[]):
            for metric in ('operation_seconds','final_flush_seconds','total_seconds'):groups[(label,cell['name'],metric)].append(cell[metric])
    rows=[dict(label=k[0],workload=k[1],metric=k[2],n=len(v),median=statistics.median(v),minimum=min(v),maximum=max(v)) for k,v in sorted(groups.items())]
    for row in rows:
        participant=next(r for r in results if r['label']==row['label'])
        row['physical_medium']=participant.get('physical',{})
        row['execution_scope']=participant.get('execution_scope','not recorded')
        row['cut_overlap_by_repeat']={str(w['repeat']):w['cut_overlap'] for w in participant.get('cut_windows',[]) if w['name']==row['workload']}
    raw_rows=[r for r in rows if r['label']==h.LABELS['raw-readonly']]
    rows=[r for r in rows if r['label']!=h.LABELS['raw-readonly']]
    return dict(schema='t1-summary/v1',counted=counted,rows=rows,raw_rows=raw_rows,raw_diagnostic_status=[dict(status=r.get('status'),reason=r.get('reason',h.RAW_NOT_RUN),error=r.get('error',''),product_revision=r.get('product_revision'),runner_revision=r.get('runner_revision')) for r in raw] or [dict(status='NOT RUN',reason=h.RAW_NOT_RUN)],raw_read=h.RAW_NOT_RUN,raw_write=h.RAW_NOT_RUN,unsupported=['ublk'],not_measured=['snapshot cost','restore time'],labels=sorted({r['label'] for r in results}))


def main():
    p=argparse.ArgumentParser(description=__doc__);p.add_argument('results',nargs='+');a=p.parse_args()
    try:print(json.dumps(summarize([json.load(open(f)) for f in a.results]),indent=2));return 0
    except Exception as e:print(str(e),file=sys.stderr);return 1
if __name__=='__main__':raise SystemExit(main())
