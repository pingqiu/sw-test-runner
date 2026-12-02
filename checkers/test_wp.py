"""Controls of WP, the guest write pause of one cut's barrier against the
budget W = 4 ms (the v1.1 cost table's write-pause budget): the maximum over a run, for an idle
cut and for a cut under load. Each red control is a seeded history WP must
catch; the green ones hold the boundary (exactly W passes) and the count (a
cut seen in its answer and in an observation is one cut)."""
import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path

import history_check as hc
import product_block as pb

W = 4000000
MS = 1000000


class Hist:
    """A synthetic history as the executor writes it. Operations of one
    client are sequential; a load (a guest fill of another client) can be
    left in flight over a cut."""

    def __init__(self):
        self.recs, self.t = [], 0

    def _add(self, r, dt=MS):
        self.t += dt
        r['seq'] = len(self.recs) + 1
        r['mono_ns'] = self.t
        self.recs.append(r)
        return r['seq']

    def invoke(self, verb, vol, client='c1', args=None):
        return self._add({'kind': 'invoke', 'client': client, 'op': 'M.A', 'verb': verb, 'volume': vol, 'args': args or {}})

    def complete(self, of, outcome='ok', result=None):
        inv = self.recs[of - 1]
        return self._add({'kind': 'complete', 'of': of, 'client': inv['client'], 'op': inv['op'], 'verb': inv['verb'],
                          'volume': inv['volume'], 'outcome': outcome, 'result': result or {}})

    def op(self, verb, vol, outcome='ok', result=None, client='c1'):
        s = self.invoke(verb, vol, client)
        self.complete(s, outcome, result)
        return s

    def cut(self, vol, pause, outcome='ok', noop=False, stats=None, load=False):
        """A cut whose ok answer carries stats.barrierPauseNs = pause (None:
        the stats lack it); load: a fill of client c2 is in flight over it.
        The cut's invoke seq."""
        if stats is None:
            stats = {'candidateChunks': 1, 'uploadedChunks': 1}
            if pause is not None:
                stats['barrierPauseNs'] = pause
        res = {'stats': stats, 'noop': noop} if outcome == 'ok' else {'detail': 'x'}
        f = self.invoke('fill', vol, client='c2', args={'round': 'p'}) if load else None
        s = self.invoke('cut', vol, args={'timeout_seconds': 60})
        self.complete(s, outcome, res)
        if f:
            self.complete(f)
        return s

    def observe(self, vol, cut_seq, pause=None, proc='p1', last_cut=True):
        lc = None
        if cut_seq and last_cut:
            lc = {'CandidateChunks': 1, 'UploadedChunks': 1}
            if pause is not None:
                lc['BarrierPauseNs'] = pause
        res = {'holder': {'process_id': proc}, 'chunk_stats': {'CutSeq': cut_seq, 'LastCut': lc, 'DirtyChunks': 0}}
        return self._add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': vol, 'from_mono_ns': self.t + 1, 'result': res})

    def end(self):
        self._add({'kind': 'end', 'result': {'open_invocations': 0}})
        return self

    def lines(self):
        return [json.dumps(r) for r in self.recs]


def judge(h):
    return hc.check(h.lines())['WP']


def text(v):
    return '\n'.join(v['findings'])


def wp_pass_history():
    """One idle cut and one cut under load, both at exactly W: a PASS."""
    h = Hist()
    h.op('create', 'v1')
    h.observe('v1', 0)
    h.cut('v1', W)
    h.observe('v1', 1, W)
    h.cut('v1', W, load=True)
    h.observe('v1', 2, W)
    return h.end()


class Budget(unittest.TestCase):
    def test_w_is_the_ruled_constant(self):
        self.assertEqual(pb.WRITE_PAUSE_BUDGET_NS, W)
        # Not a scenario parameter: no checks.json row names it.
        checks = json.loads((Path(__file__).resolve().parent.parent / 'packs' / 'v3block' / 'product' / 'checks.json').read_text(encoding='utf-8'))
        self.assertNotIn('write_pause', json.dumps(checks).lower())
        self.assertNotIn('barrierpause', json.dumps(checks).lower())

    def test_exactly_w_passes_idle_and_under_load(self):
        v = judge(wp_pass_history())
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 2), v)
        self.assertIn('idle: 1 cut(s), max 4000000 ns', text(v))
        self.assertIn('under load: 1 cut(s), max 4000000 ns', text(v))

    def test_red_one_ns_over_w_idle_fails(self):
        h = Hist()
        h.observe('v1', 0)
        s = h.cut('v1', W + 1)
        h.observe('v1', 1, W + 1)
        v = judge(h.end())
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)
        self.assertIn('cut seq %d' % s, text(v))
        self.assertIn('4000001 ns', text(v))
        self.assertIn('idle', v['findings'][0])

    def test_red_4_1_ms_under_load_fails(self):
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 1 * MS)
        h.observe('v1', 1, 1 * MS)
        s = h.cut('v1', 4100000, load=True)
        h.observe('v1', 2, 4100000)
        v = judge(h.end())
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)
        over = [x for x in v['findings'] if 'over W' in x]
        self.assertEqual(len(over), 1, v)
        self.assertIn('cut seq %d' % s, over[0])
        self.assertIn('4100000 ns', over[0])
        self.assertIn('under load', over[0])

    def test_red_an_observed_cut_over_w_fails(self):
        # A cut no operation asked for (the holder's own), seen only in an
        # observation's LastCut: it is measured too.
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 1 * MS)
        h.observe('v1', 1, 1 * MS)
        o = h.observe('v1', 2, W + 5)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('observation seq %d' % o, text(v))
        self.assertIn('4000005 ns', text(v))

    def test_red_over_w_fails_even_beside_an_unmeasured_cut(self):
        h = Hist()
        h.cut('v1', None)
        h.cut('v1', W + 1)
        self.assertEqual(judge(h.end())['verdict'], 'FAIL')


class Unknown(unittest.TestCase):
    def test_red_an_ok_cut_without_the_field_is_unknown(self):
        h = Hist()
        h.cut('v1', 1 * MS)
        s = h.cut('v1', None)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('cut seq %d' % s, text(v))
        self.assertIn('barrierPauseNs', text(v))

    def test_red_an_ok_cut_without_stats_is_unknown(self):
        h = Hist()
        h.cut('v1', 1 * MS)
        s = h.invoke('cut', 'v1')
        h.complete(s, 'ok', {'noop': False})
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('cut seq %d' % s, text(v))

    def test_red_a_pause_that_is_not_a_count_is_unknown(self):
        for bad in ('1000', -1, True, 1.5):
            h = Hist()
            h.cut('v1', 1 * MS)
            h.cut('v1', bad)
            self.assertEqual(judge(h.end())['verdict'], 'UNKNOWN', bad)

    def test_red_no_cut_is_unknown(self):
        h = Hist()
        h.op('create', 'v1')
        h.op('write', 'v1')
        h.observe('v1', 0)
        v = judge(h.end())
        self.assertEqual((v['verdict'], v['judged']), ('UNKNOWN', 0), v)
        self.assertEqual(judge(Hist().end())['verdict'], 'UNKNOWN')

    def test_red_only_refused_or_unknown_cuts_is_unknown(self):
        h = Hist()
        h.cut('v1', None, outcome='refused')
        h.cut('v1', None, outcome='unknown')
        self.assertEqual(judge(h.end())['verdict'], 'UNKNOWN')

    def test_red_load_without_a_cut_under_it_is_unknown(self):
        h = Hist()
        h.op('fill', 'v1')
        h.cut('v1', 1 * MS)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('no cut under load', text(v))

    def test_red_no_idle_cut_is_unknown(self):
        h = Hist()
        h.cut('v1', 1 * MS, load=True)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('no idle cut', text(v))

    def test_an_observed_cut_without_the_field_is_unknown(self):
        h = Hist()
        h.cut('v1', 1 * MS)
        h.observe('v1', 1, 1 * MS)
        o = h.observe('v1', 2, None)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('observation seq %d' % o, text(v))


class Count(unittest.TestCase):
    def test_one_cut_in_its_answer_and_its_observations_counts_once(self):
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 3 * MS)
        h.observe('v1', 1, 3 * MS)
        h.observe('v1', 1, 3 * MS)   # the same cut, seen again
        v = judge(h.end())
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 1), v)

    def test_red_two_cuts_are_two(self):
        # The dedup control's other side: a holder cut after the operation's
        # (CutSeq rose again) is its own measurement.
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 3 * MS)
        h.observe('v1', 1, 3 * MS)
        h.observe('v1', 2, 2 * MS)
        v = judge(h.end())
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 2), v)

    def test_red_cuts_the_count_skipped_are_unknown(self):
        # A capture interval's cuts: the count rose 1 -> 4 (three cuts) with
        # one cut operation between (measured by its answer); the reading's
        # last cut may be that answer's, so it adds no measurement: two cuts'
        # pauses are measured by nobody: UNKNOWN, never PASS.
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 3 * MS)
        h.observe('v1', 1, 3 * MS)
        h.cut('v1', 2 * MS)
        h.observe('v1', 4, 1 * MS)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('2 cut(s) whose write pause nobody measured' in str(x) for x in v['findings']), v['findings'])

    def test_red_a_scheduled_cut_then_an_answered_cut_is_unknown(self):
        # Between two readings: a scheduled cut (no answer), then an answered
        # cut; the reading's LastCut is the answered one's, already counted,
        # so the scheduled cut is measured by nobody: UNKNOWN.
        h = Hist()
        h.observe('v1', 1, 1 * MS)
        h.cut('v1', 2 * MS)
        h.observe('v1', 3, 2 * MS)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('1 cut(s) whose write pause nobody measured' in str(x) for x in v['findings']), v['findings'])

    def test_red_a_first_reading_after_several_cuts_is_unknown(self):
        # No earlier reading: the count says three cuts since the process
        # started, one answered (the reading's last may be it): two unmeasured.
        h = Hist()
        h.cut('v1', 3 * MS)
        h.observe('v1', 3, 2 * MS)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('2 cut(s) whose write pause nobody measured' in str(x) for x in v['findings']), v['findings'])

    def test_a_skipped_cut_over_w_still_fails(self):
        # FAIL wins over the unmeasured cuts' UNKNOWN.
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 5 * MS)
        h.observe('v1', 3, 1 * MS)
        self.assertEqual(judge(h.end())['verdict'], 'FAIL')

    def test_a_new_holder_process_restarts_the_count(self):
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 3 * MS)
        h.observe('v1', 1, 3 * MS, proc='p1')
        h.observe('v1', 1, 2 * MS, proc='p2')   # CutSeq 1 again, of another process: another cut
        v = judge(h.end())
        self.assertEqual(v['judged'], 2, v)

    def test_the_larger_value_wins_when_answer_and_observation_differ(self):
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 3 * MS)
        h.observe('v1', 1, W + 1)
        v = judge(h.end())
        self.assertEqual((v['verdict'], v['judged']), ('FAIL', 1), v)

    def test_a_noop_cut_reporting_zero_is_measured(self):
        h = Hist()
        h.cut('v1', 0, noop=True)
        v = judge(h.end())
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 1), v)
        self.assertIn('idle: 1 cut(s), max 0 ns', text(v))


class Gating(unittest.TestCase):
    """WP runs and is written always (the --only rule drops nothing) but decides a
    run's exit code only where a scenario names it."""

    def run_main(self, h, *args):
        with tempfile.TemporaryDirectory() as d:
            p, out = Path(d) / 'history.jsonl', Path(d) / 'checks.json'
            p.write_text('\n'.join(h.lines()) + '\n', encoding='utf-8')
            so, se = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(so), contextlib.redirect_stderr(se):
                code = hc.main([str(p), '--json', str(out)] + list(args))
            return code, json.loads(out.read_text(encoding='utf-8')), so.getvalue()

    def over(self):
        h = Hist()
        h.op('create', 'v1')
        h.cut('v1', W + 1)
        return h.end()

    def test_wp_is_selectable(self):
        self.assertIn('WP', hc.CHECKERS)
        code, v, out = self.run_main(wp_pass_history(), '--checkers', 'WP')
        self.assertEqual((code, v['WP']['verdict']), (0, 'PASS'), out)
        code, v, out = self.run_main(self.over(), '--checkers', 'WP')
        self.assertEqual(code, 1, out)

    def test_wp_unnamed_decides_nothing(self):
        code, v, out = self.run_main(self.over(), '--checkers', 'C0', '--only')
        self.assertEqual(v['WP']['verdict'], 'FAIL', v['WP'])
        self.assertEqual(code, 0, out)
        self.assertIn('WP FAIL (not named)', out)
        code, v, out = self.run_main(self.over(), '--checkers', 'C0')
        self.assertEqual(code, 0, out)

    def test_wp_is_not_in_the_default_set(self):
        _, _, out = self.run_main(self.over())
        self.assertIn('WP FAIL (not named)', out)


if __name__ == '__main__':
    unittest.main()
