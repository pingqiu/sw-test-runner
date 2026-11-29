import importlib.util
import pathlib
import json
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

SCRIPT = pathlib.Path(__file__).parents[1] / 't1' / 'overhead.py'

class T1Tests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        spec = importlib.util.spec_from_file_location('t1', SCRIPT)
        cls.m = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(cls.m)

    def manifest(self, kind='raw-readonly'):
        return dict(schema='t1/v1', mode='rehearsal', product_revision='a'*40,
                    runner_revision='b'*40, kind=kind, target='/dev/nvme0n1',
                    size_bytes=16777216, offset_bytes=0, repetitions=1,
                    runtime_seconds=1, ramp_seconds=0, fio='/usr/bin/fio')

    def test_raw_never_writes(self):
        jobs = self.m.plan(self.manifest())
        self.assertEqual(jobs, [])
        for j in jobs:
            self.assertIn('--readonly', j['argv'])
            self.assertNotIn('--rw=randwrite', j['argv'])
            self.assertNotIn('--rw=write', j['argv'])

    def test_baseline_label_and_direct_fsync(self):
        m=self.manifest('file-ext4-direct'); m['target']='/data/baseline.bin'
        jobs=self.m.plan(m)
        self.assertEqual(len(jobs),6)
        self.assertIn('--runtime=3',next(j for j in jobs if j['name']=='mixed-70r30w')['argv'])
        self.assertTrue(all(j['label']=='file on ext4, O_DIRECT, not raw' for j in jobs))
        sync=next(j for j in jobs if j['name']=='write-fsync-qd1')
        for flag in ['--direct=1','--fsync=1','--iodepth=1']:
            self.assertIn(flag,sync['argv'])

    def test_sync_percentiles_are_not_write_completion(self):
        raw={'jobs':[{'error':0,'write':{'iops':10,'bw_bytes':40960,'clat_ns':{'percentile':{'50.000000':1,'99.000000':2,'99.900000':3}}},
            'sync':{'lat_ns':{'percentile':{'50.000000':2000000,'99.000000':7000000,'99.900000':9000000}}}}]}
        result=self.m.fio_metrics(raw,'write-fsync-qd1')
        self.assertEqual(result['fsync_p50_ms'],2)
        self.assertEqual(result['fsync_p99_ms'],7)
        raw['jobs'][0]['error']=5
        with self.assertRaises(ValueError):self.m.fio_metrics(raw,'write-fsync-qd1')

    def test_missing_sync_or_unknown_frontend_refuses(self):
        with self.assertRaises(ValueError):self.m.fio_metrics({'jobs':[{'error':0,'write':{'iops':10,'bw_bytes':40960}}]},'write-fsync-qd1')
        m=self.manifest('ublk')
        with self.assertRaises(ValueError):self.m.plan(m)

    def test_counted_cannot_use_short_rehearsal_inputs(self):
        m=self.manifest();m['mode']='counted'
        with self.assertRaises(ValueError):self.m.plan(m)

    def test_nonempty_output_refused_and_no_shell(self):
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaises(FileExistsError):self.m.run(self.manifest(),pathlib.Path(d),False)
        with patch.object(self.m.subprocess,'Popen') as pop:
            pop.return_value.wait.return_value=0
            pop.return_value.pid=123
            pop.return_value.returncode=0
            self.m.execute(['echo','a; touch /bad'],1)
            self.assertFalse(pop.call_args.kwargs.get('shell',False))

    def test_final_flush_failure_is_failure(self):
        with tempfile.TemporaryDirectory() as d:
            with patch.object(self.m,'syncfs',side_effect=OSError('flush failed')):
                with self.assertRaisesRegex(OSError,'flush failed'):
                    self.m.timed_workload('control',lambda:None,pathlib.Path(d))

    def test_real_cli_plan_does_not_open_nonexistent_raw_device(self):
        with tempfile.TemporaryDirectory() as d:
            p=pathlib.Path(d)/'manifest.json';m=self.manifest();m['target']='/dev/DOES-NOT-EXIST';p.write_text(json.dumps(m))
            r=subprocess.run([sys.executable,str(SCRIPT),'--manifest',str(p),'--plan-only'],capture_output=True,text=True)
            self.assertEqual(r.returncode,0,r.stderr)
            planned=json.loads(r.stdout)
            self.assertFalse(planned['counted']);self.assertEqual(planned['jobs'],[])
            self.assertIn('no writable raw device on M01',planned['raw_read'])
            self.assertEqual(len(list(pathlib.Path(d).iterdir())),1)

    def test_timeout_kills_and_reaps_its_group(self):
        with patch.object(self.m.subprocess,'Popen') as pop, patch.object(self.m.os,'killpg',create=True) as kill:
            pop.return_value.pid=123
            pop.return_value.returncode=-9
            pop.return_value.wait.side_effect=[subprocess.TimeoutExpired('fio',1),0]
            with self.assertRaises(TimeoutError):self.m.execute(['fio'],1)
            self.assertEqual(pop.return_value.wait.call_count,2)
            if self.m.os.name=='posix':kill.assert_called_once()
            else:pop.return_value.kill.assert_called_once()

    def test_report_refuses_mixed_revisions_and_never_counts_partial_suite(self):
        spec=importlib.util.spec_from_file_location('t1report',SCRIPT.parent/'report.py')
        report=importlib.util.module_from_spec(spec);spec.loader.exec_module(report)
        r=dict(status='PASS',counted=True,label='raw NVMe, read-only',product_revision='a',runner_revision='b',fio=[],workloads=[])
        with self.assertRaises(ValueError):report.summarize([r])
        with self.assertRaises(ValueError):report.summarize([r,dict(r,product_revision='c')])

class ReviewControls(unittest.TestCase):
    setUpClass=T1Tests.__dict__['setUpClass']
    manifest=T1Tests.manifest
    def test_every_job_has_all_completion_percentiles(self):
        raw={'jobs':[{'error':0,'read':{'iops':1,'bw_bytes':4096,'clat_ns':{'percentile':{'50.000000':1,'99.000000':2,'99.900000':3}}}}]}
        got=self.m.fio_metrics(raw,'random-read-qd32')
        self.assertEqual(got['read_clat_p99_9_ms'],3/1e6)

    def test_fill_is_full_range_and_mixed_has_ten_minute_logs(self):
        m=self.manifest('file-ext4-direct');m['mixed_runtime_seconds']=600
        fill=self.m.fill_plan(m)
        self.assertIn('--time_based=0',fill)
        self.assertIn('--refill_buffers=1',fill)
        mixed=next(j for j in self.m.plan(m) if j['name']=='mixed-70r30w')
        self.assertIn('--runtime=600',mixed['argv'])
        self.assertIn('--log_avg_msec=1000',mixed['argv'])

    def test_four_empty_participants_are_not_counted(self):
        spec=importlib.util.spec_from_file_location('t1report',SCRIPT.parent/'report.py')
        report=importlib.util.module_from_spec(spec);spec.loader.exec_module(report)
        rs=[dict(status='PASS',counted=True,label=label,product_revision='a',runner_revision='b',fio=[],workloads=[]) for label in self.m.LABELS.values()]
        with self.assertRaises(ValueError):report.summarize(rs)

    def test_failure_retains_full_streams(self):
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaises(ValueError):
                self.m.execute([sys.executable,'-c',"import sys; print('fio-json'); print('x'*3000,file=sys.stderr); sys.exit(7)"],5,evidence=pathlib.Path(d))
            self.assertIn('fio-json',next(pathlib.Path(d).glob('*/stdout')).read_text())
            self.assertGreater(len(next(pathlib.Path(d).glob('*/stderr')).read_text()),3000)
            receipt=json.loads(next(pathlib.Path(d).glob('*/command.json')).read_text())
            self.assertEqual(receipt['exit_code'],7)

class CustodyControls(unittest.TestCase):
    setUpClass=T1Tests.__dict__['setUpClass']
    manifest=T1Tests.manifest
    def test_timeout_keeps_partial_streams(self):
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaises(TimeoutError):
                self.m.execute([sys.executable,'-c',"import time; print('partial',flush=True); time.sleep(30)"],0.1,evidence=pathlib.Path(d))
            self.assertIn('partial',next(pathlib.Path(d).glob('*/stdout')).read_text())
            r=json.loads(next(pathlib.Path(d).glob('*/command.json')).read_text())
            self.assertEqual(r['state'],'TIMED_OUT_REAPED')

    def test_unreapable_worker_disclosed(self):
        with tempfile.TemporaryDirectory() as d,patch.object(self.m.subprocess,'Popen') as pop,patch.object(self.m.os,'killpg',create=True):
            pop.return_value.pid=123;pop.return_value.returncode=None
            pop.return_value.wait.side_effect=subprocess.TimeoutExpired('flush',1)
            with self.assertRaisesRegex(TimeoutError,'OUTCOME_UNKNOWN'):
                self.m.execute(['flush'],1,evidence=pathlib.Path(d))
            r=json.loads(next(pathlib.Path(d).glob('*/command.json')).read_text())
            self.assertEqual(r['unreaped_pid'],123)

    def test_final_flush_progress_precedes_bounded_worker(self):
        events=[]
        with patch.object(self.m,'syncfs',side_effect=lambda root:events.append('flush')):
            self.m.timed_workload('x',lambda:events.append('operation'),pathlib.Path('.'),lambda:events.append('receipt'))
        self.assertEqual(events,['operation','receipt','flush'])

    def test_driver_assets_and_identity_are_bound(self):
        import hashlib
        with tempfile.TemporaryDirectory() as d:
            root=pathlib.Path(d);assets=root/'assets.json';assets.write_text('{}')
            worker=SCRIPT.parent/'workload.py'
            pins=[dict(path=str(p),sha256=hashlib.sha256(p.read_bytes()).hexdigest()) for p in (pathlib.Path(sys.executable).resolve(),worker,assets)]
            args=['--name','create-fsync-2000','--root',str(root),'--assets',str(assets),'--repeat','{repeat}']
            w=dict(name='create-fsync-2000',cwd=str(root),prepare_argv=[str(pathlib.Path(sys.executable).resolve()),str(worker),'prepare']+args,argv=[str(pathlib.Path(sys.executable).resolve()),str(worker),'run']+args)
            m=dict(pins=pins)
            self.m.bind_workload(m,w,1)
            for path in (str(worker),str(assets)):
                with self.assertRaises(ValueError):self.m.bind_workload(dict(pins=[p for p in pins if p['path']!=path]),w,1)
            w['prepare_argv'][-1]='2'
            with self.assertRaises(ValueError):self.m.bind_workload(m,w,1)
            w['prepare_argv'][-1]='{repeat}'
            assets.write_text('{"changed":true}')
            with self.assertRaises(ValueError):self.m.bind_workload(m,w,1)
            assets.write_text('{}')
            changed=root/'worker.py';changed.write_text('print("fake")')
            w['argv'][1]=str(changed);m['pins'].append(dict(path=str(changed),sha256=hashlib.sha256(changed.read_bytes()).hexdigest()))
            with self.assertRaises(ValueError):self.m.bind_workload(m,w,1)

    def test_report_exact_matrix_and_repeats(self):
        import copy
        spec=importlib.util.spec_from_file_location('t1report',SCRIPT.parent/'report.py')
        report=importlib.util.module_from_spec(spec);spec.loader.exec_module(report)
        rs=[]
        for kind,label in self.m.LABELS.items():
            r=dict(status='PASS',counted=kind!='raw-readonly',kind=kind,label=label,product_revision='a',runner_revision='b',physical=dict(serial='one',model='disk',filesystem_uuid='fs'),execution_scope='host',filled_bytes=4096,cuts_observed=1,fio=[],workloads=[])
            names=['random-read-qd32','sequential-read']
            if kind!='raw-readonly':names=['write-fsync-qd1',*names,'random-write-qd32','sequential-write']
            for name in names:
                for repeat in (1,2,3):r['fio'].append(dict(name=name,repeat=repeat,label=label,**{k:1 for k in self.m.metric_names(name)}))
            if kind!='raw-readonly':
                r['fio'].append(dict(name='mixed-70r30w',repeat=1,label=label,**{k:1 for k in self.m.metric_names('mixed-70r30w')}))
                r['workload_inputs']={n:'hash' for n in self.m.WORKLOADS}
                r['workloads']=[dict(name=n,repeat=i,operation_seconds=1,final_flush_seconds=1,total_seconds=2,receipt=dict(name=n,verified=True,items=1)) for n in self.m.WORKLOADS for i in (1,2,3)]
            if kind in ('nvme-tcp','iscsi'):
                r['postfill_wait']={'status':'IDLE'}
                r['status_capability']=dict(typed_current_cut=True,product_revision='a',holder_version='a modified=false')
                r['cut_windows']=[dict(name=c['name'],repeat=c['repeat'],cut_overlap=c['name']=='mixed-70r30w') for c in r['fio']]
            if kind=='raw-readonly':r.update(status='NOT RUN',fio=[],workloads=[])
            rs.append(r)
        self.assertTrue(report.summarize(rs)['counted'])
        self.assertTrue(report.summarize(rs[1:])['counted'])
        summary=report.summarize(rs)
        self.assertEqual(summary['raw_rows'],[])
        self.assertIn('no writable raw device on M01',summary['raw_read'])
        self.assertFalse(any(row['label']==self.m.LABELS['raw-readonly'] for row in summary['rows']))
        for status,revision in [(s,r) for s in ('NOT RUN','FAILED') for r in ('other',None)]:
            failed_raw=copy.deepcopy(rs);failed_raw[0].update(status=status,product_revision=revision,runner_revision=None)
            diagnostic=report.summarize(failed_raw)
            self.assertTrue(diagnostic['counted'])
            self.assertEqual(diagnostic['raw_diagnostic_status'][0]['product_revision'],revision)
            self.assertEqual(diagnostic['raw_diagnostic_status'][0]['status'],status)
        for mutation in ('delete_job','delete_metric','duplicate_repeat','different_disk','different_fs','different_scope','different_revision'):
            broken=copy.deepcopy(rs)
            if mutation=='delete_job':broken[1]['fio'].pop()
            elif mutation=='delete_metric':broken[1]['fio'][0].pop('write_clat_p99_ms')
            elif mutation=='duplicate_repeat':broken[1]['fio'][1]['repeat']=1
            elif mutation=='different_disk':broken[1]['physical']['serial']='other'
            elif mutation=='different_fs':broken[1]['physical']['filesystem_uuid']='other'
            elif mutation=='different_scope':broken[1]['execution_scope']='private-guest'
            else:broken[1]['product_revision']='different'
            with self.subTest(mutation=mutation),self.assertRaises(ValueError):report.summarize(broken)

class ObservationControls(unittest.TestCase):
    setUpClass=T1Tests.__dict__['setUpClass']
    manifest=T1Tests.manifest

    def test_raw_execution_is_not_run_without_target_or_subprocess_access(self):
        with tempfile.TemporaryDirectory() as d,patch.object(self.m,'preflight') as preflight,patch.object(self.m,'execute') as execute,patch.object(self.m,'fill_plan') as fill:
            m=self.manifest();m['mode']='diagnostic';m['target']='/dev/DOES-NOT-EXIST'
            result=self.m.run(m,pathlib.Path(d)/'result',False)
            self.assertFalse(result['counted']);self.assertEqual(result['status'],'NOT RUN')
            self.assertIn('no writable raw device on M01',result['reason'])
            preflight.assert_not_called();execute.assert_not_called();fill.assert_not_called()

    def test_flush_uses_deadlined_separate_worker(self):
        with patch.object(self.m,'execute') as execute:
            self.m.syncfs(pathlib.Path('/root/own'))
            self.assertEqual(execute.call_args.args[1],30)
            self.assertTrue(execute.call_args.args[0][1].endswith('flush.py'))

    def test_cut_receipt_uses_product_completion_time(self):
        with tempfile.TemporaryDirectory() as d:
            sampler=self.m.CutSampler('http://127.0.0.1:9181/status/durable?volume=v','v',pathlib.Path(d)/'status.jsonl')
            sampler.records=[dict(observed_ns=90,stats=dict(CutsOK=0,LastCutNs=0)),dict(observed_ns=110,stats=dict(CutsOK=1,LastCutNs=100,LastCut=dict(TotalNs=10)))]
            with patch.object(sampler.thread,'join'),patch.object(sampler.thread,'is_alive',return_value=False),patch.object(sampler,'capture'):
                self.assertEqual(sampler.finish(90,120),1)
            cuts=json.loads((pathlib.Path(d)/'status-times.json').read_text())
            self.assertEqual(cuts[0]['completed_ns'],100)
            self.assertEqual(cuts[0]['measurements']['TotalNs'],10)
            sampler.records=[dict(error='status down')]
            with patch.object(sampler.thread,'join'),patch.object(sampler.thread,'is_alive',return_value=False),patch.object(sampler,'capture'),self.assertRaises(ValueError):sampler.finish(90,120)

    def test_cut_sampler_is_loopback_and_volume_bound(self):
        for url in ('http://198.51.100.1/status/durable?volume=v','http://127.0.0.1/status/durable?volume=other'):
            with self.assertRaises(ValueError):self.m.CutSampler(url,'v',pathlib.Path('unused'))

class AdditionalInputControls(unittest.TestCase):
    setUpClass=T1Tests.__dict__['setUpClass']
    def test_archive_pin_is_mandatory(self):
        import hashlib
        with tempfile.TemporaryDirectory() as d:
            root=pathlib.Path(d);assets=root/'assets.json';archive=root/'input.tar';archive.write_bytes(b'archive')
            assets.write_text(json.dumps(dict(tar5000=dict(path=str(archive),sha256=hashlib.sha256(archive.read_bytes()).hexdigest()))))
            worker=SCRIPT.parent/'workload.py'
            pins=[dict(path=str(p),sha256=hashlib.sha256(p.read_bytes()).hexdigest()) for p in (pathlib.Path(sys.executable).resolve(),worker,assets)]
            args=['--name','untar-5000','--root',str(root),'--assets',str(assets),'--repeat','{repeat}']
            w=dict(name='untar-5000',cwd=str(root),prepare_argv=[str(pathlib.Path(sys.executable).resolve()),str(worker),'prepare']+args,argv=[str(pathlib.Path(sys.executable).resolve()),str(worker),'run']+args)
            with self.assertRaisesRegex(ValueError,'asset must be pinned'):self.m.bind_workload(dict(pins=pins),w,1)
            pins.append(dict(path=str(archive),sha256=hashlib.sha256(archive.read_bytes()).hexdigest()))
            self.m.bind_workload(dict(pins=pins),w,1)
            archive.write_bytes(b'tampered')
            with self.assertRaisesRegex(ValueError,'pin mismatch'):self.m.check_pins(dict(pins=pins))

    def test_cut_sampler_reads_current_volumeid_schema(self):
        import io
        with tempfile.TemporaryDirectory() as d:
            sampler=self.m.CutSampler('http://127.0.0.1:9181/status/durable?volume=v','v',pathlib.Path(d)/'status.jsonl')
            def response(*args,**kwargs):
                sampler.stop.set()
                return io.StringIO(json.dumps(dict(Volumes=[dict(VolumeID='v',Chunk=dict(Stats=dict(CutsOK=1,LastCutNs=100)))])))
            with patch.object(self.m.urllib.request,'urlopen',side_effect=response):sampler.capture()
            self.assertNotIn('error',sampler.records[0])
            self.assertEqual(sampler.records[0]['stats']['CutsOK'],1)

class FlushReceiptControl(unittest.TestCase):
    setUpClass=T1Tests.__dict__['setUpClass']
    manifest=T1Tests.manifest
    def test_stalled_flush_keeps_public_run_result(self):
        import hashlib
        with tempfile.TemporaryDirectory() as d:
            root=pathlib.Path(d);out=root/'result';assets=root/'assets.json';assets.write_text('{}')
            worker=SCRIPT.parent/'workload.py'
            pins=[dict(path=str(p),sha256=hashlib.sha256(p.read_bytes()).hexdigest()) for p in (pathlib.Path(sys.executable).resolve(),worker,assets)]
            args=['--name','create-fsync-2000','--root',str(root),'--assets',str(assets),'--repeat','{repeat}']
            w=dict(name='create-fsync-2000',cwd=str(root),prepare_argv=[str(pathlib.Path(sys.executable).resolve()),str(worker),'prepare']+args,argv=[str(pathlib.Path(sys.executable).resolve()),str(worker),'run']+args)
            m=self.manifest('file-ext4-direct');m.update(pins=pins,workloads=[w],fio=sys.executable)
            execute=self.m.execute
            def command(argv,timeout,cwd=None):
                if '--version' in argv:return 'fixture fio version'
                if 'prepare' in argv:return ''
                if 'run' in argv:return json.dumps(dict(schema='t1-workload/v1',name=w['name'],verified=True,items=2000,operation_seconds=1e-12))
                return execute(argv,timeout,cwd)
            def stalled(root):
                # Assert the actual public run receipt exists before the real blocked worker.
                self.assertEqual(json.loads((out/'result.json').read_text())['stage'],'FINAL_FLUSH '+w['name'])
                execute([sys.executable,'-c','import time; time.sleep(30)'],0.1)
            filled={'jobs':[{'error':0,'write':{'io_bytes':m['size_bytes']}}]}
            fill=[sys.executable,'-c','print('+repr(json.dumps(filled))+')']
            with patch.object(self.m,'plan',return_value=[]),patch.object(self.m,'preflight'),patch.object(self.m,'fill_plan',return_value=fill),patch.object(self.m,'execute',side_effect=command),patch.object(self.m,'syncfs',side_effect=stalled):
                with self.assertRaises(TimeoutError):self.m.run(m,out,True)
            self.assertEqual(json.loads((out/'result.json').read_text())['status'],'FAILED')
            receipts=[json.loads(p.read_text()) for p in (out/'commands').glob('*/command.json')]
            self.assertTrue(any(r.get('state')=='TIMED_OUT_REAPED' for r in receipts))

class PostFillControls(unittest.TestCase):
    setUpClass=T1Tests.__dict__['setUpClass']
    def row(self,dirty=0,current=None):return dict(stats=dict(DirtyChunks=dirty,Reconciling=False,PendingUnresolved=False),current_cut=current)
    def test_idle_refuses_pending_reconciliation_or_open_cut(self):
        self.assertTrue(self.m.status_idle(self.row()))
        for field in ('Reconciling','PendingUnresolved'):
            row=self.row();row['stats'][field]=True
            self.assertFalse(self.m.status_idle(row))
        self.assertFalse(self.m.status_idle(self.row(dirty=1)))
        self.assertFalse(self.m.status_idle(self.row(current=dict(phase='commit'))))
        self.assertFalse(self.m.status_idle(dict(stats={})))

    def test_postfill_wait_records_idle_and_bounded_failure(self):
        m=dict(status_url='http://127.0.0.1:9181/status/durable?volume=v',volume='v',postfill_idle_timeout_seconds=0.01)
        with tempfile.TemporaryDirectory() as d,patch.object(self.m.CutSampler,'capture',side_effect=[self.row(dirty=1),self.row()]):
            got=self.m.wait_postfill_idle(m,pathlib.Path(d));self.assertEqual(got['status'],'IDLE')
        with tempfile.TemporaryDirectory() as d,patch.object(self.m.CutSampler,'capture',return_value=self.row(dirty=1)):
            with self.assertRaises(TimeoutError):self.m.wait_postfill_idle(m,pathlib.Path(d))
            self.assertEqual(json.loads((pathlib.Path(d)/'postfill-wait.json').read_text())['status'],'NO_IDLE_WITHIN_BOUND')

    def test_failed_short_cut_between_polls_still_marks_overlap(self):
        with tempfile.TemporaryDirectory() as d:
            sampler=self.m.CutSampler('http://127.0.0.1:9181/status/durable?volume=v','v',pathlib.Path(d)/'status.jsonl')
            sampler.records=[dict(stats=dict(CutsOK=0,CutsFailed=0,CutsRefused=None)),dict(stats=dict(CutsOK=0,CutsFailed=1,CutsRefused={}))]
            with patch.object(sampler.thread,'join'),patch.object(sampler.thread,'is_alive',return_value=False),patch.object(sampler,'capture'):
                self.assertEqual(sampler.finish(90,120),0)
            self.assertTrue(sampler.overlap)

class BuildCapabilityControls(unittest.TestCase):
    setUpClass=T1Tests.__dict__['setUpClass']
    def test_capability_requires_reported_clean_revision_and_typed_source(self):
        import io
        m=dict(product_revision='a'*40,product_source='/fixture/source',status_url='http://127.0.0.1:9181/status/durable?volume=v')
        source={'core/storage/chunk_seam.go':'CurrentCut *CurrentCutStatus',
                'core/frontend/durable/provider.go':'CurrentCut *storage.CurrentCutStatus\ncs.CurrentCut = cs.Stats.CurrentCut'}
        def execute(argv,*args):
            if argv[3]=='rev-parse':return 'a'*40+'\n'
            return source[argv[-1].split(':',1)[1]]
        for version,old_source,passes in [('a'*40+' modified=false',False,True),('b'*40+' modified=false',False,False),('a'*40+' modified=true',False,False),('unknown modified=unknown',False,False),('a'*40+' modified=false',True,False)]:
            with self.subTest(version=version,old_source=old_source),tempfile.TemporaryDirectory() as d:
                def response(*args,**kwargs):return io.StringIO(json.dumps(dict(Version=version)))
                def command(argv,*args):return '' if old_source and argv[3]=='show' else execute(argv,*args)
                with patch.object(self.m,'execute',side_effect=command),patch.object(self.m.urllib.request,'urlopen',side_effect=response):
                    if passes:self.m.prove_current_cut(m,pathlib.Path(d))
                    else:
                        with self.assertRaises(ValueError):self.m.prove_current_cut(m,pathlib.Path(d))

class AdjacentCounterControls(unittest.TestCase):
    setUpClass=T1Tests.__dict__['setUpClass']
    def test_midstream_failure_and_refusal_counter_resets_refuse_attribution(self):
        for counters in ([dict(CutsFailed=n) for n in (2,0,2)],
                         [dict(CutsRefused={'fenced':n}) for n in (2,0,2)],
                         [dict(CutsRefused=v) for v in ({'fenced':2},{'admission':2},{'fenced':2})]):
            with self.subTest(counters=counters),tempfile.TemporaryDirectory() as d:
                sampler=self.m.CutSampler('http://127.0.0.1:9181/status/durable?volume=v','v',pathlib.Path(d)/'status.jsonl')
                sampler.records=[dict(stats=dict(CutsOK=0,**v)) for v in counters]
                with patch.object(sampler.thread,'join'),patch.object(sampler.thread,'is_alive',return_value=False),patch.object(sampler,'capture'):
                    with self.assertRaises(ValueError):sampler.finish(90,120)

if __name__=='__main__':unittest.main()
