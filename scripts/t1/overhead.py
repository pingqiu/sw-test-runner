#!/usr/bin/env python3
"""T1 participant benchmark; setup/teardown belongs to the runner scenario.

Raw NVMe is always read-only. Writes use a preallocated ext4 file or an
explicitly identified released frontend. Rehearsals never emit counted evidence.
"""
import argparse
import ctypes
import hashlib
import json
import math
import os
import pathlib
import re
import signal
import stat
import subprocess
import sys
import time

LABELS = {'raw-readonly':'raw NVMe, read-only',
          'file-ext4-direct':'file on ext4, O_DIRECT, not raw',
          'nvme-tcp':'release walstore-chunk, NVMe/TCP',
          'iscsi':'release walstore-chunk, iSCSI'}
WORKLOADS = {'npm-ci','git-clone','untar-5000','untar-100000','cold-find-stat','create-fsync-2000'}

def require(ok, reason):
    if not ok: raise ValueError(reason)

def plan(m):
    require(m.get('schema')=='t1/v1','manifest schema must be t1/v1')
    require(m.get('mode') in ('rehearsal','counted'),'explicit mode required')
    for field in ('product_revision','runner_revision'):
        require(re.fullmatch('[0-9a-f]{40}',m.get(field,'')),field+' needs a full commit')
    kind=m.get('kind');require(kind in LABELS,'unsupported frontend (ublk is unsupported)')
    target=m.get('target','');require(target.startswith('/') and '\n' not in target,'absolute target required')
    size=m.get('size_bytes');offset=m.get('offset_bytes',0)
    require(type(size) is int and size>=4096 and size%4096==0,'aligned positive size required')
    require(type(offset) is int and offset>=0 and offset%4096==0,'aligned nonnegative offset required')
    reps=m.get('repetitions',3);runtime=m.get('runtime_seconds',60);ramp=m.get('ramp_seconds',10)
    require(type(reps) is int and 1<=reps<=3,'repetitions must be 1..3')
    require(type(runtime) is int and 1<=runtime<=60 and type(ramp) is int and 0<=ramp<=10,'bounded runtime/ramp required')
    if m['mode']=='counted':
        require((reps,runtime,ramp)==(3,60,10),'counted rows require 3 x 60s plus 10s ramp')
        require(m.get('product_tag','').startswith('v1.0.1-rc.'),'counted run requires rc.1-series bytes')
        require(m.get('pins'),'counted run requires binary/input pins')
        pins={p['path'] for p in m['pins']}
        require(m.get('fio') in pins,'executed fio must be pinned')
        if kind in ('nvme-tcp','iscsi'):require(m.get('product_binary') in pins,'release binary must be pinned')
        if kind!='raw-readonly':
            require(len(m.get('workloads',[]))==6 and {w['name'] for w in m['workloads']}==WORKLOADS,'all six README workloads required')
    common=[m.get('fio','fio'),'--output-format=json','--size='+str(size),'--offset='+str(offset),
            '--filename='+target,'--allow_file_create=0','--direct=1','--time_based=1',
            '--runtime='+str(runtime),'--ramp_time='+str(ramp),'--numjobs=1',
            '--group_reporting=1','--percentile_list=50:99','--lat_percentiles=1']
    defs=[('random-read-qd32','randread','4k',32),('sequential-read','read','1m',32)]
    if kind!='raw-readonly':
        defs=[('write-fsync-qd1','randwrite','4k',1),*defs,
              ('random-write-qd32','randwrite','4k',32),('sequential-write','write','1m',32)]
    jobs=[]
    for repeat in range(1,reps+1):
        for name,rw,bs,qd in defs:
            argv=common+['--name='+name,'--rw='+rw,'--bs='+bs,'--iodepth='+str(qd),
                         '--ioengine='+('psync' if qd==1 else 'libaio')]
            if qd==1:argv+=['--fsync=1']
            if rw in ('write','randwrite'):argv+=['--end_fsync=1']
            if kind=='raw-readonly':argv+=['--readonly']
            jobs.append(dict(name=name,repeat=repeat,label=LABELS[kind],argv=argv))
    return jobs

def fio_metrics(raw,name):
    require(len(raw.get('jobs',[]))==1,'exactly one fio result required')
    job=raw['jobs'][0];require(job.get('error')==0,'fio reported an I/O error')
    direction='write' if 'write' in name or 'fsync' in name else 'read'
    io=job.get(direction,{})
    out={'iops':io.get('iops'),'bytes_per_second':io.get('bw_bytes')}
    require(all(type(v) in (int,float) and math.isfinite(v) and v>0 for v in out.values()),'missing/nonpositive fio metric')
    if name=='write-fsync-qd1':
        pct=job.get('sync',{}).get('lat_ns',{}).get('percentile',{})
        for p in ('50','99'):
            vals=[v for k,v in pct.items() if float(k)==float(p)]
            require(len(vals)==1 and type(vals[0]) in (int,float) and math.isfinite(vals[0]) and vals[0]>=0,'missing fsync percentile')
            out['fsync_p'+p+'_ms']=vals[0]/1e6
    return out

def execute(argv,timeout,cwd=None):
    require(isinstance(argv,list) and argv and all(isinstance(a,str) for a in argv),'argv vector required')
    kwargs=dict(stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True,cwd=cwd)
    if os.name=='posix':kwargs['start_new_session']=True
    p=subprocess.Popen(argv,**kwargs)
    try:out,err=p.communicate(timeout=timeout)
    except subprocess.TimeoutExpired:
        if os.name=='posix':os.killpg(p.pid,signal.SIGKILL)
        else:p.kill()
        p.communicate(timeout=10)
        raise TimeoutError('command exceeded its deadline: '+argv[0])
    require(p.returncode==0,'command failed: '+json.dumps(argv)+'; '+err[-2000:])
    return out

def syncfs(root):
    fd=os.open(root,os.O_RDONLY|os.O_DIRECTORY)
    try:
        libc=ctypes.CDLL(None,use_errno=True)
        if libc.syncfs(fd)!=0:raise OSError(ctypes.get_errno(),'syncfs failed')
    finally:os.close(fd)

def timed_workload(name,operation,root):
    started=time.monotonic_ns();operation();finished=time.monotonic_ns()
    syncfs(root);flushed=time.monotonic_ns()
    return dict(name=name,operation_seconds=(finished-started)/1e9,
                final_flush_seconds=(flushed-finished)/1e9,total_seconds=(flushed-started)/1e9)

def check_pins(m):
    for pin in m.get('pins',[]):
        p=pathlib.Path(pin['path']);require(p.is_file() and not p.is_symlink(),'pin is not a regular file')
        h=hashlib.sha256()
        with p.open('rb') as f:
            for block in iter(lambda:f.read(1024*1024),b''):h.update(block)
        require(h.hexdigest()==pin['sha256'],'pin mismatch: '+str(p))

def preflight(m,allow_mutating):
    require(sys.platform=='linux','execution requires Linux; plan is portable')
    p=pathlib.Path(m['target']);st=p.lstat();kind=m['kind']
    require(not p.is_symlink(),'target symlink refused')
    if kind=='raw-readonly':
        require(stat.S_ISBLK(st.st_mode),'raw read target must be a block device')
    elif kind=='file-ext4-direct':
        require(allow_mutating,'write rows require --allow-mutating')
        require(stat.S_ISREG(st.st_mode) and st.st_nlink==1,'baseline needs a dedicated regular file')
        need=m.get('offset_bytes',0)+m['size_bytes']
        require(st.st_size>=need and st.st_blocks*512>=need,'baseline must already be fully preallocated')
        fs=json.loads(execute(['findmnt','-J','-T',str(p),'-o','FSTYPE'],10))
        require(fs['filesystems'][0]['fstype']=='ext4','baseline must be on ext4')
    else:
        require(allow_mutating and stat.S_ISBLK(st.st_mode),'release write target requires explicit block device')
        dev=p.resolve().name
        model=pathlib.Path('/sys/class/block',dev,'device/model').read_text().strip()
        expected='SeaweedFS V3 BlockVol' if kind=='nvme-tcp' else 'BlockVol'
        require(model==expected,'target does not identify as the released frontend')
        tree=json.loads(execute(['lsblk','-J','-o','PATH,MOUNTPOINTS',str(p)],10))
        def unmounted(row):
            require(not any(row.get('mountpoints') or []),'fio target or child is mounted')
            for child in row.get('children',[]):unmounted(child)
        for row in tree['blockdevices']:unmounted(row)
    check_pins(m)

def run(m,output,allow_mutating):
    # Refuse an existing directory before any subprocess or target read.
    require(not output.is_symlink(),'output symlink refused')
    output.mkdir(parents=False,exist_ok=False)
    result=dict(schema='t1-result/v1',mode=m.get('mode'),counted=False,label=LABELS.get(m.get('kind')),
                product_revision=m.get('product_revision'),runner_revision=m.get('runner_revision'),
                status='FAILED',fio=[],workloads=[],unsupported=['ublk'],raw_write='NOT RUN: no sacrificial device')
    try:
        jobs=plan(m);preflight(m,allow_mutating)
        (output/'manifest.json').write_text(json.dumps(m,indent=2)+'\n')
        (output/'plan.json').write_text(json.dumps(jobs,indent=2)+'\n')
        (output/'fio-version.txt').write_text(execute([m.get('fio','fio'),'--version'],10))
        for i,job in enumerate(jobs):
            raw=execute(job['argv'],m.get('runtime_seconds',60)+m.get('ramp_seconds',10)+30)
            (output/(str(i)+'.fio.json')).write_text(raw)
            result['fio'].append({**{k:v for k,v in job.items() if k!='argv'},**fio_metrics(json.loads(raw),job['name'])})
        if m['kind']!='raw-readonly':
            for repeat in range(1,m.get('repetitions',3)+1):
                for w in m.get('workloads',[]):
                    require(w['name'] in WORKLOADS,'unknown workload')
                    root=pathlib.Path(w['cwd'])
                    require(root.is_dir() and root.is_absolute(),'existing workload mount required')
                    # The pinned workload program owns its exact README input/validation;
                    # the harness always measures and enforces the final syncfs itself.
                    require(w['argv'][0] in {p['path'] for p in m.get('pins',[])},'workload executable must be pinned')
                    prep=[str(a).replace('{repeat}',str(repeat)) for a in w.get('prepare_argv',[])]
                    require(prep and prep[0] in {p['path'] for p in m.get('pins',[])},'pinned preparation argv required')
                    execute(prep,w.get('timeout_seconds',300),str(root))
                    argv=[str(a).replace('{repeat}',str(repeat)) for a in w['argv']]
                    stdout=[]
                    def operation():stdout.append(execute(argv,w.get('timeout_seconds',300),str(root)))
                    measured=timed_workload(w['name'],operation,root)
                    receipt=json.loads(stdout[0])
                    require(receipt.get('schema')=='t1-workload/v1' and receipt.get('name')==w['name'] and receipt.get('verified') is True,'missing workload verification receipt')
                    require(receipt.get('items',0)>0,'workload did no work')
                    if w['name']=='cold-find-stat':require(receipt.get('cold_scope')=='private-guest','cold cache must be confined to a private guest')
                    op=receipt.get('operation_seconds')
                    require(type(op) in (int,float) and math.isfinite(op) and 0<op<=measured['operation_seconds'],'invalid operation timing')
                    measured['driver_seconds']=measured['operation_seconds']
                    measured['operation_seconds']=op
                    measured['total_seconds']=op+measured['final_flush_seconds']
                    result['workloads'].append(dict(**measured,repeat=repeat,receipt=receipt))
        result['status']='PASS'
        result['counted']=m['mode']=='counted'
        return result
    except Exception as e:
        result['error']=str(e);raise
    finally:(output/'result.json').write_text(json.dumps(result,indent=2)+'\n')

def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--manifest',type=pathlib.Path,required=True)
    p.add_argument('--output',type=pathlib.Path)
    p.add_argument('--plan-only',action='store_true')
    p.add_argument('--allow-mutating',action='store_true')
    a=p.parse_args()
    try:
        m=json.loads(a.manifest.read_text());jobs=plan(m)
        if a.plan_only:print(json.dumps(dict(mode=m['mode'],counted=False,label=LABELS[m['kind']],jobs=jobs),indent=2));return 0
        require(a.output is not None,'--output required for execution')
        print(json.dumps(run(m,a.output,a.allow_mutating),indent=2));return 0
    except Exception as e:print('T1 refused/failed: '+str(e),file=sys.stderr);return 1

if __name__=='__main__':raise SystemExit(main())
