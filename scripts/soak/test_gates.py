import json
import os
import subprocess
import sys
import tempfile
import unittest

import gates

HERE = os.path.dirname(os.path.abspath(__file__))
CHECKERS_DIR = os.path.join(HERE, '..', '..', 'checkers')
SOAK = 'C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG'


def series(attr, comparable=True):
    return {'attributed': attr, 'comparable': comparable, 'load_ratio': 1.0}


class RGGate(unittest.TestCase):
    def test_judged_when_the_load_holder_and_objects_are_comparable(self):
        rg = {'coverage': {'rss': {'load': {'blockvolume-a-ld pid 1': series('volume ld')}},
                           'objects': {'load': {'ld': series('volume ld')}}}}
        self.assertEqual(gates.rg_gate(rg, 'ld')[0], 'judged')

    def test_red_stop_when_the_load_volume_is_not_judged(self):
        # 4f's shape: only the session volume's holder, its load ended.
        rg = {'coverage': {'rss': {'load': {'blockvolume-a-sv pid 1': series('volume sv', comparable=False)}},
                           'objects': {'load': {'sv': series('volume sv', comparable=False)}}}}
        verdict, _, why = gates.rg_gate(rg, 'ld')
        self.assertEqual(verdict, 'stop')
        self.assertEqual(len(why), 2)

    def test_red_stop_when_only_objects_are_comparable(self):
        rg = {'coverage': {'rss': {'load': {'blockvolume-a-ld pid 1': series('volume ld', comparable=False)}},
                           'objects': {'load': {'ld': series('volume ld')}}}}
        self.assertEqual(gates.rg_gate(rg, 'ld')[0], 'stop')


class Peek(unittest.TestCase):
    LINE = ('1 answer(s) in an env class but not within its bound, UNKNOWN (the first: op seq %d '
            '(snapshot_delete f003, invoke seq %d): row snapdel.free ...)')

    def test_red_an_unknown_at_the_copy_tail_is_a_recheck_not_a_finding(self):
        # 4g at 23:43Z: op seq 914300, 12 records before the copy's end 914312.
        v2 = {'row_unknowns': [self.LINE % (914300, 914187)]}
        findings, recheck = gates.peek_lines(v2, 914312)
        self.assertEqual((findings, len(recheck)), ([], 1))

    def test_an_unknown_well_before_the_tail_is_a_finding(self):
        v2 = {'row_unknowns': [self.LINE % (500000, 499900)]}
        findings, recheck = gates.peek_lines(v2, 914312)
        self.assertEqual((len(findings), recheck), (1, []))

    def test_the_ops_own_seq_is_read_never_the_invoke_seq(self):
        # The invoke seq (the record the answer refers to) sits right at the
        # tail here, the op's own seq well before it: a finding.
        line = '1 answer(s) UNKNOWN (the first: op seq 500000 (snapshot_delete f003, invoke seq 914300): row x)'
        findings, recheck = gates.peek_lines({'row_unknowns': [line]}, 914312)
        self.assertEqual((len(findings), recheck), (1, []))

    def test_a_fail_is_always_a_finding(self):
        v2 = {'row_fails': ['op seq 914300 (write v1, invoke seq 914299): row x expects ok, observed refused']}
        self.assertEqual(len(gates.peek_lines(v2, 914312)[0]), 1)


def ld_overlap_history(path, volume='ld'):
    """A small real history (the checkers' m0 sample) with a volume (the
    load volume ld by default) whose second write starts before the first is
    answered."""
    with open(os.path.join(CHECKERS_DIR, 'testdata', 'm0-history.jsonl'), encoding='utf-8') as f:
        recs = [json.loads(l) for l in f]
    end = recs.pop()
    t = recs[-1]['mono_ns']
    w = lambda k, **x: dict({'client': 'ld', 'op': 'HolderInterface.Write', 'verb': 'write', 'volume': volume, 'kind': k}, **x)
    extra = [w('invoke', args={'lba': 0}, mono_ns=t + 1), w('invoke', args={'lba': 1}, mono_ns=t + 2),
             w('complete', of='A', outcome='ok', result={}, mono_ns=t + 3), w('complete', of='B', outcome='ok', result={}, mono_ns=t + 4)]
    seq = recs[-1]['seq']
    ids = {}
    for i, r in enumerate(extra):
        r['seq'] = seq + 1 + i
        if r['kind'] == 'invoke':
            ids['AB'[len(ids)]] = r['seq']
    for r in extra:
        if r['kind'] == 'complete':
            r['of'] = ids[r['of']]
    end['seq'] = seq + 1 + len(extra)
    end['mono_ns'] = t + 5
    with open(path, 'w', encoding='utf-8') as f:
        for r in recs + extra + [end]:
            f.write(json.dumps(r) + '\n')


class MidGate(unittest.TestCase):
    def run_checks(self, hist):
        out = hist + '.checks.json'
        subprocess.run([sys.executable, '-I', os.path.join(CHECKERS_DIR, 'history_check.py'), hist, '--json', out,
                        '--checkers', SOAK], capture_output=True, text=True, timeout=600)
        with open(out, encoding='utf-8') as f:
            return json.load(f)

    def test_red_an_overlapping_load_history_stops_at_h2(self):
        d = tempfile.mkdtemp()
        hist = os.path.join(d, 'history.jsonl')
        ld_overlap_history(hist)
        g = gates.mid_gate(self.run_checks(hist), 'ld', SOAK.split(','), 2)
        self.assertEqual(g['gate'], 'stop', g)
        self.assertTrue(any('operations overlap on ld' in w for w in g['why']), g)

    def test_red_an_overlap_on_a_pool_volume_stops_at_h2(self):
        # An overlap on any volume blinds C1-C6 and DUR for the rest of the
        # run: it never heals, so the soak must not run on to a verdict it
        # can no longer give, even when the load volume is not named and
        # the checkers judged something before.
        d = tempfile.mkdtemp()
        hist = os.path.join(d, 'history.jsonl')
        ld_overlap_history(hist, volume='v07')
        g = gates.mid_gate(self.run_checks(hist), 'ld', SOAK.split(','), 2)
        self.assertEqual(g['gate'], 'stop', g)
        self.assertTrue(any('operations overlap on v07' in w for w in g['why']), g)

    def test_red_the_permanent_kind_stops_even_with_judgements(self):
        checks = {c: {'verdict': 'PASS', 'judged': 5, 'findings': []} for c in SOAK.split(',')}
        checks['C2'] = {'verdict': 'UNKNOWN', 'judged': 12, 'findings': ['operations overlap on v07: this checker judges only one-at-a-time histories']}
        self.assertEqual(gates.mid_gate(checks, 'ld', SOAK.split(','), 2)['gate'], 'stop')

    def test_green_the_same_history_without_the_overlap_is_judged_at_h2(self):
        checks = self.run_checks(os.path.join(CHECKERS_DIR, 'testdata', 'm0-history.jsonl'))
        g = gates.mid_gate(checks, 'ld', SOAK.split(','), 2)
        self.assertEqual(g['gate'], 'judged', g)

    def test_a_fail_does_not_stop_and_rg_waits_for_h7(self):
        checks = {c: {'verdict': 'PASS', 'judged': 5, 'findings': []} for c in SOAK.split(',')}
        checks['C0'] = {'verdict': 'FAIL', 'judged': 5, 'findings': ['outcome unknown: write ld seq 9']}
        checks['RG'] = {'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['span below'], 'coverage': {}}
        self.assertEqual(gates.mid_gate(checks, 'ld', SOAK.split(','), 2)['gate'], 'judged')
        g = gates.mid_gate(checks, 'ld', SOAK.split(','), 7)
        self.assertEqual(g['gate'], 'stop', g)
        self.assertEqual(g['rg'], 'stop', g)

    def test_an_unknown_naming_another_volume_with_judgements_does_not_stop(self):
        checks = {c: {'verdict': 'PASS', 'judged': 5, 'findings': []} for c in SOAK.split(',')}
        checks['C6'] = {'verdict': 'UNKNOWN', 'judged': 40, 'findings': ['unknown not resolved: seq 9 snapshot v10']}
        checks['C1'] = {'verdict': 'UNKNOWN', 'judged': 40, 'findings': ['write ld-2 seq 3 not read']}
        self.assertEqual(gates.mid_gate(checks, 'ld', SOAK.split(','), 2)['gate'], 'judged')


if __name__ == '__main__':
    unittest.main()
