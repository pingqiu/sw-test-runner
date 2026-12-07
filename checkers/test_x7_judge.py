"""Controls of the X7 judge (checkers/x7_judge.py): listening is not serving.
Each red control is a seeded history with one defect the judge must catch;
the green one has the shape of a passing run (the master answered 5.9 s
after the stop, 8 holders ready over a covered window)."""
import importlib.util
import unittest
from pathlib import Path

_spec = importlib.util.spec_from_file_location('x7_judge', Path(__file__).resolve().parent / 'x7_judge.py')
xj = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(xj)

S = 1_000_000_000


class Hist:
    def __init__(self):
        self.recs = []

    def add(self, **r):
        r['seq'] = len(self.recs)
        self.recs.append(r)
        return r['seq']

    def op(self, verb, t0, t1, outcome, detail=''):
        i = self.add(kind='invoke', verb=verb, args={'process': 'blockmaster'}, mono_ns=t0)
        self.add(kind='complete', of=i, verb=verb, outcome=outcome, mono_ns=t1, result={'detail': detail} if detail else {})

    def ready(self, vol, t, ready, reason=''):
        return self.add(kind='observe', verb='ready', volume=vol, from_mono_ns=t - S // 10, mono_ns=t,
                        result={'status': {'answered': True, 'ready': ready, 'volume_id': vol, 'not_ready_reason': reason,
                                           'owner_pid': '1', 'owner_start': '2', 'error': ''}})

    def kept(self, vol, cf=90 * S, ct=250 * S, gap=1050, bound=2000, frm='true', readable=120, tries=120):
        self.add(kind='observe', verb='await', volume=vol, mono_ns=0, result={
            'observe': 'v3_op_ready', 'field': 'status.ready', 'from': frm, 'outcome': 'unknown',
            'termination': 'elapsed', 'coverage': 'complete', 'readable': readable, 'tries': tries, 'ambiguous': 0,
            'covered_from_mono_ns': cf, 'covered_to_mono_ns': ct, 'max_gap_ms': gap, 'gap_bound_ms': bound,
            'why': 'status.ready stayed true'})

    def lost(self, vol, t_true, t_false, reason='lease_not_held'):
        a = self.ready(vol, t_true, True)
        b = self.ready(vol, t_false, False, reason)
        ref = lambda s: {'seq': s, 'from_mono_ns': self.recs[s]['from_mono_ns'], 'mono_ns': self.recs[s]['mono_ns']}
        self.add(kind='observe', verb='await', volume=vol, mono_ns=0, result={
            'observe': 'v3_op_ready', 'field': 'status.ready', 'from': 'true', 'to': 'false', 'outcome': 'ok',
            'tries': 10, 'readable': 10, 'change': {'first': ref(b), 'last_before': ref(a)}})


def level(h, lv, t=50 * S):
    """The master's own answer: format level lv, read before the stop."""
    h.add(kind='observe', verb='format_level', from_mono_ns=t - S // 10, mono_ns=t,
          result={'cluster_format_level': {'exit': 0, 'text': ['format level %d' % lv]}})
    return h


def run(answered_s, vols=8, restart='ok', **kw):
    """A stop at 100 s and a restart answering answered_s after it."""
    h = Hist()
    h.op('kill', 100 * S, 101 * S, 'ok')
    h.op('restart', 101 * S, 100 * S + int(answered_s * S), restart, 'not answered' if restart != 'ok' else '')
    for i in range(vols):
        h.kept('v%03d' % (i + 1), **kw)
    return h


class Judge(unittest.TestCase):
    def test_green_a_passing_run(self):
        j = xj.judge(run(5.9).recs, c1_s=10)
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertEqual(j['w_s'], 5.9)

    def test_red_window_not_below_validity_fails_with_no_fence(self):
        j = xj.judge(run(19.0).recs)
        self.assertEqual(j['verdict'], 'FAIL')
        self.assertIn('not below V_min', ' '.join(j['fail']))

    def test_red_a_fence_inside_validity_is_a_product_defect(self):
        h = level(run(4.0, vols=7), 1)
        h.lost('v008', 102 * S, 103 * S)
        j = xj.judge(h.recs)
        self.assertEqual(j['verdict'], 'FAIL')
        self.assertIn('v008 fenced inside the restart budget (a product defect', ' '.join(j['fail']))

    def test_restart_budget_at_a_slow_renewal_is_4_6_s(self):
        # (2/3)(V_min - S - 2.4 - R) >= R, the renewal in flight during the
        # connect burning R: at R = 2 s (the renewal call's timeout)
        # S <= 12 - 2.4 - 5 = 4.6 s
        self.assertEqual(xj.judge(run(5.9).recs)['budget_slow_s'], 4.6)

    def test_red_a_fence_between_4_6_and_6_6_s_is_not_called_a_product_defect(self):
        h = level(run(6.0, vols=7), 1)
        h.lost('v008', 102 * S, 103 * S)
        j = xj.judge(h.recs)
        self.assertEqual(j['verdict'], 'FAIL')
        fails = ' '.join(j['fail'])
        self.assertIn('v008 fenced past the restart budget at a slow renewal', fails)
        self.assertNotIn('product defect', fails)

    def test_red_a_fence_past_the_slow_renewal_budget_is_not_called_a_product_defect(self):
        h = level(run(8.0, vols=7), 1)
        h.lost('v008', 103 * S, 104 * S)
        j = xj.judge(h.recs)
        self.assertEqual(j['verdict'], 'FAIL')
        fails = ' '.join(j['fail'])
        self.assertIn('v008 fenced past the restart budget at a slow renewal', fails)
        self.assertNotIn('product defect', fails)

    def test_red_a_fence_without_format_level_1_is_not_called_a_product_defect(self):
        # the floor holds at format level 1 only (level 0 caps a renewal at
        # the persisted horizon)
        for setup in (lambda h: h, lambda h: level(h, 0)):
            h = setup(run(6.0, vols=7))
            h.lost('v008', 102 * S, 103 * S)
            j = xj.judge(h.recs)
            self.assertEqual(j['verdict'], 'FAIL')
            fails = ' '.join(j['fail'])
            self.assertNotIn('product defect', fails)
            self.assertIn('format level', fails)
        self.assertEqual(xj.judge(level(run(5.9), 1).recs)['format_level'], 1)
        self.assertEqual(xj.judge(run(5.9).recs)['format_level'], None)

    def test_restart_budget_at_the_product_defaults_is_9_6_s(self):
        # B = V_min - the link's reconnect back-off (up to 2.4 s), a prompt
        # connect assumed
        j = xj.judge(run(5.9).recs)
        self.assertEqual(j['budget_s'], 9.6)
        self.assertIn('prompt connect', j['connect_assumption'])

    def test_red_a_fence_past_the_restart_budget_is_not_called_a_product_defect(self):
        h = level(run(10.5, vols=7), 1)
        h.lost('v008', 105 * S, 106 * S)
        j = xj.judge(h.recs)
        self.assertEqual(j['verdict'], 'FAIL')
        fails = ' '.join(j['fail'])
        self.assertIn('v008 fenced past the restart budget', fails)
        self.assertNotIn('product defect', fails)

    def test_red_master_not_answering_within_its_bound_fails(self):
        j = xj.judge(run(60.0, restart='timeout').recs)
        self.assertEqual(j['verdict'], 'FAIL')
        self.assertIn('did not answer within its restart bound', ' '.join(j['fail']))

    def test_red_above_c1_fails_only_when_c1_is_declared(self):
        self.assertEqual(xj.judge(run(11.0).recs, c1_s=10)['verdict'], 'FAIL')
        self.assertEqual(xj.judge(run(11.0).recs)['verdict'], 'PASS')

    def test_v_min_at_the_product_defaults_is_12_s(self):
        j = xj.judge(run(5.9).recs)
        self.assertEqual((j['v_min_s'], j['ttl_s'], j['skew_s']), (12.0, 30.0, 20.0))
        self.assertIn('product defaults', j['lease_source'])
        self.assertEqual(xj.judge(run(12.0).recs)['verdict'], 'FAIL')

    def test_red_a_larger_skew_in_the_header_lowers_the_floor(self):
        # skew 40 s: (2/3) x (min(30, 10) - 2) = 5.333 s, below a 5.9 s window
        h = run(5.9)
        h.add(kind='observe', verb='run_header', mono_ns=0,
              result={'workspace_ttl_ns': 30_000_000_000, 'workspace_max_clock_skew_ns': 40_000_000_000})
        j = xj.judge(h.recs, c1_s=10)
        self.assertEqual((j['v_min_s'], j['lease_source']), (5.333, 'run header'))
        self.assertEqual(j['verdict'], 'FAIL')
        self.assertIn('not below V_min', ' '.join(j['fail']))

    def test_red_a_gap_above_the_bound_is_unknown(self):
        j = xj.judge(run(5.9, gap=3000).recs)
        self.assertEqual(j['verdict'], 'UNKNOWN')
        self.assertIn('largest gap 3000 ms', ' '.join(j['unknown']))

    def test_red_coverage_starting_after_the_stop_is_unknown(self):
        j = xj.judge(run(5.9, cf=101 * S).recs)
        self.assertEqual(j['verdict'], 'UNKNOWN')

    def test_red_coverage_ending_before_answered_plus_margin_is_unknown(self):
        j = xj.judge(run(5.9, ct=108 * S).recs)
        self.assertEqual(j['verdict'], 'UNKNOWN')
        self.assertIn('before answered + margin', ' '.join(j['unknown']))

    def test_red_unreadable_tries_are_unknown(self):
        self.assertEqual(xj.judge(run(5.9, readable=119).recs)['verdict'], 'UNKNOWN')

    def test_red_not_ready_at_start_is_unknown(self):
        self.assertEqual(xj.judge(run(5.9, frm='false').recs)['verdict'], 'UNKNOWN')

    def test_readiness_lost_after_the_window_is_unknown_not_pass(self):
        h = run(5.9, vols=7)
        h.lost('v008', 150 * S, 151 * S, 'not_primary')
        self.assertEqual(xj.judge(h.recs)['verdict'], 'UNKNOWN')

    def test_no_holder_or_no_restart_is_unknown(self):
        self.assertEqual(xj.judge(run(5.9, vols=0).recs)['verdict'], 'UNKNOWN')
        h = Hist()
        h.op('kill', 100 * S, 101 * S, 'ok')
        h.kept('v001')
        self.assertEqual(xj.judge(h.recs)['verdict'], 'UNKNOWN')


if __name__ == '__main__':
    unittest.main()
