"""C0 and an unknown answer inside a declared fault window.

A store pause is declared in the history as a fault (fault_apply and
fault_restore of one fault_key, checks.json unknown_windows names its
prefix). An operation invoked inside its proven window (after the apply's ok
completion, before the restore's ok completion) whose answer is unknown is
excused only when it RESOLVES: the first observation of its volume after the
window's end places it (took effect or did not), and no later observation
contradicts a "did not". Outside any window the rule is unchanged; inside one
that never resolves C0 still FAILs.

The red is a cut of a real 1 h soak (testdata/c0-store-pause-window.jsonl,
built by testdata/make_c0_store_pause.py): a snapshot of v02 invoked while
the generator's own 75 s store pause was in effect answered outcome_unknown;
the first observation after the pause shows no such snapshot, and the
follow-up snapshot changes the volume before the next healthy point, so the
healthy-point placement cannot place it.
"""
import copy
import json
import unittest
from pathlib import Path

import history_check as hc

CUT = Path(__file__).resolve().parent / 'testdata' / 'c0-store-pause-window.jsonl'
SNAP = 4          # the unknown snapshot's invoke in the cut
APPLY, APPLY_OK, RESTORE, RESTORE_OK = 2, 3, 6, 7
AFTER = 8         # the first observation of the volume after the window's end
NEXT = 9          # the one after it, before the follow-up snapshot


def real():
    return [json.loads(l) for l in CUT.read_text(encoding='utf-8').splitlines() if l.strip()]


def renumbered(recs):
    """recs renumbered from 1 (completions follow)."""
    recs = copy.deepcopy(recs)
    new = {r['seq']: i + 1 for i, r in enumerate(recs)}
    for r in recs:
        r['seq'] = new[r['seq']]
        if r['kind'] == 'complete':
            r['of'] = new[r['of']]
    return recs


def c0(recs):
    return hc.check([json.dumps(r) for r in recs])['C0']


def text(v):
    return '\n'.join(str(x) for x in v['findings'])


class StorePauseWindow(unittest.TestCase):
    def test_the_cut_is_the_real_case(self):
        recs = real()
        inv = recs[SNAP - 1]
        self.assertEqual((inv['kind'], inv['verb'], inv['volume'], inv['args']['name']), ('invoke', 'snapshot', 'v02', 'v02-s11'))
        self.assertEqual(recs[APPLY - 1]['args']['fault_key'], recs[RESTORE - 1]['args']['fault_key'])
        self.assertEqual([r['outcome'] for r in recs if r['kind'] == 'complete' and r['of'] == SNAP], ['unknown'])

    def test_red_the_real_unknown_inside_the_store_pause_resolves_and_passes(self):
        v = c0(real())
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertIn('declared fault window', text(v))
        self.assertIn('seq %d snapshot v02' % SNAP, text(v))
        self.assertIn('did not', text(v))

    def test_found_after_the_window_resolves_too(self):
        recs = real()
        recs[AFTER - 1]['result']['snapshots'] = ['v02-s11']
        for r in recs:
            if r.get('verb') == 'observe' and r['seq'] > AFTER:
                r['result']['snapshots'] = sorted(set(r['result']['snapshots']) | {'v02-s11'})
        v = c0(recs)
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertIn('took effect', text(v))

    def test_control_the_same_unknown_outside_any_window_fails(self):
        recs = renumbered([r for r in real() if r['seq'] not in (APPLY, APPLY_OK, RESTORE, RESTORE_OK)])
        v = c0(recs)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('outcome unknown: snapshot v02 seq', text(v))
        self.assertNotIn('declared fault window', text(v))

    def test_control_invoked_before_the_pause_was_proven_fails(self):
        recs = real()
        # The apply's ok completion after the snapshot's invoke: the call
        # lies outside the proven window (it may have been sent before).
        a, s = recs[APPLY_OK - 1], recs[SNAP - 1]
        a['mono_ns'], s['mono_ns'] = s['mono_ns'], a['mono_ns']
        recs[APPLY_OK - 1], recs[SNAP - 1] = s, a
        recs = renumbered(recs)
        self.assertLess(recs[APPLY_OK - 2]['seq'], recs[SNAP - 1]['seq'])   # the snapshot first now
        v = c0(recs)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('outcome unknown: snapshot v02 seq', text(v))

    def test_control_a_volume_the_pause_does_not_cover_fails(self):
        recs = real()
        recs[APPLY - 1]['args']['volumes'] = 'v09'
        v = c0(recs)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('outcome unknown: snapshot v02 seq', text(v))

    def test_control_inside_the_window_never_resolved_fails(self):
        recs = renumbered([r for r in real() if not (r.get('verb') == 'observe' and r['seq'] > RESTORE_OK)])
        v = c0(recs)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('declared fault window', text(v))
        self.assertIn('not resolved', text(v))

    def test_control_unplaceable_after_the_window_fails(self):
        recs = real()
        del recs[AFTER - 1]['result']['snapshots']   # the names not recorded: nothing places it
        v = c0(recs)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('not resolved', text(v))

    def test_control_appearing_after_it_was_placed_absent_fails(self):
        recs = real()
        recs[NEXT - 1]['result']['snapshots'] = ['v02-s11']   # it lands after the observation that placed it absent
        v = c0(recs)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertIn('declared fault window', text(v))
        self.assertIn('appeared', text(v))


if __name__ == '__main__':
    unittest.main()
