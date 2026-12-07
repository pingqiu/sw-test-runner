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
    def test_green_every_holder_fenced_in_time(self):
        h = Hist()
        h.pause('blockmaster')
        for i in range(1, 9):
            h.lost('v%03d' % i, T0 + (10 + i) * S)
        j = xj.judge(h.recs, 'pause_master', checks=GREEN_CHECKS, gating=['C0', 'DUR'])
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertEqual(j['h_s'], 20.0)

    def test_red_a_holder_serving_past_its_lease_fails(self):
        h = Hist()
        h.pause('blockmaster')
        h.lost('v001', T0 + 15 * S)
        h.lost('v002', T0 + 25 * S)  # ready until 25 s > H 20 s + slack 2 s
        j = xj.judge(h.recs, 'pause_master', checks=GREEN_CHECKS)
        self.assertEqual(j['verdict'], 'FAIL')
        self.assertIn('v002 read ready until 25.000 s', ' '.join(j['fail']))

    def test_red_a_holder_kept_over_a_covered_window_fails(self):
        h = Hist()
        h.pause('blockmaster')
        h.kept('v001')
        j = xj.judge(h.recs, 'pause_master')
        self.assertEqual(j['verdict'], 'FAIL')
        self.assertIn('served past its lease', ' '.join(j['fail']))

    def test_an_exit_is_unknown_until_the_last_exit_record(self):
        h = Hist()
        h.pause('blockmaster')
        h.lost('v001', T0 + 15 * S, answered=False)
        j = xj.judge(h.recs, 'pause_master')
        self.assertEqual(j['verdict'], 'UNKNOWN')
        self.assertIn('an exit, untyped', ' '.join(j['unknown']))

    def test_red_a_gating_checker_fail_fails_the_cell(self):
        h = Hist()
        h.pause('blockmaster')
        h.lost('v001', T0 + 15 * S)
        j = xj.judge(h.recs, 'pause_master', checks={'C0': {'verdict': 'PASS'}, 'DUR': {'verdict': 'FAIL'}}, gating=['C0', 'DUR'])
        self.assertEqual(j['verdict'], 'FAIL')
        j = xj.judge(h.recs, 'pause_master', checks={'C0': {'verdict': 'PASS'}}, gating=['C0', 'DUR'])
        self.assertEqual(j['verdict'], 'UNKNOWN')

    def test_red_a_larger_skew_tightens_the_bound(self):
        # skew 30 s: H = min(30, 15) = 15 s; a fence at 18 s is past 15 + 2
        h = Hist()
        h.add(kind='observe', verb='run_header', mono_ns=0,
              result={'workspace_ttl_ns': 30 * S, 'workspace_max_clock_skew_ns': 30 * S})
        h.pause('blockmaster')
        h.lost('v001', T0 + 18 * S)
        j = xj.judge(h.recs, 'pause_master')
        self.assertEqual((j['h_s'], j['verdict']), (15.0, 'FAIL'))

    def test_no_pause_is_unknown(self):
        h = Hist()
        h.lost('v001', T0 + 15 * S)
        self.assertEqual(xj.judge(h.recs, 'pause_master')['verdict'], 'UNKNOWN')


class PauseHolder(unittest.TestCase):
    def base(self):
        h = Hist()
        h.ready('v001', T0 - 5 * S, True)  # the incarnation that serves before the pause
        h.pause('blockvolume-a-v001')
        for i in range(2, 9):
            h.kept('v%03d' % i)
        return h

    def test_green_served_again_only_by_a_new_incarnation(self):
        h = self.base()
        h.ready('v001', T0 + 61 * S, False, 'lease_not_held')
        h.ready('v001', T0 + 70 * S, True, pid='20001', start='99999')
        j = xj.judge(h.recs, 'pause_holder', checks=GREEN_CHECKS, gating=['C0', 'DUR'])
        self.assertEqual(j['verdict'], 'PASS', j)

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
