#!/usr/bin/env python3
"""Small ext4 rehearsal only: no raw device, frontend, port, mount or service."""
import argparse
import hashlib
import json
import os
import pathlib
import shutil
import subprocess
import sys

p=argparse.ArgumentParser(description=__doc__)
p.add_argument('--root',type=pathlib.Path,required=True)
p.add_argument('--product',required=True);p.add_argument('--runner',required=True)
a=p.parse_args();a.root.mkdir(parents=False,exist_ok=False)
root=a.root.resolve();script=pathlib.Path(__file__).resolve().parent
fio=shutil.which('fio')
if not fio:raise SystemExit('fio missing; no installation attempted')
file=root/'baseline.bin'
with file.open('xb') as f:os.posix_fallocate(f.fileno(),0,16*1024*1024)
assets=root/'assets.json';assets.write_text('{}\n')
python=pathlib.Path(sys.executable).resolve();worker=script/'workload.py'
pins=[dict(path=str(x),sha256=hashlib.sha256(x.read_bytes()).hexdigest()) for x in (python,worker,assets,pathlib.Path(fio))]
common=[str(python),str(worker)]
args=['--name','create-fsync-2000','--root',str(root),'--assets',str(assets),'--repeat','{repeat}']
m=dict(schema='t1/v1',mode='rehearsal',kind='file-ext4-direct',target=str(file),size_bytes=16*1024*1024,
       offset_bytes=0,repetitions=1,runtime_seconds=1,ramp_seconds=0,fio=fio,
       product_revision=a.product,runner_revision=a.runner,pins=pins,
       workloads=[dict(name='create-fsync-2000',cwd=str(root),prepare_argv=common+['prepare']+args,
                       argv=common+['run']+args,timeout_seconds=60)])
manifest=root/'manifest.json';manifest.write_text(json.dumps(m,indent=2)+'\n')
raw=dict(m,kind='raw-readonly',target='/dev/nvme0n1',workloads=[])
rawmanifest=root/'raw-plan.json';rawmanifest.write_text(json.dumps(raw,indent=2)+'\n')
# Plan-only never opens the physical device or invokes fio.
with (root/'raw-plan-output.json').open('w') as out:
 subprocess.run([str(python),str(script/'overhead.py'),'--manifest',str(rawmanifest),'--plan-only'],stdout=out,check=True)
subprocess.run([str(python),str(script/'overhead.py'),'--manifest',str(manifest),'--output',str(root/'results'),'--allow-mutating'],check=True)
with (root/'summary.json').open('w') as out:
 subprocess.run([str(python),str(script/'report.py'),str(root/'results/result.json')],stdout=out,check=True)
print('REHEARSAL PASS; counted=false; raw NOT RUN (plan has no jobs); release frontends/workload kit NOT RUN')
