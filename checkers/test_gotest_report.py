"""Controls of the nightly go test row's issue comment
(scenarios/v3block/gotest-report.py): read from the history alone, per test
"k/K failed (r%)" and each failing run's first error line, GT's verdict,
and no host's paths."""
import contextlib
import importlib.util
import io
import tempfile
import unittest
from pathlib import Path

from test_gt import A, B, GTHist, gt_pass_history, passes, run

REPORT = Path(__file__).resolve().parent.parent / 'scenarios' / 'v3block' / 'gotest-report.py'
_spec = importlib.util.spec_from_file_location('gotest_report', REPORT)
gr = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(gr)


class Report(unittest.TestCase):
    def test_all_pass(self):
        md = gr.report(gt_pass_history().lines(), '2026-12-01')
        self.assertIn('Nightly process-level tests, 2026-12-01', md)
        self.assertIn('Product ffffffffffff, go1.25.6', md)
        self.assertIn('- %s: 0/20 failed (0%%)' % A, md)
        self.assertIn('- %s: 0/20 failed (0%%)' % B, md)
        self.assertTrue(md.rstrip().endswith('GT: PASS'), md)

    def test_failing_runs_with_their_first_error_lines_and_no_paths(self):
        runs = passes(20)
        runs[6] = run(7, 'fail', elapsed_ms=31200,
                      error_line='fence_heal_integration_test.go:141: blockmaster did not log "x" within 1m0s; see /tmp/TestFencing123/001/master.log')
        runs[9] = run(10, 'timeout', elapsed_ms=960000, exit_=124, error_line=r'panic: test timed out after 15m0s in C:\build\src\x_test.go')
        md = gr.report(GTHist().go_test({A: passes(19), B: runs}).end().lines(), '2026-12-01')
        self.assertIn('- %s: 2/20 failed (10%%)' % B, md)
        self.assertIn('  - run 7 (fail, 31.2 s): fence_heal_integration_test.go:141: blockmaster did not log', md)
        self.assertIn('  - run 10 (timeout, 960.0 s): panic: test timed out after 15m0s', md)
        self.assertIn('- %s: 0/19 failed (0%%), ran 19 of 20 asked' % A, md)
        self.assertNotIn('/tmp/', md)
        self.assertNotIn('C:', md)
        self.assertIn('.../master.log', md)
        self.assertTrue(md.rstrip().endswith('GT: FAIL'), md)

    def test_a_failed_build_and_an_unfinished_step(self):
        md = gr.report(GTHist().go_test({A: [], B: []}, build_error='go test -c: exit 1 /home/x/src/a.go:1: syntax error').end().lines(), 'd')
        self.assertIn('The test binary did not build: go test -c: exit 1 .../a.go:1: syntax error', md)
        self.assertIn('- %s: never ran, ran 0 of 20 asked' % A, md)
        md = gr.report(GTHist().go_test({A: passes(3)}, summary=False).end().lines(), 'd')
        self.assertIn('The step did not finish', md)
        self.assertIn('- %s: 0/3 failed (0%%), ran 3 of 20 asked' % A, md)
        self.assertIn('GT: FAIL', md)

    def test_no_step_and_an_unreadable_history(self):
        md = gr.report(GTHist().end().lines(), 'd')
        self.assertIn('No go test step recorded.', md)
        self.assertIn('GT: UNKNOWN', md)
        self.assertIn('GT: UNKNOWN', gr.report(['not json'], 'd'))

    def test_main_prints(self):
        with tempfile.TemporaryDirectory() as d:
            p = Path(d) / 'history.jsonl'
            p.write_text('\n'.join(gt_pass_history().lines()) + '\n', encoding='utf-8')
            out = io.StringIO()
            with contextlib.redirect_stdout(out):
                self.assertEqual(gr.main([str(p), '--date', '2026-12-02']), 0)
            self.assertIn('2026-12-02', out.getvalue())


if __name__ == '__main__':
    unittest.main()
