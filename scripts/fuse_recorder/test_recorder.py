"""The recorder against the checker's own reader, on a plain directory
("fake": no weed, every mount is the directory, faults run `true`).

- conformance: every row's driver writes a history checkers/fuse_mounts.py
  reads, and on a local file system each row gets the verdict a single
  coherent file system must give (FC2, FC7 FAIL: no compare-and-set on a
  local close);
- interrupt every step: the run stopped at each record still ends with
  its end record and reads;
- the deadline, a failing fault command and a malformed agent command.
"""
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.join(HERE, '..', '..', 'checkers'))
LINUX = sys.platform.startswith('linux')
if LINUX:
    import recorder as rc  # noqa: E402
    import scenarios as sc  # noqa: E402
import fuse_mounts as fm  # noqa: E402

FAST = {'reps': {'FC1': 2, 'FC2': 2, 'FC3': 2, 'FC4': 1, 'FC5': 1, 'FC6': 2, 'FC7': 1, 'FC8': 1, 'FC9': 1, 'FC10': 1,
                 'FC11': 1, 'FC12': 1, 'FC13': 1, 'FC15': 1},
        'fc15_same_second_reps': 1,
        'fc12_cut_s': 0.1, 'fc12_reply_wait_s': 5, 'fc12_after_reply': 2, 'fc3_limit_s': 5, 'block_s': 0.5, 'fc8_cut_s': 0.5, 'fc8_lease_s': 0.1, 'fc8_fresh_idle_s': 0.1,
        'fc8_b_after_s': 0.1, 'fc8_after_s': 0.1, 'fc11_w': [0.1], 'fc11_hold_s': 0.1, 'fc11_try_s': 0.3}


FAULT_KEYS = ('cut', 'uncut', 'cut_reply', 'uncut_reply', 'sub_cut_reset', 'sub_cut_drop', 'sub_restore_reset', 'sub_restore_drop', 'sub_delay',
              'sub_restore_delay')


def config(root, faults=None):
    return {'fake': root, 'filer_path': '/', 'mounts': {'A': {'dir': root, 'host': 'hA'}, 'B': {'dir': root, 'host': 'hB'}},
            'faults': faults or {k: ['true'] for k in FAULT_KEYS}}


class Main(Exception):
    pass


class ExampleConfig(unittest.TestCase):
    def test_the_example_names_every_command_the_recorder_runs(self):
        with open(os.path.join(HERE, 'config.example.json')) as f:
            cfg = json.load(f)
        self.assertEqual(set(cfg['faults']), set(FAULT_KEYS))
        sub = {'mount': 'A', 'host': 'nsA', 'filer_host': '10.200.0.1', 'filer_grpc_port': '18888', 'delay_ms': '200',
               'volume_port': '8080'}
        for argv in cfg['faults'].values():
            # no placeholder left unfilled; nft's own braces ({{ }} in the config) stay
            self.assertIsNone(re.search(r'\{[a-z_]+\}', ' '.join(a.format(**sub) for a in argv)))
        for k in ('weed', 'filer', 'filer_path', 'mounts'):
            self.assertIn(k, cfg)

    @unittest.skipUnless(shutil.which('sh'), 'needs sh')
    def test_every_shell_fault_command_parses(self):
        # a fault given as `sh -c SCRIPT` must be a script sh reads: nft's
        # braces unquoted are a shell group, and the preflight dies on them
        with open(os.path.join(HERE, 'config.example.json')) as f:
            cfg = json.load(f)
        sub = {'mount': 'A', 'host': 'nsA', 'filer_host': '10.200.0.1', 'filer_grpc_port': '18888', 'delay_ms': '200',
               'volume_port': '8080'}
        for key, argv in cfg['faults'].items():
            argv = [a.format(**sub) for a in argv]
            for i, a in enumerate(argv[:-1]):
                if a == 'sh' and argv[i + 1].startswith('-') and 'c' in argv[i + 1]:
                    r = subprocess.run(['sh', '-n', '-c', argv[i + 2]], capture_output=True, text=True)
                    self.assertEqual(r.returncode, 0, (key, r.stderr))


class RehearseScript(unittest.TestCase):
    def test_a_prebuilt_weed_is_checked_before_use(self):
        # a private tree's build is shipped to the box: its sha256 and the commit it names are checked, not trusted
        with open(os.path.join(HERE, 'rehearse.sh')) as f:
            text = f.read()
        start = text.index('if [ -n "${WEED_BIN:-}" ]; then')
        body = text[start:text.index('\nelse\n', start)]
        self.assertIn('WEED_BIN needs WEED_SHA256', body)
        self.assertIn('sha256sum -c -', body)
        self.assertLess(body.index('sha256sum -c -'), body.index('install -m 0755'))
        self.assertIn('version | grep -q "$COMMIT"', body)
        self.assertIn('one kernel, two network namespaces', text)

    @unittest.skipUnless(LINUX, 'runs the judge step with bash')
    def test_the_judge_step_passes_the_controls_history(self):
        # the arms the control must show (FC13 overlap, FC15 unseen) need the control's history of the same run
        with open(os.path.join(HERE, 'rehearse.sh')) as f:
            text = f.read()
        judge = text[text.index('step judge\n'):text.index('step finished')]
        d = tempfile.mkdtemp()
        try:
            os.makedirs(os.path.join(d, 'runner', 'checkers'))
            with open(os.path.join(d, 'runner', 'checkers', 'fuse_mounts.py'), 'w') as f:
                f.write('import sys\nopen(%r, "a").write(" ".join(sys.argv[1:]) + "\\n")\n' % os.path.join(d, 'argv'))
            for row in ('FC13', 'FC15'):
                for side in ('out/rec', 'ctl'):
                    os.makedirs(os.path.join(d, side, row))
                    with open(os.path.join(d, side, row, 'history.jsonl'), 'w') as f:
                        f.write('{}\n')
            os.remove(os.path.join(d, 'ctl', 'FC15', 'history.jsonl'))

            def run(env):
                if os.path.exists(os.path.join(d, 'argv')):
                    os.remove(os.path.join(d, 'argv'))
                script = 'set -euo pipefail\nstep() { :; }\nOUT=%s/out ROWS=FC13,FC15 RUNNER=%s/runner\n%s' % (d, d, judge)
                p = subprocess.run(['bash', '-c', script], env=dict(os.environ, **env), capture_output=True, text=True)
                self.assertEqual(p.returncode, 0, p.stderr)
                with open(os.path.join(d, 'argv')) as f:
                    return f.read().splitlines(), p.stdout
            argv, out = run({'CONTROL_REC': os.path.join(d, 'ctl')})
            self.assertTrue(argv[0].endswith('--control %s/ctl/FC13/history.jsonl' % d), argv)
            self.assertNotIn('--control', argv[1])
            self.assertIn('FC15: no control history in', out)
            argv, _ = run({})
            self.assertFalse(any('--control' in a for a in argv), argv)
        finally:
            shutil.rmtree(d, ignore_errors=True)

    def test_every_namespace_is_deleted_after_its_veth(self):
        # a namespace's teardown is asynchronous: its veth's host end outlives `ip netns del` for a while, and a
        # session started right after the previous one's cleanup failed its `ip link add` with File exists
        with open(os.path.join(HERE, 'rehearse.sh')) as f:
            lines = f.read().splitlines()
        dels = [i for i, ln in enumerate(lines) if re.search(r'\bip netns del\b', ln)]
        self.assertGreaterEqual(len(dels), 2, 'the local and the peer teardown')
        for i in dels:
            ns = re.search(r'ip netns del "?ns(\$n|[AB])"?', lines[i]).group(1)
            veth = 'v${n}p' if ns == '$n' else 'v%sp' % ns
            before = '\n'.join(lines[max(0, i - 4):i + 1])
            self.assertRegex(before, r'ip link del "?%s"?' % re.escape(veth), lines[i])
        for v in ('cleanup: $v left', 'peer: vAp left'):
            self.assertIn(v, '\n'.join(lines))

    def test_every_apt_get_waits_for_the_dpkg_lock(self):
        # a fresh box runs its own first-boot apt-get; without a wait the packages step fails at once
        with open(os.path.join(HERE, 'rehearse.sh')) as f:
            calls = [ln for ln in f if 'apt-get ' in ln]
        self.assertTrue(calls)
        for ln in calls:
            self.assertIn('-o DPkg::Lock::Timeout=', ln, ln)

    def test_every_apt_get_update_is_inside_the_lists_lock_wait(self):
        # DPkg::Lock::Timeout covers only the dpkg lock; update takes /var/lib/apt/lists/lock without waiting
        with open(os.path.join(HERE, 'rehearse.sh')) as f:
            text = f.read()
        start = text.index('apt_update() {')
        body = text[start:text.index('\n}\n', start)]
        rest = text.replace(body, '')
        self.assertEqual(text.count(' update -qq'), 1)
        self.assertIn('apt-get -o DPkg::Lock::Timeout=600 update -qq', body)
        self.assertIn('Could not get lock /var/lib/apt/lists/lock', body)
        self.assertIn('SECONDS + 600', body)
        self.assertNotIn(' update', rest.replace('apt_update', ''))
        self.assertIn('\napt_update\n', rest)


@unittest.skipUnless(LINUX, 'the agent needs fcntl and a Linux file system')
class Recorder(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.root = os.path.join(self.d, 'fs')
        os.mkdir(self.root)
        self.out = os.path.join(self.d, 'out')

    def tearDown(self):
        shutil.rmtree(self.d, ignore_errors=True)

    def history(self, out=None):
        with open(os.path.join(out or self.out, 'history.jsonl')) as f:
            return f.read().splitlines()

    def record(self, rows, cfg=None, deadline_s=600, on_record=None, params=FAST, out=None):
        with rc.Recorder(cfg or config(self.root), out or self.out, clock=rc.SkewClock(), deadline_s=deadline_s,
                         on_record=on_record) as rec:
            sc.run(rec, rows, params)
        return self.history(out)

    def test_every_row_reads_and_is_judged_on_its_own_history(self):
        want = {'FC1': 'PASS', 'FC2': 'FAIL', 'FC3': 'PASS', 'FC4': 'RECORDED', 'FC5': 'PASS', 'FC6': 'PASS',
                'FC7': 'FAIL', 'FC8': 'UNKNOWN', 'FC9': 'PASS', 'FC10': 'PASS', 'FC11': 'UNKNOWN',
                'FC13': 'UNKNOWN', 'FC15': 'FAIL'}
        out, every = {}, []
        for row in sc.ROWS:
            shutil.rmtree(self.root)
            os.mkdir(self.root)
            lines = self.record([row], out=os.path.join(self.out, row))
            every += [json.loads(x) for x in lines]
            out[row] = fm.check(lines, [row])[row]
        # FC12 is checked arm by arm below
        self.assertEqual({k: v['verdict'] for k, v in out.items() if k != 'FC12'}, want, json.dumps(out, indent=1)[:4000])
        for row in ('FC1', 'FC2', 'FC3', 'FC5', 'FC6', 'FC7', 'FC9', 'FC10'):
            self.assertFalse(any('not exercised' in f or 'unreadable' in f for f in out[row]['findings']), (row, out[row]))
        self.assertIn('2 of the two closes ok', ' '.join(out['FC2']['findings']))
        self.assertGreater(out['FC4']['numbers']['new whole'], 0)
        self.assertEqual({k: v['verdict'] for k, v in out['FC10']['by_arm'].items()},
                         {k: 'PASS' for k in ('before default', 'after default', 'before concurrentWriteMerge',
                                              'after concurrentWriteMerge')})
        # FC11: W is 0.1 s here (the rule wants 13 to 16 s): no case
        self.assertTrue(any('not exercised' in f for f in out['FC11']['findings']), out['FC11'])
        # FC8: on one local file B's lock waits for A's, so B is never granted: the row is not exercised
        self.assertTrue(any('not exercised' in f for f in out['FC8']['findings']), out['FC8'])
        # FC9: a no-cut control first, right at once on one local directory; after a restore B polls past 2.5 s
        ages = [a for m in ('none', 'reset', 'drop') for a in out['FC9']['by_mechanism'][m]['numbers']['ages']]
        self.assertEqual(sorted((a[0], a[1], a[2]) for a in ages),
                         [('/fc9/drop10-0', 10, None), ('/fc9/none10-0', 10, None), ('/fc9/reset10-0', 10, None),
                          ('/fc9/reset3-0', 3, None)])
        # rule 3a: each row's first record says how many cases its driver builds; every judged row has them all
        for row in sc.ROWS:
            first = json.loads(open(os.path.join(self.out, row, 'history.jsonl')).readline())
            self.assertEqual((first['kind'], first['row'], first['cases_planned']), ('row', row, sc.cases_planned(row, sc.P | FAST)))
        self.assertEqual({r: out[r]['cases'] for r in ('FC1', 'FC2', 'FC3', 'FC5', 'FC6', 'FC7', 'FC9')},
                         {'FC1': 2, 'FC2': 2, 'FC3': 4, 'FC5': 1, 'FC6': 2, 'FC7': 1, 'FC9': 4})
        self.assertEqual(out['FC10']['cases'], 4)
        # FC13: on one local directory renameat2's RENAME_NOREPLACE is the kernel's own: one rename wins in every pair,
        # and a refusal is never 3.5 d long, so overlap has no case; the after arms are recorded
        renames = [r for r in every if r.get('verb') == 'rename' and r.get('kind') == 'invoke']
        self.assertEqual(len(renames), 6)
        self.assertEqual(out['FC13']['by_arm']['overlap']['cases'], 0, out['FC13'])
        self.assertEqual({a: v['verdict'] for a, v in out['FC13']['by_arm'].items() if a != 'overlap'},
                         {'after_fresh': 'RECORDED', 'after_delayed': 'RECORDED'}, out['FC13'])
        # FC15: a local file's open handle outlives its unlink, so A's second fsync is ok: FC-5's form when seen,
        # a FAIL when unseen (the test's sub_delay delays nothing here, the history says it covered the case)
        self.assertEqual(out['FC15']['by_arm']['removed seen']['verdict'], 'PASS', out['FC15'])
        self.assertEqual(out['FC15']['by_arm']['removed unseen']['verdict'], 'FAIL', out['FC15'])
        self.assertTrue(any('was acknowledged' in f for f in out['FC15']['by_arm']['removed unseen']['findings']), out['FC15'])
        # the test clock's sleeps pass no wall time, so the agent's create stamps do not split recreated by second
        # here (the checker tests do); each recreated case is judged in one arm or named as not decided
        rec = [out['FC15']['by_arm'][a] for a in ('recreated_later seen', 'recreated_same_second seen', 'recreated_later unseen',
                                                  'recreated_same_second unseen')]
        self.assertEqual(sum(a['cases'] for a in rec) + sum('not decided' in f for f in out['FC15']['findings']), 4, out['FC15'])
        # FC12: on one local directory O_APPEND writes land at the end, so clean, cut, cut_reply and handover pass in every mode
        # (the fake applies no fault and no handover; their records keep the arm's order). The kill arm needs the
        # kill invoked before A's fsync completed: a local fsync may answer first, and then the case is no case of
        # the arm, never a PASS of it. The fake kills nothing, so an fsync across the kill completes ok, and with no
        # case where it failed the arm is not exercised (r13 section 17).
        by = {k: v['verdict'] for k, v in out['FC12']['by_arm'].items()}
        for m in ('default', 'concurrentWriteMerge', 'dlm'):
            for a in ('clean', 'cut', 'cut_reply', 'handover'):
                self.assertEqual(by['%s %s' % (a, m)], 'PASS', out['FC12'])
            self.assertIn(by['kill %s' % m], ('PASS', 'UNKNOWN'), out['FC12'])
            if by['kill %s' % m] == 'UNKNOWN':
                self.assertTrue(any('the kill is not across an fsync' in f or 'the kill did not land inside an fsync' in f
                                    for f in out['FC12']['by_arm']['kill %s' % m]['findings']), out['FC12'])
        self.assertIn(out['FC12']['verdict'], ('PASS', 'UNKNOWN'), out['FC12'])
        self.assertEqual({a: v['verdict'] for a, v in out['FC3']['by_arm'].items()}, {'plain': 'PASS', 'delayed': 'PASS'})
        recs = every
        subs = [r['args'] for r in recs if r.get('verb') == 'sub_cut']
        self.assertEqual(sorted((a['mechanism'], a['length_s']) for a in subs), [('drop', 10), ('none', 10), ('reset', 3), ('reset', 10)])
        # one sub_delay each: FC3's delayed arm, FC13's overlap and after_delayed, FC15's three unseen cases
        self.assertEqual([r['args'] for r in recs if r.get('verb') == 'sub_delay'], [{'delay_ms': 200}] * 6)
        walls = [r for r in recs if r.get('kind') == 'complete' and 'wall_ns' in r['result']]
        self.assertEqual(len(walls), len([r for r in recs if r.get('verb') in rc.FAULTS]))
        mounts = [r['args'] for r in recs if r.get('verb') == 'mount']
        self.assertTrue(all(m['weed_commit'] == '0000000' and m['host'] in ('hA', 'hB') for m in mounts))

    def test_interrupt_every_step(self):
        mains = [0]

        def count(seq):
            if threading.current_thread() is threading.main_thread():
                mains[0] += 1
        self.record(['FC1', 'FC2'], on_record=count)
        self.assertGreater(mains[0], 30)
        for k in range(1, mains[0] + 1):
            shutil.rmtree(self.out)
            count = [0]

            def stop(seq, k=k):
                if threading.current_thread() is threading.main_thread():
                    count[0] += 1
                    if count[0] == k:
                        raise Main('stop at %d' % k)
            with self.assertRaises(Main):
                self.record(['FC1', 'FC2'], on_record=stop)
            lines = self.history()
            self.assertEqual(json.loads(lines[-1])['kind'], 'end', k)
            fm.read_history(lines)       # raises Malformed if the history does not read

    def test_deadline_leaves_the_blocked_operation_pending(self):
        def blocked(rec):
            r = sc.Run(rec, FAST)
            r.mounts()
            oa = r.open('A', '/f', ('wr', 'creat'))
            rec.do('A', 'lock', handle=oa.result['handle'], range=[0, 64])
            ob = r.open('B', '/f')
            rec.do('B', 'lock', handle=ob.result['handle'], range=[0, 64])     # waits for A's lock
        with self.assertRaises(rc.Deadline):
            with rc.Recorder(config(self.root), self.out, deadline_s=1.5) as rec:
                blocked(rec)
        lines = self.history()
        ops, _ = fm.read_history(lines)
        last = [o for o in ops if o.verb == 'lock']
        self.assertEqual((last[0].ok, last[1].pending), (True, True))

    def test_a_failing_fault_command_is_a_failed_operation(self):
        faults = {k: ['true'] for k in FAULT_KEYS}
        faults['cut'] = ['sh', '-c', 'echo no such chain >&2; exit 3']
        with rc.Recorder(config(self.root, faults), self.out) as rec:
            sc.Run(rec, FAST).mounts()
            op = rec.fault('A', 'cut')
        self.assertEqual(op.outcome, 'fail')
        self.assertIn('rc=3', op.result['detail'])
        recs = [json.loads(x) for x in self.history()]
        done = [r for r in recs if r['kind'] == 'complete' and r['result'].get('detail')]
        self.assertEqual(done[0]['result']['err'], 'EIO')

    def test_fault_arguments_are_substituted(self):
        log = os.path.join(self.d, 'argv')
        faults = {k: ['true'] for k in FAULT_KEYS}
        faults['sub_cut_reset'] = ['sh', '-c', 'echo "$0 $1 $2" > ' + log, '{host}', '{filer_host}', '{filer_grpc_port}']
        cfg = dict(config(self.root, faults), filer='filer1:8888')
        with rc.Recorder(cfg, self.out) as rec:
            sc.Run(rec, FAST).mounts()
            self.assertTrue(rec.fault('B', 'sub_cut', mechanism='reset', length_s=10).ok)
        with open(log) as f:
            self.assertEqual(f.read().split(), ['hB', 'filer1', '18888'])

    def test_sub_restore_undoes_the_mechanism_its_cut_used(self):
        log = os.path.join(self.d, 'which')
        faults = {k: ['true'] for k in FAULT_KEYS}
        for m in ('reset', 'drop'):
            faults['sub_restore_' + m] = ['sh', '-c', 'echo ' + m + ' >> ' + log]
        with rc.Recorder(config(self.root, faults), self.out) as rec:
            sc.Run(rec, FAST).mounts()
            with self.assertRaises(rc.RecorderBug):
                rec.fault('B', 'sub_restore')
            rec.fault('B', 'sub_cut', mechanism='drop', length_s=1)
            rec.fault('B', 'sub_restore')
            rec.fault('B', 'sub_cut', mechanism='reset', length_s=1)
            rec.fault('B', 'sub_restore')
        with open(log) as f:
            self.assertEqual(f.read().split(), ['drop', 'reset'])

    def test_a_malformed_agent_command_is_the_recorders_bug(self):
        with rc.Recorder(config(self.root), self.out) as rec:
            sc.Run(rec, FAST).mounts()
            with self.assertRaises(rc.RecorderBug):
                rec.do('A', 'write', handle=999, tag='A:1', off=0, len=64)
        fm.read_history(self.history())

    def weed(self, body, version='version 30GB 4.57 e9261c42c linux amd64'):
        """A stand-in weed binary: `version` answers, `mount` runs body."""
        w = os.path.join(self.d, 'weed')
        with open(w, 'w') as f:
            f.write(chr(10).join(['#!/bin/sh', 'if [ "$1" = version ]; then echo "%s"; exit 0; fi' % version, body, '']))
        os.chmod(w, 0o755)
        cfg = config(self.root)
        del cfg['fake']
        cfg.update(weed=w, filer='127.0.0.1:1', mount_timeout_s=1)
        for m in cfg['mounts'].values():
            m['dir'] = self.root
        return cfg

    def test_weed_version_failing_refuses_the_run(self):
        cfg = self.weed('exit 0')
        with open(cfg['weed'], 'w') as f:
            f.write(chr(10).join(['#!/bin/sh', 'echo broken >&2', 'exit 1', '']))
        with self.assertRaises(RuntimeError):
            rc.Recorder(cfg, self.out)

    def test_a_weed_version_without_a_commit_refuses_the_run(self):
        # rehearsal r0: a weed built without the COMMIT ldflag says only "30GB 4.57 linux amd64"
        with self.assertRaisesRegex(RuntimeError, 'names no commit hash'):
            rc.Recorder(self.weed('exit 0', version='version 30GB 4.57  linux amd64'), self.out)

    def test_a_mount_that_exits_is_a_failed_mount(self):
        with rc.Recorder(self.weed('echo no fuse >&2; exit 1'), self.out) as rec:
            op = rec.mount('A')
        self.assertEqual(op.outcome, 'fail')
        self.assertIn('weed mount exited 1', op.result['detail'])
        recs = [json.loads(x) for x in self.history()]
        self.assertEqual(recs[0]['args']['weed_commit'], 'e9261c42c')

    def test_a_mount_that_never_appears_times_out_and_is_killed(self):
        with rc.Recorder(self.weed('exec sleep 60'), self.out) as rec:
            op = rec.mount('A')
            self.assertEqual(op.outcome, 'fail')
            self.assertEqual(op.result['err'], 'ETIMEDOUT')
            self.assertNotIn('A', rec.procs)

    def test_cli_refuses_unknown_rows(self):
        cfgp = os.path.join(self.d, 'cfg.json')
        with open(cfgp, 'w') as f:
            json.dump(config(self.root), f)
        self.assertEqual(rc.main([cfgp, self.out, '--rows', 'FC99']), 2)
        self.assertEqual(rc.main([cfgp, self.out, '--rows', '']), 2)


def remote_config(root, log, faults=None):
    """config(root) with A on "another machine": its remote prefix is a local
    sh that logs each command string it is given, then runs it."""
    cfg = config(root, faults)
    wrap = os.path.join(os.path.dirname(log), 'wrap.sh')
    with open(wrap, 'w') as f:
        f.write('printf "%%s\\n" "$1" >> %s\nexec sh -c "$1"\n' % log)
    cfg['mounts']['A'].update({'remote': ['sh', wrap], 'python': sys.executable, 'scripts': HERE, 'filer': 'peerfiler:8888'})
    return cfg


@unittest.skipUnless(LINUX, 'the recorder runs on Linux only')
class RemoteMount(unittest.TestCase):
    """A mount on another machine (config "remote"), driven over its prefix."""

    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.root = os.path.join(self.d, 'fs')
        os.mkdir(self.root)
        self.out = os.path.join(self.d, 'out')
        self.log = os.path.join(self.d, 'remote.log')

    def tearDown(self):
        shutil.rmtree(self.d, ignore_errors=True)

    def sent(self):
        with open(self.log) as f:
            return f.read().splitlines()

    def test_the_agent_helper_and_faults_of_a_remote_mount_go_through_its_prefix(self):
        faults = {k: ['true'] for k in FAULT_KEYS}
        faults['cut'] = ['echo', 'cut', '{host}', '{filer_host}']
        with rc.Recorder(remote_config(self.root, self.log, faults), self.out) as rec:
            sc.Run(rec, FAST).mounts()
            self.assertTrue(rec.do('A', 'listdir', path='/').ok)
            self.assertTrue(rec.fault('A', 'cut').ok)
            self.assertTrue(rec.fault('B', 'cut').ok)
        sent = self.sent()
        self.assertTrue(any('agent.py' in c for c in sent), sent)
        self.assertTrue(any('hostctl.py' in c for c in sent), sent)
        # A's fault with A's own filer; B's runs here, not through A's prefix
        self.assertIn('echo cut hA peerfiler', sent)
        self.assertFalse(any('hB' in c for c in sent), sent)

    def test_each_row_probes_the_remote_clock_at_its_start_and_end(self):
        with rc.Recorder(remote_config(self.root, self.log), self.out) as rec:
            sc.Run(rec, FAST).mounts()
        with open(os.path.join(self.out, 'host-clock.jsonl')) as f:
            recs = [json.loads(x) for x in f]
        self.assertEqual([(r['when'], r['mount']) for r in recs], [('start', 'A'), ('end', 'A')])
        for r in recs:
            self.assertEqual(r['probes'], 20)
            self.assertLessEqual(r['rtt_ns_min'], r['rtt_ns_median'])
            self.assertLessEqual(r['rtt_ns_median'], r['rtt_ns_max'])
            # one machine here: the offset is within the round trip
            self.assertLess(abs(r['offset_ns']), r['rtt_ns_max'] + 10 ** 6)

    def test_a_remote_kill_is_sent_to_the_running_helper_and_stamped_there(self):
        # a stand-in weed mount: argv[0] weed, serving the remote mount's directory
        weed = subprocess.Popen(['bash', '-c', 'exec -a weed %s -c "import time; time.sleep(600)" mount -dir=%s'
                                 % (sys.executable, self.root)])
        try:
            with rc.Recorder(remote_config(self.root, self.log), self.out) as rec:
                time.sleep(0.3)
                sessions = len(self.sent())
                rec.procs['A'] = weed
                res = {}
                before = time.time_ns()
                err = rec._kill_proc('A', res)
                self.assertIsNone(err)
                self.assertEqual(res['pids'], [weed.pid])
                self.assertLessEqual(before, res['kill_ns'])
                self.assertEqual(weed.wait(timeout=10), -9)
                # no new session through the prefix: the helper already running there sent it
                self.assertEqual(len(self.sent()), sessions)
        finally:
            if weed.poll() is None:
                weed.kill()

    def test_a_remote_kill_with_no_mount_serving_fails(self):
        with rc.Recorder(remote_config(self.root, self.log), self.out) as rec:
            rec.procs['A'] = subprocess.Popen(['true'])
            self.assertIn('no weed mount serving', rec._kill_proc('A', {}))

    def test_an_fsync_answer_carries_the_hosts_done_ns(self):
        with rc.Recorder(config(self.root), self.out) as rec:
            r = sc.Run(rec, FAST)
            r.mounts()
            o = rec.do('A', 'open', path='/f', flags=['wr', 'creat'])
            before = time.time_ns()
            f = rec.do('A', 'fsync', handle=o.result['handle'])
        self.assertTrue(f.ok)
        self.assertLessEqual(before, f.result['done_ns'])


@unittest.skipUnless(LINUX, 'the recorder runs on Linux only')
class Params(unittest.TestCase):
    def test_reps_given_for_one_row_keep_the_others(self):
        r = sc.Run(None, {'reps': {'FC12': 5}})
        self.assertEqual(r.p['reps']['FC12'], 5)
        self.assertEqual(r.p['reps']['FC1'], sc.P['reps']['FC1'])

    def test_cli_refuses_params_that_are_not_scenario_parameters(self):
        d = tempfile.mkdtemp()
        try:
            cfgp = os.path.join(d, 'cfg.json')
            os.mkdir(os.path.join(d, 'fs'))
            with open(cfgp, 'w') as f:
                json.dump(config(os.path.join(d, 'fs')), f)
            self.assertEqual(rc.main([cfgp, os.path.join(d, 'out'), '--rows', 'FC12', '--params', '{"repz": 1}']), 2)
            self.assertEqual(rc.main([cfgp, os.path.join(d, 'out'), '--rows', 'FC12', '--params', 'nope']), 2)
        finally:
            shutil.rmtree(d, ignore_errors=True)


@unittest.skipUnless(LINUX, 'renameat2 is Linux only')
class RenameNoReplace(unittest.TestCase):
    def test_a_noreplace_rename_onto_an_existing_name_is_eexist_and_keeps_both(self):
        import agent
        d = tempfile.mkdtemp()
        try:
            a = agent.Agent(d)
            for n in ('x', 'y'):
                with open(os.path.join(d, n), 'w') as f:
                    f.write(n)
            r = json.loads(json.dumps(a.answer(json.dumps({'id': 1, 'verb': 'rename', 'args': {'path': '/x', 'to': '/y', 'noreplace': True}}))))
            self.assertEqual((r['outcome'], r['result']['err']), ('fail', 'EEXIST'))
            self.assertEqual(sorted(os.listdir(d)), ['x', 'y'])
            with open(os.path.join(d, 'y')) as f:
                self.assertEqual(f.read(), 'y')
            r = a.answer(json.dumps({'id': 2, 'verb': 'rename', 'args': {'path': '/x', 'to': '/z', 'noreplace': True}}))
            self.assertEqual(r['outcome'], 'ok')
            self.assertEqual(sorted(os.listdir(d)), ['y', 'z'])
        finally:
            shutil.rmtree(d, ignore_errors=True)

    def test_an_open_that_creates_carries_the_hosts_create_stamps(self):
        import agent
        d = tempfile.mkdtemp()
        try:
            a = agent.Agent(d)
            before = time.time_ns()
            r = a.answer(json.dumps({'id': 1, 'verb': 'open', 'args': {'path': '/n', 'flags': ['wr', 'creat'], 'handle': 1}}))
            res = r['result']
            self.assertLessEqual(before, res['create_ns_before'])
            self.assertLessEqual(res['create_ns_before'], res['create_ns_after'])
            r = a.answer(json.dumps({'id': 2, 'verb': 'open', 'args': {'path': '/n', 'flags': ['wr'], 'handle': 2}}))
            self.assertNotIn('create_ns_before', r['result'])
        finally:
            shutil.rmtree(d, ignore_errors=True)


class Op:
    def __init__(self, verb, ok, result):
        self.verb, self.ok, self.result = verb, ok, result


class LaggingB:
    """A stub run: A's directories and names reach B's listing only after
    lag listings of B (the metadata subscription delivering late). Keeps
    every operation in order, and whether B's listing was right when each
    fault was invoked."""
    def __init__(self, lag, name_lag=None):
        self.lag, self.t, self.log, self.names, self.seen = lag, 0, [], {}, {}
        self.name_lag, self.name_seen = dict(name_lag or {}), {}
        self.p = dict(sc.P, **{'reps': {'FC3': 1, 'FC9': 1}, 'fc9_cuts': [['reset', 3]]})
        self.rec = self
        self.clock = type('Clock', (), {'now': lambda c: self.t})()

    def mounts(self, *a):
        pass

    def mkdir(self, d):
        self.log.append(('mkdir', {'path': d}))
        self.names[d] = []
        parent, n = d.rsplit('/', 1)
        if parent in self.names:
            self.names[parent].append(n)

    def create(self, c, path):
        d, n = path.rsplit('/', 1)
        self.names[d].append(n)
        return Op('open', True, {'handle': 1})

    def open(self, c, path, flags):
        return Op('open', False, {'err': 'ENOENT'})

    def h(self, op):
        return 1

    def do(self, c, verb, **a):
        if verb == 'unlink':
            d, n = a['path'].rsplit('/', 1)
            self.names[d].remove(n)
        if verb != 'listdir':
            self.log.append((verb, a))
            return Op(verb, True, {})
        k = self.seen[a['path']] = self.seen.get(a['path'], 0) + 1
        names = []
        for n in self.names[a['path']]:   # a name in name_lag shows only after that many listings
            self.name_seen[n] = self.name_seen.get(n, 0) + 1
            if self.name_seen[n] > self.name_lag.get(n, 0):
                names.append(n)
        op = Op('listdir', True, {'names': names}) if k > self.lag else Op('listdir', False, {'err': 'ENOENT'})
        self.log.append(('listdir', a, op.ok, op.result.get('names')))
        return op

    def fault(self, c, verb, **a):
        self.log.append((verb, a))
        return Op(verb, True, {})

    def sleep(self, s):
        self.t += int(s * 1e9)


@unittest.skipUnless(LINUX, 'the recorder runs on Linux only')
class LockRows(unittest.TestCase):
    """FUSE-JUDGE r3: FC-8's two arms and FC-11's attempts, on the fake (one
    local file, so A's fcntl lock really excludes B's)."""

    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.root = os.path.join(self.d, 'fs')
        os.mkdir(self.root)

    def tearDown(self):
        shutil.rmtree(self.d, ignore_errors=True)

    def run_rows(self, rows, cfg=None):
        out = os.path.join(self.d, 'out')
        with rc.Recorder(cfg or config(self.root), out, clock=rc.SkewClock(), deadline_s=120) as rec:
            sc.run(rec, rows, FAST)
        recs = [json.loads(x) for x in open(os.path.join(out, 'history.jsonl'))]
        done = {x['of']: x for x in recs if x['kind'] == 'complete'}
        return [(x.get('client'), x['verb'], x['args'], done.get(x['seq'])) for x in recs if x['kind'] == 'invoke']

    def test_fc11_B_tries_while_A_holds_then_the_filer_log_is_read(self):
        log = os.path.join(self.d, 'server.log')
        with open(log, 'w') as f:
            f.write('I posix reassert k sid 1: 1 lock(s) lost to another session\n')   # before the row: not FC-11's
        cfg = config(self.root)
        cfg['server_log'] = log
        ops = self.run_rows(['FC11'], cfg)
        seq = [(c, v) for c, v, a, d in ops if v in ('lock', 'unlock', 'trylock', 'filer_log')]
        i = seq.index(('A', 'lock'))
        self.assertEqual(seq[i:i + 4], [('A', 'lock'), ('A', 'unlock'), ('A', 'lock'), ('B', 'trylock')], seq)
        tries = [d for c, v, a, d in ops if v == 'trylock']
        self.assertTrue(all(a.get('shared') is True for c, v, a, d in ops if v == 'trylock'))
        self.assertEqual([a['flags'] for c, v, a, d in ops if v == 'open' and c == 'B'], [['rd']])
        self.assertTrue(tries and all(d['outcome'] == 'fail' and d['result']['err'] in ('EAGAIN', 'EACCES') for d in tries),
                        tries)
        logs = [d['result']['lines'] for c, v, a, d in ops if v == 'filer_log']
        self.assertEqual(logs, [['I posix reassert k sid 1: 1 lock(s) lost to another session'], []])
        self.assertEqual(seq[-2:], [('A', 'unlock'), (None, 'filer_log')], seq)

    def test_filer_log_without_a_server_log_fails(self):
        ops = self.run_rows(['FC11'])
        d = [d for c, v, a, d in ops if v == 'filer_log'][0]
        self.assertEqual((d['outcome'], d['result']['err']), ('fail', 'ENOENT'))

    def test_fc8_fresh_then_leased_B_not_waited_for(self):
        ops = self.run_rows(['FC8'])
        paths = [a['path'] for c, v, a, d in ops if v == 'open' and c == 'A' and 'wr' in a['flags'] and 'creat' not in a['flags']]
        self.assertEqual(paths, ['/fc8/fresh0', '/fc8/leased0'])
        cuts = [i for i, (c, v, a, d) in enumerate(ops) if v == 'cut']
        b_lock = [i for i, (c, v, a, d) in enumerate(ops) if v == 'lock' and c == 'B']
        uncuts = [i for i, (c, v, a, d) in enumerate(ops) if v == 'uncut']
        self.assertEqual(len(cuts), 2)
        for c, b, u in zip(cuts, b_lock, uncuts):
            self.assertTrue(c < b < u, (c, b, u))


@unittest.skipUnless(LINUX, 'the recorder runs on Linux only')
class BListsBeforeTheCase(unittest.TestCase):
    """B's first listing of a directory A just made can answer ENOENT (in
    the run of record every delayed FC3 repetition and four of twelve FC9
    cuts): B lists until the listing is right before the case starts."""

    def last_listing_before(self, log, verb):
        i = next(i for i, x in enumerate(log) if x[0] == verb)
        return [x for x in log[:i] if x[0] == 'listdir'][-1]

    def test_fc9_lists_the_old_names_before_the_cut(self):
        r = LaggingB(lag=3)
        sc.fc9(r)
        i = next(i for i, x in enumerate(r.log) if x[0] == 'sub_cut')
        ls = [x for x in r.log[:i] if x[0] == 'listdir']
        self.assertTrue(any(x[2] and sorted(x[3]) == ['old1', 'old2'] for x in ls), r.log)

    def test_fc9_shows_the_stream_live_by_three_probes_before_the_cut(self):
        # FUSE-JUDGE r2: each probe after B showed the one before, each within 1 s, inside 10 s; a slow triple is made again
        r = LaggingB(lag=0, name_lag={'probe2': 12})
        sc.fc9(r)
        i = next(i for i, x in enumerate(r.log) if x[0] == 'sub_cut')
        made = [x[1]['path'].rsplit('/', 1)[1] for x in r.log[:i] if x[0] == 'mkdir' and 'probe' in x[1]['path']]
        self.assertEqual(made, ['probe%d' % k for k in range(1, 7)], r.log)
        for n in ('probe4', 'probe5', 'probe6'):
            j = next(j for j, x in enumerate(r.log) if x[0] == 'mkdir' and x[1]['path'].endswith('/' + n))
            shown = next(x for x in r.log[j:] if x[0] == 'listdir' and n in (x[3] or []))
            self.assertLess(r.log.index(shown), i)

    def test_fc3_lists_the_empty_directory_before_the_create(self):
        r = LaggingB(lag=3)
        sc.fc3(r)
        for arm in ('plain0', 'delayed0'):
            ls = [x for x in r.log if x[0] == 'listdir' and x[1]['path'] == '/fc3/' + arm]
            self.assertEqual((ls[-1][2], ls[-1][3]), (True, []), (arm, r.log))

    def test_b_stops_waiting_after_its_limit(self):
        r = LaggingB(lag=10 ** 6)
        r.mkdir('/d')
        sc.b_lists(r, '/d', [])
        n = len([x for x in r.log if x[0] == 'listdir'])
        self.assertEqual(n, int(sc.P['b_list_max_s'] / sc.P['b_list_poll_s']) + 1)


if __name__ == '__main__':
    unittest.main()
