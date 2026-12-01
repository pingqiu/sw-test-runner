"""Controls of the fixture read-back check (scenarios/v3block/fixture-readback.py):
a read of an opened KEPT fixture is judged against the fixture's own
history (its last acknowledged write, its fill's named content, or zeros);
a run that changes the fixture, reads too little, or meets a fixture whose
fill is not ok fails; an unknown write allows either value."""
import copy
import hashlib
import importlib.util
import json
import unittest
from pathlib import Path

FX = Path(__file__).resolve().parent.parent / 'scenarios' / 'v3block' / 'fixture-readback.py'
_spec = importlib.util.spec_from_file_location('fixture_readback', FX)
fx = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(fx)

ZERO = hashlib.sha256(bytes(4096)).hexdigest()


def sha(tag):
    return hashlib.sha256(tag.encode()).hexdigest()


class Hist:
    def __init__(self):
        self.recs, self.seq = [], 0

    def op(self, verb, vol='v1', outcome='ok', args=None, result=None):
        self.seq += 1
        i = self.seq
        self.recs.append({'seq': i, 'kind': 'invoke', 'verb': verb, 'volume': vol, 'args': args or {}})
        self.seq += 1
        self.recs.append({'seq': self.seq, 'kind': 'complete', 'of': i, 'outcome': outcome, 'result': result or {}})
        return self


def fixture(fill_outcome='ok', write_outcome='ok'):
    h = Hist()
    h.op('fill', outcome=fill_outcome, args={'lba_stride': 1024, 'chunks': 4, 'block_bytes': 4096, 'round': 'p2'})
    h.op('write', outcome=write_outcome, args={'lba': 1, 'round': 'f1', 'sha256': sha('f1')})
    h.op('write', args={'lba': 1024, 'round': 'f2', 'sha256': sha('f2')})  # over a fill block
    return h.recs


def reads(pairs, extra=None):
    h = Hist()
    for lba, got in pairs:
        h.op('read', args={'lba': lba}, result={'sha256': got})
    for verb in extra or []:
        h.op(verb)
    return h.recs


REAL = Path(__file__).resolve().parent / 'testdata' / 'fixture-v101-head.jsonl'


def head_obs(snaps, current, seq=1, unreadable=False):
    if unreadable:
        return {'seq': seq, 'kind': 'observe', 'verb': 'observe', 'volume': 'v1', 'result': {'head': 'unreadable'}}
    return {'seq': seq, 'kind': 'observe', 'verb': 'observe', 'volume': 'v1',
            'result': {'head': {'gen': seq}, 'snapshots': sorted(snaps),
                       'head_diag': {'claim_id': 'c%d' % seq, 'current': current, 'position': seq, 'snapshots': snaps}}}


def head_fixture():
    h = Hist()
    for n in ('s1', 's2'):
        h.op('snapshot', args={'name': n})
    snaps = {'s1': {'Root': {'Hash': [1]}, 'Position': 1}, 's2': {'Root': {'Hash': [2]}, 'Position': 2}}
    return h.recs + [head_obs(snaps, {'Hash': [9]}, seq=99)], snaps


class FixtureReadback(unittest.TestCase):
    def test_reads_match_the_fixture(self):
        good = [(1, sha('f1')), (0, fx.fill_block('v1', 'p2', 0, 4096)), (2048, fx.fill_block('v1', 'p2', 2048, 4096)),
                (1024, sha('f2')), (5, ZERO), (4096, ZERO)]  # 4096 = chunk 4: beyond the fill's chunks
        judged, problems = fx.check(fixture(), reads(good), 'v1', 6)
        self.assertEqual((judged, problems), (6, []))

    def test_the_fill_formula_is_the_fixtures(self):
        # The digest the real fixture's fill recorded (claude07, 65,536 chunks, stride 1024).
        h = hashlib.sha256()
        for k in range(65536):
            h.update(fx.fill_block('v1', 'p2', k * 1024, 4096).encode() + b'\n')
        self.assertEqual(h.hexdigest(), '3c00a873b5ea23fde9cab09cd7479030d60edd29bf9ed677790c5954a95317c6')

    def test_a_wrong_block_fails(self):
        for lba, got in [(1, sha('f2')), (0, ZERO), (1024, fx.fill_block('v1', 'p2', 1024, 4096)), (5, sha('f1'))]:
            _, problems = fx.check(fixture(), reads([(lba, got)]), 'v1', 1)
            self.assertTrue(any('read lba %d' % lba in p for p in problems), (lba, problems))

    def test_a_run_that_changes_the_fixture_fails(self):
        for verb in sorted(fx.CHANGES):
            _, problems = fx.check(fixture(), reads([(1, sha('f1'))], extra=[verb]), 'v1', 1)
            self.assertTrue(any('changes the fixture: ' + verb in p for p in problems), (verb, problems))

    def test_too_few_reads_fail(self):
        _, problems = fx.check(fixture(), reads([(1, sha('f1'))]), 'v1', 2)
        self.assertIn('1 reads judged, fewer than 2', problems)

    def test_a_fill_not_ok_is_refused(self):
        _, problems = fx.check(fixture(fill_outcome='unknown'), reads([(1, sha('f1'))]), 'v1', 1)
        self.assertTrue(any('fill' in p and 'not ok' in p for p in problems), problems)

    def test_an_unknown_write_allows_either_value(self):
        recs = fixture(write_outcome='ok')
        h = Hist()
        h.seq = 100
        h.op('write', outcome='unknown', args={'lba': 1, 'round': 'f9', 'sha256': sha('f9')})
        for got in (sha('f1'), sha('f9')):
            judged, problems = fx.check(recs + h.recs, reads([(1, got)]), 'v1', 1)
            self.assertEqual(problems, [], got)

    def test_an_unknown_write_keeps_the_value_before_it(self):
        # claude03's control: an unknown write at a never-written lba; the
        # read returns zeros (the write did not land): allowed.
        h = Hist()
        h.op('write', outcome='unknown', args={'lba': 5, 'round': 'u', 'sha256': 'a' * 64})
        for got in (ZERO, 'a' * 64):
            _, problems = fx.check(h.recs, reads([(5, got)]), 'v1', 1)
            self.assertEqual(problems, [], got)
        _, problems = fx.check(h.recs, reads([(5, 'b' * 64)]), 'v1', 1)
        self.assertTrue(problems)

    def test_every_observation_shows_the_fixtures_head(self):
        fix, snaps = head_fixture()
        cur = {'Hash': [9]}
        judged, problems = fx.heads(fix, [head_obs(snaps, cur, 1), head_obs(snaps, cur, 2)], 'v1', 2)
        self.assertEqual((judged, problems), (2, []))
        dropped = {'s1': snaps['s1']}
        moved = copy.deepcopy(snaps)
        moved['s2']['Root'] = {'Hash': [7]}
        for name, obs, want in [
            ('a snapshot dropped', head_obs(dropped, cur), 'names snapshots'),
            ('a snapshot value changed', head_obs(moved, cur), "snapshot values differ from the fixture's: ['s2']"),
            ('the current root changed', head_obs(snaps, {'Hash': [8]}), 'current root differs'),
            ('HEAD unreadable', head_obs(snaps, cur, unreadable=True), 'could not read HEAD'),
        ]:
            _, problems = fx.heads(fix, [obs], 'v1', 1)
            self.assertTrue(any(want in p for p in problems), (name, problems))
        _, problems = fx.heads(fix, [head_obs(snaps, cur)], 'v1', 2)
        self.assertIn('1 observations judged, fewer than 2', problems)

    def test_a_fixture_whose_head_disagrees_with_its_history_is_refused(self):
        fix, snaps = head_fixture()
        extra = Hist()
        extra.seq = 200
        extra.op('snapshot', args={'name': 's3'})   # completed, but not in the last HEAD
        _, problems = fx.heads(fix + extra.recs, [head_obs(snaps, {'Hash': [9]})], 'v1', 1)
        self.assertTrue(any("the fixture's last HEAD names" in p for p in problems), problems)

    def test_the_real_fixtures_head(self):
        # The fixture's snapshot completes and its last observation (claude07, run #242 at 43fe724).
        recs = [json.loads(line) for line in REAL.read_text().splitlines() if line.strip()]
        want, problem = fx.final_head(recs, 'v1')
        self.assertIsNone(problem)
        self.assertEqual(want[0], ['s1', 's2', 's3', 's4', 's5', 's6', 's7'])
        last = [r for r in recs if r.get('kind') == 'observe'][-1]
        judged, problems = fx.heads(recs, [last], 'v1', 1)
        self.assertEqual((judged, problems), (1, []))

    def test_another_volume_is_not_judged(self):
        judged, problems = fx.check(fixture(), reads([(1, ZERO)]), 'v2', 0)
        self.assertEqual((judged, problems), (0, []))


if __name__ == '__main__':
    unittest.main()
