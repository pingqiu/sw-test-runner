"""Controls of the X3 judge (checkers/x3_judge.py): a process pause with live
holders. Each red control is a seeded history with one defect the judge must
catch; the green ones have the shape the model expects (pause_master: every
holder fenced by its own answer within H + slack; pause_holder: the paused
volume served again only by a new incarnation; none: every holder kept)."""
import importlib.util
import json
import os
import tempfile
import unittest
from pathlib import Path

_spec = importlib.util.spec_from_file_location('x3_judge', Path(__file__).resolve().parent / 'x3_judge.py')
xj = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(xj)

S = 1_000_000_000
T0 = 100 * S  # the pause step's complete


class Hist:
    def __init__(self):
        self.recs = []

    def add(self, **r):
        r['seq'] = len(self.recs)
        self.recs.append(r)
        return r['seq']

    def pause(self, process, bound=60):
        i = self.add(kind='invoke', verb='fault_apply', args={'process': process, 'bound_seconds': bound}, mono_ns=T0 - S // 100)
        self.add(kind='complete', of=i, verb='fault_apply', outcome='ok', mono_ns=T0, result={'bound_seconds': bound, 'pid': 7})

    def restore(self, process, t, outcome='ok', exited=True, status=75, pid=7):
        i = self.add(kind='invoke', verb='fault_restore', args={'process': process}, mono_ns=t)
        self.add(kind='complete', of=i, verb='fault_restore', outcome=outcome, mono_ns=t + S // 10,
                 result={'pid': pid if outcome == 'ok' else 0, 'continued_ns': 1, 'exited': exited,
                         'exit_status': status if exited else 0, 'exit_ns': 2 if exited else 0, 'reason': ''})

    def unit(self, vol, old_pid='7', new_pid='20001', status=75, exit_ts=T0 + 60 * S, u=S // 100,
             launch_ts=T0 + 65 * S, restart_sec=5.0, source='systemd', at=T0 + 90 * S):
        self.add(kind='observe', verb='unit_restart', volume=vol, mono_ns=at, result={
            'volume': vol, 'source': source, 'old_pid': old_pid, 'new_pid': new_pid, 'exit_status': status,
            'exit_ts': exit_ts, 'exit_ts_u': u, 'launch_ts': launch_ts, 'restart_sec': restart_sec})

    def holder_exit(self, vol, pid='7', status=75, at=T0 + 90 * S):
        self.add(kind='observe', verb='holder_exit', volume=vol, mono_ns=at, result={'pid': pid, 'exit_status': status})

    def write(self, vol, t, outcome='ok', took=S // 10):
        i = self.add(kind='invoke', verb='write', volume=vol, args={'lba': len(self.recs)}, mono_ns=t)
        if outcome is not None:
            self.add(kind='complete', of=i, verb='write', volume=vol, outcome=outcome, mono_ns=t + took)

    def ready(self, vol, t, ready, reason='', pid='17195', start='57922', answered=True):
        st = {'answered': answered, 'ready': ready, 'volume_id': vol if answered else None, 'not_ready_reason': reason,
              'owner_pid': pid if answered else None, 'owner_start': start if answered else None,
              'error': '' if answered else 'URLError: Connection refused'}
        return self.add(kind='observe', verb='ready', volume=vol, from_mono_ns=t - S // 10, mono_ns=t, result={'status': st})

    def kept(self, vol, cf=50 * S, ct=300 * S, gap=1050):
        self.add(kind='observe', verb='await', volume=vol, mono_ns=0, result={
            'observe': 'v3_op_ready', 'field': 'status.ready', 'from': 'true', 'outcome': 'unknown',
            'termination': 'elapsed', 'coverage': 'complete', 'readable': 200, 'tries': 200, 'ambiguous': 0,
            'covered_from_mono_ns': cf, 'covered_to_mono_ns': ct, 'max_gap_ms': gap, 'gap_bound_ms': 2000})

    def lost(self, vol, t_false, reason='lease_not_held', answered=True, back=None):
        a = self.ready(vol, t_false - S, True)
        b = self.ready(vol, t_false, False, reason, answered=answered)
        ref = lambda s: {'seq': s, 'from_mono_ns': self.recs[s]['from_mono_ns'], 'mono_ns': self.recs[s]['mono_ns']}
        res = {'observe': 'v3_op_ready', 'field': 'status.ready', 'from': 'true', 'to': 'false', 'outcome': 'ok',
               'tries': 10, 'readable': 10, 'change': {'first': ref(b), 'last_before': ref(a)}}
        if back is not None:
            res['back'] = back
        self.add(kind='observe', verb='await', volume=vol, mono_ns=0, result=res)


GREEN_CHECKS = {'C0': {'verdict': 'PASS'}, 'DUR': {'verdict': 'PASS'}}


class PauseMaster(unittest.TestCase):
    """The product's fence under a stopped master is the holder's exit 75 at
    lease expiry; the unit starts it again; it serves again only after the
    master continues."""
    VOLS = ['v%03d' % i for i in range(1, 9)]

    def series(self, h, vol, a, b, ready, pid, reason='', answered=True):
        for k in range(a, b):
            h.ready(vol, T0 + k * S, ready, reason, pid=pid, start='9' + pid, answered=answered)

    def hist(self, exit_s=16, status=75, skip=(), header=None):
        h = Hist()
        if header:
            h.add(kind='observe', verb='run_header', mono_ns=0, result=header)
        for v in self.VOLS:
            h.ready(v, T0 - 2 * S, True, pid='100')
        h.pause('blockmaster')
        for i, v in enumerate(self.VOLS):
            h.lost(v, T0 + exit_s * S + S // 2, answered=False)
            self.series(h, v, 0, exit_s, True, '100')
            if v not in skip:
                h.unit(v, old_pid='100', new_pid='2%02d' % i, status=status, exit_ts=T0 + exit_s * S + S // 4,
                       launch_ts=T0 + (exit_s + 5) * S, at=T0 + 200 * S)
            self.series(h, v, exit_s + 1, exit_s + 5, False, '0', answered=False)
            self.series(h, v, exit_s + 5, 60, False, '2%02d' % i, 'master_wait')
            self.series(h, v, 60, 80, True, '2%02d' % i)
            h.write(v, T0 + S, outcome='unknown', took=120 * S)
            for k in range(125, 128):
                h.write(v, T0 + k * S)
        h.restore('blockmaster', T0 + 61 * S, exited=False, pid=7)
        return h

    def judged(self, h, **kw):
        return xj.judge(h.recs, 'pause_master', checks=kw.get('checks', GREEN_CHECKS), gating=['C0', 'DUR'], back_s=kw.get('back_s', 150))

    def test_green_every_holder_exits_75_once_and_serves_after_the_continue(self):
        j = self.judged(self.hist())
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertEqual(j['h_s'], 20.0)
        self.assertEqual(j['observations']['v001']['reads_while_master_stopped'], {'master_wait': 39})

    def test_red_another_exit_status_fails(self):
        j = self.judged(self.hist(status=1))
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('status 1 after the master pause, not 75', ' '.join(j['fail']))

    def test_red_an_exit_past_the_bound_fails(self):
        j = self.judged(self.hist(exit_s=25))  # H 20 s + slack 2 s
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('exited 25.240 s after the master pause, past H + slack', ' '.join(j['fail']))

    def test_red_the_relaunched_holder_ready_before_the_continue_fails(self):
        h = self.hist()
        h.ready('v003', T0 + 40 * S + S // 3, True, pid='202', start='9202')
        j = self.judged(h)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('v003 read ready 40.333 s after the master pause', ' '.join(j['fail']))

    def test_no_unit_record_is_unknown(self):
        j = self.judged(self.hist(skip=('v005',)))
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('v005: no unit record of its exit', ' '.join(j['unknown']))

    def test_red_a_second_exit_before_the_continue_fails(self):
        h = self.hist()
        h.unit('v002', old_pid='201', new_pid='301', status=75, exit_ts=T0 + 40 * S, launch_ts=T0 + 45 * S, at=T0 + 201 * S)
        j = self.judged(h)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('exited again (status 75, seq', ' '.join(j['fail']))

    def test_red_the_unit_stopping_the_relaunched_holder_fails(self):
        h = self.hist()
        h.holder_exit('v002', pid='201', status=1)
        j = self.judged(h)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('the unit stopped the relaunched holder', ' '.join(j['fail']))

    def test_red_no_relaunch_fails(self):
        h = self.hist(skip=('v004',))
        h.holder_exit('v004', pid='100')
        j = self.judged(h)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('the unit did not relaunch it', ' '.join(j['fail']))

    def test_red_a_relaunch_by_the_runner_fails(self):
        h = self.hist()
        h.add(kind='invoke', verb='restart', volume='v006', args={}, mono_ns=T0 + 30 * S)
        j = self.judged(h)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('by the runner', ' '.join(j['fail']))

    def test_an_exit_below_the_floor_is_judged_by_x7s_floor_rule(self):
        j = self.judged(self.hist(exit_s=5))  # V_min 12 s; no format level shown: not attributed
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('below the validity floor at format level None', ' '.join(j['unknown']))

    def test_an_exit_window_holding_the_deadline_is_unknown(self):
        h = self.hist(skip=('v007',))
        h.unit('v007', old_pid='100', new_pid='206', exit_ts=T0 + 22 * S, u=S, launch_ts=T0 + 27 * S, at=T0 + 200 * S)
        j = self.judged(h)
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('holds H + slack', ' '.join(j['unknown']))

    def test_readiness_not_covered_over_the_pause_is_unknown(self):
        h = self.hist()
        h.recs = [r for r in h.recs if not (r.get('verb') == 'ready' and r.get('volume') == 'v008' and T0 + 30 * S <= r['mono_ns'] <= T0 + 40 * S)]
        j = self.judged(h)
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('v008: readiness not covered', ' '.join(j['unknown']))

    def test_red_a_write_failing_past_back_bound_fails(self):
        h = self.hist()
        h.write('v001', T0 + 100 * S, outcome='unknown')
        j = self.judged(h, back_s=30)  # continue 59.99 s + 30 s
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('past back_bound', ' '.join(j['fail']))

    def test_red_a_write_acknowledged_under_an_expired_lease_fails(self):
        h = self.hist()
        h.write('v001', T0 + 30 * S)
        j = self.judged(h)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('under an expired lease', ' '.join(j['fail']))

    def test_red_not_ready_again_within_back_bound_fails(self):
        h = self.hist()
        h.recs = [r for r in h.recs if not (r.get('verb') == 'ready' and r.get('volume') == 'v002' and r['mono_ns'] >= T0 + 60 * S)]
        h.ready('v002', T0 + 100 * S, False, 'master_wait', pid='201')
        j = self.judged(h, back_s=30)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('v002 not ready again within back_bound', ' '.join(j['fail']))

    def test_red_a_gating_checker_fail_fails_the_cell(self):
        j = self.judged(self.hist(), checks={'C0': {'verdict': 'PASS'}, 'DUR': {'verdict': 'FAIL'}})
        self.assertEqual(j['verdict'], 'FAIL')
        j = self.judged(self.hist(), checks={'C0': {'verdict': 'PASS'}})
        self.assertEqual(j['verdict'], 'UNKNOWN')

    def test_red_a_larger_skew_tightens_the_bound(self):
        # skew 30 s: H = min(30, 15) = 15 s; an exit at 18 s is past 15 + 2
        j = self.judged(self.hist(exit_s=18, header={'workspace_ttl_ns': 30 * S, 'workspace_max_clock_skew_ns': 30 * S}))
        self.assertEqual((j['h_s'], j['verdict']), (15.0, 'FAIL'))

    def test_no_pause_is_unknown(self):
        h = Hist()
        h.lost('v001', T0 + 15 * S)
        self.assertEqual(xj.judge(h.recs, 'pause_master')['verdict'], 'UNKNOWN')

    def test_no_ok_write_after_the_continue_is_unknown(self):
        h = self.hist()
        h.recs = [r for r in h.recs if not (r.get('verb') == 'write' and r.get('volume') == 'v005')]
        j = self.judged(h)
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('v005: no ok write after the continue', ' '.join(j['unknown']))

    def test_no_back_bound_is_unknown(self):
        j = xj.judge(self.hist().recs, 'pause_master', checks=GREEN_CHECKS, gating=['C0', 'DUR'])
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('no back bound given', ' '.join(j['unknown']))


class PauseHolder(unittest.TestCase):
    def base(self):
        h = Hist()
        h.ready('v001', T0 - 5 * S, True)  # the incarnation that serves before the pause
        h.write('v001', T0 - 6 * S)
        h.pause('blockvolume-a-v001')
        for i in range(2, 9):
            h.kept('v%03d' % i)
        return h

    def relaunched(self, h, restore=True, unit=True, writes=True):
        """The model's shape after a 60 s pause: the incarnation exits 75 at
        the continue (the restore records it), the unit relaunches it after
        RestartSec, it serves again, and the paused writer's one write in
        flight times out while every later write is ok."""
        if restore:
            h.restore('blockvolume-a-v001', T0 + 61 * S)
        if unit:
            h.unit('v001')
        h.ready('v001', T0 + 61 * S, False, 'lease_not_held')
        h.ready('v001', T0 + 70 * S, True, pid='20001', start='99999')
        if writes:
            h.write('v001', T0 + S, outcome='unknown', took=120 * S)  # in flight across the pause
            for k in range(122, 130):
                h.write('v001', T0 + k * S)
        return h

    def green(self, **kw):
        return xj.judge(self.relaunched(self.base()).recs, 'pause_holder', checks=GREEN_CHECKS, gating=['C0', 'DUR'],
                        reattach_s=kw.get('reattach_s', 30))

    def test_green_served_again_only_by_a_new_incarnation(self):
        j = self.green()
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertEqual((j['exit']['exit_status'], j['relaunch']['new_pid'], j['exit_band']['band']), (75, '20001', 'must_exit'))

    def test_red_no_relaunch_fails(self):
        h = self.relaunched(self.base(), unit=False)
        h.holder_exit('v001')
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, reattach_s=30)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('not relaunched by the unit', ' '.join(j['fail']))

    def test_red_a_second_relaunch_fails(self):
        h = self.relaunched(self.base())
        h.unit('v001', old_pid='20001', new_pid='20002', status=75, exit_ts=T0 + 80 * S, launch_ts=T0 + 85 * S)
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, reattach_s=30)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('exited again', ' '.join(j['fail']))

    def test_red_two_relaunches_of_the_paused_pid_fail(self):
        h = self.relaunched(self.base())
        h.unit('v001', new_pid='20002')
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, reattach_s=30)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('2 relaunches of the paused pid', ' '.join(j['fail']))

    def test_red_another_exit_status_fails(self):
        h = self.base()
        h.restore('blockvolume-a-v001', T0 + 61 * S, status=3)
        h.unit('v001', status=3)
        j = xj.judge(self.relaunched(h, restore=False, unit=False).recs, 'pause_holder', checks=GREEN_CHECKS, reattach_s=30)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('status 3', ' '.join(j['fail']))

    def test_red_no_exit_after_a_long_pause_fails(self):
        h = self.base()
        h.restore('blockvolume-a-v001', T0 + 61 * S, exited=False)
        j = xj.judge(self.relaunched(h, restore=False, unit=False).recs, 'pause_holder', checks=GREEN_CHECKS, reattach_s=30)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('did not exit', ' '.join(j['fail']))

    def test_red_an_exit_after_a_short_pause_fails(self):
        h = Hist()
        h.ready('v001', T0 - 5 * S, True)
        h.pause('blockvolume-a-v001', bound=10)  # below V - M = 11.3 s: the lease is still valid at the continue
        h.restore('blockvolume-a-v001', T0 + 11 * S)
        h.unit('v001', exit_ts=T0 + 10 * S, launch_ts=T0 + 15 * S)
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, reattach_s=30)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('shorter than V - M', ' '.join(j['fail']))

    def test_between_the_bands_either_answer_is_allowed_and_said(self):
        for exited in (True, False):
            h = Hist()
            h.ready('v001', T0 - 5 * S, True)
            h.pause('blockvolume-a-v001', bound=20)
            h.restore('blockvolume-a-v001', T0 + 21 * S, exited=exited)
            j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, reattach_s=30)
            self.assertEqual((j['verdict'], j['fail']), ('UNKNOWN', []), j)
            self.assertIn('either answer is allowed', j['exit_band']['note'])

    def test_red_a_write_failing_past_the_reattach_bound_fails(self):
        h = self.relaunched(self.base())
        h.write('v001', T0 + 100 * S, outcome='unknown')  # continue (59.99 s) + RestartSec 5 + reattach 30 = 94.99 s
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, reattach_s=30)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('past RestartSec + reattach', ' '.join(j['fail']))
        # the same answer inside the bound is the expected error window
        h = self.relaunched(self.base())
        h.write('v001', T0 + 90 * S, outcome='unknown')
        self.assertEqual(xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, reattach_s=30)['verdict'], 'PASS')

    def test_red_a_write_acknowledged_under_the_expired_lease_fails(self):
        h = self.relaunched(self.base())
        h.write('v001', T0 + 62 * S)  # ok before the relaunch (launch 65 s): the paused incarnation answered it
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, reattach_s=30)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('under its expired lease', ' '.join(j['fail']))

    def test_a_write_invoked_before_the_stop_completing_late_is_not_an_ack_under_the_expired_lease(self):
        # Seen on a box: acknowledged before the stop, then the runner's
        # status read after it (lsn_after) timed out 5 s against the
        # stopped holder: the operation completes 4.8 s after the pause.
        h = self.relaunched(self.base())
        h.write('v001', T0 - S // 5, took=5 * S)
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, gating=['C0', 'DUR'], reattach_s=30)
        self.assertEqual(j['verdict'], 'PASS', j)

    def test_the_exit_alone_never_passes(self):
        h = self.relaunched(self.base())
        cov = {'C0': {'verdict': 'PASS'}, 'DUR': {'verdict': 'FAIL', 'fail_kind': 'coverage'}}
        j = xj.judge(h.recs, 'pause_holder', checks=cov, gating=['C0', 'DUR'], reattach_s=30)
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('DUR FAIL (coverage)', ' '.join(j['unknown']))

    def test_red_the_paused_incarnation_serving_again_fails(self):
        h = self.base()
        h.ready('v001', T0 + 61 * S, True)  # same pid and start: a fenced holder served
        j = xj.judge(h.recs, 'pause_holder')
        self.assertEqual(j['verdict'], 'FAIL')
        self.assertIn('from the incarnation that was paused', ' '.join(j['fail']))

    def test_red_another_holder_losing_readiness_fails(self):
        h = self.base()
        h.ready('v001', T0 + 70 * S, True, pid='20001', start='99999')
        h.lost('v009', T0 + 30 * S)
        j = xj.judge(h.recs, 'pause_holder')
        self.assertEqual(j['verdict'], 'FAIL')

    def test_no_read_after_the_pause_is_unknown(self):
        self.assertEqual(xj.judge(self.base().recs, 'pause_holder')['verdict'], 'UNKNOWN')


class PauseHolderTwins(unittest.TestCase):
    """The restore's and the relaunch's twins: each is UNKNOWN, never PASS."""
    def judged(self, h):
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, gating=['C0', 'DUR'], reattach_s=30)
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        return ' '.join(j['unknown'])

    def test_a_restore_not_ok_is_unknown(self):
        # an exit stamped before the continue, no exit record, another pid:
        # the restore answers unknown (m0-own.sh continue)
        h = PauseHolder().base()
        h.restore('blockvolume-a-v001', T0 + 61 * S, outcome='unknown')
        self.assertIn('the restore of the pause answered unknown', self.judged(PauseHolder().relaunched(h, restore=False)))

    def test_a_restore_of_another_pid_is_unknown(self):
        h = PauseHolder().base()
        h.restore('blockvolume-a-v001', T0 + 61 * S, pid=8)
        self.assertIn('names pid 8', self.judged(PauseHolder().relaunched(h, restore=False)))

    def test_a_relaunch_by_the_runner_is_not_accepted(self):
        h = PauseHolder().relaunched(PauseHolder().base())
        h.add(kind='invoke', verb='restart', volume='v001', args={}, mono_ns=T0 + 63 * S)
        self.assertIn('not accepted', self.judged(h))

    def test_a_relaunch_not_by_the_unit_is_not_accepted(self):
        h = PauseHolder().relaunched(PauseHolder().base(), unit=False)
        h.unit('v001', source='runner')
        self.assertIn('is not the unit', self.judged(h))

    def test_a_unit_exit_window_holding_the_continue_is_unknown(self):
        h = PauseHolder().base()
        h.restore('blockvolume-a-v001', T0 + 61 * S, exited=False)
        h.unit('v001', exit_ts=T0 + 61 * S, u=S)  # the restore completes at 61.1 s, inside 60..62 s
        self.assertIn('holds the continue', self.judged(PauseHolder().relaunched(h, restore=False, unit=False)))

    def test_a_not_judgeable_run_is_unknown(self):
        h = PauseHolder().relaunched(PauseHolder().base())
        h.add(kind='observe', verb='not_judgeable', mono_ns=T0 + 200 * S, result={'reasons': ['unit read x3 did not complete']})
        self.assertIn('not judgeable', self.judged(h))

    def test_no_reattach_bound_is_unknown(self):
        h = PauseHolder().relaunched(PauseHolder().base())
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, gating=['C0', 'DUR'])
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('no reattach bound stated', ' '.join(j['unknown']))

    def test_no_ok_write_after_the_continue_is_unknown(self):
        h = PauseHolder().relaunched(PauseHolder().base(), writes=False)
        self.assertIn('error window is not shown', self.judged(h))

    def test_status_disagreeing_between_restore_and_unit_is_unknown(self):
        h = PauseHolder().base()
        h.restore('blockvolume-a-v001', T0 + 61 * S)
        h.unit('v001', status=1)
        self.assertIn('the unit read', self.judged(PauseHolder().relaunched(h, restore=False, unit=False)))


class Guards(unittest.TestCase):
    def test_a_holder_pause_within_the_lease_is_unknown_not_fail(self):
        h = Hist()
        h.ready('v001', T0 - 5 * S, True)
        h.pause('blockvolume-a-v001', bound=15)  # H is 20 s: the lease may still be valid at the resume
        h.ready('v001', T0 + 16 * S, True)        # the same incarnation serving: allowed here
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS)
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('pause shorter than the bound it judges', ' '.join(j['unknown']))

    def test_a_master_pause_ending_before_the_deadline_is_unknown_not_fail(self):
        h = Hist()
        h.pause('blockmaster', bound=20)  # step + H 20 s + slack 2 s >= 20 s
        h.lost('v001', T0 + 25 * S)
        j = xj.judge(h.recs, 'pause_master', checks=GREEN_CHECKS)
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('pause shorter than the bound it judges', ' '.join(j['unknown']))

    def test_a_coverage_fail_of_a_gating_checker_is_unknown_not_fail(self):
        h = Hist()
        h.pause('blockmaster')
        h.lost('v001', T0 + 15 * S)
        cov = {'C0': {'verdict': 'PASS'}, 'DUR': {'verdict': 'FAIL', 'fail_kind': 'coverage'}}
        j = xj.judge(h.recs, 'pause_master', checks=cov, gating=['C0', 'DUR'])
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('DUR FAIL (coverage)', ' '.join(j['unknown']))

    def test_no_checks_file_is_unknown_never_pass(self):
        h = Hist()
        h.pause('blockmaster')
        h.lost('v001', T0 + 15 * S)
        j = xj.judge(h.recs, 'pause_master')
        self.assertEqual(j['verdict'], 'UNKNOWN')
        self.assertIn('no readable checkers result', ' '.join(j['unknown']))

    def test_an_unreadable_checks_file_still_writes_an_unknown_verdict(self):
        h = Hist()
        h.pause('blockmaster')
        h.lost('v001', T0 + 15 * S)
        with tempfile.TemporaryDirectory() as d:
            hist, bad, out = os.path.join(d, 'h.jsonl'), os.path.join(d, 'checks.json'), os.path.join(d, 'x3.json')
            with open(hist, 'w', encoding='utf-8') as f:
                f.write(''.join(json.dumps(r) + chr(10) for r in h.recs))
            with open(bad, 'w', encoding='utf-8') as f:
                f.write('{not json')
            for checks in (bad, os.path.join(d, 'absent.json')):
                rc = xj.main([hist, '--fault', 'pause_master', '--checks', checks, '--json', out])
                with open(out, encoding='utf-8') as f:
                    j = json.load(f)
                self.assertEqual((rc, j['verdict']), (1, 'UNKNOWN'))
                self.assertIn('no readable checkers result', ' '.join(j['unknown']))


class Twin(unittest.TestCase):
    def test_red_an_exit_with_no_fault_fails(self):
        h = Hist()
        for i in range(1, 9):
            h.kept('v%03d' % i)
        h.unit('v004')
        j = xj.judge(h.recs, 'none', checks=GREEN_CHECKS)
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('unit_restart', ' '.join(j['fail']))

    def test_green_every_holder_kept(self):
        h = Hist()
        for i in range(1, 9):
            h.kept('v%03d' % i)
        self.assertEqual(xj.judge(h.recs, 'none', checks=GREEN_CHECKS, gating=['C0', 'DUR'])['verdict'], 'PASS')

    def test_red_a_loss_with_no_fault_fails(self):
        h = Hist()
        h.kept('v001')
        h.lost('v002', T0)
        self.assertEqual(xj.judge(h.recs, 'none')['verdict'], 'FAIL')


if __name__ == '__main__':
    unittest.main()
