"""Controls of GT, the gate on named product tests run K times each in their
own process (packs/v3block gotest.go: one go_test record, one go_test_run
record per run). Each red control is a seeded history GT must catch; the
green one is every run passing. A test that never ran, or ran fewer times
than asked, is never read as a pass."""
import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path

import history_check as hc

A, B = 'TestFencingRoundHealContinuesThePrimary', 'TestFencingRoundSurvivorRejoins'


def run(n, outcome='pass', elapsed_ms=15000, exit_=None, error_line=None, reason=None):
    r = {'n': n, 'outcome': outcome, 'elapsed_ms': elapsed_ms, 'wall_ms': elapsed_ms + 40,
         'exit': exit_ if exit_ is not None else (0 if outcome in ('pass', 'skip') else 1)}
    if outcome != 'pass':
        r['tail'] = ['=== RUN   X', error_line or 'last line']
        if error_line:
            r['error_line'] = error_line
    if reason:
        r['reason'] = reason
    return r


def passes(k):
    return [run(n) for n in range(1, k + 1)]


def entry_of(name, runs, asked=20):
    c = {o: sum(1 for r in runs if r['outcome'] == o) for o in ('pass', 'fail', 'skip', 'timeout', 'unknown')}
    return dict({'test': name, 'asked': asked, 'runs': len(runs), 'per_run': runs}, **c)


class GTHist:
    """A synthetic history as the runner writes it: a go_test_run record per
    run as it ends, then the step's go_test summary, then the end record."""

    def __init__(self):
        self.recs = []

    def _add(self, r):
        r['seq'] = len(self.recs) + 1
        r['mono_ns'] = 1000 * r['seq']
        self.recs.append(r)

    def observe(self, verb, result):
        self._add({'kind': 'observe', 'client': 'runner', 'verb': verb, 'result': result})
        return self

    def go_test(self, tests, count=20, group='blockvolume-1', per_run_records=True, summary=True, **extra):
        """tests: {name: [runs]}; each run's record first (per_run_records),
        then the summary (summary)."""
        if per_run_records:
            order = max((len(v) for v in tests.values()), default=0)
            for i in range(order):
                for name, runs in tests.items():
                    if i < len(runs):
                        self.observe('go_test_run', {'group': group, 'pkg': './cmd/blockvolume', 'product_sha': 'f' * 40,
                                                     'test': name, 'asked': count, 'run': runs[i]})
        if summary:
            res = {'group': group, 'pkg': './cmd/blockvolume', 'import_path': 'example.com/block/cmd/blockvolume',
                   'product_sha': 'f' * 40, 'product_dirty': False, 'go_version': 'go1.25.6', 'tags': 'subprocess chunkstore_integration',
                   'count': count, 'run_timeout_seconds': 900,
                   'tests': [entry_of(name, runs, count) for name, runs in tests.items()]}
            res.update(extra)
            self.observe('go_test', res)
        return self

    def end(self):
        self._add({'kind': 'end', 'result': {'open_invocations': 0}})
        return self

    def lines(self):
        return [json.dumps(r) for r in self.recs]


def gt_pass_history():
    """The green history: both tests, 20 of 20 runs passed each."""
    return GTHist().go_test({A: passes(20), B: passes(20)}).end()


def gt(h):
    return hc.check(h.lines())['GT']


class GT(unittest.TestCase):
    def test_all_pass_passes(self):
        v = gt(gt_pass_history())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['judged'], 40)
        text = ' '.join(v['findings'])
        self.assertIn('%s: 0/20 failed (0%%)' % A, text)
        self.assertIn('%s: 0/20 failed (0%%)' % B, text)

    def test_one_fail_fails_with_its_rate_and_error_line(self):
        runs = passes(20)
        runs[6] = run(7, 'fail', error_line='fence_heal_integration_test.go:250: the primary\'s peers never were r2 and r3 healthy at epoch 2')
        v = gt(GTHist().go_test({A: passes(20), B: runs}).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertEqual(v['fail_kind'], 'violation')
        bad = [f for f in v['findings'] if f.startswith(B)]
        self.assertEqual(len(bad), 1, v['findings'])
        self.assertIn('%s: 1/20 failed (5%%)' % B, bad[0])
        self.assertIn('run 7 fail', bad[0])
        self.assertIn('never were r2 and r3 healthy at epoch 2', bad[0])
        self.assertFalse([f for f in v['findings'] if f.startswith(A) and 'failed (0%)' not in f], v['findings'])

    def test_a_timeout_fails(self):
        runs = passes(20)
        runs[19] = run(20, 'timeout', elapsed_ms=960000, exit_=124, error_line='panic: test timed out after 15m0s',
                       reason='killed by the run timeout (exit 124)')
        v = gt(GTHist().go_test({A: runs, B: passes(20)}).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('%s: 1/20 failed (5%%)' % A, ' '.join(v['findings']))
        self.assertIn('run 20 timeout', ' '.join(v['findings']))
        self.assertIn('panic: test timed out after 15m0s', ' '.join(v['findings']))

    def test_an_unknown_run_fails(self):
        runs = passes(20)
        runs[0] = run(1, 'unknown', exit_=2, error_line='panic: runtime error: invalid memory address',
                      reason='the process exited 2 with no pass or fail event for the test')
        v = gt(GTHist().go_test({A: runs, B: passes(20)}).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('run 1 unknown', ' '.join(v['findings']))

    def test_a_pass_event_then_a_nonzero_exit_is_not_a_pass(self):
        runs = passes(20)
        runs[3] = run(4, 'unknown', exit_=1, reason='a pass event, then exit 1')
        v = gt(GTHist().go_test({A: runs, B: passes(20)}).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('a pass event, then exit 1', ' '.join(v['findings']))

    def test_fewer_runs_than_asked_fails(self):
        v = gt(GTHist().go_test({A: passes(19), B: passes(20)}).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('%s: ran 19 of 20 asked' % A, ' '.join(v['findings']))

    def test_a_test_that_never_ran_fails(self):
        v = gt(GTHist().go_test({A: [], B: []}, build_error='go test -c: exit 1 x.go:1: syntax error').end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        text = ' '.join(v['findings'])
        self.assertIn('%s: ran 0 of 20 asked' % A, text)
        self.assertIn('syntax error', text)
        self.assertEqual(v['judged'], 0)

    def test_a_skip_is_not_a_pass(self):
        runs = passes(20)
        runs[2] = run(3, 'skip', error_line='fence_heal_integration_test.go:38: SIGSTOP: Linux only')
        v = gt(GTHist().go_test({A: runs, B: passes(20)}).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('run 3 skip', ' '.join(v['findings']))

    def test_no_record_is_unknown(self):
        v = gt(GTHist().end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('no go_test record', ' '.join(v['findings']))

    def test_an_interrupted_step_is_judged_from_its_run_records(self):
        # The runner's step ended after 5 rounds (no summary): never a pass.
        h = GTHist().go_test({A: passes(5), B: passes(5)}, summary=False).end()
        v = gt(h)
        self.assertEqual(v['verdict'], 'FAIL', v)
        text = ' '.join(v['findings'])
        self.assertIn('%s: ran 5 of 20 asked' % A, text)
        self.assertIn('no go_test summary', text)
        # The summary says the step was interrupted: named.
        v = gt(GTHist().go_test({A: passes(5), B: passes(4)}, interrupted='context deadline exceeded').end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('interrupted: context deadline exceeded', ' '.join(v['findings']))

    def test_a_record_that_contradicts_itself_fails(self):
        h = GTHist().go_test({A: passes(20), B: passes(20)})
        h.recs[-1]['result']['tests'][0]['runs'] = 21
        v = gt(h.end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('records 21 runs and lists 20', ' '.join(v['findings']))
        h = GTHist().go_test({A: passes(20), B: passes(20)})
        h.recs[-1]['result']['tests'][1]['per_run'][5]['outcome'] = 'flaky'
        v = gt(h.end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn("outcome 'flaky'", ' '.join(v['findings']))

    def test_every_summary_is_judged(self):
        h = GTHist().go_test({A: passes(20)}, group='g1')
        runs = passes(20)
        runs[0] = run(1, 'fail', error_line='x_test.go:1: boom')
        h.go_test({A: runs}, group='g2').end()
        v = gt(h)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertEqual(v['judged'], 40)


class GTGates(unittest.TestCase):
    """GT decides the exit code only where a scenario names it (NAMED_ONLY):
    a run of another scenario, with no go_test record, is not failed by it."""

    def main(self, h, *argv):
        with tempfile.TemporaryDirectory() as d:
            p = Path(d) / 'history.jsonl'
            p.write_text('\n'.join(h.lines()) + '\n', encoding='utf-8')
            out, err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                code = hc.main([str(p)] + list(argv))
            return code, out.getvalue(), err.getvalue()

    def test_named_gt_gates(self):
        code, out, err = self.main(gt_pass_history(), '--checkers', 'GT', '--only')
        self.assertEqual(code, 0, out + err)
        self.assertIn('GT PASS', out)
        runs = passes(20)
        runs[0] = run(1, 'fail', error_line='x_test.go:1: boom')
        code, out, err = self.main(GTHist().go_test({A: passes(20), B: runs}).end(), '--checkers', 'GT', '--only')
        self.assertEqual(code, 1, out + err)
        self.assertIn('GT FAIL', out)
        code, out, err = self.main(GTHist().end(), '--checkers', 'GT', '--only')
        self.assertEqual(code, 1, out + err)

    def test_gt_unnamed_decides_nothing(self):
        self.assertIn('GT', hc.NAMED_ONLY)
        code, out, err = self.main(GTHist().end(), '--checkers', 'C0', '--only')
        self.assertIn('GT UNKNOWN (not named)', out)
        self.assertNotIn('GT', err)
        # Without --checkers every other checker is required, GT is not.
        code, out, err = self.main(GTHist().end())
        self.assertIn('GT UNKNOWN (not named)', out)
        self.assertNotIn('GT UNKNOWN', err)


if __name__ == '__main__':
    unittest.main()
