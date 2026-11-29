#!/usr/bin/env python3
"""T1 participant benchmark; setup/teardown belongs to the runner scenario.

Raw reads and writes are NOT RUN in this round. Writes use a preallocated ext4 file or an
explicitly identified released frontend. Rehearsals never emit counted evidence.
"""
import argparse
import contextvars
import tempfile
import threading
import uuid
import urllib.parse
import urllib.request
import ipaddress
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
RAW_NOT_RUN='NOT RUN: no writable raw device on M01; reads of never-written blocks are not a measurement; raw fill/read/write deferred to a separately booked scratch partition'
WORKLOADS = {'npm-ci','git-clone','untar-5000','untar-100000','cold-find-stat','create-fsync-2000'}

def require(ok, reason):
    if not ok: raise ValueError(reason)

def plan(m):
    require(m.get('schema')=='t1/v1','manifest schema must be t1/v1')
    require(m.get('mode') in ('rehearsal','counted','diagnostic'),'explicit mode required')
    for field in ('product_revision','runner_revision'):
        require(re.fullmatch('[0-9a-f]{40}',m.get(field,'')),field+' needs a full commit')
    kind=m.get('kind');require(kind in LABELS,'unsupported frontend (ublk is unsupported)')
    require(m['mode']!='diagnostic' or kind=='raw-readonly','diagnostic mode is raw-readonly only')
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
    if kind=='raw-readonly':return []
    common=[m.get('fio','fio'),'--output-format=json','--size='+str(size),'--offset='+str(offset),
            '--filename='+target,'--allow_file_create=0','--direct=1','--time_based=1',
            '--runtime='+str(runtime),'--ramp_time='+str(ramp),'--numjobs=1',
            '--group_reporting=1','--percentile_list=50:99:99.9','--clat_percentiles=1','--lat_percentiles=1']
    defs=[('write-fsync-qd1','randwrite','4k',1),('random-read-qd32','randread','4k',32),
          ('sequential-read','read','1m',32),('random-write-qd32','randwrite','4k',32),('sequential-write','write','1m',32)]
    jobs=[]
    for repeat in range(1,reps+1):
        for name,rw,bs,qd in defs:
            argv=common+['--name='+name,'--rw='+rw,'--bs='+bs,'--iodepth='+str(qd),
                         '--ioengine='+('psync' if qd==1 else 'libaio')]
            if qd==1:argv+=['--fsync=1']
            if rw in ('write','randwrite'):argv+=['--end_fsync=1']
            jobs.append(dict(name=name,repeat=repeat,label=LABELS[kind],argv=argv))
    if kind!='raw-readonly':
        duration=m.get('mixed_runtime_seconds',600 if m['mode']=='counted' else 3)
        require(type(duration) is int and 1<=duration<=600,'bounded mixed duration required')
        if m['mode']=='counted':require(duration==600,'counted mixed job requires ten minutes')
        argv=[a for a in common if not a.startswith('--runtime=')]+[
            '--name=mixed-70r30w','--rw=randrw','--rwmixread=70','--bs=4k',
            '--iodepth=32','--ioengine=libaio','--runtime='+str(duration),
            '--end_fsync=1','--write_iops_log=mixed','--write_lat_log=mixed',
            '--log_avg_msec=1000','--log_unix_epoch=1','--per_job_logs=0']
        jobs.append(dict(name='mixed-70r30w',repeat=1,label=LABELS[kind],argv=argv))
    return jobs


def fill_plan(m):
    require(m['kind']!='raw-readonly','raw is read-only; seeded range proof is not yet supported')
    return [m.get('fio','fio'),'--name=full-range-fill','--output-format=json',
            '--filename='+m['target'],'--size='+str(m['size_bytes']),
            '--offset='+str(m.get('offset_bytes',0)),'--allow_file_create=0',
            '--direct=1','--rw=write','--bs=1m','--ioengine=psync','--time_based=0',
            '--refill_buffers=1','--scramble_buffers=1','--randrepeat=0',
            '--zero_buffers=0','--end_fsync=1']

def metric_names(name):
    directions=('read','write') if name=='mixed-70r30w' else (('write',) if 'write' in name or 'fsync' in name else ('read',))
    names=[]
    for direction in directions:
        names += [direction+'_iops',direction+'_bytes_per_second']
        names += [direction+'_clat_p'+p+'_ms' for p in ('50','99','99_9')]
    if name=='write-fsync-qd1':names += ['fsync_p'+p+'_ms' for p in ('50','99','99_9')]
    return names


def fio_metrics(raw,name):
    require(len(raw.get('jobs',[]))==1,'exactly one fio result required')
    job=raw['jobs'][0];require(job.get('error')==0,'fio reported an I/O error')
    out={}
    def percentiles(pct,prefix):
        for p in ('50','99','99.9'):
            vals=[v for k,v in pct.items() if float(k)==float(p)]
            require(len(vals)==1 and type(vals[0]) in (int,float) and math.isfinite(vals[0]) and vals[0]>=0,'missing '+prefix+' percentile '+p)
            out[prefix+'_p'+p.replace('.','_')+'_ms']=vals[0]/1e6
    for direction in ('read','write') if name=='mixed-70r30w' else (('write',) if 'write' in name or 'fsync' in name else ('read',)):
        io=job.get(direction,{})
        for field,key in [('iops','iops'),('bw_bytes','bytes_per_second')]:
            value=io.get(field)
            require(type(value) in (int,float) and math.isfinite(value) and value>0,'missing/nonpositive fio metric')
            out[direction+'_'+key]=value
        percentiles(io.get('clat_ns',{}).get('percentile',{}),direction+'_clat')
    if name=='write-fsync-qd1':percentiles(job.get('sync',{}).get('lat_ns',{}).get('percentile',{}),'fsync')
    return out


AUDIT=contextvars.ContextVar('command_audit',default=None)


def execute(argv,timeout,cwd=None,evidence=None):
    require(isinstance(argv,list) and argv and all(isinstance(a,str) for a in argv),'argv vector required')
    require(type(timeout) in (int,float) and 0<timeout<=1800,'bounded command timeout required')
    evidence=evidence or AUDIT.get()
    if evidence is None:
        with tempfile.TemporaryDirectory() as d:return execute(argv,timeout,cwd,pathlib.Path(d))
    folder=pathlib.Path(evidence)/uuid.uuid4().hex;folder.mkdir(parents=True)
    record=dict(argv=argv,cwd=cwd,timeout_seconds=timeout,started_ns=time.time_ns(),state='STARTING')
    def save():(folder/'command.json').write_text(json.dumps(record,indent=2)+'\n')
    save()
    with (folder/'stdout').open('wb') as out,(folder/'stderr').open('wb') as err:
        kwargs=dict(stdout=out,stderr=err,cwd=cwd)
        if os.name=='posix':kwargs['start_new_session']=True
        try:p=subprocess.Popen(argv,**kwargs)
        except Exception as e:record.update(state='START_FAILED',error=str(e));save();raise
        record.update(pid=p.pid,state='RUNNING');save()
        try:p.wait(timeout=timeout)
        except subprocess.TimeoutExpired:
            record['timed_out']=True
            try:
                if os.name=='posix':os.killpg(p.pid,signal.SIGKILL)
                else:p.kill()
            except ProcessLookupError:pass
            try:p.wait(timeout=5)
            except subprocess.TimeoutExpired:
                record.update(state='OUTCOME_UNKNOWN',unreaped_pid=p.pid)
            else:record['state']='TIMED_OUT_REAPED'
        else:record['state']='EXITED'
        record.update(exit_code=p.returncode,ended_ns=time.time_ns());save()
    if record.get('timed_out'):raise TimeoutError('command deadline; disposition '+record['state']+'; receipt '+str(folder))
    require(p.returncode==0,'command failed; receipt '+str(folder))
    return (folder/'stdout').read_text(errors='replace')


def syncfs(root):
    # A stuck syncfs is confined to a separately timed, evidenced worker.
    execute([sys.executable,str(pathlib.Path(__file__).with_name('flush.py')),str(root)],30)


def timed_workload(name,operation,root,before_flush=lambda:None):
    started=time.monotonic_ns();operation();finished=time.monotonic_ns()
    before_flush();syncfs(root);flushed=time.monotonic_ns()
    return dict(name=name,operation_seconds=(finished-started)/1e9,
                final_flush_seconds=(flushed-finished)/1e9,total_seconds=(flushed-started)/1e9)


class CutSampler:
    """Same-host durable status, with the product's own wall-clock cut times."""
    def __init__(self,url,volume,output):
        parsed=urllib.parse.urlparse(url)
        require(parsed.scheme=='http' and parsed.hostname and ipaddress.ip_address(parsed.hostname).is_loopback and parsed.path=='/status/durable','loopback durable status URL required')
        require(parsed.query=='volume='+urllib.parse.quote(volume,safe=''),'status volume query mismatch')
        self.url=url;self.volume=volume;self.output=output;self.stop=threading.Event();self.records=[]
        self.thread=threading.Thread(target=self.sample,daemon=True)
    def capture(self):
        row=dict(observed_ns=time.time_ns())
        try:
            with urllib.request.urlopen(self.url,timeout=2) as response:body=json.load(response)
            rows=[v for v in body['Volumes'] if v['VolumeID']==self.volume]
            require(len(rows)==1,'status volume missing/ambiguous')
            row['stats']=rows[0]['Chunk']['Stats']
            row['current_cut']=rows[0]['Chunk'].get('CurrentCut')
        except Exception as e:row['error']=str(e)
        self.records.append(row)
        with self.output.open('a') as f:f.write(json.dumps(row)+'\n')
        return row
    def sample(self):
        while not self.stop.wait(1):self.capture()
    def start(self):
        self.capture()  # bracket even a sub-second cut with counter observations
        self.thread.start()
    def finish(self,begin,end):
        self.stop.set();self.thread.join(3)
        require(not self.thread.is_alive(),'status sampler still running')
        self.capture()
        require(self.records and not any('error' in r for r in self.records),'cut sampler incomplete')
        cuts={};previous=self.records[0]['stats'].get('CutsOK',0)
        def attempts(stats):
            counters={k:stats.get(k,0) for k in ('CutsOK','CutsNoop','CutsFailed')}
            counters.update({'CutsRefused/'+reason:value for reason,value in (stats.get('CutsRefused') or {}).items()})
            require(all(type(n) is int and n>=0 for n in counters.values()),'invalid cut attempt counter')
            return counters
        prior=attempts(self.records[0]['stats'])
        self.overlap=any(r.get('current_cut') for r in self.records)
        for row in self.records[1:]:
            current=attempts(row['stats']);keys=set(prior)|set(current)
            require(all(current.get(k,0)>=prior.get(k,0) for k in keys),'cut attempt counter reset; attribution unavailable')
            self.overlap=self.overlap or any(current.get(k,0)>prior.get(k,0) for k in keys)
            prior=current
        for row in self.records[1:]:
            stats=row['stats'];count=stats.get('CutsOK',0)
            require(previous<=count<=previous+1,'cut observations missed a successful cut or daemon restarted')
            if count>previous and begin<=stats.get('LastCutNs',0)<=end:cuts[stats['LastCutNs']]=stats.get('LastCut',{})
            previous=count
        (self.output.parent/(self.output.stem+'-times.json')).write_text(json.dumps([dict(completed_ns=n,started_ns=n-v.get('TotalNs',0),measurements=v) for n,v in sorted(cuts.items())],indent=2)+'\n')
        return len(cuts)


def prove_current_cut(m,output):
    # Omitted CurrentCut is normal idle only on a build containing its typed source/wiring.
    revision=m['product_revision'];source=m.get('product_source','')
    require(source.startswith('/'),'product_source checkout required for capability proof')
    commit=execute(['git','-C',source,'rev-parse',revision+'^{commit}'],10).strip()
    require(commit==revision,'product source revision mismatch')
    paths={'core/storage/chunk_seam.go':r'CurrentCut\s+\*CurrentCutStatus',
           'core/frontend/durable/provider.go':r'CurrentCut\s+\*storage\.CurrentCutStatus'}
    proof=dict(product_revision=revision,typed_current_cut=False,source_blobs={})
    for path,pattern in paths.items():
        content=execute(['git','-C',source,'show',revision+':'+path],10)
        require(re.search(pattern,content),'candidate source lacks typed CurrentCut: '+path)
        if path.endswith('provider.go'):require('cs.CurrentCut = cs.Stats.CurrentCut' in content,'typed CurrentCut is not wired to status')
        proof['source_blobs'][path]=hashlib.sha256(content.encode()).hexdigest()
    parsed=urllib.parse.urlparse(m['status_url'])
    require(parsed.scheme=='http' and parsed.hostname and ipaddress.ip_address(parsed.hostname).is_loopback,'holder status must be loopback')
    status_url=urllib.parse.urlunparse(parsed._replace(path='/status',query='',fragment=''))
    with urllib.request.urlopen(status_url,timeout=2) as response:status=json.load(response)
    (output/'holder-status.json').write_text(json.dumps(status,indent=2)+'\n')
    proof['holder_version']=status.get('Version')
    require(proof['holder_version']==revision+' modified=false','holder must report the exact clean typed-status build revision')
    proof['typed_current_cut']=True
    (output/'status-capability.json').write_text(json.dumps(proof,indent=2)+'\n')
    return proof


def status_idle(row):
    stats=row.get('stats',{})
    return 'error' not in row and stats.get('DirtyChunks')==0 and stats.get('Reconciling') is False and stats.get('PendingUnresolved') is False and not row.get('current_cut')


def wait_postfill_idle(m,output):
    bound=m.get('postfill_idle_timeout_seconds',1800)
    require(type(bound) in (int,float) and 0<bound<=1800,'bounded post-fill wait required')
    sampler=CutSampler(m['status_url'],m['volume'],output/'postfill-status.jsonl')
    started=time.monotonic();deadline=started+bound
    receipt=dict(status='WAITING',timeout_seconds=bound)
    def save():(output/'postfill-wait.json').write_text(json.dumps(receipt,indent=2)+'\n')
    save()
    while True:
        row=sampler.capture();receipt['last_observation']=row
        receipt['wait_seconds']=time.monotonic()-started
        if status_idle(row):receipt['status']='IDLE';save();return receipt
        if time.monotonic()>=deadline:
            receipt['status']='NO_IDLE_WITHIN_BOUND';save()
            raise TimeoutError('product did not become idle after fill within bound; retained as finding')
        save();time.sleep(min(1,max(0,deadline-time.monotonic())))


def check_pins(m):
    require(len({p['path'] for p in m.get('pins',[])})==len(m.get('pins',[])),'duplicate pin path')
    for pin in m.get('pins',[]):
        p=pathlib.Path(pin['path']);require(p.is_file() and not p.is_symlink(),'pin is not a regular file')
        h=hashlib.sha256()
        with p.open('rb') as f:
            for block in iter(lambda:f.read(1024*1024),b''):h.update(block)
        require(h.hexdigest()==pin['sha256'],'pin mismatch: '+str(p))

def bind_workload(m,w,repeat):
    pins={p['path']:p['sha256'] for p in m.get('pins',[])}
    worker=pathlib.Path(__file__).with_name('workload.py').resolve()
    identity=None
    for field,phase in [('prepare_argv','prepare'),('argv','run')]:
        argv=[str(a).replace('{repeat}',str(repeat)) for a in w[field]]
        require(len(argv)==11 and argv[2]==phase,'supplied workload command required')
        require(argv[0] in pins and argv[1] in pins,'interpreter and driver must be pinned')
        require(hashlib.sha256(pathlib.Path(argv[1]).read_bytes()).hexdigest()==hashlib.sha256(worker.read_bytes()).hexdigest()==pins[argv[1]],'supplied driver bytes mismatch')
        require(argv[3::2]==['--name','--root','--assets','--repeat'],'exact workload flags required')
        values=argv[4::2]
        require(values[0]==w['name'] and values[1]==w['cwd'] and values[3]==str(repeat),'workload name/root/repeat mismatch')
        require(values[2] in pins,'asset config must be pinned')
        require(hashlib.sha256(pathlib.Path(values[2]).read_bytes()).hexdigest()==pins[values[2]],'asset config mismatch')
        if identity is not None:require(values==identity,'prepare/run identity mismatch')
        identity=values
    config=json.loads(pathlib.Path(identity[2]).read_text())
    for asset in config.values():
        if isinstance(asset,dict):require(pins.get(asset.get('path'))==asset.get('sha256') and asset.get('sha256'),'asset must be pinned')
    needed={'npm-ci':'npm_tar','git-clone':'git_bundle','untar-5000':'tar5000','untar-100000':'tar100000','cold-find-stat':'tar100000'}.get(w['name'])
    if needed:require(needed in config,'missing workload asset')
    if w['name']=='git-clone':require(re.fullmatch('[0-9a-f]{40}',config.get('git_revision','')),'pinned git revision required')
    normalized={k:({'sha256':v['sha256']} if isinstance(v,dict) else v) for k,v in config.items()}
    return hashlib.sha256(json.dumps(normalized,sort_keys=True).encode()).hexdigest()


def disk_identity(path):
    # Both paths are measured on the same host; virtual frontend model is not physical media evidence.
    fs=json.loads(execute(['findmnt','-J','-T',str(path),'-o','SOURCE,FSTYPE,UUID,MAJ:MIN'],10))['filesystems'][0]
    require(fs.get('fstype')=='ext4' and fs.get('uuid'),'physical backing filesystem must be identified ext4')
    tree=json.loads(execute(['lsblk','-s','-J','-o','TYPE,MODEL,SERIAL',fs['source']],10))
    leaves=[]
    def walk(row):
        if row.get('type')=='disk':leaves.append(row)
        for child in row.get('children',[]):walk(child)
    for row in tree['blockdevices']:walk(row)
    require(len(leaves)==1 and leaves[0].get('model') and leaves[0].get('serial'),'one physical disk model/serial required')
    return dict(filesystem_uuid=fs['uuid'],model=leaves[0]['model'].strip(),serial=leaves[0]['serial'].strip())


def physical_identity(m):
    if m.get('execution_scope')!='private-guest':return disk_identity(m['durable_root'])
    path=m.get('host_backing_receipt')
    require(path in {p['path'] for p in m.get('pins',[])},'private guest requires a pinned host backing receipt')
    receipt=json.loads(pathlib.Path(path).read_text())
    require(receipt.get('schema')=='t1-host-backing/v1' and receipt.get('product_revision')==m['product_revision'] and receipt.get('participant')==m['kind'],'host backing receipt identity mismatch')
    require(receipt.get('guest_id')==m.get('guest_id') and receipt.get('guest_id'),'guest backing identity required')
    require(receipt.get('durable_root') and receipt.get('baseline_path') and receipt.get('same_filesystem') is True,'host must attest baseline/durable-root filesystem identity')
    physical=receipt.get('physical',{})
    require(all(physical.get(k) for k in ('model','serial','filesystem_uuid')),'host physical identity incomplete')
    return physical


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
    for w in m.get('workloads',[]):
        for repeat in range(1,m.get('repetitions',3)+1):bind_workload(m,w,repeat)
    if m['mode']=='counted':
        require(m['kind']!='raw-readonly','raw is a separate non-gating diagnostic, not a counted comparator')
        require(m.get('execution_scope') in ('host','private-guest'),'record execution scope')
        if m['execution_scope']=='host':
            require(m.get('durable_root') and pathlib.Path(m['durable_root']).is_dir(),'existing durable root required')
            if kind=='file-ext4-direct':require(disk_identity(p)==disk_identity(m['durable_root']),'baseline must share durable filesystem')
        physical_identity(m)
        if kind in ('nvme-tcp','iscsi'):
            require(m.get('status_url') and m.get('volume'),'cut status source required')

def run(m,output,allow_mutating):
    # Refuse an existing directory before any subprocess or target read.
    require(not output.is_symlink(),'output symlink refused')
    output.mkdir(parents=False,exist_ok=False)
    result=dict(schema='t1-result/v1',mode=m.get('mode'),counted=False,label=LABELS.get(m.get('kind')),
                product_revision=m.get('product_revision'),runner_revision=m.get('runner_revision'),
                status='FAILED',fio=[],workloads=[],unsupported=['ublk'],raw_read=RAW_NOT_RUN,raw_write=RAW_NOT_RUN)
    def progress(stage):
        result['stage']=stage
        (output/'result.json').write_text(json.dumps(result,indent=2)+'\n')
    token=AUDIT.set(output/'commands')
    progress('PREFLIGHT')
    try:
        jobs=plan(m)
        if m['kind']=='raw-readonly':
            result.update(kind=m['kind'],status='NOT RUN',reason=RAW_NOT_RUN)
            return result
        preflight(m,allow_mutating)
        result['kind']=m['kind'];result['repetitions']=m.get('repetitions',3)
        result['workload_inputs']={w['name']:bind_workload(m,w,1) for w in m.get('workloads',[])}
        result['execution_scope']=m.get('execution_scope','host')
        if m['mode']=='counted':
            result['physical']=physical_identity(m)
            if m['kind'] in ('nvme-tcp','iscsi'):result['status_capability']=prove_current_cut(m,output)
        progress('FILL')
        fill=execute(fill_plan(m),m.get('fill_timeout_seconds',1800))
        rawfill=json.loads(fill);require(len(rawfill.get('jobs',[]))==1 and rawfill['jobs'][0].get('error')==0 and rawfill['jobs'][0].get('write',{}).get('io_bytes')==m['size_bytes'],'incomplete range fill')
        (output/'fill.json').write_text(fill)
        result['filled_bytes']=m['size_bytes']
        if m['kind'] in ('nvme-tcp','iscsi'):
            progress('POST_FILL_WAIT')
            result['postfill_wait']=wait_postfill_idle(m,output)
        (output/'manifest.json').write_text(json.dumps(m,indent=2)+'\n')
        (output/'plan.json').write_text(json.dumps(jobs,indent=2)+'\n')
        (output/'fio-version.txt').write_text(execute([m.get('fio','fio'),'--version'],10))
        for i,job in enumerate(jobs):
            progress(job['name'])
            argv=job['argv']
            if job['name']=='mixed-70r30w':
                argv=[a.replace('_log=mixed','_log='+str(output.resolve()/'mixed')) for a in argv]
            duration=m.get('mixed_runtime_seconds',600 if m['mode']=='counted' else 3) if job['name']=='mixed-70r30w' else m.get('runtime_seconds',60)
            sampler=None;begin=time.time_ns()
            if m['kind'] in ('nvme-tcp','iscsi'):
                sampler=CutSampler(m['status_url'],m['volume'],output/(str(i)+'-cut-status.jsonl'));sampler.start()
            try:raw=execute(argv,duration+m.get('ramp_seconds',10)+30)
            finally:
                if sampler:
                    observed=sampler.finish(begin,time.time_ns())
                    result.setdefault('cut_windows',[]).append(dict(name=job['name'],repeat=job['repeat'],begin_ns=begin,end_ns=time.time_ns(),cut_overlap=bool(sampler.overlap),installed_cuts=observed,status_log=sampler.output.name))
                    if job['name']=='mixed-70r30w':result['cuts_observed']=observed
            if job['name']=='mixed-70r30w':
                for suffix in ('_iops.log','_lat.log','_clat.log'):
                    log=output/('mixed'+suffix)
                    require(log.is_file() and log.stat().st_size>0,'mixed per-second log missing: '+suffix)
            if sampler and job['name']=='mixed-70r30w' and m['mode']=='counted':require(result['cuts_observed']>0,'mixed window contained no cut: NOT QUALIFIED')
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
                    measured=timed_workload(w['name'],operation,root,lambda:progress('FINAL_FLUSH '+w['name']))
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
    finally:
        result['unreaped_commands']=[json.loads(p.read_text()) for p in (output/'commands').glob('*/command.json') if json.loads(p.read_text()).get('unreaped_pid')]
        if result['unreaped_commands']:result['status']='OUTCOME_UNKNOWN'
        progress(result['status']);AUDIT.reset(token)

def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--manifest',type=pathlib.Path,required=True)
    p.add_argument('--output',type=pathlib.Path)
    p.add_argument('--plan-only',action='store_true')
    p.add_argument('--allow-mutating',action='store_true')
    a=p.parse_args()
    try:
        m=json.loads(a.manifest.read_text());jobs=plan(m)
        if a.plan_only:print(json.dumps(dict(mode=m['mode'],counted=False,label=LABELS[m['kind']],jobs=jobs,raw_read=RAW_NOT_RUN,raw_write=RAW_NOT_RUN),indent=2));return 0
        require(a.output is not None,'--output required for execution')
        print(json.dumps(run(m,a.output,a.allow_mutating),indent=2));return 0
    except Exception as e:print('T1 refused/failed: '+str(e),file=sys.stderr);return 1

if __name__=='__main__':raise SystemExit(main())
