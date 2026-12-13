"""Controls of the cell verdict: a chaos cell's fault run paired with its
twin. Each red control is a seeded defect the combination must catch; the
mutation tests switch off each branch and check a control goes red."""
import json
import os
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import cell_verdict as cv  # noqa: E402


IDENT = {'product_sha': '0123456789abcdef0123456789abcdef01234567', 'runner_sha': 'fedcba9876543210fedcba9876543210fedcba98',
         'scenario': 'scenarios/v3block/x2-late-mutation.yaml',
         'scenario_sha256': '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef',
         'seed': '', 'box_class': 'd4s_v5'}


def run(verdict, mode, fail=(), unknown=(), notes=None, key='mode', ident=None, **change):
    j = {'verdict': verdict, key: mode, 'fail': list(fail), 'unknown': list(unknown)}
    j['run'] = dict(IDENT if ident is None else ident, **change)
    if notes is not None:
        j['notes'] = list(notes)
    return j


PASS_FAULT = run('PASS', 'hold')
PASS_TWIN = run('PASS', 'none')


class Green(unittest.TestCase):
    def test_both_pass(self):
        out = cv.combine('X2', PASS_FAULT, PASS_TWIN)
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertEqual(out['rule'], cv.CELLS['X2']['rule'][('hold')])
        self.assertEqual((out['fault']['mode'], out['twin']['mode']), ('hold', 'none'))

    def test_x3_reads_the_fault_key(self):
        out = cv.combine('X3', run('PASS', 'pause_holder', key='fault'), run('PASS', 'none', key='fault'))
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertIn('fence latches', out['rule'])

    def test_a_cell_without_a_twin(self):
        out = cv.combine('X7', {'verdict': 'PASS', 'fail': [], 'unknown': [], 'run': dict(IDENT)}, None)
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertIsNone(out['twin'])

    def test_notes_are_carried_and_never_decide(self):
        out = cv.combine('X8', run('PASS', 'strip', notes=['CLI run seq 9: no guard line']),
                         run('PASS', 'none', notes=['twin note']))
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertEqual(out['notes'], ['fault run: CLI run seq 9: no guard line', 'twin: twin note'])


class RedFail(unittest.TestCase):
    def test_the_fault_run_fails(self):
        out = cv.combine('X2', run('FAIL', 'hold', fail=['first answer ok while the write landed']), PASS_TWIN)
        self.assertEqual(out['verdict'], 'FAIL', out)
        self.assertIn('fault run: first answer ok', ' '.join(out['fail']))

    def test_the_twin_fails(self):
        out = cv.combine('X2', PASS_FAULT, run('FAIL', 'none', fail=['s2 gone']))
        self.assertEqual(out['verdict'], 'FAIL', out)
        self.assertIn('twin: s2 gone', ' '.join(out['fail']))

    def test_a_fault_fail_is_not_hidden_by_an_unknown_twin(self):
        out = cv.combine('X2', run('FAIL', 'hold', fail=['x']), run('UNKNOWN', 'none', unknown=['y']))
        self.assertEqual(out['verdict'], 'FAIL', out)

    def test_a_fault_fail_without_a_twin_is_still_a_fail(self):
        out = cv.combine('X2', run('FAIL', 'hold', fail=['x']), None)
        self.assertEqual(out['verdict'], 'FAIL', out)


class RedUnknown(unittest.TestCase):
    def assertUnknown(self, out, why):
        self.assertEqual(out['verdict'], 'UNKNOWN', out)
        self.assertIn(why, ' '.join(out['unknown']))

    def test_no_twin_run(self):
        self.assertUnknown(cv.combine('X2', PASS_FAULT, None), 'no twin run')

    def test_the_twin_did_not_pass(self):
        self.assertUnknown(cv.combine('X2', PASS_FAULT, run('UNKNOWN', 'none', unknown=['no record'])),
                           'the twin did not pass')

    def test_the_fault_run_unknown(self):
        self.assertUnknown(cv.combine('X2', run('UNKNOWN', 'hold', unknown=['no hold line']), PASS_TWIN),
                           'fault run: no hold line')

    def test_the_twin_is_a_fault_run(self):
        self.assertUnknown(cv.combine('X2', PASS_FAULT, run('PASS', 'hold')), 'not the twin')

    def test_the_fault_run_is_a_twin(self):
        self.assertUnknown(cv.combine('X2', run('PASS', 'none'), PASS_TWIN), 'not a fault run')

    def test_a_fault_mode_of_another_cell(self):
        self.assertUnknown(cv.combine('X2', run('PASS', 'strip'), PASS_TWIN), 'not a fault run')

    def test_a_pass_with_findings_is_inconsistent(self):
        self.assertUnknown(cv.combine('X2', run('PASS', 'hold', unknown=['left over']), PASS_TWIN), 'inconsistent')

    def test_a_fail_without_a_finding_is_inconsistent(self):
        self.assertUnknown(cv.combine('X2', run('FAIL', 'hold'), PASS_TWIN), 'inconsistent')

    def test_a_verdict_outside_the_three(self):
        self.assertUnknown(cv.combine('X2', run('OK', 'hold'), PASS_TWIN), 'inconsistent')

    def test_a_twin_given_to_a_cell_without_one(self):
        self.assertUnknown(cv.combine('X7', {'verdict': 'PASS', 'fail': [], 'unknown': [], 'run': dict(IDENT)}, PASS_TWIN),
                           'has no twin')

    def test_an_unknown_cell(self):
        with self.assertRaises(ValueError):
            cv.combine('X9', PASS_FAULT, PASS_TWIN)


class RedIdentity(unittest.TestCase):
    """The twin must be this fault run's twin: the same product build, runner
    checkout, scenario file and content, seed and box class; only the fault
    mode differs."""

    def assertUnknown(self, out, why):
        self.assertEqual(out['verdict'], 'UNKNOWN', out)
        self.assertIn(why, ' '.join(out['unknown']))

    def test_the_identity_is_carried(self):
        out = cv.combine('X2', PASS_FAULT, PASS_TWIN)
        self.assertEqual(out['run'], IDENT)

    def test_a_twin_from_another_run(self):
        for k, other in (('product_sha', 'abcdef0'), ('runner_sha', 'abcdef0'), ('scenario', 'scenarios/v3block/x8-feature-skew.yaml'),
                         ('scenario_sha256', 'f' * 64), ('seed', '7'), ('box_class', 'd8s_v5')):
            with self.subTest(field=k):
                self.assertUnknown(cv.combine('X2', PASS_FAULT, run('PASS', 'none', **{k: other})), 'twin from another run')

    def test_a_fault_run_without_its_identity(self):
        f = dict(PASS_FAULT)
        del f['run']
        self.assertUnknown(cv.combine('X2', f, PASS_TWIN), 'identity not recorded')

    def test_a_twin_without_its_identity(self):
        t = dict(PASS_TWIN)
        del t['run']
        self.assertUnknown(cv.combine('X2', PASS_FAULT, t), 'identity not recorded')

    def test_an_identity_missing_a_field(self):
        for k in ('product_sha', 'runner_sha', 'scenario', 'scenario_sha256', 'box_class'):
            with self.subTest(field=k):
                self.assertUnknown(cv.combine('X2', run('PASS', 'hold', **{k: ''}), run('PASS', 'none', **{k: ''})),
                                   'identity not recorded')

    def test_a_single_run_cell_needs_its_identity_too(self):
        self.assertUnknown(cv.combine('X7', {'verdict': 'PASS', 'fail': [], 'unknown': []}, None), 'identity not recorded')

    def test_a_fault_fail_stands_whatever_the_twin(self):
        out = cv.combine('X2', run('FAIL', 'hold', fail=['x']), run('PASS', 'none', product_sha='abcdef0'))
        self.assertEqual(out['verdict'], 'FAIL', out)


class Mutations(unittest.TestCase):
    """Each branch of combine switched off must turn a control red."""

    def red_controls(self):
        suite = unittest.TestSuite()
        for cls in (RedFail, RedUnknown, RedIdentity):
            suite.addTests(unittest.defaultTestLoader.loadTestsFromTestCase(cls))
        r = unittest.TestResult()
        suite.run(r)
        return len(r.failures) + len(r.errors)

    def test_controls_green_unmutated(self):
        self.assertEqual(self.red_controls(), 0)

    def test_each_check_is_load_bearing(self):
        for name in cv.CHECKS:
            with self.subTest(check=name), mock.patch.dict(cv.DISABLED, {name: True}):
                self.assertGreater(self.red_controls(), 0, 'disabling %s left every control green' % name)


class Cli(unittest.TestCase):
    def test_cli_writes_the_cell_and_exits_by_verdict(self):
        here = os.path.dirname(os.path.abspath(__file__))
        with tempfile.TemporaryDirectory() as d:
            f, t, o = (os.path.join(d, n) for n in ('f.json', 't.json', 'o.json'))
            for p, j in ((f, PASS_FAULT), (t, run('UNKNOWN', 'none', unknown=['x']))):
                with open(p, 'w', encoding='utf-8') as fh:
                    json.dump(j, fh)
            r = subprocess.run([sys.executable, '-I', os.path.join(here, 'cell_verdict.py'), '--cell', 'X2',
                                '--fault', f, '--twin', t, '--json', o], capture_output=True, text=True)
            self.assertEqual(r.returncode, 1, r.stderr)
            with open(o, encoding='utf-8') as fh:
                self.assertEqual(json.load(fh)['verdict'], 'UNKNOWN')


if __name__ == '__main__':
    unittest.main()
