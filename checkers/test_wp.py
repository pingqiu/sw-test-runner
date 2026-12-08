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

    def cut(self, vol, pause, outcome='ok', noop=False, stats=None, load=False, sync=0, ops=None):
        """A cut whose ok answer carries stats.barrierPauseNs = pause and
        stats.syncNs = sync, the in-pause sync (None: the stats lack it; the
        product sends syncNs with every ok cut, so 0 by default), and
        stats.pauseCandidateOps = ops when not None; load: a fill of client
        c2 is in flight over it. The cut's invoke seq."""
        if stats is None:
            stats = {'candidateChunks': 1, 'uploadedChunks': 1}
            if pause is not None:
                stats['barrierPauseNs'] = pause
            if sync is not None:
                stats['syncNs'] = sync
            if ops is not None:
                stats['pauseCandidateOps'] = ops
        res = {'stats': stats, 'noop': noop} if outcome == 'ok' else {'detail': 'x'}
        f = self.invoke('fill', vol, client='c2', args={'round': 'p'}) if load else None
        s = self.invoke('cut', vol, args={'timeout_seconds': 60})
        self.complete(s, outcome, res)
        if f:
            self.complete(f)
        return s

    def observe(self, vol, cut_seq, pause=None, proc='p1', last_cut=True, sync=0, ops=None):
        lc = None
        if cut_seq and last_cut:
            lc = {'CandidateChunks': 1, 'UploadedChunks': 1}
            if pause is not None:
                lc['BarrierPauseNs'] = pause
            if sync is not None:
                lc['SyncNs'] = sync
            if ops is not None:
                lc['PauseCandidateOps'] = ops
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


class PauseMinusSync(unittest.TestCase):
    """W is 4 ms plus one device flush of the dirty tail since the
    pre-barrier sync: per cut, BarrierPauseNs - SyncNs (SyncNs, the device
    sync inside the pause) must be at most 4 ms, idle and under load. A
    total over 4 ms whose excess is all in-pause sync is a named finding,
    not a FAIL; a cut whose SyncNs is not recorded is UNKNOWN (never a PASS
    by subtracting zero); per-candidate work in the pause FAILS."""

    def two(self, idle, loaded):
        """An idle cut and a cut under load, each (pause, sync[, ops]), each
        seen again by an observation. The two cuts' invoke seqs."""
        h = Hist()
        h.observe('v1', 0)
        out = []
        for k, (spec, load) in enumerate(((idle, False), (loaded, True))):
            pause, sync = spec[0], spec[1]
            ops = spec[2] if len(spec) > 2 else None
            out.append(h.cut('v1', pause, sync=sync, ops=ops, load=load))
            h.observe('v1', k + 1, pause, sync=sync, ops=ops)
        return h.end(), out

    def test_red_loaded_total_over_w_all_sync_passes_with_the_finding(self):
        # Mutant red: judging the total (7 ms > 4 ms) FAILS this.
        h, (_, s) = self.two((1 * MS, 200000), (7 * MS, 5 * MS))
        v = judge(h)
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 2), v)
        line = [x for x in v['findings'] if 'total over W by the in-pause sync only' in x]
        self.assertEqual(len(line), 1, v)
        self.assertIn('cut seq %d' % s, line[0])
        self.assertIn('pause 7000000 ns, sync 5000000 ns, pause-sync 2000000 ns', line[0])
        self.assertIn('under load', line[0])
        # SyncNs on its own per cut, and its maximum per class.
        self.assertIn('max sync 200000 ns', [x for x in v['findings'] if x.startswith('idle:')][0])
        self.assertIn('max sync 5000000 ns', [x for x in v['findings'] if x.startswith('under load:')][0])
        self.assertTrue(any(('cut seq %d' % s) in x and 'sync 5000000 ns' in x and 'pause-sync 2000000 ns' in x
                            and 'total over W' not in x for x in v['findings']), v)

    def test_red_loaded_pause_7_sync_2_fails(self):
        # Mutant red: waiving any total whose excess holds some in-pause sync.
        h, (_, s) = self.two((1 * MS, 0), (7 * MS, 2 * MS))
        v = judge(h)
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)
        over = [x for x in v['findings'] if 'over W' in x and 'in-pause sync only' not in x]
        self.assertEqual(len(over), 1, v)
        self.assertIn('cut seq %d' % s, over[0])
        self.assertIn('pause-sync 5000000 ns', over[0])
        self.assertIn('under load', over[0])

    def test_red_idle_pause_4_5_sync_0_4_fails(self):
        # Mutant red: the same waiver; 4.5 - 0.4 = 4.1 ms > 4 ms.
        h, (s, _) = self.two((4500000, 400000), (1 * MS, 0))
        v = judge(h)
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)
        over = [x for x in v['findings'] if 'over W' in x and 'in-pause sync only' not in x]
        self.assertEqual(len(over), 1, v)
        self.assertIn('cut seq %d' % s, over[0])
        self.assertIn('pause-sync 4100000 ns', over[0])
        self.assertIn('idle', over[0])

    def test_exactly_w_after_the_sync_passes(self):
        h, _ = self.two((W + 3 * MS, 3 * MS), (W + 1, 1))
        v = judge(h)
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(len([x for x in v['findings'] if 'in-pause sync only' in x]), 2, v)

    def test_red_sync_absent_is_unknown(self):
        # Mutant red: subtracting 0 for an absent SyncNs PASSES the first
        # (1 ms) and FAILS the second (5 ms); both are UNKNOWN.
        for pause in (1 * MS, 5 * MS):
            h, (s, _) = self.two((pause, None), (1 * MS, 0))
            v = judge(h)
            self.assertEqual(v['verdict'], 'UNKNOWN', (pause, v))
            self.assertTrue(any(('cut seq %d' % s) in x and 'syncNs' in x for x in v['findings']), v)

    def test_red_an_observed_cut_without_its_sync_is_unknown(self):
        # A cut only an observation shows, LastCut without SyncNs.
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 1 * MS)
        h.observe('v1', 1, 1 * MS)
        o = h.observe('v1', 2, 1 * MS, sync=None)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any(('observation seq %d' % o) in x and 'SyncNs' in x for x in v['findings']), v)

    def test_red_an_observed_cut_judges_pause_minus_sync(self):
        # Mutant red: judging the observation's total FAILS this.
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 1 * MS)
        h.observe('v1', 1, 1 * MS)
        o = h.observe('v1', 2, 7 * MS, sync=5 * MS)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any(('observation seq %d' % o) in x and 'in-pause sync only' in x for x in v['findings']), v)

    def test_an_answer_without_the_sync_takes_its_observations(self):
        # The same cut read twice: the observation carries the sync the
        # answer lacks, so the cut is judged (the smaller sync, the larger
        # pause: never a looser reading than either).
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 6 * MS, sync=None)
        h.observe('v1', 1, 6 * MS, sync=3 * MS)
        v = judge(h.end())
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 1), v)
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 6 * MS, sync=3 * MS)
        h.observe('v1', 1, 6 * MS, sync=1 * MS)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('pause-sync 5000000 ns', text(v))

    def test_red_a_sync_longer_than_its_pause_is_unknown(self):
        # Mutant red: accepting it judges a negative pause-sync and PASSES.
        h, (s, _) = self.two((1 * MS, 2 * MS), (1 * MS, 0))
        v = judge(h)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any(('cut seq %d' % s) in x and 'longer than' in x for x in v['findings']), v)

    def test_red_pause_candidate_ops_fail(self):
        # Mutant red: ignoring PauseCandidateOps PASSES this (1 ms, sync 0).
        h, (s, _) = self.two((1 * MS, 0, 3), (1 * MS, 0, 0))
        v = judge(h)
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)
        ops = [x for x in v['findings'] if 'per-candidate operation' in x]
        self.assertEqual(len(ops), 1, v)
        self.assertIn('cut seq %d' % s, ops[0])
        self.assertIn('3 per-candidate operation(s)', ops[0])

    def test_red_pause_candidate_ops_in_an_observation_fail(self):
        h = Hist()
        h.observe('v1', 0)
        h.cut('v1', 1 * MS)
        h.observe('v1', 1, 1 * MS)
        o = h.observe('v1', 2, 1 * MS, ops=2)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(('observation seq %d' % o) in x and '2 per-candidate operation(s)' in x for x in v['findings']), v)

    def test_pause_candidate_ops_not_carried_is_noted(self):
        # The product at the actions' pin sends no pauseCandidateOps: not
        # invented, the cuts without it named in a note.
        v = judge(wp_pass_history())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('pauseCandidateOps not carried', text(v))

    def test_reader_returns_the_sync_beside_the_pause(self):
        r = pb.answer_pause({'kind': 'complete', 'outcome': 'ok',
                             'result': {'stats': {'barrierPauseNs': 7 * MS, 'syncNs': 5 * MS, 'pauseCandidateOps': 0}}})
        self.assertEqual((r['pause'], r['sync'], r['ops']), (7 * MS, 5 * MS, 0), r)
        r = pb.answer_pause({'kind': 'complete', 'outcome': 'ok', 'result': {'stats': {'barrierPauseNs': 7 * MS}}})
        self.assertEqual((r['pause'], r['sync'], r['ops']), (7 * MS, None, None), r)
        self.assertIn('syncNs', r['sync_why'])
        for bad in ('1', -1, True, 1.5):
            r = pb.answer_pause({'kind': 'complete', 'outcome': 'ok', 'result': {'stats': {'barrierPauseNs': 7 * MS, 'syncNs': bad}}})
            self.assertIsNone(r['sync'], bad)
        h = Hist()
        h.observe('v1', 1, 7 * MS, sync=5 * MS, ops=3)
        proc, seq, r = pb.observed_cut(h.recs[-1])
        self.assertEqual((proc, seq, r['pause'], r['sync'], r['ops']), ('p1', 1, 7 * MS, 5 * MS, 3), r)
        h.observe('v1', 1, 7 * MS, sync=None)
        _, _, r = pb.observed_cut(h.recs[-1])
        self.assertEqual((r['pause'], r['sync'], r['ops']), (7 * MS, None, None), r)
        self.assertIn('SyncNs', r['sync_why'])


def loaded_cuts_history(gap=False):
    """The shape of v0-scale's loaded cuts: v3 created, attached, filled and
    cut once idle, each between observations; then three phases, each one
    guest write of many blocks (one invocation per block, one after another)
    and one cut of v3 issued beside it by the same client, the cut invoked
    while a block is in flight and answered while later blocks are written;
    an observation of v3 after each phase. gap: the last phase's cut falls
    between two blocks instead (one completed, the next not yet invoked)."""
    h = Hist()
    h.observe('v3', 0)
    for verb in ('create', 'attach'):
        h.op(verb, 'v3')
        h.observe('v3', 0)
    # The fill as the block pack records it: the args state what it wrote.
    h.complete(h.invoke('fill', 'v3', args={'round': 'p', 'chunks': 1, 'lba_stride': 1024, 'block_bytes': 4096}))
    h.observe('v3', 0)
    h.cut('v3', 1 * MS)
    h.observe('v3', 1, 1 * MS)
    lba = 16
    for k in (1, 2, 3):
        cut = None
        for i in range(8):
            w = h.invoke('write', 'v3', args={'lba': lba, 'sha256': '%064x' % lba, 'round': 'lc%d' % k})
            lba += 1
            if i == 2 and not (gap and k == 3):
                cut = h.invoke('cut', 'v3', args={'timeout_seconds': 300})
            h.complete(w)
            if i == 2 and gap and k == 3:
                cut = h.invoke('cut', 'v3', args={'timeout_seconds': 300})
                h.complete(cut, 'ok', {'stats': {'candidateChunks': 1, 'uploadedChunks': 1, 'barrierPauseNs': 3 * MS, 'syncNs': 0}, 'noop': False})
            elif i == 4 and cut is not None and not (gap and k == 3):
                h.complete(cut, 'ok', {'stats': {'candidateChunks': 1, 'uploadedChunks': 1, 'barrierPauseNs': 2 * MS + k, 'syncNs': 0}, 'noop': False})
        h.observe('v3', 1 + k, (3 * MS) if gap and k == 3 else (2 * MS + k))
    return h.end()


class LoadedCuts(unittest.TestCase):
    """v0-scale's loaded cuts (loaded_cuts true): a write and a cut of the
    same volume from the same client at once give WP its cut under load."""

    def test_a_cut_beside_a_long_write_is_under_load(self):
        h = loaded_cuts_history()
        v = judge(h)
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 4), v)
        self.assertIn('idle: 1 cut(s), max 1000000 ns', text(v))
        self.assertIn('under load: 3 cut(s), max 2000003 ns', text(v))
        # Each loaded cut names the block in flight over it, of its own phase.
        loaded = [r for r in h.recs if r['kind'] == 'invoke' and r['verb'] == 'cut'][1:]
        self.assertEqual(len(loaded), 3)
        top = 'cut seq %d v3' % loaded[2]['seq']
        self.assertIn(top, text(v))

    def test_red_a_cut_between_two_blocks_is_idle(self):
        # The cut's interval overlaps no block's: idle, however long the
        # write around it (classed by the history, never by the step that
        # issued it); with no loaded cut at all, the load case is not
        # exercised. (Why the scenario's write outlasts its cut many times
        # over and the cut starts into it.)
        v = judge(loaded_cuts_history(gap=True))
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 4), v)
        self.assertIn('idle: 2 cut(s), max 3000000 ns', text(v))
        self.assertIn('under load: 2 cut(s), max 2000002 ns', text(v))
        h = Hist()
        h.observe('v3', 0)
        h.cut('v3', 1 * MS)
        h.observe('v3', 1, 1 * MS)
        w = h.invoke('write', 'v3', args={'lba': 16, 'sha256': '0' * 64, 'round': 'lc1'})
        h.complete(w)
        h.cut('v3', 1 * MS)
        h.observe('v3', 2, 1 * MS)
        v = judge(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('no cut under load', text(v))

    def test_the_other_checkers_on_the_loaded_shape(self):
        # C0 judges every outcome (all resolved: nothing to place). A plain
        # cut is not an overlap (NO_DATA_VERBS: it changes no state the data
        # checkers keep), so the data checkers judge the loaded shape.
        out = hc.check(loaded_cuts_history().lines())
        self.assertEqual(out['C0']['verdict'], 'PASS', out['C0'])
        self.assertEqual(hc.overlaps(hc.read_history(loaded_cuts_history().lines())), set())
        for name in ('C1', 'DUR'):
            self.assertNotEqual(out[name]['verdict'], 'UNKNOWN', out[name])
            self.assertNotIn('operations overlap', '\n'.join(map(str, out[name]['findings'])))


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
