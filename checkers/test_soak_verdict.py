"""Red/green controls of the soak verdict (soak_verdict.py): one seeded
history per class and condition, each judged by the module alone.

python3 -I -m unittest test_soak_verdict   (from checkers/)
"""
import hashlib
import json
import os
import shutil
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import soak_verdict as sv  # noqa: E402

S = 10 ** 9
H = 3600
CHECKERS = 'C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG'  # the soak's deciding set (soak-24h.yaml checkers)
KINDS = ('holder:holder', 'volume')  # the sampler streams the seeded run declares: one per holder, and the volume series

# A small expectation table (the shape of packs/v3block/product/expectations.json):
# test.any admits every answer, so the controls of the other conditions
# keep their own subject.
TABLE = {'rows': [
    {'id': 'test.any', 'action': ['write', 'delete', 'snapshot'], 'expect': 'ok|not_ok', 'codes': [], 'env': [], 'facts': []},
    {'id': 'write.attached', 'action': ['write'], 'expect': 'ok', 'codes': [], 'env': ['remote_full'], 'facts': []},
    {'id': 'snapdel.free', 'action': ['snapshot_delete'], 'expect': 'ok', 'codes': [], 'env': ['layout_busy', 'queue_full'], 'facts': []},
    {'id': 'snapshot.under_cap', 'action': ['snapshot'], 'expect': 'ok', 'codes': [], 'env': ['layout_busy', 'cut_stalled'],
     'facts': []},
    {'id': 'create.fresh', 'action': ['create'], 'expect': 'ok', 'codes': [], 'env': ['remote_unavailable'], 'facts': []},
    {'id': 'neg.delete_attached', 'action': ['delete'], 'expect': 'refused', 'codes': ['not_admitted'], 'env': [], 'facts': []},
    {'id': 'neg.eleventh_snapshot', 'action': ['snapshot'], 'expect': 'refused', 'codes': ['snapshot_limit'], 'env': [],
     'facts': ['retention']},
    {'id': 'fault.outage_write', 'action': ['write'], 'expect': 'ok|unknown', 'codes': [], 'env': [], 'facts': ['lease']},
    {'id': 'neg.fifth_restore', 'action': ['restore'], 'expect': 'refused', 'codes': [], 'env': [], 'facts': [],
     'proposed': False, 'why': 'not proposed'},
]}


DAEMON_LEAF = '/sys/fs/cgroup/run/daemons-0123456789abcdef'


class Run:
    """A seeded soak: a history on the history's clock (seconds from the
    window's start), the checkers' JSON and the owned steps' exit files.
    The clean run covers the window: the sampler every 60 s (one holder and
    one volume sample a sweep), one generated write a minute, the generator,
    session and sampler ending at the window's end with their planned
    stops, the capacity preflight not refused, every check PASS, every
    owned step exit 0."""

    def __init__(self, window=2 * H, interval=60, end_at=None):
        self.window = window
        self.recs = []
        self.raw = {}  # index in the written file -> a raw line written before it
        self.seq = 0
        self.checks = {c: {'verdict': 'PASS', 'findings': [], 'judged': 5, 'kinds': []} for c in CHECKERS.split(',')}
        self.rcs = {'start-preflight': '0', 'teardown-umount': '0', 'teardown-own': '0'}
        self.base = 100 * S
        self.table = TABLE  # None: no --expectations; a str: the file's raw text
        end_at = window if end_at is None else end_at
        self.obs('capacity_preflight', -50, {'resources': [{'resource': 'names', 'ok': True}], 'refused': False}, client='runner')
        # The run's cgroup start check: it names the run's daemon leaf (a
        # runner with the daemon leaf), whose end the teardown records.
        self.obs('cgroup_start', -50, {'outcome': 'ok', 'subtree': '/sys/fs/cgroup/run', 'daemon_leaf': DAEMON_LEAF}, client='')
        self.obs('resource_sampling_start', 0, {'interval_seconds': interval})
        self.obs('gen_header', 0.01, {'generator': 'm2-gen/test'}, client='gen')
        t = 0
        while t <= end_at:
            self.sweep(t)
            self.op('write', 'v01', {'lba': 1, 'sha256': 'a' * 64}, 'ok', {}, t + 1)
            t += interval
        if end_at >= window:
            # Each typed operation's leaf ended at its rc, nothing killed
            # (v3block's op_leaf_end), and the run's account of them.
            for i, at in enumerate((end_at + 1.2, end_at + 1.3)):
                self.op_leaf_end(at, leaf='/sys/fs/cgroup/run/o%d-%s' % (i + 1, 'c' * 16))
            # the real clean record: no live leaf is null on the wire (v3CgroupEnd's nil list)
            self.obs('cgroup_end', end_at + 1.5, {'receipts': 2, 'states': {'ended': 2}, 'live_leaves': None, 'outcome': 'ok',
                                                  'subtree': '/sys/fs/cgroup/run',
                                                  'op_leaves': 2, 'op_leaf_ends': 2, 'op_leaves_left': []}, client='')
            self.daemons_end(end_at + 1.6)
            self.obs('gen_coverage', end_at + 2, {'ended': 'planned duration'}, client='gen')
            self.obs('session_end', end_at + 3, {'outcome': 'ok', 'stopped_by': 'planned duration'})
            self.obs('resource_sampling_end', end_at + 4, {'stopped_by': 'until', 'samples': 10})
            self.add({'kind': 'end', 'result': {'open_invocations': 0}}, end_at + 5)

    def add(self, r, at):
        self.seq += 1
        r = dict(r, seq=self.seq, mono_ns=self.base + int(at * S))
        self.recs.append(r)
        return r

    def op_leaf_end(self, at, **res):
        """One operation leaf's clean end at its rc (v3block's op_leaf_end)."""
        return self.obs('op_leaf_end', at, dict({'leaf': '/sys/fs/cgroup/run/o9-' + 'c' * 16, 'launch': '/w/.runner-io/1-9',
                                                 'at': 'rc', 'killed': 0,
                                                 'state': 'settled', 'end_ns': 2000000, 'outcome': 'ok'}, **res), client='')

    def daemons_end(self, at, **res):
        """The daemon leaf's clean end (v3_cgroup_daemons_end): empty, settled."""
        return self.obs('cgroup_daemons_end', at, dict({'outcome': 'ok', 'leaf': DAEMON_LEAF, 'left': None, 'state': 'settled'}, **res),
                        client='')

    def obs(self, verb, at, result, client='c1', **kw):
        return self.add(dict({'kind': 'observe', 'client': client, 'verb': verb, 'result': result}, **kw), at)

    def sweep(self, t, kinds=('holder', 'volume')):
        for k in kinds:
            res = {'kind': k, 'state': 'active', 'tick': int(t // 60) + 1}
            if k == 'holder':
                res.update(holder='blockvolume-h1', server='h1')
            self.obs('resource_sample', t, res, volume='v01')

    def op(self, verb, volume, args, outcome, result, at, opname='HolderInterface.Write', row='test.any', dt=0.1,
           generated=True):
        if generated:  # the generator's proposal record (randomrun: gen_step before each operation)
            self.obs('gen_step', at - 0.001, {'opno': self.seq, 'action': 'v3_op_' + verb, 'params': {}}, client='gen',
                     volume=volume)
        args = dict(args)
        if row is not None:
            args['expect_row'] = row
        inv = self.add({'kind': 'invoke', 'client': 'c1', 'op': opname, 'verb': verb, 'volume': volume, 'args': args}, at)
        self.add({'kind': 'complete', 'of': inv['seq'], 'client': 'c1', 'op': opname, 'verb': verb, 'volume': volume,
                  'outcome': outcome, 'result': result}, at + dt)
        return inv['seq']

    def runner_op(self, opname, verb, args, at, done_at, outcome='ok'):
        inv = self.add({'kind': 'invoke', 'client': 'c1', 'op': opname, 'verb': verb, 'args': args}, at)
        if done_at is not None:
            self.add({'kind': 'complete', 'of': inv['seq'], 'client': 'c1', 'op': opname, 'verb': verb, 'outcome': outcome,
                      'result': {}}, done_at)
        return inv['seq']

    def master_fault(self, kill_at, restart_at, restarted_at, kill='ok', restart='ok'):
        """A runner kill of the master and its restart: the master-fault
        window runs from the kill's invoke to the restart's completion.
        Returns the restart's seq; the kill's is in self.kill_seq."""
        self.kill_seq = self.runner_op('Env.Kill', 'kill', {'pid': 1, 'process': 'blockmaster', 'signal': 'KILL'}, kill_at,
                                       kill_at + 0.01, outcome=kill)
        return self.runner_op('Env.Restart', 'restart', {'process': 'blockmaster'}, restart_at, restarted_at, outcome=restart)

    def answering(self, restart_seq, at, recorded_at=None, **res):
        """The master's answering probe record for the restart restart_seq:
        the master answered an RPC at answering_mono_ns (at)."""
        res = dict({'process': 'blockmaster', 'restart_seq': restart_seq, 'kill_seq': self.kill_seq,
                    'answering_mono_ns': self.base + int(at * S), 'witness': 'v3ctl resolve'}, **res)
        return self.obs('master_answering', at if recorded_at is None else recorded_at, res, client='runner')

    def outage(self, restart_seq, at, status='observed', **res):
        """The realized_outage record for the kill and restart_seq."""
        res = dict({'process': 'blockmaster', 'kill_seq': self.kill_seq, 'restart_seq': restart_seq, 'status': status}, **res)
        if status != 'observed':
            res.setdefault('reason', 'master_answering_unconfirmed')
        return self.obs('realized_outage', at, res, client='runner')

    def drop(self, lo, hi, pred=lambda r: True):
        """Remove the records in [lo, hi) seconds that pred selects."""
        self.recs = [r for r in self.recs if not (self.base + lo * S <= r['mono_ns'] < self.base + hi * S and pred(r))]

    def judge(self, untyped_share=0.05, gap=300, checkers=None, kinds=KINDS, session_volume='sv', **kw):
        d = tempfile.mkdtemp(prefix='soakv-')
        try:
            hist = os.path.join(d, 'history.jsonl')
            recs = sorted(self.recs, key=lambda r: (r['mono_ns'], r['seq']))
            with open(hist, 'w', encoding='utf-8') as fh:
                for i, r in enumerate(recs):
                    if i in self.raw:
                        fh.write(self.raw[i] + '\n')
                    fh.write(json.dumps(r) + '\n')
            checks = os.path.join(d, 'checks.json')
            with open(checks, 'w', encoding='utf-8') as fh:
                json.dump(self.checks, fh)
            files = {}
            for name, rc in self.rcs.items():
                p = os.path.join(d, name + '.rc')
                files[name] = p
                if rc is not None:
                    with open(p, 'w', encoding='utf-8') as fh:
                        fh.write(rc + '\n')
            start = [files[n] for n in files if n.startswith('start-')]
            teardown = [files[n] for n in files if n.startswith('teardown-')]
            if self.table is not None:
                tp = os.path.join(d, 'expectations.json')
                with open(tp, 'w', encoding='utf-8') as fh:
                    fh.write(self.table if isinstance(self.table, str) else json.dumps(self.table))
            else:
                tp = None
            return sv.judge(hist, checks, (CHECKERS if checkers is None else checkers).split(','), window_s=self.window, gap_limit_s=gap,
                            untyped_share=untyped_share, start_rcs=start, teardown_rcs=teardown, expectations=tp,
                            **dict(kw, sampler_streams=kinds, session_volume=session_volume))
        finally:
            shutil.rmtree(d)


def _run_cli(self, untyped_share=0.05, gap=300, kinds=KINDS, session_volume='sv', extra=()):
    """The judge through main(): its soak-verdict.json and exit status."""
    import contextlib
    import io
    d = tempfile.mkdtemp(prefix='soakv-cli-')
    try:
        hist = os.path.join(d, 'history.jsonl')
        with open(hist, 'w', encoding='utf-8') as fh:
            for r in sorted(self.recs, key=lambda r: (r['mono_ns'], r['seq'])):
                fh.write(json.dumps(r) + '\n')
        checks = os.path.join(d, 'checks.json')
        with open(checks, 'w', encoding='utf-8') as fh:
            json.dump(self.checks, fh)
        argv = [hist, '--checks', checks, '--checkers', CHECKERS, '--window', str(self.window), '--gap-limit', str(gap),
                '--untyped-share', str(untyped_share), '--sampler-streams', ' '.join(kinds) if not isinstance(kinds, str) else kinds,
                '--session-volume', session_volume, '--json', os.path.join(d, 'soak-verdict.json')] + list(extra)
        for name, rc in self.rcs.items():
            p = os.path.join(d, name + '.rc')
            if rc is not None:
                with open(p, 'w', encoding='utf-8') as fh:
                    fh.write(rc + '\n')
            argv += ['--start-rc' if name.startswith('start-') else '--teardown-rc', p]
        if self.table is not None:
            tp = os.path.join(d, 'expectations.json')
            with open(tp, 'w', encoding='utf-8') as fh:
                fh.write(self.table if isinstance(self.table, str) else json.dumps(self.table))
            argv += ['--expectations', tp]
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()):
            rc = sv.main(argv)
        with open(os.path.join(d, 'soak-verdict.json'), encoding='utf-8') as fh:
            out = json.load(fh)
        out['rc'] = rc
        return out
    finally:
        shutil.rmtree(d)


Run.cli = _run_cli


def text(v):
    return ' | '.join(v['reasons'])


class Clean(unittest.TestCase):
    def test_green_a_clean_run_passes(self):
        v = Run().judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        for c in ('V1', 'V2', 'V3', 'V4', 'V5'):
            self.assertEqual(v['conditions'][c]['status'], 'met', (c, v['conditions'][c]))

    def test_green_a_4_min_gap_is_inside_the_limit(self):
        r = Run()
        r.drop(1000, 1240)
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))


class V1Window(unittest.TestCase):
    def test_red_a_6_min_gap_is_unknown(self):
        r = Run()
        r.drop(1000, 1360)
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertEqual(v['conditions']['V1']['status'], 'not met')
        self.assertIn('gap', text(v))

    def test_red_a_history_ending_at_20h_of_a_24h_window_is_unknown(self):
        r = Run(window=24 * H, end_at=20 * H)
        r.obs('cgroup_end', 20 * H + 1.5, {'receipts': 2, 'states': {'ended': 2}, 'live_leaves': [], 'outcome': 'ok',
                                           'subtree': '/sys/fs/cgroup/run'}, client='')
        r.daemons_end(20 * H + 1.6)
        r.obs('gen_coverage', 20 * H + 2, {'ended': 'planned duration'}, client='gen')
        r.obs('session_end', 20 * H + 3, {'outcome': 'ok', 'stopped_by': 'planned duration'})
        r.obs('resource_sampling_end', 20 * H + 4, {'stopped_by': 'until'})
        r.add({'kind': 'end', 'result': {}}, 20 * H + 5)
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertEqual(v['conditions']['V1']['status'], 'not met')
        self.assertIn('window', text(v))

    def test_red_a_sampler_series_gap_is_unknown_while_other_records_go_on(self):
        r = Run()
        r.drop(1000, 1400, lambda x: x.get('verb') == 'resource_sample' and x['result']['kind'] == 'holder')
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('holder', text(v))

    def test_red_an_unread_sample_is_no_observation(self):
        r = Run()
        for x in r.recs:
            if x.get('verb') == 'resource_sample' and x['result']['kind'] == 'volume' and 1000 * S <= x['mono_ns'] - r.base < 1400 * S:
                x['result']['state'] = 'unread'
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('volume', text(v))

    def test_red_a_declared_sampler_kind_that_never_wrote_is_a_gap(self):
        v = Run().judge(kinds=('holder', 'volume', 'store'))
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertEqual(v['conditions']['V1']['status'], 'not met')
        self.assertIn('store', text(v))

    def test_red_operations_alone_do_not_cover_a_gap_in_observations(self):
        r = Run()
        r.drop(1000, 1400, lambda x: x.get('kind') == 'observe')  # the generated writes go on
        v = r.judge(kinds=())
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertEqual(v['conditions']['V1']['status'], 'not met')
        self.assertIn('in the history', text(v))  # the history's own gap, not only the sampler series'

    def test_red_the_loads_shed_and_resolve_records_do_not_cover_a_gap_in_observations(self):
        # Inside a 400 s gap in the system's observations, the load's own
        # bookkeeping (load_shed every 10 s, a load_resolve) goes on, as do
        # the resolving read's invoke and complete. None of it is an
        # observation of the system: the gap stays (operations never cover
        # one; the load's records are its own account, not a read of the system).
        def run(verb):
            r = Run()
            r.drop(1000, 1400, lambda x: x.get('kind') == 'observe')
            for k in range(40):
                r.obs(verb, 1000 + 10 * k, {'reason': 'fault_window', 'fault_key': 'store_pause:weed-volume', 'window': 1},
                      client='runner', volume='ld')
            seq = r.op('read', 'ld', {'lba': 1}, 'ok', {'sha256': 'a' * 64}, 1200, opname='Guest.Read', row=None, generated=False)
            r.obs('load_resolve' if verb == 'load_shed' else verb, 1201, {'of': seq - 2, 'by': seq, 'placed': 'new', 'resolved': True},
                  client='runner', volume='ld')
            return r.judge(kinds=(), load_volume='ld')
        for verb in ('load_shed', 'load_resolve'):
            v = run(verb)
            self.assertEqual(v['conditions']['V1']['status'], 'not met', (verb, text(v)))
            self.assertIn('in the history', text(v))
        # The control: the same records as observations of the system
        # (observe records of ld) cover the history's own gap (the sampler
        # series' gaps stay: their samples were dropped).
        v = run('observe')
        self.assertNotIn('in the history', text(v))
        # The resolving read is judged as an operation of the load volume.
        v2 = run('load_shed')['conditions']['V2']
        self.assertEqual(v2['load_volume_outcomes'].get('read'), {'ok': 1}, v2['load_volume_outcomes'])

    def test_red_a_declared_slot_stream_missing_is_a_gap_while_another_slot_writes(self):
        r = Run()
        for x in r.recs:
            if x.get('verb') == 'resource_sample':
                x['result']['slot'] = 0
        v = r.judge(kinds=('holder', 'volume@2'))
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('volume slot 1', text(v))

    def test_red_no_declared_streams_is_not_met(self):
        v = Run().judge(kinds=None)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('--sampler-streams', text(v))

    def test_red_a_slot_stream_with_a_gap_is_not_met(self):
        r = Run()
        for x in r.recs:
            if x.get('verb') == 'resource_sample':
                x['result']['slot'] = 0
        t = 0
        while t <= r.window:
            if not 1000 <= t <= 1500:
                r.obs('resource_sample', t, {'kind': 'volume', 'state': 'absent', 'tick': 1, 'slot': 1}, volume='v02')
            t += 60
        v = r.judge(kinds=('holder', 'volume@2'))
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('sampler stream volume slot 1: observation gap', text(v))

    def holder2(self, r, lo, hi, state='active', step=60):
        t = lo
        while t <= hi:
            r.obs('resource_sample', t, {'kind': 'holder', 'state': state, 'tick': 1, 'holder': 'blockvolume-h2', 'server': 'h2'},
                  volume='v02')
            t += step

    def test_red_one_sampled_holder_does_not_hide_an_unread_one(self):
        r = Run()
        self.holder2(r, 0, r.window, state='unread')
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertEqual(v['conditions']['V1']['status'], 'not met')
        self.assertIn('holder blockvolume-h2', text(v))

    def test_red_a_holder_unread_from_some_point_to_its_last_sample_is_a_gap(self):
        r = Run()
        self.holder2(r, 0, 3000)
        self.holder2(r, 3060, r.window, state='unread')
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('holder blockvolume-h2', text(v))

    def test_green_a_holder_is_owed_only_while_the_sampler_names_it(self):
        r = Run()
        self.holder2(r, 1800, 4200)  # it joins late and leaves early (a spare's holder, a deleted name's)
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_green_every_declared_slot_stream_writing_passes(self):
        r = Run()
        t = 0
        while t <= r.window:
            r.obs('resource_sample', t, {'kind': 'volume', 'state': 'active', 'tick': 1, 'slot': 1}, volume='v02')
            t += 60
        for x in r.recs:
            if x.get('verb') == 'resource_sample' and 'slot' not in x['result']:
                x['result']['slot'] = 0
        v = r.judge(kinds=('holder', 'volume@2'))
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_a_history_that_does_not_parse_is_unknown(self):
        r = Run()
        r.raw[5] = '{"seq": broken'
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_red_a_session_stopped_early_is_unknown(self):
        r = Run()
        for x in r.recs:
            if x.get('verb') == 'session_end':
                x['mono_ns'] = r.base + 600 * S
                x['result']['stopped_by'] = 'a step not ok'
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('session', text(v))


class V3Budget(unittest.TestCase):
    def test_red_a_store_capacity_stop_is_invalid(self):
        r = Run()
        r.obs('gen_stop', 1800, {'after_op': 30, 'why': 'store capacity'}, client='gen')
        for x in r.recs:
            if x.get('verb') == 'gen_coverage':
                x['result']['ended'] = 'store capacity'
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V3']['status'], 'not met')
        self.assertIn('store capacity', text(v))

    def test_red_a_refused_capacity_preflight_is_invalid(self):
        r = Run()
        r.recs[0]['result']['refused'] = True
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V3']['status'], 'not met')

    def test_red_no_capacity_preflight_record_is_invalid(self):
        r = Run()
        r.recs = r.recs[1:]
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V3']['status'], 'not shown')

    def test_red_a_preflight_whose_refused_is_not_false_is_not_shown(self):
        for bad in (None, 'false', 0):
            r = Run()
            if bad is None:
                del r.recs[0]['result']['refused']
            else:
                r.recs[0]['result']['refused'] = bad
            v = r.judge()
            self.assertEqual(v['verdict'], 'INVALID', (bad, text(v)))
            self.assertEqual(v['conditions']['V3']['status'], 'not shown', bad)

    def test_red_a_preflight_resource_not_ok_true_is_not_shown(self):
        for res in ([], None, [{'resource': 'names'}], [{'resource': 'names', 'ok': 'yes'}], ['names'],
                    [{'resource': 'names', 'ok': True}, {'resource': 'fds', 'ok': False}]):
            r = Run()
            r.recs[0]['result']['resources'] = res
            v = r.judge()
            self.assertEqual(v['verdict'], 'INVALID', (res, text(v)))
            self.assertIn(v['conditions']['V3']['status'], ('not shown', 'not met'), res)

    def test_red_name_exhaustion_is_invalid(self):
        r = Run()
        for x in r.recs:
            if x.get('verb') == 'gen_coverage':
                x['result']['ended'] = 'pool exhausted'
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))


class V4Teardown(unittest.TestCase):
    def test_red_a_teardown_failure_is_invalid(self):
        r = Run()
        r.rcs['teardown-umount'] = '1'
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V4']['status'], 'not met')

    def test_red_a_stale_leftover_at_start_is_invalid(self):
        r = Run()
        r.rcs['start-preflight'] = '2'
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V4']['status'], 'not met')

    def test_red_a_cgroup_end_not_ok_is_invalid_with_every_rc_0(self):
        for res in ({'outcome': 'unknown', 'live_leaves': ['/x/leaf'], 'reason': 'leaf still live'},
                    {'outcome': 'ok', 'live_leaves': ['/x/leaf']},
                    {'outcome': 'ok', 'live_leaves': [], 'subtree_unknown': 'no D/supervisor'}):
            r = Run()
            for x in r.recs:
                if x.get('verb') == 'cgroup_end':
                    x['result'] = dict(res)
            v = r.judge()
            self.assertEqual(v['verdict'], 'INVALID', (res, text(v)))
            self.assertEqual(v['conditions']['V4']['status'], 'not met', res)
            self.assertIn('cgroup_end', text(v))

    # The daemon leaf (the processes the ownership script starts to outlive
    # their step): a run whose cgroup start named one must show its end
    # (cgroup_daemons_end) ok, empty and of that leaf; else V4 is not shown
    # (no record) or not met, whatever cgroup_end and the exit statuses say.
    def test_red_a_named_daemon_leaf_with_no_end_record_is_invalid(self):
        r = Run()
        r.recs = [x for x in r.recs if x.get('verb') != 'cgroup_daemons_end']
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V4']['status'], 'not shown')
        self.assertIn('cgroup_daemons_end', text(v))

    def test_red_a_daemon_leaf_end_not_ok_left_or_of_another_leaf_is_invalid(self):
        for res in ({'outcome': 'unknown', 'reason': 'the daemon leaf still holds 1 process(es)', 'left': ['4242 sleep 300']},
                    {'outcome': 'ok', 'left': ['4242 sleep 300']},
                    {'outcome': 'ok', 'leaf': '/sys/fs/cgroup/run/daemons-ffffffffffffffff'},
                    {'outcome': 'unknown', 'leaf': '', 'reason': 'no daemon leaf'},
                    {'outcome': 'unknown', 'reason': 'its cgroup.kill write failed'},
                    {'outcome': 'ok', 'leaf': ''}):
            r = Run()
            for x in r.recs:
                if x.get('verb') == 'cgroup_daemons_end':
                    x['result'] = dict(x['result'], **res)
            v = r.judge()
            self.assertEqual(v['verdict'], 'INVALID', (res, text(v)))
            self.assertEqual(v['conditions']['V4']['status'], 'not met', res)
            self.assertIn('cgroup_daemons_end', text(v))

    def test_red_a_daemon_leaf_end_with_no_start_record_is_still_judged(self):
        r = Run()
        r.recs = [x for x in r.recs if x.get('verb') != 'cgroup_start']
        for x in r.recs:
            if x.get('verb') == 'cgroup_daemons_end':
                x['result'] = dict(x['result'], outcome='unknown')
        v = r.judge()
        self.assertEqual(v['conditions']['V4']['status'], 'not met', text(v))

    def test_green_a_legacy_history_with_no_daemon_leaf_says_so(self):
        # A runner before the daemon leaf: its cgroup start names none and
        # no end is recorded. V4 judges what it has and says, in its own
        # field, that the daemon leaf is not part of this history.
        r = Run()
        r.recs = [x for x in r.recs if x.get('verb') != 'cgroup_daemons_end']
        for x in r.recs:
            if x.get('verb') == 'cgroup_start':
                x['result'] = {k: w for k, w in x['result'].items() if k != 'daemon_leaf'}
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertIn('legacy', v['conditions']['V4'].get('daemon_leaf', ''))

    def test_red_the_cli_writes_a_non_pass_verdict_without_the_daemon_leaf_end(self):
        # Through the judge's own output: main() writes soak-verdict.json and
        # answers 0 only on PASS.
        for drop, want, rc in ((False, 'PASS', 0), (True, 'INVALID', 1)):
            r = Run()
            if drop:
                r.recs = [x for x in r.recs if x.get('verb') != 'cgroup_daemons_end']
            out = r.cli()
            self.assertEqual((out['verdict'], out['rc']), (want, rc), (drop, out.get('reasons')))

    # The live soak passes --require-daemon-leaf: its runner makes a
    # daemon leaf, so a history with no proof of it at all (no start naming
    # one, no end) is not shown, never legacy. Legacy is only for a re-judge
    # of a history from before the daemon leaf (no flag).
    def test_red_required_daemon_leaf_with_both_records_missing_is_invalid(self):
        for start in ('dropped', 'unnamed'):
            r = Run()
            r.recs = [x for x in r.recs if x.get('verb') != 'cgroup_daemons_end']
            if start == 'dropped':
                r.recs = [x for x in r.recs if x.get('verb') != 'cgroup_start']
            else:
                for x in r.recs:
                    if x.get('verb') == 'cgroup_start':
                        x['result'] = {k: w for k, w in x['result'].items() if k != 'daemon_leaf'}
            v = r.judge(require_daemon_leaf=True)
            self.assertEqual(v['verdict'], 'INVALID', (start, text(v)))
            self.assertEqual(v['conditions']['V4']['status'], 'not shown', start)
            self.assertIn('cgroup_start names a daemon leaf', text(v), start)
            out = r.cli(extra=['--require-daemon-leaf'])
            self.assertEqual((out['verdict'], out['rc']), ('INVALID', 1), (start, out.get('reasons')))
        # The clean run with the flag still passes, through the CLI too.
        r = Run()
        self.assertEqual(r.judge(require_daemon_leaf=True)['verdict'], 'PASS')
        out = r.cli(extra=['--require-daemon-leaf'])
        self.assertEqual((out['verdict'], out['rc']), ('PASS', 0), out.get('reasons'))

    # One daemon leaf per run, its end after its start and settled: two
    # starts naming different leaves are ambiguous; an end recorded before
    # the start, or not settled, credits nothing.
    def test_red_ambiguous_early_or_unsettled_daemon_proof_is_invalid(self):
        cases = []
        r = Run()
        r.obs('cgroup_start', -49, {'outcome': 'ok', 'subtree': '/sys/fs/cgroup/run', 'daemon_leaf': DAEMON_LEAF[:-1] + 'e'}, client='')
        cases.append(('two named leaves', r))
        r = Run()
        r.recs = [x for x in r.recs if x.get('verb') != 'cgroup_daemons_end']
        r.daemons_end(-52)
        cases.append(('end before start', r))
        r = Run()
        for x in r.recs:
            if x.get('verb') == 'cgroup_daemons_end':
                x['result'] = dict(x['result'], state='residue')
        cases.append(('not settled', r))
        want = {'two named leaves': 'ambiguous', 'end before start': 'not recorded after the cgroup start', 'not settled': 'not settled'}
        for name, r in cases:
            v = r.judge(require_daemon_leaf=True)
            self.assertEqual(v['verdict'], 'INVALID', (name, text(v)))
            self.assertEqual(v['conditions']['V4']['status'], 'not met', name)
            self.assertIn(want[name], text(v), name)
            out = r.cli(extra=['--require-daemon-leaf'])
            self.assertEqual((out['verdict'], out['rc']), ('INVALID', 1), (name, out.get('reasons')))

    # The live soak's runner places every typed operation's command in an
    # operation leaf of its own and records each leaf's end (op_leaf_end)
    # and, at the cgroup end, the run's account (op_leaves, op_leaf_ends,
    # op_leaves_left). With --require-daemon-leaf the proof is required: a
    # cgroup_end without the account, or fewer op_leaf_end records than the
    # ends it counts, is not shown.
    def test_red_required_op_leaf_proof_missing_is_invalid(self):
        cases = []
        r = Run()
        for x in r.recs:
            if x.get('verb') == 'cgroup_end':
                x['result'] = {k: w for k, w in x['result'].items() if k not in ('op_leaves', 'op_leaf_ends', 'op_leaves_left')}
        cases.append(('no account', r, 'op_leaves_left'))
        r = Run()
        drop = next(x for x in r.recs if x.get('verb') == 'op_leaf_end')
        r.recs = [x for x in r.recs if x is not drop]
        cases.append(('an end unrecorded', r, '1 op_leaf_end record'))
        # The flag alone requires the proof: a history with neither the
        # account nor any op_leaf_end (a runner before operation leaves).
        r = Run()
        r.recs = [x for x in r.recs if x.get('verb') != 'op_leaf_end']
        for x in r.recs:
            if x.get('verb') == 'cgroup_end':
                x['result'] = {k: w for k, w in x['result'].items() if k not in ('op_leaves', 'op_leaf_ends', 'op_leaves_left')}
        cases.append(('neither account nor ends, flag only', r, 'op_leaves_left'))
        # The runner always writes a list: null is not an account.
        r = Run()
        for x in r.recs:
            if x.get('verb') == 'cgroup_end':
                x['result'] = dict(x['result'], op_leaves_left=None)
        cases.append(('op_leaves_left null', r, 'op_leaves_left'))
        for name, r, want in cases:
            v = r.judge(require_daemon_leaf=True)
            self.assertEqual(v['verdict'], 'INVALID', (name, text(v)))
            self.assertEqual(v['conditions']['V4']['status'], 'not shown', name)
            self.assertIn(want, text(v), name)
            out = r.cli(extra=['--require-daemon-leaf'])
            self.assertEqual((out['verdict'], out['rc']), ('INVALID', 1), (name, out.get('reasons')))

    # An operation leaf still held at the cgroup end, an end at rc that had
    # to kill a straggler, an end not ok, or fewer ends than leaves made is
    # not met. A kill at the deadline is the operation's own unknown (its
    # completion already says so): not a finding of V4.
    def test_red_op_leaf_left_killed_or_failed_is_invalid(self):
        def with_end(**upd):
            r = Run()
            for x in r.recs:
                if x.get('verb') == 'cgroup_end':
                    x['result'] = dict(x['result'], **upd)
            return r

        def with_op(**res):
            r = Run()
            for x in r.recs:
                if x.get('verb') == 'op_leaf_end':
                    x['result'] = dict(x['result'], **res)
                    break
            return r
        cases = [
            ('a leaf left', with_end(op_leaves_left=['/sys/fs/cgroup/run/o3-' + 'd' * 16]), 'still held'),
            ('a straggler at rc', with_op(killed=1, killed_procs=['4242 sleep']), 'killed 1'),
            ('an end not ok', with_op(outcome='unknown', reason='residue', state='residue'), "outcome 'unknown'"),
            ('fewer ends than leaves', with_end(op_leaves=3), '2 ends of 3'),
        ]
        for name, r, want in cases:
            v = r.judge(require_daemon_leaf=True)
            self.assertEqual(v['verdict'], 'INVALID', (name, text(v)))
            self.assertEqual(v['conditions']['V4']['status'], 'not met', name)
            self.assertIn(want, text(v), name)
            out = r.cli(extra=['--require-daemon-leaf'])
            self.assertEqual((out['verdict'], out['rc']), ('INVALID', 1), (name, out.get('reasons')))
        # A kill at the deadline is not V4's finding.
        r = with_op(at='deadline', killed=1, killed_procs=['4242 dd'])
        v = r.judge(require_daemon_leaf=True)
        self.assertEqual(v['verdict'], 'PASS', text(v))
        # A history from a runner before operation leaves (no account, no
        # op_leaf_end), re-judged without the flag: as before.
        r = Run()
        r.recs = [x for x in r.recs if x.get('verb') != 'op_leaf_end']
        for x in r.recs:
            if x.get('verb') == 'cgroup_end':
                x['result'] = {k: w for k, w in x['result'].items() if k not in ('op_leaves', 'op_leaf_ends', 'op_leaves_left')}
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_no_cgroup_end_record_is_invalid(self):
        r = Run()
        r.recs = [x for x in r.recs if x.get('verb') != 'cgroup_end']
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V4']['status'], 'not shown')

    def test_red_a_teardown_that_wrote_no_status_is_invalid(self):
        r = Run()
        r.rcs['teardown-own'] = None
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V4']['status'], 'not shown')


DROP = object()  # restart(..., field=DROP) leaves the field out


def restart(r, at, reason=None, status=75, exit_at=None, volume='v01', **extra):
    """A unit_restart as the producer writes it: with exit_at, a whole
    launch-timing bundle (exit_ts on the history's clock); with a reason,
    its last-exit record provenance. extra overrides any result field."""
    stamp = r.base + int(at * S)
    res = {'volume': volume, 'exit_status': status, 'exited_ms_before': 5000, 'old_pid': '1', 'old_start': '100',
           'new_pid': '2', 'reason_state': 'missing', 'reason_unknown': 'no last-exit record'}
    ex = stamp - 5 * S if exit_at is None else r.base + int(exit_at * S)
    res.update(exit_ts=ex, due_ts=ex, launch_ts=ex, restart_sec=0, exited_ms_before=max(0, (stamp - ex) // 10 ** 6))
    # the exit bounded by the last live and the first gone observation
    res.update(exit_time_bounded=True, exit_ts_lower_ns=ex, exit_ts_upper_ns=ex)
    if reason is not None:
        del res['reason_unknown']
        res.update(reason=reason, reason_source='last_exit_record', reason_state='proven',
                   last_exit={'code': status, 'reason': reason, 'pid': 1, 'pid_start': '100',
                              'decided_at': '2026-12-08T00:00:00Z'})
    res.update(extra)
    for k in [k for k, v in res.items() if v is DROP]:
        del res[k]
    return r.obs('unit_restart', at, res, client='runner')


class V5Typed(unittest.TestCase):
    def test_red_an_untyped_exit_share_above_the_limit_is_unknown(self):
        r = Run()
        r.op('delete', 'v02', {}, 'refused', {'code': 'not_admitted', 'detail': 'x'}, 500, opname='MoveAdmission.DelMark')
        restart(r, 700)
        v = r.judge(untyped_share=0.25)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertEqual(v['conditions']['V5']['status'], 'not met')
        self.assertEqual(v['conditions']['V5']['untyped'], 1)
        self.assertEqual(v['conditions']['V5']['terminal'], 2)

    def test_green_an_untyped_share_at_the_limit_passes(self):
        r = Run()
        r.op('delete', 'v02', {}, 'refused', {'code': 'not_admitted', 'detail': 'x'}, 500, opname='MoveAdmission.DelMark')
        r.op('snapshot', 'v02', {}, 'unknown', {'detail': 'timeout after 90s'}, 700, opname='SnapshotRemoval.Commit')
        v = r.judge(untyped_share=0.5)
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_an_untyped_unit_restart_has_no_tolerance_of_its_own(self):
        r = Run()
        for i in range(30):
            r.op('delete', 'v02', {}, 'refused', {'code': 'not_admitted', 'detail': 'x'}, 300 + i, opname='MoveAdmission.DelMark')
        restart(r, 700)
        v = r.judge(untyped_share=0.5)  # the share 1/31 is far under the limit
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertEqual(v['conditions']['V5']['status'], 'not met')
        self.assertEqual(v['conditions']['V5']['lease_fence_attribution'], 'UNKNOWN')
        self.assertIn('unit_restart', text(v))

    def test_red_an_untyped_failed_completion_counts(self):
        r = Run()
        r.op('snapshot', 'v02', {}, 'unknown', {'detail': 'timeout after 90s'}, 500, opname='SnapshotRemoval.Commit')
        v = r.judge(untyped_share=0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_green_a_typed_exit_is_typed(self):
        r = Run()
        restart(r, 700, reason='moved', status=78)  # a reason outside the 75 class keeps its rule: typed by it
        v = r.judge(untyped_share=0)
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertNotEqual(v['conditions']['V5']['lease_fence_attribution'], 'UNKNOWN')


class ReasonRegistry(unittest.TestCase):
    # The product's holderExitReasons (seaweed-block/cmd/blockvolume/
    # last_exit.go) at this seaweedfs/seaweedfs commit; re-copy both when
    # the product's table changes.
    SHA = '9ff48ab883f9ab49299c85b0a0a65080038abe9b'
    TABLE = {
        'completed': 0, 'released': 0, 'signal': 0, 'configfs_missing': 1, 'frontend_geometry_failed': 1,
        'host_close_failed': 1, 'host_open_failed': 1, 'iscsi_start_failed': 1, 'master_tls_failed': 1,
        'nbd_module_missing': 1, 'nvme_rdma_listener_disabled': 1, 'nvme_rdma_transport_unsupported': 1,
        'nvme_start_failed': 1, 'nvmet_rdma_module_missing': 1, 'peer_hook_failed': 1, 'probe_config_failed': 1,
        'probe_start_failed': 1, 'process_failed': 1, 'profile_start_failed': 1, 'provider_open_failed': 1,
        'rdma_bind_address_invalid': 1, 'rdma_bind_address_unassigned': 1, 'rdma_device_missing': 1,
        'rdma_port_conflict': 1, 'rdma_preflight_failed': 1, 'rdma_subsystem_conflict': 1,
        'rdma_target_permission_denied': 1, 'rdma_target_start_failed': 1, 'replica_floor_failed': 1,
        'replica_listener_failed': 1, 'replication_profile_failed': 1, 'replication_store_missing': 1,
        'status_start_failed': 1, 'storage_open_failed': 1, 'ublk_start_failed': 1, 'invalid_arguments': 2,
        'invalid_logging': 2, 'durability_unknown': 74, 'assignment_timeout': 75, 'lease_expired': 75,
        'master_too_old': 75, 'remote_full': 75, 'remote_unavailable': 75, 'revoke_ack_unconfirmed': 75,
        'startup_probe_timeout': 75, 'store_record_unreadable': 75, 'volume_not_listed': 75,
        'volume_record_unavailable': 75, 'deleted': 78, 'geometry_refused': 78, 'head_fenced': 78,
        'head_newer_version': 78, 'layout_identity_mismatch': 78, 'missing_local_root': 78, 'moved': 78,
        'store_format_newer': 78, 'store_lost': 78, 'superseded': 78, 'revoked': 79,
    }

    def test_the_registry_is_the_products_table_at_its_pinned_sha(self):
        self.assertEqual(sv.REASON_REGISTRY_SHA, self.SHA)
        self.assertEqual(sv.REASON_CODES, self.TABLE)

    def test_the_window_subsets_are_75_class_reasons_of_the_registry(self):
        for x in sv.MASTER_REASONS + sv.AMBIGUOUS_REASONS:
            self.assertEqual(sv.REASON_CODES.get(x), 75, x)

    def test_green_a_proven_registered_78_reason_is_typed(self):
        r = Run()
        restart(r, 540, exit_at=529, status=78, reason='geometry_refused')
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))


class V5MasterWindow(unittest.TestCase):
    """A holder exit 75 inside a declared master-fault window (the runner's
    kill of the blockmaster to its restart's completion + S) is attributed
    to that fault; anything else untyped has no tolerance."""

    def test_green_an_exit_75_inside_a_master_window_is_attributed(self):
        r = Run()
        r.master_fault(500, 510, 530)
        restart(r, 540, exit_at=529)
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V5']['unit_restarts_attributed'], 1)
        kill_seq = next(x['seq'] for x in r.recs if x.get('op') == 'Env.Kill' and x['kind'] == 'invoke')
        self.assertIn('master fault seq %d' % kill_seq, text(v))

    def test_red_an_exit_78_inside_a_master_window_is_unknown(self):
        r = Run()
        r.master_fault(500, 510, 530)
        restart(r, 540, status=78, exit_at=529)
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertEqual(v['conditions']['V5']['status'], 'not met')

    def test_red_an_exit_past_the_window_and_its_slack_is_unknown(self):
        r = Run()
        r.master_fault(500, 510, 530)
        restart(r, 545, exit_at=530 + sv.MASTER_EXIT_SLACK_S + 1)
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertEqual(v['conditions']['V5']['status'], 'not met')

    def test_green_an_exit_at_the_slacks_edge_is_attributed(self):
        r = Run()
        r.master_fault(500, 510, 530)
        restart(r, 545, exit_at=530 + sv.MASTER_EXIT_SLACK_S - 0.5)
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_green_one_window_exiting_many_holders_attributes_all(self):
        r = Run()
        r.master_fault(500, 510, 530)
        for k in range(20):
            restart(r, 540 + k, exit_at=531, volume='v%02d' % (k + 1))
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V5']['unit_restarts_attributed'], 20)

    def test_red_an_exit_75_with_no_master_fault_is_unknown(self):
        r = Run()
        restart(r, 540, exit_at=531)
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    # With the master's answering probe in the history (an observe
    # master_answering after the restart's invoke), the window ends at it +
    # MASTER_ANSWERING_SLACK_S, not at the restart's completion + its slack.
    def test_green_with_master_answering_an_exit_within_its_slack_is_attributed(self):
        r = Run()
        rs = r.master_fault(500, 510, 530)
        r.answering(rs, 520, recorded_at=531)
        r.outage(rs, 531, answering_mono_ns=r.base + 520 * S)
        restart(r, 540, exit_at=520 + sv.MASTER_ANSWERING_SLACK_S - 0.5, reason='lease_expired')
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_with_master_answering_an_exit_past_its_slack_is_unknown(self):
        r = Run()
        rs = r.master_fault(500, 510, 530)
        r.answering(rs, 520, recorded_at=531)
        r.outage(rs, 531, answering_mono_ns=r.base + 520 * S)
        # inside the completion + slack window, but past answering + its slack
        restart(r, 540, exit_at=520 + sv.MASTER_ANSWERING_SLACK_S + 1, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('outside every master-fault window', text(v))

    def test_red_a_master_answering_for_another_restart_does_not_end_the_window(self):
        r = Run()
        rs = r.master_fault(500, 510, 530)
        r.answering(rs + 100, 520, recorded_at=531)  # names a restart this window does not hold
        restart(r, 540, exit_at=533, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        # the history has the probe's records: no completion + slack fallback
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('opened none', text(v))

    def test_red_a_master_answering_for_another_kill_does_not_end_the_window(self):
        r = Run()
        rs = r.master_fault(500, 510, 530)
        r.answering(rs, 520, recorded_at=531, kill_seq=r.kill_seq + 100)
        restart(r, 540, exit_at=520.5, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_red_a_realized_outage_unknown_opens_no_window(self):
        r = Run()
        rs = r.master_fault(500, 510, 530)
        r.answering(rs, 520, recorded_at=531)
        r.outage(rs, 531, status='unknown')
        restart(r, 540, exit_at=520.5, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('realized_outage unknown', text(v))

    def test_green_a_realized_outage_observed_keeps_the_answering_window(self):
        r = Run()
        rs = r.master_fault(500, 510, 530)
        r.answering(rs, 520, recorded_at=531)
        r.outage(rs, 531, answering_mono_ns=r.base + 520 * S, duration_ns=20 * S)
        restart(r, 540, exit_at=520.5, reason='lease_expired')
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_with_probe_records_in_the_history_a_window_without_its_answering_has_no_fallback(self):
        r = Run()
        rs1 = r.master_fault(300, 310, 330)
        r.answering(rs1, 320, recorded_at=331)
        r.master_fault(500, 510, 530)  # no master_answering for this restart
        restart(r, 540, exit_at=533, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('no realized_outage observed and master_answering', text(v))

    def test_red_when_header_declares_probes_but_both_records_are_missing(self):
        for version in (1, 2):
            with self.subTest(version=version):
                r = Run()
                header(r, master_answering_version=version)
                r.master_fault(500, 510, 530)
                restart(r, 540, exit_at=533, reason='lease_expired')
                v = r.judge(untyped_share=1.0)
                self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
                self.assertIn('no realized_outage observed and master_answering for kill seq', text(v))

    def test_red_a_master_answering_without_its_mono_ns_does_not_end_the_window(self):
        r = Run()
        rs = r.master_fault(500, 510, 530)
        rec = r.answering(rs, 520, recorded_at=531)
        del rec['result']['answering_mono_ns']
        restart(r, 540, exit_at=533, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))  # a probe record is in the history: no fallback

    # A window opens only for a kill and a restart that both answered ok.
    def test_red_a_refused_kill_and_restart_open_no_window(self):
        r = Run()
        r.master_fault(500, 510, 530, kill='refused', restart='refused')
        restart(r, 540, exit_at=529, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('lease_expired outside every master-fault window', text(v))

    def test_red_a_refused_kill_opens_no_window(self):
        r = Run()
        r.master_fault(500, 510, 530, kill='refused')
        restart(r, 540, exit_at=529, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_red_a_restart_with_an_unknown_answer_opens_no_window(self):
        r = Run()
        r.master_fault(500, 510, 530, restart='unknown')
        restart(r, 540, exit_at=529, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_red_a_restart_never_answered_opens_no_window(self):
        r = Run()
        r.master_fault(500, 510, None)
        restart(r, 540, exit_at=529, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_green_soak3s_latest_exit_after_a_completion_is_inside_its_slack(self):
        r = Run()
        r.master_fault(500, 510, 530)
        restart(r, 545, exit_at=530 + 7.141, reason='lease_expired')  # soak 3's latest
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    # One window = one ok kill and the ok restart of that kill; no stamp from
    # a refused or failed invoke. Each case: the blockmaster ops (verb, at,
    # done_at, outcome), the holder's exit, the verdict, with and without
    # the probe's records (with: answering for the last ok kill and the
    # last ok restart, at the restart's completion).
    PAIRING = [
        ('ok kill, ok restart', [('kill', 500, 'ok'), ('restart', 510, 'ok')], 529, 'PASS'),
        ('ok kill, refused restart', [('kill', 500, 'ok'), ('restart', 510, 'refused')], 529, 'UNKNOWN'),
        ('refused kill, ok restart', [('kill', 500, 'refused'), ('restart', 510, 'ok')], 529, 'UNKNOWN'),
        ('refused kill, refused restart', [('kill', 500, 'refused'), ('restart', 510, 'refused')], 529, 'UNKNOWN'),
        ('refused kill before an ok pair, exit between', [('kill', 400, 'refused'), ('kill', 500, 'ok'), ('restart', 510, 'ok')],
         450, 'UNKNOWN'),
        ('refused kill before an ok pair, exit in the pair', [('kill', 400, 'refused'), ('kill', 500, 'ok'), ('restart', 510, 'ok')],
         529, 'PASS'),
        ('two kills one restart, exit after the first kill', [('kill', 500, 'ok'), ('kill', 505, 'ok'), ('restart', 510, 'ok')],
         502, 'UNKNOWN'),
        ('two kills one restart, exit after the second kill', [('kill', 500, 'ok'), ('kill', 505, 'ok'), ('restart', 510, 'ok')],
         529, 'PASS'),
        ('restart with no kill', [('restart', 510, 'ok')], 529, 'UNKNOWN'),
        ('exit before the ok kill', [('kill', 500, 'ok'), ('restart', 510, 'ok')], 499, 'UNKNOWN'),
    ]

    def pairing_run(self, ops, exit_at, probe):
        r = Run()
        last_kill = last_restart = None
        for verb, at, outcome in ops:
            if verb == 'kill':
                q = r.runner_op('Env.Kill', 'kill', {'pid': 1, 'process': 'blockmaster', 'signal': 'KILL'}, at, at + 0.01,
                                outcome=outcome)
                if outcome == 'ok':
                    last_kill = q
            else:
                q = r.runner_op('Env.Restart', 'restart', {'process': 'blockmaster'}, at, 530, outcome=outcome)
                if outcome == 'ok':
                    last_restart = q
        if probe and last_kill is not None and last_restart is not None:
            r.kill_seq = last_kill
            r.answering(last_restart, 530, recorded_at=530)
            r.outage(last_restart, 530, kill_mono_ns=r.recs[[x['seq'] for x in r.recs].index(last_kill)]['mono_ns'],
                     answering_mono_ns=r.base + 530 * S)
        restart(r, 540, exit_at=exit_at, reason='lease_expired')
        return r.judge(untyped_share=1.0)

    def test_pairing_table_without_probe_records(self):
        for name, ops, exit_at, want in self.PAIRING:
            with self.subTest(name):
                v = self.pairing_run(ops, exit_at, probe=False)
                self.assertEqual(v['verdict'], want, text(v))

    # With the probe's records, a window needs a realized_outage 'observed'
    # and a master_answering for the same kill_seq AND restart_seq.
    def join_run(self, case):
        r = Run()
        r.kill_seq = r.runner_op('Env.Kill', 'kill', {'pid': 1, 'process': 'blockmaster', 'signal': 'KILL'}, 500, 500.01)
        kmono = r.base + 500 * S
        if case == 'an observed outage for another restart':
            r1 = r.runner_op('Env.Restart', 'restart', {'process': 'blockmaster'}, 505, 506, outcome='refused')
            r2 = r.runner_op('Env.Restart', 'restart', {'process': 'blockmaster'}, 510, 530)
            r.outage(r1, 506, kill_mono_ns=kmono, answering_mono_ns=r.base + 530 * S)  # labelled the refused restart
            r.answering(r2, 530, recorded_at=530)
        elif case == 'an unknown outage of a refused restart, then the ok retry':
            r1 = r.runner_op('Env.Restart', 'restart', {'process': 'blockmaster'}, 505, 506, outcome='refused')
            r.outage(r1, 506, status='unknown', kill_mono_ns=kmono)
            r2 = r.runner_op('Env.Restart', 'restart', {'process': 'blockmaster'}, 510, 530)
            r.answering(r2, 530, recorded_at=530)
            r.outage(r2, 530, kill_mono_ns=kmono, answering_mono_ns=r.base + 530 * S)
        elif case == 'an answering with no realized_outage':
            r2 = r.runner_op('Env.Restart', 'restart', {'process': 'blockmaster'}, 510, 530)
            r.answering(r2, 530, recorded_at=530)
        restart(r, 540, exit_at=530.5, reason='lease_expired')
        return r.judge(untyped_share=1.0)

    JOIN = [
        ('an observed outage for another restart', 'UNKNOWN'),
        ('an unknown outage of a refused restart, then the ok retry', 'PASS'),
        ('an answering with no realized_outage', 'UNKNOWN'),
    ]

    def test_pairing_table_joins_the_probe_records_on_kill_and_restart(self):
        for case, want in self.JOIN:
            with self.subTest(case):
                v = self.join_run(case)
                self.assertEqual(v['verdict'], want, text(v))

    # One input gate: every record a window reads is canonical, else
    # UNKNOWN. One row per review group; each starts from a valid ok pair
    # (kill 500, restart 510 -> 530; with probe: answering at 528.5) and an
    # exit at 529 that the valid pair types PASS.
    def gate_run(self, case):
        r = Run()
        probe = case.startswith('2')
        r.kill_seq = r.runner_op('Env.Kill', 'kill', {'pid': 1, 'process': 'blockmaster', 'signal': 'KILL'}, 500, 500.01)
        rs = r.runner_op('Env.Restart', 'restart', {'process': 'blockmaster'}, 510, 530)
        exit_at, kw = 529, {}
        if probe:
            r.answering(rs, 528.5, recorded_at=530)
            r.outage(rs, 530, kill_mono_ns=r.base + 500 * S, answering_mono_ns=r.base + int(528.5 * S))
        if case == '1 two completions of the kill (ok, then refused)':
            r.add({'kind': 'complete', 'of': r.kill_seq, 'client': 'c1', 'op': 'Env.Kill', 'verb': 'kill',
                   'outcome': 'refused', 'result': {}}, 500.02)
        elif case == '1 the kill completed after the restart completed':
            kc = [x for x in r.recs if x.get('of') == r.kill_seq][0]
            kc['mono_ns'] = r.base + 531 * S
        elif case == '1 a completion before its invoke':
            kc = [x for x in r.recs if x.get('of') == r.kill_seq][0]
            kc['mono_ns'] = r.base + 499 * S
        elif case == '1 a duplicate seq':
            r.obs('note', 520, {}, seq_override=True)
            r.recs[-1]['seq'] = rs
        elif case == '2 kill_mono_ns earlier than the kill, pre-kill exit':
            r.recs[-1]['result']['kill_mono_ns'] = r.base + 480 * S
            exit_at = 490
        elif case == '2 answering_mono_ns after the restart completion, later exit':
            r.recs[-2]['result']['answering_mono_ns'] = r.base + 538 * S
            r.recs[-1]['result']['answering_mono_ns'] = r.base + 538 * S
            exit_at = 538.5
        elif case == '2 a same-pair unknown added to the valid pair':
            r.outage(rs, 530.5, status='unknown')
        elif case == '2 answering stamps that disagree':
            r.recs[-1]['result']['answering_mono_ns'] = r.base + 526 * S
        elif case == '3 no exit_ts and no exited_ms_before':
            exit_at, kw = None, {'exited_ms_before': None}
        elif case == '3 a negative exited_ms_before':
            exit_at, kw = None, {'exited_ms_before': -20000}
        elif case == '3 an exit_ts after its record':
            kw = {'exit_ts': r.base + 545 * S, 'due_ts': r.base + 545 * S, 'launch_ts': r.base + 545 * S}
        elif case == '3 no exit status, a bare lease_expired':
            kw = {'exit_status': None}
        elif case == '3 exit_time_bounded false':
            kw = {'exit_time_bounded': False, 'exit_ts_lower_ns': DROP, 'exit_ts_upper_ns': DROP}
        elif case == '3 no exit bound fields':
            kw = {'exit_time_bounded': DROP, 'exit_ts_lower_ns': DROP, 'exit_ts_upper_ns': DROP}
        elif case == '3 an exit bound reaching before the kill':
            kw = {'exit_ts_lower_ns': r.base + 499 * S}
        elif case == '3 an exit bound past the window':
            kw = {'exit_ts_upper_ns': r.base + 545 * S}
        elif case == '3 an exit bound with lower after upper':
            kw = {'exit_ts_lower_ns': r.base + 529 * S + 1, 'exit_ts_upper_ns': r.base + 529 * S}
        elif case == '4 a status 78 reason without its record':
            restart(r, 540, exit_at=529, status=78, reason='moved', reason_source=DROP, last_exit=DROP)
            return r.judge(untyped_share=1.0)
        elif case == '4 reason_state unproven':
            restart(r, 540, exit_at=529, reason_state='unproven')
            return r.judge(untyped_share=1.0)
        elif case == '4 reason_state contradictory':
            restart(r, 540, exit_at=529, reason_state='contradictory')
            return r.judge(untyped_share=1.0)
        elif case == '4 no reason_state':
            restart(r, 540, exit_at=529, reason_state=DROP)
            return r.judge(untyped_share=1.0)
        elif case == '4 proven for another incarnation (pid_start)':
            kw = {'last_exit': {'code': 75, 'reason': 'lease_expired', 'pid': 1, 'pid_start': '99', 'decided_at': '2026-12-08T00:00:00Z'}}
        elif case == '4 a proven reason state with no reason':
            restart(r, 540, exit_at=529, reason_state='proven')
            return r.judge(untyped_share=1.0)
        elif case == '1 a completion with a float of':
            r.add({'kind': 'complete', 'of': float(r.kill_seq), 'client': 'c1', 'op': 'Env.Kill', 'verb': 'kill',
                   'outcome': 'ok', 'result': {}}, 500.02)
        elif case == '1 a foreign completion naming the kill':
            r.add({'kind': 'complete', 'of': r.kill_seq, 'client': 'c1', 'op': 'Volume.Write', 'verb': 'write',
                   'outcome': 'ok', 'result': {}}, 500.02)
        elif case == '1 a first completion with no outcome':
            kc = [x for x in r.recs if x.get('of') == r.kill_seq][0]
            del kc['outcome']
            r.add({'kind': 'complete', 'of': r.kill_seq, 'client': 'c1', 'op': 'Env.Kill', 'verb': 'kill',
                   'outcome': 'ok', 'result': {}}, 500.02)
        elif case == '2 a duplicate probe record seq':
            r.obs('note', 531, {})
            r.recs[-1]['seq'] = r.recs[-2]['seq']
        elif case == '2 a duplicate unit_restart seq':
            u = restart(r, 540, exit_at=529, reason='lease_expired')
            r.obs('note', 541, {})
            r.recs[-1]['seq'] = u['seq']
            return r.judge(untyped_share=1.0)
        elif case == '2 a probe pair labelled process=holder':
            r.recs[-1]['result']['process'] = 'holder'
            r.recs[-2]['result']['process'] = 'holder'
        elif case == '2 a master_answering with a non-integer stamp':
            r.recs[-2]['mono_ns'] = float(r.recs[-2]['mono_ns'])
        elif case == '2 a realized_outage stamped before its answer':
            r.recs[-1]['mono_ns'] = r.base + 528 * S
        elif case == '3 an exit bound after the launch':
            kw = {'exit_ts_upper_ns': r.base + int(529.2 * S)}
        elif case == '4 absent pid fields':
            kw = {'old_pid': DROP, 'last_exit': {'code': 75, 'reason': 'lease_expired', 'pid_start': '100',
                                                 'decided_at': '2026-12-08T00:00:00Z'}}
        elif case == '4 a decided_at that is not a time':
            kw = {'last_exit': {'code': 75, 'reason': 'lease_expired', 'pid': 1, 'pid_start': '100', 'decided_at': 'yesterday'}}
        elif case == '4 an invented reason at exit 78':
            restart(r, 540, exit_at=529, status=78, reason='invented_reason')
            return r.judge(untyped_share=1.0)
        elif case == '4 lease_expired at exit 78':
            restart(r, 540, exit_at=529, status=78, reason='lease_expired')
            return r.judge(untyped_share=1.0)
        elif case == '0 a registered 78 reason':
            restart(r, 540, exit_at=529, status=78, reason='superseded')
            return r.judge(untyped_share=1.0)
        elif case == '0 missing: the no-record row':
            restart(r, 540, exit_at=529)
            return r.judge(untyped_share=1.0)
        elif case == '4 a last-exit record for another pid':
            kw = {'last_exit': {'code': 75, 'reason': 'lease_expired', 'pid': 99, 'pid_start': '100', 'decided_at': '2026-12-08T00:00:00Z'}}
        elif case == '4 a last-exit record for another code':
            kw = {'last_exit': {'code': 1, 'reason': 'lease_expired', 'pid': 1, 'pid_start': '100', 'decided_at': '2026-12-08T00:00:00Z'}}
        elif case == '4 last-exit fields without a reason':
            restart(r, 540, exit_at=529, reason_source='last_exit_record',
                    last_exit={'code': 75, 'reason': 'lease_expired', 'pid': 1, 'pid_start': '100', 'decided_at': '2026-12-08T00:00:00Z'})
            return r.judge(untyped_share=1.0)
        elif case == '5 startup_probe_timeout in a master window':
            restart(r, 540, exit_at=529, reason='startup_probe_timeout')
            return r.judge(untyped_share=1.0)
        elif case == '5 remote_unavailable in a master window':
            restart(r, 540, exit_at=529, reason='remote_unavailable')
            return r.judge(untyped_share=1.0)
        elif case == '5 master_too_old in a master window':
            restart(r, 540, exit_at=529, reason='master_too_old')
            return r.judge(untyped_share=1.0)
        restart(r, 540, exit_at=exit_at, reason='lease_expired', **kw)
        return r.judge(untyped_share=1.0)

    GATE = [
        ('0 the valid pair', 'PASS'),
        ('2 the valid pair with the probe records', 'PASS'),
        ('1 two completions of the kill (ok, then refused)', 'UNKNOWN'),
        ('1 the kill completed after the restart completed', 'UNKNOWN'),
        ('1 a completion before its invoke', 'UNKNOWN'),
        ('1 a duplicate seq', 'UNKNOWN'),
        ('2 kill_mono_ns earlier than the kill, pre-kill exit', 'UNKNOWN'),
        ('2 answering_mono_ns after the restart completion, later exit', 'UNKNOWN'),
        ('2 a same-pair unknown added to the valid pair', 'UNKNOWN'),
        ('2 answering stamps that disagree', 'UNKNOWN'),
        ('3 no exit_ts and no exited_ms_before', 'UNKNOWN'),
        ('3 a negative exited_ms_before', 'UNKNOWN'),
        ('3 an exit_ts after its record', 'UNKNOWN'),
        ('3 no exit status, a bare lease_expired', 'UNKNOWN'),
        ('3 exit_time_bounded false', 'UNKNOWN'),
        ('3 no exit bound fields', 'UNKNOWN'),
        ('3 an exit bound reaching before the kill', 'UNKNOWN'),
        ('3 an exit bound past the window', 'UNKNOWN'),
        ('3 an exit bound with lower after upper', 'UNKNOWN'),
        ('4 a status 78 reason without its record', 'UNKNOWN'),
        ('4 a last-exit record for another pid', 'UNKNOWN'),
        ('4 a last-exit record for another code', 'UNKNOWN'),
        ('4 last-exit fields without a reason', 'UNKNOWN'),
        ('4 reason_state unproven', 'UNKNOWN'),
        ('4 reason_state contradictory', 'UNKNOWN'),
        ('4 no reason_state', 'UNKNOWN'),
        ('4 proven for another incarnation (pid_start)', 'UNKNOWN'),
        ('4 a proven reason state with no reason', 'UNKNOWN'),
        ('0 missing: the no-record row', 'PASS'),
        ('0 a registered 78 reason', 'PASS'),
        ('1 a completion with a float of', 'UNKNOWN'),
        ('1 a foreign completion naming the kill', 'UNKNOWN'),
        ('1 a first completion with no outcome', 'UNKNOWN'),
        ('2 a duplicate probe record seq', 'UNKNOWN'),
        ('2 a duplicate unit_restart seq', 'UNKNOWN'),
        ('2 a probe pair labelled process=holder', 'UNKNOWN'),
        ('2 a master_answering with a non-integer stamp', 'UNKNOWN'),
        ('2 a realized_outage stamped before its answer', 'UNKNOWN'),
        ('3 an exit bound after the launch', 'UNKNOWN'),
        ('4 absent pid fields', 'UNKNOWN'),
        ('4 a decided_at that is not a time', 'UNKNOWN'),
        ('4 an invented reason at exit 78', 'UNKNOWN'),
        ('4 lease_expired at exit 78', 'UNKNOWN'),
        ('5 startup_probe_timeout in a master window', 'UNKNOWN'),
        ('5 remote_unavailable in a master window', 'UNKNOWN'),
        ('5 master_too_old in a master window', 'UNKNOWN'),
    ]

    def test_input_gate_table(self):
        for case, want in self.GATE:
            with self.subTest(case):
                v = self.gate_run(case)
                self.assertEqual(v['verdict'], want, text(v))

    # The eligible kill <-> restart relation is built whole: a window only
    # for a one-to-one component, interveners by history order.
    def relation_run(self, case):
        r = Run()
        kill = lambda at, outcome='ok': r.runner_op('Env.Kill', 'kill', {'pid': 1, 'process': 'blockmaster', 'signal': 'KILL'},
                                                    at, at + 0.01, outcome=outcome)
        rst = lambda at, done: r.runner_op('Env.Restart', 'restart', {'process': 'blockmaster'}, at, done)

        def pair(k, rs, ans_at, rec_at):
            r.kill_seq = k
            r.answering(rs, ans_at, recorded_at=rec_at)
            r.outage(rs, rec_at, kill_mono_ns=[x for x in r.recs if x['seq'] == k][0]['mono_ns'],
                     answering_mono_ns=r.base + int(ans_at * S))

        exit_at = 529
        if case == 'two kills claim one restart, exit between the kills':
            k1, k2 = kill(500), kill(505)
            rs = rst(510, 530)
            pair(k1, rs, 529.5, 530)
            pair(k2, rs, 529.5, 530)
            exit_at = 502
        elif case == 'one kill with two observed ok restarts':
            k = kill(500)
            r1, r2 = rst(510, 520), rst(521, 530)
            pair(k, r1, 519.5, 520)
            pair(k, r2, 529.5, 530)
            exit_at = 520  # inside the first pair's window
        elif case == 'a refused restart attempt then one observed ok retry':
            k = kill(500)
            r1 = r.runner_op('Env.Restart', 'restart', {'process': 'blockmaster'}, 505, 506, outcome='refused')
            r.kill_seq = k
            r.outage(r1, 506, status='unknown', kill_mono_ns=r.base + 500 * S)
            r2 = rst(510, 530)
            pair(k, r2, 529, 530)
        elif case == 'a tied-stamp refused kill between the kill and its restart (no probe)':
            kill(500)
            kill(500, outcome='refused')  # the same stamp, read after it
            rst(510, 530)
        restart(r, 540, exit_at=exit_at, reason='lease_expired')
        return r.judge(untyped_share=1.0)

    RELATION = [
        ('two kills claim one restart, exit between the kills', 'UNKNOWN'),
        ('one kill with two observed ok restarts', 'UNKNOWN'),
        ('a refused restart attempt then one observed ok retry', 'PASS'),
        ('a tied-stamp refused kill between the kill and its restart (no probe)', 'UNKNOWN'),
    ]

    def test_relation_table(self):
        for case, want in self.RELATION:
            with self.subTest(case):
                v = self.relation_run(case)
                self.assertEqual(v['verdict'], want, text(v))

    def test_pairing_table_with_probe_records(self):
        for name, ops, exit_at, want in self.PAIRING:
            with self.subTest(name):
                v = self.pairing_run(ops, exit_at, probe=True)
                self.assertEqual(v['verdict'], want, text(v))

    # Each exit's bracket width (exit_ts_upper_ns - exit_ts_lower_ns) and
    # the max are printed: inputs to the window bounds, not a verdict.
    def test_green_v5_prints_each_exit_bracket_width_and_the_max(self):
        r = Run()
        r.master_fault(500, 510, 530)
        a = restart(r, 540, exit_at=529, reason='lease_expired', exit_ts_lower_ns=r.base + 528 * S)
        b = restart(r, 541, exit_at=529.5, reason='lease_expired', volume='v02', exit_ts_lower_ns=r.base + int(529.25 * S))
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        c = v['conditions']['V5']
        self.assertEqual(c['exit_bracket_width_ns'], {str(a['seq']): S, str(b['seq']): S // 4})
        self.assertEqual(c['exit_bracket_width_max_ns'], S)

    # The slack each attributed window used is printed.
    def test_green_the_note_prints_the_completion_slack_used(self):
        r = Run()
        r.master_fault(500, 510, 530)
        restart(r, 540, exit_at=529, reason='lease_expired')
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertIn('restart completion + %d s' % sv.MASTER_EXIT_SLACK_S, text(v))

    def test_green_the_note_prints_the_answering_slack_used(self):
        r = Run()
        rs = r.master_fault(500, 510, 530)
        r.answering(rs, 520, recorded_at=531)
        r.outage(rs, 531, answering_mono_ns=r.base + 520 * S)
        restart(r, 540, exit_at=520.5, reason='lease_expired')
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertIn('master_answering + %d s' % sv.MASTER_ANSWERING_SLACK_S, text(v))

    # The restart table (one control per row).
    def test_green_row1_a_master_reason_record_inside_a_window_is_typed(self):
        r = Run()
        r.master_fault(500, 510, 530)
        restart(r, 540, exit_at=529, reason='lease_expired')
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V5']['unit_restarts_by_record'], 1)
        self.assertEqual(v['conditions']['V5']['unit_restarts_window_no_record'], 0)

    def test_red_row2_a_master_reason_record_outside_every_window_is_unknown(self):
        r = Run()
        r.master_fault(2000, 2010, 2030)
        restart(r, 540, exit_at=529, reason='lease_expired')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertEqual(v['conditions']['V5']['status'], 'not met')
        self.assertIn('lease_expired outside every master-fault window', text(v))

    def test_green_row3_no_record_inside_a_window_is_typed_and_named(self):
        r = Run()
        r.master_fault(500, 510, 530)
        restart(r, 540, exit_at=529)
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V5']['unit_restarts_window_no_record'], 1)
        self.assertIn('window, no record', text(v))

    def test_red_row4_no_record_outside_every_window_is_unknown(self):
        r = Run()
        r.master_fault(2000, 2010, 2030)
        restart(r, 540, exit_at=529)
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_green_row5_a_reason_outside_the_75_class_keeps_its_rule(self):
        r = Run()
        restart(r, 540, exit_at=529, reason='superseded', status=78)
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_a_75_reason_the_master_does_not_explain_is_unknown_even_in_a_window(self):
        r = Run()
        r.master_fault(500, 510, 530)
        restart(r, 540, exit_at=529, reason='store_record_unreadable')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('store_record_unreadable', text(v))


class Checkers(unittest.TestCase):
    def test_red_a_checker_violation_is_fail(self):
        r = Run()
        r.checks['C1'] = {'verdict': 'FAIL', 'findings': ['lost write v01 lba 1'], 'judged': 5, 'kinds': ['violation'], 'fail_kind': 'violation'}
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('C1', text(v))

    def test_red_a_coverage_only_fail_is_unknown(self):
        r = Run()
        r.checks['C1'] = {'verdict': 'FAIL', 'findings': ['C1 not exercised'], 'judged': 0, 'kinds': ['coverage'], 'fail_kind': 'coverage'}
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_red_a_checker_unknown_is_unknown(self):
        r = Run()
        r.checks['RG'] = {'verdict': 'UNKNOWN', 'findings': ['capped'], 'judged': 3, 'kinds': ['coverage']}
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_red_a_named_checker_missing_is_unknown(self):
        r = Run()
        del r.checks['C0']
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))


class CheckerSet(unittest.TestCase):
    def test_the_required_set_is_the_soaks_and_the_safety_set_minus_vf(self):
        self.assertEqual(set(sv.SOAK_CHECKERS), set(CHECKERS.split(',')))
        self.assertEqual(set(sv.SAFETY_CHECKERS) - set(sv.SOAK_CHECKERS), set(sv.NOT_REQUIRED))
        self.assertIn('VF', sv.NOT_REQUIRED)
        self.assertTrue(sv.NOT_REQUIRED['VF'])

    def test_red_a_shrunk_checker_list_is_invalid(self):
        for shrunk in ('', 'C0', 'C0,C1,C2,C3,C5,C6,C7,MO,RG', 'C0,C2,C3,C5,C6,C7,DUR,MO,RG'):
            v = Run().judge(checkers=shrunk)
            self.assertEqual(v['verdict'], 'INVALID', (shrunk, text(v)))
            self.assertIn('deciding set', text(v))

    def test_green_a_longer_list_is_judged(self):
        r = Run()
        r.checks['VF'] = {'verdict': 'PASS', 'findings': [], 'judged': 1, 'kinds': []}
        v = r.judge(checkers=CHECKERS + ',VF')
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_a_checker_known_issue_is_unknown(self):
        r = Run()
        r.checks['C0'] = {'verdict': 'KNOWN_ISSUE', 'findings': ['busy'], 'judged': 5, 'kinds': []}
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))


class V2Rows(unittest.TestCase):
    def strip(self, r):
        for x in r.recs:
            if x.get('kind') == 'invoke':
                x['args'].pop('expect_row', None)

    def test_red_a_fail_without_an_expectation_table_is_qualified(self):
        r = Run()
        r.table = None
        r.checks['C0'] = {'verdict': 'FAIL', 'findings': ['refusal not expected: delete v02'], 'judged': 5, 'kinds': ['violation'], 'fail_kind': 'violation'}
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('expectation source unverified', text(v))
        self.assertEqual(v['conditions']['V2']['status'], 'not met')

    def test_red_no_expectation_rows_is_never_pass(self):
        r = Run()
        self.strip(r)
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))

    def test_red_rows_missing_with_a_table_outrank_an_answer_class_fail(self):
        r = Run()
        self.strip(r)
        r.checks['C0'] = dict(C0_FAIL)
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V2']['status'], 'not met')
        self.assertIn('generator', text(v))
        self.assertTrue(any('outcome unknown' in f for f in v['product_findings']), v['product_findings'])


def header(r, at=0.02, **res):
    r.obs('run_header', at, res, client='runner')


class V2Table(unittest.TestCase):
    """V2 judges the row: the table, the row named, the answer inside it."""

    def test_red_no_expectation_table_is_invalid(self):
        r = Run()
        r.table = None
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V2']['status'], 'not met')
        self.assertIn('no expectation table', text(v))

    def test_red_an_unreadable_expectation_table_is_invalid(self):
        r = Run()
        r.table = '{"rows": [broken'
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertIn('no expectation table', text(v))

    def test_red_a_row_id_not_in_the_table_is_invalid(self):
        r = Run()
        seq = r.op('delete', 'v02', {}, 'ok', {}, 500, opname='MoveAdmission.DelMark', row='delete.nowhere')
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V2']['status'], 'not met')
        self.assertIn('delete.nowhere', text(v))
        self.assertIn('seq %d' % seq, text(v))

    def test_red_a_not_proposed_row_is_invalid(self):
        r = Run()
        r.op('restore', 'v03', {}, 'refused', {'code': 'x'}, 500, opname='RestoreTarget.CreateHead', row='neg.fifth_restore')
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertIn('neg.fifth_restore', text(v))
        self.assertIn('not proposed', text(v))

    def test_green_an_answer_inside_its_row_passes(self):
        r = Run()
        r.op('delete', 'v02', {}, 'refused', {'code': 'not_admitted', 'detail': 'x'}, 500, opname='MoveAdmission.DelMark',
             row='neg.delete_attached')
        r.op('write', 'v01', {'lba': 2}, 'ok', {}, 510, row='write.attached')
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        rows = v['conditions']['V2']['rows']
        self.assertEqual(rows['fail'], 0, rows)
        self.assertGreaterEqual(rows['inside'], 2, rows)

    def test_red_a_refusal_with_a_code_not_in_its_row_is_fail(self):
        r = Run()
        seq = r.op('delete', 'v02', {}, 'refused', {'code': 'target_live', 'detail': 'x'}, 500, opname='MoveAdmission.DelMark',
                   row='neg.delete_attached')
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        t = text(v)
        for want in ('V2', 'seq %d' % (seq + 1), 'neg.delete_attached', 'not_admitted', 'target_live'):
            self.assertIn(want, t)
        self.assertTrue(any('neg.delete_attached' in f for f in v['product_findings']), v['product_findings'])

    def test_red_an_ok_where_its_row_expects_a_refusal_is_fail(self):
        r = Run()
        r.op('delete', 'v02', {}, 'ok', {}, 500, opname='MoveAdmission.DelMark', row='neg.delete_attached')
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_green_an_unknown_with_no_code_stays_in_v5(self):
        r = Run()
        r.op('delete', 'v02', {}, 'unknown', {'detail': 'timeout'}, 500, opname='MoveAdmission.DelMark', row='neg.delete_attached')
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V2']['rows']['fail'], 0)
        self.assertEqual(v['conditions']['V5']['completions_untyped'], 1)


def busy(r, n, at, step=30, volume='v02', code='layout_busy'):
    for k in range(n):
        r.op('snapshot_delete', volume, {}, 'refused', {'code': code, 'detail': 'layout: another transaction is open'},
             at + step * k, opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')


REAL_TABLE = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'packs', 'v3block', 'product', 'expectations.json')


class V2Composed(unittest.TestCase):
    """The composed soak on the real expectation table (#302): the session's
    setup and checkpoint calls (on the session volume, no generator proposal)
    beside the generator's operations (each after its gen_step)."""

    def run_(self):
        r = Run()
        with open(REAL_TABLE, encoding='utf-8') as fh:
            r.table = fh.read()
        for x in r.recs:  # the clean run's generated writes take the real row
            if x.get('kind') == 'invoke' and x.get('args', {}).get('expect_row') == 'test.any':
                x['args']['expect_row'] = 'write.attached'
        r.op('create', 'sv', {'size_bytes': 4096}, 'ok', {}, -40, opname='VolumeCreate.Create', row=None, generated=False)
        r.op('attach', 'sv', {}, 'ok', {}, -30, opname='HolderInterface.Attach', row=None, generated=False)
        for k in range(5):
            r.op('snapshot', 'sv', {'name': 'cp%d' % k}, 'ok', {}, 400 + 300 * k, opname='SnapshotRemoval.Commit', row=None,
                 generated=False)
        r.op('create', 'v05', {'size_bytes': 4096}, 'ok', {}, 200, opname='VolumeCreate.Create', row='create.fresh')
        return r

    def test_green_session_and_setup_calls_beside_generated_ones_pass(self):
        v = self.run_().judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V2']['not_generated'], 7, v['conditions']['V2'])

    def test_red_a_generated_call_missing_its_row_is_invalid(self):
        r = self.run_()
        r.op('write', 'v05', {'lba': 1}, 'ok', {}, 900, row=None)
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertIn('carry no expectation row', text(v))

    def test_red_a_rowless_call_on_a_volume_the_generator_never_named_is_invalid(self):
        r = self.run_()
        r.op('write', 'v99', {'lba': 1}, 'ok', {}, 900, row=None, generated=False)
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertIn('carry no expectation row', text(v))

    def test_red_a_rowless_call_before_the_generator_starts_is_invalid(self):
        r = self.run_()
        r.op('create', 'v07', {'size_bytes': 4096}, 'ok', {}, -20, opname='VolumeCreate.Create', row=None, generated=False)
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertIn('carry no expectation row', text(v))

    def test_red_rowless_session_calls_need_the_session_volume_declared(self):
        v = self.run_().judge(session_volume=None)
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertIn('carry no expectation row', text(v))

    def load(self, r):
        """The steady load's calls on its own volume ld: its setup and a
        write and a cut, none with a row (v3_capacity_load stamps none)."""
        r.op('create', 'ld', {'size_bytes': 4096}, 'ok', {}, -20, opname='VolumeCreate.Create', row=None, generated=False)
        r.op('write', 'ld', {'lba': 1}, 'ok', {}, 700, row=None, generated=False)
        r.op('cut', 'ld', {}, 'ok', {}, 701, opname='HolderInterface.Cut', row=None, generated=False)

    def test_red_rowless_load_calls_need_the_load_volume_declared(self):
        r = self.run_()
        self.load(r)
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertIn('carry no expectation row', text(v))

    def test_green_the_declared_load_volume_runs_without_rows(self):
        r = self.run_()
        base = r.judge()['conditions']['V2']['not_generated']
        self.load(r)
        v = r.judge(load_volume='ld')
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V2']['not_generated'], base + 3, v['conditions']['V2'])
        self.assertEqual(v['conditions']['V2']['load_volume'], 'ld', v['conditions']['V2'])

    def test_red_the_load_volume_exempts_no_other_volume(self):
        r = self.run_()
        self.load(r)
        r.op('write', 'v05', {'lba': 1}, 'ok', {}, 900, row=None)
        v = r.judge(load_volume='ld')
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertIn('carry no expectation row', text(v))
        self.assertIn('v05', text(v))

    def test_red_a_load_volume_the_generator_names_is_invalid(self):
        # The exemption is positive: a volume any generated call names (a
        # row, or the generator's proposal) is the generator's, never the
        # load's, so declaring a pool volume hides none of its calls.
        r = self.run_()
        self.load(r)
        r.op('write', 'ld', {'lba': 2}, 'ok', {}, 900, row='write.attached')
        v = r.judge(load_volume='ld')
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertIn('load volume ld', text(v))

    def test_red_the_load_volume_is_not_the_session_volume(self):
        r = self.run_()
        with self.assertRaises(ValueError):
            r.judge(load_volume='sv')

    def test_green_the_load_volumes_outcomes_are_tallied(self):
        r = self.run_()
        self.load(r)
        v = r.judge(load_volume='ld')
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V2']['load_volume_outcomes'],
                         {'create': {'ok': 1}, 'write': {'ok': 1}, 'cut': {'ok': 1}}, v['conditions']['V2'])

    def test_red_a_refused_cut_on_the_load_volume_is_unknown(self):
        r = self.run_()
        self.load(r)
        r.op('cut', 'ld', {}, 'refused', {'code': 'layout_busy', 'detail': 'busy'}, 800, opname='HolderInterface.Cut', row=None,
             generated=False)
        v = r.judge(load_volume='ld')
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('the load volume ld', text(v))
        self.assertIn('refused code layout_busy', text(v))
        self.assertEqual(v['conditions']['V2']['load_volume_outcomes']['cut'], {'ok': 1, 'refused layout_busy': 1})

    def test_red_an_uncoded_write_error_on_the_load_volume_is_unknown(self):
        r = self.run_()
        self.load(r)
        r.op('write', 'ld', {'lba': 2}, 'unknown', {'detail': 'timeout after 30s'}, 800, row=None, generated=False)
        v = r.judge(load_volume='ld', untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('the load volume ld', text(v))

    def test_a_declared_environmental_code_on_the_load_volume_is_counted_not_a_reason(self):
        r = self.run_()
        self.load(r)
        r.op('write', 'ld', {'lba': 2}, 'refused', {'code': 'remote_full', 'detail': 'full'}, 800, row=None, generated=False)
        v = r.judge(load_volume='ld')
        # The real table has no remote_full device-write answer. The fixture
        # widens this row only to exercise the declared-code exemption.
        self.assertIn('the load volume ld', text(v))
        table = json.loads(r.table)
        write = next(row for row in table['rows'] if row['id'] == 'write.attached')
        write['env'].append('remote_full')
        r.table = json.dumps(table)
        v = r.judge(load_volume='ld')
        self.assertNotIn('the load volume ld', text(v))
        self.assertEqual(v['conditions']['V2']['load_volume_outcomes']['write'], {'ok': 1, 'refused remote_full': 1})

    def test_red_a_load_call_never_answered_is_unknown(self):
        # A hung cut: its invoke with no completion.
        r = self.run_()
        self.load(r)
        r.add({'kind': 'invoke', 'client': 'c1', 'op': 'HolderInterface.Cut', 'verb': 'cut', 'volume': 'ld', 'args': {}}, 800)
        v = r.judge(load_volume='ld')
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('(cut ld): never answered', text(v))

    def test_the_load_ran_check_is_its_last_ok_cut_against_the_history_end(self):
        # A rate over the ok cuts' own span reads the same for a load that
        # died early: the check reports the count, the last ok cut and the
        # history's end (seconds from its first record).
        r = self.run_()
        self.load(r)
        r.op('cut', 'ld', {}, 'ok', {}, 760, opname='HolderInterface.Cut', row=None, generated=False)
        v2 = r.judge(load_volume='ld')['conditions']['V2']
        ran = v2['load_volume_ran']
        self.assertEqual(ran['ok_cuts'], 2, ran)
        self.assertAlmostEqual(ran['last_ok_cut_s'] + min(x['mono_ns'] for x in r.recs) / S, 760.1 + r.base / S, places=3)
        self.assertGreater(ran['history_end_s'], ran['last_ok_cut_s'], ran)

    def steady(self, r, rate_s=1.0, slow=None):
        """The load at one write a second through the 2 h window; within
        slow=(start, end, wait) each write takes `wait` seconds to answer
        and, one at a time, the next starts only after it."""
        r.op('create', 'ld', {'size_bytes': 4096}, 'ok', {}, -20, opname='VolumeCreate.Create', row=None, generated=False)
        t = 1.0
        while t < r.window - 1:
            dt = 0.01
            if slow and slow[0] <= t < slow[1]:
                dt = slow[2]
            r.op('write', 'ld', {'lba': 1}, 'ok', {}, t, row=None, generated=False, dt=dt)
            t += max(rate_s, dt)

    def test_green_a_steady_load_has_no_slow_hour(self):
        r = self.run_()
        self.steady(r)
        v2 = r.judge(load_volume='ld', load_rate=1)['conditions']['V2']
        hours = v2['load_volume_hours']
        # The load's measured window: from its first write (1 s; the create
        # 20 s before the window is setup, not the load) to its last answer,
        # about two hours, so two hours each at its nominal rate, none shed.
        self.assertEqual([h['hour'] for h in hours], [0, 1], hours)
        self.assertEqual(hours[0]['started'], 3600, hours)
        self.assertEqual([h['shed'] for h in hours], [0, 0], hours)
        self.assertEqual(v2['load_volume_slow_hours'], [], hours)
        self.assertLessEqual(max(h['longest_wait_s'] for h in hours), 0.1, hours)

    def test_red_an_hour_of_slow_answers_is_flagged_with_its_shed_and_longest_wait(self):
        # One at a time, a 9.8 s answer holds the next write: the second hour
        # runs far below its nominal 3600 (a slow cut sheds writes, it does not
        # overlap them), and the report names it rather than only a count.
        r = self.run_()
        self.steady(r, slow=(H + 60, 2 * H - 60, 9.8))
        v2 = r.judge(load_volume='ld', load_rate=1)['conditions']['V2']
        self.assertEqual(v2['load_volume_slow_hours'], [1], v2['load_volume_hours'])
        h1 = v2['load_volume_hours'][1]
        self.assertGreater(h1['shed'], 2500, h1)
        self.assertAlmostEqual(h1['longest_wait_s'], 9.8, places=2)
        self.assertEqual(v2['status'], 'met', v2.get('findings'))  # reported, the verdict unchanged

    def test_without_a_load_rate_the_hours_carry_waits_but_no_floor(self):
        r = self.run_()
        self.steady(r, slow=(H + 60, 2 * H - 60, 9.8))
        v2 = r.judge(load_volume='ld')['conditions']['V2']
        self.assertNotIn('load_volume_slow_hours', v2)
        self.assertNotIn('shed', v2['load_volume_hours'][1])
        self.assertAlmostEqual(v2['load_volume_hours'][1]['longest_wait_s'], 9.8, places=2)

    def test_red_setup_readback_and_a_tail_after_the_load_are_not_shed(self):
        # The load writes one a second for its first hour only; before it the
        # volume's setup (create, attach), after it the final readback, and the
        # history goes on for another hour (the generator, the teardown). None
        # of that is the load's: nominal and shed count only the load's own
        # writes and cuts, over the load's measured window (its first invoke
        # to its last answer), so the hour after it is no shed hour.
        r = self.run_()
        r.op('create', 'ld', {'size_bytes': 4096}, 'ok', {}, -20, opname='VolumeCreate.Create', row=None, generated=False)
        r.op('attach', 'ld', {}, 'ok', {}, -10, opname='HolderInterface.Attach', row=None, generated=False)
        for k in range(3600):
            r.op('write', 'ld', {'lba': 1}, 'ok', {}, 100 + k, row=None, generated=False, dt=0.01)
        r.op('cut', 'ld', {}, 'ok', {}, 3690.5, opname='HolderInterface.Cut', row=None, generated=False, dt=0.4)
        r.op('read', 'ld', {'lbas': [1]}, 'ok', {}, 3720, opname='HolderInterface.Read', row=None, generated=False)
        v2 = r.judge(load_volume='ld', load_rate=1)['conditions']['V2']
        hours = v2['load_volume_hours']
        self.assertEqual([h['hour'] for h in hours], [0], hours)
        self.assertEqual(hours[0]['started'], 3601, hours)        # the writes and the cut, not the setup or the read
        self.assertEqual(hours[0]['shed'], 0, hours)
        self.assertEqual(v2['load_volume_slow_hours'], [], hours)
        w = v2['load_volume_window']
        self.assertAlmostEqual(w['end_s'] - w['start_s'], 3599.01, places=2)

    def test_red_slots_shed_for_a_fault_window_are_counted_apart_from_overload_shed(self):
        # The load writes one a second but admits nothing while a declared
        # store pause is open (H + 600 to H + 900): each skipped slot is a
        # typed load_shed, reason fault_window. Those 300 slots are the
        # window's, not the load's overload shed: the hour is not slow, its
        # overload shed is nil, and the fault_window shed is reported apart.
        r = self.run_()
        r.op('create', 'ld', {'size_bytes': 4096}, 'ok', {}, -20, opname='VolumeCreate.Create', row=None, generated=False)
        t = 1.0
        while t < r.window - 1:
            if H + 600 <= t < H + 900:
                r.obs('load_shed', t, {'reason': 'fault_window', 'fault_key': 'store_pause:weed-volume', 'window': 1},
                      client='runner', volume='ld')
            else:
                r.op('write', 'ld', {'lba': 1}, 'ok', {}, t, row=None, generated=False, dt=0.01)
            t += 1.0
        v2 = r.judge(load_volume='ld', load_rate=1)['conditions']['V2']
        h1 = v2['load_volume_hours'][1]
        self.assertEqual(h1['shed_fault_window'], 300, h1)
        self.assertEqual(h1['shed'], 0, h1)
        self.assertEqual(v2['load_volume_slow_hours'], [], v2['load_volume_hours'])
        self.assertEqual(v2['load_volume_shed_fault_window'], 300, v2)
        # Overload shed is still counted: a slow stretch outside the window.
        r2 = self.run_()
        self.steady(r2, slow=(H + 60, 2 * H - 60, 9.8))
        r2.obs('load_shed', H + 30, {'reason': 'fault_window', 'fault_key': 'store_pause:weed-volume', 'window': 1},
               client='runner', volume='ld')
        v2b = r2.judge(load_volume='ld', load_rate=1)['conditions']['V2']
        self.assertEqual(v2b['load_volume_slow_hours'], [1], v2b['load_volume_hours'])
        self.assertEqual(v2b['load_volume_hours'][1]['shed_fault_window'], 1, v2b['load_volume_hours'][1])
        self.assertGreater(v2b['load_volume_hours'][1]['shed'], 2500, v2b['load_volume_hours'][1])

    # A store pause on the load volume's soak: the load's unknown answers
    # inside it, their resolution records (load_resolve) and the typed
    # observations they rest on (the read-back, the HEAD observation).
    FW_KEY = 'store_pause:weed-volume'

    def fw_load(self, cut='committed', write='new', resolve=True, read_at=180, key=None, fault_volumes=None, lsn2=True, writes_before=True, last_lsn=20, head_gens=None):
        """The load volume ld: setup, an observation before the load (HEAD
        gen 5, 3 commit HEAD writes), two ok writes of lba 1 (lsn_after 10,
        20) and an ok cut, then a store pause (H + 100 to H + 175) inside
        which a write of lba 1 and a cut answer unknown; after it a read-back
        of lba 1 and an observation of ld, and the two load_resolve records
        (resolve False: none). cut picks the observation after: committed
        (gen 7, commit 5, position 30 >= the last acknowledged write LSN 20),
        not_committed (gen 6, commit 4: only the ok cut's commit), subsumed
        (as not_committed, then a later ok cut whose cut_lsn 40 covers 20).
        write picks the read-back's pattern: new, old or neither. read_at:
        when the read-back (and 10 s later the observation) is taken, in
        seconds after H (the restore completes at H + 175). key: the pause's
        fault_key (default FW_KEY, the product's store_pause row);
        fault_volumes: the volumes its apply names (default none). lsn2
        False: the second ok write (the last acknowledged before the cut)
        carries no typed LSN; writes_before False: no ok write before the
        cut at all. last_lsn: that write's lsn_after (default 20);
        head_gens: (the HEAD gen before the load, after the window) instead
        of (5, the cut case's)."""
        key = key or self.FW_KEY
        apply_args = {'fault_key': key, 'process': 'weed-volume', 'bound_seconds': 75}
        if fault_volumes is not None:
            apply_args['volumes'] = fault_volumes
        r = self.run_()
        r.op('create', 'ld', {'size_bytes': 4096}, 'ok', {}, -20, opname='VolumeCreate.Create', row=None, generated=False)
        holder = lambda n: {'process_id': 'p1', 'head_writes': {'commit': n}, 'unknown_outcome': {}}
        r.obs('observe', H, {'head': {'gen': 5 if head_gens is None else head_gens[0]}, 'head_diag': {'position': 0}, 'holder_pre': holder(3), 'holder': holder(3)},
              volume='ld')
        sha = lambda k: ('%x' % k) * 64
        if writes_before:
            r.op('write', 'ld', {'lba': 1, 'sha256': sha(1), 'round': 'k1'}, 'ok', {'lsn_after': 10}, H + 10, row=None, generated=False)
            r.op('write', 'ld', {'lba': 1, 'sha256': sha(2), 'round': 'k2'}, 'ok', {'lsn_after': last_lsn} if lsn2 else {}, H + 20,
                 row=None, generated=False)
        r.op('cut', 'ld', {'timeout_seconds': 60}, 'ok', {'head_gen': 6, 'cut_lsn': 20, 'noop': False}, H + 30,
             opname='HolderInterface.Commit', row=None, generated=False)
        ap = r.runner_op('Env.StorePause', 'fault_apply', apply_args, H + 99, H + 100)
        uw = r.op('write', 'ld', {'lba': 1, 'sha256': sha(3), 'round': 'k3'}, 'unknown', {'detail': 'timeout'}, H + 101,
                  row=None, generated=False, dt=10)
        uc = r.op('cut', 'ld', {'timeout_seconds': 60}, 'unknown', {'detail': 'timeout'}, H + 112,
                  opname='HolderInterface.Commit', row=None, generated=False, dt=10)
        def restore():
            rs = r.runner_op('Env.StoreContinue', 'fault_restore', {'fault_key': key, 'process': 'weed-volume'}, H + 174, H + 175)
            return next(x['seq'] for x in r.recs if x.get('kind') == 'complete' and x.get('of') == rs)
        # Seqs follow time in a history: the records are made in time order.
        restored = restore() if read_at > 175 else None
        read_sha = {'new': sha(3), 'old': sha(2), 'neither': 'e' * 64}[write]
        rd = r.op('read', 'ld', {'lba': 1}, 'ok', {'sha256': read_sha}, H + read_at, opname='Guest.Read', row=None, generated=False)
        after = {'committed': (7, 5, 30), 'not_committed': (6, 4, 20), 'subsumed': (6, 4, 20)}[cut]
        ob = r.obs('observe', H + read_at + 10, {'head': {'gen': after[0] if head_gens is None else head_gens[1]}, 'head_diag': {'position': after[2]},
                                         'holder_pre': holder(after[1]), 'holder': holder(after[1])}, volume='ld')['seq']
        if restored is None:
            restored = restore()
        if resolve:
            base = {'fault_key': key, 'resolved': True, 'window': ap, 'restore': restored}
            r.obs('load_resolve', H + 185, dict(base, of=uw, action='v3_op_write', lba=1, by=rd, new_sha256=sha(3),
                                                 old_sha256=sha(2), read_sha256=read_sha,
                                                 placed=write if write != 'neither' else 'neither',
                                                 resolved=write != 'neither'), client='runner', volume='ld')
            r.obs('load_resolve', H + 191, dict(base, of=uc, action='v3_op_cut', by=ob, placed='observed', head_gen=after[0],
                                                 position=after[2], write_lsn=20), client='runner', volume='ld')
        if cut == 'subsumed':
            r.op('cut', 'ld', {'timeout_seconds': 60}, 'ok', {'head_gen': 7, 'cut_lsn': 40, 'noop': False}, H + 200,
                 opname='HolderInterface.Commit', row=None, generated=False)
        self.fw_seqs = (uw, uc)
        return r

    def fw_placed(self, v2):
        return {x['of']: x['placed'] for x in v2['load_volume_resolutions']}

    def test_red_resolved_unknowns_inside_a_fault_window_count_with_their_placement(self):
        v2 = self.fw_load().judge(load_volume='ld', load_rate=1)['conditions']['V2']
        uw, uc = self.fw_seqs
        self.assertEqual(self.fw_placed(v2), {uw: 'applied', uc: 'committed'}, v2.get('load_volume_resolutions'))
        self.assertFalse([x for x in v2['row_unknowns'] if 'load volume' in x], v2['row_unknowns'])
        self.assertEqual(v2['load_volume_outcomes']['write'].get('unknown resolved applied'), 1, v2['load_volume_outcomes'])
        self.assertEqual(v2['load_volume_outcomes']['cut'].get('unknown resolved committed'), 1, v2['load_volume_outcomes'])
        self.assertEqual(v2['status'], 'met', v2.get('row_unknowns'))

    def test_v2_names_the_rows_its_windows_were_judged_by(self):
        v2 = self.fw_load().judge(load_volume='ld', load_rate=1)['conditions']['V2']
        used = v2['load_window_rows']
        path = os.path.abspath(os.path.join(sv.hc.DEFAULT_PRODUCT, 'checks.json'))
        with open(path, 'rb') as fh:
            self.assertEqual(used['sha256'], hashlib.sha256(fh.read()).hexdigest(), used)
        self.assertEqual(used['checks'], path)
        self.assertIn('store_pause:', used['prefixes'])

    def test_red_a_write_placed_old_is_not_applied(self):
        v2 = self.fw_load(write='old').judge(load_volume='ld', load_rate=1)['conditions']['V2']
        self.assertEqual(self.fw_placed(v2)[self.fw_seqs[0]], 'not_applied', v2['load_volume_resolutions'])
        self.assertFalse([x for x in v2['row_unknowns'] if 'load volume' in x], v2['row_unknowns'])

    def test_red_unresolved_unknowns_keep_v2_unknown(self):
        for kw in ({'resolve': False}, {'write': 'neither'}):
            v2 = self.fw_load(**kw).judge(load_volume='ld', load_rate=1)['conditions']['V2']
            named = [x for x in v2['row_unknowns'] if 'load volume ld' in x]
            self.assertTrue(named, (kw, v2['row_unknowns']))
            self.assertIn('op seq', named[0], kw)

    def test_red_a_resolution_observed_before_the_windows_restore_is_not_placed(self):
        # The read-back (H + 150) and the observation (H + 160) lie inside
        # the window (restored at H + 175): they place nothing, both
        # operations stay unresolved, V2 UNKNOWN naming why.
        v2 = self.fw_load(read_at=150).judge(load_volume='ld', load_rate=1)['conditions']['V2']
        uw, uc = self.fw_seqs
        self.assertEqual(self.fw_placed(v2), {uw: None, uc: None}, v2['load_volume_resolutions'])
        named = [x for x in v2['row_unknowns'] if 'load volume ld' in x]
        self.assertTrue(named and 'restore' in named[0], v2['row_unknowns'])

    def test_red_a_pair_no_unknown_windows_row_declares_places_nothing(self):
        # The apply/restore pair's key (disk_pause:) is in no row of the
        # product checks' unknown_windows: it is no declared window, so the
        # resolved write is not counted applied nor the cut committed; both
        # stay unresolved, V2 UNKNOWN naming why.
        v2 = self.fw_load(key='disk_pause:d1').judge(load_volume='ld', load_rate=1)['conditions']['V2']
        uw, uc = self.fw_seqs
        self.assertEqual(self.fw_placed(v2), {uw: None, uc: None}, v2['load_volume_resolutions'])
        named = [x for x in v2['row_unknowns'] if 'load volume ld' in x]
        self.assertTrue(named and 'declared' in named[0], v2['row_unknowns'])

    def test_red_unreadable_product_checks_refuse_the_verdict(self):
        # The declared windows come from the product checks (--product, by
        # default the runner tree's): when they cannot be read the verdict
        # refuses, never placing a load resolution without them.
        d = tempfile.mkdtemp(prefix='soakv-noproduct-')
        try:
            with self.assertRaises(ValueError) as e:
                self.fw_load().judge(load_volume='ld', load_rate=1, product=d)
            self.assertIn('product checks', str(e.exception))
        finally:
            shutil.rmtree(d)

    def test_red_a_window_naming_only_another_volume_places_nothing(self):
        # The store pause's apply names only v99: the window covers v99, not
        # the load volume ld (the checkers' declared_windows), so nothing of
        # ld is placed by it.
        v2 = self.fw_load(fault_volumes='v99').judge(load_volume='ld', load_rate=1)['conditions']['V2']
        uw, uc = self.fw_seqs
        self.assertEqual(self.fw_placed(v2), {uw: None, uc: None}, v2['load_volume_resolutions'])
        named = [x for x in v2['row_unknowns'] if 'load volume ld' in x]
        self.assertTrue(named and 'cover' in named[0], v2['row_unknowns'])

    def test_red_an_unread_write_lsn_leaves_the_cut_unplaced_and_uncovering(self):
        # The last acknowledged write before the cut carries no typed LSN:
        # the frontier the cut must cover is unproven (never taken as 0), so
        # the cut is placed neither committed nor subsumed, it does not
        # count as coverage, and it stays unresolved, named.
        for cut in ('committed', 'subsumed'):
            v2 = self.fw_load(cut=cut, lsn2=False).judge(load_volume='ld', load_rate=1)['conditions']['V2']
            uc = self.fw_seqs[1]
            self.assertIsNone(self.fw_placed(v2)[uc], (cut, v2['load_volume_resolutions']))
            named = [x for x in v2['row_unknowns'] if 'load volume ld' in x]
            self.assertTrue(named and 'LSN unproven' in named[0], (cut, v2['row_unknowns']))
            ok_cuts = 2 if cut == 'subsumed' else 1
            self.assertEqual(sum(h['cuts_covering'] for h in v2['load_volume_hours']), ok_cuts, (cut, v2['load_volume_hours']))

    def test_red_a_negative_or_untyped_write_lsn_is_unproven(self):
        # The frontier's LSN is a nonnegative integer (a bool, a string or a
        # float is no typed LSN), as the load's reader takes it: -1, "20",
        # 20.5 or true on the last acknowledged write leaves the cut not
        # placed, unresolved, named.
        for bad in (-1, '20', 20.5, True):
            v2 = self.fw_load(last_lsn=bad).judge(load_volume='ld', load_rate=1)['conditions']['V2']
            self.assertIsNone(self.fw_placed(v2)[self.fw_seqs[1]], (bad, v2['load_volume_resolutions']))
            named = [x for x in v2['row_unknowns'] if 'load volume ld' in x]
            self.assertTrue(named and 'LSN unproven' in named[0], (bad, v2['row_unknowns']))

    def test_red_a_negative_head_generation_is_no_head_read(self):
        # A HEAD generation is a nonnegative integer: an observation reading
        # -1 (after) over -3 (before) shows no generation rise; the cut is
        # not placed by it.
        v2 = self.fw_load(head_gens=(-3, -1)).judge(load_volume='ld', load_rate=1)['conditions']['V2']
        self.assertIsNone(self.fw_placed(v2)[self.fw_seqs[1]], v2['load_volume_resolutions'])

    def test_no_acknowledged_write_before_the_cut_is_an_empty_frontier(self):
        # The control: no ok write on the volume before the cut, the frontier
        # is legitimately empty (nothing acknowledged to cover): the cut is
        # still placed committed.
        v2 = self.fw_load(writes_before=False).judge(load_volume='ld', load_rate=1)['conditions']['V2']
        self.assertEqual(self.fw_placed(v2)[self.fw_seqs[1]], 'committed', v2['load_volume_resolutions'])

    def test_red_overlapping_window_reads_do_not_swap_each_others_rows(self):
        # Two load_declared_windows calls with different rows, forced to be
        # inside the reader at once (two threads meeting at a barrier in it):
        # each yields its own rows' windows and the module's table is left
        # as it was (a swap of the module's table would hand one call the
        # other's rows and leave the wrong table behind).
        import threading
        d = os.path.join(os.path.dirname(os.path.abspath(sv.__file__)), 'testdata', 'declared-windows')
        with open(os.path.join(d, 'rows.json'), encoding='utf-8') as fh:
            rows = sv.hc.unknown_window_rows(json.load(fh)['unknown_windows'])
        rd = sv.Reading()
        with open(os.path.join(d, 'history.jsonl'), encoding='utf-8') as fh:
            for line in fh:
                if line.strip():
                    rd.feed(json.loads(line))
        store_only = tuple(x for x in rows if x['fault_key_prefix'] == 'store_pause:')
        before, real = sv.hc.UNKNOWN_WINDOWS, sv.hc.declared_windows
        meet, lock, order, first_done = threading.Barrier(2, timeout=10), threading.Lock(), [], threading.Event()

        def inside(*a, **k):
            # Both calls meet inside the reader; the first to arrive reads
            # while the second waits, then the second reads: the interleaving
            # a swap of the module's table gets wrong.
            with lock:
                order.append(1)
                me = len(order)
            meet.wait()
            if me == 2:
                first_done.wait(10)
            try:
                return real(*a, **k)
            finally:
                if me == 1:
                    first_done.set()
        out = {}
        with mock.patch.object(sv.hc, 'declared_windows', inside):
            ts = [threading.Thread(target=lambda n=n, r=r: out.__setitem__(n, sv.load_declared_windows(rd, r)))
                  for n, r in (('both', rows), ('store', store_only))]
            for t in ts:
                t.start()
            for t in ts:
                t.join(20)
        self.assertIs(sv.hc.UNKNOWN_WINDOWS, before)
        self.assertTrue(any(w['key'].startswith('vol_pause:') for w in out['both']), out.get('both'))
        self.assertFalse(any(w['key'].startswith('vol_pause:') for w in out['store']), out.get('store'))

    def test_red_a_cut_is_placed_committed_not_committed_or_subsumed(self):
        for cut in ('committed', 'not_committed', 'subsumed'):
            v2 = self.fw_load(cut=cut).judge(load_volume='ld', load_rate=1)['conditions']['V2']
            self.assertEqual(self.fw_placed(v2)[self.fw_seqs[1]], cut, (cut, v2['load_volume_resolutions']))
            self.assertFalse([x for x in v2['row_unknowns'] if 'load volume' in x], (cut, v2['row_unknowns']))

    def test_red_cut_coverage_counts_only_ok_or_committed_cuts(self):
        # The hour (1) has one ok cut before the window; the unknown cut adds
        # to its coverage only when placed committed; subsumed adds the later
        # ok cut, never the unknown one.
        for cut, want in (('committed', 2), ('not_committed', 1), ('subsumed', 2)):
            v2 = self.fw_load(cut=cut).judge(load_volume='ld', load_rate=1)['conditions']['V2']
            hours = v2['load_volume_hours']
            self.assertEqual(sum(h['cuts_covering'] for h in hours), want, (cut, hours))
            self.assertEqual(v2['load_volume_ran']['committed_cuts'], 1 if cut == 'committed' else 0, (cut, v2['load_volume_ran']))

    def test_cli_load_rate(self):
        r = self.run_()
        self.steady(r, slow=(H + 60, 2 * H - 60, 9.8))
        v = _run_cli(r, extra=['--load-volume', 'ld', '--load-rate', '1'])
        self.assertEqual(v['conditions']['V2']['load_volume_slow_hours'], [1])

    def test_cli_load_volume(self):
        r = self.run_()
        self.load(r)
        v = _run_cli(r)
        self.assertEqual(v['verdict'], 'INVALID', v.get('reasons'))
        v = _run_cli(r, extra=['--load-volume', 'ld'])
        self.assertEqual((v['rc'], v['verdict']), (0, 'PASS'), v.get('reasons'))

    def snapdel(self, r, at, name, outcome='refused', result=None, n=1, step=30):
        for k in range(n):
            r.op('snapshot_delete', 'v05', {'name': name}, outcome,
                 {'code': 'layout_busy', 'detail': 'busy'} if result is None else result, at + step * k,
                 opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')

    def test_green_three_busy_answers_settled_by_an_ok_for_the_same_delete(self):
        r = self.run_()
        self.snapdel(r, 500, 'snap-a', n=3)
        self.snapdel(r, 600, 'snap-a', outcome='ok', result={})
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_an_unknown_for_the_same_delete_does_not_settle_three_busy_answers(self):
        r = self.run_()
        self.snapdel(r, 500, 'snap-a', n=3)
        self.snapdel(r, 600, 'snap-a', outcome='unknown', result={'detail': 'timeout after 90s'})
        v = r.judge(untyped_share=1.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('stuck', text(v))
        self.assertGreaterEqual(v['conditions']['V2']['rows']['unknown'], 3, v['conditions']['V2']['rows'])

    def test_red_an_ok_for_another_snapshot_does_not_settle_three_busy_answers(self):
        r = self.run_()
        self.snapdel(r, 500, 'snap-a', n=3)
        self.snapdel(r, 600, 'snap-b', outcome='ok', result={})
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('stuck', text(v))

    def test_red_an_ok_for_another_request_does_not_settle_busy_answers(self):
        r = self.run_()
        for k in range(2):
            r.op('snapshot_delete', 'v05', {'name': 'snap-a', 'request_id': 'q1'}, 'refused', {'code': 'layout_busy'},
                 500 + 30 * k, opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')
        r.op('snapshot_delete', 'v05', {'name': 'snap-a', 'request_id': 'q2'}, 'ok', {}, 600, opname='SnapshotRemoval.DeleteSnap',
             row='snapdel.free')
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('stuck', text(v))

    def test_red_a_row_for_another_action_is_invalid(self):
        for verb, rid in (('write', 'observe.volume'), ('write', 'snapdel.free'), ('delete', 'create.fresh')):
            r = self.run_()
            r.op(verb, 'v05', {'lba': 1}, 'ok', {}, 900, row=rid)
            v = r.judge()
            self.assertEqual(v['verdict'], 'INVALID', (verb, rid, text(v)))
            self.assertIn('another action', text(v))


class V2EnvBounds(unittest.TestCase):
    def test_a_busy_delete_outside_the_startup_wait_keeps_the_ordinary_rule(self):
        # The earlier "intent pending" rule is gone: a busy delete with an earlier
        # ok delete and no list-advance, but no startup-wait evidence (no cut and
        # dirty counters recorded), is judged by the ordinary rule: never cleared,
        # a stuck intent; settled by an ok for the same delete, inside.
        for case, settle in (('never cleared', False), ('settled', True)):
            with self.subTest(case=case):
                r = Run()
                with open(REAL_TABLE, encoding='utf-8') as fh:
                    r.table = fh.read()
                for rec in r.recs:
                    if rec.get('verb') == 'write':
                        if rec.get('kind') == 'invoke':
                            rec['args']['expect_row'] = 'write.attached'
                        rec['volume'] = 'other'
                r.op('snapshot_delete', 'v01', {'name': 'v01-s12', 'via': 'holder'}, 'ok', {}, 1629,
                     opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')
                r.obs('observe', 1793, {'snapshots': ['v01-s13'], 'holder': {
                    'process_id': 'h1', 'head_writes': {'list-advance': 0}}}, volume='v01')
                r.op('snapshot_delete', 'v01', {'name': 'v01-s13', 'via': 'holder'}, 'unknown',
                     {'code': 'layout_busy'}, 1794, dt=30, opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')
                r.obs('observe', 1846, {'snapshots': ['v01-s13']}, volume='v01')
                if settle:
                    r.op('snapshot_delete', 'v01', {'name': 'v01-s13', 'via': 'holder'}, 'ok', {}, 1847,
                         opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')
                v2 = r.judge()['conditions']['V2']
                self.assertNotIn('busy_intent_pending', v2)
                self.assertEqual(v2.get('busy_startup_wait', 0), 0, v2)
                if settle:
                    self.assertEqual(v2['row_unknowns'], [], v2)
                else:
                    self.assertIn('L2 stuck intent: never cleared', ' '.join(v2['row_unknowns']))

    def test_4d_v01_busy_delete_in_the_holders_startup_wait_is_inside(self):
        # The architect's form (sec. 6): a busy snapshot delete is inside its row,
        # counted "busy, holder in its startup wait", when the observation before
        # it and the first readable one after it name the same holder process,
        # neither shows a cut attempt (CutsOK + CutsNoop + CutsFailed = 0), the one
        # before shows DirtyChunks > 0, passes_ok does not rise and no list-advance
        # is counted, and the delete is placed "did not". No time bound, no answer
        # cap. Soak 4d v01: observation 17961, the busy delete 17963-18024,
        # observation 18211. Red controls: a cut attempt counted before, another
        # holder process after: the ordinary rule (stuck).
        def holder(pid, passes=0, adv=0):
            return {'process_id': pid, 'passes_ok': passes, 'head_writes': {'list-advance': adv}}

        def stats(cuts=0, dirty=1):
            return {'CutsOK': cuts, 'CutsNoop': 0, 'CutsFailed': 0, 'DirtyChunks': dirty}

        def run(n=1, cuts=0, after_pid='h1', passes_after=0, adv_after=0, after_names=('v01-s13',), row='snapdel.free'):
            r = Run()
            with open(REAL_TABLE, encoding='utf-8') as fh:
                r.table = fh.read()
            for rec in r.recs:
                if rec.get('verb') == 'write':
                    if rec.get('kind') == 'invoke':
                        rec['args']['expect_row'] = 'write.attached'
                    rec['volume'] = 'other'
            # The generator observes the volume right before every snapshot
            # delete (ObserveBefore), re-issues included.
            for k in range(n):
                r.obs('observe', 1793 + 40 * k, {'snapshots': ['v01-s13'], 'holder': holder('h1'), 'chunk_stats': stats(cuts)},
                      volume='v01')
                r.op('snapshot_delete', 'v01', {'name': 'v01-s13', 'via': 'holder'}, 'unknown',
                     {'code': 'layout_busy'}, 1794 + 40 * k, dt=30, opname='SnapshotRemoval.DeleteSnap', row=row)
            r.obs('observe', 1794 + 40 * n, {'snapshots': list(after_names), 'holder': holder(after_pid, passes_after, adv_after),
                                             'chunk_stats': stats(cuts)}, volume='v01')
            return r.judge()['conditions']['V2'], r

        v2, _ = run()
        self.assertEqual(v2.get('busy_startup_wait', 0), 1, v2)
        self.assertEqual(v2['row_unknowns'], [], v2)
        v2, _ = run(n=3, row='snapdel.intent_pending')
        self.assertEqual(v2.get('busy_startup_wait', 0), 3, v2)
        self.assertEqual(v2['row_unknowns'], [], v2)
        for case, kw in (('a cut attempt counted before', {'cuts': 1}), ('another holder after', {'after_pid': 'h2'}),
                         ('a pass ran', {'passes_after': 1}), ('a list advance', {'adv_after': 1}),
                         ('name gone after', {'after_names': ()})):
            with self.subTest(case=case):
                v2, _ = run(**kw)
                self.assertEqual(v2.get('busy_startup_wait', 0), 0, (case, v2))

    def test_green_layout_busy_within_its_bound_is_inside(self):
        r = Run()
        busy(r, 3, 500)
        r.op('snapshot_delete', 'v02', {}, 'ok', {}, 600, opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V2']['rows']['inside'] >= 4, True, v['conditions']['V2']['rows'])

    def test_red_layout_busy_past_3_answers_is_a_stuck_intent_unknown(self):
        r = Run()
        busy(r, 4, 500)
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('L2', text(v))
        self.assertIn('stuck', text(v))
        self.assertEqual(v['conditions']['V2']['rows']['fail'], 0)

    def test_red_three_busy_answers_never_cleared_are_a_stuck_intent_unknown(self):
        # the runner re-issues a busy delete at most three times: three busy
        # answers exhaust it, and with no clearing answer after them the
        # sequence is not credited as inside for want of a fourth
        r = Run()
        busy(r, 3, 500)
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('stuck', text(v))

    def test_red_busy_answers_cleared_past_600_s_are_a_stuck_intent_unknown(self):
        r = Run()
        busy(r, 3, 500)
        r.op('snapshot_delete', 'v02', {}, 'ok', {}, 1200, opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('settled 700 s after', text(v))

    def test_red_queue_full_past_600_s_is_a_stuck_intent_unknown(self):
        r = Run()
        busy(r, 2, 500, step=601, code='queue_full')
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('stuck', text(v))

    def test_green_a_clear_between_busy_answers_restarts_the_count(self):
        r = Run()
        busy(r, 3, 500)
        r.op('snapshot_delete', 'v02', {}, 'ok', {}, 600, opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')
        busy(r, 3, 700)
        r.op('snapshot_delete', 'v02', {}, 'ok', {}, 800, opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_reads_between_busy_answers_do_not_reset_the_count(self):
        # a stuck intent answers busy to every snapshot delete; the volume's
        # I/O in between must not restart the bound
        r = Run()
        for k in range(5):
            busy(r, 1, 500 + 150 * k)
            r.op('write', 'v02', {}, 'ok', {}, 560 + 150 * k)
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('stuck', text(v))

    def test_red_a_busy_snapshot_does_not_clear_a_busy_snapshot_delete(self):
        r = Run()
        for k in range(4):
            busy(r, 1, 500 + 100 * k)
            r.op('snapshot', 'v02', {}, 'ok', {}, 540 + 100 * k, opname='SnapshotRemoval.Commit')
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('stuck', text(v))

    def test_create_grpc_codes_require_a_confirmed_master_outage(self):
        with open(REAL_TABLE, encoding="utf-8") as table_file:
            create = next(row for row in json.load(table_file)["rows"] if row["id"] == "create.fresh")
        for code in ("Unavailable", "DeadlineExceeded"):
            for name, invoke_at, duration, restart, paired, want in (
                ("inside legacy window", 505, 1, "ok", None, "PASS"),
                ("inside answered window", 505, 1, "ok", True, "PASS"),
                ("ends before kill", 498, 1, "ok", True, "FAIL"),
                ("starts before kill", 499, 7, "ok", True, "PASS"),
                ("ends at answer", 505, 15, "ok", True, "PASS"),
                ("ends after answer", 505, 20, "ok", True,
                 "PASS" if code == "DeadlineExceeded" else "FAIL"),
                ("ends during exit-clock slack", 505, 15.5, "ok", True,
                 "PASS" if code == "DeadlineExceeded" else "FAIL"),
                ("starts after answer", 525, 1, "ok", True, "FAIL"),
                ("restart refused", 505, 1, "refused", None, "FAIL"),
                ("unconfirmed answer", 505, 1, "ok", False, "FAIL"),
            ):
                with self.subTest(code=code, case=name):
                    r = Run()
                    r.table = {"rows": [create if row["id"] == "create.fresh" else row for row in TABLE["rows"]]}
                    restart_seq = r.master_fault(500, 510, 530, restart=restart)
                    if paired is not None:
                        r.obs("run_header", 0.02, {"master_answering_version": 1})
                    if paired:
                        r.answering(restart_seq, 520)
                        r.outage(restart_seq, 520, answering_mono_ns=r.base + 520 * S)
                    r.op("create", "v05", {}, "unknown", {"code": code}, invoke_at,
                         opname="VolumeCreate.MarkReady", row="create.fresh", dt=duration)
                    v = r.judge()
                    self.assertEqual(v["verdict"], want, text(v))
                    if want == "FAIL":
                        self.assertIn("create.fresh", text(v))

    def test_red_remote_unavailable_outside_a_master_fault_window_is_fail(self):
        r = Run()
        r.master_fault(2000, 2010, 2030)
        seq = r.op('create', 'v05', {}, 'unknown', {'code': 'remote_unavailable', 'detail': 'connection refused'}, 500,
                   opname='VolumeCreate.MarkReady', row='create.fresh')
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('create.fresh', text(v))
        self.assertIn('seq %d' % (seq + 1), text(v))
        self.assertIn('master-fault window', text(v))

    def test_green_remote_unavailable_inside_a_master_fault_window_is_inside(self):
        r = Run()
        r.master_fault(500, 510, 530)
        r.op('create', 'v05', {}, 'unknown', {'code': 'remote_unavailable', 'detail': 'connection refused'}, 505,
             opname='VolumeCreate.MarkReady', row='create.fresh')
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_remote_full_past_the_tolerance_is_outside(self):
        r = Run()
        r.op('write', 'v01', {'lba': 2}, 'refused', {'code': 'remote_full'}, 500, row='write.attached')
        r.op('write', 'v01', {'lba': 3}, 'refused', {'code': 'remote_full'}, 500 + 700, row='write.attached')
        v = r.judge()
        self.assertEqual(v['conditions']['V2']['rows']['fail'], 1, v['conditions']['V2'])


def snap(r, at, outcome, result, request='rq-1', volume='v02'):
    return r.op('snapshot', volume, {'request': request}, outcome, result, at, opname='SnapshotRemoval.Commit',
                row='snapshot.under_cap')


class V2CutStalled(unittest.TestCase):
    """cut_stalled is env only when the same request id settles it (R4);
    an env class with no stated bound is refused by the table check."""

    def test_green_cut_stalled_settled_by_the_same_request_is_inside(self):
        r = Run()
        snap(r, 500, 'unknown', {'code': 'cut_stalled'})
        snap(r, 530, 'ok', {})
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_cut_stalled_never_settled_is_unknown_naming_it(self):
        r = Run()
        snap(r, 500, 'unknown', {'code': 'cut_stalled'})
        snap(r, 530, 'ok', {}, request='rq-2')         # another request id does not settle it
        snap(r, 560, 'ok', {}, volume='v03')           # nor the same id on another volume
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('cut_stalled not settled by its request id', text(v))
        self.assertEqual(v['conditions']['V2']['rows']['fail'], 0)

    def test_red_an_ok_before_the_stall_does_not_settle_it(self):
        r = Run()
        snap(r, 470, 'ok', {})
        snap(r, 500, 'unknown', {'code': 'cut_stalled'})
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_red_a_row_with_an_unbounded_env_class_is_invalid(self):
        r = Run()
        r.table = {'rows': TABLE['rows'] + [{'id': 'odd.env', 'action': ['read'], 'expect': 'ok', 'codes': [],
                                              'env': ['disk_slow'], 'facts': []}]}
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V2']['status'], 'not met')
        self.assertIn('env class disk_slow has no bound', text(v))


class V2Facts(unittest.TestCase):
    def snap11(self, r):
        r.op('snapshot', 'v02', {}, 'refused', {'code': 'snapshot_limit'}, 500, opname='SnapshotRemoval.Commit',
             row='neg.eleventh_snapshot')

    def test_red_a_row_with_fact_retention_and_none_recorded_is_unknown_naming_the_fact(self):
        r = Run()
        self.snap11(r)
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('row neg.eleventh_snapshot: fact retention not recorded', text(v))
        self.assertEqual(v['conditions']['V2']['facts_missing'], {'retention': 1})

    def test_green_a_row_with_fact_retention_recorded_is_judged(self):
        r = Run()
        header(r, retention={'v02': 'off'})
        self.snap11(r)
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def outage(self, r, done_after, lease=True):
        if lease:
            header(r, workspace_ttl_ns=30 * S, workspace_max_clock_skew_ns=20 * S)
        r.master_fault(1000, 1060, 1090)
        return r.op('write', 'v01', {'lba': 7}, 'ok', {}, 1001, row='fault.outage_write', dt=done_after - 1001)

    def test_red_an_outage_write_ok_past_its_lease_is_fail(self):
        r = Run()
        seq = self.outage(r, 1000 + 20 + 2 + 1)   # H = min(30, 30 - 20/2) = 20 s, slack 2 s
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('fault.outage_write', text(v))
        self.assertIn('seq %d' % (seq + 1), text(v))
        self.assertIn('lease', text(v))

    def test_green_an_outage_write_ok_inside_its_lease_passes(self):
        r = Run()
        self.outage(r, 1000 + 20 + 1)
        v = r.judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_an_outage_write_with_no_lease_recorded_is_unknown(self):
        r = Run()
        self.outage(r, 1000 + 25, lease=False)
        v = r.judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('row fault.outage_write: fact lease not recorded', text(v))


class V2Precedence(unittest.TestCase):
    def bad_answer(self, r):
        r.op('delete', 'v02', {}, 'refused', {'code': 'target_live'}, 500, opname='MoveAdmission.DelMark', row='neg.delete_attached')

    def test_invalid_outranks_a_v2_row_fail_and_keeps_its_finding(self):
        r = Run()
        self.bad_answer(r)
        r.rcs['teardown-umount'] = '1'
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertTrue(any(f.startswith('V2') for f in v['product_findings']), v['product_findings'])

    def test_a_safety_fail_outranks_a_rows_defect(self):
        r = Run()
        r.op('delete', 'v02', {}, 'ok', {}, 500, opname='MoveAdmission.DelMark', row='delete.nowhere')
        r.checks['DUR'] = dict(DUR_FAIL)
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('V2', text(v))

    def test_a_v2_row_fail_outranks_unknown(self):
        r = Run()
        self.bad_answer(r)
        r.drop(1000, 1360)
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))


class Precedence(unittest.TestCase):
    def test_invalid_outranks_an_answer_class_fail_and_keeps_the_findings(self):
        r = Run()
        r.rcs['teardown-umount'] = '1'
        r.checks['C0'] = dict(C0_FAIL)
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertTrue(any('outcome unknown' in f for f in v['product_findings']), v['product_findings'])

    def test_fail_outranks_unknown(self):
        r = Run()
        r.drop(1000, 1360)
        r.checks['C1'] = {'verdict': 'FAIL', 'findings': ['lost write v01 lba 1'], 'judged': 5, 'kinds': ['violation'], 'fail_kind': 'violation'}
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertEqual(v['conditions']['V1']['status'], 'not met')


def store_stop(r, at):
    """The generator's store-capacity stop at `at` seconds (gen_stop and its
    coverage's end)."""
    r.obs('gen_stop', at, {'after_op': int(at // 60), 'why': 'store capacity'}, client='gen')
    for x in r.recs:
        if x.get('verb') == 'gen_coverage':
            x['result']['ended'] = 'store capacity'


def full(r, at):
    """A product answer remote_full (the chunk store has no space) at `at`."""
    r.op('snapshot', 'v02', {}, 'refused', {'code': 'remote_full', 'detail': 'remote_full: the chunk store has no space'}, at,
         opname='SnapshotRemoval.Commit')


DUR_FAIL = {'verdict': 'FAIL', 'findings': ['acknowledged write lost: v01 lba 1'], 'judged': 5, 'kinds': ['violation'],
            'fail_kind': 'violation'}
C0_FAIL = {'verdict': 'FAIL', 'findings': ['outcome unknown: snapshot v02'], 'judged': 5, 'kinds': ['violation'],
           'fail_kind': 'violation'}


class SafetyOutranksInvalid(unittest.TestCase):
    def test_the_safety_set_is_named(self):
        self.assertEqual(set(sv.SAFETY_CHECKERS), {'DUR', 'VF', 'C1'})

    def test_red_a_budget_stop_does_not_excuse_a_lost_acknowledged_write(self):
        r = Run()
        store_stop(r, 1800)
        r.checks['DUR'] = dict(DUR_FAIL)
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertEqual(v['conditions']['V3']['status'], 'not met')
        self.assertIn('DUR', text(v))
        self.assertIn('store capacity', text(v))
        self.assertTrue(any(x.startswith('FAIL') and 'V3' in x for x in v['reasons']), v['reasons'])

    def test_red_a_leftover_does_not_excuse_a_safety_violation(self):
        r = Run()
        r.rcs['start-preflight'] = '2'
        r.checks['C1'] = {'verdict': 'FAIL', 'findings': ['lost write v01 lba 1'], 'judged': 5, 'kinds': ['violation'], 'fail_kind': 'violation'}
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('V4', text(v))

    def test_green_a_budget_stop_still_outranks_an_answer_class_violation(self):
        r = Run()
        store_stop(r, 1800)
        r.checks['C0'] = dict(C0_FAIL)
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertTrue(any('outcome unknown' in f for f in v['product_findings']), v['product_findings'])


class FullTolerance(unittest.TestCase):
    def test_the_tolerance_is_named(self):
        self.assertEqual(sv.FULL_TOLERANCE_S, 600)

    def test_green_a_store_stop_within_10_min_of_remote_full_meets_the_tolerance(self):
        r = Run()
        full(r, 1000)
        store_stop(r, 1000 + 540)
        r.drop(1000 + 541, 2 * H, lambda x: x.get('kind') in ('invoke', 'complete'))
        v = r.judge()
        ft = v['conditions']['V3']['full_tolerance']
        self.assertEqual(ft['status'], 'met', ft)
        self.assertNotIn('longer than the filer can tolerate', text(v))
        self.assertEqual(v['conditions']['V5']['excluded_after_full'], 0)

    def test_red_remote_full_and_15_min_more_without_a_stop_is_invalid(self):
        r = Run()
        full(r, 1000)
        for k in range(5):  # timeouts 11..15 min after the first remote_full
            r.op('snapshot', 'v02', {}, 'unknown', {'detail': 'timeout after 90s'}, 1000 + 660 + 60 * k + 5,
                 opname='SnapshotRemoval.Commit')
        r.op('snapshot', 'v02', {}, 'unknown', {'detail': 'timeout after 90s'}, 1000 + 300, opname='SnapshotRemoval.Commit')
        v = r.judge(untyped_share=0.5)
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V3']['status'], 'not met')
        self.assertIn('store full longer than the filer can tolerate', text(v))
        v5 = v['conditions']['V5']
        self.assertEqual(v5['excluded_after_full'], 5, v5)
        self.assertEqual(v5['terminal'], 2, v5)   # the remote_full answer and the timeout at +5 min
        self.assertEqual(v5['untyped'], 1, v5)
        self.assertEqual(v5['status'], 'met', v5)

    def test_green_no_remote_full_is_unchanged(self):
        v = Run().judge()
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V3']['full_tolerance']['status'], 'not exercised')
        self.assertEqual(v['conditions']['V5']['excluded_after_full'], 0)


class CLI(unittest.TestCase):
    def test_exit_status_is_0_only_on_pass(self):
        r = Run()
        r.rcs['teardown-umount'] = '1'
        d = tempfile.mkdtemp(prefix='soakv-cli-')
        try:
            hist = os.path.join(d, 'h.jsonl')
            with open(hist, 'w', encoding='utf-8') as fh:
                for x in r.recs:
                    fh.write(json.dumps(x) + '\n')
            checks = os.path.join(d, 'c.json')
            with open(checks, 'w', encoding='utf-8') as fh:
                json.dump(r.checks, fh)
            rc1 = os.path.join(d, 'u.rc')
            with open(rc1, 'w', encoding='utf-8') as fh:
                fh.write('1\n')
            out = os.path.join(d, 'v.json')
            code = sv.main([hist, '--checks', checks, '--checkers', CHECKERS, '--window', str(r.window), '--gap-limit', '300',
                            '--untyped-share', '0.05', '--teardown-rc', rc1, '--sampler-streams', ' '.join(KINDS),
                            '--session-volume', 'sv', '--json', out])
            self.assertEqual(code, 1)
            with open(out, encoding='utf-8') as fh:
                self.assertEqual(json.load(fh)['verdict'], 'INVALID')
        finally:
            shutil.rmtree(d)


# The 1 h smoke row (soak-24h.yaml rg_short): RG runs and must answer
# UNKNOWN only because every series' span after the warm-up is below
# RG_MIN_SPAN_H; RG leaves the row's deciding set and the row says it is not
# judgeable at 1 h. RG_NAMES are the product reader's series names
# (product_block.py RESOURCE_SERIES).
RG_NAMES = ('rss', 'heap_inuse', 'fds', 'threads', 'wal', 'objects')


HOLDER_OWNER = 'blockvolume-h1 pid 11 start 22'  # _rg_owner: a holder's name and its lifetime (pid, start)
RUN_SERIES = tuple((n, HOLDER_OWNER) for n in ('rss', 'heap_inuse', 'fds', 'threads', 'wal')) + (('objects', 'v01'),)


def rg_1h(series=RUN_SERIES, span=0.0, points=0, extra_coverage=(), unread=0, drop_names=(), **cov):
    """RG's answer for a 1 h run, in history_check.py's shape: every series
    noted not judged (its span after the 1 h warm-up below 2 h), one coverage
    finding per series name with no judged series. drop_names removes a
    name whole: its coverage entry, its finding and its notes."""
    notes, cov_f, coverage = [], [], {}
    for n, o in series:
        if n in drop_names:
            continue
        notes.append('%s %s: %d sample(s) over %.1f h after its 1 h warm-up: fewer than RG judges (8 over 2 h): not judged'
                     % (n, o, points, span))
        coverage.setdefault(n, {'judged': 0, 'owners': [], 'not_judged': 0})['not_judged'] += 1
    for n in RG_NAMES:
        if n in drop_names:
            continue
        coverage.setdefault(n, {'judged': 0, 'owners': [], 'not_judged': 0})
        cov_f.append('no %s series with enough samples to judge: RG never PASSes on too few samples' % n)
    cov_f += list(extra_coverage)
    owners = sorted({o for n, o in series if o != 'v01'})
    coverage.update({'not_covered': {}, 'reported': {}, 'load': {}, 'store_cap': {'judged': 60, 'owners': owners},
                     'capped': [], 'uncovered': [],
                     'unread': {o: {'rss': {'whole': {'unread': unread, 'active': 60, 'fraction': unread / 60.0}}} for o in owners}})
    coverage.update(cov)
    return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': cov_f + notes,
            'kinds': ['coverage'] * len(cov_f) + ['note'] * len(notes), 'coverage': coverage}


def with_values(r):
    """The seeded run's samples carrying the values RG reads (product_block.py
    RESOURCE_SERIES): one holder lifetime (pid 11, start 22) and volume v01."""
    for x in r.recs:
        if x.get('verb') != 'resource_sample':
            continue
        res = x['result']
        if res.get('kind') == 'holder':
            res.update(pid=11, start='22', volume='v01', rss_bytes=50 << 20, heap_inuse_bytes=10 << 20, fds=20, threads=12,
                       wal_retained_lsns=5, store_allocated_bytes=4096, store_apparent_bytes=4096, store_block_bytes=4096)
        elif res.get('kind') == 'volume':
            res.update(volume='v01', objects=100)
    return r


def rg_bounded(r, late_s=3600, card_bound=None):
    """Give the run the generator's RG manifest (late_start_ns, late_s after
    its first step) and the checkers' RG bounded there (history_check.py
    --rg-until's rg_until); card_bound: the bound the receipt claims
    instead. Returns the bound the manifest names."""
    cov = [x for x in r.recs if x.get('verb') == 'gen_coverage']
    cov[0]['result'] = dict(cov[0]['result'], notes=['RG manifest: ' + json.dumps({'late_start_ns': late_s * S})])
    origin = min(x['mono_ns'] for x in r.recs if x.get('verb') == 'gen_step')
    bound = origin + late_s * S
    run_end = max(x['mono_ns'] for x in r.recs)
    got = bound if card_bound is None else card_bound
    r.checks['RG'] = dict(r.checks['RG'], rg_until={
        'bound_ns': got, 'run_end_ns': run_end, 'from': "the generator's RG manifest (late_start_ns)",
        'not_judged': 'late window NOT judged by RG: mono_ns %d to the run end %d' % (got, run_end)})
    return bound


class RgUntilDeclared(unittest.TestCase):
    """The card declares RG bounded at the late window's start (--rg-until):
    the checkers' RG must carry exactly the bound the card names on this
    history (late: the generator's RG manifest, read here from the history
    itself), and the verdict names the late window not judged. An RG bounded
    without the card's word, the card's bound missing from the checkers' RG,
    or a bound other than the card's, fails RG."""

    def test_green_a_declared_bound_passes_and_names_the_gap(self):
        r = Run()
        rg_bounded(r)
        v = r.judge(rg_until='late')
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertIn('NOT judged', v['checker_set']['reported_not_judged']['RG'])
        self.assertTrue(any('NOT judged' in x for x in v['reasons']), text(v))

    def test_green_a_numeric_card_bound_that_matches_passes(self):
        r = Run()
        bound = rg_bounded(r)
        v = r.judge(rg_until=str(bound))
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_red_the_card_bound_missing_from_the_checkers_rg_fails(self):
        v = Run().judge(rg_until='late')
        self.assertNotEqual(v['verdict'], 'PASS', text(v))
        self.assertTrue(any('--rg-until' in x for x in v['reasons']), text(v))

    def test_red_an_rg_bounded_without_the_cards_word_fails(self):
        r = Run()
        rg_bounded(r)
        v = r.judge()
        self.assertNotEqual(v['verdict'], 'PASS', text(v))
        self.assertTrue(any('--rg-until' in x for x in v['reasons']), text(v))

    def test_red_a_numeric_card_bound_the_receipt_does_not_carry_fails(self):
        r = Run()
        rg_bounded(r)
        v = r.judge(rg_until='123')
        self.assertNotEqual(v['verdict'], 'PASS', text(v))
        self.assertTrue(any('--rg-until' in x and '123' in x for x in v['reasons']), text(v))

    def test_red_late_with_a_receipt_bound_other_than_the_manifests_fails(self):
        r = Run()
        bound = rg_bounded(r, card_bound=None)
        r.checks['RG']['rg_until']['bound_ns'] = bound + 3600 * S
        v = r.judge(rg_until='late')
        self.assertNotEqual(v['verdict'], 'PASS', text(v))

    def test_red_late_on_a_history_without_a_manifest_fails(self):
        r = Run()
        rg_bounded(r)
        for x in r.recs:
            if x.get('verb') == 'gen_coverage':
                x['result'].pop('notes', None)
        v = r.judge(rg_until='late')
        self.assertNotEqual(v['verdict'], 'PASS', text(v))

    def test_red_a_card_bound_that_is_not_a_time_fails(self):
        r = Run()
        rg_bounded(r)
        v = r.judge(rg_until='soon')
        self.assertNotEqual(v['verdict'], 'PASS', text(v))


class RgShortRow(unittest.TestCase):
    """Smoke row 9 (the 1 h soak): RG reported, never deciding, never PASS."""

    def run1h(self, rg=None):
        r = with_values(Run(window=H))
        if rg is None:
            del r.checks['RG']
        else:
            r.checks['RG'] = rg
        return r

    def test_green_the_1h_row_passes_with_rg_not_judgeable(self):
        v = self.run1h(rg_1h()).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertIn(sv.RG_SHORT_LINE, v['reasons'])
        self.assertEqual(sv.RG_SHORT_LINE, 'RG: not judgeable at 1 h (by design; judged in soak 4)')
        self.assertNotEqual(v['checkers']['RG'], 'PASS')
        self.assertEqual(v['rg_short']['accepted'], True)
        self.assertIs(v['rg_short']['growth_evidence'], False)

    def test_red_without_the_flag_the_1h_row_stays_unknown(self):
        v = self.run1h(rg_1h()).judge()
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_red_rg_missing_from_the_checks_fails_the_rehearsal(self):
        v = self.run1h(None).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('RG', text(v))

    def test_red_rg_capped_fails_the_rehearsal(self):
        rg = rg_1h(extra_coverage=['capped: no resource_sampling_end record: the sampler did not end its run (a cap cut it)'],
                   capped=['no resource_sampling_end record: the sampler did not end its run (a cap cut it)'])
        v = self.run1h(rg).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_red_a_missing_series_fails_the_rehearsal(self):
        v = self.run1h(rg_1h(series=RUN_SERIES[:5], objects={'judged': 0, 'owners': [], 'not_judged': 0})).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('objects', text(v))

    def test_red_a_series_short_on_points_not_span_fails_the_rehearsal(self):
        v = self.run1h(rg_1h(span=2.5, points=3)).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_red_an_unread_value_fails_the_rehearsal(self):
        v = self.run1h(rg_1h(unread=2)).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_red_an_uncovered_owner_fails_the_rehearsal(self):
        rg = rg_1h(extra_coverage=['blockvolume-h2: rss unread in 40 of 60 active samples'], uncovered=['blockvolume-h2'])
        v = self.run1h(rg).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_red_no_resource_sample_fails_the_rehearsal(self):
        rg = {'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['no resource sample in the history: RG not exercised'],
              'kinds': ['coverage'], 'coverage': {}}
        v = self.run1h(rg).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_red_rg_fail_fails_the_row(self):
        rg = rg_1h()
        rg.update(verdict='FAIL', fail_kind='violation', findings=['blockvolume-h1: the store file allocated beyond its size'] + rg['findings'],
                  kinds=['violation'] + rg['kinds'])
        v = self.run1h(rg).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_red_rg_pass_is_not_a_1h_answer(self):
        v = self.run1h({'verdict': 'PASS', 'judged': 6, 'findings': [], 'kinds': [], 'coverage': {}}).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_mutant_rg_unknown_for_another_reason_with_all_else_green_is_not_a_pass(self):
        # Every other line green; RG UNKNOWN for a reason other than the span.
        rg = rg_1h(extra_coverage=['no sample holds both store_allocated_bytes and store_apparent_bytes: the store cap not judged'])
        v = self.run1h(rg).judge(rg_short=True)
        self.assertNotEqual(v['verdict'], 'PASS', text(v))

    def test_red_a_whole_series_name_removed_from_the_report_fails_the_rehearsal(self):
        # The objects entry, its finding and its note all gone: the run's
        # samples still owe that series.
        v = self.run1h(rg_1h(drop_names=('objects',))).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('objects', text(v))

    def test_mutant_a_duplicated_note_cannot_stand_for_a_missing_series(self):
        # The objects note replaced by a second rss note: the count still
        # matches, the series do not.
        rg = rg_1h()
        i = next(i for i, x in enumerate(rg['findings']) if x.startswith('objects v01:'))
        rg['findings'][i] = next(x for x in rg['findings'] if x.startswith('rss '))
        v = self.run1h(rg).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_mutant_a_note_for_another_owner_cannot_stand_for_the_runs(self):
        rg = rg_1h(series=RUN_SERIES[:5] + (('objects', 'v02'),))
        v = self.run1h(rg).judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_red_a_long_recorded_run_with_a_short_window_is_refused(self):
        # 3 h of samples submitted with the 1 h window: RG could judge it.
        r = with_values(Run(window=3 * H))
        r.window = H
        r.checks['RG'] = rg_1h()
        with self.assertRaises(ValueError):
            r.judge(rg_short=True)

    def test_mutant_the_recorded_span_just_under_the_cutoff_is_judged(self):
        # Samples over 2 h 59 min with a 1 h window: still below what RG
        # needs; the row is judged (its V1 then reads its own window).
        r = with_values(Run(window=3 * H - 60))
        r.window = H
        r.checks['RG'] = rg_1h()
        v = r.judge(rg_short=True)
        self.assertLess(v['rg_short']['recorded_extent_seconds'], 3 * H)
        self.assertGreaterEqual(v['rg_short']['recorded_extent_seconds'], 3 * H - 60)

    def test_cli_refuses_a_long_recorded_run_with_a_short_window(self):
        r = with_values(Run(window=3 * H))
        d = tempfile.mkdtemp(prefix='soakv-cli-')
        try:
            hist = os.path.join(d, 'h.jsonl')
            with open(hist, 'w', encoding='utf-8') as fh:
                for x in r.recs:
                    fh.write(json.dumps(x) + chr(10))
            checks = os.path.join(d, 'c.json')
            with open(checks, 'w', encoding='utf-8') as fh:
                json.dump(dict(r.checks, RG=rg_1h()), fh)
            code = sv.main([hist, '--checks', checks, '--checkers', CHECKERS, '--window', '3600', '--gap-limit', '300',
                            '--untyped-share', '0.05', '--sampler-streams', ' '.join(KINDS), '--session-volume', 'sv', '--rg-short'])
            self.assertEqual(code, 2)
        finally:
            shutil.rmtree(d)

    def test_red_a_3h_sampler_window_with_normal_edge_gaps_is_refused(self):
        # The sampler starts at 0 and ends after 3 h; its first read at 1 min
        # and its last at 2 h 59 min (first..last under 3 h): a recorded 3 h
        # run, refused whatever --window says.
        r = with_values(Run(window=3 * H))
        r.drop(0, 1, lambda x: x.get('verb') == 'resource_sample')
        r.drop(3 * H, 3 * H + 1, lambda x: x.get('verb') == 'resource_sample')
        r.window = H
        r.checks['RG'] = rg_1h()
        with self.assertRaises(ValueError):
            r.judge(rg_short=True)

    def test_mutant_a_sampler_window_under_3h_is_judged(self):
        r = with_values(Run(window=3 * H - 120))
        r.window = H
        r.checks['RG'] = rg_1h()
        v = r.judge(rg_short=True)
        self.assertLess(v['rg_short']['recorded_extent_seconds'], 3 * H)

    def test_red_a_required_metric_with_no_series_in_the_run_fails_the_row(self):
        # No sample carries objects; RG gives its usual no-series finding,
        # not_judged 0 and no note: missing coverage, never a short span.
        r = with_values(Run(window=H))
        for x in r.recs:
            if x.get('verb') == 'resource_sample':
                x['result'].pop('objects', None)
        r.checks['RG'] = rg_1h(series=RUN_SERIES[:5])
        v = r.judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('objects', text(v))

    def test_mutant_one_holder_metric_with_no_series_fails_the_row(self):
        r = with_values(Run(window=H))
        for x in r.recs:
            if x.get('verb') == 'resource_sample':
                x['result'].pop('wal_retained_lsns', None)
        r.checks['RG'] = rg_1h(series=tuple(k for k in RUN_SERIES if k[0] != 'wal'))
        v = r.judge(rg_short=True)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('wal', text(v))

    def test_red_the_flag_is_refused_on_a_window_rg_can_judge(self):
        with self.assertRaises(ValueError):
            Run(window=3 * H).judge(rg_short=True)

    def test_the_other_checkers_still_decide(self):
        r = self.run1h(rg_1h())
        r.checks['MO'] = {'verdict': 'FAIL', 'findings': ['MO not exercised'], 'judged': 0, 'kinds': ['coverage'], 'fail_kind': 'coverage'}
        v = r.judge(rg_short=True)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_the_rg_list_need_not_name_rg_but_rg_must_still_run(self):
        v = self.run1h(rg_1h()).judge(rg_short=True, checkers='C0,C1,C2,C3,C5,C6,C7,DUR,MO')
        self.assertEqual(v['verdict'], 'PASS', text(v))

    def test_cli_refuses_the_flag_on_a_24h_window(self):
        r = Run(window=H)
        d = tempfile.mkdtemp(prefix='soakv-cli-')
        try:
            hist = os.path.join(d, 'h.jsonl')
            with open(hist, 'w', encoding='utf-8') as fh:
                for x in r.recs:
                    fh.write(json.dumps(x) + '\n')
            checks = os.path.join(d, 'c.json')
            with open(checks, 'w', encoding='utf-8') as fh:
                json.dump(r.checks, fh)
            code = sv.main([hist, '--checks', checks, '--checkers', CHECKERS, '--window', '86400', '--gap-limit', '300',
                            '--untyped-share', '0.05', '--sampler-streams', ' '.join(KINDS), '--session-volume', 'sv', '--rg-short'])
            self.assertEqual(code, 2)
        finally:
            shutil.rmtree(d)

    def test_green_history_checks_own_1h_answer_is_accepted(self):
        # RG's real answer on a 1 h series (history_check.py with the
        # product reader), not a hand-written one: the parser takes it.
        import subprocess
        here = os.path.dirname(os.path.abspath(__file__))
        d = tempfile.mkdtemp(prefix='soakv-rg-')
        try:
            recs, base = [], 100 * S

            def add(r, t):
                recs.append(dict(r, seq=len(recs) + 1, mono_ns=base + int(t * S)))
            add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sampling_start',
                 'result': {'interval_seconds': 60, 'start_token': 't1'}}, 0)
            for i in range(61):
                add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sample', 'volume': 'v01',
                     'result': {'kind': 'holder', 'state': 'active', 'holder': 'blockvolume-h1', 'server': 'h1', 'pid': 11,
                                'start': '22', 'volume': 'v01', 'rss_bytes': 50 << 20, 'heap_inuse_bytes': 10 << 20, 'fds': 20,
                                'threads': 12, 'wal_retained_lsns': 5, 'store_allocated_bytes': 4096,
                                'store_apparent_bytes': 4096, 'store_block_bytes': 4096, 'tick': i + 1}}, i * 60)
                add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sample', 'volume': 'v01',
                     'result': {'kind': 'volume', 'state': 'active', 'volume': 'v01', 'objects': 100, 'tick': i + 1}}, i * 60 + 0.1)
            add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sampling_end',
                 'result': {'stopped_by': 'until', 'samples': 122, 'start_token': 't1'}}, 3700)
            add({'kind': 'end', 'result': {'open_invocations': 0}}, 3701)
            hist, out = os.path.join(d, 'h.jsonl'), os.path.join(d, 'c.json')
            with open(hist, 'w', encoding='utf-8') as fh:
                fh.write(''.join(json.dumps(r) + chr(10) for r in recs))
            subprocess.run([sys.executable, '-I', os.path.join(here, 'history_check.py'), hist, '--json', out, '--product',
                            os.path.join(here, '..', 'packs', 'v3block', 'product'), '--checkers', 'RG'],
                           capture_output=True, check=False)
            with open(out, encoding='utf-8') as fh:
                self.assertEqual(json.load(fh)['RG']['verdict'], 'UNKNOWN')
            names, series, span = sv.rg_run_series(hist)
            self.assertEqual(len(series), 6)
            ok, why = sv.judge_rg_short(out, names, series)
            self.assertTrue(ok, why)
        finally:
            shutil.rmtree(d)

    def test_the_scenario_passes_the_flag_only_when_asked(self):
        y = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', 'scenarios', 'v3block', 'soak-24h.yaml')
        with open(y, encoding='utf-8') as fh:
            s = fh.read()
        self.assertIn('  rg_short: ""\n', s)
        self.assertIn('env.RG_SHORT: "{{ rg_short }}"', s)
        self.assertIn('$([ "$RG_SHORT" = true ] && echo --rg-short)', s)
        self.assertIn('checkers: "C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG"', s)


class TestTypedNegativeAnswers(unittest.TestCase):
    def test_unknown_requires_the_declared_code(self):
        row = {'expect': 'unknown', 'codes': ['restore_source_not_own']}
        accepted, _ = sv.judge_answer(None, row, 'unknown', 'restore_source_not_own', None, None, None)
        wrong_code, _ = sv.judge_answer(None, row, 'unknown', 'internal', None, None, None)
        self.assertEqual(accepted, 'inside')
        self.assertEqual(wrong_code, 'fail')


if __name__ == '__main__':
    unittest.main()


def session_stream(r, plan_h=24, interval=30, bound=60, stop_h=None, cap_from_h=None, gap_from=None, gap_s=None,
                   recorded=True, stopped_by='planned duration', every_nth_in_flight=40, end=True):
    """A session in mode every on r's clock: its first record
    (session_isolation, with its recorded cycle bound unless recorded is
    false), its first step at 1 s, a tick each interval to the plan's end:
    an ok checkpoint_cycle, a tick skipped in flight every
    every_nth_in_flight-th, the snapshot cap from cap_from_h on, nothing
    after stop_h (the session stopped), no ok in (gap_from, gap_from +
    gap_s). session_end rewritten with the session's fields."""
    first = {'network': 'isolated', 'outcome': 'ok', 'checkpoint': 'every', 'interval_seconds': interval,
             'plan_seconds': plan_h * H}
    if recorded:
        first['cycle_bound_seconds'] = bound
    r.obs('session_isolation', 0.5, first)
    r.obs('session_step', 1, {'kind': 'step', 'step': 'clone'})
    k = 0
    while True:
        k += 1
        t = 1 + k * interval
        if t > 1 + plan_h * H or (stop_h is not None and t > stop_h * H):
            break
        if cap_from_h is not None and t >= cap_from_h * H:
            r.obs('checkpoint_skipped', t, {'every': k, 'reason': 'snapshot cap', 'interval_seconds': interval})
        elif every_nth_in_flight and k % every_nth_in_flight == 0:
            r.obs('checkpoint_skipped', t, {'every': k, 'reason': 'in flight', 'interval_seconds': interval})
        elif gap_from is not None and gap_from < t < gap_from + gap_s:
            continue
        else:
            r.obs('checkpoint_cycle', t + 5, {'name': 'cp%d' % k, 'trigger': 'every', 'every': k, 'outcome': 'ok'})
    for x in list(r.recs):
        if x.get('verb') == 'session_end':
            if not end:
                r.recs.remove(x)
                continue
            res = {'outcome': 'ok', 'stopped_by': stopped_by, 'checkpoint': 'every', 'interval_seconds': interval,
                   'plan_seconds': plan_h * H, 'plan_slack_seconds': 600}
            res['cycle_bound_seconds'] = bound if recorded else None
            x['result'] = res
    return r


NO_COVERAGE = {'status': None, 'findings': [], 'reported': {}}


class CheckpointCoverage(unittest.TestCase):
    """The session's checkpoint coverage (mode every): an ok checkpoint is a
    checkpoint_cycle whose outcome is ok; G is the session's recorded cycle
    bound plus one interval. FAIL on a span longer than G with no ok
    checkpoint (first step to first, between two, last to the plan's end),
    on the snapshot cap skipped on more than two consecutive ticks, or on a
    stop other than the planned duration; UNKNOWN without the recorded
    bound or without session_end."""

    def run24(self, **kw):
        return session_stream(Run(window=24 * H + 120, interval=600), **kw)

    def judge(self, r):
        return r.judge(gap=900)

    def test_green_a_healthy_stream_at_117_an_hour_passes(self):
        v = self.judge(self.run24())
        cov = v.get('checkpoint_coverage', NO_COVERAGE)
        self.assertEqual(cov['status'], 'PASS', cov)
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(cov['reported']['ok_per_hour']['median'], 117, cov['reported'])
        self.assertEqual(cov['reported']['covered_share'], 1.0, cov['reported'])
        self.assertEqual(cov['reported']['skips_by_reason'], {'in flight': 72}, cov['reported'])

    def test_red_a_session_that_ends_at_1_2_h_of_24_fails(self):
        # Soak 4a: the session stopped at hour 1.2.
        v = self.judge(self.run24(stop_h=1.2, stopped_by='unknown'))
        cov = v.get('checkpoint_coverage', NO_COVERAGE)
        self.assertEqual(cov['status'], 'FAIL', cov)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertEqual(round(cov['reported']['covered_share'], 2), 0.05, cov['reported'])
        self.assertEqual(cov['reported']['ok_per_hour']['least'], 0, cov['reported'])
        joined = ' '.join(cov['findings'])
        self.assertIn('stopped_by', joined)
        self.assertIn('no ok checkpoint', joined)

    def test_red_a_stream_stopped_at_the_cap_at_hour_18_7_fails(self):
        # Soak 3: every checkpoint skipped for the snapshot cap from 18.7 h.
        v = self.judge(self.run24(cap_from_h=18.7))
        cov = v.get('checkpoint_coverage', NO_COVERAGE)
        self.assertEqual(cov['status'], 'FAIL', cov)
        joined = ' '.join(cov['findings'])
        self.assertIn('snapshot cap', joined)
        self.assertIn('no ok checkpoint', joined)
        self.assertEqual(round(cov['reported']['covered_share'], 2), 0.78, cov['reported'])

    def test_red_one_gap_of_g_plus_a_minute_fails(self):
        # G = 60 + 30 = 90 s; ticks at 1 + 30k: no ok strictly between
        # the ok at tick 300 (9001 s) and 9001 + 150.
        v = self.judge(self.run24(gap_from=9001, gap_s=150))
        cov = v.get('checkpoint_coverage', NO_COVERAGE)
        self.assertEqual(cov['status'], 'FAIL', cov)
        self.assertIn('150 s', ' '.join(cov['findings']))

    def test_two_cap_skips_in_a_row_are_inside(self):
        r = self.run24()
        caps = 0
        for x in r.recs:
            if x.get('verb') == 'checkpoint_cycle' and x['result']['every'] in (500, 501):
                x['verb'] = 'checkpoint_skipped'
                x['result'] = {'every': x['result']['every'], 'reason': 'snapshot cap'}
                caps += 1
        self.assertEqual(caps, 2)
        v = self.judge(r)
        self.assertEqual(v.get('checkpoint_coverage', NO_COVERAGE)['status'], 'PASS', v.get('checkpoint_coverage', NO_COVERAGE))

    def test_without_the_recorded_bound_it_is_unknown(self):
        v = self.judge(self.run24(recorded=False))
        cov = v.get('checkpoint_coverage', NO_COVERAGE)
        self.assertEqual(cov['status'], 'UNKNOWN', cov)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))
        self.assertIn('cycle_bound_seconds', ' '.join(cov['findings']))

    def test_without_session_end_it_is_unknown(self):
        v = self.judge(self.run24(end=False))
        self.assertEqual(v.get('checkpoint_coverage', NO_COVERAGE)['status'], 'UNKNOWN', v.get('checkpoint_coverage', NO_COVERAGE))

    def test_a_session_not_in_mode_every_is_not_judged_here(self):
        v = Run().judge()
        self.assertEqual(v.get('checkpoint_coverage', NO_COVERAGE)['status'], 'not judged', v.get('checkpoint_coverage', NO_COVERAGE))
        self.assertEqual(v['verdict'], 'PASS', text(v))


COMMIT = '0123456789abcdef0123456789abcdef01234567'


class CheckpointCoverageWithoutTheField(unittest.TestCase):
    """The definite failures need no G and are judged first (FAIL beats
    UNKNOWN); a history recorded before cycle_bound_seconds existed is
    judged only on an explicit supplied bound, printed with its commit."""

    def run24(self, **kw):
        return session_stream(Run(window=24 * H + 120, interval=600), recorded=False, **kw)

    def test_red_no_bound_and_the_cap_run_fails(self):
        v = self.run24(cap_from_h=18.7).judge(gap=900)
        cov = v.get('checkpoint_coverage', NO_COVERAGE)
        self.assertEqual(cov['status'], 'FAIL', cov)
        self.assertIn('snapshot cap', ' '.join(cov['findings']))
        self.assertIn('cycle_bound_seconds', ' '.join(cov['findings']))  # the spans not judged, said

    def test_red_no_bound_and_an_early_stop_fails(self):
        v = self.run24(stop_h=1.2, stopped_by='unknown').judge(gap=900)
        cov = v.get('checkpoint_coverage', NO_COVERAGE)
        self.assertEqual(cov['status'], 'FAIL', cov)
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_red_no_field_with_the_supplied_bound_is_judged(self):
        v = self.run24().judge(gap=900, ck_cycle_bound=(60, COMMIT))
        cov = v.get('checkpoint_coverage', NO_COVERAGE)
        self.assertEqual(cov['status'], 'PASS', cov)
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(cov['reported'].get('cycle_bound'), {'seconds': 60, 'source': 'supplied', 'commit': COMMIT},
                         cov['reported'])
        self.assertIn('supplied', text(v))
        self.assertIn(COMMIT, text(v))
        # The same bound supplied, a gap of G plus a minute: FAIL.
        v = self.run24(gap_from=9001, gap_s=150).judge(gap=900, ck_cycle_bound=(60, COMMIT))
        self.assertEqual(v.get('checkpoint_coverage', NO_COVERAGE)['status'], 'FAIL')

    def test_no_field_and_no_argument_stays_unknown(self):
        v = self.run24().judge(gap=900)
        self.assertEqual(v.get('checkpoint_coverage', NO_COVERAGE)['status'], 'UNKNOWN')

    def test_a_recorded_bound_wins_over_a_supplied_one(self):
        r = session_stream(Run(window=24 * H + 120, interval=600))
        v = r.judge(gap=900, ck_cycle_bound=(999, COMMIT))
        rep = v.get('checkpoint_coverage', NO_COVERAGE)['reported']
        self.assertEqual(rep.get('cycle_bound'), {'seconds': 60, 'source': 'recorded'}, rep)

    def test_the_cli_refuses_a_bound_without_its_commit(self):
        r = self.run24()
        for extra in (['--session-cycle-bound', '60'], ['--session-cycle-bound', '60', '--session-cycle-bound-commit', 'abc'],
                      ['--session-cycle-bound-commit', COMMIT]):
            with self.assertRaises((SystemExit, FileNotFoundError, ValueError), msg=extra):
                r.cli(gap=900, extra=extra)
        out = r.cli(gap=900, extra=['--session-cycle-bound', '60', '--session-cycle-bound-commit', COMMIT])
        self.assertEqual(out['checkpoint_coverage']['status'], 'PASS', out['checkpoint_coverage'])
