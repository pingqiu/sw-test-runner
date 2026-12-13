"""The golden declared fault windows (testdata/declared-windows): one
synthetic history judged by both the checkers' declared_windows and the Go
load's window reader (packs/v3block capacity_load_window_test.go
TestLoadWindowsMatchTheGoldenDeclaredWindows); the two must yield the same
windows with the same open or closed verdicts."""
import json
import os
import sys
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import history_check as hc  # noqa: E402

D = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'testdata', 'declared-windows')


class GoldenDeclaredWindows(unittest.TestCase):
    def test_declared_windows_yield_the_golden_windows(self):
        with open(os.path.join(D, 'rows.json'), encoding='utf-8') as fh:
            rows = json.load(fh)
        with open(os.path.join(D, 'expected.json'), encoding='utf-8') as fh:
            want = [{k: w[k] for k in ('key', 'apply_seq', 'proof_seq', 'end_seq', 'closed', 'covers')}
                    for w in json.load(fh)['windows']]
        with open(os.path.join(D, 'history.jsonl'), encoding='utf-8') as fh:
            recs = hc.read_history(fh)
        universe = rows['volumes']
        of = {r['seq']: r['of'] for r in recs if r['kind'] == 'complete'}
        with mock.patch.object(hc, 'UNKNOWN_WINDOWS', hc.unknown_window_rows(rows['unknown_windows'])):
            got = []
            for w in hc.declared_windows(hc.operations(recs)):
                covers = [v for v in universe if v in w['volumes']] if w['volumes'] else \
                    (list(universe) if w['scope'] == 'shared_backend' else [])
                got.append({'key': w['key'], 'apply_seq': of[w['proof_seq']], 'proof_seq': w['proof_seq'],
                            'end_seq': w['end_seq'], 'closed': w['end_seq'] is not None, 'covers': covers})
        self.assertEqual(got, want)

    def test_rows_are_a_parameter_and_the_global_is_untouched(self):
        # Two calls with different rows, the module's table left as it is:
        # different windows (the vol_pause: windows only under the rows
        # declaring them), and the module's UNKNOWN_WINDOWS not modified.
        with open(os.path.join(D, 'rows.json'), encoding='utf-8') as fh:
            rows = hc.unknown_window_rows(json.load(fh)['unknown_windows'])
        with open(os.path.join(D, 'history.jsonl'), encoding='utf-8') as fh:
            ops_ = hc.operations(hc.read_history(fh))
        before = hc.UNKNOWN_WINDOWS
        store_only = tuple(r for r in rows if r['fault_key_prefix'] == 'store_pause:')
        both = hc.declared_windows(ops_, rows=rows)
        one = hc.declared_windows(ops_, rows=store_only)
        self.assertIs(hc.UNKNOWN_WINDOWS, before)
        self.assertEqual(sorted({w['key'] for w in both} - {w['key'] for w in one}), ['vol_pause:d', 'vol_pause:e'])
        self.assertFalse([w for w in one if w['key'].startswith('vol_pause:')])
        # The default stays the module's table (C0 and C6 unchanged).
        self.assertEqual(hc.declared_windows(ops_), hc.declared_windows(ops_, rows=hc.UNKNOWN_WINDOWS))


if __name__ == '__main__':
    unittest.main()
