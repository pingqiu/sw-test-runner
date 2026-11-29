#!/usr/bin/env python3
"""Pinned README workload driver, executed inside the participant filesystem.

prepare is outside the measured interval; run returns a verification receipt.
The T1 harness separately times and enforces the subsequent syncfs.
"""
import argparse
import hashlib
import json
import os
import pathlib
import subprocess
import tarfile
import time
import sys

def require(ok,msg):
    if not ok:raise ValueError(msg)

def checked(argv,cwd=None):
    try:r=subprocess.run(argv,cwd=cwd,capture_output=True,text=True,timeout=300)
    except subprocess.TimeoutExpired as e:
        print(json.dumps(dict(argv=argv,cwd=cwd,timed_out=True)),file=sys.stderr)
        for stream in (e.stdout,e.stderr):
            if stream:print(stream.decode(errors='replace') if isinstance(stream,bytes) else stream,file=sys.stderr)
        raise
    print(json.dumps(dict(argv=argv,cwd=cwd,exit_code=r.returncode,stdout=r.stdout,stderr=r.stderr)),file=sys.stderr)
    require(r.returncode==0,'nested workload command failed')
    return r.stdout

def asset(config,key):
    a=config[key];p=pathlib.Path(a['path']);h=hashlib.sha256()
    with p.open('rb') as f:
        for b in iter(lambda:f.read(1024*1024),b''):h.update(b)
    require(h.hexdigest()==a['sha256'],'asset pin mismatch: '+key)
    return p

def validate_tar(p,expected=None):
    with tarfile.open(p) as t:
        files=0
        for entry in t:
            parts=pathlib.PurePosixPath(entry.name).parts
            require(parts and not entry.name.startswith('/') and '..' not in parts,'unsafe archive path')
            require(entry.isdir() or entry.isfile(),'archive links/devices refused')
            files+=int(entry.isfile())
        if expected is not None:require(files==expected,'archive file count does not match README row')

def paths(args):
    root=args.root.resolve();require(root.is_dir(),'participant root must exist')
    parent=root/'t1-workloads'/str(args.repeat)
    return parent/args.name

def prepare(args,c):
    d=paths(args);d.parent.mkdir(parents=True,exist_ok=True)
    if args.name=='npm-ci':
        archive=asset(c,'npm_tar');validate_tar(archive)
        d.mkdir();checked(['tar','-xf',str(archive),'--no-same-owner','-C',str(d)])
        lock=json.loads((d/'project/package-lock.json').read_text())
        require(len(lock.get('packages',{}))-1==617,'npm lock must contain the pinned 617 packages')
    elif args.name in ('untar-5000','untar-100000','cold-find-stat'):
        count=5000 if args.name=='untar-5000' else 100000
        archive=asset(c,'tar5000' if count==5000 else 'tar100000');validate_tar(archive,count)
        d.mkdir()
        if args.name=='cold-find-stat':
            checked(['tar','-xf',str(archive),'--no-same-owner','-C',str(d)])
            # Only the private Firecracker guest may drop its own caches.
            product=pathlib.Path('/sys/devices/virtual/dmi/id/product_name').read_text().strip()
            require('Firecracker' in product,'cold cache preparation requires the private Firecracker guest')
            os.sync()
            pathlib.Path('/proc/sys/vm/drop_caches').write_text('3\n')
    elif args.name=="git-clone":
        asset(c,"git_bundle");d.mkdir()
    else:d.mkdir()

def run(args,c):
    d=paths(args);require(d.is_dir(),'workload must be prepared outside timing')
    n=0
    started=time.monotonic_ns();operation_end=started
    if args.name=='npm-ci':
        checked(['npm','ci','--offline','--cache',str(d/'cache')],str(d/'project'))
        operation_end=time.monotonic_ns()
        require((d/'project/node_modules').is_dir(),'npm produced no node_modules');n=617
    elif args.name=='git-clone':
        bundle=pathlib.Path(c['git_bundle']['path'])
        checked(['git','clone','--no-hardlinks',str(bundle),str(d/'repo')])
        operation_end=time.monotonic_ns()
        got=checked(['git','-C',str(d/'repo'),'rev-parse','HEAD']).strip()
        require(got==c['git_revision'],'cloned revision mismatch');n=1
    elif args.name.startswith('untar-'):
        n=int(args.name.split('-')[1]);archive=pathlib.Path(c['tar5000' if n==5000 else 'tar100000']['path'])
        checked(['tar','-xf',str(archive),'--no-same-owner','-C',str(d)])
        operation_end=time.monotonic_ns()
        require(sum(p.is_file() for p in d.rglob('*'))==n,'untar output count mismatch')
    elif args.name=='cold-find-stat':
        for p in d.rglob('*'):
            p.stat();n+=int(p.is_file())
        operation_end=time.monotonic_ns()
        require(n==100000,'find/stat count mismatch')
    elif args.name=='create-fsync-2000':
        data=b't1-verified-payload\n'*215
        for i in range(2000):
            with (d/str(i)).open('xb') as f:f.write(data);f.flush();os.fsync(f.fileno())
        operation_end=time.monotonic_ns()
        require(all(p.read_bytes()==data for p in d.iterdir()),'fsynced data mismatch');n=2000
    else:raise ValueError('unknown workload')
    receipt=dict(schema='t1-workload/v1',name=args.name,verified=True,items=n,
                 operation_seconds=(operation_end-started)/1e9,
                 verification_seconds=(time.monotonic_ns()-operation_end)/1e9)
    if args.name=='cold-find-stat':receipt['cold_scope']='private-guest'
    return receipt

def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('phase',choices=['prepare','run']);p.add_argument('--name',required=True)
    p.add_argument('--root',type=pathlib.Path,required=True);p.add_argument('--assets',type=pathlib.Path,required=True)
    p.add_argument('--repeat',type=int,required=True);a=p.parse_args()
    require(a.repeat in (1,2,3),'repeat must be 1..3')
    require(a.name in {'npm-ci','git-clone','untar-5000','untar-100000','cold-find-stat','create-fsync-2000'},'unknown workload')
    c=json.loads(a.assets.read_text())
    if a.phase=='prepare':prepare(a,c)
    else:print(json.dumps(run(a,c)))
if __name__=='__main__':main()
