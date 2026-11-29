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
        self.assertEqual({j['name'] for j in jobs}, {'random-read-qd32','sequential-read'})
        for j in jobs:
            self.assertIn('--readonly', j['argv'])
            self.assertNotIn('--rw=randwrite', j['argv'])
            self.assertNotIn('--rw=write', j['argv'])

    def test_baseline_label_and_direct_fsync(self):
        m=self.manifest('file-ext4-direct'); m['target']='/data/baseline.bin'
        jobs=self.m.plan(m)
        self.assertEqual(len(jobs),5)
        self.assertTrue(all(j['label']=='file on ext4, O_DIRECT, not raw' for j in jobs))
        sync=next(j for j in jobs if j['name']=='write-fsync-qd1')
        for flag in ['--direct=1','--fsync=1','--iodepth=1']:
            self.assertIn(flag,sync['argv'])

    def test_sync_percentiles_are_not_write_completion(self):
        raw={'jobs':[{'error':0,'write':{'iops':10,'bw_bytes':40960,'clat_ns':{'percentile':{'50.000000':1}}},
            'sync':{'lat_ns':{'percentile':{'50.000000':2000000,'99.000000':7000000}}}}]}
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
            pop.return_value.communicate.return_value=('ok','')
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
            self.assertFalse(json.loads(r.stdout)['counted'])
            self.assertEqual(len(list(pathlib.Path(d).iterdir())),1)

    def test_timeout_kills_and_reaps_its_group(self):
        with patch.object(self.m.subprocess,'Popen') as pop, patch.object(self.m.os,'killpg',create=True) as kill:
            pop.return_value.pid=123
            pop.return_value.communicate.side_effect=[subprocess.TimeoutExpired('fio',1),('','')]
            with self.assertRaises(TimeoutError):self.m.execute(['fio'],1)
            self.assertEqual(pop.return_value.communicate.call_count,2)
            if self.m.os.name=='posix':kill.assert_called_once()
            else:pop.return_value.kill.assert_called_once()

    def test_report_refuses_mixed_revisions_and_never_counts_partial_suite(self):
        spec=importlib.util.spec_from_file_location('t1report',SCRIPT.parent/'report.py')
        report=importlib.util.module_from_spec(spec);spec.loader.exec_module(report)
        r=dict(status='PASS',counted=True,label='raw NVMe, read-only',product_revision='a',runner_revision='b',fio=[],workloads=[])
        self.assertFalse(report.summarize([r])['counted'])
        with self.assertRaises(ValueError):report.summarize([r,dict(r,product_revision='c')])

if __name__=='__main__':unittest.main()
