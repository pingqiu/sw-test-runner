"""Red/green controls of the soak verdict (soak_verdict.py): one seeded
history per class and condition, each judged by the module alone.

python3 -I -m unittest test_soak_verdict   (from checkers/)
"""
import json
import os
import shutil
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import soak_verdict as sv  # noqa: E402

S = 10 ** 9
H = 3600
CHECKERS = 'C0,C1,DUR,RG'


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
        end_at = window if end_at is None else end_at
        self.obs('capacity_preflight', -50, {'resources': [{'resource': 'names', 'ok': True}], 'refused': False}, client='runner')
        self.obs('resource_sampling_start', 0, {'interval_seconds': interval})
        self.obs('gen_header', 0.01, {'generator': 'm2-gen/test'}, client='gen')
        t = 0
        while t <= end_at:
            self.sweep(t)
            self.op('write', 'v01', {'lba': 1, 'sha256': 'a' * 64}, 'ok', {}, t + 1)
            t += interval
        if end_at >= window:
            self.obs('gen_coverage', end_at + 2, {'ended': 'planned duration'}, client='gen')
            self.obs('session_end', end_at + 3, {'outcome': 'ok', 'stopped_by': 'planned duration'})
            self.obs('resource_sampling_end', end_at + 4, {'stopped_by': 'until', 'samples': 10})
            self.add({'kind': 'end', 'result': {'open_invocations': 0}}, end_at + 5)

    def add(self, r, at):
        self.seq += 1
        r = dict(r, seq=self.seq, mono_ns=self.base + int(at * S))
        self.recs.append(r)
        return r

    def obs(self, verb, at, result, client='c1', **kw):
        return self.add(dict({'kind': 'observe', 'client': client, 'verb': verb, 'result': result}, **kw), at)

    def sweep(self, t, kinds=('holder', 'volume')):
        for k in kinds:
            self.obs('resource_sample', t, {'kind': k, 'state': 'active', 'tick': int(t // 60) + 1}, volume='v01')

    def op(self, verb, volume, args, outcome, result, at, opname='HolderInterface.Write'):
        args = dict(args, expect_row='rows/write.ok')
        inv = self.add({'kind': 'invoke', 'client': 'c1', 'op': opname, 'verb': verb, 'volume': volume, 'args': args}, at)
        self.add({'kind': 'complete', 'of': inv['seq'], 'client': 'c1', 'op': opname, 'verb': verb, 'volume': volume,
                  'outcome': outcome, 'result': result}, at + 0.1)

    def drop(self, lo, hi, pred=lambda r: True):
        """Remove the records in [lo, hi) seconds that pred selects."""
        self.recs = [r for r in self.recs if not (self.base + lo * S <= r['mono_ns'] < self.base + hi * S and pred(r))]

    def judge(self, untyped_share=0.05, gap=300, **kw):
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
            return sv.judge(hist, checks, CHECKERS.split(','), window_s=self.window, gap_limit_s=gap,
                            untyped_share=untyped_share, start_rcs=start, teardown_rcs=teardown, **kw)
        finally:
            shutil.rmtree(d)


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

    def test_red_a_teardown_that_wrote_no_status_is_invalid(self):
        r = Run()
        r.rcs['teardown-own'] = None
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))
        self.assertEqual(v['conditions']['V4']['status'], 'not shown')


def restart(r, at, reason=None):
    res = {'volume': 'v01', 'exit_status': 75, 'exited_ms_before': 5000, 'old_pid': '1', 'new_pid': '2'}
    if reason is not None:
        res['reason'] = reason
    r.obs('unit_restart', at, res, client='runner')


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
        restart(r, 700)
        v = r.judge(untyped_share=0.5)
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertEqual(v['conditions']['V5']['lease_fence_attribution'], 'UNKNOWN')

    def test_red_an_untyped_failed_completion_counts(self):
        r = Run()
        r.op('snapshot', 'v02', {}, 'unknown', {'detail': 'timeout after 90s'}, 500, opname='SnapshotRemoval.Commit')
        v = r.judge(untyped_share=0)
        self.assertEqual(v['verdict'], 'UNKNOWN', text(v))

    def test_green_a_typed_exit_is_typed(self):
        r = Run()
        restart(r, 700, reason='lease_fenced')
        v = r.judge(untyped_share=0)
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertNotEqual(v['conditions']['V5']['lease_fence_attribution'], 'UNKNOWN')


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


class V2Rows(unittest.TestCase):
    def strip(self, r):
        for x in r.recs:
            if x.get('kind') == 'invoke':
                x['args'].pop('expect_row', None)

    def test_red_a_fail_without_expectation_rows_is_qualified(self):
        r = Run()
        self.strip(r)
        r.checks['C0'] = {'verdict': 'FAIL', 'findings': ['refusal not expected: delete v02'], 'judged': 5, 'kinds': ['violation'], 'fail_kind': 'violation'}
        v = r.judge()
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('expectation source unverified', text(v))
        self.assertEqual(v['conditions']['V2']['status'], 'unverified')

    def test_red_no_expectation_rows_is_never_pass(self):
        r = Run()
        self.strip(r)
        v = r.judge()
        self.assertEqual(v['verdict'], 'INVALID', text(v))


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
                            '--untyped-share', '0.05', '--teardown-rc', rc1, '--json', out])
            self.assertEqual(code, 1)
            with open(out, encoding='utf-8') as fh:
                self.assertEqual(json.load(fh)['verdict'], 'INVALID')
        finally:
            shutil.rmtree(d)


if __name__ == '__main__':
    unittest.main()
