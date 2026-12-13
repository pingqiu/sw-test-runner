"""Controls of the L runs' whole-history judgment. An L run's history is
concurrent (an open-loop load beside a probe series), so C0's refusal rule
and C1 do not hold their one-at-a-time precondition there: the data is
judged by the overload judge's L1 on the probe view, and the load's answers
by its L3 (the outcomes table). What still holds on the whole history is
C0's structural subset, C0S: every invoke has its completion, no fault is
left applied, and a fault operation that did not answer ok is a runner
failure. C0 and C1 are written not applicable with the precondition named,
never PASS.

Controls: a load invoke with no completion FAILS; a fault left applied
FAILS; a fault operation answering unknown FAILS (runner); a load cut
refused cut_busy is typed by L3 and leaves no C0S finding."""
import io
import json
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import history_check as hc
import test_history_check as thc
from test_overload_judge import MS, S, STEP2X, judge, run_seed

PRECONDITION = 'concurrent history: one-at-a-time precondition'
# The L scenarios' whole-history judgment (the judge phase's history_check exec).
L_ARGS = ['--checkers', 'C0S', '--not-applicable', 'C0=' + PRECONDITION, '--not-applicable', 'C1=' + PRECONDITION]


def run_main(recs, *flags):
    with tempfile.TemporaryDirectory() as d:
        hist, out = Path(d) / 'h.jsonl', Path(d) / 'v.json'
        hist.write_text('\n'.join(json.dumps(r) for r in recs) + '\n', encoding='utf-8')
        err, std = io.StringIO(), io.StringIO()
        with mock.patch('sys.stdout', std), mock.patch('sys.stderr', err):
            code = hc.main([str(hist), '--json', str(out)] + list(flags))
        return code, json.loads(out.read_text(encoding='utf-8')), std.getvalue(), err.getvalue()


def fault(s, t, apply_outcome='ok', restore=True):
    args = {'fault_key': 'net_cut:host1', 'resource': 'host1'}
    s.op(t, 'fault_apply', '', 50 * MS, outcome=apply_outcome, args=args, op='Runner.NetCut')
    if restore:
        s.op(t + 5 * S, 'fault_restore', '', 50 * MS, args=args, op='Runner.NetRestore')


class WholeHistory(unittest.TestCase):
    def test_the_green_run_passes_c0s_and_writes_c0_c1_not_applicable(self):
        code, v, out, err = run_main(run_seed(), *L_ARGS)
        self.assertEqual(code, 0, (v['C0S'], err))
        self.assertEqual(v['C0S']['verdict'], 'PASS', v['C0S'])
        self.assertGreater(v['C0S']['judged'], 0)
        for name in ('C0', 'C1'):
            self.assertEqual((v[name]['verdict'], v[name]['not_applicable']), ('NOT_APPLICABLE', PRECONDITION), v[name])
            self.assertIn('own_verdict', v[name])
            self.assertIn('%s NOT_APPLICABLE: %s' % (name, PRECONDITION), out)
            self.assertFalse(any(l.startswith(name + ' PASS') for l in out.splitlines()), out)
        # The header line, first on stdout and on stderr: what this run's
        # verdict does not cover.
        head = 'NOT APPLICABLE on this history: C0 (%s), C1 (%s)' % (PRECONDITION, PRECONDITION)
        self.assertEqual(out.splitlines()[0], head)
        self.assertIn(head, err)

    def test_red_a_load_invoke_with_no_completion_fails(self):
        code, v, _, err = run_main(run_seed(edit=lambda s: s.op(STEP2X[0] + 33 * S, 'write', 'v001', None, args={'lba': 999, 'sha256': 'x'})), *L_ARGS)
        self.assertEqual(code, 1)
        self.assertEqual(v['C0S']['verdict'], 'FAIL', v['C0S'])
        self.assertTrue(any(x.startswith('no completion: write v001') for x in v['C0S']['findings']), v['C0S'])
        self.assertIn('required checker(s) not PASS: C0S FAIL', err)

    def test_red_a_fault_left_applied_fails(self):
        code, v, _, _ = run_main(run_seed(edit=lambda s: fault(s, STEP2X[0] + 40 * S, restore=False)), *L_ARGS)
        self.assertEqual(code, 1)
        self.assertTrue(any(x.startswith('fault left applied: net_cut:host1') for x in v['C0S']['findings']), v['C0S'])

    def test_a_restored_fault_passes(self):
        code, v, _, err = run_main(run_seed(edit=lambda s: fault(s, STEP2X[0] + 40 * S)), *L_ARGS)
        self.assertEqual((code, v['C0S']['verdict']), (0, 'PASS'), (v['C0S'], err))

    def test_red_a_fault_operation_answering_unknown_is_a_runner_failure(self):
        code, v, _, _ = run_main(run_seed(edit=lambda s: fault(s, STEP2X[0] + 40 * S, apply_outcome='unknown')), *L_ARGS)
        self.assertEqual(code, 1)
        self.assertTrue(any(x.startswith('RUNNER failure, not a product result: fault_apply net_cut:host1') for x in v['C0S']['findings']), v['C0S'])

    def test_a_load_cut_busy_is_typed_by_l3_and_leaves_no_c0s_finding(self):
        def edit(s):
            s.op(STEP2X[0] + 50 * S, 'cut', 'v001', 100 * MS, outcome='refused',
                 result={'code': 'cut_busy', 'detail': 'storage: cut_busy: handles_full'}, op='HolderInterface.Commit')
        recs = run_seed(edit=edit)
        self.assertEqual(judge(recs)['lines']['L3']['verdict'], 'PASS')
        code, v, _, err = run_main(recs, *L_ARGS)
        self.assertEqual(code, 0, (v['C0S'], err))
        self.assertEqual((v['C0S']['verdict'], v['C0S']['findings']), ('PASS', []), v['C0S'])
        # Whole-history C0 would read the typed refusal (and the typed
        # unknowns) as findings: that rule's precondition does not hold here.
        self.assertTrue(any(x.startswith('refusal not expected: cut v001') for x in v['C0']['findings']), v['C0'])

    def test_red_not_applicable_needs_a_known_checker_a_reason_and_no_gate(self):
        for flags in (['--not-applicable', 'XX=why'], ['--not-applicable', 'C1='], ['--not-applicable', 'C1'],
                      ['--checkers', 'C0S,C1', '--not-applicable', 'C1=why'],
                      ['--checkers', 'C0S', '--not-applicable', 'C1=why', '--blocked', 'C1=why']):
            with self.assertRaises(SystemExit, msg=flags):
                with mock.patch('sys.stderr'):
                    run_main(run_seed(), *flags)


class Subset(unittest.TestCase):
    """C0S finds what C0 finds of the three structural kinds, on the real M0
    run with each defect seeded, and nothing of C0's other rules."""

    def c0s(self, recs):
        return hc.check(thc.dump(recs))['C0S']

    def test_the_real_run_passes(self):
        self.assertEqual(self.c0s(thc.load())['verdict'], 'PASS')

    def test_red_no_completion(self):
        recs = thc.load()
        _, comp = thc.ops(recs, 'snapshot')[0]
        v = self.c0s(thc.renumber([r for r in recs if r is not comp]))
        self.assertEqual(v['verdict'], 'FAIL')
        self.assertTrue(v['findings'][0].startswith('no completion: snapshot'), v)

    def test_red_fault_left_applied_and_restore_not_proven(self):
        v = self.c0s(thc.with_fault(thc.load(), restore=False))
        self.assertTrue(any(x.startswith('fault left applied: vm_power/n2') for x in v['findings']), v)
        v = self.c0s(thc.with_fault(thc.load(), restore_outcome='unknown'))
        joined = ' | '.join(v['findings'])
        self.assertIn('fault left applied', joined)
        self.assertIn('RUNNER failure, not a product result: fault_restore', joined)

    def test_c0s_does_not_judge_answers(self):
        recs = thc.load()
        thc.ops(recs, 'release')[0][1]['outcome'] = 'refused'
        thc.ops(recs, 'restore')[0][1]['outcome'] = 'unknown'
        v = hc.check(thc.dump(recs))
        self.assertEqual(v['C0']['verdict'], 'FAIL')
        self.assertEqual((v['C0S']['verdict'], v['C0S']['findings']), ('PASS', []), v['C0S'])

    def test_c0s_gates_only_where_named(self):
        self.assertIn('C0S', hc.NAMED_ONLY)


if __name__ == '__main__':
    unittest.main()
