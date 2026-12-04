"""Controls of the format-level keying (checks.json format_level): the rows
whose product rule differs between the cluster's format level 0 (v1.0's
lease rules: a durable horizon, its extender, the barrier also at the
horizon + skew) and level 1 (no horizon: the grant deadline alone) are
judged by the level the history shows in typed form, the holders' attach
level (the observation's chunk_stats FormatV11 and
FormatLevelBehindVolume). Level 0 uses the v1.0 terms, level 1 the level-1
terms; with no level shown a verdict stands only when both levels give it,
else it is UNKNOWN (never a PASS on a level not shown).

The rows: across_master_restart's ceiling across no restart (level 0: the
reading's end + 1.5 x TTL + slack, the extender's horizon; level 1: + 1 x
TTL, the printed expiry is the last grant's deadline), recovery
master_barrier (level 0: the restart + 65 s, the horizon written before the
restart + skew; level 1: the restart + 50 s, the restart deadline + skew),
used by C6's unit-restart rule and FM's barrier ceiling."""
import json
import unittest
from pathlib import Path

import history_check as hc
import product_block as pb
from test_history_check import history, dump, FILES, WS, fm_history

LEVEL1 = {'FormatV11': True, 'FormatLevelBehindVolume': False}
LEVEL0 = {'FormatV11': False, 'FormatLevelBehindVolume': False}
LEVEL0_V11_HEAD = {'FormatV11': True, 'FormatLevelBehindVolume': True}
CHECKS = Path(__file__).resolve().parent.parent / 'packs' / 'v3block' / 'product' / 'checks.json'


def obs(seq, stats, verb='observe'):
    return {'seq': seq, 'kind': 'observe', 'verb': verb, 'volume': 'v1', 'mono_ns': seq, 'result': {} if stats is None else {'chunk_stats': dict(stats)}}


def finalize(seq, outcome='ok'):
    return [{'seq': seq, 'kind': 'invoke', 'op': 'X.Y', 'verb': 'finalize_format', 'volume': '', 'args': {}, 'mono_ns': seq},
            {'seq': seq + 1, 'kind': 'complete', 'of': seq, 'op': 'X.Y', 'verb': 'finalize_format', 'volume': '', 'mono_ns': seq + 1, 'outcome': outcome, 'result': {}}]


def master(seq, level, mono=None, start=None):
    """The runner's read of the master's level: sw-block cluster format-level.
    start: the reading's start (from_mono_ns); by default the record's own
    stamp (a read with no span)."""
    m = seq if mono is None else mono
    return {'seq': seq, 'kind': 'observe', 'client': 'runner', 'verb': 'format_level', 'mono_ns': m, 'from_mono_ns': m if start is None else start,
            'result': {'cluster_format_level': {'exit': 0, 'text': ['format level %d' % level]}}}


class Reader(unittest.TestCase):
    """The holder's attach level from its two booleans, both present and
    consistent: FormatV11 and not behind = attached at level 1; not
    FormatV11 = level 0 (a v1.0 HEAD); FormatV11 and behind = level 0 over a
    v1.1 HEAD. Anything else is no evidence."""

    def test_the_three_consistent_forms(self):
        self.assertEqual(hc.PRODUCT.attach_level(obs(1, LEVEL1))[0], 1)
        self.assertEqual(hc.PRODUCT.attach_level(obs(1, LEVEL0))[0], 0)
        self.assertEqual(hc.PRODUCT.attach_level(obs(1, LEVEL0_V11_HEAD))[0], 0)

    def test_red_inconsistent_missing_or_untyped_is_no_evidence(self):
        for st in ({'FormatV11': False, 'FormatLevelBehindVolume': True},   # behind a v1.1 HEAD it does not run
                   {'FormatV11': True}, {'FormatLevelBehindVolume': False}, {},
                   {'FormatV11': 'true', 'FormatLevelBehindVolume': False}, {'FormatV11': 1, 'FormatLevelBehindVolume': 0}, None):
            self.assertIsNone(hc.PRODUCT.attach_level(obs(1, st)), st)
        self.assertIsNone(hc.PRODUCT.attach_level({'seq': 1, 'kind': 'observe', 'verb': 'observe', 'result': {'chunk_stats': None}}))


class Levels(unittest.TestCase):
    """The cluster's level at a point of the history (format_levels). The
    level only rises, and only by a finalize (a refused one changes
    nothing). The evidence: the master's own answer (format_level, exact at
    its record) and the holders' levels (an attach level or the latest
    assignment's, true at a moment at or before their record). Level 1 at
    a record holds from it on, and before it back to the latest finalize;
    the master's level 0 holds before its record, and after it up to the
    next finalize; a holder's level 0 holds wherever no finalize began
    before the point. Both levels at one point: no level."""

    def levels(self, recs):
        return hc.PRODUCT.format_levels(recs)

    def test_no_finalize_one_level_holds_throughout(self):
        for st, want in ((LEVEL1, 1), (LEVEL0, 0), (LEVEL0_V11_HEAD, 0)):
            at = self.levels([obs(1, None), obs(5, st), obs(9, None)])
            self.assertEqual([at(s)[0] for s in (1, 5, 9, 99)], [want] * 4, st)

    def test_red_no_evidence_or_both_levels_without_a_finalize_is_no_level(self):
        at = self.levels([obs(1, None), obs(2, {'FormatV11': True})])
        self.assertEqual(at(2)[0], None)
        self.assertIn('no record', at(2)[1])
        at = self.levels([obs(1, LEVEL0), obs(5, LEVEL1)])
        self.assertEqual([at(s)[0] for s in (1, 5, 9)], [None] * 3)
        self.assertIn('both', at(9)[1])

    def test_a_finalize_splits_the_history(self):
        recs = [obs(1, LEVEL0)] + finalize(5) + [obs(8, None), obs(10, LEVEL1), obs(12, LEVEL0)]
        at = self.levels(recs)
        # 5: the finalize may be under way; 8 and 9: after it ended, and level 1
        # is shown at 10 with no finalize between
        self.assertEqual([at(s)[0] for s in (1, 4, 5, 8, 9, 10, 12, 99)], [0, 0, None, 1, 1, 1, 1, 1])

    def test_red_a_holder_level_0_after_a_finalize_says_nothing_after_it_began(self):
        # its assignment may predate the finalize; before the finalize it holds
        at = self.levels(finalize(2) + [obs(5, LEVEL0)])
        self.assertEqual([at(s)[0] for s in (1, 2, 5, 9)], [0, None, None, None])

    def test_the_masters_answer_is_exact_at_its_record(self):
        recs = [master(1, 0)] + finalize(5) + [obs(10, LEVEL1)]
        at = self.levels(recs)
        self.assertEqual([at(s)[0] for s in (1, 3, 4, 5, 7, 10)], [0, 0, 0, None, 1, 1])
        at = self.levels(finalize(2) + [master(5, 0)])   # a finalize that did not raise it
        self.assertEqual([at(s)[0] for s in (1, 5, 9)], [0, 0, 0])
        at = self.levels([master(3, 1)])
        self.assertEqual([at(s)[0] for s in (1, 3, 9)], [1, 1, 1])

    def test_a_refused_finalize_changes_nothing(self):
        at = self.levels([master(1, 0)] + finalize(5, 'refused') + [obs(9, None)])
        self.assertEqual([at(s)[0] for s in (1, 6, 9)], [0, 0, 0])

    def test_the_latest_assignment_level_is_evidence(self):
        for v, want in ((1, 1), (0, 0)):
            at = self.levels([{'seq': 4, 'kind': 'observe', 'verb': 'observe', 'volume': 'v1', 'mono_ns': 4, 'result': {'format_level': v}}])
            self.assertEqual(at(9)[0], want)

    def test_red_the_masters_answer_is_read_only_whole(self):
        for res in ({'exit': 0, 'text': ['format level 2']}, {'exit': 1, 'text': ['format level 1']}, {'exit': 0, 'text': ['format level 1', 'x']},
                    {'exit': 0, 'text': ['the format level 1']}, {'exit': 0, 'text': ['format level 01']}, {'exit': 0, 'text': 'format level 1'},
                    {'exit': 0}, {'text': ['format level 1']}, None):
            r = {'seq': 1, 'kind': 'observe', 'verb': 'format_level', 'mono_ns': 1, 'result': {} if res is None else {'cluster_format_level': res}}
            self.assertIsNone(hc.PRODUCT.master_format_level(r), res)
        self.assertEqual(hc.PRODUCT.master_format_level(master(1, 1)), 1)
        self.assertEqual(hc.PRODUCT.master_format_level(master(1, 0)), 0)


class Rows(unittest.TestCase):
    """The description keys the rows on the level, each level with its cite."""

    def test_the_rows_name_both_levels(self):
        checks = json.loads(CHECKS.read_text(encoding='utf-8'))
        row = checks['observation']['across_master_restart'][0]
        self.assertEqual(sorted(row['no_restart_by_format_level']), ['0', '1'])
        self.assertEqual({k: v['ttl_factor'] for k, v in row['no_restart_by_format_level'].items()}, {'0': 1.5, '1': 1})
        mb = next(r for r in checks['recovery'] if r['term'] == 'master_barrier')
        self.assertEqual({k: v['seconds'] for k, v in mb['by_format_level'].items()}, {'0': 65, '1': 50})
        self.assertEqual(hc.RECOVERY['master_barrier'][0][0], 65)
        self.assertEqual(hc.RECOVERY['master_barrier'][1][0], 50)

    def test_red_a_row_missing_a_level_is_refused(self):
        checks = json.loads(CHECKS.read_text(encoding='utf-8'))
        row = checks['observation']['across_master_restart'][0]
        del row['no_restart_by_format_level']['1']
        with self.assertRaises(ValueError):
            pb.bind(checks)
        pb.bind(json.loads(CHECKS.read_text(encoding='utf-8')))


class NoRestartCeiling(unittest.TestCase):
    """across_master_restart across no restart, a lease that does not renew
    at both observations: its expiry at most the later reading's end in wall
    time + factor x TTL (30 s) + slack (2 s), the factor the level's: 1.5 at
    level 0 (end + 47 s), 1 at level 1 (end + 32 s)."""

    E = 1795836866594534158
    R = 1795836850000000000   # the later reading's end in wall time
    S = 10**9

    def text(self, state, expiry, validity):
        return ['volume: v0 (query snapshot, not authority to serve)', 'replica: r1', 'epoch: 1', 'lease state: %s' % state,
                'holder: r1@1 (logical replica)', 'lease expiry_ns: %d; host validity_ns at query: %d' % (expiry, validity),
                'recorded ACK: r1@1 HEAD generation 14', 'host: unknown (not recorded by the master); issued moves and bindings below are separate facts']

    def pair(self, after_expiry, stats=None, states=('revoking', 'revoking')):
        before = {'workspace': {'exit': 0, 'text': self.text(states[0], self.E, 2)}, 'dirs': WS['dirs'], 'snapshots': []}
        later = {'workspace': {'exit': 0, 'text': self.text(states[1], after_expiry, 5)}, 'dirs': WS['dirs'], 'snapshots': []}
        if stats is not None:
            before['chunk_stats'] = later['chunk_stats'] = dict(stats)
        recs = history(('obs', 'v0', 1, FILES, before), ('obs', 'v0', 1, FILES, later))
        o = [r for r in recs if r['kind'] == 'observe']
        o[0]['from_wall_ns'] = self.R - 10 * self.S
        o[-1]['from_wall_ns'] = self.R - (o[-1]['mono_ns'] - o[-1]['from_mono_ns'])
        return hc.baseline(hc.read_history(dump(recs)))

    def changed(self, got):
        return got[0] == 1 and bool(got[1]) and got[1][0].startswith('baseline: v0 changed with no operation on it (workspace')

    def test_level_1_end_plus_32_s(self):
        self.assertEqual(self.pair(self.R + 32 * self.S, LEVEL1), (1, []))
        self.assertTrue(self.changed(self.pair(self.R + 32 * self.S + 1, LEVEL1)))

    def test_red_level_1_a_horizon_ceiling_is_not_allowed(self):
        # 40 s past the end lies within v1.0's horizon ceiling (47 s) but not
        # within level 1's: at level 1 there is no horizon to explain it.
        self.assertTrue(self.changed(self.pair(self.R + 40 * self.S, LEVEL1)))

    def test_level_0_end_plus_47_s(self):
        for st in (LEVEL0, LEVEL0_V11_HEAD):
            self.assertEqual(self.pair(self.R + 47 * self.S, st), (1, []), st)
            self.assertTrue(self.changed(self.pair(self.R + 47 * self.S + 1, st)), st)

    def test_red_no_level_between_the_ceilings_is_not_judged(self):
        # within level 1's ceiling it holds at both levels; past level 0's it
        # fails at both; between them it is not decided: the pair is not
        # compared (not counted, no finding), never passed.
        self.assertEqual(self.pair(self.R + 32 * self.S), (1, []))
        self.assertEqual(self.pair(self.R + 40 * self.S), (0, []))
        self.assertTrue(self.changed(self.pair(self.R + 48 * self.S)))
        self.assertTrue(self.changed(self.pair(self.E - 1)))   # the order is no level's

    def test_red_a_refusal_judged_on_an_undecided_pair_is_not_judged(self):
        before = {'workspace': {'exit': 0, 'text': self.text('revoking', self.E, 2)}, 'dirs': WS['dirs'], 'snapshots': []}
        later = {'workspace': {'exit': 0, 'text': self.text('revoking', self.R + 40 * self.S, 5)}, 'dirs': WS['dirs'], 'snapshots': []}
        sa, sb = hc.observed_state({'seq': 1, 'result': before}), hc.observed_state({'seq': 2, 'result': later})
        for st in (sa, sb):
            st[0]['workspace'].clock['end_wall_ns'] = self.R
        diff, why = hc.state_diff(sa, sb)
        self.assertIsNone(diff)
        self.assertIn('format level', why)


class UnitRestart(unittest.TestCase):
    """C6's unit restart after a master outage: max(exit + regrant 65 s,
    the restart's completion + master_barrier) + start wait 30 s. The exit
    at 20 s, the restart complete at 41 s: level 1 (50 s) gives max(85, 91)
    + 30 = 121 s, level 0 (65 s) max(85, 106) + 30 = 136 s."""

    S = 10**9

    def recs(self, served_at, stats):
        S = self.S
        r = [{'seq': 1, 'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'mono_ns': 1 * S,
              'result': {'healthy': True, 'holders': {'v1': {'pid': 4, 'start': '1'}}, 'not_serving': [], 'down': []}},
             {'seq': 2, 'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': 'v1', 'mono_ns': 2 * S,
              'result': {} if stats is None else {'chunk_stats': dict(stats)}},
             {'seq': 3, 'kind': 'invoke', 'op': 'Env.Kill', 'verb': 'kill', 'volume': '', 'args': {'process': 'blockmaster', 'signal': 'TERM'}, 'mono_ns': 10 * S},
             {'seq': 4, 'kind': 'complete', 'of': 3, 'op': 'Env.Kill', 'verb': 'kill', 'volume': '', 'mono_ns': 11 * S, 'outcome': 'ok', 'result': {}},
             {'seq': 5, 'kind': 'observe', 'client': 'runner', 'verb': 'unit_restart', 'mono_ns': 30 * S,
              'result': {'volume': 'v1', 'exit_status': 75, 'exited_ms_before': 10000, 'new_pid': '5', 'new_start': '2', 'old_pid': '4', 'old_start': '1'}},
             {'seq': 6, 'kind': 'invoke', 'op': 'Env.Restart', 'verb': 'restart', 'volume': '', 'args': {'process': 'blockmaster'}, 'mono_ns': 40 * S},
             {'seq': 7, 'kind': 'complete', 'of': 6, 'op': 'Env.Restart', 'verb': 'restart', 'volume': '', 'mono_ns': 41 * S, 'outcome': 'ok', 'result': {'started_wall_ns': 1}},
             {'seq': 8, 'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'mono_ns': served_at,
              'result': {'healthy': True, 'holders': {'v1': {'pid': 5, 'start': '2'}}, 'not_serving': [], 'down': []}},
             {'seq': 9, 'kind': 'end', 'mono_ns': served_at + 1}]
        return r

    def c6(self, served_at, stats):
        return hc.check(dump(self.recs(served_at, stats)))['C6']

    def unit(self, served_at, stats):
        recs = hc.read_history(dump(self.recs(served_at, stats)))
        return hc.unit_restart_findings(recs, [x for x in recs if x['kind'] == 'observe' and x.get('verb') == 'healthy'])

    def test_level_1_the_restart_plus_50_s(self):
        f, _, timed = self.unit(120 * self.S, LEVEL1)
        self.assertEqual((f, timed), ([], 1))
        f, _, _ = self.unit(122 * self.S, LEVEL1)
        self.assertTrue(f and 'master_barrier 50 s' in f[0] and 'format level 1' in f[0], f)

    def test_red_level_0_the_restart_plus_65_s(self):
        # the horizon a level-0 master wrote before the restart (at most its
        # last renewal + 1.5 TTL) + skew can hold the re-grant past restart + 50 s
        f, _, timed = self.unit(122 * self.S, LEVEL0)
        self.assertEqual((f, timed), ([], 1))
        self.assertEqual(self.c6(135 * self.S, LEVEL0)['verdict'], 'PASS')
        f, _, _ = self.unit(137 * self.S, LEVEL0)
        self.assertTrue(f and 'master_barrier 65 s' in f[0] and 'format level 0' in f[0], f)

    def test_red_no_level_between_the_bounds_is_unknown(self):
        self.assertEqual(self.c6(120 * self.S, None)['verdict'], 'PASS')        # within both
        v = self.c6(122 * self.S, None)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('format level' in x and 'unit restart seq 5' in x for x in v['findings']), v)
        v = self.c6(137 * self.S, None)                                          # past both
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)


class FMCeiling(unittest.TestCase):
    """FM's barrier ceiling after a master restart that completed before the
    refusal: the later of the cut + regrant 65 s and the restart +
    master_barrier. The cut at 20 s (85 s), the restart complete at 40 s:
    level 1 90 s, level 0 105 s."""

    def fm(self, stats, **kw):
        recs = fm_history(refuse_after=True, **kw)
        if stats is not None:
            first = next(r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'observe')
            first['result']['chunk_stats'] = dict(stats)
        return hc.check(dump(recs))['FM']

    def late(self, v):
        return [x for x in v['findings'] if 'refused by the barrier' in x and 'after its ceiling (' in x]

    def test_level_1_restart_plus_50_s(self):
        v = self.fm(LEVEL1, master_restart_at=40, refuse_at=95)
        self.assertTrue(any('5.000 s after its ceiling (the master restart seq' in x and 'master_barrier 50 s' in x for x in self.late(v)), v)

    def test_red_level_0_restart_plus_65_s(self):
        v = self.fm(LEVEL0, master_restart_at=40, refuse_at=95)
        self.assertEqual(self.late(v), [], v)
        v = self.fm(LEVEL0, master_restart_at=40, refuse_at=110)
        self.assertTrue(any('5.000 s after its ceiling (the master restart seq' in x and 'master_barrier 65 s' in x for x in self.late(v)), v)

    def test_red_no_level_between_the_ceilings_is_unknown(self):
        v = self.fm(None, master_restart_at=40, refuse_at=95)
        self.assertEqual(self.late(v), [], v)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('format level' in x and 'not judged' in x for x in v['findings']), v)
        v = self.fm(None, master_restart_at=40, refuse_at=110)
        self.assertTrue(self.late(v), v)
        # no restart: the cut + regrant, no level needed
        v = self.fm(None)
        self.assertTrue(any("refused by the barrier 5.000 s after its ceiling (the cut + regrant 65 s" in x for x in v['findings']), v)


class DelayedMasterRead(unittest.TestCase):
    """The master's answer is recorded after the read ends: its level held at
    some moment of the reading (from_mono_ns to mono_ns), not at the record.
    A level 0 read whose reading overlaps a finalize cannot carry level 0
    past that finalize; one whose reading began after the finalize ended
    holds as before."""

    def recs(self, start):
        return [obs(1, None)] + [dict(r, mono_ns=m) for r, m in zip(finalize(2), (20, 30))] + [master(4, 0, mono=40, start=start)]

    def test_red_a_delayed_zero_overlapping_a_finalize_is_no_level_after_it(self):
        for start in (10, 25):   # began before the finalize, or during it
            at = hc.PRODUCT.format_levels(self.recs(start))
            self.assertEqual(at(5)[0], None, start)
            self.assertEqual(at(4)[0], None, start)

    def test_a_read_begun_after_the_finalize_holds_as_before(self):
        at = hc.PRODUCT.format_levels(self.recs(35))
        self.assertEqual([at(s)[0] for s in (1, 4, 5)], [0, 0, 0])

    def test_a_read_with_no_start_holds_only_before_any_finalize(self):
        r = self.recs(10)
        del r[-1]['from_mono_ns']
        at = hc.PRODUCT.format_levels(r)
        self.assertEqual([at(s)[0] for s in (1, 2, 5)], [0, None, None])


class DefiniteChangeWithUndecidedExpiry(unittest.TestCase):
    """An expiry the format level would decide does not hide a change that is
    known at either level: within the workspace answer (another holder or
    epoch) and in another part (HEAD, snapshots). Only a pair whose sole
    question is the expiry is not compared."""

    E, R, S = NoRestartCeiling.E, NoRestartCeiling.R, NoRestartCeiling.S

    def ws(self, expiry, validity, holder='r1@1'):
        t = NoRestartCeiling.text(None, 'revoking', expiry, validity)
        return [x if not x.startswith('holder:') else 'holder: %s (logical replica)' % holder for x in t]

    def pair(self, later_holder='r1@1', later_gen=1, later_snaps=()):
        before = {'workspace': {'exit': 0, 'text': self.ws(self.E, 2)}, 'dirs': WS['dirs'], 'snapshots': []}
        later = {'workspace': {'exit': 0, 'text': self.ws(self.R + 40 * self.S, 5, later_holder)}, 'dirs': WS['dirs'], 'snapshots': list(later_snaps)}
        recs = history(('obs', 'v0', 1, FILES, before), ('obs', 'v0', later_gen, FILES, later))
        self.wall(recs, 'v0')
        return hc.baseline(hc.read_history(dump(recs)))

    def wall(self, recs, vol):
        o = [r for r in recs if r['kind'] == 'observe' and r.get('volume') == vol]
        o[0]['from_wall_ns'] = self.R - 10 * self.S
        o[-1]['from_wall_ns'] = self.R - (o[-1]['mono_ns'] - o[-1]['from_mono_ns'])

    def test_the_expiry_alone_is_not_compared(self):
        self.assertEqual(self.pair(), (0, []))

    def test_red_an_immutable_workspace_change_is_reported(self):
        checked, f = self.pair(later_holder='r2@2')
        self.assertEqual(checked, 1)
        self.assertTrue(f and 'workspace' in f[0], f)

    def test_red_another_parts_change_is_reported(self):
        for kw, part in (({'later_gen': 2}, 'head'), ({'later_snaps': ['s9']}, 'snapshots')):
            checked, f = self.pair(**kw)
            self.assertEqual(checked, 1, kw)
            self.assertTrue(f and part in f[0], (kw, f))
            self.assertNotIn('workspace', f[0].split('; observations')[0], (kw, f))   # the expiry is not called a change

    def test_red_a_refusal_with_a_change_and_an_undecided_expiry_never_passes(self):
        # A clean baseline pair (v0) and a clean judged refusal (v1) under the
        # same limit as v2's refusal, whose HEAD changed while its lease expiry
        # is undecided: C5 must report v2's change, not PASS on the others.
        NEG = {'expect': 'refused'}
        clean = {'workspace': {'exit': 0, 'text': self.ws(self.E, 2)}, 'dirs': WS['dirs'], 'snapshots': []}
        before = {'workspace': {'exit': 0, 'text': self.ws(self.E, 2)}, 'dirs': WS['dirs'], 'snapshots': []}
        for gen, snaps, want, text in ((4, ['s9'], 'FAIL', 'snapshots changed'),   # a definite change: a violation
                                       (5, [], 'UNKNOWN', 'HEAD generation +1')):    # a HEAD rise the counters must explain
            later = {'workspace': {'exit': 0, 'text': self.ws(self.R + 40 * self.S, 5)}, 'dirs': WS['dirs'], 'snapshots': snaps}
            recs = history(('obs', 'v0', 1, FILES, clean), ('obs', 'v0', 1, FILES, clean),
                           ('obs', 'v1', 4, FILES, clean), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, clean),
                           ('obs', 'v2', 4, FILES, before), ('write', 'v2', NEG, 'refused'), ('obs', 'v2', gen, FILES, later))
            self.wall(recs, 'v2')
            v = hc.check(dump(recs))['C5']
            self.assertEqual(v['verdict'], want, v)
            self.assertTrue(any('v2' in x and text in x for x in v['findings']), v)

    def refusals(self, gen, counters):
        """The history above with v2's HEAD at `gen` after its refusal and,
        when counters, the holder's typed HEAD-write counters bracketing
        both v2 observations (holder_pre and holder, the same process, no
        unknown outcome): before nothing counted, after one clean-end."""
        NEG = {'expect': 'refused'}
        clean = {'workspace': {'exit': 0, 'text': self.ws(self.E, 2)}, 'dirs': WS['dirs'], 'snapshots': []}
        before = dict(clean)
        later = {'workspace': {'exit': 0, 'text': self.ws(self.R + 40 * self.S, 5)}, 'dirs': WS['dirs'], 'snapshots': []}
        if counters:
            zero = {'process_id': 'p1', 'head_writes': {}, 'unknown_outcome': {}, 'last_pass': None, 'passes_ok': 0}
            before = dict(before, holder=dict(zero), holder_pre=dict(zero))
            one = dict(zero, head_writes={'clean-end': 1})
            later = dict(later, holder=dict(one), holder_pre=dict(one))
        recs = history(('obs', 'v0', 1, FILES, clean), ('obs', 'v0', 1, FILES, clean),
                       ('obs', 'v1', 4, FILES, clean), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, clean),
                       ('obs', 'v2', 4, FILES, before), ('write', 'v2', NEG, 'refused'), ('obs', 'v2', gen, FILES, later))
        self.wall(recs, 'v2')
        return hc.check(dump(recs))['C5']

    def test_red_a_change_explained_away_leaves_the_expiry_undecided(self):
        # HEAD 4 -> 5 with the holder's own clean-end counted: consistent
        # with the holder, not bound (review round 4: never a credit), and
        # the expiry stays level-ambiguous: C5 is not PASS.
        v = self.refusals(5, True)
        self.assertTrue(any('HEAD generation +1 NOT explained: consistent with the holder' in x for x in v['findings']), v)
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('limit ordinary write: 1 of 2 refusal(s) judged', v['findings'])
        self.assertTrue(any('v2' in x and 'format level' in x for x in v['findings']), v)

    def test_red_an_expiry_only_refusal_is_unknown_not_a_pass(self):
        v = self.refusals(4, False)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('limit ordinary write: 1 of 2 refusal(s) judged', v['findings'])
        self.assertTrue(any('v2' in x and 'format level' in x for x in v['findings']), v)


class FreshAndLegacyTwins(unittest.TestCase):
    """The same history twice, once a fresh cluster (the master answers
    level 1 at the run's start, as every fresh-cluster run at the pin) and
    once a legacy one (the master answers level 0: a cluster holding v1.0
    data, the only state where v1.0's horizon rules apply). A level-0 rule
    is applied only on the legacy twin's typed evidence; the fresh twin
    gets the level-1 rule; neither falls back to an assumed level."""

    def fm(self, level, refuse_at):
        recs = fm_history(refuse_after=True, master_restart_at=40, refuse_at=refuse_at)
        m = master(0, level, mono=int(0.2 * 10**9))   # after the run header, before anything else
        old = {r['seq']: i + 2 if i else 1 for i, r in enumerate(recs)}
        recs = recs[:1] + [m] + recs[1:]
        for i, r in enumerate(recs):
            r['seq'] = i + 1
        for r in recs:
            if r['kind'] == 'complete':
                r['of'] = old[r['of']]
        return hc.check(dump(recs))['FM']

    def late(self, v):
        return [x for x in v['findings'] if 'refused by the barrier' in x and 'after its ceiling (' in x]

    def test_fm_fresh_twin_restart_plus_50_s(self):
        v = self.fm(1, 95)
        self.assertTrue(any('master_barrier 50 s' in x for x in self.late(v)), v)

    def test_fm_legacy_twin_restart_plus_65_s(self):
        self.assertEqual(self.late(self.fm(0, 95)), [])
        self.assertTrue(any('master_barrier 65 s' in x for x in self.late(self.fm(0, 110))))

    def ceiling_pair(self, level, expiry):
        t = NoRestartCeiling()
        before = {'workspace': {'exit': 0, 'text': t.text('revoking', t.E, 2)}, 'dirs': WS['dirs'], 'snapshots': []}
        later = {'workspace': {'exit': 0, 'text': t.text('revoking', expiry, 5)}, 'dirs': WS['dirs'], 'snapshots': []}
        recs = history(('obs', 'v0', 1, FILES, before), ('obs', 'v0', 1, FILES, later))
        o = [r for r in recs if r['kind'] == 'observe']
        o[0]['from_wall_ns'] = t.R - 10 * t.S
        o[-1]['from_wall_ns'] = t.R - (o[-1]['mono_ns'] - o[-1]['from_mono_ns'])
        recs = [master(0, level, mono=0)] + recs
        for i, r in enumerate(recs):
            r['seq'] = i + 1
        return hc.baseline(hc.read_history(dump(recs)))

    def test_no_restart_fresh_twin_32_s_legacy_twin_47_s(self):
        t = NoRestartCeiling
        self.assertEqual(self.ceiling_pair(1, t.R + 32 * t.S), (1, []))
        self.assertTrue(self.ceiling_pair(1, t.R + 40 * t.S)[1])
        self.assertEqual(self.ceiling_pair(0, t.R + 40 * t.S), (1, []))
        self.assertTrue(self.ceiling_pair(0, t.R + 48 * t.S)[1])


if __name__ == '__main__':
    unittest.main()
