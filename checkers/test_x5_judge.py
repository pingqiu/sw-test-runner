"""Controls of the X5 judge (checkers/x5_judge.py): store full.

One seeded run per branch that passes (the store filled and every cut
after it typed, the start after the kill served or exited 75 whatever its
reason, the twin with every cut ok), then one seeded defect per FAIL rule
(a cut with no code in the window, an ok cut whose objects are not
readable, a failed read of an acknowledged block, an exit code other than
75, the shipped unit's start limit reached inside its interval, a verify
with findings), the UNKNOWN cases (the store never filled, a sample gap
above 2 x every, an exit whose code was not recorded, the cell past 15 min
of the first full answer, a watch short of the unit's interval, ...), and
a mutation test: each FAIL rule muted in turn, its control must stop
failing (the control exercises that branch and no other). The exit reason
and the build of record are recorded in the output and decide nothing."""
import hashlib
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import x5_judge as x5

TOOL = Path(__file__).resolve().parent / 'x5_judge.py'
S = 10**9
VOL = 'v001'
PROCESS = 'blockvolume:0'
CHECKS_PASS = {'DUR': {'verdict': 'PASS', 'findings': []}, 'VF': {'verdict': 'PASS', 'findings': []}}


def block_sha(vol, rnd, lba):
    """The content chunk_fill.py writes at lba in round rnd, hashed."""
    t = ('%s|%s|%d|' % (vol, rnd, lba)).encode()
    return hashlib.sha256((t * (4096 // len(t) + 1))[:4096]).hexdigest()


def verify_result(findings=()):
    body = {'Complete': True, 'Incomplete': '', 'Roots': 1, 'Segments': 1, 'Chunks': 64, 'ChunksZero': 0,
            'OrphansChecked': False, 'Findings': [dict(f) for f in findings]}
    return {'verify': {'exit': 3 if findings else 0, 'text': [json.dumps(body)]}}


class Seed:
    """A seeded history, built as timed events and then numbered."""

    def __init__(self):
        self.ev = []
        self.n = 0
        self.end = None

    def _add(self, t, rec, key=None, of=None):
        self.n += 1
        self.ev.append((t, self.n, rec, key, of))

    def observe(self, t, verb, result, volume=''):
        self._add(t, {'kind': 'observe', 'client': 'runner', 'verb': verb, 'volume': volume, 'result': result})

    def op(self, t, verb, op, lat, outcome='ok', result=None, args=None, volume=VOL):
        key = ('op', self.n + 1)
        self._add(t, {'kind': 'invoke', 'client': 'c1', 'op': op, 'verb': verb, 'volume': volume, 'args': dict(args or {})}, key=key)
        if lat is not None:
            self._add(t + lat, {'kind': 'complete', 'client': 'c1', 'op': op, 'verb': verb, 'volume': volume,
                                'outcome': outcome, 'result': dict(result or {})}, of=key)

    def records(self):
        out, seq_of = [], {}
        for t, _, rec, key, of in sorted(self.ev, key=lambda e: (e[0], e[1])):
            r = dict(rec, seq=len(out) + 1, mono_ns=t)
            if key is not None:
                seq_of[key] = r['seq']
            if of is not None:
                r['of'] = seq_of[of]
            out.append(r)
        end = self.end if self.end is not None else (out[-1]['mono_ns'] + S if out else 0)
        out.append({'seq': len(out) + 1, 'kind': 'end', 'mono_ns': end})
        return out

    # the cell's operations
    def fill(self, t, rnd, chunks, outcome='ok'):
        self.op(t, 'fill', 'HolderInterface.Write', 3 * S, outcome=outcome,
                result={'digest': 'f' * 64} if outcome == 'ok' else {'detail': 'fill exit 1: short write'},
                args={'round': rnd, 'chunks': chunks, 'lba_stride': 1024, 'block_bytes': 4096})

    def cut(self, t, outcome='unknown', code='remote_full', lat=5 * S, result=None):
        if result is None:
            if outcome == 'ok':
                result = {'noop': False, 'head_gen': 3, 'cut_lsn': 10}
            else:
                result = {'code': code, 'detail': 'store full'} if code else {'detail': 'timeout after 90s'}
        self.op(t, 'cut', 'HolderInterface.Commit', lat, outcome=outcome, result=result, args={'timeout_seconds': 60})

    def read(self, t, lba, sha, outcome='ok'):
        self.op(t, 'read', 'Guest.Read', S // 10, outcome=outcome,
                result={'sha256': sha} if outcome == 'ok' else {'detail': 'read exit 1: Input/output error'}, args={'lba': lba})

    def verify(self, t, findings=()):
        self.observe(t, 'verify', verify_result(findings), volume=VOL)

    def kill(self, t, outcome='ok'):
        self.op(t, 'kill', 'Env.Kill', S, outcome=outcome, result={}, args={'process': PROCESS, 'volume': VOL, 'signal': 'KILL'}, volume='')

    def restart(self, t, outcome='ok', lat=10 * S, result=None):
        self.op(t, 'restart', 'Env.Restart', lat, outcome=outcome, result=result if result is not None else {'pid': '5001', 'pid_start': '77'},
                args={'process': PROCESS, 'volume': VOL}, volume='')

    def holder_exit(self, t, pid='5001', **res):
        r = {'volume': VOL, 'host': 'host0', 'pid': pid, 'start': '77'}
        r.update(res)
        self.observe(t, 'holder_exit', r, volume=VOL)

    def relaunch(self, t, old_pid, exit_status=75, restart_sec=5, timing=True, late_s=0.0):
        """A unit relaunch recorded at t: the exit 6 s before, due at exit +
        restart_sec, launched late_s after due."""
        ex = t - 6 * S
        du = ex + int(restart_sec * S)
        la = du + int(late_s * S)
        r = {'volume': VOL, 'exit_status': exit_status, 'exited_ms_before': 6000, 'restart_sec': restart_sec,
             'old_pid': old_pid, 'old_start': '77', 'launch': 'started', 'new_pid': str(int(old_pid) + 1), 'new_start': '78'}
        if timing:
            r.update({'exit_ts': ex, 'due_ts': du, 'launch_ts': la})
        self.observe(t + int(late_s * S), 'unit_restart', r)

    def sampling(self, start, stop, every=10, writable=lambda t: 2, skip=lambda t: False, free=lambda t: 0):
        self.observe(start, 'resource_sampling_start', {'interval_seconds': every, 'duration_seconds': 1800, 'until': [], 'until_complete': ['cut']})
        t = start + S // 2
        while t <= stop:
            if not skip(t):
                self.observe(t, 'resource_sample', {'kind': 'store', 'tick': 1, 'max_volumes': 2, 'free_volumes': free(t),
                                                    'writable_volumes': writable(t), 'used_bytes': 1, 'disk_free_bytes': 1, 'state': 'active'})
            t += every * S


FULL_AT = 20 * S   # the fill cut answers remote_full here
HEADER = {'product_sha': 'a' * 40, 'runner_sha': 'b' * 40}


def fill_run(branch='served', cuts=None, reads=None, verify1=(), next_cut=None, restart=None, exit_rec=None, relaunches=None,
             writable=None, skip=None, extra=None, end_at=None, kill='ok', header=HEADER, watch=None):
    """The fault fill run: the run header (the builds of record), one fill
    round of 64 chunks, its cut answers remote_full at 20 s, four more cuts
    answer remote_full, reads of chunks 0..3's first blocks answer the
    round's content, a clean verify, the kill at 130 s, the start after it
    at 140 s (served: ok, then its first cut remote_full; exit: unknown with
    exit 75, the holder's exit record 75 assignment_timeout, three unit
    relaunches each after an exit 75, the last launched at 219 s, the watch
    ending not healthy at 830 s, past the unit's 600 s interval from that
    last start), a last clean verify.
    Samples every 10 s, writable 2 until the full answer, then 0."""
    s = Seed()
    last = 850 * S
    if header is not None:
        s.observe(S // 4, 'run_header', dict(header))
    s.sampling(0, last, writable=writable or (lambda t: 2 if t < FULL_AT else 0), skip=skip or (lambda t: False))
    s.fill(5 * S, 'r1', 64)
    s.cut(15 * S)                                 # completes at 20 s: remote_full, the window starts
    for k, c in enumerate(cuts or [dict()] * 4):
        s.cut((30 + 20 * k) * S, **c)
    for k, lba in enumerate((0, 1024, 2048, 3072)):
        r = (reads or {}).get(lba, {})
        s.read((112 + k) * S, lba, r.get('sha', block_sha(VOL, 'r1', lba)), outcome=r.get('outcome', 'ok'))
    s.verify(120 * S, verify1)
    s.kill(130 * S, outcome=kill)
    if branch == 'served':
        s.restart(140 * S, **(restart or {}))
        s.holder_exit(181 * S, still_running=True, detail='pid 5001 still running after 30s: no exit observed')
        s.observe(185 * S, 'healthy', {'healthy': True, 'holders': [{'volume': VOL, 'pid': 5001}], 'not_serving': []})
        s.cut(190 * S, **(next_cut or {}))
    else:
        s.restart(140 * S, **(restart or {'outcome': 'unknown', 'result': {'pid': '5001', 'pid_start': '77', 'exit_status': 75,
                                                                              'detail': 'blockvolume exited before it was ready'}}))
        if exit_rec is not False:
            s.holder_exit(152 * S, **(exit_rec or {'exit_status': 75, 'reason': 'assignment_timeout', 'log': '/w/vol/a.1.log'}))
        for k, rl in enumerate(relaunches if relaunches is not None else [dict()] * 3):
            s.relaunch((170 + 25 * k) * S, str(5001 + k), **rl)
        for t, healthy in (watch or [(830, False)]):
            s.observe(t * S, 'healthy', {'healthy': healthy, 'holders': [], 'not_serving': [] if healthy else [VOL]})
    s.verify((840 if branch == 'exit' else 410) * S)
    if extra:
        extra(s)
    if end_at is not None:
        s.end = end_at
    return s.records()


def twin_run(cuts=None, next_cut=None, extra=None):
    """The twin: 16 chunks (half the store), every cut ok, writable 2."""
    s = Seed()
    s.sampling(0, 260 * S)
    s.fill(5 * S, 'r1', 16)
    s.cut(15 * S, outcome='ok')
    for k, c in enumerate(cuts or [dict(outcome='ok')] * 4):
        s.cut((30 + 20 * k) * S, **c)
    for k, lba in enumerate((0, 1024, 2048, 3072)):
        s.read((112 + k) * S, lba, block_sha(VOL, 'r1', lba))
    s.verify(120 * S)
    s.kill(130 * S)
    s.restart(140 * S)
    s.holder_exit(181 * S, still_running=True)
    s.observe(185 * S, 'healthy', {'healthy': True})
    s.cut(190 * S, **(next_cut or {'outcome': 'ok'}))
    s.verify(200 * S)
    if extra:
        extra(s)
    return s.records()


def drop(recs, pred):
    """recs without the records pred names (and their completions),
    renumbered as the writer would have numbered them."""
    gone = {r['seq'] for r in recs if r['kind'] != 'end' and pred(r)}
    gone |= {r['seq'] for r in recs if r.get('of') in gone}
    out, seqs = [], {}
    for r in recs:
        if r['seq'] in gone:
            continue
        seqs[r['seq']] = len(out) + 1
        out.append(dict(r, seq=len(out) + 1))
    for r in out:
        if 'of' in r:
            r['of'] = seqs[r['of']]
    return out


def judge(recs, mode='fill', checks=CHECKS_PASS):
    return x5.judge(recs, mode, VOL, checks=checks)


def rules(out):
    return sorted({f.split(':', 1)[0] for f in out['fail']})


class Green(unittest.TestCase):
    def test_fill_every_cut_typed_and_the_start_served_passes(self):
        out = judge(fill_run())
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_fill_start_exits_75_assignment_timeout_passes(self):
        # The exit code decides: 75 is accepted whatever the reason.
        out = judge(fill_run(branch='exit'))
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertEqual(out['start']['exit_status'], 75, out)
        self.assertEqual(out['start']['reason'], 'assignment_timeout', out)

    def test_exit_75_lease_expired_passes(self):
        out = judge(fill_run(branch='exit', exit_rec={'exit_status': 75, 'reason': 'lease_expired'}))
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertEqual(out['start']['reason'], 'lease_expired', out)

    def test_exit_75_startup_probe_timeout_passes(self):
        out = judge(fill_run(branch='exit', exit_rec={'exit_status': 75, 'reason': 'startup_probe_timeout'}))
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_exit_75_with_no_reason_is_not_unknown(self):
        # The reason is an observation: none recorded is no UNKNOWN.
        for rec in ({'exit_status': 75, 'log_detail': 'no log recorded for the launch'}, False):
            with self.subTest(exit_rec=rec):
                out = judge(fill_run(branch='exit', exit_rec=rec))
                self.assertEqual(out['verdict'], 'PASS', out)
                self.assertIsNone(out['start']['reason'], out)

    def test_the_reason_is_an_observation_in_the_notes(self):
        out = judge(fill_run(branch='exit', exit_rec={'exit_status': 75, 'reason': 'lease_expired'}))
        self.assertTrue(any('lease_expired' in n for n in out['notes']), out['notes'])
        self.assertFalse(any('lease_expired' in x for x in out['fail'] + out['unknown']), out)

    def test_the_build_of_record_is_in_the_output(self):
        out = judge(fill_run())
        self.assertEqual(out['build'], {'product_sha': 'a' * 40, 'runner_sha': 'b' * 40}, out)
        # No header: recorded as none; it decides nothing.
        out = judge(fill_run(header=None))
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertEqual(out['build'], {'product_sha': None, 'runner_sha': None}, out)

    def test_each_start_and_exit_is_in_the_output(self):
        # Times in seconds after the kill (130 s): the start at 140 s, its
        # exit 6 s before the first relaunch's record (170 s); relaunch k
        # launched at its due time (exit + 5 s), exiting before relaunch k+1.
        out = judge(fill_run(branch='exit', exit_rec={'exit_status': 75, 'reason': 'lease_expired'}))
        c = out['cycles']
        self.assertEqual(len(c), 4, c)
        self.assertEqual((c[0]['start_s'], c[0]['exit_s'], c[0]['exit_status'], c[0]['reason'], c[0]['by']),
                         (10.0, 34.0, 75, 'lease_expired', 'restart'), c)
        for k in range(3):
            self.assertEqual((c[k + 1]['start_s'], c[k + 1]['by']), (39.0 + 25 * k, 'unit'), c)
        self.assertEqual((c[1]['exit_s'], c[1]['exit_status']), (59.0, 75), c)
        self.assertIsNone(c[3]['exit_s'], c)
        self.assertTrue(all(x['judged'] for x in c), c)

    def test_nine_starts_inside_the_interval_are_not_a_loop(self):
        # the start and eight unit relaunches inside 600 s, the last serving
        out = judge(fill_run(branch='exit', relaunches=[dict()] * 8, watch=[(400, True)]))
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_a_relaunch_that_serves_ends_the_watch(self):
        # A healthy look after the last relaunch: the cycle ended; the
        # watch need not run the unit's whole interval.
        out = judge(fill_run(branch='exit', watch=[(300, True)]))
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_the_twin_with_every_cut_ok_passes(self):
        out = judge(twin_run(), mode='none')
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_an_ok_cut_after_the_store_filled_is_judged_by_dur_and_verify(self):
        # An ok cut in the window is no FAIL by itself: its objects are
        # readable (the next verify clean, DUR PASS).
        out = judge(fill_run(cuts=[dict(), dict(outcome='ok'), dict(), dict()]))
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_a_start_that_serves_and_accepts_an_ok_cut_is_not_a_fail(self):
        out = judge(fill_run(next_cut={'outcome': 'ok'}))
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_another_typed_code_from_the_outcomes_table_is_typed(self):
        out = judge(fill_run(cuts=[dict(code='cut_stalled'), dict(), dict(), dict()]))
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_a_sample_with_no_writable_volume_starts_the_window(self):
        # No cut answers remote_full; the sample at 20.5 s shows no writable
        # volume: the cuts after it are judged.
        recs = fill_run(cuts=[dict(outcome='ok')] * 4, next_cut={'outcome': 'ok'},
                        extra=lambda s: None)
        for r in recs:
            if r.get('verb') == 'cut' and r['kind'] == 'complete' and r['outcome'] != 'ok':
                r['outcome'], r['result'] = 'ok', {'noop': False}
        out = judge(recs)
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertEqual(out['window']['by'], 'sample', out)


class Red(unittest.TestCase):
    def assertFails(self, out, rule):
        self.assertEqual(out['verdict'], 'FAIL', out)
        self.assertEqual(rules(out), [rule], out['fail'])

    def assertUnknown(self, out, text):
        self.assertEqual(out['verdict'], 'UNKNOWN', out)
        self.assertEqual(out['fail'], [], out)
        self.assertTrue(any(text in u for u in out['unknown']), out['unknown'])

    # FAIL: record 1
    def test_red_a_cut_with_no_code_in_the_window_fails(self):
        self.assertFails(judge(fill_run(cuts=[dict(), dict(code=None), dict(), dict()])), 'untyped_cut')

    def test_red_a_cut_never_answered_fails(self):
        self.assertFails(judge(fill_run(cuts=[dict(), dict(), dict(lat=None), dict()])), 'untyped_cut')

    def test_red_a_code_not_in_the_outcomes_table_fails(self):
        self.assertFails(judge(fill_run(cuts=[dict(code='disk_on_fire'), dict(), dict(), dict()])), 'untyped_cut')

    def test_red_the_next_cut_after_a_served_start_with_no_code_fails(self):
        self.assertFails(judge(fill_run(next_cut={'code': None})), 'untyped_cut')

    def test_red_an_ok_cut_whose_objects_are_not_readable_fails(self):
        recs = fill_run(cuts=[dict(), dict(outcome='ok'), dict(), dict()],
                        extra=lambda s: s.verify(81 * S, [{'Class': 'missing', 'Path': '/x5/v001/c/7', 'Detail': 'object missing'}]))
        self.assertFails(judge(recs), 'ok_cut_unreadable')

    def test_red_an_ok_cut_with_dur_failing_fails(self):
        checks = dict(CHECKS_PASS, DUR={'verdict': 'FAIL', 'findings': ['seq 9 write v001 lba 0 lost']})
        self.assertFails(judge(fill_run(cuts=[dict(), dict(outcome='ok'), dict(), dict()]), checks=checks), 'ok_cut_unreadable')

    # FAIL: record 2
    def test_red_a_failed_read_of_an_acknowledged_block_fails(self):
        self.assertFails(judge(fill_run(reads={1024: {'outcome': 'unknown'}})), 'read_failed')

    def test_red_a_read_of_an_acknowledged_block_with_other_content_fails(self):
        self.assertFails(judge(fill_run(reads={2048: {'sha': '0' * 64}})), 'read_failed')

    def test_red_a_verify_of_the_volume_with_findings_fails(self):
        self.assertFails(judge(fill_run(verify1=[{'Class': 'hash', 'Path': '/x5/v001/c/1', 'Detail': 'bad hash'}])), 'verify_findings')

    # FAIL: record 3
    def test_red_a_start_exit_other_than_75_fails(self):
        recs = fill_run(branch='exit', restart={'outcome': 'unknown', 'result': {'pid': '5001', 'exit_status': 1}},
                        exit_rec={'exit_status': 1, 'reason': 'signal'}, relaunches=[])
        self.assertFails(judge(recs), 'other_exit')

    def test_red_exit_78_fails(self):
        recs = fill_run(branch='exit', restart={'outcome': 'unknown', 'result': {'pid': '5001', 'exit_status': 78}},
                        exit_rec={'exit_status': 78, 'reason': 'config_invalid'}, relaunches=[])
        self.assertFails(judge(recs), 'other_exit')

    def test_red_a_relaunch_after_an_exit_other_than_75_fails(self):
        recs = fill_run(branch='exit', relaunches=[dict(), dict(exit_status=2)])
        self.assertFails(judge(recs), 'other_exit')

    def test_a_relaunch_reason_is_recorded_not_judged(self):
        recs = fill_run(branch='exit', extra=lambda s: s.holder_exit(171 * S, pid='5002', exit_status=75, reason='lease_expired'))
        out = judge(recs)
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertEqual(out['cycles'][1]['reason'], 'lease_expired', out['cycles'])

    # FAIL: record 4
    def test_red_ten_starts_inside_the_interval_are_a_loop(self):
        # the start after the kill and nine unit relaunches at the
        # RestartSec cadence inside 600 s: the unit's start limit reached
        recs = fill_run(branch='exit', relaunches=[dict()] * 9)
        self.assertFails(judge(recs), 'restart_loop')

    def test_relaunches_past_the_start_limit_are_not_judged(self):
        # the limit reached at the tenth start; the eleventh start's record
        # (after an exit 2) and the twelfth's (another RestartSec, no timing)
        # are the runner's emulation past the unit's limit
        recs = fill_run(branch='exit', relaunches=[dict()] * 9 + [dict(exit_status=2), dict(restart_sec=1, timing=False)])
        out = judge(recs)
        self.assertFails(out, 'restart_loop')
        self.assertEqual(out['unknown'], [], out)
        self.assertEqual([x['judged'] for x in out['cycles']], [True] * 10 + [False] * 2, out['cycles'])
        # the emulated unit kept relaunching where systemd would have stopped
        dev = [n for n in out['notes'] if 'emulation deviation' in n]
        self.assertEqual(len(dev), 1, out['notes'])
        self.assertIn('2 relaunches', dev[0])
        self.assertIn('+239.0 s', dev[0])    # the tenth start: 170 + 25 * 8 - 1 - 130 (the kill)

    def test_red_the_limit_reached_only_with_late_launches_is_a_runner_defect(self):
        # nine relaunches, the fifth launched 5 s past its due time (the
        # allowance is 2 s): ten starts inside 600 s only with it counted
        rl = [dict()] * 4 + [dict(late_s=5.0)] + [dict()] * 4
        out = judge(fill_run(branch='exit', relaunches=rl))
        self.assertNotIn('restart_loop', rules(out), out)
        self.assertUnknown(out, 'runner defect')

    def test_a_watch_short_of_the_units_interval_is_unknown(self):
        # the start exited 75, the watch ended not healthy 260 s after it
        self.assertUnknown(judge(fill_run(branch='exit', watch=[(400, False)])), 'short of')

    def test_red_the_watch_counts_from_the_last_start(self):
        # The start at +0 (140 s), relaunches launched at +590 s and +610 s
        # (a burst at a 20 s cadence under way), the watch ending not
        # healthy at +620 s: 620 s after the first start, 10 s after the
        # last. The unit's limit counts any 600 s window: not ruled out.
        def burst(s):
            s.relaunch(731 * S, '5001')
            s.relaunch(751 * S, '5002')
        out = judge(fill_run(branch='exit', relaunches=[], watch=[(760, False)], extra=burst))
        self.assertNotIn('restart_loop', rules(out), out)
        self.assertUnknown(out, 'short of')
        self.assertTrue(any('after the last start' in u for u in out['unknown']), out['unknown'])

    # UNKNOWN
    def test_red_the_store_never_filled_is_unknown(self):
        recs = fill_run(cuts=[dict(outcome='ok')] * 4, writable=lambda t: 1, next_cut={'outcome': 'ok'})
        for r in recs:
            if r.get('verb') == 'cut' and r['kind'] == 'complete':
                r['outcome'], r['result'] = 'ok', {'noop': False}
        self.assertUnknown(judge(recs), 'the store did not fill')

    def test_free_slots_zero_alone_does_not_start_the_window(self):
        recs = fill_run(cuts=[dict(outcome='ok')] * 4, writable=lambda t: 1, next_cut={'outcome': 'ok'})
        for r in recs:
            if r.get('verb') == 'cut' and r['kind'] == 'complete':
                r['outcome'], r['result'] = 'ok', {'noop': False}
            if r.get('verb') == 'resource_sample':
                r['result']['free_volumes'] = 0
        self.assertUnknown(judge(recs), 'the store did not fill')

    def test_the_runners_answer_counts_at_teardown_is_not_the_cell(self):
        # the runner writes its answer tally (answer_counts) when the run
        # ends, after the cell's last sampler stopped: no cell step, so no
        # sample gap to it
        def extra(s):
            s.observe(880 * S, 'answer_counts', {'cut': {'attempted': 6, 'codes': {}}})
        self.assertEqual(judge(fill_run(extra=extra))['verdict'], 'PASS')

    def test_red_a_sample_gap_above_twice_every_is_unknown(self):
        recs = fill_run(skip=lambda t: 60 * S < t < 90 * S)   # 30 s without a sample, every 10 s
        self.assertUnknown(judge(recs), 'sample gap')

    def test_a_store_sample_not_read_is_no_sample(self):
        recs = fill_run()
        for r in recs:
            if r.get('verb') == 'resource_sample' and 60 * S < r['mono_ns'] < 90 * S:
                r['result'].update(writable_volumes=None, state='unread', absent={'writable_volumes': 'curl failed'})
        self.assertUnknown(judge(recs), 'sample gap')

    def test_red_an_exit_whose_code_was_not_recorded_is_unknown(self):
        recs = fill_run(branch='exit', restart={'outcome': 'unknown', 'result': {'pid': '5001', 'detail': 'exited before ready'}},
                        exit_rec={'detail': 'no exit status written'}, relaunches=[])
        self.assertUnknown(judge(recs), 'code was not recorded')

    def test_red_the_cell_past_15_min_of_the_first_full_answer_is_unknown(self):
        recs = fill_run(extra=lambda s: s.verify(FULL_AT + 901 * S))
        self.assertUnknown(judge(recs), '15 min')

    def test_fewer_than_four_cuts_after_the_store_filled_is_unknown(self):
        self.assertUnknown(judge(fill_run(cuts=[dict()] * 3)), 'four')

    def test_an_ok_cut_with_no_checkers_result_is_unknown(self):
        self.assertUnknown(judge(fill_run(cuts=[dict(), dict(outcome='ok'), dict(), dict()]), checks=None), 'DUR')

    def test_an_ok_cut_with_no_verify_after_it_is_unknown(self):
        recs = drop(fill_run(next_cut={'outcome': 'ok'}), lambda r: r.get('verb') == 'verify' and r['mono_ns'] > 400 * S)
        self.assertUnknown(judge(recs), 'no verify')

    def test_no_kill_is_unknown(self):
        recs = drop(fill_run(), lambda r: r.get('verb') in ('kill', 'restart', 'holder_exit', 'healthy')
                    or (r.get('verb') == 'cut' and r['mono_ns'] >= 190 * S))
        self.assertUnknown(judge(recs), 'no ok kill')

    def test_a_start_neither_served_nor_exited_is_unknown(self):
        recs = fill_run(branch='exit', restart={'outcome': 'unknown', 'result': {'pid': '5001', 'detail': 'not ready by the deadline'}},
                        exit_rec={'still_running': True, 'detail': 'pid 5001 still running after 30s'}, relaunches=[])
        self.assertUnknown(judge(recs), 'neither served nor exited')

    def test_a_relaunch_with_no_launch_timing_is_unknown(self):
        self.assertUnknown(judge(fill_run(branch='exit', relaunches=[dict(timing=False)])), 'launch timing')

    def test_a_relaunch_at_another_restart_sec_is_unknown(self):
        self.assertUnknown(judge(fill_run(branch='exit', relaunches=[dict(restart_sec=1)])), 'RestartSec')

    def test_the_twin_that_filled_the_store_is_unknown(self):
        self.assertUnknown(judge(twin_run(cuts=[dict(outcome='ok'), dict(), dict(outcome='ok'), dict(outcome='ok')]), mode='none'),
                           'the twin')

    def test_the_twin_with_a_typed_cut_did_not_pass(self):
        self.assertUnknown(judge(twin_run(cuts=[dict(outcome='ok'), dict(code='cut_stalled'), dict(outcome='ok'), dict(outcome='ok')]),
                                 mode='none'), 'the twin')

    def test_red_handles_full_inside_the_bound_fails(self):
        # cut-4 at 90 s: the first cut (answered at 20 s) let its handle go
        # at 85 s, so three cuts hold one: the product refused inside its bound
        busy = dict(code='cut_busy', result={'code': 'cut_busy', 'detail': 'cut_busy: storage: cut_busy: handles_full ()'})
        self.assertFails(judge(twin_run(cuts=[dict(outcome='ok')] * 3 + [busy]), mode='none'), 'cut_handles_bound')

    def test_handles_full_with_four_live_handles_is_unknown_the_cell_paced_wrong(self):
        busy = dict(code='cut_busy', result={'code': 'cut_busy', 'detail': 'cut_busy: storage: cut_busy: handles_full ()'})

        def extra(s):
            s.cut(80 * S, **busy)  # the first cut's handle is held to 85 s
        out = judge(twin_run(cuts=[dict(outcome='ok')] * 3, extra=extra), mode='none')
        self.assertUnknown(out, 'paced its cuts wrong')

    def handles_twin(self, extra2, cuts=None):
        busy = dict(code='cut_busy', result={'code': 'cut_busy', 'detail': 'cut_busy: storage: cut_busy: handles_full ()'})

        def extra(s):
            extra2(s)
            s.cut(80 * S, **busy)  # the first cut's handle is held to 85 s
        return judge(twin_run(cuts=cuts or [dict(outcome='ok')] * 3, extra=extra), mode='none')

    def test_a_refused_restart_does_not_reset_the_handles(self):
        # the holder kept running: its four handles are still held at 80 s
        out = self.handles_twin(lambda s: s.restart(72 * S, outcome='refused', lat=S, result={'detail': 'refused'}))
        self.assertNotIn('cut_handles_bound', rules(out), out)
        self.assertUnknown(out, 'paced its cuts wrong')

    def test_a_restart_completing_after_the_cut_does_not_reset_the_handles(self):
        # invoked at 72 s, answered ok at 92 s: the cut at 80 s may have met the old incarnation
        out = self.handles_twin(lambda s: s.restart(72 * S, outcome='ok', lat=20 * S))
        self.assertNotIn('cut_handles_bound', rules(out), out)
        self.assertUnknown(out, 'paced its cuts wrong')

    def test_an_unknown_kill_does_not_reset_the_handles(self):
        # (the judge's record 1 ends at that kill; the handle count is pinned directly)
        busy = dict(code='cut_busy', result={'code': 'cut_busy', 'detail': 'cut_busy: storage: cut_busy: handles_full ()'})

        def extra(s):
            s.op(72 * S, 'kill', 'Env.Kill', S, outcome='unknown', result={},
                 args={'process': PROCESS, 'volume': VOL, 'signal': 'KILL'}, volume='')
            s.cut(80 * S, **busy)
        recs = twin_run(cuts=[dict(outcome='ok')] * 3, extra=extra)
        cuts = x5._ops(recs, 'cut', VOL)
        at80 = next(i for i, c in cuts if i['mono_ns'] == 80 * S)
        self.assertEqual(len(x5.live_handles(recs, VOL, cuts, at80)), 4)

    def test_a_restart_completed_before_the_cut_resets_the_handles(self):
        # the twin: an ok restart answered at 75 s, before the cut at 80 s: no live handle
        out = self.handles_twin(lambda s: s.restart(72 * S, outcome='ok', lat=3 * S))
        self.assertIn('cut_handles_bound', rules(out), out)

    def test_refused_remote_full_cuts_hold_their_handles(self):
        # an admitted cut holds its handle whatever its answer: four refused
        # remote_full cuts in their lifetime, then handles_full: not judged
        rf = dict(outcome='refused', code='remote_full')
        out = self.handles_twin(lambda s: None, cuts=[rf] * 3)
        self.assertNotIn('cut_handles_bound', rules(out), out)
        self.assertIn('paced its cuts wrong', ' '.join(out['unknown']))

    def test_an_earlier_cut_busy_refusal_holds_no_handle(self):
        # cut-2 refused cut_busy (not admitted): three live handles at 80 s
        cb = dict(outcome='refused', code='cut_busy', result={'code': 'cut_busy', 'detail': 'cut_busy: in progress'})
        out = self.handles_twin(lambda s: None, cuts=[dict(outcome='ok'), cb, dict(outcome='ok')])
        self.assertIn('cut_handles_bound', rules(out), out)

    def test_a_cut_of_the_last_incarnation_holds_no_handle(self):
        busy = dict(code='cut_busy', result={'code': 'cut_busy', 'detail': 'cut_busy: storage: cut_busy: handles_full ()'})
        out = judge(twin_run(next_cut=busy), mode='none')
        self.assertEqual(x5.live_handles(twin_run(next_cut=busy), VOL, x5._ops(twin_run(next_cut=busy), 'cut', VOL),
                                         [i for i, c in x5._ops(twin_run(next_cut=busy), 'cut', VOL)][-1]), [])
        self.assertNotEqual(out['verdict'], 'PASS', out)

    def test_an_ok_cut_with_dur_judging_nothing_is_unknown(self):
        out = judge(fill_run(cuts=[dict(), dict(outcome='ok'), dict(), dict()]),
                    checks=dict(CHECKS_PASS, DUR={'verdict': 'FAIL', 'fail_kind': 'coverage', 'findings': ['no block read after any kill']}))
        self.assertUnknown(out, 'DUR judged nothing')

    def test_red_the_twin_with_a_cut_with_no_code_fails(self):
        self.assertFails(judge(twin_run(cuts=[dict(outcome='ok'), dict(code=None), dict(outcome='ok'), dict(outcome='ok')]), mode='none'),
                         'untyped_cut')


# One control per FAIL rule: muting the rule must stop the control failing.
CONTROLS = {
    'untyped_cut': lambda: judge(fill_run(cuts=[dict(), dict(code=None), dict(), dict()])),
    'ok_cut_unreadable': lambda: judge(fill_run(cuts=[dict(), dict(outcome='ok'), dict(), dict()]),
                                       checks=dict(CHECKS_PASS, DUR={'verdict': 'FAIL', 'findings': ['lost']})),
    'read_failed': lambda: judge(fill_run(reads={1024: {'outcome': 'unknown'}})),
    'verify_findings': lambda: judge(fill_run(verify1=[{'Class': 'hash', 'Path': '/p', 'Detail': 'bad'}])),
    'other_exit': lambda: judge(fill_run(branch='exit', restart={'outcome': 'unknown', 'result': {'pid': '5001', 'exit_status': 78}},
                                         exit_rec={'exit_status': 78}, relaunches=[])),
    'restart_loop': lambda: judge(fill_run(branch='exit', relaunches=[dict()] * 9)),
    'cut_handles_bound': lambda: judge(twin_run(cuts=[dict(outcome='ok')] * 3 + [dict(code='cut_busy', result={
        'code': 'cut_busy', 'detail': 'cut_busy: storage: cut_busy: handles_full ()'})]), mode='none'),
}


class Mutation(unittest.TestCase):
    def test_every_fail_rule_has_a_control(self):
        self.assertEqual(sorted(CONTROLS), sorted(x5.FAIL_RULES))

    def test_each_control_fails_on_its_rule_alone(self):
        for rule, control in CONTROLS.items():
            with self.subTest(rule=rule):
                out = control()
                self.assertEqual(out['verdict'], 'FAIL', out)
                self.assertEqual(rules(out), [rule], out['fail'])

    def test_muting_a_fail_rule_turns_its_control_red(self):
        # The judge with one FAIL branch disabled: the control written for
        # that branch must notice (it no longer FAILs).
        for rule, control in CONTROLS.items():
            with self.subTest(rule=rule):
                with mock.patch.object(x5, '_MUTED', frozenset([rule])):
                    out = control()
                self.assertNotEqual(out['verdict'], 'FAIL', 'the %s control still FAILs with the rule muted: %s' % (rule, out['fail']))


class CLI(unittest.TestCase):
    def run_tool(self, recs, mode, checks=CHECKS_PASS):
        with tempfile.TemporaryDirectory() as d:
            h = os.path.join(d, 'history.jsonl')
            with open(h, 'w', encoding='utf-8') as f:
                f.write(''.join(json.dumps(r) + '\n' for r in recs))
            args = [sys.executable, '-I', str(TOOL), h, '--mode', mode, '--json', os.path.join(d, 'out.json')]
            if checks is not None:
                c = os.path.join(d, 'checks.json')
                with open(c, 'w', encoding='utf-8') as f:
                    json.dump(checks, f)
                args += ['--checks', c]
            p = subprocess.run(args, capture_output=True, text=True)
            with open(os.path.join(d, 'out.json'), encoding='utf-8') as f:
                return p, json.load(f)

    def test_a_green_run_exits_0(self):
        p, out = self.run_tool(fill_run(), 'fill')
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        self.assertEqual(out['verdict'], 'PASS')
        self.assertIn('product ' + 'a' * 40, p.stdout)
        self.assertIn('runner ' + 'b' * 40, p.stdout)

    def test_the_cadence_and_the_reasons_are_printed(self):
        p, out = self.run_tool(fill_run(branch='exit'), 'fill')
        self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
        self.assertIn('start +10.0 s exit +34.0 s status 75 reason assignment_timeout', p.stdout)
        self.assertIn('NOTE:', p.stdout)

    def test_a_red_run_exits_1(self):
        p, out = self.run_tool(fill_run(cuts=[dict(), dict(code=None), dict(), dict()]), 'fill')
        self.assertEqual(p.returncode, 1, p.stdout + p.stderr)
        self.assertEqual(out['verdict'], 'FAIL')
        self.assertIn('FAIL: untyped_cut', p.stdout)


if __name__ == '__main__':
    unittest.main()
