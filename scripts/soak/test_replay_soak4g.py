"""The mid-run check replayed on the 24 h soak's own history of record.

testdata/soak4g-ld.jsonl.gz is that history's load volume up to just past its
first overlap of two data calls (see testdata/make_soak4g_ld.py; source
results/20261212-012018-2ccb/history.jsonl, sha256 e66a583e...7a34c0). The
mid-run check is replayed at copy points every STEP records, as the box does
(histcopy, every soak checker, mid_gate): every point before the overlapping
write must be judged, and the first point at or after it must stop, at the
first soak checker that cannot judge, naming the overlap on the load volume.
Controls: the same history without its overlapping writes never stops; a gate
that does not see the permanent kind does not stop either, so the replay's
stop is the gate's, not the fixture's.
"""
import gzip
import json
import os
import subprocess
import sys
import tempfile
import unittest
from unittest import mock

import gates
import histcopy

HERE = os.path.dirname(os.path.abspath(__file__))
CHECKERS_DIR = os.path.join(HERE, '..', '..', 'checkers')
FIXTURE = os.path.join(HERE, 'testdata', 'soak4g-ld.jsonl.gz')
SOAK = 'C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG'
STEP = 1000
TOP = ('seq', 'kind', 'verb', 'op', 'client', 'volume', 'mono_ns', 'of', 'outcome', 'args', 'result')
ARGS = ('lba', 'round', 'sha256', 'size_bytes', 'expect_row')
RESULT = ('lsn_before', 'lsn_after')


def records():
    with gzip.open(FIXTURE, 'rt', encoding='utf-8') as f:
        return [json.loads(l) for l in f]


def first_overlap(recs):
    """The seq of the first data invoke on a volume with another still open."""
    open_on = {}
    for r in recs:
        if r['kind'] == 'invoke':
            if r['verb'] == 'cut' and not any((r.get('args') or {}).get(k) for k in ('snapshot', 'name')):
                continue
            v = r.get('volume')
            if open_on.get(v):
                return r['seq']
            open_on.setdefault(v, set()).add(r['seq'])
        elif r['kind'] == 'complete':
            for s in open_on.values():
                s.discard(r['of'])
    return None


def without(recs, seq):
    """recs without the invoke seq and its completion, renumbered."""
    keep = [r for r in recs if r['seq'] != seq and r.get('of') != seq]
    new = {r['seq']: i + 1 for i, r in enumerate(keep)}
    out = []
    for r in keep:
        r = dict(r, seq=new[r['seq']])
        if r['kind'] == 'complete':
            r['of'] = new[r['of']]
        out.append(r)
    return out


def replay(recs, points):
    """The mid-run gate at each copy point: [(point, gate)] up to the first stop."""
    d = tempfile.mkdtemp()
    out = []
    for p in points:
        live, cp, checks = (os.path.join(d, '%s.%d' % (n, p)) for n in ('live.jsonl', 'copy.jsonl', 'checks.json'))
        with open(live, 'w', encoding='utf-8') as f:
            for r in recs[:p]:
                f.write(json.dumps(r) + '\n')
        histcopy.copy(live, cp)
        subprocess.run([sys.executable, '-I', os.path.join(CHECKERS_DIR, 'history_check.py'), cp, '--json', checks,
                        '--checkers', SOAK], capture_output=True, text=True, timeout=600)
        with open(checks, encoding='utf-8') as f:
            g = gates.mid_gate(json.load(f), 'ld', SOAK.split(','), 2)
        out.append((p, g))
        if g['gate'] == 'stop':
            break
    return out


def points(recs):
    return list(range(STEP, len(recs), STEP)) + [len(recs)]


class ReplaySoak4g(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.recs = records()
        cls.ov = first_overlap(cls.recs)

    def test_red_the_fixture_keeps_no_location_or_identity_of_the_run(self):
        # The repository is public: only the fields the replay needs, from
        # make_soak4g_ld.py's allowlist; no path, device, layout, server,
        # process or pid of the run it came from.
        with gzip.open(FIXTURE, 'rt', encoding='utf-8') as f:
            text = f.read()
        for bad in ('/data', '/dev/', '.log', 'a-ld', 'a16221f4', 'pid', 'process', 'layout', 'server', 'device', 'holder'):
            self.assertNotIn(bad, text)
        for r in self.recs:
            self.assertLessEqual(set(r), set(TOP), r)
            self.assertLessEqual(set(r.get('args') or {}), set(ARGS), r)
            self.assertLessEqual(set(r.get('result') or {}), set(RESULT), r)

    def test_the_fixture_holds_the_overlap(self):
        self.assertIsNotNone(self.ov)
        inv = next(r for r in self.recs if r['seq'] == self.ov)
        self.assertEqual((inv['verb'], inv['volume']), ('write', 'ld'))

    def test_red_the_replay_stops_at_the_first_point_past_the_overlap(self):
        got = replay(self.recs, points(self.recs))
        before = [(p, g) for p, g in got if p < self.ov]
        self.assertTrue(before and all(g['gate'] == 'judged' for _, g in before), before)
        p, g = got[-1]
        self.assertEqual(g['gate'], 'stop', got[-1])
        self.assertEqual(p, min(q for q in points(self.recs) if q >= self.ov), got[-1])
        first = next(c for c in SOAK.split(',') if any(w.startswith(c + ' ') for w in g['why']))
        self.assertTrue(g['why'][0].startswith(first + ' '), g['why'])
        self.assertIn('operations overlap on ld', g['why'][0])

    def test_control_without_the_overlapping_writes_it_never_stops(self):
        recs = self.recs
        while first_overlap(recs) is not None:
            recs = without(recs, first_overlap(recs))
        self.assertGreater(len(recs), len(self.recs) - 20)
        got = replay(recs, points(recs)[-2:])
        self.assertTrue(all(g['gate'] == 'judged' for _, g in got), got)

    def test_control_a_gate_blind_to_the_permanent_kind_does_not_stop(self):
        last = points(self.recs)[-1]
        with mock.patch.object(gates, 'BLIND', ()), mock.patch.object(gates, 'PERMANENT', gates.re.compile(r'(?!)')):
            got = replay(self.recs, [last])
        self.assertEqual(got[-1][1]['gate'], 'judged', got)


if __name__ == '__main__':
    unittest.main()
