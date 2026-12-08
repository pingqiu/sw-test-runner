"""Controls of the overload judge's renewal cell (L-3, CELLS-L3 r1): the seeded
history of test_overload_judge (real probe holders, a baseline and a 2x step)
beside a seeded renewer record file per step (synthetic holders renewing on
the product's schedule: the next renewal a third of the time left after each
reply). Green: ok renewals and a typed BARRIER refusal. Reds, each moving its
own line: an untyped renewal timeout (L3), a refusal with no detail, i.e.
OTHER (L3), ok-but-late renewals 21 s apart against a 20 s grant (R1), the
product guard's own fence (R1), and the ruling's added control: at 2x (2N),
one volume's renewal times out at 2 s three times in a row and its lease
lapses (L3 and R1 both FAIL)."""
import contextlib
import inspect
import io
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import overload_judge as oj
import test_overload_judge as base

TOOL = Path(__file__).resolve().parent / 'overload_judge.py'
S = 10**9
MS = 10**6
T0 = 1_765_000_000 * S     # the renewer host's wall clock at its start
VALID = 20 * S             # valid_for at the defaults (30 s lease less half the 20 s skew bound)
RTT = 5 * MS


class Renewer:
    """A seeded renewer record file: start, assigned, renewals, stop."""

    def __init__(self, n, span=300 * S):
        self.recs = [{'op': 'start', 'start_ns': T0, 'code': 'ok', 'count': n}]
        self.n, self.span = n, span
        self.vols = ['s%04d' % (k + 1) for k in range(n)]

    def schedule(self, skip=None, answer=None):
        """Every volume renews on the product's schedule from its own offset;
        answer(volume, k, t) may replace the k-th renewal's record fields
        (a failed renewal is retried after a third of the time left)."""
        for j, v in enumerate(self.vols):
            self.recs.append({'op': 'assigned', 'volume': v, 'epoch': 1, 'start_ns': T0 + j * MS, 'code': 'ok'})
            t, k, until = T0 + S + j * 3 * MS, 0, None
            while t < T0 + self.span:
                r = {'op': 'renew', 'volume': v, 'server': 'syn-' + v, 'replica': 'r1', 'epoch': 1,
                     'start_ns': t, 'end_ns': t + RTT, 'code': 'ok', 'grpc_code': 'OK', 'valid_for_ns': VALID}
                if answer:
                    r.update(answer(v, k, t) or {})
                if not (skip and skip(v, k)):
                    self.recs.append(r)
                end = r['end_ns']
                if r['code'] == 'ok':
                    until = r['start_ns'] + r['valid_for_ns']
                left = (until - end) if until else VALID
                t = end + max(left // 3, 50 * MS)
                k += 1
        return self

    def stop(self, at=None):
        self.recs.append({'op': 'stop', 'start_ns': at or T0 + self.span, 'code': 'ok'})
        return self

    def lines(self):
        return [json.dumps(r) for r in sorted(self.recs, key=lambda r: r['start_ns'])]


def judge(renewer, step='2x', **kw):
    return base.judge(base.run_seed(), step=step, cell='renewal', renewals=renewer.lines() if renewer else None, **kw)


def verdicts(out):
    return {k: v['verdict'] for k, v in out['lines'].items()}


def deadline(v, k, t):
    return {'code': '', 'grpc_code': 'DeadlineExceeded', 'end_ns': t + 2 * S, 'valid_for_ns': 0, 'error': 'context deadline exceeded'}


class Green(unittest.TestCase):
    def test_ok_renewals_and_a_typed_barrier_pass_every_line(self):
        def answer(v, k, t):
            if v == 's0002' and k == 0:
                return {'code': 'lease_barrier', 'grpc_code': 'FailedPrecondition', 'refusal_kind': 'BARRIER', 'retry_after_ns': 500 * MS, 'valid_for_ns': 0}
        out = judge(Renewer(4).schedule(answer=answer).stop())
        self.assertEqual(verdicts(out), {'L1': 'PASS', 'L2': 'PASS', 'L3': 'PASS', 'L4': 'PASS', 'R1': 'PASS', 'COVERAGE': 'PASS'}, out)
        self.assertTrue(any('lease_barrier 1' in f for f in out['lines']['L3']['findings']), out['lines']['L3'])
        obs = out['observations']['renewal']
        self.assertEqual(obs['x7_floor_s'], 4.6)
        # V 20 s, R 5 ms: V_min = (2/3)(19.995) = 13.33 s; S <= 13.33 - 2.4 - 0.0075
        self.assertAlmostEqual(obs['implied_restart_budget_s'], 10.923, places=2)

    def test_a_typed_moved_on_a_synthetic_holder_passes_l3_and_is_named(self):
        def moved(v, k, t):
            if (v, k) == ('s0001', 3):
                return {'code': 'lease_moved', 'grpc_code': 'FailedPrecondition', 'refusal_kind': 'MOVED', 'valid_for_ns': 0}
        out = judge(Renewer(4).schedule(answer=moved).stop())
        self.assertEqual(out['lines']['L3']['verdict'], 'PASS', out['lines']['L3'])
        self.assertTrue(any(f.startswith('unexpected on synthetic holders') and 'lease_moved 1' in f for f in out['lines']['L3']['findings']), out['lines']['L3'])

    def test_the_baseline_step_judges_r1_and_marks_l4_not_applicable(self):
        out = judge(Renewer(4).schedule().stop(), step='baseline')
        self.assertNotIn('L4', out['lines'])
        self.assertIn('L4', out['not_applicable'])
        self.assertEqual(out['lines']['R1']['verdict'], 'PASS', out)

    def test_a_renewal_cancelled_by_the_renewers_stop_is_not_judged(self):
        r = Renewer(2).schedule()
        stop = T0 + 300 * S
        r.recs.append({'op': 'renew', 'volume': 's0001', 'epoch': 1, 'start_ns': stop - 1 * MS, 'end_ns': stop + 2 * MS,
                       'code': '', 'grpc_code': 'Canceled', 'error': 'context canceled'})
        r.recs.append({'op': 'fence', 'volume': 's0001', 'start_ns': stop + 3 * MS, 'cause': 'shutdown requested (context cancelled)', 'declared': True})
        out = judge(r.stop(stop))
        self.assertEqual(out['lines']['L3']['verdict'], 'PASS', out['lines']['L3'])
        self.assertEqual(out['lines']['R1']['verdict'], 'PASS', out['lines']['R1'])


class Red(unittest.TestCase):
    def assertLines(self, out, want):
        got = {k: v for k, v in verdicts(out).items() if v != 'PASS'}
        self.assertEqual(got, want, out['lines'])

    def test_red_an_untyped_renewal_timeout_fails_l3(self):
        out = judge(Renewer(4).schedule(answer=lambda v, k, t: deadline(v, k, t) if (v, k) == ('s0003', 5) else None).stop())
        self.assertLines(out, {'L3': 'FAIL'})
        self.assertTrue(any('DeadlineExceeded' in f and 'no typed refusal' in f for f in out['lines']['L3']['findings']), out['lines']['L3'])

    def test_red_a_refusal_with_no_detail_other_fails_l3(self):
        def other(v, k, t):
            if (v, k) == ('s0001', 3):
                return {'code': '', 'grpc_code': 'FailedPrecondition', 'valid_for_ns': 0, 'error': 'workspace lease: server identity does not match the current holder'}
        self.assertLines(judge(Renewer(4).schedule(answer=other).stop()), {'L3': 'FAIL'})

    def test_red_a_code_not_in_the_outcomes_table_fails_l3(self):
        def odd(v, k, t):
            if (v, k) == ('s0001', 3):
                return {'code': 'lease_somehow', 'grpc_code': 'FailedPrecondition', 'valid_for_ns': 0}
        self.assertLines(judge(Renewer(4).schedule(answer=odd).stop()), {'L3': 'FAIL'})

    def test_red_ok_but_late_renewals_21_s_apart_fail_r1(self):
        r = Renewer(2)
        r.recs.append({'op': 'assigned', 'volume': 's0009', 'epoch': 1, 'start_ns': T0, 'code': 'ok'})
        for k in range(10):
            t = T0 + S + k * 21 * S
            r.recs.append({'op': 'renew', 'volume': 's0009', 'epoch': 1, 'start_ns': t, 'end_ns': t + RTT, 'code': 'ok', 'grpc_code': 'OK', 'valid_for_ns': VALID})
        r.schedule()
        r.n = r.recs[0]['count'] = 3
        out = judge(r.stop(T0 + 211 * S + 2 * S))
        self.assertLines(out, {'R1': 'FAIL'})
        self.assertTrue(any('lease of s0009 lapsed' in f for f in out['lines']['R1']['findings']), out['lines']['R1'])

    def test_red_the_product_guards_own_fence_fails_r1(self):
        r = Renewer(3).schedule()
        r.recs.append({'op': 'fence', 'volume': 's0002', 'start_ns': T0 + 150 * S, 'cause': 'lease expired at ... without a successful renewal', 'declared': False})
        out = judge(r.stop())
        self.assertEqual(out['lines']['R1']['verdict'], 'FAIL', out['lines']['R1'])

    def test_red_at_2x_three_timeouts_in_a_row_lapse_the_lease_l3_and_r1_fail(self):
        # 2x = 2N; one volume's renewals time out at the 2 s renewal timeout
        # three times in a row (from its 10th renewal), and its grant runs out.
        def timeouts(v, k, t):
            if v == 's0005' and k >= 10:
                return deadline(v, k, t)
        out = judge(Renewer(8).schedule(answer=timeouts).stop())
        self.assertLines(out, {'L3': 'FAIL', 'R1': 'FAIL'})
        self.assertTrue(any('lease of s0005 lapsed' in f for f in out['lines']['R1']['findings']), out['lines']['R1'])

    def test_a_volume_that_never_held_a_lease_is_unknown(self):
        r = Renewer(2).schedule()
        r.recs.append({'op': 'assigned', 'volume': 's0042', 'epoch': 1, 'start_ns': T0 + MS, 'code': 'ok'})
        out = judge(r.stop())
        self.assertLines(out, {'R1': 'UNKNOWN'})

    def test_no_renewer_records_leaves_the_step_unjudged(self):
        out = judge(None)
        self.assertEqual(out['verdict'], 'UNKNOWN')
        self.assertTrue(any('--renewals' in f for f in out['lines']['R1']['findings']), out['lines'])

    def test_a_renewer_file_without_its_stop_record_is_unknown(self):
        out = judge(Renewer(2).schedule())
        self.assertEqual(out['lines']['R1']['verdict'], 'UNKNOWN', out['lines'])


class RealRenewer(unittest.TestCase):
    """testdata/l3-renewals-smoke.jsonl: v3renew's own records from a local
    smoke (blockmaster at product d0504edd4, weed 4.56, 3 synthetic holders,
    60 s): every renewal ok on the product's schedule (start to start about
    6.67 s, a third of the 20 s validity), the fences at the stop declared."""

    def test_the_real_renewers_records_judge_clean(self):
        lines = (Path(__file__).resolve().parent / 'testdata' / 'l3-renewals-smoke.jsonl').read_text(encoding='utf-8').splitlines()
        out = base.judge(base.run_seed(), step='2x', cell='renewal', renewals=lines)
        self.assertEqual(out['lines']['R1']['verdict'], 'PASS', out['lines']['R1'])
        self.assertEqual(out['lines']['L3']['verdict'], 'PASS', out['lines']['L3'])
        obs = out['observations']['renewal']
        self.assertEqual((obs['renewals'], obs['ok'], obs['valid_for_s_median']), (27, 27, 20.0), obs)


class Tool(unittest.TestCase):
    def test_the_command_line_reads_the_renewals_and_exits_by_the_verdict(self):
        with tempfile.TemporaryDirectory() as d:
            h, b, ren = Path(d, 'h.jsonl'), Path(d, 'b.json'), Path(d, 'r.jsonl')
            h.write_text('\n'.join(base.lines_of(base.run_seed())) + '\n')
            b.write_text(json.dumps(base.BUDGETS))
            r = Renewer(2).schedule(answer=lambda v, k, t: deadline(v, k, t) if (v, k) == ('s0001', 4) else None).stop()
            ren.write_text('\n'.join(r.lines()) + '\n')
            p = subprocess.run([sys.executable, '-I', str(TOOL), str(h), '--step', '2x', '--budgets', str(b), '--cell', 'renewal', '--renewals', str(ren)],
                               capture_output=True, text=True)
            # L1 runs the real history checkers here; L3's untyped renewal is a FAIL whatever L1 answers.
            self.assertEqual(p.returncode, 1, p.stdout + p.stderr)
            self.assertEqual(json.loads(p.stdout)['lines']['L3']['verdict'], 'FAIL')



def busy(v, k, t):
    """The v1.1.3 known issue as the renewer records it: the re-grant's
    untyped refusal (FailedPrecondition, no WorkspaceLeaseRefusal kind) with
    exactly REGRANT_BUSY's text."""
    return {'code': '', 'grpc_code': 'FailedPrecondition', 'valid_for_ns': 0, 'error': oj.REGRANT_BUSY}


class KnownIssue(unittest.TestCase):
    """OWNER 144: the untyped re-grant busy answer is the v1.1.3 known issue.
    The renewal cell counts it (the typed record first: FailedPrecondition,
    no refusal kind; then the exact text), never PASSes L3 on it, and every
    other untyped answer still FAILs."""

    def run_with(self, answer):
        return judge(Renewer(4).schedule(answer=answer).stop())

    def test_only_the_known_issue_is_known_issue_never_pass(self):
        out = self.run_with(lambda v, k, t: busy(v, k, t) if k == 0 else None)
        self.assertEqual(out['lines']['L3']['verdict'], oj.KNOWN_ISSUE, out['lines']['L3'])
        self.assertEqual(out['verdict'], oj.KNOWN_ISSUE, out)
        self.assertEqual(out['summary'], oj.KNOWN_ISSUE_SUMMARY)
        self.assertEqual(out['known_issues']['regrant_writer_busy']['count'], 4)
        self.assertTrue(any(oj.REGRANT_BUSY_RULING in f for f in out['lines']['L3']['findings']), out['lines']['L3'])

    def test_another_untyped_answer_beside_it_still_fails(self):
        def mixed(v, k, t):
            if k == 0:
                return busy(v, k, t)
            if (v, k) == ('s0002', 4):
                return deadline(v, k, t)
        out = self.run_with(mixed)
        self.assertEqual(out['lines']['L3']['verdict'], 'FAIL', out['lines']['L3'])
        self.assertEqual(out['known_issues']['regrant_writer_busy']['count'], 4)

    def test_near_misses_of_the_record_or_text_fail(self):
        for name, rec in {
            'text with a suffix': dict(busy(0, 0, 0), error=oj.REGRANT_BUSY + ' now'),
            'text as a substring': dict(busy(0, 0, 0), error='x: ' + oj.REGRANT_BUSY),
            'another status code': dict(busy(0, 0, 0), grpc_code='Unavailable'),
            'with a refusal kind': dict(busy(0, 0, 0), refusal_kind='OTHER'),
        }.items():
            with self.subTest(name):
                out = self.run_with(lambda v, k, t, rec=rec: rec if (v, k) == ('s0001', 2) else None)
                self.assertEqual(out['lines']['L3']['verdict'], 'FAIL', out['lines']['L3'])
                self.assertEqual(out['known_issues']['regrant_writer_busy']['count'], 0)

    def test_a_clean_step_reports_a_zero_count_and_passes(self):
        out = self.run_with(None)
        self.assertEqual(out['lines']['L3']['verdict'], 'PASS', out['lines']['L3'])
        self.assertEqual(out['known_issues']['regrant_writer_busy']['count'], 0)

    def test_the_command_line_reports_the_renewal_l3_known_issue(self):
        with tempfile.TemporaryDirectory() as d:
            h, b, ren = Path(d, 'h.jsonl'), Path(d, 'b.json'), Path(d, 'r.jsonl')
            h.write_text('\n'.join(base.lines_of(base.run_seed())) + '\n')
            b.write_text(json.dumps(base.BUDGETS))
            ren.write_text('\n'.join(Renewer(2).schedule(answer=lambda v, k, t: busy(v, k, t) if k == 0 else None).stop().lines()) + '\n')
            p = subprocess.run([sys.executable, '-I', str(TOOL), str(h), '--step', '2x', '--budgets', str(b), '--cell', 'renewal', '--renewals', str(ren)],
                               capture_output=True, text=True)
            got = json.loads(p.stdout)
            # L1 runs the real history checkers on the seeded history here;
            # the renewal L3 is KNOWN_ISSUE whatever L1 answers.
            self.assertEqual(got['lines']['L3']['verdict'], oj.KNOWN_ISSUE, got['lines']['L3'])

    def test_the_command_lines_main_exits_4_when_the_step_is_known_issue(self):
        # The command line's own main (argument parsing, the files, the exit
        # mapping), with the history checkers answering PASS so the only
        # non-PASS line is the renewal L3: the step is KNOWN_ISSUE and the
        # exit code is 4, unconditionally.
        with tempfile.TemporaryDirectory() as d:
            h, b, ren = Path(d, 'h.jsonl'), Path(d, 'b.json'), Path(d, 'r.jsonl')
            h.write_text('\n'.join(base.lines_of(base.run_seed())) + '\n')
            b.write_text(json.dumps(base.BUDGETS))
            ren.write_text('\n'.join(Renewer(2).schedule(answer=lambda v, k, t: busy(v, k, t) if k == 0 else None).stop().lines()) + '\n')
            # judge binds safety=run_safety as a default: replace that default.
            names = list(inspect.signature(oj.judge).parameters)
            saved = oj.judge.__defaults__
            k = names.index('safety') - (len(names) - len(saved))
            oj.judge.__defaults__ = saved[:k] + (base.safety_pass,) + saved[k + 1:]
            out = io.StringIO()
            try:
                with contextlib.redirect_stdout(out):
                    code = oj.main([str(h), '--step', '2x', '--budgets', str(b), '--cell', 'renewal', '--renewals', str(ren)])
            finally:
                oj.judge.__defaults__ = saved
            got = json.loads(out.getvalue())
            self.assertEqual(got['verdict'], oj.KNOWN_ISSUE, got)
            self.assertEqual(got['summary'], oj.KNOWN_ISSUE_SUMMARY)
            self.assertEqual(code, 4, got)


class TypedBusy(unittest.TestCase):
    def run_busy(self, answer, fixed):
        build = base.run_seed(edit=lambda seed: seed.observe(0, 'run_header', {
            'product_sha': 'a' * 40, 'typed_busy_build': fixed,
            'blockmaster_go_env': 'GOFLAGS= GOENV=off GOWORK=off',
            'product_contains': ['7ee43b691f7d887c4e34d1adecdfd2cefd85689e'],
        }))
        renewals = Renewer(4).schedule(
            answer=lambda v, k, t: answer(v, k, t) if (v, k) == ('s0001', 0) else None,
        ).stop()
        return base.judge(build, cell='renewal', renewals=renewals.lines())

    def test_typed_busy_is_a_declared_refusal_on_a_fixed_build(self):
        out = self.run_busy(lambda v, k, t: dict(
            busy(v, k, t), code='lease_busy', refusal_kind='BUSY', retry_after_ns=200 * MS,
        ), True)
        self.assertEqual(out['lines']['L3']['verdict'], 'PASS', out['lines']['L3'])
        self.assertTrue(any('lease_busy 1' in item for item in out['lines']['L3']['findings']))
        self.assertNotIn('known_issues', out)

    def test_untyped_busy_fails_on_fixed_build_and_still_waives_legacy(self):
        fixed = self.run_busy(busy, True)
        self.assertEqual(fixed['lines']['L3']['verdict'], 'FAIL', fixed['lines']['L3'])
        self.assertNotIn('known_issues', fixed)
        legacy = self.run_busy(busy, False)
        self.assertEqual(legacy['lines']['L3']['verdict'], 'KNOWN_ISSUE', legacy['lines']['L3'])


    def test_renewer_descriptor_alone_does_not_disable_waiver(self):
        ren = Renewer(4).schedule(answer=lambda v, k, t: busy(v, k, t) if k == 0 else None).stop()
        ren.recs[0]['typed_busy_build'] = True
        ren.recs[0]['busy_descriptor'] = True
        out = judge(ren)
        self.assertEqual(out['lines']['L3']['verdict'], 'KNOWN_ISSUE', out['lines']['L3'])
        self.assertIn('known_issues', out)


if __name__ == '__main__':
    unittest.main()
