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
import re
import unittest
from pathlib import Path
from unittest import mock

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


def c6(recs):
    return hc.check([json.dumps(r) for r in recs])['C6']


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


def violations(v):
    return [str(x) for x in v['findings'] if hc.kind_of(x) == 'violation']


class C6StorePauseWindow(unittest.TestCase):
    """C6 judges the same unknown by the same window rule as C0 (one helper)."""

    def test_red_c6_resolves_the_real_unknown_inside_the_store_pause(self):
        v = c6(real())
        self.assertEqual(v['verdict'], 'PASS', text(v))
        self.assertIn('declared fault window', text(v))
        self.assertIn('unknowns resolved: 1', text(v))

    def test_c6_control_the_same_unknown_outside_any_window_fails(self):
        v = c6(renumbered([r for r in real() if r['seq'] not in (APPLY, APPLY_OK, RESTORE, RESTORE_OK)]))
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertTrue(any('unknown not resolved: seq' in x and 'snapshot v02' in x for x in violations(v)), text(v))

    def test_c6_control_inside_the_window_never_resolved_fails(self):
        v = c6(renumbered([r for r in real() if not (r.get('verb') == 'observe' and r['seq'] > RESTORE_OK)]))
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertTrue(any('declared fault window' in x and 'not resolved' in x for x in violations(v)), text(v))

    def test_c6_control_appearing_after_it_was_placed_absent_fails(self):
        recs = real()
        recs[NEXT - 1]['result']['snapshots'] = ['v02-s11']
        v = c6(recs)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertTrue(any('declared fault window' in x and 'appeared' in x for x in violations(v)), text(v))


def owner(src, pos):
    """The top-level function of history_check.py whose text holds pos
    ('<module>' before the first, or at module level after a def's body
    is not told apart: a top-level statement between defs counts as the
    def above it, and only the globals' lines precede every def)."""
    starts = [(m.start(), m.group(1)) for m in re.finditer(r'^def (\w+)\(', src, re.M)]
    before = [n for s, n in starts if s <= pos]
    return before[-1] if before else '<module>'


class OneWindowRule(unittest.TestCase):
    """One implementation of the window excuse and its resolution: the
    helper window_resolution, which alone reads the declared windows; C0 and
    C6 both call it."""

    def test_both_checkers_call_the_one_helper(self):
        src = Path(hc.__file__).read_text(encoding='utf-8')
        callers = {owner(src, m.start()) for m in re.finditer(r'\bwindow_resolution\(', src)} - {'window_resolution'}
        self.assertEqual(callers, {'c0', 'c6'})
        # Without it neither excuses the real case.
        with mock.patch.object(hc, 'window_resolution', lambda *a, **k: None):
            self.assertEqual(c0(real())['verdict'], 'FAIL')
            self.assertEqual(c6(real())['verdict'], 'FAIL')

    def test_only_the_helper_reads_the_windows_and_places_by_them(self):
        # RG reads the same windows (rg passes the product rows to
        # _rg_store_windows, which calls declared_windows) only to excuse a
        # resource read made inside one; it places no operation by them.
        src = Path(hc.__file__).read_text(encoding='utf-8')
        readers = {owner(src, m.start()) for m in re.finditer(r'\bUNKNOWN_WINDOWS\b', src)}
        self.assertEqual(readers - {'<module>', 'load_product'}, {'declared_windows', 'rg'})
        placers = {owner(src, m.start()) for m in re.finditer(r'window_end=(?!None)', src)}
        self.assertEqual(placers, {'window_resolution'})
        callers = {owner(src, m.start()) for m in re.finditer(r'\bdeclared_windows\(', src)} - {'declared_windows'}
        self.assertEqual(callers, {'window_resolution', '_rg_store_windows'})


class WindowLossesAndOrder(unittest.TestCase):
    """The window rule's own soundness, for C0 and C6 alike: a restore
    invoked before the apply's proof closes no window; a snapshot the first
    list after the window shows, lost from a later list with no delete of it
    or reset of the volume, or shown twice, is no resolution."""

    def test_control_a_restore_invoked_before_the_apply_was_proven_closes_no_window(self):
        recs = real()
        order = [1, APPLY, RESTORE, APPLY_OK, SNAP, SNAP + 1, RESTORE_OK]
        monos = [recs[i - 1]['mono_ns'] for i in range(1, RESTORE_OK + 1)]
        head = [copy.deepcopy(recs[i - 1]) for i in order]
        for r, m in zip(head, monos):
            r['mono_ns'] = m
        recs = renumbered(head + recs[RESTORE_OK:])
        self.assertEqual([r['verb'] for r in recs[1:4]], ['fault_apply', 'fault_restore', 'fault_apply'])
        v = c0(recs)
        self.assertEqual(v['verdict'], 'FAIL', text(v))
        self.assertTrue(any('snapshot v02' in x and 'never closed' in x for x in violations(v)), text(v))
        # C6 judges no history whose operations overlap (the apply and the
        # restore do here): UNKNOWN, never a PASS.
        v = c6(recs)
        self.assertNotEqual(v['verdict'], 'PASS', text(v))

    def test_control_found_after_the_window_then_lost_without_a_delete_fails(self):
        recs = real()
        recs[AFTER - 1]['result']['snapshots'] = ['v02-s11']   # found; the next list (no delete between) lacks it
        for judge in (c0, c6):
            v = judge(recs)
            self.assertEqual(v['verdict'], 'FAIL', (judge.__name__, text(v)))
            self.assertTrue(any('declared fault window' in x and 'lost' in x for x in violations(v)), text(v))

    def test_control_found_twice_in_the_first_list_after_the_window_fails(self):
        recs = real()
        recs[AFTER - 1]['result']['snapshots'] = ['v02-s11', 'v02-s11']
        for r in recs:
            if r.get('verb') == 'observe' and r['seq'] > AFTER:
                r['result']['snapshots'] = sorted(set(r['result']['snapshots']) | {'v02-s11'})   # kept later: only the duplicate is wrong
        for judge in (c0, c6):
            v = judge(recs)
            self.assertEqual(v['verdict'], 'FAIL', (judge.__name__, text(v)))
            self.assertTrue(any('declared fault window' in x and 'twice' in x for x in violations(v)), text(v))


def case(defect, path):
    """The real cut with one defect, judged by one path. defect: clean,
    lost (found by the first list after the window, missing from the next
    with no delete), twice (the first list names it twice), appeared
    (placed absent, then listed), order (the restore invoked before the
    apply's proof). path: fallback (the cut as is: the next healthy point
    lies past a change of the volume, so the window fallback places it) or
    healthy_point (a healthy point right after the restore, before the
    first list: the ordinary healthy-point placement places it)."""
    recs = real()
    if defect == 'lost':
        recs[AFTER - 1]['result']['snapshots'] = ['v02-s11']
    elif defect == 'twice':
        recs[AFTER - 1]['result']['snapshots'] = ['v02-s11', 'v02-s11']
        for r in recs:
            if r.get('verb') == 'observe' and r['seq'] > AFTER:
                r['result']['snapshots'] = sorted(set(r['result']['snapshots']) | {'v02-s11'})
    elif defect == 'appeared':
        recs[NEXT - 1]['result']['snapshots'] = ['v02-s11']
    elif defect == 'order':
        order = [1, APPLY, RESTORE, APPLY_OK, SNAP, SNAP + 1, RESTORE_OK]
        monos = [recs[i - 1]['mono_ns'] for i in range(1, RESTORE_OK + 1)]
        head = [copy.deepcopy(recs[i - 1]) for i in order]
        for r, m in zip(head, monos):
            r['mono_ns'] = m
        recs = head + recs[RESTORE_OK:]
    if path == 'healthy_point':
        i = next(n for n, r in enumerate(recs) if r['kind'] == 'complete' and r['verb'] == 'fault_restore')
        recs.insert(i + 1, {'seq': 0, 'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'mono_ns': recs[i]['mono_ns'] + 1,
                            'result': {'healthy': True}})
    return renumbered(recs)


def window_placements(judge, recs):
    """(verdict, the number of placements by a window's end) of one judge."""
    calls = []
    real_resolve = hc.resolve_unknown

    def spy(*a, **k):
        if k.get('window_end') is not None:
            calls.append(k['window_end'])
        return real_resolve(*a, **k)
    with mock.patch.object(hc, 'resolve_unknown', spy):
        v = judge(recs)
    return v, len(calls)


class EveryPathOneRule(unittest.TestCase):
    """THE WINDOW RULE'S INVARIANT: every path that resolves or places an
    unknown answer invoked inside a declared fault window (the ordinary
    healthy-point placement or the window fallback, in C0 and in C6)
    applies the same restore-order, later-list agreement and duplicate
    checks (history_check.py window_resolution). One test per entry point;
    each pins the path it takes."""

    def judge_path(self, judge, path):
        name = judge.__name__
        v, n = window_placements(judge, case('clean', path))
        self.assertEqual(v['verdict'], 'PASS', (name, path, text(v)))
        # The path taken: the fallback places by the window's end, the
        # healthy point never needs to.
        self.assertEqual(n > 0, path == 'fallback', (name, path, n))
        for defect, words in (('lost', 'lost'), ('twice', 'twice'), ('appeared', 'appeared')):
            v = judge(case(defect, path))
            self.assertEqual(v['verdict'], 'FAIL', (name, path, defect, text(v)))
            self.assertTrue(any('declared fault window' in x and words in x for x in violations(v)), (name, path, defect, text(v)))
        v = judge(case('order', path))
        if judge is c6:
            self.assertNotEqual(v['verdict'], 'PASS', (name, path, 'order', text(v)))   # C6 judges no overlapping history
        else:
            self.assertEqual(v['verdict'], 'FAIL', (name, path, 'order', text(v)))
            self.assertTrue(any('declared fault window' in x and 'never closed' in x for x in violations(v)), (name, path, 'order', text(v)))

    def test_path_c0_healthy_point(self):
        self.judge_path(c0, 'healthy_point')

    def test_path_c0_fallback(self):
        self.judge_path(c0, 'fallback')

    def test_path_c6_healthy_point(self):
        self.judge_path(c6, 'healthy_point')

    def test_path_c6_fallback(self):
        self.judge_path(c6, 'fallback')

    def test_red_healthy_point_twins_fail(self):
        for judge in (c0, c6):
            for defect in ('lost', 'twice'):
                v = judge(case(defect, 'healthy_point'))
                self.assertEqual(v['verdict'], 'FAIL', (judge.__name__, defect, text(v)))
        v = c0(case('order', 'healthy_point'))
        self.assertEqual(v['verdict'], 'FAIL', text(v))

    def test_every_unknown_goes_through_the_helper(self):
        src = Path(hc.__file__).read_text(encoding='utf-8')
        # The later-list and duplicate checks run in the helper alone, and
        # each checker hands it every unknown's ordinary placement, never
        # only an unresolved one.
        checks = {owner(src, m.start()) for m in re.finditer(r'\b_contradicted_later\(', src)} - {'_contradicted_later'}
        self.assertEqual(checks, {'window_resolution'})
        for m in re.finditer(r'window_resolution\(([^\n]*)', src):
            if owner(src, m.start()) in ('c0', 'c6'):
                self.assertNotIn("state == 'unresolved'", m.group(1), m.group(0))


ROW = {'fault_key_prefix': 'store_pause:', 'subjects_arg': 'volumes', 'cite': 'a cite'}


class WindowScope(unittest.TestCase):
    """A window row says its scope: shared_backend (the fault's process
    serves every volume: no volume list means every volume) or per_volume
    (the fault's process serves some volumes: its apply must name them; one
    naming none excuses nothing, and says so)."""

    def test_the_rows_scope_is_typed(self):
        hc.unknown_window_rows([dict(ROW, scope='shared_backend'), dict(ROW, scope='per_volume')])
        for bad in (dict(ROW), dict(ROW, scope='every'), dict(ROW, scope='per_volume', cite='')):
            with self.assertRaises(ValueError, msg=bad):
                hc.unknown_window_rows([bad])

    def test_the_store_pause_row_is_a_shared_backend_with_its_assumption_cited(self):
        rows = json.loads((Path(hc.__file__).resolve().parent.parent / 'packs' / 'v3block' / 'product' / 'checks.json')
                          .read_text(encoding='utf-8'))['unknown_windows']
        row = next(r for r in rows if r['fault_key_prefix'] == 'store_pause:')
        self.assertEqual(row['scope'], 'shared_backend')
        self.assertIn('shared store backend every chunkstore volume uses', row['cite'])

    def test_control_a_per_volume_window_naming_no_volumes_excuses_nothing(self):
        with mock.patch.object(hc, 'UNKNOWN_WINDOWS', (dict(ROW, scope='per_volume'),)):
            for judge in (c0, c6):
                v = judge(real())
                self.assertEqual(v['verdict'], 'FAIL', text(v))
                self.assertIn('names no volumes', text(v))

    def test_a_per_volume_window_naming_the_volume_excuses(self):
        recs = real()
        recs[APPLY - 1]['args']['volumes'] = 'v01 v02'
        with mock.patch.object(hc, 'UNKNOWN_WINDOWS', (dict(ROW, scope='per_volume'),)):
            for judge in (c0, c6):
                v = judge(recs)
                self.assertEqual(v['verdict'], 'PASS', text(v))


if __name__ == '__main__':
    unittest.main()
