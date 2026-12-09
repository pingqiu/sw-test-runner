"""Controls of the overload judge (overload_judge.py): one seeded run of a
baseline step and a 2x step that passes every line (typed refusals only),
then one seeded defect per rule, each moving its own line: an untyped
timeout, a relaunch loop, recovery at 75 s, a 2x p99 at 11x the baseline,
a probe gap of 30 s, a spent busy budget. The safety line (L1) is the
history checkers' own; most controls give it a fixed answer so each control
moves one line, and its own tests run the real checkers."""
import copy
import json
import os
import subprocess
import sys
import tempfile
import time
import re
import unittest
from pathlib import Path

import overload_judge as oj

TOOL = Path(__file__).resolve().parent / 'overload_judge.py'
FIXTURE = Path(__file__).resolve().parent / 'testdata' / 'm0-history.jsonl'
S = 10**9
MS = 10**6
MIB = 2**20
VOLS = ('v001', 'v002')
BASE = (10 * S, 310 * S)      # the baseline step
STEP2X = (400 * S, 700 * S)   # the 2x step
END = 800 * S                 # the history's end record

BUDGETS = {'min_samples': 10, 'rss_mib_max': 256, 'rss_slope_mib_h_max': 10000, 'host_mem_pct_max': 80, 'fds_max': 1000}


def safety_pass(lines):
    return {'verdict': 'PASS', 'findings': []}


class Seed:
    """A seeded history, built as timed events and then numbered."""

    def __init__(self):
        self.ev = []   # (t, order, record, key, of_key)
        self.n = 0
        self.end = END

    def _add(self, t, rec, key=None, of=None):
        self.n += 1
        self.ev.append((t, self.n, rec, key, of))

    def observe(self, t, verb, result, volume=''):
        self._add(t, {'kind': 'observe', 'client': 'runner', 'verb': verb, 'volume': volume, 'result': result})

    def op(self, t, verb, volume, lat, outcome='ok', result=None, args=None, op='HolderInterface.Write'):
        key = ('op', self.n + 1)
        self._add(t, {'kind': 'invoke', 'client': 'c1', 'op': op, 'verb': verb, 'volume': volume, 'args': dict(args or {})}, key=key)
        if lat is not None:
            result = dict(result or {})
            if outcome == 'ok' and verb in ('read', 'write'):
                if verb + '_ns_unread' not in result:
                    result.setdefault(verb + '_ns', lat)
                result.setdefault(verb + '_wait_ns', lat)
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
        out.append({'seq': len(out) + 1, 'kind': 'end', 'mono_ns': self.end})
        return out


# L-1 run 2e41, original snapshot invoke and completion.
L1_NO_PROGRESS_INVOKE = {
    'seq': 451936, 'kind': 'invoke', 'client': 'c1', 'op': 'SnapshotRemoval.Commit',
    'verb': 'snapshot', 'volume': 'v001', 'mono_ns': 11372144365748,
    'args': {'attempt': 1, 'name': 'churn-l1rrated9d1e0f89-2x-312301-1106',
             'request': 'v001-churn-l1rrated9d1e0f89-2x-312301-1106'},
}
L1_NO_PROGRESS_ANSWER = {
    'seq': 451952, 'kind': 'complete', 'of': 451936, 'client': 'c1',
    'op': 'SnapshotRemoval.Commit', 'verb': 'snapshot', 'volume': 'v001',
    'mono_ns': 11372363832827, 'outcome': 'unknown',
    'result': {'code': 'no_progress', 'detail': 'no_progress: snapshot stalled; repeat with --request-id v001-churn-l1rrated9d1e0f89-2x-312301-1106'},
}


class SnapshotSettlement(unittest.TestCase):
    def setUp(self):
        self.rows = oj.load_outcomes(oj.DEFAULT_PRODUCT)

    def judge(self, *followups):
        recs = [L1_NO_PROGRESS_INVOKE, L1_NO_PROGRESS_ANSWER, *followups]
        return oj.l3(recs, 11372000000000, 11378000000000, 'baseline', self.rows, None)

    def test_l1_no_progress_is_typed_but_unsettled(self):
        rows = oj.table_row(self.rows, 'snapshot', oj.code_of(L1_NO_PROGRESS_ANSWER))
        self.assertEqual(len(rows), 1)
        self.assertEqual(rows[0]['outcome'], 'unknown')
        verdict = self.judge()
        self.assertEqual(verdict['verdict'], 'FAIL')
        self.assertIn('451952', ' '.join(verdict['findings']))
        self.assertIn('unsettled', ' '.join(verdict['findings']))

    def test_only_a_settled_same_request_can_replace_no_progress(self):
        for changed, final, expected in (
            ({}, 'ok', 'PASS'),
            ({'request': 'another-id'}, 'ok', 'FAIL'),
            ({'attempt': 1}, 'ok', 'FAIL'),
            ({'attempt': 3}, 'ok', 'FAIL'),
            ({}, 'unknown', 'FAIL'),
        ):
            with self.subTest(changed=changed, final=final):
                retry = dict(L1_NO_PROGRESS_INVOKE, seq=451960, mono_ns=11373400000000,
                             args={**L1_NO_PROGRESS_INVOKE['args'], 'attempt': 2, **changed})
                answer = dict(L1_NO_PROGRESS_ANSWER, seq=451961, of=451960, mono_ns=11373500000000,
                              outcome=final, result={} if final == 'ok' else {'code': 'no_progress'})
                self.assertEqual(self.judge(retry, answer)['verdict'], expected)


    def test_snapshot_settled_after_its_budget_is_still_a_failure(self):
        retry = dict(L1_NO_PROGRESS_INVOKE, seq=451960,
                     mono_ns=L1_NO_PROGRESS_ANSWER['mono_ns'] + 290 * S,
                     args={**L1_NO_PROGRESS_INVOKE['args'], 'attempt': 2})
        answer = dict(L1_NO_PROGRESS_ANSWER, seq=451961, of=451960,
                      mono_ns=L1_NO_PROGRESS_ANSWER['mono_ns'] + 301 * S,
                      outcome='ok', result={})
        verdict = self.judge(retry, answer)
        self.assertEqual(verdict['verdict'], 'FAIL')
        self.assertIn('unsettled', ' '.join(verdict['findings']))

    def test_snapshot_settles_after_the_plateau_stop(self):
        retry = dict(L1_NO_PROGRESS_INVOKE, seq=451960, mono_ns=11379000000000,
                     args={**L1_NO_PROGRESS_INVOKE['args'], 'attempt': 2})
        answer = dict(L1_NO_PROGRESS_ANSWER, seq=451961, of=451960, mono_ns=11380000000000,
                      outcome='ok', result={})
        self.assertEqual(self.judge(retry, answer)['verdict'], 'PASS')
        ops = oj.product_ops([L1_NO_PROGRESS_INVOKE, L1_NO_PROGRESS_ANSWER, retry, answer])
        lo, hi = 11372000000000, 11378000000000
        settled = oj.settle_snapshot_replays(ops, lo, hi)
        self.assertEqual({kind: [wall for wall, _, _ in samples]
                          for kind, samples in oj.ok_latency_records(settled, lo, hi).items()},
                         {'snapshot': [answer['mono_ns'] - L1_NO_PROGRESS_INVOKE['mono_ns']]})


def run_seed(lat2x=15 * MS, edit=None, probe_skip=None, after_stop='ok', fail_from=STEP2X[1]):
    """The green run: a baseline step (load at 2 ms) and a 2x step (load at
    lat2x), each 300 s, on two volumes. A probe series (one read, one write
    per volume every 10 s) runs from 5 s to 795 s and answers ok; resource
    samples every 10 s; in the 2x step the cuts answer remote_full and the
    snapshot deletes layout_busy (typed, from the outcomes table); after
    each step's stop each volume's next snapshot delete answers ok.
    after_stop(volume, t) answers the probes invoked after fail_from;
    probe_skip(volume, t) drops a probe; edit(seed) adds records."""
    s = Seed()
    s.observe(0, 'probe_series', {'every_seconds': 10, 'volumes': list(VOLS)})
    s.observe(0, 'resource_sampling_start', {'interval_seconds': 10, 'duration_seconds': 900})
    for name, (a, b) in (('baseline', BASE), ('2x', STEP2X)):
        s.observe(a, 'load_step', {'step': name, 'edge': 'start'})
        s.observe(b, 'load_step', {'step': name, 'edge': 'stop'})

    def lat(t):
        return lat2x if STEP2X[0] <= t <= STEP2X[1] else 2 * MS

    for k in range(80):
        t = 5 * S + k * 10 * S
        for i, v in enumerate(VOLS):
            if probe_skip and probe_skip(v, t):
                continue
            outcome, res = 'ok', {}
            if after_stop != 'ok' and t > fail_from:
                outcome, res = after_stop(v, t)
            s.op(t + i * MS, 'write', v, lat(t), outcome=outcome, result=res, args={'probe': True, 'lba': 7, 'sha256': 'p%d' % k})
            s.op(t + 3 * S + i * MS, 'read', v, lat(t), outcome=outcome, result=dict(res) if outcome != 'ok' else {'sha256': 'p%d' % k},
                 args={'probe': True, 'lba': 7}, op='Guest.Read')
    # the load: 150 writes and 150 reads in each step
    for a, b in (BASE, STEP2X):
        for j in range(150):
            t = a + S + j * 2 * S
            v = VOLS[j % 2]
            s.op(t, 'write', v, lat(t), args={'lba': 100 + j, 'sha256': 'w%d' % j})
            s.op(t + S // 2, 'read', v, lat(t), result={'sha256': 'w%d' % j}, args={'lba': 100 + j}, op='Guest.Read')
    # typed refusals in the 2x step
    for j in range(10):
        t = STEP2X[0] + 7 * S + j * 25 * S
        s.op(t, 'cut', 'v001', 300 * MS, outcome='unknown', result={'code': 'remote_full', 'detail': 'store full'}, op='HolderInterface.Commit')
        s.op(t + S, 'snapshot_delete', 'v002', 200 * MS, outcome='unknown', result={'code': 'layout_busy', 'detail': 'busy'},
             args={'name': 's%d' % j}, op='SnapshotRemoval.DeleteSnap')
    # no intent left: each volume's next snapshot delete after the stop
    for stop in (BASE[1], STEP2X[1]):
        for i, v in enumerate(VOLS):
            s.op(stop + 4 * S + i * S, 'snapshot_delete', v, 100 * MS, args={'name': 'after%d' % (stop // S)}, op='SnapshotRemoval.DeleteSnap')
    # resource samples: one holder per volume and the host, every 10 s
    for k in range(80):
        t = k * 10 * S + 2 * S
        for i, v in enumerate(VOLS):
            s.observe(t, 'resource_sample', {'kind': 'holder', 'tick': k, 'holder': 'blockvolume-h%d' % i, 'volume': v, 'state': 'active',
                                             'pid': 100 + i, 'start': 5, 'rss_bytes': 60 * MIB, 'fds': 40, 'threads': 12, 'unread': []}, volume=v)
        s.observe(t, 'resource_sample', {'kind': 'host', 'tick': k, 'state': 'active', 'mem_total': 64 * 2**30, 'mem_available': 40 * 2**30})
    if edit:
        edit(s)
    return s.records()


def lines_of(recs):
    return [json.dumps(r) for r in recs]


def judge(recs, step='2x', safety=safety_pass, budgets=None, **kw):
    return oj.judge(lines_of(recs), step, dict(BUDGETS, **(budgets or {})), safety=safety, **kw)


def verdicts(out):
    return {k: v['verdict'] for k, v in out['lines'].items()}


class Green(unittest.TestCase):
    def test_typed_refusals_only_passes_every_line(self):
        out = judge(run_seed())
        self.assertEqual(verdicts(out), {'L1': 'PASS', 'L2': 'PASS', 'L3': 'PASS', 'L4': 'PASS', 'COVERAGE': 'PASS'}, out)
        self.assertEqual(out['verdict'], 'PASS')

    def test_the_baseline_step_passes_without_a_latency_bound(self):
        out = judge(run_seed(), step='baseline')
        self.assertEqual(out['verdict'], 'PASS', out)


class Red(unittest.TestCase):
    def assertOnly(self, out, line, want):
        got = verdicts(out)
        self.assertEqual(got[line], want, out['lines'][line])
        others = {k: v for k, v in got.items() if k != line and v != 'PASS'}
        self.assertEqual(others, {}, 'other lines moved: %s' % out['lines'])
        self.assertEqual(out['verdict'], want)

    def test_red_an_untyped_timeout_in_the_2x_step_fails(self):
        def edit(s):
            s.op(STEP2X[0] + 100 * S, 'cut', 'v002', 30 * S, outcome='unknown', result={'detail': 'runner deadline 30s: abandoned'},
                 op='HolderInterface.Commit')
        out = judge(run_seed(edit=edit))
        self.assertOnly(out, 'L3', 'FAIL')
        self.assertTrue(any('no code' in f for f in out['lines']['L3']['findings']), out['lines']['L3'])

    def test_red_an_answer_never_completed_fails(self):
        def edit(s):
            s.op(STEP2X[0] + 100 * S, 'cut', 'v002', None, op='HolderInterface.Commit')
        self.assertEqual(judge(run_seed(edit=edit))['lines']['L3']['verdict'], 'FAIL')

    def test_red_a_code_not_in_the_outcomes_table_fails(self):
        def edit(s):
            s.op(STEP2X[0] + 100 * S, 'cut', 'v002', S, outcome='unknown', result={'code': 'disk_on_fire'}, op='HolderInterface.Commit')
        self.assertOnly(judge(run_seed(edit=edit)), 'L3', 'FAIL')

    def test_a_code_with_no_product_emitter_is_typed_and_contradicts_its_row(self):
        # queue_full on a cut: the outcomes table says no product path emits
        # it. It names the resource, so L3 takes it as typed; the observation
        # proves the table's reading wrong, a separate named finding.
        def edit(s):
            s.op(STEP2X[0] + 100 * S, 'cut', 'v002', S, outcome='unknown', result={'code': 'queue_full'}, op='HolderInterface.Commit')
        out = judge(run_seed(edit=edit))
        self.assertEqual(out['verdict'], 'PASS', out)
        rc = out['outcomes_row_contradicted']
        self.assertEqual([(c['verb'], c['code']) for c in rc], [('cut', 'queue_full')], rc)
        self.assertTrue(isinstance(rc[0]['seq'], int) and rc[0]['row'], rc)
        self.assertEqual(judge(run_seed())['outcomes_row_contradicted'], [])

    def test_a_cut_refused_cut_busy_in_the_step_is_typed(self):
        # cut_busy is the cut's admission refusal (a handle limit, a live
        # detach, the capture lock held): nothing is cut, a typed refusal
        def edit(s):
            s.op(STEP2X[0] + 50 * S, 'cut', 'v001', 100 * MS, outcome='refused',
                 result={'code': 'cut_busy', 'detail': 'storage: cut_busy: handles_full'}, op='HolderInterface.Commit')
        out = judge(run_seed(edit=edit))
        self.assertEqual(out['lines']['L3']['verdict'], 'PASS', out['lines']['L3'])

    def test_a_cut_answering_outcome_unknown_in_the_step_is_typed(self):
        # outcome_unknown is the CLI's documented answer when its caller
        # window expires after the cut was possibly admitted (exit 3,
        # recover by poll): the outcome is not known, a typed answer
        def edit(s):
            s.op(STEP2X[0] + 50 * S, 'cut', 'v001', 55 * S, outcome='unknown',
                 result={'code': 'outcome_unknown', 'detail': 'outcome_unknown: cut observation window or explicit deadline expired; id X'},
                 op='HolderInterface.Commit')
        out = judge(run_seed(edit=edit))
        self.assertEqual(out['lines']['L3']['verdict'], 'PASS', out['lines']['L3'])

    def test_red_a_cut_answering_an_unlisted_code_is_still_untyped(self):
        # the control: a code the table does not list still fails L3
        def edit(s):
            s.op(STEP2X[0] + 50 * S, 'cut', 'v001', 100 * MS, outcome='unknown',
                 result={'code': 'no_such_code', 'detail': 'x'}, op='HolderInterface.Commit')
        out = judge(run_seed(edit=edit))
        self.assertEqual(out['lines']['L3']['verdict'], 'FAIL', out['lines']['L3'])

    def test_a_snapshot_delete_answering_not_found_in_the_step_is_typed(self):
        # a name absent at admission is refused not_found and nothing is
        # changed: a typed refusal, not an untyped answer
        def edit(s):
            s.op(STEP2X[0] + 50 * S, 'snapshot_delete', 'v001', 100 * MS, outcome='refused', result={'code': 'not_found'},
                 args={'name': 'gone'}, op='SnapshotRemoval.DeleteSnap')
        out = judge(run_seed(edit=edit))
        self.assertEqual(out['lines']['L3']['verdict'], 'PASS', out['lines']['L3'])

    def test_snapshot_delete_is_not_bound_by_the_baseline_ratio(self):
        # An ok delete on the operation path can include the holder's own
        # resume of up to 30 s: a 2x step's ok p99 jumps by design.
        def edit(s):
            for j in range(120):
                s.op(BASE[0] + S + j * 2 * S, 'snapshot_delete', 'v001', 2 * MS, args={'name': 'b%d' % j}, op='SnapshotRemoval.DeleteSnap')
                s.op(STEP2X[0] + S + j * 2 * S, 'snapshot_delete', 'v001', 25 * S, args={'name': 'x%d' % j}, op='SnapshotRemoval.DeleteSnap')
        out = judge(run_seed(edit=edit))
        self.assertEqual(out['lines']['L3']['verdict'], 'PASS', out['lines']['L3'])
        self.assertTrue(any('snapshot_delete' in f and 'not bound' in f for f in out['lines']['L3']['findings']), out['lines']['L3'])

    def test_red_another_verb_is_still_bound_by_the_ratio(self):
        # the same jump on snapshot (create): one attempt per queued job, no
        # in-product retry, so it stays judged
        def edit(s):
            for j in range(120):
                s.op(BASE[0] + S + j * 2 * S, 'snapshot', 'v001', 2 * MS, args={'name': 'b%d' % j}, op='SnapshotCreation.Create')
                s.op(STEP2X[0] + S + j * 2 * S, 'snapshot', 'v001', 25 * S, args={'name': 'x%d' % j}, op='SnapshotCreation.Create')
        self.assertOnly(judge(run_seed(edit=edit)), 'L3', 'FAIL')

    def test_red_a_2x_p99_at_11x_the_baseline_fails(self):
        out = judge(run_seed(lat2x=22 * MS))
        self.assertOnly(out, 'L3', 'FAIL')
        self.assertTrue(any('p99' in f for f in out['lines']['L3']['findings']), out['lines']['L3'])

    def latency_line(self, out, kind):
        rx = re.compile(r'^latency of %s: p99 [0-9.]+ ms against the baseline p99 [0-9.]+ ms \(bound 10 x = ([0-9.]+) ms\); '
                        r'n (\d+) ok completions, (\d+) over the bound;' % kind)
        line = out['lines']['L3']
        hits = [m for t in line['findings'] + line.get('notes', []) for m in [rx.match(t)] if m]
        self.assertEqual(len(hits), 1, line)
        return float(hits[0].group(1)), int(hits[0].group(2)), int(hits[0].group(3))

    def test_the_latency_line_says_n_and_the_count_over_the_bound(self):
        # Every 2x read at 22 ms over a 2 ms baseline: all of them over the 20 ms bound.
        bound, n, over = self.latency_line(judge(run_seed(lat2x=22 * MS)), 'read')
        self.assertEqual((bound, over), (20.0, n))
        self.assertGreater(n, 0)
        # Within the bound: none over, and the passing note says so too.
        bound, n, over = self.latency_line(judge(run_seed()), 'read')
        self.assertEqual((bound, over), (20.0, 0))

    def test_a_stall_of_four_reads_is_counted_as_four(self):
        # Four reads of 5.05 s (a device lookup's 5 s window) among the step's
        # reads: the line names the four apart from the rest.
        def edit(s):
            for j in range(4):
                s.op(STEP2X[0] + 120 * S + j * 6 * S, 'read', 'v001', 5050 * MS, result={'sha256': 'st%d' % j}, args={'lba': 900 + j}, op='Guest.Read')
        _, n, over = self.latency_line(judge(run_seed(edit=edit)), 'read')
        self.assertEqual(over, 4)
        self.assertGreater(n, 4)

    def test_the_latency_bound_is_only_at_2x(self):
        # the same slow step judged as 1x: latency is not judged
        def rename(recs):
            for r in recs:
                if r.get('verb') == 'load_step' and r['result']['step'] == '2x':
                    r['result']['step'] = '1x'
            return recs
        out = judge(rename(run_seed(lat2x=50 * MS)), step='1x')
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_a_kind_with_fewer_than_100_baseline_completions_is_unknown(self):
        def edit(s):
            for j in range(5):
                s.op(BASE[0] + 50 * S + j * S, 'flush', 'v001', MS, op='Guest.Flush')
                s.op(STEP2X[0] + 50 * S + j * S, 'flush', 'v001', MS, op='Guest.Flush')
        self.assertOnly(judge(run_seed(edit=edit)), 'L3', 'UNKNOWN')

    def test_red_a_relaunch_loop_fails(self):
        def edit(s):
            for j in range(4):
                s.observe(STEP2X[0] + (20 + 30 * j) * S, 'unit_restart',
                          {'volume': 'v001', 'exit_status': 1, 'restart_sec': 5, 'old_pid': str(100 + j), 'new_pid': str(101 + j)})
        out = judge(run_seed(edit=edit))
        self.assertOnly(out, 'L2', 'FAIL')
        self.assertTrue(any('relaunch loop' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])

    def test_three_relaunches_are_not_a_loop_but_each_exit_is_undeclared(self):
        def edit(s):
            for j in range(3):
                s.observe(STEP2X[0] + (20 + 30 * j) * S, 'unit_restart', {'volume': 'v001', 'exit_status': 1, 'old_pid': str(100 + j)})
        out = judge(run_seed(edit=edit))
        self.assertOnly(out, 'L2', 'FAIL')
        self.assertFalse(any('relaunch loop' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])
        self.assertTrue(any('without a declared kill' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])

    def test_an_exit_after_a_declared_kill_passes(self):
        def edit(s):
            s.op(STEP2X[0] + 50 * S, 'kill', '', MS, args={'volume': 'v001', 'process': 'blockvolume-h0'}, op='Env.Kill')
            s.observe(STEP2X[0] + 52 * S, 'holder_exit', {'volume': 'v001', 'exit_status': 137})
        self.assertEqual(judge(run_seed(edit=edit))['lines']['L2']['verdict'], 'PASS')

    def test_red_an_exit_after_a_relaunch_that_followed_a_kill_fails(self):
        def edit(s):
            s.op(STEP2X[0] + 50 * S, 'kill', '', MS, args={'volume': 'v001'}, op='Env.Kill')
            s.op(STEP2X[0] + 60 * S, 'restart', '', S, args={'volume': 'v001'}, op='Env.Restart')
            s.observe(STEP2X[0] + 90 * S, 'holder_exit', {'volume': 'v001', 'exit_status': 2})
        self.assertOnly(judge(run_seed(edit=edit)), 'L2', 'FAIL')

    def test_red_rss_over_its_budget_fails(self):
        def edit(s):
            s.observe(STEP2X[0] + 102 * S, 'resource_sample', {'kind': 'holder', 'tick': 999, 'holder': 'blockvolume-h0', 'volume': 'v001',
                                                               'state': 'active', 'pid': 100, 'start': 5, 'rss_bytes': 400 * MIB, 'fds': 40,
                                                               'unread': []}, volume='v001')
        self.assertOnly(judge(run_seed(edit=edit)), 'L2', 'FAIL')

    def test_red_descriptors_over_their_budget_fail(self):
        def edit(s):
            s.observe(STEP2X[0] + 102 * S, 'resource_sample', {'kind': 'holder', 'tick': 999, 'holder': 'blockvolume-h0', 'volume': 'v001',
                                                               'state': 'active', 'pid': 100, 'start': 5, 'rss_bytes': 60 * MIB, 'fds': 5000,
                                                               'unread': []}, volume='v001')
        self.assertOnly(judge(run_seed(edit=edit)), 'L2', 'FAIL')

    def test_red_recovery_at_75_s_fails(self):
        def after(v, t):   # every probe answers remote_full until 75 s after the stop
            return ('unknown', {'code': 'remote_full'}) if t < STEP2X[1] + 75 * S else ('ok', {})
        out = judge(run_seed(after_stop=after))
        self.assertOnly(out, 'L4', 'FAIL')
        self.assertTrue(any('60 s' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_recovery_at_45_s_passes(self):
        def after(v, t):
            return ('unknown', {'code': 'remote_full'}) if t < STEP2X[1] + 45 * S else ('ok', {})
        self.assertEqual(judge(run_seed(after_stop=after))['verdict'], 'PASS')

    def test_recovery_is_measured_from_the_named_ok_record(self):
        # a capacity storm: from the volume add's ok record. The probes answer remote_full
        # from 30 s before the stop until 45 s after it: 55 s after an add at
        # stop - 10 s passes; 65 s after an add at stop - 20 s fails
        def after(v, t):
            return ('unknown', {'code': 'remote_full'}) if t < STEP2X[1] + 45 * S else ('ok', {})
        for before, want in ((10, 'PASS'), (20, 'FAIL')):
            def edit(s, before=before):
                s.op(STEP2X[1] - before * S, 'weed_volume_add', '', S // 2, op='Env.WeedVolumeAdd')
            out = judge(run_seed(after_stop=after, edit=edit, fail_from=STEP2X[1] - 30 * S), recovery_from='weed_volume_add')
            self.assertEqual(out['lines']['L4']['verdict'], want, (before, out['lines']['L4']))

    def test_no_named_ok_record_is_unknown(self):
        self.assertEqual(judge(run_seed(), recovery_from='weed_volume_add')['lines']['L4']['verdict'], 'UNKNOWN')

    def test_red_a_probe_gap_of_30_s_is_unknown(self):
        def skip(v, t):   # v002's probes at 505 and 515 s dropped: 495 -> 525, a 30 s gap
            return v == 'v002' and t in (505 * S, 515 * S)
        out = judge(run_seed(probe_skip=skip))
        self.assertOnly(out, 'COVERAGE', 'UNKNOWN')

    def test_a_probe_gap_inside_the_recovery_window_leaves_recovery_unknown(self):
        def after(v, t):
            return ('unknown', {'code': 'remote_full'}) if t < STEP2X[1] + 75 * S else ('ok', {})

        def skip(v, t):
            return v == 'v002' and STEP2X[1] + 20 * S < t < STEP2X[1] + 60 * S
        out = judge(run_seed(after_stop=after, probe_skip=skip))
        self.assertIn(out['lines']['L4']['verdict'], ('FAIL',))   # v001 still shows the late recovery
        self.assertTrue(any('v002' in f and 'gap' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_a_sample_gap_is_unknown(self):
        def drop(recs):
            return renumber(None, [r for r in recs if not (r.get('verb') == 'resource_sample' and 500 * S < r['mono_ns'] < 530 * S)])
        out = judge(drop(run_seed()))
        self.assertOnly(out, 'COVERAGE', 'UNKNOWN')

    def test_red_a_spent_busy_budget_is_unknown(self):
        def edit(s):
            s.ev = [e for e in s.ev if not (e[2].get('verb') == 'snapshot_delete' and e[2].get('volume') == 'v001'
                                            and e[0] >= STEP2X[1])]
            for j in range(3):
                s.op(STEP2X[1] + (4 + 2 * j) * S, 'snapshot_delete', 'v001', 100 * MS, outcome='unknown', result={'code': 'layout_busy'},
                     args={'name': 'after', 'attempt': j + 1}, op='SnapshotRemoval.DeleteSnap')
        out = judge(run_seed(edit=edit))
        self.assertOnly(out, 'L4', 'UNKNOWN')
        self.assertTrue(any('budget' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_busy_answers_that_clear_within_the_budget_pass(self):
        def edit(s):
            s.ev = [e for e in s.ev if not (e[2].get('verb') == 'snapshot_delete' and e[2].get('volume') == 'v001'
                                            and e[0] >= STEP2X[1])]
            for j in range(2):
                s.op(STEP2X[1] + (4 + 2 * j) * S, 'snapshot_delete', 'v001', 100 * MS, outcome='unknown', result={'code': 'layout_busy'},
                     args={'name': 'after', 'attempt': j + 1}, op='SnapshotRemoval.DeleteSnap')
            s.op(STEP2X[1] + 9 * S, 'snapshot_delete', 'v001', 100 * MS, args={'name': 'after', 'attempt': 3}, op='SnapshotRemoval.DeleteSnap')
        self.assertEqual(judge(run_seed(edit=edit))['verdict'], 'PASS')

    def test_no_snapshot_delete_after_the_stop_is_unknown(self):
        def edit(s):
            s.ev = [e for e in s.ev if not (e[2].get('verb') == 'snapshot_delete' and e[0] >= STEP2X[1])]
        out = judge(run_seed(edit=edit))
        self.assertOnly(out, 'L4', 'UNKNOWN')

    # busy runs: an observation only. No product rule bounds a busy run (the
    # pending list clears when it drains, CAP C7), so no budget judges it.
    def busy_obs(self, out):
        return out['observations']['busy']

    def test_busy_runs_are_observed_with_the_longest_per_volume_and_verb(self):
        # v002's ten busy deletes from 408 s, ended by the ok delete after
        # the stop (answered 705.1 s): one run of 297.1 s, measured to the
        # answer that ends it
        out = judge(run_seed())
        self.assertTrue(any('v002 snapshot_delete' in f and '297.1 s' in f for f in self.busy_obs(out)), self.busy_obs(out))
        self.assertNotIn('BUSY', out['lines'])

    def test_red_a_long_busy_run_moves_no_verdict(self):
        # a stuck delete busy for 250 s, then ok: observed, never a FAIL
        def edit(s):
            for k in range(25):
                s.op(STEP2X[0] + (10 + 10 * k) * S, 'snapshot_delete', 'v001', 100 * MS, outcome='unknown', result={'code': 'layout_busy'},
                     args={'name': 'stuck'}, op='SnapshotRemoval.DeleteSnap')
            s.op(STEP2X[0] + 260 * S, 'snapshot_delete', 'v001', 100 * MS, args={'name': 'stuck'}, op='SnapshotRemoval.DeleteSnap')
        out = judge(run_seed(edit=edit), budgets={'busy_clear_s_max': 100})
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertTrue(any('v001 snapshot_delete' in f and '250.1 s' in f for f in self.busy_obs(out)), self.busy_obs(out))

    def test_an_open_busy_run_is_observed_as_not_shown_to_clear(self):
        def edit(s):
            s.ev = [e for e in s.ev if not (e[2].get('verb') == 'snapshot_delete' and e[2].get('volume') == 'v002' and e[0] >= STEP2X[1])]
            s.op(STEP2X[1] + 5 * S, 'snapshot_delete', 'v002', None, args={'name': 'after'}, op='SnapshotRemoval.DeleteSnap')
        out = judge(run_seed(edit=edit))
        self.assertTrue(any('v002' in f and 'not shown to clear' in f for f in self.busy_obs(out)), self.busy_obs(out))

    def test_a_step_with_no_busy_answer_observes_none(self):
        out = judge(run_seed(), step='baseline')
        self.assertTrue(any('no busy answer' in f for f in self.busy_obs(out)), self.busy_obs(out))

    def test_red_busy_clear_is_not_a_required_budget(self):
        # an invalid budget: no product rule bounds a busy run
        self.assertNotIn('busy_clear_s_max', oj.BUDGET_KEYS)
        out = oj.judge(lines_of(run_seed()), '2x', dict(BUDGETS), safety=safety_pass)
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_a_step_without_its_records_is_unknown(self):
        recs = [r for r in run_seed() if not (r.get('verb') == 'load_step' and r['result']['step'] == '2x' and r['result']['edge'] == 'stop')]
        out = judge(renumber(None, recs))
        self.assertEqual(out['verdict'], 'UNKNOWN', out)

    def test_no_probe_series_record_is_unknown(self):
        recs = [r for r in run_seed() if r.get('verb') != 'probe_series']
        out = judge(renumber(None, recs))
        self.assertEqual(out['verdict'], 'UNKNOWN', out)


ADD_AT = 650 * S   # the capacity cell's store add, inside the 2x step


def capacity_seed(cut_after=None, add_at=ADD_AT, store_full=True, end=None, version=('4.56', '4.56'), more=None, room=(2, 0, 40)):
    """The green run as a capacity cell: in the 2x step a store sample
    shows no writable volume at 405 s, the store add answers ok at add_at
    + 2 s, and each volume's next cut after it answers ok (cut_after(volume)
    gives a list of (seconds after the add's answer, outcome, code), empty or
    None for no cut). version is the weed_version record's (declared,
    version), None for no record; more(seed) adds records. room is the
    (writable, free, max) of the 2x step's first store sample at 401 s,
    None for no such sample."""
    def edit(s):
        if room is not None:
            s.observe(401 * S, 'resource_sample', {'kind': 'store', 'tick': 0, 'max_volumes': room[2], 'free_volumes': room[1],
                                                   'writable_volumes': room[0], 'used_bytes': 1, 'disk_free_bytes': 1, 'state': 'active'})
        if end is not None:
            s.end = end
        if version is not None:
            s.observe(0, 'weed_version', {'declared': version[0], 'version': version[1], 'output': 'version 30GB %s' % version[1]})
        if more is not None:
            more(s)
        if store_full:
            s.observe(405 * S, 'resource_sample', {'kind': 'store', 'tick': 1, 'max_volumes': 2, 'free_volumes': 0, 'writable_volumes': 0,
                                                   'used_bytes': 1, 'disk_free_bytes': 1, 'state': 'active'})
        # the baseline's ok cuts: the 2x cut latency has a p99 to compare to
        for j in range(100):
            s.op(BASE[0] + S + j * 2 * S + S // 4, 'cut', VOLS[j % 2], 100 * MS, op='HolderInterface.Commit')
        s.op(add_at, 'store_add', '', 2 * S, result={'pid': '900', 'start': '7'}, args={'name': 'weed-volume-2'}, op='Env.StoreAdd')
        for k, v in enumerate(VOLS):
            got = [(5 + k, 'ok', None)] if cut_after is None else cut_after(v)
            for t, outcome, code in got or []:
                s.op(add_at + 2 * S + int(t * S), 'cut', v, 300 * MS, outcome=outcome, result={'code': code} if code else {},
                     op='HolderInterface.Commit')
    return run_seed(edit=edit)


def capacity(recs, **kw):
    return judge(recs, cell='capacity', recovery_from='store_add', **kw)


class Capacity(unittest.TestCase):
    def test_the_capacity_cell_passes_on_cuts_ok_after_the_add(self):
        out = capacity(capacity_seed())
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertEqual(out['cell'], 'capacity')
        self.assertEqual(set(out['lines']), {'L1', 'L2', 'L3', 'L4', 'U5', 'START', 'VERSION', 'COVERAGE'})
        self.assertTrue(any('cut of v002 ok' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_the_capacity_cell_skips_the_intent_only_with_no_delete_in_the_step(self):
        def no_deletes(recs):
            return renumber(None, [r for r in recs if r.get('verb') != 'snapshot_delete'])
        out = capacity(no_deletes(capacity_seed()))
        self.assertEqual(out['lines']['L4']['verdict'], 'PASS', out['lines']['L4'])
        self.assertTrue(any('not applicable: no delete in the step' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_red_a_delete_in_a_capacity_step_runs_the_intent_check(self):
        # the step's deletes answer layout_busy and nothing after the anchor
        # clears them: the intent rule applies
        def no_delete_after(recs):
            return renumber(None, [r for r in recs if not (r.get('verb') == 'snapshot_delete' and r['mono_ns'] >= STEP2X[1])])
        out = capacity(no_delete_after(capacity_seed()))
        self.assertEqual(out['lines']['L4']['verdict'], 'UNKNOWN', out['lines']['L4'])
        self.assertTrue(any('intent of' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_a_room_add_before_the_step_start_is_not_the_anchor(self):
        # L-7's room add answers ok before the 2x start record: L4 measures
        # from the 2x add, so the cuts 5-6 s after it pass; anchored on the
        # room add they would be past 60 s
        def room(s):
            s.op(STEP2X[0] - 10 * S, 'store_add', '', 2 * S, result={'pid': '800', 'start': '6'}, args={'name': 'weed-volume-room'}, op='Env.StoreAdd')
        out = capacity(capacity_seed(more=room))
        self.assertEqual(out['lines']['L4']['verdict'], 'PASS', out['lines']['L4'])
        self.assertFalse(any('weed-volume-room' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_a_cut_answering_remote_full_soon_after_the_add_then_ok_passes(self):
        # weed 4.52: a put 1 s after the add still found no writable volume
        def after(v):
            return [(1, 'unknown', 'remote_full'), (20, 'ok', None)] if v == 'v001' else [(5, 'ok', None)]
        out = capacity(capacity_seed(cut_after=after))
        self.assertEqual(out['lines']['L4']['verdict'], 'PASS', out['lines']['L4'])

    def test_red_a_volume_whose_next_ok_cut_is_past_60_s_fails(self):
        # v002's cuts inside the window answer remote_full; its first ok at 75 s
        def after(v):
            return [(5, 'unknown', 'remote_full'), (30, 'unknown', 'remote_full'), (75, 'ok', None)] if v == 'v002' else [(5, 'ok', None)]
        out = capacity(capacity_seed(cut_after=after))
        self.assertEqual(out['lines']['L4']['verdict'], 'FAIL', out['lines']['L4'])
        self.assertTrue(any('cut of v002' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_a_volume_whose_first_cut_after_the_add_is_past_60_s_is_unknown(self):
        # no cut tried inside the window: recovery not shown either way
        out = capacity(capacity_seed(cut_after=lambda v: [(75, 'ok', None)] if v == 'v002' else [(5, 'ok', None)]))
        self.assertEqual(out['lines']['L4']['verdict'], 'UNKNOWN', out['lines']['L4'])

    def test_a_volume_with_no_cut_after_the_add_is_unknown(self):
        out = capacity(capacity_seed(cut_after=lambda v: None if v == 'v002' else [(5, 'ok', None)]))
        self.assertEqual(out['lines']['L4']['verdict'], 'UNKNOWN', out['lines']['L4'])
        self.assertTrue(any('no cut of v002' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_red_the_store_never_full_in_the_step_is_u5_unknown(self):
        def drop_full(recs):
            return renumber(None, [r for r in recs if not (r.get('verb') == 'cut' and r['kind'] == 'complete'
                                                            and (r.get('result') or {}).get('code') == 'remote_full')])
        out = capacity(drop_full(capacity_seed(store_full=False)))
        self.assertEqual(out['lines']['U5']['verdict'], 'UNKNOWN', out['lines']['U5'])
        self.assertTrue(any('did not fill' in f for f in out['lines']['U5']['findings']), out['lines']['U5'])

    def test_red_recovery_past_15_min_of_the_first_full_answer_is_u5_unknown(self):
        # the first full answer at 405 s; the add at 1350 s, L4's window
        # ends at 1352 + 60 = 1412 s: 1007 s after it
        out = capacity(capacity_seed(add_at=1350 * S, end=1500 * S))
        self.assertEqual(out['lines']['U5']['verdict'], 'UNKNOWN', out['lines']['U5'])
        self.assertTrue(any('U5' in f and '900' in f for f in out['lines']['U5']['findings']), out['lines']['U5'])

    def test_red_a_step_that_starts_on_a_full_store_is_u5_unknown(self):
        # 2x starts on a store the 1x after-load refilled: the first full
        # answer 0.5 s into the step, no ok load write before it
        def full_at_start(s):
            s.observe(STEP2X[0] + S // 2, 'resource_sample', {'kind': 'store', 'tick': 0, 'max_volumes': 2, 'free_volumes': 0,
                                                              'writable_volumes': 0, 'used_bytes': 1, 'disk_free_bytes': 1, 'state': 'active'})

        def no_early_load(recs):
            early = {r['seq'] for r in recs if r['kind'] == 'invoke' and not (r.get('args') or {}).get('probe')
                     and STEP2X[0] <= r['mono_ns'] < STEP2X[0] + 12 * S and r['verb'] in ('write', 'read', 'cut')}
            return renumber(None, [r for r in recs if r['seq'] not in early and r.get('of') not in early])
        out = capacity(no_early_load(capacity_seed(more=full_at_start)))
        self.assertEqual(out['lines']['U5']['verdict'], 'UNKNOWN', out['lines']['U5'])
        self.assertTrue(any('did not start from a non-full store' in f for f in out['lines']['U5']['findings']), out['lines']['U5'])

    def test_red_a_step_whose_first_store_sample_is_full_is_unknown(self):
        # the s3 shape: the 1x after-load refilled the add's slots and 2x
        # opens on writable 0, free 0, max 40 (or a room add that failed:
        # the sample still shows full). Fill-dependent lines are UNKNOWN.
        out = capacity(capacity_seed(room=(0, 0, 40)))
        for name in ('U5', 'L4'):
            self.assertEqual(out['lines'][name]['verdict'], 'UNKNOWN', out['lines'][name])
            self.assertTrue(any(f.startswith('step started on a full store') and 'writable 0, free 0, max 40' in f
                                for f in out['lines'][name]['findings']), out['lines'][name])
        # the probe half of L4 is still judged
        self.assertTrue(any('ok' in f and 'after store_add' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])
        self.assertEqual(out['room_at_start'], {'state': 'full', 'writable': 0, 'free': 0, 'max': 40, 'seq': out['room_at_start']['seq']})

    def test_a_step_with_room_at_start_is_judged_and_prints_its_room(self):
        for room in ((2, 0, 40), (1, 8, 48)):
            out = capacity(capacity_seed(room=room))
            self.assertEqual((out['lines']['U5']['verdict'], out['lines']['L4']['verdict']), ('PASS', 'PASS'), out['lines'])
            self.assertTrue(any(f.startswith('room at start: writable %d, free %d, max %d' % room) for f in out['lines']['U5']['findings']),
                            out['lines']['U5'])
            self.assertEqual(out['room_at_start']['state'], 'room')

    def test_red_no_store_sample_before_the_first_full_answer_is_unknown(self):
        # no store sample in the step until after the first remote_full cut
        # (407 s): room at the start is not proven, and missing proof never passes
        out = capacity(capacity_seed(room=None, store_full=False))
        for name in ('U5', 'L4'):
            self.assertEqual(out['lines'][name]['verdict'], 'UNKNOWN', out['lines'][name])
            self.assertTrue(any(f.startswith('room at start not proven') for f in out['lines'][name]['findings']), out['lines'][name])
        self.assertEqual(out['room_at_start']['state'], 'unproven')

    def test_red_a_first_store_sample_after_the_add_is_not_room_at_start(self):
        # no remote_full cut in the step and the sampler's first store
        # sample lands after the 2x add: the room it shows is the add's, not
        # the start's
        def drop_full(recs):
            return renumber(None, [r for r in recs if not (r.get('verb') == 'cut' and r['kind'] == 'complete'
                                                            and (r.get('result') or {}).get('code') == 'remote_full')])

        def after_add(s):
            s.observe(ADD_AT + 3 * S, 'resource_sample', {'kind': 'store', 'tick': 0, 'max_volumes': 48, 'free_volumes': 8,
                                                          'writable_volumes': 1, 'used_bytes': 1, 'disk_free_bytes': 1, 'state': 'active'})
        out = capacity(drop_full(capacity_seed(room=None, store_full=False, more=after_add)))
        self.assertEqual(out['room_at_start']['state'], 'unproven', out.get('room_at_start'))
        self.assertTrue(any(f.startswith('room at start not proven') for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_a_step_whose_first_ok_write_precedes_the_full_answer_is_judged(self):
        # the green seed: an ok load write at 401 s, the store full at 405 s
        out = capacity(capacity_seed())
        self.assertEqual(out['lines']['U5']['verdict'], 'PASS', out['lines']['U5'])

    def test_the_capacity_baseline_gets_l1_to_l3_and_prints_l4_u5_not_applicable(self):
        out = capacity(capacity_seed(), step='baseline')
        self.assertEqual(set(out['lines']), {'L1', 'L2', 'L3', 'START', 'VERSION', 'COVERAGE'}, out['lines'])
        self.assertEqual(set(out['not_applicable']), {'L4', 'U5'}, out)
        self.assertTrue(all('baseline' in why for why in out['not_applicable'].values()), out['not_applicable'])
        self.assertEqual(out['verdict'], 'PASS', out)

    def test_red_a_weed_version_other_than_the_declared_one_is_unknown(self):
        out = capacity(capacity_seed(version=('4.56', '4.52')))
        self.assertEqual(out['lines']['VERSION']['verdict'], 'UNKNOWN', out['lines']['VERSION'])
        self.assertTrue(any('environment: version' in f and '4.52' in f for f in out['lines']['VERSION']['findings']), out['lines']['VERSION'])
        self.assertEqual(out['verdict'], 'UNKNOWN')

    def test_red_no_weed_version_record_is_unknown(self):
        out = capacity(capacity_seed(version=None))
        self.assertEqual(out['lines']['VERSION']['verdict'], 'UNKNOWN', out['lines']['VERSION'])

    def test_the_declared_weed_version_passes(self):
        out = capacity(capacity_seed())
        self.assertEqual(out['lines']['VERSION']['verdict'], 'PASS', out['lines']['VERSION'])

    def test_the_snapshot_cell_is_the_default_and_unchanged(self):
        out = judge(run_seed())
        self.assertEqual(out['cell'], 'snapshot')
        self.assertNotIn('U5', out['lines'])

    def test_an_unknown_cell_is_a_bad_invocation(self):
        with self.assertRaises(ValueError):
            judge(run_seed(), cell='other')


P1 = '1234abc'   # a stand-in for the holder start fix's merge commit


def relaunch(s, t, vol, old_pid, exit_status=75):
    """A unit relaunch of vol recorded at t: the exit 6 s before, launched
    at its due time (exit + 5 s RestartSec)."""
    ex = t - 6 * S
    s.observe(t, 'unit_restart', {'volume': vol, 'exit_status': exit_status, 'exited_ms_before': 6000, 'restart_sec': 5,
                                  'old_pid': old_pid, 'old_start': '77', 'launch': 'started', 'new_pid': str(int(old_pid) + 1),
                                  'new_start': '78', 'exit_ts': ex, 'due_ts': ex + 5 * S, 'launch_ts': ex + 5 * S}, volume=vol)


GO_ENV = 'GOFLAGS= GOENV=off GOWORK=off'


def build(p1_in):
    def more(s):
        s.observe(0, 'run_header', {'product_loop_interval': '', 'product_sha': 'aaaaaaa', 'product_contains': [P1] if p1_in else [],
                                    'product_go_env': GO_ENV})
    return more


class P1Pin(unittest.TestCase):
    """The holder start fix P1 merged (seaweedfs/seaweedfs PR 13542, merge
    commit read from the repository): the judge names that commit, so a run
    header listing it among the build's contents reads P1 in."""

    def test_red_p1_merge_commit_is_pr_13542s_merge(self):
        self.assertEqual(oj.P1_MERGE_COMMIT, '3fe7854066236441f5c720d9922743585a5a172d')

    def test_red_a_header_naming_it_reads_p1_in(self):
        hdr = {'kind': 'observe', 'verb': 'run_header', 'result': {'product_contains': [oj.P1_MERGE_COMMIT], 'product_go_env': GO_ENV}}
        self.assertTrue(oj.p1_in([hdr])[0])
        self.assertFalse(oj.p1_in([dict(hdr, result={'product_contains': []})])[0])
        self.assertFalse(oj.p1_in([dict(hdr, result={})])[0])

    def test_red_the_header_carrying_the_field_is_read_not_the_first(self):
        hdr = {'kind': 'observe', 'verb': 'run_header', 'result': {'product_contains': [oj.P1_MERGE_COMMIT], 'product_go_env': GO_ENV}}
        other = {'kind': 'observe', 'verb': 'run_header', 'result': {'product_sha': 'abcdef1'}}
        self.assertTrue(oj.p1_in([other, hdr])[0])

    def test_red_two_headers_carrying_the_field_read_p1_not_in(self):
        hdr = {'kind': 'observe', 'verb': 'run_header', 'result': {'product_contains': [oj.P1_MERGE_COMMIT]}}
        got, why = oj.p1_in([hdr, dict(hdr)])
        self.assertFalse(got)
        self.assertIn('2 run headers', why)

    def test_red_the_pinned_go_env_string_is_runner_326s(self):
        self.assertEqual(oj.PRODUCT_GO_ENV, GO_ENV)

    def test_red_a_build_without_the_pinned_go_env_reads_p1_not_in(self):
        base = {'product_contains': [oj.P1_MERGE_COMMIT]}
        for res in (base, dict(base, product_go_env='GOFLAGS=-overlay=/tmp/o.json GOENV=off GOWORK=off'), dict(base, product_go_env='')):
            got, why = oj.p1_in([{'kind': 'observe', 'verb': 'run_header', 'result': res}])
            self.assertFalse(got, res)
            self.assertIn('Go environment', why)
        # the env on another header does not count: the one carrying product_contains must carry it
        got, _ = oj.p1_in([{'kind': 'observe', 'verb': 'run_header', 'result': {'product_go_env': GO_ENV}},
                           {'kind': 'observe', 'verb': 'run_header', 'result': base}])
        self.assertFalse(got)

    def test_red_an_unprobed_build_is_told_from_a_verified_absence(self):
        hdr = {'kind': 'observe', 'verb': 'run_header', 'result': {}}
        got, why = oj.p1_in([hdr])
        self.assertFalse(got)
        self.assertIn('not probed', why)
        got, why = oj.p1_in([dict(hdr, result={'product_contains': [], 'product_go_env': GO_ENV})])
        self.assertFalse(got)
        self.assertIn('does not contain', why)


class Relaunch(unittest.TestCase):
    """A holder relaunched during the capacity fill: before the holder
    start fix (P1) is in the build, UNKNOWN naming it; once it is, a holder
    that served and then exited is an L2 FAIL, and a start that never served
    and exited 75 is the X5 start rule's (the START line)."""

    def setUp(self):
        self.saved = oj.P1_MERGE_COMMIT
        oj.P1_MERGE_COMMIT = P1

    def tearDown(self):
        oj.P1_MERGE_COMMIT = self.saved

    def serving_exit(self, p1_in):
        def more(s):
            build(p1_in)(s)
            relaunch(s, 500 * S, 'v001', '100')   # v001 answered ok since the history's start
        return capacity(capacity_seed(more=more))

    def test_red_a_serving_holder_exiting_75_mid_fill_with_p1_in_fails(self):
        out = self.serving_exit(True)
        self.assertEqual(out['lines']['L2']['verdict'], 'FAIL', out['lines']['L2'])
        self.assertTrue(any('served' in f and 'v001' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])

    def test_red_the_same_exit_with_p1_not_in_is_unknown_naming_p1(self):
        out = self.serving_exit(False)
        self.assertEqual(out['lines']['L2']['verdict'], 'UNKNOWN', out['lines']['L2'])
        self.assertTrue(any('P1' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])

    def test_red_no_p1_merge_commit_known_is_p1_not_in(self):
        oj.P1_MERGE_COMMIT = None
        out = self.serving_exit(True)
        self.assertEqual(out['lines']['L2']['verdict'], 'UNKNOWN', out['lines']['L2'])
        self.assertTrue(any('P1' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])

    def start_then_serve(self, exits=3, p1_in=True):
        """v001's holder restarted at 450 s (declared), exits 75 at start
        `exits` times (no ok answer of v001 in between), then serves: a
        healthy look at 520 s, or 10 s after the last relaunch when later."""
        serve_at = max(520, 464 + 14 * exits) * S

        def more(s):
            build(p1_in)(s)
            s.op(450 * S, 'restart', '', 2 * S, result={'pid': '5001', 'pid_start': '77'}, args={'process': 'blockvolume:0', 'volume': 'v001'},
                 op='Env.Restart')
            s.observe(458 * S, 'holder_exit', {'volume': 'v001', 'host': 'host0', 'pid': '5001', 'start': '77', 'exit_status': 75}, volume='v001')
            for k in range(exits):
                relaunch(s, (464 + 14 * k) * S, 'v001', str(5001 + k))
            s.observe(serve_at, 'healthy', {'healthy': True, 'holders': [], 'not_serving': []})

        def quiet(recs):   # v001 answers nothing from the restart until it serves
            gone = {r['seq'] for r in recs if r['kind'] == 'invoke' and r.get('volume') == 'v001' and r['verb'] != 'restart'
                    and 450 * S <= r['mono_ns'] < serve_at}
            return renumber(None, [r for r in recs if r['seq'] not in gone and r.get('of') not in gone])
        return capacity(quiet(capacity_seed(more=more)))

    def test_a_start_exiting_75_three_times_under_the_limit_then_serving_passes_l2_and_start(self):
        out = self.start_then_serve()
        self.assertEqual(out['lines']['L2']['verdict'], 'PASS', out['lines']['L2'])
        self.assertEqual(out['lines']['START']['verdict'], 'PASS', out['lines']['START'])
        self.assertTrue(any('start rule' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])

    def test_red_a_start_reaching_the_unit_start_limit_fails_start_not_l2(self):
        out = self.start_then_serve(exits=10)
        self.assertEqual(out['lines']['START']['verdict'], 'FAIL', out['lines']['START'])
        self.assertTrue(any('restart_loop' in f for f in out['lines']['START']['findings']), out['lines']['START'])
        self.assertNotEqual(out['lines']['L2']['verdict'], 'FAIL', out['lines']['L2'])

    def test_no_exit_in_the_step_passes_start(self):
        out = capacity(capacity_seed(more=build(True)))
        self.assertEqual(out['lines']['START']['verdict'], 'PASS', out['lines']['START'])

    def test_the_snapshot_cell_keeps_its_l2(self):
        # outside the capacity cell an undeclared exit stays an L2 FAIL
        def edit(s):
            relaunch(s, 500 * S, 'v001', '100')
        out = judge(run_seed(edit=edit))
        self.assertEqual(out['lines']['L2']['verdict'], 'FAIL', out['lines']['L2'])
        self.assertNotIn('START', out['lines'])


def renumber(_, recs):
    """Sequence numbers and completion links after records were removed."""
    old = {}
    for i, r in enumerate(recs, 1):
        old[r['seq']] = i
    out = []
    for i, r in enumerate(recs, 1):
        r = dict(r, seq=i)
        if r['kind'] == 'complete':
            r['of'] = old[r['of']]
        out.append(r)
    return out


class Safety(unittest.TestCase):
    """L1 is the history checkers' verdicts (C0, C1, DUR, VF), not a copy."""

    def test_mapping(self):
        def res(**v):
            out = {k: {'verdict': 'PASS', 'findings': [], 'judged': 1} for k in ('C0', 'C1', 'DUR', 'VF')}
            out.update(v)
            return out
        self.assertEqual(oj.safety_line(res())['verdict'], 'PASS')
        self.assertEqual(oj.safety_line(res(DUR={'verdict': 'FAIL', 'fail_kind': 'violation', 'findings': ['lost']}))['verdict'], 'FAIL')
        self.assertEqual(oj.safety_line(res(VF={'verdict': 'FAIL', 'fail_kind': 'coverage', 'findings': ['not exercised']}))['verdict'], 'UNKNOWN')
        self.assertEqual(oj.safety_line(res(C1={'verdict': 'UNKNOWN', 'findings': ['x']}))['verdict'], 'UNKNOWN')
        both = res(C0={'verdict': 'FAIL', 'fail_kind': 'violation', 'findings': ['a']}, VF={'verdict': 'FAIL', 'fail_kind': 'coverage', 'findings': ['b']})
        self.assertEqual(oj.safety_line(both)['verdict'], 'FAIL')

    def captured(self, recs):
        seen = []

        def cap(lines):
            seen.append([json.loads(l) for l in lines])
            return {'verdict': 'PASS', 'findings': []}
        out = judge(recs, safety=cap)
        return out, (seen[0] if seen else None)

    def test_safety_judges_the_probe_series_only(self):
        # The load traffic is judged by L2 and L3; the safety checkers see
        # the probes (their own LBAs, one writer each) and every observation.
        out, seen = self.captured(run_seed())
        self.assertEqual(out['lines']['L1']['verdict'], 'PASS', out['lines']['L1'])
        ops = [r for r in seen if r['kind'] == 'invoke' and r['verb'] in ('write', 'read')]
        self.assertTrue(ops and all((r.get('args') or {}).get('probe') is True for r in ops), [r for r in ops if not (r.get('args') or {}).get('probe')][:2])
        self.assertTrue(any(r['kind'] == 'observe' and r.get('verb') == 'resource_sample' for r in seen))
        self.assertFalse(any(r['kind'] == 'invoke' and r['verb'] in ('cut', 'snapshot_delete') for r in seen))
        self.assertEqual(seen[-1]['kind'], 'end')

    def test_red_a_load_write_on_a_probe_lba_is_unknown(self):
        def edit(s):
            s.op(STEP2X[0] + 50 * S, 'write', 'v001', 2 * MS, args={'lba': 7, 'sha256': 'load'})
        out, seen = self.captured(run_seed(edit=edit))
        self.assertIsNone(seen, 'the safety checkers ran on probes the load touched')
        self.assertEqual(out['lines']['L1']['verdict'], 'UNKNOWN', out['lines']['L1'])
        self.assertTrue(any('probe LBA' in f for f in out['lines']['L1']['findings']), out['lines']['L1'])

    def test_red_a_load_write_with_no_readable_lba_is_unknown(self):
        def edit(s):
            s.op(STEP2X[0] + 50 * S, 'write', 'v001', 2 * MS, args={'sha256': 'load'})
        out, seen = self.captured(run_seed(edit=edit))
        self.assertIsNone(seen)
        self.assertEqual(out['lines']['L1']['verdict'], 'UNKNOWN', out['lines']['L1'])

    def test_red_two_probe_writers_on_one_lba_is_unknown(self):
        def edit(s):
            s._add(100 * S + 5 * MS, {'kind': 'invoke', 'client': 'c2', 'op': 'HolderInterface.Write', 'verb': 'write',
                                      'volume': 'v001', 'args': {'probe': True, 'lba': 7, 'sha256': 'other'}})
        out, seen = self.captured(run_seed(edit=edit))
        self.assertIsNone(seen)
        self.assertEqual(out['lines']['L1']['verdict'], 'UNKNOWN', out['lines']['L1'])

    def test_the_real_checkers_judge_a_real_history(self):
        lines = FIXTURE.read_text(encoding='utf-8').splitlines()
        # the M0 run: C0 and C1 pass; DUR and VF are not exercised there
        line = oj.run_safety(lines)
        self.assertEqual(line['verdict'], 'UNKNOWN', line)
        recs = [json.loads(l) for l in lines]
        for r in recs:   # a refusal no step declared: a C0 violation
            if r['kind'] == 'complete' and r['verb'] == 'write':
                r['outcome'] = 'refused'
                break
        line = oj.run_safety([json.dumps(r) for r in recs])
        self.assertEqual(line['verdict'], 'FAIL', line)


class CrashDeclaration(unittest.TestCase):
    """A step's load_step start record declares its crash (result.crash:
    "none", or the declared kill). DUR's "not exercised" coverage answer
    is N/A, not UNKNOWN, only when the step declares crash none AND no kill
    is invoked in its window; anything else is L1 as before."""

    NOT_EXERCISED = {'verdict': 'FAIL', 'fail_kind': 'coverage', 'judged': 0, 'kinds': ['coverage'],
                     'findings': ['no kill of a holder and no unflushed write in the history: DUR not exercised']}

    def canned(self, dur):
        res = {k: {'verdict': 'PASS', 'findings': [], 'judged': 5} for k in oj.SAFETY_CHECKERS}
        res['DUR'] = dur

        def safety(lines, na=()):
            return oj.safety_line(res, na)
        return safety

    def declared(self, crash, step='baseline', kill=False):
        def edit(s):
            if kill:
                s.op(BASE[0] + 50 * S, 'kill', '', MS, args={'volume': 'v001', 'process': 'blockvolume:0'}, op='Env.Kill')
        recs = run_seed(edit=edit)
        if crash is not None:
            for r in recs:
                res = r.get('result') or {}
                if r['kind'] == 'observe' and r.get('verb') == 'load_step' and res.get('step') == step and res.get('edge') == 'start':
                    res['crash'] = crash
        return recs

    def l1(self, recs, dur, step='baseline'):
        return judge(recs, step=step, safety=self.canned(dur))['lines']['L1']

    def test_a_step_declaring_no_crash_reports_dur_not_applicable(self):
        got = self.l1(self.declared('none'), self.NOT_EXERCISED)
        self.assertEqual(got['verdict'], 'PASS', got)
        self.assertEqual(got.get('not_applicable'), ['DUR'], got)

    def test_red_a_step_declaring_no_crash_with_a_kill_in_its_window_keeps_dur(self):
        got = self.l1(self.declared('none', kill=True), self.NOT_EXERCISED)
        self.assertEqual(got['verdict'], 'UNKNOWN', got)
        self.assertNotIn('not_applicable', got)

    def test_red_a_step_declaring_a_crash_keeps_dur_not_exercised_unknown(self):
        got = self.l1(self.declared('kill blockvolume:0'), self.NOT_EXERCISED)
        self.assertEqual(got['verdict'], 'UNKNOWN', got)
        self.assertNotIn('not_applicable', got)

    def test_red_no_declaration_is_as_before(self):
        got = self.l1(self.declared(None), self.NOT_EXERCISED)
        self.assertEqual(got['verdict'], 'UNKNOWN', got)
        self.assertNotIn('not_applicable', got)

    def test_red_a_dur_violation_is_never_masked(self):
        got = self.l1(self.declared('none'), {'verdict': 'FAIL', 'fail_kind': 'violation', 'judged': 3, 'findings': ['lost']})
        self.assertEqual(got['verdict'], 'FAIL', got)

    def test_red_only_dur_is_mapped(self):
        res = {k: {'verdict': 'PASS', 'findings': [], 'judged': 5} for k in oj.SAFETY_CHECKERS}
        res['VF'] = dict(self.NOT_EXERCISED, findings=['no store verify in the history: VF not exercised'])
        got = judge(self.declared('none'), step='baseline', safety=lambda lines, na=(): oj.safety_line(res, na))['lines']['L1']
        self.assertEqual(got['verdict'], 'UNKNOWN', got)

    # Each red control above fails on its own assertion when the part of the
    # rule it guards is broken: the judge's predicate (crash_na_rule, given
    # the step's declaration, None when absent, and whether a kill is in the
    # window) is replaced by a mutant, and the control must raise an
    # AssertionError, never pass and never fail by another exception.
    MUTANTS = {
        'test_red_a_step_declaring_no_crash_with_a_kill_in_its_window_keeps_dur': lambda crash, killed: crash == 'none',
        'test_red_a_step_declaring_a_crash_keeps_dur_not_exercised_unknown': lambda crash, killed: crash is not None and not killed,
        'test_red_no_declaration_is_as_before': lambda crash, killed: (crash or 'none') == 'none' and not killed,
    }

    def test_each_red_control_fails_on_its_assertion_under_its_mutant(self):
        green = oj.crash_na_rule
        try:
            for name, mutant in self.MUTANTS.items():
                oj.crash_na_rule = mutant
                with self.subTest(control=name):
                    with self.assertRaises(AssertionError):
                        getattr(self, name)()
                oj.crash_na_rule = green
                getattr(self, name)()   # and passes against the green rule
        finally:
            oj.crash_na_rule = green

    def test_red_a_dur_coverage_answer_that_judged_something_is_not_mapped(self):
        got = self.l1(self.declared('none'), dict(self.NOT_EXERCISED, judged=2))
        self.assertEqual(got['verdict'], 'UNKNOWN', got)


def rss_recs(span_s, every_s, rise_mib_h, base_mib=40):
    """One holder's samples over a step of span_s, every every_s, RSS rising
    rise_mib_h MiB/h; host memory and descriptors well inside the lines."""
    recs, t, k = [], 0, 0
    while t <= span_s:
        mib = base_mib + rise_mib_h * t / 3600.0
        for res in ({'kind': 'holder', 'tick': k, 'holder': 'blockvolume-a-v002', 'volume': 'v002', 'state': 'active', 'pid': 13294,
                     'start': 5, 'rss_bytes': int(mib * MIB), 'fds': 24, 'threads': 12, 'unread': []},
                    {'kind': 'host', 'tick': k, 'state': 'active', 'mem_total': 64 * 2**30, 'mem_available': 60 * 2**30}):
            recs.append({'seq': len(recs) + 1, 'kind': 'observe', 'client': 'runner', 'verb': 'resource_sample', 'volume': '',
                         'mono_ns': t * S, 'result': res})
        t += every_s
        k += 1
    return recs


class RssGrowthSpan(unittest.TestCase):
    """rss_slope_mib_h_max is a per-hour trend after warm-up, a soak budget:
    below the soak's own minimum span (history_check's RG warm-up plus its
    minimum judged span) the slope line does not apply. The slope is printed,
    L2's memory stays judged by host memory, RSS and descriptors."""
    B = dict(BUDGETS, rss_slope_mib_h_max=2, rss_mib_max=128, min_samples=10)

    def test_red_a_ten_minute_step_rising_24_mib_h_is_not_applicable(self):
        recs = rss_recs(600, 10, 24)
        fails, unknowns, notes = oj.resources(recs, 0, 600 * S, self.B, 10 * S)
        self.assertEqual(fails, [], fails)
        self.assertFalse(any('RSS-GROWTH' in u for u in unknowns), unknowns)
        self.assertTrue(any('RSS-GROWTH not applicable' in n and 'mib_h' in n for n in notes), notes)

    def test_red_a_step_at_the_minimum_span_with_the_same_slope_fails(self):
        span = int((oj.hc.RG_WARMUP_H + oj.hc.RG_MIN_SPAN_H) * 3600)
        recs = rss_recs(span, 300, 24)
        fails, _, _ = oj.resources(recs, 0, span * S, self.B, 300 * S)
        self.assertTrue(any(f.startswith('RSS-GROWTH FAIL') for f in fails), fails)

    def test_the_minimum_span_is_the_soak_checkers(self):
        self.assertEqual(oj.RSS_SLOPE_MIN_SPAN_H, oj.hc.RG_WARMUP_H + oj.hc.RG_MIN_SPAN_H)


class SafetyView(unittest.TestCase):
    """L1's view of a real history: the load's operations dropped, the
    volume lifecycle (create, attach, ...) kept, renumbered from seq 1 with
    each complete's of remapped, so the history checkers can read it (the
    first smoke: every step's L1 read 'history unreadable: line 1: seq 4,
    want 1' because the create and attach were dropped)."""

    def view(self):
        recs = [json.loads(l) for l in FIXTURE.read_text(encoding='utf-8').splitlines()]
        return recs, oj.probe_history(recs)

    def test_red_the_view_is_numbered_from_one_with_its_links_remapped(self):
        _, ph = self.view()
        self.assertEqual([r['seq'] for r in ph], list(range(1, len(ph) + 1)))
        inv = {r['seq']: r for r in ph if r['kind'] == 'invoke'}
        for r in ph:
            if r['kind'] == 'complete':
                self.assertIn(r['of'], inv, r)
                self.assertEqual(inv[r['of']]['verb'], r['verb'], r)

    def test_red_the_view_keeps_the_volume_lifecycle_and_drops_the_load(self):
        recs, ph = self.view()
        kept = {r['verb'] for r in ph if r['kind'] == 'invoke'}
        self.assertTrue({'create', 'attach'} <= kept, kept)
        self.assertFalse(kept & set(oj.LOAD_VERBS), kept)

    def test_red_the_view_carries_each_records_history_seq(self):
        recs, ph = self.view()
        by = {r['seq']: r for r in recs}
        for r in ph:
            self.assertIn('raw_seq', r, r)
            self.assertEqual({k: v for k, v in by[r['raw_seq']].items() if k not in ('seq', 'of')},
                             {k: v for k, v in r.items() if k not in ('seq', 'of', 'raw_seq')})

    def test_red_an_l1_finding_prints_the_history_seq(self):
        recs = run_seed()   # probes and the load interleaved: view seqs differ from the history's
        ph = oj.probe_history(recs)
        third = next(r for r in ph if r['raw_seq'] != r['seq'])

        def safety(lines, *rest):
            return {'verdict': 'FAIL', 'findings': ['C0 FAIL: a refusal at seq %d no step declared' % third['seq']]}
        got = oj.l1(recs, safety)
        self.assertTrue(any('history seq %d' % third['raw_seq'] in f for f in got['findings']), got)

    def test_red_the_real_checkers_read_the_view(self):
        _, ph = self.view()
        line = oj.run_safety([json.dumps(r) for r in ph])
        self.assertFalse(any('unreadable' in f for f in line['findings']), line)


class CLI(unittest.TestCase):
    def run_tool(self, recs, step='2x', budgets=BUDGETS, extra=()):
        with tempfile.TemporaryDirectory() as d:
            h, b = os.path.join(d, 'history.jsonl'), os.path.join(d, 'budgets.json')
            with open(h, 'w', encoding='utf-8', newline='') as f:
                f.write(''.join(json.dumps(r) + '\n' for r in recs))
            with open(b, 'w', encoding='utf-8', newline='') as f:
                f.write(json.dumps(budgets))
            p = subprocess.run([sys.executable, '-I', str(TOOL), h, '--step', step, '--budgets', b] + list(extra), capture_output=True, text=True)
            return p.returncode, (json.loads(p.stdout) if p.stdout.strip() else None), p.stderr

    def test_the_green_seed_is_not_passed_by_the_real_safety_line(self):
        # The real L1 on the seed: its typed unknown answers are not placed
        # by any observation (C0), its operations overlap (C1 and DUR judge
        # one-at-a-time histories only) and it holds no store verify (VF).
        # Every other line passes.
        code, out, err = self.run_tool(run_seed())
        self.assertNotEqual(code, 0, err)
        self.assertNotEqual(out['lines']['L1']['verdict'], 'PASS', out)
        self.assertEqual({k: v for k, v in verdicts(out).items() if v != 'PASS' and k != 'L1'}, {}, out)

    def test_a_red_seed_exits_1(self):
        code, out, err = self.run_tool(run_seed(lat2x=22 * MS))
        self.assertEqual((code, out['verdict']), (1, 'FAIL'), err)

    def test_a_budget_missing_is_a_bad_invocation(self):
        b = dict(BUDGETS)
        del b['fds_max']
        code, _, err = self.run_tool(run_seed(), budgets=b)
        self.assertEqual(code, 2, err)


# --- the failover cell (L-6) ---------------------------------------------------

FVOLS = ('v001', 'v002', 'v003', 'v004')   # N 4, K 1: group A v001, group B v002, bystanders v003 v004
FSTEPS = {'baseline': (10 * S, 310 * S), '1x': (400 * S, 700 * S), '2x': (800 * S, 1100 * S)}
FEND = 1200 * S
FCUT = {'1x': (('v001',), '20004'), '2x': (('v001', 'v002'), '20004,20005')}
CUT_AT = 100 * S      # the cut's invocation after the step's start
CUT_LAT = 4 * S       # the cut's own time (its probe's 3 s timeout)
HOLD = 62 * S         # cut proven to the heal's invocation
FENCE_S = 20          # checks.json net_cut serving_bound_seconds


def proof(ports, answer):
    ps = ports.split(',')
    return answer if len(ps) == 1 else ','.join('%s:%s' % (p, answer) for p in ps)


def run_failover(recover=12 * S, edit=None, probe_skip=None, cut_result=None, heal_result=None, cut_args=None, hold=HOLD, heal_args=None):
    """The green failover run: baseline, 1x (group A cut) and 2x (groups A
    and B cut), each 300 s, on four volumes. Each cut step's cut is invoked
    100 s in and proven 4 s later, the heal invoked `hold` after the proof;
    a cut volume answers ok until its fence (the proof + 20 s), then nothing
    with a code until `recover` after the heal's completion, ok again from
    there; its holder exits 75 and is relaunched by its unit once, 26 s
    after the proof. The bystanders answer ok throughout. The probe series
    and a load (150 writes and 150 reads per step) at 2 ms; samples every
    10 s. cut_result / heal_result / cut_args / heal_args override the 2x
    records."""
    s = Seed()
    s.end = FEND
    s.observe(0, 'probe_series', {'every_seconds': 10, 'volumes': list(FVOLS)})
    s.observe(0, 'resource_sampling_start', {'interval_seconds': 10, 'duration_seconds': 1300})
    windows = []   # (volumes, fence, recovered)
    for name, (a, b) in FSTEPS.items():
        s.observe(a, 'load_step', {'step': name, 'edge': 'start', 'crash': 'none'})
        s.observe(b, 'load_step', {'step': name, 'edge': 'stop'})
        if name not in FCUT:
            continue
        vols, ports = FCUT[name]
        ci = a + CUT_AT
        cc = ci + CUT_LAT
        hinv = cc + hold
        args = {'fault_key': 'net_cut:host0', 'process': 'cut-x', 'cut_set': ' '.join(vols), 'probe_ports': ports}
        res = {'probe': proof(ports, 'timeout'), 'at_ns': cc}
        hres = {'probe': proof(ports, 'open'), 'at_ns': hinv + S}
        hargs = {'fault_key': 'net_cut:host0', 'process': 'cut-x', 'probe_ports': ports}
        if name == '2x':
            args = dict(args, **(cut_args or {}))
            hargs = dict(hargs, **(heal_args or {}))
            res = dict(res, **(cut_result or {}))
            hres = dict(hres, **(heal_result or {}))
        s.op(ci, 'fault_apply', '', CUT_LAT, result=res, args=args, op='Env.NetCut')
        s.op(hinv, 'fault_restore', '', S, result=hres, args=hargs, op='Env.NetUncut')
        for v in vols:
            s.observe(cc + 26 * S, 'unit_restart', {'volume': v, 'exit_status': 75, 'restart_sec': 5, 'exit_ts': cc + 20 * S, 'exit_ts_u': S // 2,
                                                    'unit': 'u-' + v, 'old_pid': str(100 + FVOLS.index(v)), 'new_pid': '8' + v[1:]})
        windows.append((set(vols), cc + FENCE_S * S, hinv + S + recover))

    def answer(v, t):
        for vols, fence, back in windows:
            if v in vols and fence < t < back:
                return 'unknown', {'detail': 'nvme: I/O timeout'}
        return 'ok', None

    for k in range(118):
        t = 5 * S + k * 10 * S
        for i, v in enumerate(FVOLS):
            if probe_skip and probe_skip(v, t):
                continue
            o, r = answer(v, t)
            s.op(t + i * MS, 'write', v, 2 * MS, outcome=o, result=r, args={'probe': True, 'lba': 7, 'sha256': 'p%d' % k})
            o, r = answer(v, t + 3 * S)
            s.op(t + 3 * S + i * MS, 'read', v, 2 * MS, outcome=o, result=r if o != 'ok' else {'sha256': 'p%d' % k},
                 args={'probe': True, 'lba': 7}, op='Guest.Read')
    for a, b in FSTEPS.values():
        for j in range(150):
            t = a + S + j * 2 * S
            v = FVOLS[j % 4]
            o, r = answer(v, t)
            s.op(t, 'write', v, 2 * MS, outcome=o, result=r, args={'lba': 100 + j, 'sha256': 'w%d' % j})
            o, r = answer(v, t + S // 2)
            s.op(t + S // 2, 'read', v, 2 * MS, outcome=o, result=r if o != 'ok' else {'sha256': 'w%d' % j}, args={'lba': 100 + j}, op='Guest.Read')
    for k in range(120):
        t = k * 10 * S + 2 * S
        for i, v in enumerate(FVOLS):
            s.observe(t, 'resource_sample', {'kind': 'holder', 'tick': k, 'holder': 'blockvolume-h%d' % i, 'volume': v, 'state': 'active',
                                             'pid': 100 + i, 'start': 5, 'rss_bytes': 60 * MIB, 'fds': 40, 'threads': 12, 'unread': []}, volume=v)
        s.observe(t, 'resource_sample', {'kind': 'host', 'tick': k, 'state': 'active', 'mem_total': 64 * 2**30, 'mem_available': 40 * 2**30})
    if edit:
        edit(s)
    return s.records()


def safety_pass_na(lines, na=()):
    return {'verdict': 'PASS', 'findings': []}


def fjudge(recs, step='2x', **kw):
    return judge(recs, step=step, cell='failover', recovery_from='fault_restore', safety=safety_pass_na, **kw)


def cut_proven(step):
    a = FSTEPS[step][0]
    return a + CUT_AT + CUT_LAT


class Failover(unittest.TestCase):
    ALL = {'L1': 'PASS', 'L2': 'PASS', 'L3': 'PASS', 'L4': 'PASS', 'CUT': 'PASS', 'FENCE': 'PASS', 'COVERAGE': 'PASS'}

    def assertOnly(self, out, line, want):
        got = verdicts(out)
        self.assertEqual(got[line], want, out['lines'][line])
        others = {k: v for k, v in got.items() if k != line and v != 'PASS'}
        self.assertEqual(others, {}, 'other lines moved: %s' % out['lines'])
        self.assertEqual(out['verdict'], want)

    # control 10, the green: every cut volume fences, exits 75, relaunches
    # once and serves 12 s after the heal; every bystander answers ok.
    def test_green_2x_every_cut_volume_fences_relaunches_once_and_serves_after_the_heal(self):
        out = fjudge(run_failover())
        self.assertEqual(verdicts(out), self.ALL, out['lines'])
        self.assertEqual(out['verdict'], 'PASS')
        self.assertTrue(any('v002' in n and 'one declared relaunch' in n for n in out['lines']['L2']['findings']), out['lines']['L2'])

    def test_green_1x_cuts_group_a_and_proves_one_relay(self):
        out = fjudge(run_failover(), step='1x')
        self.assertEqual(verdicts(out), self.ALL, out['lines'])
        self.assertIn('20004', out['lines']['CUT']['findings'][0])

    def test_the_baseline_gets_cut_pass_and_prints_l4_fence_not_applicable(self):
        out = fjudge(run_failover(), step='baseline')
        self.assertEqual(verdicts(out), {'L1': 'PASS', 'L2': 'PASS', 'L3': 'PASS', 'CUT': 'PASS', 'COVERAGE': 'PASS'}, out['lines'])
        self.assertEqual(sorted(out['not_applicable']), ['FENCE', 'L4'])

    def test_red_a_cut_in_the_baseline_is_unknown(self):
        def edit(s):
            s.op(100 * S, 'fault_apply', '', CUT_LAT, result={'probe': 'timeout'},
                 args={'fault_key': 'net_cut:host0', 'cut_set': 'v001', 'probe_ports': '20004'}, op='Env.NetCut')
        out = fjudge(run_failover(edit=edit), step='baseline')
        self.assertEqual(out['lines']['CUT']['verdict'], 'UNKNOWN', out['lines']['CUT'])

    # control 1
    def test_red_a_bystander_relaunch_in_2x_fails_l2(self):
        def edit(s):
            s.observe(FSTEPS['2x'][0] + 200 * S, 'unit_restart', {'volume': 'v003', 'exit_status': 75, 'restart_sec': 5})
        out = fjudge(run_failover(edit=edit))
        self.assertOnly(out, 'L2', 'FAIL')
        self.assertTrue(any('bystander v003' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])

    # control 2
    def test_red_a_cut_volume_first_ok_75_s_after_the_heal_fails_l4(self):
        out = fjudge(run_failover(recover=75 * S))
        self.assertEqual(out['lines']['L4']['verdict'], 'FAIL', out['lines']['L4'])
        self.assertTrue(any('v001' in f and 'no ok probe within 60 s' in f for f in out['lines']['L4']['findings']), out['lines']['L4'])
        self.assertEqual(out['verdict'], 'FAIL')

    # control 3
    def test_red_a_write_acknowledged_25_s_after_the_cut_fails_fence(self):
        def edit(s):
            s.op(cut_proven('2x') + 25 * S, 'write', 'v001', 2 * MS, args={'lba': 900, 'sha256': 'late'})
        out = fjudge(run_failover(edit=edit))
        self.assertOnly(out, 'FENCE', 'FAIL')
        self.assertTrue(any('v001' in f and 'after the fence' in f for f in out['lines']['FENCE']['findings']), out['lines']['FENCE'])

    # FENCE judges an ok by its invocation: invoked 1 ms before the cut
    # proven + 20 s and answered 2 s later is not a finding; invoked at it is.
    def test_an_ok_invoked_just_before_the_fence_and_answered_after_it_is_not_fence_s(self):
        def edit(s):
            s.op(cut_proven('2x') + FENCE_S * S - MS, 'write', 'v001', 2 * S, args={'lba': 900, 'sha256': 'edge'})
        out = fjudge(run_failover(edit=edit))
        self.assertEqual(verdicts(out), self.ALL, out['lines'])

    def test_red_an_ok_invoked_at_the_fence_fails_fence(self):
        def edit(s):
            s.op(cut_proven('2x') + FENCE_S * S, 'write', 'v001', 2 * MS, args={'lba': 900, 'sha256': 'edge'})
        out = fjudge(run_failover(edit=edit))
        self.assertOnly(out, 'FENCE', 'FAIL')
        self.assertTrue(any('v001' in f and 'invoked 0.000 s after the fence' in f for f in out['lines']['FENCE']['findings']), out['lines']['FENCE'])

    # control 4
    def test_red_an_untyped_timeout_on_a_bystander_write_in_2x_fails_l3(self):
        def edit(s):
            s.op(cut_proven('2x') + 30 * S, 'write', 'v004', 30 * S, outcome='unknown', result={'detail': 'runner deadline 30s'},
                 args={'lba': 901, 'sha256': 'x'})
        out = fjudge(run_failover(edit=edit))
        self.assertOnly(out, 'L3', 'FAIL')

    def test_the_cut_volumes_fenced_answers_are_not_l3s(self):
        out = fjudge(run_failover())
        self.assertTrue(any('judged by FENCE and L4' in n and not n.startswith('0 ') for n in out['lines']['L3']['findings']), out['lines']['L3'])

    # control 5
    def test_red_a_probe_gap_of_30_s_is_unknown(self):
        a = FSTEPS['2x'][0]
        out = fjudge(run_failover(probe_skip=lambda v, t: v == 'v003' and a + 20 * S < t < a + 40 * S))
        self.assertOnly(out, 'COVERAGE', 'UNKNOWN')

    def test_red_a_cut_with_no_probe_on_a_cut_volume_is_unknown_nh(self):
        cp = cut_proven('2x')
        out = fjudge(run_failover(probe_skip=lambda v, t: v == 'v002' and cp - 4 * S < t < cp + HOLD))
        self.assertEqual(out['lines']['FENCE']['verdict'], 'UNKNOWN', out['lines']['FENCE'])
        self.assertTrue(any('v002' in u and 'not exercised' in u for u in out['lines']['FENCE']['findings']), out['lines']['FENCE'])
        self.assertEqual(out['verdict'], 'UNKNOWN')

    # control 6
    def test_red_a_second_relaunch_of_a_cut_volume_during_the_cut_fails_l2(self):
        def edit(s):
            s.observe(cut_proven('2x') + 50 * S, 'unit_restart', {'volume': 'v001', 'exit_status': 75, 'restart_sec': 5,
                                                                   'exit_ts': cut_proven('2x') + 44 * S, 'exit_ts_u': S // 2})
        out = fjudge(run_failover(edit=edit))
        self.assertOnly(out, 'L2', 'FAIL')
        self.assertTrue(any('second relaunch of cut volume v001' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])

    def test_red_a_cut_volume_relaunched_after_another_exit_status_fails_l2(self):
        def edit(s):
            for r in s.ev:
                if r[2].get('verb') == 'unit_restart' and r[2]['result']['volume'] == 'v002' and r[0] > FSTEPS['2x'][0]:
                    r[2]['result']['exit_status'] = 1
        out = fjudge(run_failover(edit=edit))
        self.assertOnly(out, 'L2', 'FAIL')

    def test_a_cut_volume_exit_before_the_cut_is_undeclared(self):
        def edit(s):
            s.observe(FSTEPS['2x'][0] + 50 * S, 'unit_restart', {'volume': 'v001', 'exit_status': 75, 'restart_sec': 5,
                                                                  'exit_ts': FSTEPS['2x'][0] + 44 * S, 'exit_ts_u': S // 2})
        self.assertOnly(fjudge(run_failover(edit=edit)), 'L2', 'FAIL')

    # Units are read in a batch just before the step's stop, so a unit
    # restart is observed after the cut whenever its exit happened: it is
    # attributed by its exit_ts. Twins observed at the same boundary: an
    # exit before the cut is an undeclared exit, one inside the cut is the
    # cut's relaunch; an exit time missing or not a time in the step is
    # UNKNOWN.
    def unit_read_at_the_stop(self, exit_ts, drop_key=False, u=S // 2, at=None):
        def edit(s):
            for r in list(s.ev):
                if r[2].get('verb') == 'unit_restart' and r[2]['result']['volume'] == 'v001' and r[0] > FSTEPS['2x'][0]:
                    s.ev.remove(r)
            res = {'volume': 'v001', 'exit_status': 75, 'restart_sec': 5, 'exit_ts': exit_ts, 'exit_ts_u': u}
            if drop_key:
                del res[drop_key if isinstance(drop_key, str) else 'exit_ts']
            s.observe(FSTEPS['2x'][1] - S if at is None else at, 'unit_restart', res)
        return fjudge(run_failover(edit=edit))

    def test_red_a_pre_cut_exit_read_after_the_cut_is_not_the_cut_relaunch(self):
        out = self.unit_read_at_the_stop(FSTEPS['2x'][0] + 50 * S)
        self.assertOnly(out, 'L2', 'FAIL')
        self.assertTrue(any('without a declared kill' in f and 'v001' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])

    def test_a_cut_exit_read_at_the_same_boundary_is_the_cut_relaunch(self):
        out = self.unit_read_at_the_stop(cut_proven('2x') + 20 * S)
        self.assertEqual(verdicts(out), self.ALL, out['lines'])
        self.assertTrue(any('v001' in n and 'one declared relaunch' in n for n in out['lines']['L2']['findings']), out['lines']['L2'])

    def test_red_a_unit_restart_without_a_usable_exit_ts_is_unknown(self):
        for name, ts, drop in (('missing', None, True), ('not a number', 'soon', False), ('a bool', True, False),
                               ('outside the step', FSTEPS['2x'][1] + 10 * S, False)):
            out = self.unit_read_at_the_stop(ts, drop_key=drop)
            self.assertEqual(out['lines']['L2']['verdict'], 'UNKNOWN', '%s: %s' % (name, out['lines']['L2']))
            self.assertTrue(any('exit_ts' in u for u in out['lines']['L2']['findings']), '%s: %s' % (name, out['lines']['L2']))

    # The exit time is an estimate: the read maps the host's wall clock to
    # the history's by one clock sample taken inside the read, so exit_ts
    # carries exit_ts_u, the read's duration on the history's clock. Twins
    # of a pre-cut exit 2 s before the cut's invocation, both read late at
    # the step's stop: with u = 1 s the exit is before the cut (FAIL); with
    # u = 5 s the window [exit_ts - u, exit_ts + u] holds the cut's
    # invocation, so the exit cannot be placed (UNKNOWN), never the cut's.
    def test_red_a_delayed_read_of_a_pre_cut_exit_at_the_boundary_is_unknown(self):
        cut = FSTEPS['2x'][0] + CUT_AT
        out = self.unit_read_at_the_stop(cut - 2 * S, u=5 * S)
        self.assertOnly(out, 'L2', 'UNKNOWN')
        self.assertTrue(any('exit_ts_u' in f and 'v001' in f for f in out['lines']['L2']['findings']), out['lines']['L2'])
        out = self.unit_read_at_the_stop(cut - 2 * S, u=S)
        self.assertOnly(out, 'L2', 'FAIL')

    def test_red_an_exit_window_holding_the_heal_is_unknown(self):
        heal = cut_proven('2x') + HOLD
        self.assertOnly(self.unit_read_at_the_stop(heal - S, u=3 * S), 'L2', 'UNKNOWN')

    def test_red_an_exit_later_than_its_observation_is_unknown(self):
        ets = cut_proven('2x') + 20 * S
        self.assertOnly(self.unit_read_at_the_stop(ets, at=ets - S), 'L2', 'UNKNOWN')

    def test_red_an_exit_without_a_usable_uncertainty_is_unknown(self):
        ets = cut_proven('2x') + 20 * S
        for name, u, drop in (('missing', 0, 'exit_ts_u'), ('negative', -S, False), ('not a number', '1s', False), ('a bool', True, False)):
            out = self.unit_read_at_the_stop(ets, u=u, drop_key=drop)
            self.assertEqual(out['lines']['L2']['verdict'], 'UNKNOWN', '%s: %s' % (name, out['lines']['L2']))

    # A cut holder's unit waits RestartSec before starting it again: the
    # sampler then reads the holder as stopped. Such a sample counts as
    # restarting, not unread, only when (1) its own unit snapshot shows
    # activating/auto-restart, (2) the unit's exit record for the ledger
    # pid it last saw is 75, (3) that exit lies in the cut of a cut volume,
    # (4) the sample is within RestartSec plus one sample interval of the
    # exit, and (5) a unit_restart of that unit from that pid follows; at
    # most one gap per cut volume per cut. Anything else stays unread.
    def stopped_sample(self, vol='v001', after=2 * S, holder='blockvolume-h0', restart=True, extra=None, restart_set=None, own_restart=False, **unit):
        u = {'name': 'u-' + vol, 'active_state': 'activating', 'sub_state': 'auto-restart', 'n_restarts': 0,
             'invocation_id': 'i1', 'ledger_pid': str(100 + FVOLS.index(vol)), 'exit_status': 75}
        u.update(unit)

        def edit(s):
            ets = cut_proven('2x') + 20 * S
            for r in list(s.ev):
                if r[2].get('verb') == 'unit_restart' and r[2]['result']['volume'] == vol and r[0] > FSTEPS['2x'][0]:
                    if not restart:
                        s.ev.remove(r)
                    elif restart_set:
                        r[2]['result'].update(restart_set)
            if own_restart:
                # A unit_restart of this (uncut) volume, tied to its unit and pid, its exit in the cut.
                s.observe(ets + 6 * S, 'unit_restart', {'volume': vol, 'exit_status': 75, 'restart_sec': 5, 'exit_ts': ets, 'exit_ts_u': S // 2,
                                                        'unit': u['name'], 'old_pid': u['ledger_pid'], 'new_pid': '9' + vol[1:]})
            for k, (dt, uu) in enumerate([(after, u)] + (extra or [])):
                s.observe(ets + dt, 'resource_sample', {'kind': 'holder', 'tick': 900 + k, 'holder': holder, 'volume': vol, 'state': 'stopped',
                                                        'pid': None, 'start': None, 'rss_bytes': None, 'fds': None, 'threads': None,
                                                        'unread': [], 'unit': uu}, volume=vol)
        return fjudge(run_failover(edit=edit))

    def test_red_a_cut_holder_read_stopped_in_its_restart_gap_is_restarting(self):
        out = self.stopped_sample()
        self.assertEqual(verdicts(out), self.ALL, out['lines'])
        self.assertTrue(any('restarting' in n and 'v001' in n for n in out['lines']['L2']['findings']), out['lines']['L2'])

    def test_a_stopped_holder_missing_any_condition_is_not_tolerated(self):
        for name, kw in (('(1) the unit not auto-restarting', {'sub_state': 'dead', 'active_state': 'failed'}),
                         ('(1) no unit snapshot', {'name': None, 'active_state': None, 'sub_state': None}),
                         ('(2) no exit record for the ledger pid', {'exit_status': None}),
                         ('(2) another exit status', {'exit_status': 1}),
                         ('(3) a bystander', {'vol': 'v003', 'holder': 'blockvolume-h2'}),
                         ('(3) a bystander with its own restart in the cut', {'vol': 'v003', 'holder': 'blockvolume-h2', 'own_restart': True}),
                         ('(3) the exit before the cut', {'restart_set': {'exit_ts': cut_proven('2x') - 85 * S}, 'after': -100 * S}),
                         ('(4) past RestartSec plus one interval', {'after': 16 * S}),
                         ('(5) no restart follows', {'restart': False}),
                         ('(2) not the pid the samples last saw running', {'ledger_pid': '7999', 'restart_set': {'old_pid': '7999'}}),
                         ('(5) the restart is from another pid', {'restart_set': {'old_pid': '7999'}}),
                         ('(5) the restart is of another unit', {'restart_set': {'unit': 'u-other'}}),
                         ('one gap per cut volume per cut', {'extra': [(3 * S, {'name': 'u-v001', 'active_state': 'activating', 'sub_state': 'auto-restart',
                                                                                 'n_restarts': 1, 'invocation_id': 'i2', 'ledger_pid': '100', 'exit_status': 75})]})):
            out = self.stopped_sample(**kw)
            self.assertNotEqual(out['lines']['L2']['verdict'], 'PASS', '%s: %s' % (name, out['lines']['L2']))
            self.assertTrue(any('not read' in u for u in out['lines']['L2']['findings']), '%s: %s' % (name, out['lines']['L2']))

    # control 8: both relays proven at 2x
    def test_red_2x_with_relay_b_proof_missing_from_the_probe_is_unknown(self):
        out = fjudge(run_failover(cut_result={'probe': '20004:timeout'}))
        self.assertOnly(out, 'CUT', 'UNKNOWN')
        self.assertTrue(any('20005' in u for u in out['lines']['CUT']['findings']), out['lines']['CUT'])

    def test_red_2x_proving_only_relay_a_is_unknown(self):
        out = fjudge(run_failover(cut_args={'probe_ports': '20004'}, cut_result={'probe': 'timeout'}))
        self.assertOnly(out, 'CUT', 'UNKNOWN')

    def test_red_2x_heal_with_relay_b_not_proven_is_unknown(self):
        out = fjudge(run_failover(heal_result={'probe': '20004:open,20005:timeout'}))
        self.assertOnly(out, 'CUT', 'UNKNOWN')

    # review P1-b: a port declared twice, or answered twice, proves no relay
    def test_red_2x_one_relay_port_declared_twice_on_the_cut_and_the_heal_is_unknown(self):
        out = fjudge(run_failover(cut_args={'probe_ports': '20004,20004'}, cut_result={'probe': '20004:timeout'},
                                  heal_args={'probe_ports': '20004,20004'}, heal_result={'probe': '20004:open'}))
        self.assertEqual(out['lines']['CUT']['verdict'], 'UNKNOWN', out['lines']['CUT'])
        f = out['lines']['CUT']['findings']
        self.assertTrue(any(x.startswith('the cut seq') and 'more than once' in x for x in f), f)
        self.assertTrue(any(x.startswith('the heal seq') and 'more than once' in x for x in f), f)

    def test_red_2x_cut_probe_answering_relay_b_twice_is_unknown(self):
        out = fjudge(run_failover(cut_result={'probe': '20004:timeout,20005:open,20005:timeout'}))
        self.assertOnly(out, 'CUT', 'UNKNOWN')
        self.assertTrue(any('ambiguous' in x and 'cut seq' in x for x in out['lines']['CUT']['findings']), out['lines']['CUT'])

    def test_red_2x_heal_probe_answering_relay_b_twice_is_unknown(self):
        out = fjudge(run_failover(heal_result={'probe': '20004:open,20005:timeout,20005:open'}))
        self.assertOnly(out, 'CUT', 'UNKNOWN')
        self.assertTrue(any('ambiguous' in x and 'heal seq' in x for x in out['lines']['CUT']['findings']), out['lines']['CUT'])

    def test_red_a_cut_probe_answering_an_undeclared_port_is_unknown(self):
        out = fjudge(run_failover(cut_result={'probe': '20004:timeout,20005:timeout,20009:timeout'}))
        self.assertOnly(out, 'CUT', 'UNKNOWN')

    # review P1-a: L4 runs from the heal CUT validated, not the first ok
    # fault_restore of any fault in the step
    def test_red_an_unrelated_earlier_restore_does_not_anchor_failover_recovery(self):
        def edit(s):
            s.op(FSTEPS['2x'][0] + 20 * S, 'fault_restore', '', S, args={'fault_key': 'net_cut:host1', 'process': 'cut-y'}, op='Env.NetUncut')
        out = fjudge(run_failover(recover=75 * S, edit=edit))
        self.assertEqual(out['lines']['L4']['verdict'], 'FAIL', out['lines']['L4'])
        self.assertTrue(any('v001' in f and "the cut's heal" in f for f in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_failover_recovery_names_the_validated_heal(self):
        out = fjudge(run_failover())
        self.assertTrue(any("the cut's heal (fault_restore of net_cut:host0) ok seq" in n for n in out['lines']['L4']['findings']), out['lines']['L4'])

    # The v1.1.3 known issue (the re-grant's busy-writer refusal, OWNER 144):
    # exact text only; L3 is KNOWN_ISSUE when it is counted, never PASS.
    def busy_answer(self, detail, also=None):
        def edit(s):
            s.op(FSTEPS['2x'][0] + 150 * S, 'write', 'v003', 2 * MS, outcome='unknown', result={'detail': detail},
                 args={'lba': 900, 'sha256': 'busy'})
            if also is not None:
                s.op(FSTEPS['2x'][0] + 160 * S, 'write', 'v004', 2 * MS, outcome='unknown', result={'detail': also},
                     args={'lba': 901, 'sha256': 'other'})
        return fjudge(run_failover(edit=edit))

    def test_red_the_regrant_busy_text_makes_l3_known_issue_never_pass(self):
        out = self.busy_answer('workspace lease: authority writer busy; retry')
        self.assertOnly(out, 'L3', 'KNOWN_ISSUE')
        self.assertEqual(out['verdict'], 'KNOWN_ISSUE', out['lines'])
        self.assertEqual(out['summary'], 'L3 failed only on the declared known issue', out)
        known = out['known_issues']['regrant_writer_busy']
        self.assertEqual(known['count'], 1, known)
        self.assertEqual(len(known['seqs']), 1, known)
        f = ' '.join(out['lines']['L3']['findings'])
        self.assertIn('OWNER 144', f)
        self.assertIn('v1.1.4 typed-BUSY', f)

    def test_red_the_busy_text_beside_another_untyped_answer_fails_l3(self):
        out = self.busy_answer('workspace lease: authority writer busy; retry', also='some other error')
        self.assertOnly(out, 'L3', 'FAIL')
        self.assertEqual(out['verdict'], 'FAIL')
        self.assertNotIn('summary', out)
        self.assertEqual(out['known_issues']['regrant_writer_busy']['count'], 1)

    def test_no_busy_answer_leaves_l3_pass_and_no_summary(self):
        out = fjudge(run_failover())
        self.assertEqual(out['lines']['L3']['verdict'], 'PASS', out['lines']['L3'])
        self.assertNotIn('summary', out)

    def test_red_the_cli_exits_4_on_the_known_issue(self):
        def edit(s):
            s.op(FSTEPS['2x'][0] + 150 * S, 'write', 'v003', 2 * MS, outcome='unknown',
                 result={'detail': 'workspace lease: authority writer busy; retry'}, args={'lba': 900, 'sha256': 'busy'})
        recs = run_failover(edit=edit)
        with tempfile.TemporaryDirectory() as d:
            h, b = os.path.join(d, 'history.jsonl'), os.path.join(d, 'budgets.json')
            with open(h, 'w', encoding='utf-8', newline='') as f:
                f.write(''.join(json.dumps(r) + '\n' for r in recs))
            with open(b, 'w', encoding='utf-8', newline='') as f:
                f.write(json.dumps(BUDGETS))
            p = subprocess.run([sys.executable, '-I', str(TOOL), h, '--step', '2x', '--budgets', b, '--cell', 'failover',
                                '--recovery-from', 'fault_restore'], capture_output=True, text=True)
        out = json.loads(p.stdout)
        self.assertEqual(out['lines']['L3']['verdict'], 'KNOWN_ISSUE', out['lines']['L3'])
        # The real safety line judges L1 here; with it PASS the step is
        # KNOWN_ISSUE and exits 4, otherwise the worse verdict's exit.
        want = {'PASS': 4, 'UNKNOWN': 3, 'FAIL': 1}[out['lines']['L1']['verdict']]
        self.assertEqual(p.returncode, want, (out['verdict'], p.stderr))

    def test_red_the_regrant_busy_text_with_a_suffix_fails_l3(self):
        out = self.busy_answer('workspace lease: authority writer busy; retry later')
        self.assertOnly(out, 'L3', 'FAIL')
        self.assertEqual(out['known_issues']['regrant_writer_busy'], {'count': 0, 'seqs': []})

    def test_red_a_part_of_the_regrant_busy_text_fails_l3(self):
        out = self.busy_answer('authority writer busy')
        self.assertOnly(out, 'L3', 'FAIL')
        self.assertEqual(out['known_issues']['regrant_writer_busy']['count'], 0)

    def test_the_green_reports_no_known_issue(self):
        self.assertEqual(fjudge(run_failover())['known_issues'], {'regrant_writer_busy': {'count': 0, 'seqs': []}})

    def test_the_snapshot_cell_does_not_exempt_the_regrant_busy_text(self):
        self.assertNotIn('known_issues', judge(run_failover(), step='2x', cell='snapshot', safety=safety_pass_na))

    # observations.regrant_writer_busy_log: a holder-log scrape, never a
    # verdict input.
    W0 = 1_700_000_000 * S   # the runner's wall clock at mono 0

    def logged(self, wall_anchor=True):
        def edit(s):
            for k, v in enumerate(FVOLS):
                s.op(1 * S + k * MS, 'attach', v, 100 * MS, args={'server': 'srv-%s' % v}, op='VolumeHost.Attach')
            if wall_anchor:
                for e in s.ev:
                    if e[2].get('verb') == 'resource_sample':
                        e[2]['from_wall_ns'] = self.W0 + e[0]
        return run_failover(edit=edit)

    def stamp(self, mono):
        return time.strftime('%Y/%m/%d %H:%M:%S', time.localtime((self.W0 + mono) // S))

    def busy_line(self, mono, vol, text='workspace lease: authority writer busy; retry'):
        return ('%s workspace lease: renewal failed after 3ms volume=%s epoch=2 (no limit reached; lease valid until '
                '2023-11-14T22:13:20Z): rpc error: code = FailedPrecondition desc = %s' % (self.stamp(mono), vol, text))

    def logs(self):
        b, x2 = FSTEPS['1x'][0], FSTEPS['2x'][0]
        return {
            'srv-v001.111.log': '\n'.join([self.busy_line(b + 100 * S, 'v001'), self.busy_line(x2 + 100 * S, 'v001'),
                                           self.stamp(x2 + 101 * S) + ' workspace lease: first grant volume=v001']),
            'srv-v001.222.log': '\n'.join([self.busy_line(x2 + 140 * S, 'v001'),
                                           self.busy_line(x2 + 141 * S, 'v001', 'workspace lease: authority writer busy')]),
            'srv-v002.333.log': self.busy_line(x2 + 150 * S, 'v002'),
            'srv-v003.444.log': '', 'srv-v004.555.log': self.busy_line(b + 120 * S, 'v004'),
        }

    def test_the_busy_log_lines_are_counted_per_step_and_volume(self):
        recs = self.logged()
        out2, out1 = fjudge(recs, holder_logs=self.logs()), fjudge(recs, step='1x', holder_logs=self.logs())
        obs2, obs1 = out2['observations']['regrant_writer_busy_log'], out1['observations']['regrant_writer_busy_log']
        self.assertEqual(obs2['2x'], {'v001': 2, 'v002': 1, 'v003': 0, 'v004': 0}, obs2)
        self.assertEqual(obs1['1x'], {'v001': 1, 'v002': 0, 'v003': 0, 'v004': 1}, obs1)
        self.assertEqual(obs2['coverage']['not_collected'], [])

    def test_the_busy_log_lines_leave_every_verdict_as_it_was(self):
        recs = self.logged()
        for step in FSTEPS:
            plain, logged = fjudge(recs, step=step), fjudge(recs, step=step, holder_logs=self.logs())
            self.assertEqual({k: v['verdict'] for k, v in plain['lines'].items()},
                             {k: v['verdict'] for k, v in logged['lines'].items()}, step)
            self.assertEqual(plain['lines'], logged['lines'], step)
            self.assertEqual(plain['verdict'], logged['verdict'], step)

    def test_red_a_near_miss_busy_text_is_not_counted(self):
        logs = {n: '' for n in self.logs()}
        logs['srv-v002.333.log'] = self.busy_line(FSTEPS['2x'][0] + 150 * S, 'v002', 'workspace lease: authority writer busy')
        obs = fjudge(self.logged(), holder_logs=logs)['observations']['regrant_writer_busy_log']
        self.assertEqual(obs['2x']['v002'], 0, obs)

    def test_red_a_missing_holder_log_is_not_collected_never_0(self):
        logs = self.logs()
        del logs['srv-v003.444.log']
        obs = fjudge(self.logged(), holder_logs=logs)['observations']['regrant_writer_busy_log']
        self.assertEqual(obs['2x']['v003'], 'not_collected', obs)
        self.assertEqual(obs['coverage']['not_collected'], ['v003'], obs)
        self.assertEqual(obs['2x']['v001'], 2, obs)

    def test_red_an_unreadable_log_or_a_bad_stamp_is_not_collected_and_moves_no_verdict(self):
        recs, x2 = self.logged(), FSTEPS['2x'][0]
        plain = fjudge(recs)
        for name, text, why in (('srv-v001.222.log', None, 'v001: an unreadable log file'),
                                ('srv-v002.333.log', self.busy_line(x2 + 150 * S, 'v002').replace(self.stamp(x2 + 150 * S), '2026/13/45 25:61:61'),
                                 'v002: a busy line whose stamp does not parse'),
                                ('srv-v002.333.log', self.busy_line(x2 + 150 * S, 'v002').replace(self.stamp(x2 + 150 * S) + ' ', ''),
                                 'v002: a busy line with no log stamp'),
                                ('srv-v002.333.log', self.busy_line(x2 + 150 * S, 'v002').replace(self.stamp(x2 + 150 * S), '2026-12-07T10:00:00'),
                                 'v002: a busy line with no log stamp')):
            logs = self.logs()
            logs[name] = text
            out = fjudge(recs, holder_logs=logs)
            obs = out['observations']['regrant_writer_busy_log']
            vol = why.split(':')[0]
            self.assertEqual(obs['2x'][vol], 'not_collected', obs)
            self.assertEqual(obs['coverage']['not_collected'], [vol], obs)
            self.assertIn(why, obs['coverage']['note'], obs)
            self.assertEqual(plain['lines'], out['lines'], name)
            self.assertEqual(plain['verdict'], out['verdict'], name)

    def test_red_the_cli_survives_an_unreadable_log_and_a_bad_stamp(self):
        # Through the real CLI (the real safety line): a holder log that
        # cannot be opened (a directory under a .log name) and a busy line
        # with an impossible stamp leave the exit code and every line as
        # with no log at all.
        recs = self.logged()
        with tempfile.TemporaryDirectory() as d:
            h, b, logs = os.path.join(d, 'history.jsonl'), os.path.join(d, 'budgets.json'), os.path.join(d, 'vol')
            with open(h, 'w', encoding='utf-8', newline='') as f:
                f.write(''.join(json.dumps(r) + '\n' for r in recs))
            with open(b, 'w', encoding='utf-8', newline='') as f:
                f.write(json.dumps(BUDGETS))
            os.makedirs(os.path.join(logs, 'srv-v001.111.log'))
            x2 = FSTEPS['2x'][0]
            with open(os.path.join(logs, 'srv-v002.333.log'), 'w', encoding='utf-8', newline='') as f:
                f.write(self.busy_line(x2 + 150 * S, 'v002').replace(self.stamp(x2 + 150 * S), '2026/13/45 25:61:61') + '\n')

            def run(extra):
                p = subprocess.run([sys.executable, '-I', str(TOOL), h, '--step', '2x', '--budgets', b, '--cell', 'failover',
                                    '--recovery-from', 'fault_restore'] + extra, capture_output=True, text=True)
                return p.returncode, (json.loads(p.stdout) if p.stdout.strip() else None), p.stderr
            code0, out0, err0 = run([])
            code1, out1, err1 = run(['--holder-logs', logs])
        self.assertIsNotNone(out1, err1)
        self.assertEqual(code0, code1, err1)
        self.assertEqual(out0['lines'], out1['lines'])
        obs = out1['observations']['regrant_writer_busy_log']
        self.assertEqual((obs['2x']['v001'], obs['2x']['v002']), ('not_collected', 'not_collected'), obs)

    def test_red_no_log_directory_or_no_wall_anchor_is_not_collected(self):
        for out in (fjudge(self.logged()), fjudge(self.logged(wall_anchor=False), holder_logs=self.logs())):
            obs = out['observations']['regrant_writer_busy_log']
            self.assertEqual(set(obs['2x'].values()), {'not_collected'}, obs)
            self.assertEqual(obs['coverage']['not_collected'], list(FVOLS), obs)

    def test_red_a_heal_not_completed_ok_leaves_l4_unknown(self):
        def edit(s):
            for e in s.ev:
                if e[2].get('op') == 'Env.NetUncut' and e[2]['kind'] == 'complete' and e[0] > FSTEPS['2x'][0]:
                    e[2]['outcome'] = 'unknown'
        out = fjudge(run_failover(edit=edit))
        self.assertEqual(out['lines']['L4']['verdict'], 'UNKNOWN', out['lines']['L4'])
        self.assertTrue(any('did not complete ok' in u for u in out['lines']['L4']['findings']), out['lines']['L4'])

    def test_red_a_cut_held_under_the_barrier_is_unknown(self):
        out = fjudge(run_failover(hold=40 * S))
        self.assertEqual(out['lines']['CUT']['verdict'], 'UNKNOWN', out['lines']['CUT'])

    # control 9: a write answered ok after the cut and before the fence is
    # C0/C1's (L1), counted by FENCE, not NH
    def test_a_cut_volume_answering_a_write_after_the_cut_before_its_fence_is_judged_not_nh(self):
        def edit(s):
            s.op(cut_proven('2x') + 12 * S, 'write', 'v002', 2 * MS, args={'lba': 902, 'sha256': 'early'})
        out = fjudge(run_failover(edit=edit))
        self.assertEqual(verdicts(out), self.ALL, out['lines'])
        note = next(n for n in out['lines']['FENCE']['findings'] if n.startswith('v002'))
        self.assertRegex(note, r'v002: [1-9][0-9]* answered ok between the cut and the fence')

    def test_red_the_real_l1_judges_a_fenced_probe_write(self):
        # L1 runs the real C0 on the probe view, cut records included: the
        # cut volumes' fenced probe writes are judged there, never dropped.
        recs = run_failover()
        view = oj.probe_history(recs)
        fenced = [r for r in view if r['kind'] == 'invoke' and r.get('volume') == 'v001' and r.get('verb') == 'write'
                  and cut_proven('2x') + FENCE_S * S < r['mono_ns'] < cut_proven('2x') + HOLD]
        self.assertTrue(fenced)
        self.assertTrue(any(r.get('verb') == 'fault_apply' for r in view))

    def test_red_no_cut_record_leaves_l4_and_fence_unknown(self):
        def edit(s):
            s.ev[:] = [e for e in s.ev if not (e[2].get('op') in ('Env.NetCut', 'Env.NetUncut') and e[0] > FSTEPS['2x'][0])]
        out = fjudge(run_failover(edit=edit))
        for k in ('CUT', 'L4', 'FENCE'):
            self.assertEqual(out['lines'][k]['verdict'], 'UNKNOWN', out['lines'][k])

    def test_heal_to_serve_is_observed_per_cut_volume_and_decides_nothing(self):
        out = fjudge(run_failover())
        h = out['observations']['heal_to_serve']
        self.assertEqual(sorted(h), ['v001', 'v002'])
        # the cut volumes answer ok again 12 s after the heal's completion:
        # the first ok after it is the next probe or load answer from there
        for v in ('v001', 'v002'):
            self.assertTrue(12 <= h[v]['seconds'] <= 22, h)
        slow = fjudge(run_failover(recover=50 * S))
        self.assertTrue(all(slow['observations']['heal_to_serve'][v]['seconds'] >= 50 for v in ('v001', 'v002')), slow['observations'])
        self.assertEqual(slow['verdict'], 'PASS', slow['lines'])

    def test_the_other_cells_are_unchanged(self):
        out = judge(run_seed())
        self.assertEqual(sorted(out['lines']), ['COVERAGE', 'L1', 'L2', 'L3', 'L4'])

class FencedProbeDeclaration(unittest.TestCase):
    """The probe series' declaration past a cut volume's fence (v3_probe_series
    around net_cut:host0), as the real C0 and FENCE read it: a probe write
    to the cut volume invoked at the cut proven + the serving bound or later,
    before the heal, carries expect not_ok and host host0. (a) declared and
    refused: PASS; (b) the same refusal undeclared: C0 FAIL; (c) declared and
    answered ok: C0's finding and FENCE FAIL."""

    def history(self, outcome, declare=True):
        s = Seed()
        s.end = 200 * S
        cut_at, lat = 50 * S, 4 * S
        s.op(cut_at, 'fault_apply', '', lat, result={'probe': 'timeout'},
             args={'fault_key': 'net_cut:host0', 'cut_set': 'v001', 'probe_ports': '20004'}, op='Env.NetCut')
        args = {'probe': True, 'lba': 7, 'sha256': 'p1', 'host': 'host0'}
        if declare:
            args['expect'] = 'not_ok'
        res = {} if outcome == 'ok' else {'detail': 'fenced: lease expired'}
        s.op(cut_at + lat + FENCE_S * S + S, 'write', 'v001', 2 * MS, outcome=outcome, result=res, args=args)
        s.op(cut_at + lat + 62 * S, 'fault_restore', '', S, result={'probe': 'open'},
             args={'fault_key': 'net_cut:host0', 'probe_ports': '20004'}, op='Env.NetUncut')
        return s.records()

    def c0(self, recs):
        return oj.hc.check([json.dumps(r) for r in recs])['C0']

    def fence(self, recs):
        return oj.fence_line(recs, oj.cut_of(recs, 0, 200 * S), FENCE_S)

    def test_a_declared_fenced_refusal_past_the_bound_passes(self):
        recs = self.history('refused')
        self.assertEqual(self.c0(recs)['verdict'], 'PASS', self.c0(recs))
        self.assertEqual(self.fence(recs)['verdict'], 'PASS', self.fence(recs))

    def test_a_declared_no_answer_past_the_bound_passes(self):
        recs = self.history('unknown')
        self.assertEqual(self.c0(recs)['verdict'], 'PASS', self.c0(recs))

    def test_c0s_recovering_bound_is_the_judges_l4_bound(self):
        # checks.json net_cut recovering_seconds cites RECOVERY_S; they move together
        self.assertEqual(oj.hc.NET_CUT['recovering_seconds'], oj.RECOVERY_S)

    def test_red_b_the_same_refusal_undeclared_fails_c0(self):
        v = self.c0(self.history('refused', declare=False))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(str(x).startswith('refusal not expected: write v001') for x in v['findings']), v)

    def test_red_c_a_declared_probe_answered_ok_fails_c0_and_fence(self):
        recs = self.history('ok')
        v = self.c0(recs)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(str(x).startswith('declared not ok (expect not_ok) answered ok: write v001') for x in v['findings']), v)
        self.assertEqual(self.fence(recs)['verdict'], 'FAIL', self.fence(recs))


class L3DeviceCommandLatency(unittest.TestCase):
    def load(self, kind='read', fast=20 * MS, slow=None, missing=0, baseline_missing=0, slow_wall=False):
        seed = Seed()
        for window, absent in ((BASE, baseline_missing), (STEP2X, missing)):
            for j in range(100):
                is_2x = window == STEP2X
                own = (slow if slow is not None and j < 2 else fast) if is_2x else 7 * MS
                wall = (3 * S if j < 2 else 30 * MS) if is_2x and slow_wall else max(30 * MS, own)
                res = {}
                if kind in ('read', 'write'):
                    res[kind + '_wait_ns'] = wall - MS
                    if j < absent:
                        res[kind + '_ns_unread'] = 'test node timestamp unavailable'
                    else:
                        res[kind + '_ns'] = own
                seed.op(window[0] + (j + 1) * 2 * S, kind, 'v001', wall, result=res,
                        op='Guest.Read' if kind == 'read' else 'HolderInterface.Commit')
        history = seed.records()
        return oj.l3(history, *STEP2X, '2x', [], (history, BASE))

    def test_fast_device_ignores_slow_harness(self):
        out = self.load(slow_wall=True)
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertTrue(any('harness slow' in f and '2 over' in f for f in out['findings']), out)
        self.assertTrue(any('io_wait' in f for f in out['findings']), out)

    def test_write_uses_its_own_declared_time(self):
        out = self.load(kind='write', slow_wall=True)
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertTrue(any('judged write_ns' in f for f in out['findings']), out)

    def test_slow_device_fails(self):
        out = self.load(slow=100 * MS)
        self.assertEqual(out['verdict'], 'FAIL', out)
        self.assertTrue(any('read_ns' in f and 'p99 100.000 ms' in f and 'seq ' in f for f in out['findings']), out)

    def test_more_than_five_percent_missing_is_unknown(self):
        out = self.load(missing=6)
        self.assertEqual(out['verdict'], 'UNKNOWN', out)
        self.assertTrue(any('6 of 100' in f for f in out['findings']), out)

    def test_more_than_five_percent_missing_at_baseline_is_unknown(self):
        out = self.load(baseline_missing=6)
        self.assertEqual(out['verdict'], 'UNKNOWN', out)
        self.assertTrue(any('over 5% missing' in f and 'read_ns: baseline 6 of 100, 2x 0 of 100' in f
                            for f in out['findings']), out)

    def test_few_missing_are_excluded_and_counted(self):
        out = self.load(missing=3)
        self.assertEqual(out['verdict'], 'PASS', out)
        self.assertTrue(any('n 97' in f and '3 of 100' in f for f in out['findings']), out)

    def test_never_mixes_device_and_wall_samples(self):
        for params in ({'missing': 100}, {'baseline_missing': 100}):
            with self.subTest(params=params):
                out = self.load(**params)
                self.assertEqual(out['verdict'], 'UNKNOWN', out)
                self.assertTrue(any('100 of 100' in f for f in out['findings']), out)

    def test_cut_uses_wall(self):
        out = self.load(kind='cut', slow=350 * MS)
        self.assertEqual(out['verdict'], 'FAIL', out)
        self.assertTrue(any('latency of cut' in f and 'wall' in f and 'seq ' in f for f in out['findings']), out)


if __name__ == '__main__':
    unittest.main()
