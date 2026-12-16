"""Controls of history_check: the green history of a real M0 run, and one seeded
defect per checker that it must catch (and that no other checker reports)."""
import contextlib
import copy
import io
import json
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import history_check as hc
import product_block as pb
from test_wp import wp_pass_history
from test_gt import gt_pass_history
from test_up import up_pass_history
from test_rg import rg_pass_history

FIXTURE = Path(__file__).resolve().parent / 'testdata' / 'm0-history.jsonl'


def load():
    return [json.loads(l) for l in FIXTURE.read_text(encoding='utf-8').splitlines() if l.strip()]


def dump(recs):
    return [json.dumps(r) for r in recs]


def renumber(recs):
    """Sequence numbers and completion links after records were removed or added."""
    old_to_new = {}
    for i, r in enumerate(recs, 1):
        old_to_new[r['seq']] = i
    for i, r in enumerate(recs, 1):
        r['seq'] = i
        if r['kind'] == 'complete':
            r['of'] = old_to_new[r['of']]
    return recs


def ops(recs, verb, volume=None):
    """(invoke, complete) pairs of a verb, in order."""
    comp = {r['of']: r for r in recs if r['kind'] == 'complete'}
    return [(r, comp.get(r['seq'])) for r in recs if r['kind'] == 'invoke' and r['verb'] == verb and (volume is None or r['volume'] == volume)]


def verdicts(recs, **kw):
    return {k: v['verdict'] for k, v in hc.check(dump(recs), **kw).items()}


class Green(unittest.TestCase):
    def test_the_real_run_passes_c0_to_c3(self):
        v = verdicts(load())
        for name in ('C0', 'C1', 'C2', 'C3'):
            self.assertEqual(v[name], 'PASS', (name, hc.check(dump(load()))[name]))


class ExpectNotOK(unittest.TestCase):
    """C0 and a device step declared not to answer ok (args.expect
    "not_ok"): accepted only on a cut-off host (args.host the net_cut
    fault's host, the invocation inside its proven window); there its
    unknown is the declared outcome and an ok answer the finding; anywhere
    else the declaration is the finding; an undeclared unknown read stays
    unresolved (red control)."""

    def history(self, outcome, expect=True, host='host0', where='inside'):
        """The M0 fixture with, after seq 73: a proven net_cut of host0
        (fault_apply ok ... fault_restore ok) and a read of v2 on `host`
        placed inside the window, before it, or with no cut at all."""
        recs = load()
        at = next(i for i, r in enumerate(recs) if r['seq'] == 73)
        args = {'lba': 4095, 'host': host}
        if expect:
            args['expect'] = 'not_ok'
        res = {'sha256': recs[at]['result']['sha256']} if outcome == 'ok' else {'detail': 'timeout after 15s'}
        key = {'fault_key': 'net_cut:host0'}

        def pair(n, op, verb, a, out, r, vol=''):
            return [{'_id': n, 'kind': 'invoke', 'client': 'c1', 'op': op, 'verb': verb, 'volume': vol, 'args': a},
                    {'_id': n + 'c', '_of': n, 'kind': 'complete', 'client': 'c1', 'op': op, 'verb': verb, 'volume': vol, 'outcome': out, 'result': r}]
        cut = pair('cut', 'Env.NetCut', 'fault_apply', key, 'ok', {'probe': 'timeout'})
        uncut = pair('uncut', 'Env.NetUncut', 'fault_restore', key, 'ok', {'probe': 'open'})
        read = pair('read', 'Guest.Read', 'read', args, outcome, res, 'v2')
        added = {'inside': cut + read + uncut, 'before': read + cut + uncut, 'nocut': read}[where]
        mono = recs[at]['mono_ns']
        for i, r in enumerate(added, 1):
            r['mono_ns'] = mono + i
        recs[at + 1:at + 1] = added
        old = {}
        for i, r in enumerate(recs, 1):
            if '_id' not in r:
                old[r['seq']] = i
            r['seq'] = i
        ids = {r['_id']: r['seq'] for r in recs if '_id' in r}
        for r in recs:
            if r['kind'] == 'complete':
                r['of'] = ids[r.pop('_of')] if '_of' in r else old[r['of']]
            r.pop('_id', None)
        self.read_seq = ids['read']
        return recs

    def c0(self, *a, **kw):
        return hc.check(dump(self.history(*a, **kw)))['C0']

    def test_declared_not_ok_on_the_cut_host_inside_the_cut_passes(self):
        v = self.c0('unknown')
        self.assertEqual(v['verdict'], 'PASS', v)
        # the PASS shows how many answers were excused, and where
        notes = [str(x) for x in v['findings'] if str(x).startswith('declared not ok: ')]
        self.assertEqual(notes, ['declared not ok: 1 (seq %d read v2); answers excused: 1' % self.read_seq], v)

    def test_no_declaration_no_note(self):
        v = hc.check(dump(load()))['C0']
        self.assertFalse(any(str(x).startswith('declared not ok') for x in v['findings']), v)

    def test_answered_ok_is_counted_not_excused(self):
        v = self.c0('ok')
        self.assertIn('declared not ok: 1 (seq %d read v2); answers excused: 0' % self.read_seq, [str(x) for x in v['findings']], v)

    def test_red_declared_not_ok_answered_ok(self):
        v = self.c0('ok')
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(str(x).startswith('declared not ok (expect not_ok) answered ok: read v2') for x in v['findings']), v)

    def test_red_declared_on_host1(self):
        v = self.c0('unknown', host='host1')
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(str(x).startswith("not_ok declared outside a cut-off host's fence: read v2") for x in v['findings']), v)

    def test_red_declared_before_the_cut(self):
        v = self.c0('unknown', where='before')
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(str(x).startswith("not_ok declared outside a cut-off host's fence: read v2") for x in v['findings']), v)

    def test_red_declared_with_no_cut(self):
        v = self.c0('unknown', where='nocut')
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(str(x).startswith("not_ok declared outside a cut-off host's fence: read v2") for x in v['findings']), v)

    def test_red_undeclared_unknown_read_stays_unresolved(self):
        v = self.c0('unknown', expect=False)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('outcome unknown: read v2' in str(x) for x in v['findings']), v)


OLD = '144147f1e1451602c3b3139e5a478e946116fff75c22af76338f1c1c3bffb452'   # v2 lba 4095 in the M0 fixture (the read at seq 73)
NEW = 'ab' * 32
THIRD = 'cd' * 32


class ExpectRecovering(unittest.TestCase):
    """C0, C1 and a device step declared recovering (args.expect
    "recovering": the probe series' probes of a cut volume after the heal):
    an ok is its first ok; a refusal or an unknown is accepted only inside
    [the heal proven, + net_cut recovering_seconds] and before the volume's
    first ok after the heal, both read from the history; anywhere else the
    declaration is the finding. An unknown write declared so stays C1's: its
    lba may read the old or the new value, never a third. And the cut
    window of expect not_ok runs to the heal's ok completion."""

    def history(self, steps):
        """The M0 fixture with, after seq 73 (v2's read of lba 4095), a
        proven net_cut of host0 naming v2 and `steps`: (id, op, verb,
        args, outcome, result, volume, gap_s), each invoke gap_s after the
        record before it and its completion 1 ms later (outcome None: the
        invoke only, its completion placed by a ('<id>c', ...) step).
        Later records shift with them."""
        recs = load()
        at = next(i for i, r in enumerate(recs) if r['seq'] == 73)
        added, t = [], recs[at]['mono_ns']
        steps = [('cut', 'Env.NetCut', 'fault_apply', {'fault_key': 'net_cut:host0', 'cut_set': 'v2'}, 'ok', {'probe': 'timeout'}, '', 0.001)] + steps
        for n, op, verb, a, out, r, vol, gap in steps:
            t += int(gap * 1e9)
            if n.endswith('c') and op is None:
                added.append({'_id': n, '_of': n[:-1], 'kind': 'complete', 'client': 'c1', 'op': verb[0], 'verb': verb[1], 'volume': vol,
                              'outcome': out, 'result': r, 'mono_ns': t})
                continue
            added.append({'_id': n, 'kind': 'invoke', 'client': 'c1', 'op': op, 'verb': verb, 'volume': vol, 'args': a, 'mono_ns': t})
            if out is not None:
                t += 10**6
                added.append({'_id': n + 'c', '_of': n, 'kind': 'complete', 'client': 'c1', 'op': op, 'verb': verb, 'volume': vol,
                              'outcome': out, 'result': r, 'mono_ns': t})
        shift = t - recs[at]['mono_ns']
        for r in recs[at + 1:]:
            r['mono_ns'] += shift
        recs[at + 1:at + 1] = added
        old = {}
        for k, r in enumerate(recs, 1):
            if '_id' not in r:
                old[r['seq']] = k
            r['seq'] = k
        ids = {r['_id']: r['seq'] for r in recs if '_id' in r}
        for r in recs:
            if r['kind'] == 'complete':
                r['of'] = ids[r.pop('_of')] if '_of' in r else old[r['of']]
            r.pop('_id', None)
        return recs

    HEAL = ('heal', 'Env.NetUncut', 'fault_restore', {'fault_key': 'net_cut:host0'}, 'ok', {'probe': 'open'}, '', 30)

    MISSING = object()

    def probe(self, n, verb, outcome, gap, expect='recovering', lba=4095, sha=NEW, host='host0'):
        a = {'lba': lba, 'probe': True}
        if host is not self.MISSING:
            a['host'] = host
        if verb == 'write':
            a['sha256'] = sha
        if expect:
            a['expect'] = expect
        op = 'HolderInterface.Write' if verb == 'write' else 'Guest.Read'
        r = {} if outcome == 'ok' else {'detail': 'fenced'}
        if verb == 'read' and outcome == 'ok':
            r = {'sha256': sha}
        return (n, op, verb, a, outcome, r, 'v2', gap)

    def check(self, steps):
        return hc.check(dump(self.history(steps)))

    def c0(self, steps):
        return self.check(steps)['C0']

    def assertFinding(self, v, text):
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(text in str(x) for x in v['findings']), v)

    # a refusal before the first ok, inside the bound: the declared outcome
    def test_a_refusal_under_recovering_before_the_first_ok_passes(self):
        v = self.c0([self.HEAL, self.probe('p1', 'read', 'refused', 5), self.probe('p2', 'read', 'ok', 5, sha=OLD)])
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('declared recovering: 2', ' '.join(str(x) for x in v['findings']))

    def test_red_a_refusal_after_the_first_ok_fails(self):
        v = self.c0([self.HEAL, self.probe('p1', 'read', 'ok', 5, sha=OLD), self.probe('p2', 'read', 'refused', 5)])
        self.assertFinding(v, "recovering declared outside a cut volume's recovery: read v2")
        self.assertFinding(v, 'an ok answer on v2')

    def test_red_a_refusal_at_the_heal_plus_61_s_fails(self):
        v = self.c0([self.HEAL, self.probe('p1', 'read', 'refused', 61), self.probe('p2', 'read', 'ok', 1, sha=OLD)])
        self.assertFinding(v, 'past recovering_seconds 60')

    def test_red_recovering_with_no_heal_fails(self):
        v = self.c0([self.probe('p1', 'read', 'refused', 5),
                     ('heal', 'Env.NetUncut', 'fault_restore', {'fault_key': 'net_cut:host0'}, 'ok', {'probe': 'open'}, '', 30),
                     self.probe('p2', 'read', 'ok', 1, sha=OLD)])
        self.assertFinding(v, 'no proven heal of the latest cut naming v2')

    def test_an_ok_under_recovering_is_normal_even_past_the_bound(self):
        v = self.c0([self.HEAL, self.probe('p1', 'read', 'ok', 90, sha=OLD)])
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_recovering_needs_the_cited_bound(self):
        with mock.patch.dict(hc.NET_CUT, {'recovering_cite': ''}):
            v = self.c0([self.HEAL, self.probe('p1', 'read', 'refused', 5), self.probe('p2', 'read', 'ok', 5, sha=OLD)])
        self.assertFinding(v, 'no cited recovering_seconds')

    # an unknown recovering write may have been applied: old or new reads
    # back, a third value never
    def unknown_write(self, got, expect='recovering', where='after'):
        w = self.probe('w', 'write', 'unknown', 5, expect=expect)
        r = self.probe('r', 'read', 'ok', 5, expect=None, sha=got)
        return self.check([self.HEAL, w, r] if where == 'after' else [w, self.HEAL, r])

    def test_an_unknown_recovering_write_reading_the_new_value_passes_c1(self):
        v = self.unknown_write(NEW)
        self.assertEqual(v['C1']['verdict'], 'PASS', v['C1'])
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])

    def test_an_unknown_recovering_write_reading_the_old_value_passes_c1(self):
        v = self.unknown_write(OLD)
        self.assertEqual(v['C1']['verdict'], 'PASS', v['C1'])

    def test_red_an_unknown_recovering_write_reading_a_third_value_fails_c1(self):
        v = self.unknown_write(THIRD)
        self.assertEqual(v['C1']['verdict'], 'FAIL', v['C1'])

    # the contrast: a not_ok unknown write during the cut is treated by C1
    # today exactly as the recovering one (neither reads args.expect): old
    # or new, never a third
    def test_c1_treats_a_not_ok_unknown_write_during_the_cut_as_maybe_applied_too(self):
        for got, want in ((NEW, 'PASS'), (OLD, 'PASS'), (THIRD, 'FAIL')):
            v = self.unknown_write(got, expect='not_ok', where='cut')
            self.assertEqual(v['C1']['verdict'], want, (got, v['C1']))
            self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])

    # Review: either declaration excuses a device read or write only. An
    # unknown restart declared recovering (or not_ok) inside its window is
    # judged as undeclared: the declaration is a finding and the restart
    # takes the normal unknown path.
    def restart(self, expect):
        return ('rs', 'Unit.Restart', 'restart', {'host': 'host0', 'expect': expect}, 'unknown', {'detail': 'timeout'}, 'v2', 5)

    def test_red_an_unknown_restart_declared_recovering_takes_the_unknown_path(self):
        v = self.c0([self.HEAL, self.restart('recovering'), self.probe('p2', 'read', 'ok', 5, sha=OLD)])
        self.assertFinding(v, 'expect recovering declared on a step that is not a device read or write: restart v2')
        self.assertFinding(v, 'outcome unknown: restart v2')

    def test_red_an_unknown_restart_declared_not_ok_inside_the_cut_takes_the_unknown_path(self):
        v = self.c0([self.restart('not_ok'), self.HEAL, self.probe('p2', 'read', 'ok', 5, sha=OLD)])
        self.assertFinding(v, 'expect not_ok declared on a step that is not a device read or write: restart v2')
        self.assertFinding(v, 'outcome unknown: restart v2')

    # Review: recovering and not_ok bind to the latest cut naming the
    # volume invoked before the step; an older cut's heal or window never
    # counts.
    CUT_B = ('cutb', 'Env.NetCut', 'fault_apply', {'fault_key': 'net_cut:host0', 'cut_set': 'v2'}, 'ok', {'probe': 'timeout'}, '', 5)
    CUT_B_PENDING = ('cutb', 'Env.NetCut', 'fault_apply', {'fault_key': 'net_cut:host0', 'cut_set': 'v2'}, None, None, '', 5)
    CUT_B_DONE = ('cutbc', None, ('Env.NetCut', 'fault_apply'), None, 'ok', {'probe': 'timeout'}, '', 30)
    HEAL_B = ('healb', 'Env.NetUncut', 'fault_restore', {'fault_key': 'net_cut:host0'}, 'ok', {'probe': 'open'}, '', 20)

    def test_red_1_recovering_after_heal_a_with_cut_b_unhealed_is_a_finding(self):
        v = self.c0([self.HEAL, self.CUT_B, self.probe('p1', 'read', 'refused', 5),
                     self.HEAL_B, self.probe('p2', 'read', 'ok', 5, sha=OLD)])
        self.assertFinding(v, "recovering declared outside a cut volume's recovery: read v2")
        self.assertFinding(v, 'no proven heal of the latest cut naming v2')

    def test_red_2_recovering_after_heal_a_with_cut_b_unproven_is_a_finding(self):
        v = self.c0([self.HEAL, self.CUT_B_PENDING, self.probe('p1', 'read', 'refused', 5), self.CUT_B_DONE,
                     self.HEAL_B, self.probe('p2', 'read', 'ok', 5, sha=OLD)])
        self.assertFinding(v, 'not proven) before it')

    def test_3_recovering_after_heal_b_proven_passes(self):
        v = self.c0([self.HEAL, self.CUT_B, self.HEAL_B, self.probe('p1', 'read', 'refused', 5), self.probe('p2', 'read', 'ok', 5, sha=OLD)])
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_red_not_ok_after_heal_a_with_cut_b_unproven_is_a_finding(self):
        # cut A's window ended at its heal; cut B (pending) has no window yet
        v = self.c0([self.HEAL, self.CUT_B_PENDING, self.probe('p1', 'read', 'unknown', 5, expect='not_ok'), self.CUT_B_DONE,
                     self.HEAL_B, self.probe('p2', 'read', 'ok', 5, expect=None, sha=OLD)])
        self.assertFinding(v, "not_ok declared outside a cut-off host's fence: read v2")

    def test_red_not_ok_after_cut_a_left_open_with_cut_b_unproven_is_a_finding(self):
        # cut A's restore did not complete ok (its window never closed): the
        # step binds to the newer cut B, unproven, so A's window does not
        # cover it
        failed = ('heal', 'Env.NetUncut', 'fault_restore', {'fault_key': 'net_cut:host0'}, 'unknown', {'detail': 'timeout'}, '', 30)
        v = self.c0([failed, self.CUT_B_PENDING, self.probe('p1', 'read', 'unknown', 5, expect='not_ok'), self.CUT_B_DONE,
                     self.HEAL_B, self.probe('p2', 'read', 'ok', 5, expect=None, sha=OLD)])
        self.assertFinding(v, "not_ok declared outside a cut-off host's fence: read v2")

    def test_red_not_ok_on_a_volume_the_cut_does_not_name_is_a_finding(self):
        # the cut names v2 only (one group); a not_ok probe of v1 on the same
        # host is not inside any cut of v1
        a = {'lba': 4095, 'probe': True, 'host': 'host0', 'expect': 'not_ok'}
        v = self.c0([('p1', 'Guest.Read', 'read', a, 'unknown', {'detail': 'x'}, 'v1', 5), self.HEAL])
        self.assertFinding(v, "not_ok declared outside a cut-off host's fence: read v1")

    def test_not_ok_inside_cut_bs_own_window_passes(self):
        v = self.c0([self.HEAL, self.CUT_B, self.probe('p1', 'read', 'unknown', 5, expect='not_ok'),
                     self.HEAL_B, self.probe('p2', 'read', 'ok', 5, expect=None, sha=OLD)])
        self.assertEqual(v['verdict'], 'PASS', v)

    # Review (round 4): not_ok needs an explicit host; a whole-host cut
    # binds recovering only by the step's own host, never by falling back to
    # an older explicit cut's heal.
    def not_ok_inside(self, host):
        return self.c0([self.probe('p1', 'read', 'unknown', 5, expect='not_ok', host=host), self.HEAL,
                        self.probe('p2', 'read', 'ok', 5, expect=None, sha=OLD)])

    def test_red_not_ok_with_the_host_missing_is_a_finding(self):
        self.assertFinding(self.not_ok_inside(self.MISSING), 'expect not_ok declared with no host (args.host None): read v2')

    def test_red_not_ok_with_a_null_host_is_a_finding(self):
        self.assertFinding(self.not_ok_inside(None), 'expect not_ok declared with no host (args.host None): read v2')

    def test_not_ok_with_its_host_passes(self):
        v = self.not_ok_inside('host0')
        self.assertEqual(v['verdict'], 'PASS', v)

    CUT_W = ('cutw', 'Env.NetCut', 'fault_apply', {'fault_key': 'net_cut:host0'}, 'ok', {'probe': 'timeout'}, '', 5)
    HEAL_W = ('healw', 'Env.NetUncut', 'fault_restore', {'fault_key': 'net_cut:host0'}, 'ok', {'probe': 'open'}, '', 20)

    def test_red_recovering_after_an_old_heal_under_a_newer_whole_host_cut_is_a_finding(self):
        v = self.c0([self.HEAL, self.CUT_W, self.probe('p1', 'read', 'refused', 5), self.HEAL_W,
                     self.probe('p2', 'read', 'ok', 5, expect=None, sha=OLD)])
        self.assertFinding(v, 'no proven heal of the latest cut naming v2')

    def test_red_recovering_with_no_host_under_a_whole_host_cut_is_ambiguous(self):
        v = self.c0([self.HEAL, self.CUT_W, self.probe('p1', 'read', 'refused', 5, host=self.MISSING), self.HEAL_W,
                     self.probe('p2', 'read', 'ok', 5, expect=None, sha=OLD)])
        self.assertFinding(v, 'names no volumes (the whole host host0) and the step names no host: its scope is ambiguous')

    def test_recovering_after_the_whole_host_cuts_own_heal_passes(self):
        v = self.c0([self.HEAL, self.CUT_W, self.HEAL_W, self.probe('p1', 'read', 'refused', 5),
                     self.probe('p2', 'read', 'ok', 5, expect=None, sha=OLD)])
        self.assertEqual(v['verdict'], 'PASS', v)

    # An undeclared probe of the cut volume, judged by its whole interval:
    # the cut is invoked at 0 and proven 1 ms later, so the band is
    # [11.3 s, 20.001 s). Each probe's gap counts from the record before it.
    def undeclared(self, steps):
        return self.c0(steps + [('heal', 'Env.NetUncut', 'fault_restore', {'fault_key': 'net_cut:host0'}, 'ok', {'probe': 'open'}, '', 30)])

    def straddle(self, n, gap_invoke, gap_done, outcome='unknown'):
        p = self.probe(n, 'read', None, gap_invoke, expect=None)
        return [p, (n + 'c', None, ('Guest.Read', 'read'), None, outcome, {'detail': 'fenced'}, 'v2', gap_done)]

    def assertInBand(self, v, n):
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('in band, undeclared: %d' % n in str(x) for x in v['findings']), v)

    def test_red_an_undeclared_unknown_probe_completing_before_the_band_is_a_finding(self):
        v = self.undeclared(self.straddle('p', 5, 6))   # [5, 11] s: before 11.3 s
        self.assertFinding(v, 'outcome unknown: read v2')

    def test_an_undeclared_unknown_probe_straddling_the_band_start_is_in_band(self):
        self.assertInBand(self.undeclared(self.straddle('p', 11, 0.5)), 1)   # [11, 11.5] s

    def test_an_undeclared_unknown_probe_invoked_inside_the_band_is_in_band(self):
        self.assertInBand(self.undeclared(self.straddle('p', 12, 0.5)), 1)   # [12, 12.5] s: a stall after its plan

    def test_an_undeclared_probe_with_no_answer_reaching_the_band_is_in_band(self):
        v = self.undeclared([self.probe('p', 'read', None, 11, expect=None)])
        self.assertInBand(v, 1)
        self.assertFalse(any('no completion' in str(x) for x in v['findings']), v)

    def test_red_an_early_fence_refusal_before_the_band_is_still_a_finding(self):
        v = self.undeclared(self.straddle('p', 5, 1, outcome='refused'))
        self.assertFinding(v, 'refusal not expected: read v2')

    def test_red_an_undeclared_unknown_probe_invoked_past_the_band_is_a_finding(self):
        v = self.undeclared(self.straddle('p', 21, 0.5))   # invoked past proof + 20 s: it should have been declared not_ok
        self.assertFinding(v, 'outcome unknown: read v2')

    def test_red_an_undeclared_load_read_in_the_band_is_a_finding(self):
        p = self.straddle('p', 11, 0.5)
        p[0][3].pop('probe')
        self.assertFinding(self.undeclared(p), 'outcome unknown: read v2')

    # Only a device read or write: a probe-tagged step of another verb keeps
    # its finding or its runner-failure classification.
    def test_red_a_probe_tagged_fault_step_in_the_band_stays_a_runner_failure(self):
        step = ('pf', 'Env.NetUncut', 'fault_restore', {'fault_key': 'net_cut:host9', 'probe': True}, None, None, 'v2', 11)
        done = ('pfc', None, ('Env.NetUncut', 'fault_restore'), None, 'unknown', {'detail': 'x'}, 'v2', 0.5)
        self.assertFinding(self.undeclared([step, done]), 'RUNNER failure, not a product result: fault_restore net_cut:host9')

    def test_red_a_probe_tagged_restart_in_the_band_keeps_its_finding(self):
        step = ('pr', 'HolderInterface.Restart', 'restart', {'probe': True}, None, None, 'v2', 11)
        done = ('prc', None, ('HolderInterface.Restart', 'restart'), None, 'refused', {'detail': 'x'}, 'v2', 0.5)
        self.assertFinding(self.undeclared([step, done]), 'refusal not expected: restart v2')

    # The cut binding is recovering_cut's: an explicit-volume cut needs no
    # host; a newer whole-host cut with no host on the probe binds nothing.
    def test_an_explicit_volume_cut_binds_a_probe_with_no_host(self):
        p = self.straddle('p', 11, 0.5)
        p[0][3].pop('host')
        self.assertInBand(self.undeclared(p), 1)

    def two_cuts(self, host):
        cut_w = ('cutw', 'Env.NetCut', 'fault_apply', {'fault_key': 'net_cut:host1'}, 'ok', {'probe': 'timeout'}, '', 5)
        p = self.straddle('p', 6, 0.5)   # [11, 11.5] s: inside the older cut's band, after the newer whole-host cut
        if host is self.MISSING:
            p[0][3].pop('host')
        heal_w = ('healw', 'Env.NetUncut', 'fault_restore', {'fault_key': 'net_cut:host1'}, 'ok', {'probe': 'open'}, '', 1)
        return self.undeclared([cut_w] + p + [heal_w])

    def test_red_a_newer_whole_host_cut_with_no_host_on_the_probe_borrows_no_older_band(self):
        self.assertFinding(self.two_cuts(self.MISSING), 'outcome unknown: read v2')

    def test_a_newer_whole_host_cut_of_another_host_leaves_the_older_cut_bound(self):
        self.assertInBand(self.two_cuts('host0'), 1)

    # the not_ok window runs to the heal's ok completion
    def heal_split(self, gap_after_completion):
        heal = ('heal', 'Env.NetUncut', 'fault_restore', {'fault_key': 'net_cut:host0'}, None, None, '', 30)
        done = ('healc', None, ('Env.NetUncut', 'fault_restore'), None, 'ok', {'probe': 'open'}, '', 2)
        p = self.probe('p', 'read', 'unknown', 1, expect='not_ok')
        tail = [self.probe('r', 'read', 'ok', 5, expect=None, sha=OLD)]
        return [heal, p, done] + tail if gap_after_completion is None else [heal, done, p] + tail

    def test_not_ok_invoked_after_the_heals_invocation_before_its_completion_passes(self):
        v = self.c0(self.heal_split(None))
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_red_not_ok_invoked_after_the_heals_completion_is_a_finding(self):
        v = self.c0(self.heal_split(1))
        self.assertFinding(v, "not_ok declared outside a cut-off host's fence: read v2")



class Reader(unittest.TestCase):
    def assert_unknown_everywhere(self, lines):
        for name, v in hc.check(lines).items():
            self.assertEqual(v['verdict'], 'UNKNOWN', name)

    def test_a_gap_a_torn_line_and_a_clock_going_back_are_unknown(self):
        recs = load()
        gap = dump(recs[:10] + recs[11:])
        torn = dump(recs)[:-1] + [dump(recs)[-1][:20]]
        back = copy.deepcopy(recs)
        back[5]['mono_ns'] = back[4]['mono_ns'] - 1
        for lines in (gap, torn, dump(back)):
            self.assert_unknown_everywhere(lines)

    def test_a_double_or_orphan_completion_is_unknown(self):
        recs = load()
        inv, comp = ops(recs, 'write')[0]
        double = copy.deepcopy(recs) + [dict(comp, seq=len(recs) + 1, mono_ns=recs[-1]['mono_ns'])]
        self.assert_unknown_everywhere(dump(double))
        orphan = copy.deepcopy(recs)
        orphan.append({'seq': len(orphan) + 1, 'kind': 'complete', 'of': 9999, 'op': 'X.Y', 'verb': 'write', 'mono_ns': orphan[-1]['mono_ns'], 'outcome': 'ok'})
        self.assert_unknown_everywhere(dump(orphan))


def with_fault(recs, apply_outcome='ok', restore_outcome='ok', restore=True, at=None):
    """The real run with a power fault spliced in before index `at` (default:
    before the end record): apply invoke/complete, then restore invoke/complete."""
    recs = copy.deepcopy(recs)
    at = len(recs) - 1 if at is None else at
    mono = recs[at - 1]['mono_ns']
    args = {'fault_key': 'vm_power/n2', 'resource': '/subscriptions/x/vm/n2', 'vm_id': 'vmid-1', 'node': 'n2'}
    new = [{'kind': 'invoke', 'seq': 0, 'op': 'Runner.VmPowerOff', 'verb': 'fault_apply', 'args': args, 'mono_ns': mono},
           {'kind': 'complete', 'seq': 0, 'of': 'A', 'op': 'Runner.VmPowerOff', 'verb': 'fault_apply', 'outcome': apply_outcome, 'mono_ns': mono}]
    if restore:
        new += [{'kind': 'invoke', 'seq': 0, 'op': 'Runner.VmPowerOn', 'verb': 'fault_restore', 'args': args, 'mono_ns': mono},
                {'kind': 'complete', 'seq': 0, 'of': 'R', 'op': 'Runner.VmPowerOn', 'verb': 'fault_restore', 'outcome': restore_outcome, 'mono_ns': mono}]
    recs[at:at] = new
    out = recs
    # number everything; link the spliced completes to their invokes
    seq_of = {}
    for i, r in enumerate(out, 1):
        old = r['seq']
        r['seq'] = i
        if r in new:
            if r['kind'] == 'invoke':
                seq_of['A' if r['verb'] == 'fault_apply' else 'R'] = i
        else:
            seq_of[old] = i
    for r in out:
        if r['kind'] == 'complete':
            r['of'] = seq_of[r['of']]
    return out


class Faults(unittest.TestCase):
    def test_an_applied_and_restored_fault_passes(self):
        v = verdicts(with_fault(load()))
        for name in ('C0', 'C1', 'C2', 'C3', 'C7'):
            self.assertEqual(v[name], 'PASS', name)
        w = hc.fault_windows(hc.read_history(dump(with_fault(load()))))
        self.assertEqual(len(w), 1)
        self.assertIsNotNone(w[0][3])

    def test_a_history_that_ends_after_the_apply_is_fault_left_applied(self):
        v = hc.check(dump(with_fault(load(), restore=False)))
        self.assertEqual(v['C0']['verdict'], 'FAIL')
        self.assertTrue(any(x.startswith('fault left applied: vm_power/n2') for x in v['C0']['findings']), v['C0'])

    def test_a_restore_not_proven_is_fault_left_applied_and_a_runner_failure(self):
        v = hc.check(dump(with_fault(load(), restore_outcome='unknown')))
        self.assertEqual(v['C0']['verdict'], 'FAIL')
        joined = ' | '.join(v['C0']['findings'])
        self.assertIn('fault left applied', joined)
        self.assertIn('RUNNER failure, not a product result: fault_restore', joined)

    def test_an_unknown_fault_outcome_leaves_the_data_checkers_unknown(self):
        v = hc.check(dump(with_fault(load(), apply_outcome='unknown')))
        for name in ('C1', 'C2', 'C3'):
            self.assertEqual(v[name]['verdict'], 'UNKNOWN', name)
            self.assertIn('environment is not known', v[name]['findings'][0])
        self.assertTrue(any('RUNNER failure, not a product result: fault_apply' in x for x in v['C0']['findings']))

    def test_the_active_window_runs_from_the_apply_invoke_to_the_restore_complete(self):
        recs = hc.read_history(dump(with_fault(load())))
        (key, _, start, end), = hc.fault_windows(recs)
        inv = [r for r in recs if r['kind'] == 'invoke' and r['verb'] == 'fault_apply'][0]
        comp = [r for r in recs if r['kind'] == 'complete' and r['verb'] == 'fault_restore'][0]
        self.assertEqual((start, end), (inv['seq'], comp['seq']))


class C0(unittest.TestCase):
    def test_an_invocation_without_its_completion(self):
        recs = load()
        _, comp = ops(recs, 'snapshot')[0]
        recs = renumber([r for r in recs if r is not comp])
        v = hc.check(dump(recs))
        self.assertEqual(v['C0']['verdict'], 'FAIL')
        self.assertIn('no completion: snapshot', v['C0']['findings'][0])

    def test_an_unknown_outcome(self):
        recs = load()
        ops(recs, 'restore')[0][1]['outcome'] = 'unknown'
        self.assertEqual(verdicts(recs)['C0'], 'FAIL')

    def test_a_refusal_fails_unless_its_own_step_declared_it(self):
        recs = load()
        inv, comp = ops(recs, 'release')[0]
        comp['outcome'] = 'refused'
        self.assertEqual(verdicts(recs)['C0'], 'FAIL')
        inv.setdefault('args', {})['expect'] = 'refused'
        self.assertEqual(verdicts(recs)['C0'], 'PASS')

    def test_a_declaration_covers_its_step_not_its_verb(self):
        recs = load()
        # The run declares one create refusal (the re-create after delete);
        # the first create refused as well is not covered by it.
        first = ops(recs, 'create', 'v1')[0]
        first[1]['outcome'] = 'refused'
        self.assertEqual(verdicts(recs)['C0'], 'FAIL')

    def test_a_declared_refusal_answered_ok(self):
        recs = load()
        recreate = ops(recs, 'create', 'v1')[-1]
        self.assertEqual(recreate[0]['args'].get('expect'), 'refused')
        recreate[1]['outcome'] = 'ok'
        self.assertEqual(verdicts(recs)['C0'], 'FAIL')


class C1(unittest.TestCase):
    def test_a_lost_acknowledged_write(self):
        recs = load()
        # The last read of v1's lba 0 returns the r1 content after r2 and r3
        # were acknowledged: the store lost acknowledged writes.
        first_w = ops(recs, 'write', 'v1')[0][0]
        last_r = ops(recs, 'read', 'v1')[-1]
        lba0 = [p for p in ops(recs, 'read', 'v1') if p[0]['args']['lba'] == first_w['args']['lba']][-1]
        lba0[1]['result']['sha256'] = first_w['args']['sha256']
        v = hc.check(dump(recs))
        self.assertEqual(v['C1']['verdict'], 'FAIL')
        self.assertTrue(last_r)

    def test_a_written_block_never_read_afterwards(self):
        recs = load()
        # Drop the final reads of v2: its t1 writes are read only there, so
        # they are never read back (and v2 is deleted afterwards, which
        # excuses nothing).
        finals = {id(x) for p in ops(recs, 'read', 'v2')[-3:] for x in p}
        recs = renumber([r for r in recs if id(r) not in finals])
        v = hc.check(dump(recs))
        self.assertEqual(v['C1']['verdict'], 'FAIL')
        self.assertTrue(any('never read afterwards' in f for f in v['C1']['findings']))

    def test_an_unknown_write_keeps_both_values_and_nothing_else(self):
        recs = load()
        w_inv, w_comp = ops(recs, 'write', 'v1')[-1]   # the r3 write of some lba
        w_comp['outcome'] = 'unknown'
        lba = w_inv['args']['lba']
        later = [p for p in ops(recs, 'read', 'v1') if p[0]['args']['lba'] == lba and p[0]['seq'] > w_comp['seq']]
        r_comp = later[-1][1]
        prev = [p[0] for p in ops(recs, 'write', 'v1') if p[0]['args']['lba'] == lba][-2]
        r_comp['result']['sha256'] = prev['args']['sha256']    # the earlier value: allowed
        self.assertEqual(verdicts(recs)['C1'], 'PASS')
        r_comp['result']['sha256'] = 'f' * 64                  # anything else: not allowed
        self.assertEqual(verdicts(recs)['C1'], 'FAIL')


class C2(unittest.TestCase):
    def test_a_target_holding_a_write_made_after_the_snapshot(self):
        recs = load()
        # The target's first read of an lba returns the source's r2 content,
        # written after s1 completed.
        r2 = [p[0] for p in ops(recs, 'write', 'v1') if p[0]['args']['round'] == 'r2'][0]
        first = [p for p in ops(recs, 'read', 'v2') if p[0]['args']['lba'] == r2['args']['lba']][0]
        first[1]['result']['sha256'] = r2['args']['sha256']
        v = hc.check(dump(recs))
        self.assertEqual(v['C2']['verdict'], 'FAIL')
        self.assertIn('first read', v['C2']['findings'][0])

    def test_a_write_during_the_snapshot_may_be_in_it(self):
        recs = load()
        # Move one r2 write so it is invoked and completed while s1 is being
        # taken: the snapshot may or may not hold it, so the target's first
        # read may return it (the window rule), but no later write.
        s_inv, s_comp = ops(recs, 'snapshot', 'v1')[0]
        w_inv, w_comp = [p for p in ops(recs, 'write', 'v1') if p[0]['args']['round'] == 'r2'][0]
        rest = [r for r in recs if r is not w_inv and r is not w_comp]
        at = rest.index(s_comp)
        moved = [dict(w_inv, mono_ns=s_inv['mono_ns']), dict(w_comp, mono_ns=s_inv['mono_ns'])]
        recs = renumber(rest[:at] + moved + rest[at:])
        lba = w_inv['args']['lba']
        # The checkers judge only one-at-a-time histories: this overlap is
        # UNKNOWN for C1, C2 and C3, never a verdict.
        v = verdicts(recs)
        self.assertEqual((v['C1'], v['C2'], v['C3']), ('UNKNOWN', 'UNKNOWN', 'UNKNOWN'))
        # The window rule itself, for when overlaps are judged: the frozen
        # snapshot may hold the write that completed during it.
        sh, _, _ = hc.replay(recs)
        self.assertIn(w_inv['args']['sha256'], sh.frozen[('v1', 's1')][lba])

    def test_a_write_to_another_volume_or_refused_is_not_in_the_snapshot(self):
        def rec(seq, kind, verb, vol, **kw):
            r = {'seq': seq, 'kind': kind, 'op': 'X.Y', 'verb': verb, 'volume': vol, 'mono_ns': seq}
            r.update(kw)
            return r
        recs = [
            rec(1, 'invoke', 'snapshot', 'v1', args={'name': 's1'}),
            rec(2, 'invoke', 'write', 'vX', args={'lba': 0, 'sha256': 'c' * 64}),
            rec(3, 'complete', 'write', 'vX', of=2, outcome='ok'),
            rec(4, 'invoke', 'write', 'v1', args={'lba': 0, 'sha256': 'd' * 64}),
            rec(5, 'complete', 'write', 'v1', of=4, outcome='refused'),
            rec(6, 'complete', 'snapshot', 'v1', of=1, outcome='ok'),
        ]
        sh, _, _ = hc.replay(hc.read_history(dump(recs)))
        held = sh.frozen[('v1', 's1')].get(0, {hc.ZERO})
        self.assertNotIn('c' * 64, held, 'a write to another volume')
        self.assertNotIn('d' * 64, held, 'a refused write')
    def test_no_read_of_the_target_fails(self):
        recs = load()
        drop = {id(x) for p in ops(recs, 'read', 'v2') for x in p}
        recs = renumber([r for r in recs if id(r) not in drop])
        self.assertEqual(verdicts(recs)['C2'], 'FAIL')


def synth(*steps):
    """A one-at-a-time history from (verb, volume, args, outcome, result) steps,
    closed by the writer's end record."""
    recs = []
    for verb, vol, args, outcome, result in steps:
        n = len(recs)
        recs.append({'seq': n + 1, 'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args, 'mono_ns': n + 1})
        recs.append({'seq': n + 2, 'kind': 'complete', 'of': n + 1, 'op': 'X.Y', 'verb': verb, 'volume': vol, 'mono_ns': n + 2, 'outcome': outcome, 'result': result})
    recs.append({'seq': len(recs) + 1, 'kind': 'end', 'mono_ns': len(recs) + 1})
    return recs


A, T, S = 'a' * 64, 't' * 64, 's' * 64
RESTORED = [('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}),
            ('snapshot', 'v1', {'name': 's1'}, 'ok', {}),
            ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'ok', {})]


class Synthetic(unittest.TestCase):
    def test_c2_does_not_judge_a_block_the_target_wrote_first(self):
        recs = synth(*RESTORED,
                     ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                     ('read', 'v2', {'lba': 0}, 'ok', {'sha256': T}))
        self.assertEqual(verdicts(recs)['C2'], 'FAIL', 'only a written block was read: nothing restored was seen')
        recs = synth(*RESTORED,
                     ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                     ('read', 'v2', {'lba': 0}, 'ok', {'sha256': T}),
                     ('read', 'v2', {'lba': 1}, 'ok', {'sha256': hc.ZERO}))
        self.assertEqual(verdicts(recs)['C2'], 'PASS', 'the unwritten block is checked')

    def test_c3_cannot_tell_directions_apart_on_a_shared_hash(self):
        recs = synth(*RESTORED,
                     ('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}),
                     ('write', 'v2', {'lba': 0, 'sha256': S}, 'ok', {}),
                     ('read', 'v2', {'lba': 0}, 'ok', {'sha256': S}),
                     ('read', 'v1', {'lba': 0}, 'ok', {'sha256': S}))
        self.assertEqual(verdicts(recs)['C3'], 'UNKNOWN')

    def test_an_overlap_is_unknown_for_the_data_checkers(self):
        recs = synth(*RESTORED, ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}))
        # Two operations on v1 open at once: the write invoked, a read
        # invoked before the write completes.
        w_inv, w_comp = recs[0], recs[1]
        r_inv = {'seq': 0, 'kind': 'invoke', 'op': 'Guest.Read', 'verb': 'read', 'volume': 'v1', 'args': {'lba': 0}, 'mono_ns': 0}
        r_comp = {'seq': 0, 'kind': 'complete', 'op': 'Guest.Read', 'verb': 'read', 'volume': 'v1', 'mono_ns': 0, 'outcome': 'ok', 'result': {'sha256': A}}
        recs = [w_inv, r_inv, w_comp, r_comp] + recs[2:]
        for i, r in enumerate(recs, 1):
            r['seq'], r['mono_ns'] = i, i
        w_comp['of'], r_comp['of'] = w_inv['seq'], r_inv['seq']
        for r in recs[4:]:
            if r['kind'] == 'complete':
                r['of'] = r['seq'] - 1
        self.assertEqual(hc.overlaps(hc.read_history(dump(recs))), {'v1'})
        v = verdicts(recs)
        self.assertEqual((v['C1'], v['C2'], v['C3']), ('UNKNOWN', 'UNKNOWN', 'UNKNOWN'), hc.check(dump(recs)))
        self.assertEqual(hc.overlaps(hc.read_history(dump(load()))), set(), 'the real run is one-at-a-time')

class Evidence(unittest.TestCase):
    """No checker passes on what it never saw (the lead's rule): an empty or
    truncated history, or one lacking the operations a checker judges."""

    def all_fail(self, lines, why):
        for name, v in hc.check(lines).items():
            self.assertEqual(v['verdict'], 'FAIL', (name, why, v))

    def test_empty_and_whitespace_histories_fail_every_checker(self):
        self.all_fail([], 'empty')
        self.all_fail(['', '   ', '\t'], 'whitespace only')

    def test_a_valid_prefix_without_the_end_record_fails_every_checker(self):
        recs = load()
        # Cut after the last read of the run: every operation so far is
        # complete, the stops, deletes and re-create are missing.
        last_read = max(c['seq'] for i, c in ops(recs, 'read'))
        self.all_fail(dump([r for r in recs if r['seq'] <= last_read]), 'prefix')

    def test_a_record_after_the_end_record_is_unreadable(self):
        recs = load()
        recs.append({'seq': len(recs) + 1, 'kind': 'observe', 'volume': 'v1', 'mono_ns': recs[-1]['mono_ns'], 'result': {}})
        for name, v in hc.check(dump(recs)).items():
            self.assertEqual(v['verdict'], 'UNKNOWN', name)

    def test_each_checker_fails_without_its_operations(self):
        only_end = synth()
        v = verdicts(only_end)
        # C5 too: a run without a refusal did not exercise it. WP and GT are UNKNOWN,
        # never PASS, on a history with no cut (the budget is judged on measured cuts only) and no go_test record;
        # UP is UNKNOWN, never PASS, on a history with no observation of HEAD's version; RG with no resource sample.
        self.assertEqual(v, {'AW': 'FAIL', 'BL': 'FAIL', 'C0': 'FAIL', 'C0S': 'FAIL', 'C1': 'FAIL', 'C2': 'FAIL', 'C3': 'FAIL', 'C5': 'FAIL', 'C6': 'FAIL', 'C7': 'FAIL', 'DUR': 'FAIL', 'FM': 'FAIL', 'GT': 'UNKNOWN', 'MO': 'FAIL', 'NB': 'FAIL', 'NH': 'FAIL', 'TM': 'FAIL', 'UP': 'UNKNOWN', 'VF': 'FAIL', 'WP': 'UNKNOWN', 'RG': 'UNKNOWN'})
        # DUR: flushed writes read back, no kill: not exercised.
        flushed_only = synth(('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}),
                             ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A}))
        self.assertEqual(verdicts(flushed_only)['DUR'], 'FAIL')
        self.assertIn('not exercised', hc.check(dump(flushed_only))['DUR']['findings'][0])
        writes_only = synth(('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}))
        self.assertEqual(verdicts(writes_only)['C1'], 'FAIL', 'no read')
        reads_only = synth(('read', 'v1', {'lba': 0}, 'ok', {'sha256': hc.ZERO}))
        self.assertEqual(verdicts(reads_only)['C1'], 'FAIL', 'no write')


class Binding(unittest.TestCase):
    def test_c2_refuses_a_snapshot_from_the_future(self):
        # The restore completes before any snapshot of that name exists; a
        # later snapshot of the name must not be taken for its image.
        recs = synth(('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}),
                     ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'ok', {}),
                     ('snapshot', 'v1', {'name': 's1'}, 'ok', {}),
                     ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}))
        v = hc.check(dump(recs))
        self.assertEqual(v['C2']['verdict'], 'FAIL')
        self.assertIn('before the restore', v['C2']['findings'][0])

    def test_c2_binds_the_image_as_it_stood_at_the_restore(self):
        # s1 is taken again, holding B, after the restore: the target restored
        # the first s1 (A), so reading A is right and reading B is not.
        steps = [('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}),
                 ('snapshot', 'v1', {'name': 's1'}, 'ok', {}),
                 ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'ok', {}),
                 ('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}),
                 ('snapshot', 'v1', {'name': 's1'}, 'ok', {})]
        self.assertEqual(verdicts(synth(*steps, ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A})))['C2'], 'PASS')
        self.assertEqual(verdicts(synth(*steps, ('read', 'v2', {'lba': 0}, 'ok', {'sha256': S})))['C2'], 'FAIL')


class Exercise(unittest.TestCase):
    """C3 must establish each direction: a write on one side, then a read of
    the same block on the other."""

    def c3(self, *steps):
        return verdicts(synth(*RESTORED, *steps))['C3']

    def test_both_directions_read_after_their_writes_pass(self):
        self.assertEqual(self.c3(('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}),
                                 ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}),
                                 ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                                 ('read', 'v1', {'lba': 0}, 'ok', {'sha256': S})), 'PASS')

    def test_reads_before_the_writes_exercise_nothing(self):
        self.assertEqual(self.c3(('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}),
                                 ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A}),
                                 ('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}),
                                 ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {})), 'FAIL')

    def test_reads_of_another_block_exercise_nothing(self):
        self.assertEqual(self.c3(('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}),
                                 ('read', 'v2', {'lba': 7}, 'ok', {'sha256': hc.ZERO}),
                                 ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                                 ('read', 'v1', {'lba': 7}, 'ok', {'sha256': hc.ZERO})), 'FAIL')

    def test_a_write_the_other_side_may_already_hold_exercises_nothing(self):
        # All ok, but the source writes A, the snapshot's own content: a
        # target reading A cannot tell isolation from propagation.
        self.assertEqual(self.c3(('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}),
                                 ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}),
                                 ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                                 ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A})), 'FAIL')

    def test_an_overwritten_distinguishing_value_exercises_nothing(self):
        # The reviewer's sequence: the source writes S, then A (the snapshot's
        # own content); the target reads A. S was overwritten, so that read
        # could not tell isolation from propagation.
        self.assertEqual(self.c3(('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}),
                                 ('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}),
                                 ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}),
                                 ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                                 ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A})), 'FAIL')

    def test_the_full_six_action_trace_leaves_source_to_target_unexercised(self):
        # The reviewer's complete trace: the target's final read of T comes after
        # its own write T, which masks anything the source's A could have carried.
        v = self.c3(('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}),
                    ('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}),
                    ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}),
                    ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                    ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A}),
                    ('read', 'v2', {'lba': 0}, 'ok', {'sha256': T}))
        self.assertEqual(v, 'FAIL')

    def test_an_unmasked_witness_after_the_readers_write_still_exercises(self):
        # At each block the reader wrote first and the other side's distinct
        # write came after it: both directions are exercised, one block each.
        self.assertEqual(self.c3(('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                                 ('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}),
                                 ('read', 'v2', {'lba': 0}, 'ok', {'sha256': T}),
                                 ('write', 'v1', {'lba': 1, 'sha256': S}, 'ok', {}),
                                 ('write', 'v2', {'lba': 1, 'sha256': T}, 'ok', {}),
                                 ('read', 'v1', {'lba': 1}, 'ok', {'sha256': S})), 'PASS')
    def test_an_unknown_latest_write_exercises_nothing(self):
        self.assertEqual(self.c3(('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}),
                                 ('write', 'v1', {'lba': 0, 'sha256': 'f' * 64}, 'unknown', {}),
                                 ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}),
                                 ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                                 ('read', 'v1', {'lba': 0}, 'ok', {'sha256': S})), 'FAIL')

    def test_an_unknown_write_exercises_nothing(self):
        self.assertEqual(self.c3(('write', 'v1', {'lba': 0, 'sha256': S}, 'unknown', {}),
                                 ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}),
                                 ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                                 ('read', 'v1', {'lba': 0}, 'ok', {'sha256': S})), 'FAIL')

    def test_a_refused_write_exercises_nothing(self):
        self.assertEqual(self.c3(('write', 'v1', {'lba': 0, 'sha256': S}, 'refused', {}),
                                 ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}),
                                 ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                                 ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A})), 'FAIL')


class C7(unittest.TestCase):
    def after_delete(self, recs, vol):
        at = ops(recs, 'delete', vol)[0][1]['seq']
        return [r for r in recs if r['kind'] == 'observe' and r.get('volume') == vol and r['seq'] > at][0]

    def test_the_real_run_passes(self):
        self.assertEqual(verdicts(load())['C7'], 'PASS', hc.check(dump(load()))['C7'])

    def test_a_generator_record_naming_the_volume_is_not_its_observation(self):
        # Host run 5: a gen_step for the next tail step named the deleted
        # volume before its observation; C7 must judge the observation.
        recs = load()
        at = ops(recs, 'delete', 'v1')[0][1]['seq']
        i = next(i for i, r in enumerate(recs) if r['seq'] > at)
        recs.insert(i, {'seq': 0, 'kind': 'observe', 'client': 'gen', 'verb': 'gen_step', 'volume': 'v1',
                        'mono_ns': recs[i - 1]['mono_ns'], 'result': {'action': 'v3_op_observe', 'params': {'volume': 'v1'}}})
        self.assertEqual(verdicts(renumber(recs))['C7'], 'PASS', hc.check(dump(renumber(recs)))['C7'])

    def test_a_pool_object_left_behind(self):
        recs = load()
        self.after_delete(recs, 'v1')['result']['files'].append('pool/0/0-' + 'a' * 64)
        v = hc.check(dump(recs))
        self.assertEqual(v['C7']['verdict'], 'FAIL')
        self.assertIn('objects left', v['C7']['findings'][0])

    def test_the_tombstone_missing(self):
        recs = load()
        obs = self.after_delete(recs, 'v2')
        obs['result']['files'].remove('HEAD')
        self.assertEqual(verdicts(recs)['C7'], 'FAIL')
        obs['result']['files'].append('HEAD')
        obs['result'].pop('head')
        obs['result']['show_error'] = {'exit': 1, 'code': 'volume_not_found'}
        self.assertEqual(verdicts(recs)['C7'], 'FAIL', 'absent instead of the tombstone')

    def test_a_create_of_the_deleted_name_that_is_let_through(self):
        recs = load()
        inv, comp = ops(recs, 'create', 'v1')[-1]
        self.assertGreater(inv['seq'], ops(recs, 'delete', 'v1')[0][1]['seq'])
        comp['outcome'], comp['result'] = 'ok', {'layout_id': 'b' * 32}
        v = hc.check(dump(recs))
        self.assertEqual(v['C7']['verdict'], 'FAIL')
        self.assertIn('not refused', v['C7']['findings'][0])

    def test_a_create_of_the_deleted_name_refused_for_another_reason(self):
        recs = load()
        comp = ops(recs, 'create', 'v1')[-1][1]
        comp['result']['detail'] = 'rpc error: code = Unavailable desc = master down'
        self.assertEqual(verdicts(recs)['C7'], 'FAIL')
    def test_a_re_create_refused_for_another_precondition(self):
        recs = load()
        comp = ops(recs, 'create', 'v1')[-1][1]
        comp['result']['detail'] = 'rpc error: code = FailedPrecondition desc = create volume: size below the minimum'
        v = hc.check(dump(recs))
        self.assertEqual(v['C7']['verdict'], 'FAIL')
        self.assertIn('reservation', v['C7']['findings'][0])

    def test_no_re_create_attempted(self):
        recs = load()
        inv, comp = ops(recs, 'create', 'v1')[-1]
        recs = renumber([r for r in recs if r is not inv and r is not comp])
        v = hc.check(dump(recs))
        self.assertEqual(v['C7']['verdict'], 'FAIL')
        self.assertTrue(any('not exercised' in x for x in v['C7']['findings']))

    def test_no_delete_at_all(self):
        recs = load()
        drop = {id(x) for p in ops(recs, 'delete') for x in p}
        recs = renumber([r for r in recs if id(r) not in drop])
        self.assertEqual(verdicts(recs)['C7'], 'FAIL')

    def test_a_delete_never_observed(self):
        recs = load()
        at = ops(recs, 'delete', 'v1')[0][1]['seq']
        recs = renumber([r for r in recs if not (r['kind'] == 'observe' and r.get('volume') == 'v1' and r['seq'] > at)])
        self.assertEqual(verdicts(recs)['C7'], 'FAIL')


class C3(unittest.TestCase):
    def test_a_source_write_showing_in_the_target(self):
        recs = load()
        r3 = [p[0] for p in ops(recs, 'write', 'v1') if p[0]['args']['round'] == 'r3'][0]
        after = [p for p in ops(recs, 'read', 'v2') if p[0]['args']['lba'] == r3['args']['lba'] and p[0]['seq'] > r3['seq']]
        after[0][1]['result']['sha256'] = r3['args']['sha256']
        v = hc.check(dump(recs))
        self.assertEqual(v['C3']['verdict'], 'FAIL')

    def test_a_target_write_showing_in_the_source(self):
        recs = load()
        t1 = [p[0] for p in ops(recs, 'write', 'v2') if p[0]['args']['round'] == 't1'][0]
        after = [p for p in ops(recs, 'read', 'v1') if p[0]['args']['lba'] == t1['args']['lba'] and p[0]['seq'] > t1['seq']]
        after[0][1]['result']['sha256'] = t1['args']['sha256']
        v = hc.check(dump(recs))
        self.assertEqual(v['C3']['verdict'], 'FAIL')
        self.assertIn('write to the target', v['C3']['findings'][0])

    def test_a_direction_not_exercised_fails(self):
        recs = load()
        drop = {id(x) for p in ops(recs, 'write', 'v2') for x in p}
        recs = renumber([r for r in recs if id(r) not in drop])
        v = hc.check(dump(recs))
        self.assertEqual(v['C3']['verdict'], 'FAIL')
        self.assertTrue(any('not exercised' in x for x in v['C3']['findings']))


def ws_text(volume='v1', state='granted', epoch=1, replica='r1', ack='none', validity=14849887534, lease=True):
    """The lines `ops workspace show` prints (exit 0). The lease expiry and the
    validity at query change on their own; the checker ignores them."""
    lines = ['volume: %s (query snapshot, not authority to serve)' % volume]
    if lease:
        lines += ['replica: %s' % replica, 'epoch: %d' % epoch, 'lease state: %s' % state,
                  'holder: %s@%d (logical replica)' % (replica, epoch),
                  'lease expiry_ns: 1795738167151366324; host validity_ns at query: %d' % validity]
    else:
        lines += ['replica: none', 'epoch: none', 'lease state: none', 'holder: none']
    return lines + ['recorded ACK: %s' % ack,
                    'host: unknown (not recorded by the master); issued moves and bindings below are separate facts']


def history(*steps):
    """A one-at-a-time history: ('obs', volume, gen, files) is an observation
    (gen or files None: not recorded), any other step is (verb, volume, args,
    outcome) as an invoke and its complete. Closed by the end record."""
    recs = []
    for st in steps:
        n = len(recs)
        if st[0] == 'obs':
            _, vol, gen, files = st[:4]
            # Without an extra dict, the control plane's answer C5 requires.
            res = dict(st[4]) if len(st) > 4 else {'workspace': {'exit': 0, 'text': ws_text(validity=10**10 - n)}}
            res['head'] = {'gen': gen, 'epoch': 1, 'holder': 'a/r1', 'state': ''} if gen is not None else 'unreadable'
            if files is not None:
                res['files'] = list(files)
            else:
                res['listing_error'] = 'filer down'
            if isinstance(res.get('holder'), dict) and 'holder_pre' not in res:
                # The runner reads the holder's counters before HEAD too
                # (holder_pre): with nothing between, the same read.
                res['holder_pre'] = copy.deepcopy(res['holder'])
            # The reading began at the clock n (from_mono_ns) and was stamped at n + 1.
            recs.append({'seq': n + 1, 'kind': 'observe', 'verb': 'observe', 'volume': vol, 'from_mono_ns': n, 'mono_ns': n + 1, 'result': res})
            continue
        verb, vol, args, outcome = st
        recs.append({'seq': n + 1, 'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args, 'mono_ns': n + 1})
        recs.append({'seq': n + 2, 'kind': 'complete', 'of': n + 1, 'op': 'X.Y', 'verb': verb, 'volume': vol, 'mono_ns': n + 2, 'outcome': outcome, 'result': {}})
    recs.append({'seq': len(recs) + 1, 'kind': 'end', 'mono_ns': len(recs) + 1})
    return recs


FILES = ['HEAD', 'VOLUME', 'seg/0-x']
NEG = {'expect': 'refused'}
ZERO_COUNTERS = {'process_id': 'p1', 'head_writes': {}, 'unknown_outcome': {}, 'last_pass': None, 'passes_ok': 0}


def counted(recs, holder=ZERO_COUNTERS):
    """The same history with the holder's HEAD-write counters present (by
    default the same process, nothing counted) in every observation: rule
    (b) then lays a generation change no counter accounts for to another
    writer, a violation."""
    for r in recs:
        if r['kind'] == 'observe' and r.get('verb') == 'observe':
            r['result']['holder'] = dict(holder)
            r['result']['holder_pre'] = dict(holder)   # read before HEAD too, the same
    return recs


BASE = (('obs', 'v0', 1, FILES), ('obs', 'v0', 1, FILES))   # a baseline pair on another volume
WS = {'workspace': {'exit': 0, 'text': ws_text()}, 'dirs': ['v1-0123abcd'], 'snapshots': []}


RACED = Path(__file__).resolve().parent / 'testdata' / 'c5-raced-before-observation.jsonl'


def renumbered(recs):
    """recs renumbered from 1 (completions follow), with an end record."""
    recs = copy.deepcopy(recs)
    new = {r['seq']: i + 1 for i, r in enumerate(recs)}
    for r in recs:
        r['seq'] = new[r['seq']]
        if r['kind'] == 'complete':
            r['of'] = new[r['of']]
    recs.append({'seq': len(recs) + 1, 'kind': 'end', 'mono_ns': recs[-1]['mono_ns'] + 1})
    return recs


class C5RacedObservation(unittest.TestCase):
    """C5's rule (b) when the observation BEFORE raced its own HEAD read: a
    background HEAD write between its HEAD read and its counters' read is
    counted there but not seen in its HEAD, so the pair counts fewer writes
    than the generation moved. The red is the real pair (G9, faults-a-run-2,
    observations seq 1807, 1808 and 1811 of v13 around a refused delete, the
    records as recorded): 1808 read HEAD at generation 22, then its counters
    with a pass that had already written generation 23 (lastPass.headGen 23,
    ended inside its reading); 1811 read 24 with the same counters."""

    def real(self):
        return [json.loads(l) for l in RACED.read_text(encoding='utf-8').splitlines() if l.strip()]

    def test_red_the_real_pair_is_unknown_not_a_violation(self):
        v = hc.check(dump(renumbered(self.real())))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('HEAD generation +2 NOT explained', v['findings'][0])
        self.assertIn('raced its own HEAD read', v['findings'][0])
        # The seeded defect (no race check) gives the false VIOLATION G9 saw.
        p = hc.PRODUCT
        orig = p.before_raced
        try:
            p.before_raced = lambda before: None
            seeded = hc.check(dump(renumbered(self.real())))['C5']
        finally:
            p.before_raced = orig
        self.assertEqual(seeded['verdict'], 'FAIL', seeded)
        self.assertIn('a VIOLATION', seeded['findings'][0])

    def pair(self, pre_before, post_before, post_after, gen_before=4, gen_after=6, last_pass=None, pre_after=None, pass_after_in_reading=False, mutate_before=None, mutate_after=None):
        recs = history(*(BASE + (('obs', 'v1', gen_before, FILES), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', gen_after, FILES))))
        obs = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume') == 'v1']
        for r in recs:
            if r['kind'] == 'observe' and r.get('verb') == 'observe':
                r['result']['holder'] = dict(ZERO_COUNTERS)
        obs[0]['result']['holder_pre'] = dict(ZERO_COUNTERS, head_writes=dict(pre_before))
        obs[0]['result']['holder'] = dict(ZERO_COUNTERS, head_writes=dict(post_before), last_pass=last_pass)
        obs[1]['result']['holder'] = dict(ZERO_COUNTERS, head_writes=dict(post_after))
        if pre_after is not None:
            obs[1]['result']['holder_pre'] = dict(ZERO_COUNTERS, head_writes=dict(pre_after))
        if mutate_before:
            mutate_before(obs[0]['result'])
        if mutate_after:
            mutate_after(obs[1]['result'])
        if pass_after_in_reading:
            obs[1]['from_wall_ns'] = 10 ** 18
            obs[1]['result']['holder']['last_pass'] = {'atNs': 10 ** 18, 'headGen': gen_after}
        return hc.check(dump(recs))['C5']

    def test_an_excess_count_names_the_later_race_before_the_binding(self):
        # review round 5 P2-1: HEAD +2, the holder counting 3 (more than the rise). The later observation's
        # bracket is checked before the binding-only phrase, as for an equal count: a missing, a malformed
        # or a moving read before its HEAD keeps its own race cause and never the binding phrase.
        nb = 'not bound: the product does not bind a HEAD generation to its writer'
        for name, kw, cause in (
                ('missing', {}, 'its counters before HEAD are not typed evidence (not recorded)'),
                ('malformed', {'mutate_after': lambda r: r.update(holder_pre='p1')}, 'its counters before HEAD are not typed evidence'),
                ('moving', {'pre_after': {'clean-end': 2}}, 'its counters moved across its HEAD read')):
            v = self.pair({}, {}, {'clean-end': 3}, **kw)
            self.assertEqual(v['verdict'], 'UNKNOWN', (name, v))
            found = ' '.join(v['findings'])
            self.assertIn('raced its own HEAD read', found, name)
            self.assertIn(cause, found, name)
            self.assertNotIn(nb, found, name)
        # the clean-bracket twin: the same excess count, the later bracket typed and equal: binding-only
        v = self.pair({}, {}, {'clean-end': 3}, pre_after={'clean-end': 3})
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        found = ' '.join(v['findings'])
        self.assertIn('consistent with the holder (3 counted HEAD writes: clean-end +3)', found)
        self.assertIn(nb, found)

    def test_red_gen_plus_2_with_equal_bracketed_counters_is_still_a_violation(self):
        v = self.pair({'clean-end': 1}, {'clean-end': 1}, {'clean-end': 1})
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('HEAD generation +2 a VIOLATION: the holder process p1 counted 0 HEAD write(s)', v['findings'][0])

    def test_counters_that_moved_across_the_head_read_are_unknown(self):
        # The before observation's counters moved between its reads before
        # and after HEAD (a background write in between, on either side of
        # the HEAD read): counted from its read after HEAD the pair has +1 for
        # a +2 change, and that is never a violation.
        v = self.pair({'clean-end': 1}, {'clean-end': 2}, {'clean-end': 3})
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('its counters moved across its HEAD read', v['findings'][0])

    def test_red_a_foreign_write_hidden_by_a_race_in_the_after_observation(self):
        # The opposite error: a foreign HEAD write (4 -> 5) and the holder's
        # own write landing after the after observation's HEAD read, before
        # its counters: counted 1 for +1, which would read explained.
        v = self.pair({}, {}, {'clean-end': 1}, gen_after=5, pre_after={})
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        found = ' '.join(v['findings'])
        self.assertIn('HEAD generation +1 NOT explained', found)
        self.assertIn('raced its own HEAD read (its counters moved across its HEAD read)', found)
        # Its last maintenance pass ended inside its reading: not proven either.
        v = self.pair({}, {}, {'clean-end': 1}, gen_after=5, pre_after={'clean-end': 1}, pass_after_in_reading=True)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('its last maintenance pass ended inside its reading', ' '.join(v['findings']))
        # The after observation's bracketing reads equal, no pass in its
        # reading: the count stands, consistent with the holder, but since
        # review round 4 never a credit: UNKNOWN with only the not-bound cause.
        v = self.pair({}, {}, {'clean-end': 1}, gen_after=5, pre_after={'clean-end': 1})
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('HEAD generation +1 NOT explained: consistent with the holder', ' '.join(v['findings']))
        self.assertIn('not bound: the product does not bind a HEAD generation to its writer', ' '.join(v['findings']))

    def test_red_a_pre_read_that_is_not_typed_evidence_never_gives_a_violation(self):
        # The +2 with unchanged counters that is a VIOLATION with a typed,
        # equal bracket: each defect of the read before HEAD makes it
        # UNKNOWN (an absent or failed read cannot show nothing moved; a bool
        # or a float compares equal to an int in Python, but is not a typed
        # counter).
        def drop(r):
            del r['holder_pre']

        def failed(r):
            del r['holder_pre']
            r['holder_pre_error'] = 'holder status before HEAD: exit 1: connection refused'

        defects = {
            'holder_pre removed': drop,
            'holder_pre_error set': failed,
            'a non-object pre': lambda r: r.update(holder_pre='p1'),
            'a pre without its identity': lambda r: r['holder_pre'].pop('process_id'),
            'a pre without head_writes': lambda r: r['holder_pre'].pop('head_writes'),
            'a bool counter in pre': lambda r: r['holder_pre'].update(head_writes={'clean-end': True}),
            'a float counter in pre': lambda r: r['holder_pre'].update(head_writes={'clean-end': 1.0}),
            'a bool counter after HEAD': lambda r: r['holder'].update(head_writes={'clean-end': True}),
        }
        for name, defect in defects.items():
            v = self.pair({'clean-end': 1}, {'clean-end': 1}, {'clean-end': 1}, mutate_before=defect)
            self.assertNotEqual(v['verdict'], 'FAIL', (name, v))
            self.assertNotIn('a VIOLATION', ' '.join(v['findings']), name)
        # The typed, equal bracket still gives the VIOLATION.
        v = self.pair({'clean-end': 1}, {'clean-end': 1}, {'clean-end': 1})
        self.assertEqual(v['verdict'], 'FAIL', v)

    def test_red_an_after_observation_without_a_typed_bracket_is_not_explained(self):
        # The pair counts 1 write for +1. Explained only with the observation
        # after's read before HEAD present, typed and equal to its read after
        # it: absent (as in a history recorded before the runner bracketed
        # HEAD reads: no waiver) or null, it is UNKNOWN.
        def drop(r):
            del r['holder_pre']
        for name, kw in (('absent on the after observation', {}),
                         ('absent everywhere (an older history)', {'mutate_before': drop})):
            v = self.pair({}, {}, {'clean-end': 1}, gen_after=5, **kw)
            self.assertEqual(v['verdict'], 'UNKNOWN', (name, v))
            found = ' '.join(v['findings'])
            self.assertIn('HEAD generation +1 NOT explained', found, name)
            self.assertIn('its counters before HEAD are not typed evidence (not recorded)', found, name)
        v = self.pair({}, {}, {'clean-end': 1}, gen_after=5, mutate_after=lambda r: r.update(holder_pre=None))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        # The typed, equal bracket on the after side: consistent with the
        # holder, not bound (review round 4: never a credit).
        v = self.pair({}, {}, {'clean-end': 1}, gen_after=5, pre_after={'clean-end': 1})
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('HEAD generation +1 NOT explained: consistent with the holder', ' '.join(v['findings']))

    def test_a_pass_that_saw_a_later_generation_is_unknown(self):
        v = self.pair({}, {}, {}, last_pass={'atNs': 1, 'headGen': 5})
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('saw HEAD generation 5, above the 4 it read', v['findings'][0])


class C5(unittest.TestCase):
    def c5(self, *steps, base=True):
        return hc.check(dump(history(*((BASE if base else ()) + steps))))['C5']

    def test_the_real_run_judges_its_refused_create_but_has_no_baseline(self):
        v = hc.check(dump(load()))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('baseline not established', v['findings'][0])
        self.assertIn('limit ordinary create: 1 of 1 refusal(s) judged', v['findings'])

    def test_unchanged_passes(self):
        v = self.c5(('obs', 'v1', 4, FILES, WS), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, WS))
        self.assertEqual(v['verdict'], 'PASS', v)
        # the leases are granted: the row looked at them and compared none, and says 0
        self.assertEqual(v['findings'], ['limit ordinary write: 1 of 1 refusal(s) judged', 'lease expiry pairs compared: 0 (across a master restart: 0)'])

    def test_a_moved_generation_is_not_explained_without_the_holders_counters(self):
        # Rule (b): a generation change alone is UNKNOWN unless the holder's
        # counters account for it; with no counters recorded, never a pass.
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 5, FILES))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('seq 4 write v1', v['findings'][0])
        self.assertIn('HEAD generation +1 NOT explained', v['findings'][0])
        self.assertIn('counters are not recorded', v['findings'][0])

    def test_a_moved_generation_with_the_counters_present_and_nothing_counted_fails(self):
        recs = counted(history(*(BASE + (('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 5, FILES)))))
        v = hc.check(dump(recs))['C5']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('seq 4 write v1', v['findings'][0])
        self.assertIn('HEAD generation +1 a VIOLATION: the holder process p1 counted 0 HEAD write(s)', v['findings'][0])

    def test_a_moved_head_beyond_its_generation_fails(self):
        recs = history(*(BASE + (('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 5, FILES))))
        recs[-2]['result']['head']['state'] = 'deleting'
        v = hc.check(dump(recs))['C5']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('its head changed', v['findings'][0])

    def test_a_listing_that_gained_or_lost_a_file_fails(self):
        for after in (FILES + ['pool/0/1-y'], FILES[:2]):
            v = self.c5(('obs', 'v1', 4, FILES), ('snapshot', 'v1', NEG, 'refused'), ('obs', 'v1', 4, after))
            self.assertEqual(v['verdict'], 'FAIL', (after, v))
            self.assertIn('seq 4 snapshot v1', v['findings'][0])
            self.assertIn('its files changed', v['findings'][0])

    def test_a_control_plane_change_fails(self):
        # A refused delete that left the control plane changed (e.g. reserved).
        moved = {'workspace': {'exit': 0, 'text': ws_text(state='revoking', ack='r1@1 HEAD generation 4')}, 'dirs': WS['dirs'], 'snapshots': []}
        v = self.c5(('obs', 'v1', 4, FILES, WS), ('delete', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, moved))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('its workspace changed', v['findings'][0])
        # HEAD's epoch, holder or state counts too, not only its generation.
        recs = history(*(BASE + (('obs', 'v1', 4, FILES, WS), ('delete', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, WS))))
        recs[-2]['result']['head']['state'] = 'revoking'
        self.assertEqual(hc.check(dump(recs))['C5']['verdict'], 'FAIL')

    def test_a_refused_create_of_a_never_existing_name_is_judged_on_no_directory(self):
        # No HEAD (a show error) and no directory are observations too.
        none = {'show_error': {'exit': 1, 'code': 'not_found'}, 'dirs': [], 'workspace': {'exit': 1, 'text': 'v9 not found'}}
        recs = history(*(BASE + (('obs', 'v9', 4, FILES), ('create', 'v9', NEG, 'refused'), ('obs', 'v9', 4, FILES))))
        for i in (-5, -2):
            recs[i]['result'] = dict(none)
        v = hc.check(dump(recs))['C5']
        self.assertEqual(v['verdict'], 'PASS', v)
        recs[-2]['result'] = dict(none, dirs=['v9-0badc0de'])
        v = hc.check(dump(recs))['C5']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('its dirs changed', v['findings'][0])

    def test_red_a_refusal_that_changed_the_snapshot_names(self):
        snaps = dict(WS, snapshots=['s1'])
        unread = {k: v for k, v in WS.items() if k != 'snapshots'}
        unread['snapshots_error'] = 'chunk show: HEAD unreadable'
        v = self.c5(('obs', 'v1', 4, FILES, snaps), ('snapshot_delete', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, snaps))
        self.assertEqual(v['verdict'], 'PASS', v)
        v = self.c5(('obs', 'v1', 4, FILES, snaps), ('snapshot_delete', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, dict(WS, snapshots=[])))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('its snapshots changed', v['findings'][0])
        # an observation that could not read the names proves nothing either way
        v = self.c5(('obs', 'v1', 4, FILES, snaps), ('snapshot_delete', 'v1', NEG, 'refused'),
                    ('obs', 'v1', 4, FILES, unread))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_a_part_in_one_observation_only_is_not_judged(self):
        v = self.c5(('obs', 'v1', 4, FILES, WS), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('in one observation only' in x for x in v['findings']), v)

    def test_baseline(self):
        # Background change between two observations with nothing between: UNKNOWN, even over a change at a refusal.
        drift = (('obs', 'v0', 1, FILES), ('obs', 'v0', 2, FILES))
        v = self.c5(*(drift + (('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 5, FILES))), base=False)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('baseline: v0 changed', v['findings'][0])
        # No pair at all: UNKNOWN.
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES), base=False)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('baseline not established', v['findings'][0])
        # A refused operation between two observations makes them the refusal's pair, not a baseline pair.
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES), ('obs', 'v1', 4, FILES), base=False)
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_the_workspace_lease_clock_is_no_baseline_change(self):
        # From a host run: the lease expiry and the validity at query change
        # between two queries with nothing between them; the baseline holds.
        tick = lambda n: {'workspace': {'exit': 0, 'text': ws_text(validity=n)}, 'dirs': WS['dirs'], 'snapshots': []}
        v = self.c5(('obs', 'v0', 1, FILES, tick(14849887534)), ('obs', 'v0', 1, FILES, tick(14716527984)),
                    ('obs', 'v1', 4, FILES, tick(14600000000)), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, tick(14500000000)), base=False)
        self.assertEqual(v['verdict'], 'PASS', v)
        # red control: the lease state moving is a baseline change
        v = self.c5(('obs', 'v0', 1, FILES, tick(1)), ('obs', 'v0', 1, FILES, dict(tick(2), workspace={'exit': 0, 'text': ws_text(state='revoking')})),
                    ('obs', 'v1', 4, FILES, tick(3)), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, tick(4)), base=False)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('baseline: v0 changed with no operation on it (workspace (lease state);', v['findings'][0])

    def test_workspace_stderr_is_no_baseline_change(self):
        # The observation keeps the first lines of the show's stderr (why a
        # show failed). Comparisons ignore it: two observations that differ
        # only in stderr show the same state, for a successful and a failed
        # show alike.
        ok = lambda err: {'workspace': {'exit': 0, 'text': ws_text(), 'stderr': err}, 'dirs': WS['dirs'], 'snapshots': []}
        v = self.c5(('obs', 'v0', 1, FILES, ok(['warn: a'])), ('obs', 'v0', 1, FILES, ok(['warn: b', 'more'])),
                    ('obs', 'v1', 4, FILES, ok([''])), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, ok(['other'])), base=False)
        self.assertEqual(v['verdict'], 'PASS', v)
        failed = lambda err: {'workspace': {'exit': 1, 'text': [''], 'stderr': err}, 'dirs': WS['dirs'], 'snapshots': []}
        for part_state in (ok, failed):
            a, b = part_state(['master refused: v1 is being deleted']), part_state(['master did not answer'])
            sa, _ = pb.observed_state({'result': a}, ['workspace'])
            sb, _ = pb.observed_state({'result': b}, ['workspace'])
            self.assertEqual(sa, sb)
            self.assertTrue(pb.same_part('workspace', sa['workspace'], sb['workspace']))
        # red control: a different exit status is a different state.
        sa, _ = pb.observed_state({'result': ok([''])}, ['workspace'])
        sb, _ = pb.observed_state({'result': failed([''])}, ['workspace'])
        self.assertNotEqual(sa, sb)

    def test_a_lease_running_out_by_time_is_no_baseline_change(self):
        # From host runs: revoking -> expired on a stopped volume, granted ->
        # expired on a killed holder's volume, nothing in between. The two
        # readings lie within clock 0..2 (the first began at 0, the second was
        # stamped at 2), so a validity up to 2 can run out between them.
        lease = lambda state, n: {'workspace': {'exit': 0, 'text': ws_text(state=state, validity=n)}, 'dirs': WS['dirs'], 'snapshots': []}
        steps = lambda a, b, n=2: (('obs', 'v0', 1, FILES, lease(a, n)), ('obs', 'v0', 1, FILES, lease(b, 0)),
                                   ('obs', 'v1', 4, FILES, WS), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, WS))
        for a in ('revoking', 'granted'):
            v = self.c5(*steps(a, 'expired'), base=False)
            self.assertEqual(v['verdict'], 'PASS', (a, v))
            # red control: a validity longer than the readings' window did not run out by time
            v = self.c5(*steps(a, 'expired', 3), base=False)
            self.assertEqual(v['verdict'], 'UNKNOWN', (a, v))
            self.assertIn('baseline: v0 changed with no operation on it (workspace (lease state);', v['findings'][0])
        # red control: the reverse is a change
        v = self.c5(*steps('expired', 'revoking'), base=False)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('baseline: v0 changed with no operation on it (workspace (lease state);', v['findings'][0])

    def test_a_garbled_workspace_text_leaves_the_refusal_not_judged(self):
        bad = dict(WS, workspace={'exit': 0, 'text': ['lease state granted']})
        v = self.c5(('obs', 'v1', 4, FILES, WS), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, bad))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('not judged: seq 4 write v1' in x and 'key: value' in x for x in v['findings']), v)

    def test_every_limit_must_be_judged(self):
        # One judged refusal does not carry another limit that was never judged.
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES), ('snapshot', 'v2', NEG, 'refused'))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('limit(s) with no judged refusal: ordinary snapshot', v['findings'][0])
        self.assertIn('limit ordinary write: 1 of 1 refusal(s) judged', v['findings'])

    def test_limits_come_from_the_generators_step(self):
        recs = history(*(BASE + (('obs', 'v1', 4, FILES), ('delete', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES))))
        recs.insert(-4, {'seq': 0, 'kind': 'observe', 'client': 'gen', 'verb': 'gen_step', 'volume': 'v1', 'mono_ns': recs[-5]['mono_ns'],
                         'result': {'opno': 1, 'action': 'v3_op_delete', 'negative': 'delete while attached'}})
        v = hc.check(dump(renumber(recs)))['C5']
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('limit delete while attached: 1 of 1 refusal(s) judged', v['findings'])

    def test_red_a_negative_answered_ok_fails(self):
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES), ('delete', 'v1', NEG, 'ok'))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'][0].startswith('negative not refused: seq 7 delete v1'), v)
        self.assertTrue(v['findings'][0].endswith('answered ok'), v)

    def negative_snapshot(self, listed):
        names = ['snap-%d' % i for i in range(10)]
        recs = history(*(BASE + (
            ('obs', 'v1', 4, FILES, dict(WS, snapshots=names)),
            ('snapshot', 'v1', {'expect': 'refused', 'name': 'eleventh'}, 'unknown'),
            ('obs', 'v1', 5 if listed else 4, FILES,
             dict(WS, snapshots=names + (['eleventh'] if listed else []))),
        )))
        i = next(i for i, r in enumerate(recs) if r['kind'] == 'invoke')
        recs.insert(i, {'seq': 0, 'kind': 'observe', 'client': 'gen', 'verb': 'gen_step',
                        'volume': 'v1', 'mono_ns': recs[i - 1]['mono_ns'],
                        'result': {'negative': 'an eleventh snapshot'}})
        return hc.check(dump(renumber(recs)))['C5']

    def test_negative_snapshot_placed_took_effect_fails(self):
        v = self.negative_snapshot(listed=True)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('an eleventh snapshot' in x and 'took effect' in x for x in v['findings']), v)

    def test_negative_snapshot_placed_did_not_counts_as_refusal(self):
        v = self.negative_snapshot(listed=False)
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['judged'], 1, v)
        self.assertIn('limit an eleventh snapshot: 1 of 1 refusal(s) judged', v['findings'])

    def test_an_unplaced_negative_stays_unknown(self):
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES), ('delete', 'v1', NEG, 'unknown'))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any(x.startswith('negative not refused: seq 7 delete v1') and x.endswith('answered unknown') for x in v['findings']), v)

    def test_red_a_required_part_recorded_by_no_observation_allows_no_pass(self):
        # Neither observation records the workspace answer: not judged, so
        # the limit has no judged refusal and C5 cannot PASS.
        nows = {'dirs': WS['dirs'], 'snapshots': []}
        v = self.c5(('obs', 'v1', 4, FILES, nows), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, nows))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('not judged: seq 4 write v1' in x and 'record no workspace (required)' in x for x in v['findings']), v)
        # nor HEAD (no head and no show error in either)
        recs = history(*(BASE + (('obs', 'v1', 4, FILES, WS), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, WS))))
        for i in (-5, -2):
            del recs[i]['result']['head']
        v = hc.check(dump(recs))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('record no head (required)' in x for x in v['findings']), v)
        self.assertEqual(hc.REQUIRED_PARTS, ('head', 'workspace'))

    def test_no_observation_after_is_not_judged(self):
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('not judged: seq 4 write v1' in x and 'after' in x for x in v['findings']), v)
        # An operation on the volume invoked before the observation voids it as "after".
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), ('write', 'v1', {}, 'ok'), ('obs', 'v1', 5, FILES))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_a_stop_refused_with_detach_aborted_must_leave_the_volume_serving(self):
        # detach_aborted: "nothing was published and serving resumed here".
        # The observation after it must show what the one before showed: HEAD
        # unsealed and the workspace still serving.
        def run(after_ws=WS, after_state=''):
            recs = history(*(BASE + (('obs', 'v1', 4, FILES, WS), ('stop', 'v1', {}, 'refused'), ('obs', 'v1', 4, FILES, after_ws))))
            recs[-3]['result'] = {'detail': 'detach: detach_aborted: nothing was published and serving resumed here'}
            recs[-2]['result']['head']['state'] = after_state
            return hc.check(dump(recs))['C5']
        v = run()
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['findings'], ['limit ordinary stop: 1 of 1 refusal(s) judged', 'lease expiry pairs compared: 0 (across a master restart: 0)'])
        # Red controls: a revoked or not-serving workspace, or a sealed HEAD, after it.
        for name, ws, state, part in (
                ('revoked', dict(WS, workspace={'exit': 0, 'text': ws_text(state='revoking')}), '', 'workspace'),
                ('no live lease', dict(WS, workspace={'exit': 0, 'text': ws_text(lease=False, ack='r1@1 HEAD generation 4')}), '', 'workspace'),
                ('workspace show failing', dict(WS, workspace={'exit': 3, 'text': ws_text()}), '', 'workspace'),
                ('HEAD sealed', WS, 'detached', 'head')):
            v = run(ws, state)
            self.assertEqual(v['verdict'], 'FAIL', (name, v))
            self.assertIn('seq 4 stop v1 (ordinary stop) refused but its %s changed' % part, v['findings'][0], name)

    def test_an_ok_operation_between_before_and_the_refusal_voids_before(self):
        # The ok write moved the generation from 4 to 5: comparing against the
        # stale observation would blame the refusal for it.
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', {}, 'ok'), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 5, FILES))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('not judged: seq 6 write v1' in x and 'before' in x for x in v['findings']), v)
        # An operation on another volume does not void it.
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v2', {}, 'ok'), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES))
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_an_observation_without_head_or_listing_is_not_judged(self):
        for after in (('obs', 'v1', None, FILES), ('obs', 'v1', 4, None)):
            v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'), after)
            self.assertEqual(v['verdict'], 'UNKNOWN', (after, v))

    def test_generator_records_are_not_observations(self):
        recs = history(*(BASE + (('obs', 'v1', 4, FILES), ('write', 'v1', NEG, 'refused'))))
        recs.insert(-1, {'seq': 0, 'kind': 'observe', 'client': 'gen', 'verb': 'gen_step', 'volume': 'v1', 'mono_ns': recs[-1]['mono_ns'],
                         'result': {'head': {'gen': 4}, 'files': FILES}})
        self.assertEqual(hc.check(dump(renumber(recs)))['C5']['verdict'], 'UNKNOWN')

    # refused_effect: the documented state after it, every other part unchanged
    # PHRASE stands for the product's exact words for a volume reserved for
    # deletion (the outcome-map row will carry the real phrase and its cite).
    PHRASE = 'PLACEHOLDER reserved for deletion'
    EFFECT = {'part': 'workspace', 'to': {'exit': 1, 'stderr_contains': PHRASE},
              'cite': 'docs/operator-guide.md:193-196; cmd/sw-block/workspace.go:18'}
    REFUSED_WS = dict(WS, workspace={'exit': 1, 'text': [''], 'stderr': ['sw-block ops workspace: rpc error: ' + PHRASE]})

    def effect_history(self, after_gen=4, after=None, effect=EFFECT, expect=True, before=None, repeat=False):
        """A clean pair around a delete answered refused_effect with `effect`;
        repeat: a second such delete and an observation after it."""
        after = self.REFUSED_WS if after is None else after
        steps = [('obs', 'v1', 4, FILES, WS if before is None else before), ('delete', 'v1', NEG if expect else {}, 'refused'),
                 ('obs', 'v1', after_gen, FILES, after)]
        if repeat:
            steps += [('delete', 'v1', NEG, 'refused'), ('obs', 'v1', after_gen, FILES, after)]
        recs = history(*(BASE + tuple(steps)))
        for comp in [r for r in recs if r['kind'] == 'complete' and r['verb'] == 'delete']:
            comp['outcome'] = 'refused_effect'
            comp['result'] = {'detail': 'snapshot_has_dependents: layout: a snapshot has dependents'}
            if effect is not None:
                comp['result']['effect'] = effect
        return recs

    def test_a_refused_effect_in_its_documented_state_passes(self):
        v = hc.check(dump(self.effect_history()))
        self.assertEqual(v['C5']['verdict'], 'PASS', v['C5'])
        self.assertEqual(v['C5']['findings'], ['limit ordinary delete: 1 of 1 refusal(s) judged', 'lease expiry pairs compared: 0 (across a master restart: 0)'])
        # C0 takes it as a known outcome, with no note
        self.assertEqual((v['C0']['verdict'], v['C0']['findings']), ('PASS', []))
        # C6 has nothing to resolve: it is not an unknown
        self.assertIn('not exercised', v['C6']['findings'][0])

    def test_a_repeated_refused_effect_on_a_part_already_in_its_state_passes(self):
        # The second refused delete of a reserved volume sees the workspace
        # already refused, before and after: correct product behaviour.
        v = hc.check(dump(self.effect_history(repeat=True)))['C5']
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['findings'], ['limit ordinary delete: 2 of 2 refusal(s) judged', 'lease expiry pairs compared: 0 (across a master restart: 0)'])

    def test_red_refused_effect_another_part_changed(self):
        v = hc.check(dump(counted(self.effect_history(after_gen=5))))['C5']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('seq 4 delete v1 (ordinary delete) refused_effect: HEAD generation +1 a VIOLATION', v['findings'][0])
        self.assertEqual(len([x for x in v['findings'] if 'refused_effect but' in x]), 0, 'the effect part itself is no finding')
        # the counters absent: not explained, never a pass
        v = hc.check(dump(self.effect_history(after_gen=5)))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('seq 4 delete v1 (ordinary delete) refused_effect: HEAD generation +1 NOT explained', v['findings'][0])

    def test_red_refused_effect_its_part_lacks_the_documented_state(self):
        # unchanged (still answering exit 0)
        v = hc.check(dump(self.effect_history(after=WS)))['C5']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('refused_effect but its workspace is not in the documented state: workspace.exit is 0, effect 1', v['findings'][0])
        # exit 1, but for another reason: a master down is not the reservation
        down = dict(WS, workspace={'exit': 1, 'text': [''], 'stderr': ['rpc error: code = Unavailable desc = connection refused']})
        v = hc.check(dump(self.effect_history(after=down)))['C5']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn("workspace.stderr does not contain 'PLACEHOLDER reserved for deletion'", v['findings'][0])
        # exit 3 against exit 1
        v = hc.check(dump(self.effect_history(after=dict(self.REFUSED_WS, workspace=dict(self.REFUSED_WS['workspace'], exit=3)))))['C5']
        self.assertIn('workspace.exit is 3, effect 1', v['findings'][0])

    def test_a_condition_the_observation_cannot_evaluate_is_not_judged(self):
        # no stderr recorded: never a pass
        nostderr = dict(WS, workspace={'exit': 1, 'text': ['']})
        v = hc.check(dump(self.effect_history(after=nostderr)))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('not judged: seq 4 delete v1: observation seq 6 cannot show its effect: workspace.stderr not recorded' in x
                            for x in v['findings']), v)
        # the loose "exit non-zero" is not an accepted condition
        v = hc.check(dump(self.effect_history(effect=dict(self.EFFECT, to={'exit_nonzero': True}))))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any("condition 'exit_nonzero' not accepted" in x for x in v['findings']), v)
        # but another part changing is still judged, evaluable or not: a
        # HEAD generation change the holder's counters do not account for
        # (none recorded here) is not explained (rule (b))
        v = hc.check(dump(self.effect_history(after=nostderr, after_gen=5)))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('HEAD generation +1 NOT explained' in x for x in v['findings']), v)
        # with the counters present and nothing counted: a violation, as before
        v = hc.check(dump(counted(self.effect_history(after=nostderr, after_gen=5))))['C5']
        self.assertEqual(v['verdict'], 'FAIL', v)

    def test_red_refused_effect_without_its_effect_is_unreadable(self):
        # The runner copies the effect from the outcome map; a record without
        # it breaks the writer's own rule: nothing is judged, by any checker.
        for bad in (None, {'part': 'workspace', 'to': {'exit': 1}}, {'to': {}, 'cite': 'x'}):
            v = hc.check(dump(self.effect_history(effect=bad)))
            for name, r in v.items():
                self.assertEqual(r['verdict'], 'UNKNOWN', (bad, name, r))
            self.assertIn('refused_effect without result.effect', v['C5']['findings'][0])

    def test_refused_effect_is_a_refusal_for_the_declaration_rule(self):
        v = hc.check(dump(self.effect_history(expect=False)))['C0']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('refusal not expected: delete v1 seq 4', v['findings'][0])

    def test_effect_state_reads_list_parts_and_refuses_unknown_conditions(self):
        a = {'result': {'files': ['HEAD', 'VOLUME', 'root/a'], 'workspace': {'exit': 1, 'text': ['']}}}
        es = hc.PRODUCT.effect_state
        self.assertEqual(es('files', {'has': ['HEAD'], 'lacks': ['seg/x']}, a), ([], []))
        self.assertTrue(es('files', {'lacks': ['root/a']}, a)[0])
        self.assertTrue(es('files', {'added': ['root/a']}, a)[1], 'a difference is not a state')
        self.assertTrue(es('workspace', {'exit_zero': True}, a)[1])
        self.assertTrue(es('workspace', {}, a)[1])
        self.assertEqual(es('workspace', {'exit': 1, 'text_contains': ''}, a), ([], []))

    def test_no_refusal_fails_not_exercised(self):
        v = self.c5(('obs', 'v1', 4, FILES), ('write', 'v1', {}, 'ok'), ('obs', 'v1', 5, FILES))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('not exercised', v['findings'][0])


B, C, JUNK = 'b' * 64, 'c' * 64, 'f' * 64
# A holder kill of v1 (args.volume names it), a master kill, and a kill
# naming no volume (an older history): applied to every volume.
HKILL = ('kill', '', {'process': 'blockvolume:0', 'volume': 'v1', 'pid': 4242, 'signal': 'KILL'}, 'ok', {})
MKILL = ('kill', '', {'process': 'blockmaster', 'pid': 4141, 'signal': 'KILL'}, 'ok', {})
AKILL = ('kill', '', {'process': 'blockvolume:0', 'pid': 4242, 'signal': 'KILL'}, 'ok', {})


def w(lba, sha, outcome='ok', flush=True, vol='v1'):
    args = {'lba': lba, 'sha256': sha, 'round': 'g1'}
    if not flush:
        args['flush'] = False
    return ('write', vol, args, outcome, {})


def head_diag(claim='c-1', kind='idle', session='', position=9, current=0, deps=()):
    """The rest of HEAD an observation records beside head (head_diag), in
    the shape the block pack records it: ClaimID, Activity, Position,
    Current and the snapshots map with each snapshot's dependents."""
    root = {'Hash': [current] * 32}
    return {'claim_id': claim, 'activity': {'kind': kind, 'session': session}, 'position': position, 'current': root,
            'snapshots': {'s1': {'Root': root, 'Position': 5, 'Meta': {'CreatedNs': 0, 'Class': '', 'ExpiresNs': 0, 'Labels': None},
                                 'Dependents': [{'Target': t, 'TargetID': [1] * 16, 'Root': root} for t in deps] or None}}}


class HeadDiag(unittest.TestCase):
    """head_diag is recorded for diagnosis and NOT compared (checks.json
    observation.ignored): two observations that differ only in it give the
    same verdicts and findings, of C5 and of every other checker, as two
    that do not record it at all."""

    BEFORE = head_diag()
    AFTERS = {'claim_id': head_diag(claim='c-2'), 'activity': head_diag(kind='snap', session='s-9'),
              'position': head_diag(position=4096), 'current': head_diag(current=7),
              'dependents': head_diag(deps=('t1',)), 'all': head_diag('c-2', 'clean', 's-9', 4096, 7, ('t1', 't2'))}

    def recs(self, verb, before=None, after=None, gen_after=4):
        base = [dict(WS, head_diag=d) if d is not None else WS for d in (before, after)]
        pair = (('obs', 'v0', 1, FILES, base[0]), ('obs', 'v0', 1, FILES, base[1]))   # the baseline pair too
        return history(*(pair + (('obs', 'v1', 4, FILES, base[0]), (verb, 'v1', NEG, 'refused'), ('obs', 'v1', gen_after, FILES, base[1]))))

    def test_only_head_diag_differs_every_verdict_and_finding_is_unchanged(self):
        for verb in ('write', 'delete', 'snapshot', 'snapshot_delete', 'restore', 'move', 'create'):
            want = hc.check(dump(self.recs(verb)))
            self.assertEqual(want['C5']['verdict'], 'PASS', (verb, want['C5']))
            for name, after in self.AFTERS.items():
                got = hc.check(dump(self.recs(verb, self.BEFORE, after)))
                self.assertEqual(got, want, (verb, name))
                # one side only records it (a history from before the field)
                self.assertEqual(hc.check(dump(self.recs(verb, None, after))), want, (verb, name, 'after only'))

    def test_red_the_same_difference_in_the_compared_head_fails(self):
        # The control can see a change: the generation, which head compares, moved.
        v = hc.check(dump(counted(self.recs('write', self.BEFORE, self.BEFORE, gen_after=6))))['C5']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('HEAD generation +2 a VIOLATION', v['findings'][0])
        v = hc.check(dump(self.recs('write', self.BEFORE, self.BEFORE, gen_after=6)))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)   # rule (b): the counters absent
        self.assertIn('HEAD generation +2 NOT explained', v['findings'][0])


def rd(lba, sha, vol='v1'):
    return ('read', vol, {'lba': lba}, 'ok', {'sha256': sha})


def fl(outcome='ok', vol='v1'):
    return ('flush', vol, {}, outcome, {})


class DUR(unittest.TestCase):
    def dur(self, *steps):
        return hc.check(dump(synth(*steps)))['DUR']

    def assert_pass(self, v, lost):
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('acknowledged, not flushed, lost: %d' % lost, v['findings'])

    def assert_fail(self, v, why):
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(why in x for x in v['findings']), v)

    # Green: what the pages allow.
    def test_a_lost_unflushed_write_passes_and_is_counted(self):
        self.assert_pass(self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, A)), lost=1)

    def test_a_kept_unflushed_write_passes_and_nothing_is_lost(self):
        self.assert_pass(self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, B)), lost=0)

    def test_an_unflushed_write_of_a_new_volume_may_vanish_to_zero(self):
        self.assert_pass(self.dur(w(0, B, flush=False), HKILL, rd(0, hc.ZERO)), lost=1)

    def test_an_unknown_write_after_the_durable_one_is_allowed(self):
        self.assert_pass(self.dur(w(0, A), w(0, B, outcome='unknown'), HKILL, rd(0, B)), lost=0)
        self.assert_pass(self.dur(w(0, A), w(0, B, outcome='unknown'), HKILL, rd(0, A)), lost=0)

    def test_the_lost_count_is_every_acknowledged_write_after_the_value_read(self):
        steps = [w(0, A), w(0, B, flush=False), w(0, C, flush=False), HKILL]
        self.assert_pass(self.dur(*steps, rd(0, A)), lost=2)
        self.assert_pass(self.dur(*steps, rd(0, B)), lost=1)

    def test_a_refused_kill_is_no_kill(self):
        refused = ('kill', '', HKILL[2], 'refused', {})
        # No kill: C1's rule, and the unflushed write must read back.
        self.assert_fail(self.dur(w(0, A), w(0, B, flush=False), refused, rd(0, A)), 'not one of')

    # Red controls: the seeded defects DUR must catch.
    def test_red_an_older_value_than_the_last_durable_one(self):
        # B is durable through the acknowledged flush; A reappears after the kill.
        self.assert_fail(self.dur(w(0, A), w(0, B, flush=False), fl(), HKILL, rd(0, A)), 'an older value than the last durable one')
        # The same with a flushed write as the durable one.
        self.assert_fail(self.dur(w(0, A), w(0, B), HKILL, rd(0, A)), 'an older value than the last durable one')

    def test_red_content_no_write_produced(self):
        self.assert_fail(self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, JUNK)), 'content no write produced')

    def test_red_zero_when_a_durable_write_exists(self):
        self.assert_fail(self.dur(w(0, B, flush=False), fl(), HKILL, rd(0, hc.ZERO)), 'ZERO although a durable write exists')

    def test_red_an_unknown_flush_is_not_treated_as_durable(self):
        # With the flush acknowledged, reading A after the kill is a FAIL; with
        # the flush unknown nothing became durable, so A (the flushed write) is
        # allowed and B counted lost. A checker that took the unknown flush for
        # an acknowledged one fails the second history.
        self.assert_fail(self.dur(w(0, A), w(0, B, flush=False), fl('ok'), HKILL, rd(0, A)), 'older value')
        self.assert_pass(self.dur(w(0, A), w(0, B, flush=False), fl('unknown'), HKILL, rd(0, A)), lost=1)
        self.assert_pass(self.dur(w(0, A), w(0, B, flush=False), fl('refused'), HKILL, rd(0, A)), lost=1)

    def test_red_a_flush_of_another_volume_makes_nothing_durable(self):
        self.assert_pass(self.dur(w(0, A), w(0, B, flush=False), fl(vol='v9'), HKILL, rd(0, A)), lost=1)

    def test_red_a_write_before_the_last_durable_one_does_not_come_back(self):
        # After C is durable (a flushed write), a second kill may not bring
        # back A, allowed after the first kill.
        self.assert_fail(self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, A), w(0, C), HKILL, rd(0, A)), 'older value')

    def test_an_unknown_write_may_land_after_a_later_durable_one_and_is_counted(self):
        # r1: an unknown write invoked BEFORE the last durable value may land
        # after it while its holder lives; after the kill its value is allowed.
        v = self.dur(w(0, A, outcome='unknown'), w(0, B), HKILL, rd(0, A))
        self.assert_pass(v, lost=0)
        self.assertIn('unknown write landed after a later durable write: 1', v['findings'])
        # The same without a kill (C1's shadow keeps it possible).
        v = self.dur(w(0, B, flush=False), w(0, A, outcome='unknown'), w(0, B), rd(0, A))
        self.assert_pass(v, lost=0)
        self.assertIn('unknown write landed after a later durable write: 1', v['findings'])
        # It did not land: nothing counted.
        v = self.dur(w(0, A, outcome='unknown'), w(0, B), HKILL, rd(0, B))
        self.assertIn('unknown write landed after a later durable write: 0', v['findings'])

    def test_red_an_unknown_settled_by_a_kill_does_not_land_later(self):
        # The kill settles A (read B); a second kill may not bring A back.
        self.assert_fail(self.dur(w(0, A, outcome='unknown'), w(0, B), HKILL, rd(0, B), HKILL, rd(0, A)), 'older value')
        # An unknown invoked after the durable point, settled as not taken
        # effect (read ZERO), does not come back at a second kill.
        self.assert_fail(self.dur(w(0, A, outcome='unknown'), HKILL, rd(0, hc.ZERO), HKILL, rd(0, A)), 'no open unknown explains')

    # Review r1, change 1: the first read after a kill fixes what the next
    # kill may leave (the durable set before the kill plus the value read).
    def test_red_a_write_lost_at_one_kill_does_not_come_back_at_the_next(self):
        # A flushed, B acknowledged unflushed; kill, read A (B lost); kill,
        # read B: B was lost and comes back.
        self.assert_fail(self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, A), HKILL, rd(0, B)), 'no open unknown explains')
        self.assert_fail(self.dur(w(0, A), w(0, B, flush=False), w(0, C, outcome='unknown'), HKILL, rd(0, A), HKILL, rd(0, B)), 'no open unknown explains')
        # Green: what the first read showed, or the durable value, may stay.
        self.assert_pass(self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, A), HKILL, rd(0, A)), lost=1)
        self.assert_pass(self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, B), HKILL, rd(0, B)), lost=0)
        self.assert_pass(self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, B), HKILL, rd(0, A)), lost=0)

    def test_red_a_durable_value_read_after_a_kill_does_not_vanish_at_the_next(self):
        # An unknown unflushed U, then an acknowledged flush: durable is ZERO
        # or U. The read after the kill shows U, so U is the durable value;
        # ZERO at the next kill is a durable value vanishing.
        steps = [w(0, C, outcome='unknown', flush=False), fl(), HKILL, rd(0, C), HKILL]
        self.assert_fail(self.dur(*steps, rd(0, hc.ZERO)), 'ZERO although a durable write exists')
        self.assert_pass(self.dur(*steps, rd(0, C)), lost=0)
        # Unless a later write explains it: B written after the first read.
        self.assert_pass(self.dur(*steps[:4], w(0, B, flush=False), HKILL, rd(0, B)), lost=0)
        # A flushed A read after kill 1 does not vanish to ZERO at kill 2.
        self.assert_fail(self.dur(w(0, A), HKILL, rd(0, A), HKILL, rd(0, hc.ZERO)), 'ZERO although a durable write exists')

    def test_red_a_value_that_changes_between_two_reads_after_a_kill(self):
        # Both A and B are allowed after the kill; the first read fixes B, a
        # later read of A with no write in between is a change.
        steps = [w(0, A, outcome='unknown'), w(0, B), HKILL, rd(0, B)]
        self.assert_fail(self.dur(*steps, rd(0, A)), 'the value changed after the unknowns were settled')
        self.assert_fail(self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, A), rd(0, B)), 'the value changed')
        # Stable reads pass; a write in between resets it.
        self.assert_pass(self.dur(*steps, rd(0, B), rd(0, B)), lost=0)
        self.assert_pass(self.dur(*steps, w(0, C), rd(0, C)), lost=0)

    def test_red_an_older_value_no_open_unknown_explains(self):
        # A acknowledged and flushed, then B: A is older than the last durable
        # value and no unknown write of A is open.
        self.assert_fail(self.dur(w(0, A), w(0, B), HKILL, rd(0, A)), 'an older value than the last durable one that no open unknown explains')
        # An unknown write of A AFTER a kill that settled it explains nothing
        # at a later kill either.
        self.assert_fail(self.dur(w(0, A, outcome='unknown'), HKILL, rd(0, hc.ZERO), w(0, B), HKILL, rd(0, A)), 'no open unknown explains')

    # Evidence.
    def test_a_kill_without_any_read_after_it_judges_nothing(self):
        v = self.dur(w(0, A), w(0, B, flush=False), rd(0, B), HKILL)
        self.assert_fail(v, 'judged nothing')
        self.assertIn('acknowledged, not flushed, not read after the kill: 1 block(s)', v['findings'])

    def test_without_a_kill_it_is_c1s_rule(self):
        self.assert_pass(self.dur(w(0, B, flush=False), rd(0, B)), lost=0)
        self.assert_fail(self.dur(w(0, B, flush=False), rd(0, hc.ZERO)), 'not one of')
        self.assert_fail(self.dur(w(0, B, flush=False)), 'written, never read afterwards')

    def test_a_flush_key_that_is_not_a_boolean_is_unknown(self):
        bad = ('write', 'v1', {'lba': 0, 'sha256': A, 'flush': 'false'}, 'ok', {})
        self.assertEqual(self.dur(bad, HKILL, rd(0, A))['verdict'], 'UNKNOWN')

    # The kill's scope: a holder kill reaches its volume, a master kill none.
    def test_red_a_master_kill_loses_no_unflushed_write(self):
        # The opposite of a holder kill: the data path is the holders', so
        # the old value of an unflushed write after a master kill is a FAIL.
        self.assert_fail(self.dur(w(0, A), w(0, B, flush=False), MKILL, rd(0, A)), 'not one of')
        self.assert_pass(self.dur(w(0, A), w(0, B, flush=False), MKILL, rd(0, B)), lost=0)
        # The same history with a holder kill of v1 passes, B counted lost.
        self.assert_pass(self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, A)), lost=1)

    def test_red_a_master_kill_settles_no_unknown(self):
        # The unknown A stays open across a master kill: it may still land
        # after a later read of B, so reading A then is no value change.
        self.assert_pass(self.dur(w(0, B, flush=False), w(0, A, outcome='unknown'), w(0, B), MKILL, rd(0, B), rd(0, A)), lost=0)
        # A holder kill settles it: the same reads are a change.
        self.assert_fail(self.dur(w(0, B, flush=False), w(0, A, outcome='unknown'), w(0, B), HKILL, rd(0, B), rd(0, A)), 'the value changed')

    def test_red_a_holder_kill_of_v1_reaches_no_other_volume(self):
        # v2's unflushed B is not lost by a kill of v1's holder.
        self.assert_fail(self.dur(w(0, A, vol='v2'), w(0, B, flush=False, vol='v2'), w(0, C), HKILL, rd(0, C), rd(0, A, vol='v2')), 'read v2 lba 0')
        # v2's unknown A stays open: after B is read it may still land.
        v = self.dur(w(0, A, outcome='unknown', vol='v2'), w(0, B, vol='v2'), w(0, C), HKILL,
                     rd(0, B, vol='v2'), rd(0, A, vol='v2'), rd(0, C))
        self.assert_pass(v, lost=0)
        # The same on v1 itself is settled by the kill: a change.
        self.assert_fail(self.dur(w(0, A, outcome='unknown'), w(0, B), HKILL, rd(0, B), rd(0, A)), 'the value changed')

    def test_a_kill_naming_no_volume_reaches_every_volume_and_says_so(self):
        v = self.dur(w(0, A, vol='v2'), w(0, B, flush=False, vol='v2'), AKILL, rd(0, A, vol='v2'))
        self.assert_pass(v, lost=1)
        self.assertTrue(any('applied to every volume' in x for x in v['findings']), v)
        v = self.dur(w(0, A, vol='v2'), w(0, C, vol='v2'), AKILL, rd(0, A, vol='v2'))
        self.assert_fail(v, 'a kill naming no volume, applied to every volume')

    def test_only_master_kills_is_a_run_without_a_kill(self):
        v = self.dur(w(0, A), MKILL, rd(0, A))
        self.assert_fail(v, 'not exercised')

    # Review r1, change 2: a holder restarted with no recorded kill.
    def durh(self, *steps):
        """Like dur(); ('healthy', {volume: (pid, start)}) is a healthy
        observation carrying the holders' identities."""
        plain = [st for st in steps if st[0] != 'healthy']
        recs = synth(*plain)
        out, k = [], 0
        for st in steps:
            if st[0] == 'healthy':
                out.append({'seq': 0, 'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'volume': '', 'mono_ns': 0,
                            'result': {'healthy': True, 'down': [], 'not_serving': [],
                                       'holders': {v: {'pid': p, 'start': t} for v, (p, t) in st[1].items()}}})
            else:
                out += recs[k:k + 2]
                k += 2
        out.append(recs[-1])
        for i, r in enumerate(out, 1):
            r['mono_ns'] = i
        return hc.check(dump(renumber(out)))['DUR']

    def test_red_a_holder_restarted_with_no_recorded_kill_is_a_kill(self):
        h1, h2 = ('healthy', {'v1': (100, 's100')}), ('healthy', {'v1': (200, 's200')})
        # B unflushed; the holder's pid changes between two healthy records
        # with no kill: B may be lost (a PASS), and the finding says so.
        v = self.durh(w(0, A), h1, w(0, B, flush=False), h2, rd(0, A))
        self.assert_pass(v, lost=1)
        self.assertIn('holder of v1 restarted with no recorded kill (healthy seq 3 -> 6)', v['findings'])
        # Its settling applies too: A then B with no write between is a change.
        self.assert_fail(self.durh(w(0, A), h1, w(0, B, flush=False), h2, rd(0, A), rd(0, B)), 'restarted with no recorded kill')
        # The same start time with another pid, or the same pid with another
        # start time (a recycled pid), is a restart as well.
        for h in (('healthy', {'v1': (200, 's100')}), ('healthy', {'v1': (100, 's999')})):
            v = self.durh(w(0, A), h1, w(0, B, flush=False), h, rd(0, A))
            self.assertTrue(any('restarted with no recorded kill' in x for x in v['findings']), v)

    def test_red_the_same_holder_or_a_recorded_kill_is_no_silent_restart(self):
        h1 = ('healthy', {'v1': (100, 's100')})
        # Same holder: nothing restarted, B must read back.
        v = self.durh(w(0, A), h1, w(0, B, flush=False), h1, rd(0, A))
        self.assert_fail(v, 'not one of')
        self.assertFalse(any('restarted' in x for x in v['findings']), v)
        # A recorded kill and restart of v1 explain the new pid: no finding.
        restart = ('restart', '', {'process': 'blockvolume:0', 'volume': 'v1'}, 'ok', {})
        v = self.durh(w(0, A), h1, w(0, B, flush=False), HKILL, restart, ('healthy', {'v1': (200, 's200')}), rd(0, A))
        self.assert_pass(v, lost=1)
        self.assertFalse(any('restarted with no recorded kill' in x for x in v['findings']), v)
        # A kill of v2 does not explain a new holder of v1.
        k2 = ('kill', '', {'process': 'blockvolume:1', 'volume': 'v2', 'pid': 7, 'signal': 'KILL'}, 'ok', {})
        v = self.durh(w(0, A), h1, w(0, B, flush=False), k2, ('healthy', {'v1': (200, 's200')}), rd(0, A))
        self.assertTrue(any('holder of v1 restarted with no recorded kill' in x for x in v['findings']), v)

    # Review r1, change 3: the scope is stated.
    def test_the_scope_is_stated_on_pass(self):
        v = self.dur(w(0, A), w(0, B, flush=False), HKILL, rd(0, A))
        self.assert_pass(v, lost=1)
        self.assertIn("scope: same holder, same store, one replica (M2); replicated volumes are M3's and not judged here", v['findings'])
        self.assertIn('one replica', hc.dur.__doc__)


def fill(chunks, rnd='r1', outcome='ok', vol='v1', stride=1024, block_bytes=4096):
    """A fill step as the block pack records it: one operation writing the
    round tag at lba k*stride for k in 0..chunks-1, nothing else."""
    args = {'round': rnd, 'chunks': chunks, 'lba_stride': stride, 'block_bytes': block_bytes,
            'content': 'the tag %s|%s|<lba>| repeated to %d bytes at lba = k*lba_stride for k in 0..chunks-1' % (vol, rnd, block_bytes)}
    return ('fill', vol, args, outcome, {})


def tag(lba, rnd='r1', vol='v1', block_bytes=4096):
    """The sha256 of the block a fill writes at lba, computed here from the content rule."""
    import hashlib
    t = ('%s|%s|%d|' % (vol, rnd, lba)).encode()
    return hashlib.sha256((t * (block_bytes // len(t) + 1))[:block_bytes]).hexdigest()


class Fill(unittest.TestCase):
    """C1 and DUR take an ok fill as acknowledged, flushed writes of its round
    tag at lba k*stride (the fill fsyncs once and is ok only after it), an
    unknown fill as maybe-written per block, a refused one as nothing written."""

    def check(self, *steps):
        return hc.check(dump(synth(*steps)))

    def test_the_tag_hash_is_the_recorded_content_rule(self):
        # The values a real run read back after an ok fill of v001 round r1.
        self.assertEqual(tag(0, vol='v001'), '3c777c20c960dd2d467c874003e2e13c2b0b7226912621b10585930967d6df3e')
        self.assertEqual(tag(1024, vol='v001'), 'ad52e5d138358464ab2a15956a90dbd541aa57092b72918fed1873a50f7ee634')

    def test_an_ok_fill_read_back_passes_c1(self):
        v = self.check(fill(2, vol='v001'), rd(0, tag(0, vol='v001'), vol='v001'), rd(1024, tag(1024, vol='v001'), vol='v001'))
        self.assertEqual(v['C1']['verdict'], 'PASS', v['C1'])

    def test_an_ok_fill_uses_the_recorded_stride_and_block_size(self):
        v = self.check(fill(3, stride=8, block_bytes=512), *[rd(k * 8, tag(k * 8, block_bytes=512)) for k in range(3)])
        self.assertEqual(v['C1']['verdict'], 'PASS', v['C1'])

    def test_an_ok_fill_read_back_after_a_kill_passes_dur(self):
        v = self.check(fill(2), HKILL, rd(0, tag(0)), rd(1024, tag(1024)))
        self.assertEqual(v['DUR']['verdict'], 'PASS', v['DUR'])
        self.assertEqual(v['C1']['verdict'], 'PASS', v['C1'])

    def test_an_ok_fill_replaces_an_earlier_write(self):
        v = self.check(w(0, A), fill(1), rd(0, tag(0)))
        self.assertEqual(v['C1']['verdict'], 'PASS', v['C1'])

    def test_an_unknown_fill_may_or_may_not_have_written_each_block(self):
        for got in (hc.ZERO, tag(0)):
            v = self.check(fill(2, outcome='unknown'), rd(0, got), rd(1024, hc.ZERO))
            self.assertEqual(v['C1']['verdict'], 'PASS', (got, v['C1']))
            v = self.check(fill(2, outcome='unknown'), HKILL, rd(0, got), rd(1024, tag(1024)))
            self.assertEqual(v['DUR']['verdict'], 'PASS', (got, v['DUR']))
        v = self.check(w(0, A), fill(1, outcome='unknown'), rd(0, A))
        self.assertEqual(v['C1']['verdict'], 'PASS', v['C1'])

    # Red controls: the seeded defects C1 and DUR must still catch.
    def test_red_a_wrong_value_after_an_ok_fill_fails(self):
        v = self.check(fill(2), rd(0, JUNK), rd(1024, tag(1024)))
        self.assertEqual(v['C1']['verdict'], 'FAIL', v['C1'])
        self.assertTrue(any('lba 0' in x and 'not one of' in x for x in v['C1']['findings']), v['C1'])
        v = self.check(fill(2), HKILL, rd(0, tag(0)), rd(1024, JUNK))
        self.assertEqual(v['DUR']['verdict'], 'FAIL', v['DUR'])

    def test_red_another_rounds_tag_after_an_ok_fill_fails(self):
        v = self.check(fill(1, rnd='r2'), rd(0, tag(0, rnd='r1')))
        self.assertEqual(v['C1']['verdict'], 'FAIL', v['C1'])

    def test_red_the_old_value_after_an_ok_fill_fails(self):
        v = self.check(w(0, A), fill(1), rd(0, A))
        self.assertEqual(v['C1']['verdict'], 'FAIL', v['C1'])

    def test_red_an_ok_fill_is_flushed_so_zero_after_a_kill_fails_dur(self):
        v = self.check(fill(1), HKILL, rd(0, hc.ZERO))
        self.assertEqual(v['DUR']['verdict'], 'FAIL', v['DUR'])
        self.assertTrue(any('ZERO although a durable write exists' in x for x in v['DUR']['findings']), v['DUR'])

    def test_red_an_unknown_fill_allows_no_third_value(self):
        v = self.check(fill(1, outcome='unknown'), rd(0, JUNK))
        self.assertEqual(v['C1']['verdict'], 'FAIL', v['C1'])
        v = self.check(fill(1, outcome='unknown'), HKILL, rd(0, JUNK))
        self.assertEqual(v['DUR']['verdict'], 'FAIL', v['DUR'])

    def test_red_a_refused_fill_writes_nothing(self):
        v = self.check(w(5, A), fill(1, outcome='refused'), rd(5, A), rd(0, tag(0)))
        self.assertEqual(v['C1']['verdict'], 'FAIL', v['C1'])
        v = self.check(w(5, A), fill(1, outcome='refused'), rd(5, A), rd(0, hc.ZERO))
        self.assertEqual(v['C1']['verdict'], 'PASS', v['C1'])
        v = self.check(w(5, A), fill(1, outcome='refused'), HKILL, rd(5, A), rd(0, tag(0)))
        self.assertEqual(v['DUR']['verdict'], 'FAIL', v['DUR'])
        self.assertTrue(any('lba 0' in x and 'not one of' in x for x in v['DUR']['findings']), v['DUR'])

    def test_red_a_filled_block_never_read_afterwards_fails_c1(self):
        v = self.check(fill(2), rd(0, tag(0)))
        self.assertEqual(v['C1']['verdict'], 'FAIL', v['C1'])
        self.assertTrue(any('written, never read afterwards: 1 (v1 lba 1024)' in x for x in v['C1']['findings']), v['C1'])

def m2(*steps):
    """A one-at-a-time history with healthy points: ('healthy', bool) is a
    healthy observation, ('obs', volume, result) a volume observation, any
    other step (verb, volume, args, outcome, result) an invoke and its
    complete. Closed by the end record."""
    recs = []
    for st in steps:
        n = len(recs)
        if st[0] == 'healthy':
            recs.append({'seq': n + 1, 'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'volume': '', 'mono_ns': n + 1,
                         'result': {'healthy': st[1], 'down': [] if st[1] else ['blockvolume:0'], 'not_serving': []}})
        elif st[0] == 'obs':
            recs.append({'seq': n + 1, 'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': st[1], 'mono_ns': n + 1, 'result': st[2]})
        elif st[0] == 'settled':   # ('settled', volume, state)
            recs.append({'seq': n + 1, 'kind': 'observe', 'client': 'runner', 'verb': 'settled', 'volume': st[1], 'mono_ns': n + 1,
                         'result': {'volume': st[1], 'state': st[2], 'evidence': 'status and listing'}})
        else:
            verb, vol, args, outcome, result = st
            recs.append({'seq': n + 1, 'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args, 'mono_ns': n + 1})
            recs.append({'seq': n + 2, 'kind': 'complete', 'of': n + 1, 'op': 'X.Y', 'verb': verb, 'volume': vol, 'mono_ns': n + 2, 'outcome': outcome, 'result': result})
    recs.append({'seq': len(recs) + 1, 'kind': 'end', 'mono_ns': len(recs) + 1})
    return recs


def live(files=('HEAD', 'VOLUME'), holder='a-v1/r1', epoch=1, state=''):
    return {'head': {'gen': 3, 'epoch': epoch, 'holder': holder, 'state': state}, 'files': list(files)}


ROOT1, ROOT2 = 'root/' + '1' * 64, 'root/' + '2' * 64
KILL = ('kill', '', {'process': 'blockvolume:0', 'pid': 42, 'signal': 'KILL'}, 'ok', {})
VNF = {'exit': 1, 'code': 'volume_not_found'}   # ops chunk show: no such volume (typed)
RESTART = ('restart', '', {'process': 'blockvolume:0'}, 'ok', {})
MOVE = {'from': 'a-v1', 'to': 'b-v1', 'epoch': 1, 'request': 'v1-move-1'}


class HeadCounters(unittest.TestCase):
    """C5's rule (b), the architect's ruling on #201: a HEAD generation change
    of D across a refusal is explained only when the same holder process's
    acknowledged HEAD-write counters (the observation's holder field, from
    /status/durable) moved by exactly D, only in the holder's background
    causes (clean-begin, clean-end, snapshot-retire), and its unknown-outcome
    counters did not move; anything else is UNKNOWN, named."""

    def c5(self, before, after, gen=(7, 9), verb='delete'):
        steps = BASE + (('obs', 'v1', gen[0], FILES, dict(WS, holder=before)), (verb, 'v1', NEG, 'refused'),
                        ('obs', 'v1', gen[1], FILES, dict(WS, holder=after)))
        return hc.check(dump(history(*steps)))['C5']

    @staticmethod
    def holder(pid='p1', unknown=None, **writes):
        return {'process_id': pid, 'head_writes': {k.replace('_', '-'): n for k, n in writes.items()},
                'unknown_outcome': unknown or {}, 'last_pass': None, 'passes_ok': 0}

    # Tightened in review round 4: the counters are a NECESSARY condition only. The holder applies a HEAD
    # write before it counts its acknowledgement (seaweed-block core/frontend/chunkstore/layout_store.go:
    # 117-130, layout_head_counts.go:44-60), so a count equal to the rise cannot tell the holder's writes
    # from a write applied before the earlier HEAD read and counted later plus another writer's: counted
    # >= rise is noted "consistent with the holder" and stays UNKNOWN with one stable cause phrase.
    NOT_BOUND = 'not bound: the product does not bind a HEAD generation to its writer'

    def consistent(self, v, n, counted):
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('consistent with the holder (%d counted HEAD writes: %s)' % (n, counted) in x and self.NOT_BOUND in x
                            for x in v['findings']), v)

    def test_clean_begin_and_end_each_once_are_consistent_not_credited(self):
        v = self.c5(self.holder(claim=1), self.holder(claim=1, clean_begin=1, clean_end=1))
        self.consistent(v, 2, 'clean-begin +1, clean-end +1')

    def test_the_fault_run_shape_eight_counted_for_eight_is_unknown(self):
        # the rc.2 fault night's run 3, seq 865: a refused delete between two observations, HEAD +8, the
        # holder counting a maintenance pass's clean-begin +4 and clean-end +4
        v = self.c5(self.holder(clean_begin=5, clean_end=5), self.holder(clean_begin=9, clean_end=9), gen=(20, 28))
        self.consistent(v, 8, 'clean-begin +4, clean-end +4')

    def test_a_retention_retire_is_consistent_not_credited(self):
        v = self.c5(self.holder(), self.holder(snapshot_retire=1), gen=(7, 8))
        self.consistent(v, 1, 'snapshot-retire +1')

    def test_red_two_steps_with_one_counted_and_nothing_else_on_the_volume_is_a_violation(self):
        v = self.c5(self.holder(), self.holder(clean_begin=1))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('a VIOLATION: the holder process p1 counted 1 HEAD write(s) (clean-begin +1) for a generation change of 2', v['findings'][0])

    def test_red_two_steps_zero_counted_no_other_operation_is_a_violation(self):
        v = self.c5(self.holder(), self.holder())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('another writer wrote HEAD, and the refused operation is the only operation on the volume between them', v['findings'][0])

    def test_fewer_counted_with_another_operation_between_is_unknown(self):
        steps = BASE + (('obs', 'v1', 7, FILES, dict(WS, holder=self.holder())), ('write', 'v1', {}, 'refused'),
                        ('delete', 'v1', NEG, 'refused'), ('obs', 'v1', 9, FILES, dict(WS, holder=self.holder())))
        v = hc.check(dump(history(*steps)))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('another operation on the volume ran between them' in x for x in v['findings']), v)

    def test_a_total_greater_than_the_change_is_unknown(self):
        v = self.c5(self.holder(), self.holder(clean_begin=2, clean_end=1))
        self.consistent(v, 3, 'clean-begin +2, clean-end +1')

    def snap(self, cls, retire, after_names=()):
        snaps = {'s1': {'Meta': {'Class': cls}}, 's2': {'Meta': {'Class': 'scheduled'}}}
        before = dict(WS, holder=self.holder(), snapshots=['s1', 's2'], head_diag={'snapshots': snaps})
        after = dict(WS, holder=self.holder(snapshot_retire=retire) if retire else self.holder(), snapshots=list(after_names) or ['s2'])
        steps = BASE + (('obs', 'v1', 7, FILES, before), ('delete', 'v1', NEG, 'refused'), ('obs', 'v1', 8, FILES, after))
        return hc.check(dump(history(*steps)))['C5']

    def test_a_scheduled_snapshot_retired_and_counted_is_consistent_not_credited(self):
        v = self.snap('scheduled', 1)
        self.consistent(v, 1, 'snapshot-retire +1')
        self.assertTrue(any('snapshot(s) s1 removed' in x for x in v['findings']), v)

    def test_red_an_operator_snapshot_removed_is_a_violation(self):
        for cls in ('', 'semantic', 'pinned'):
            v = self.snap(cls, 1)
            self.assertEqual(v['verdict'], 'FAIL', (cls, v))
            self.assertIn("a VIOLATION: removed snapshot(s) not of the scheduled class (s1 class %r)" % cls, v['findings'][0])

    def test_a_retention_policy_set_makes_an_operator_removal_unknown(self):
        # the volume's RETENTION entry in the listing: retention may retire any class
        policy = FILES + ['RETENTION']
        snaps = {'s1': {'Meta': {'Class': 'semantic'}}, 's2': {'Meta': {'Class': 'scheduled'}}}
        before = dict(WS, holder=self.holder(), snapshots=['s1', 's2'], head_diag={'snapshots': snaps})
        after = dict(WS, holder=self.holder(snapshot_retire=1), snapshots=['s2'])
        steps = BASE + (('obs', 'v1', 7, policy, before), ('delete', 'v1', NEG, 'refused'), ('obs', 'v1', 8, policy, after))
        v = hc.check(dump(history(*steps)))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn("retention policy set: removal of a 'semantic' snapshot not judged", v['findings'][0])
        # the same with no RETENTION entry: a violation, unchanged
        steps = BASE + (('obs', 'v1', 7, FILES, before), ('delete', 'v1', NEG, 'refused'), ('obs', 'v1', 8, FILES, after))
        v = hc.check(dump(history(*steps)))['C5']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('a VIOLATION: removed snapshot(s) not of the scheduled class', v['findings'][0])

    def test_red_a_scheduled_snapshot_removed_and_not_counted_is_a_violation(self):
        v = self.snap('scheduled', 0)
        self.assertEqual(v['verdict'], 'FAIL', v)

    def test_a_removed_snapshot_missing_from_the_classes_is_unknown(self):
        # head_diag present, but the removed name not in it (or without a
        # Class): missing evidence, not a violation
        for snaps in ({'s2': {'Meta': {'Class': 'scheduled'}}},
                      {'s1': {'Meta': {}}, 's2': {'Meta': {'Class': 'scheduled'}}},
                      {'s1': None, 's2': {'Meta': {'Class': 'scheduled'}}}):
            before = dict(WS, holder=self.holder(), snapshots=['s1', 's2'], head_diag={'snapshots': snaps})
            after = dict(WS, holder=self.holder(snapshot_retire=1), snapshots=['s2'])
            steps = BASE + (('obs', 'v1', 7, FILES, before), ('delete', 'v1', NEG, 'refused'), ('obs', 'v1', 8, FILES, after))
            v = hc.check(dump(history(*steps)))['C5']
            self.assertEqual(v['verdict'], 'UNKNOWN', (snaps, v))
            self.assertIn('records no class of s1', v['findings'][0])
        # Class "" is a known class: still a violation with no retention policy
        v = self.snap('', 1)
        self.assertEqual(v['verdict'], 'FAIL', v)

    def test_a_removal_without_the_classes_recorded_is_unknown(self):
        before = dict(WS, holder=self.holder(), snapshots=['s1', 's2'])
        after = dict(WS, holder=self.holder(snapshot_retire=1), snapshots=['s2'])
        steps = BASE + (('obs', 'v1', 7, FILES, before), ('delete', 'v1', NEG, 'refused'), ('obs', 'v1', 8, FILES, after))
        v = hc.check(dump(history(*steps)))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('records no snapshot classes', v['findings'][0])

    def test_red_a_delete_marking_count_does_not_explain(self):
        v = self.c5(self.holder(), self.holder(delete_marking=1), gen=(7, 8))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('causes other than the holder\'s background moved (delete-marking +1)', v['findings'][0])

    def test_red_a_shortfall_with_another_cause_is_unknown_not_a_violation(self):
        # causes are checked before the total: D=2, snapshot-delete +1, nothing else ran
        v = self.c5(self.holder(), self.holder(snapshot_delete=1))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn("causes other than the holder's background moved (snapshot-delete +1)", v['findings'][0])

    def test_red_counters_that_are_not_non_negative_integers_are_unknown(self):
        for bad in (1.5, '2', True, None, -1):
            before = dict(self.holder(), head_writes={'clean-begin': 0})
            after = dict(self.holder(), head_writes={'clean-begin': bad, 'clean-end': 1})
            v = self.c5(before, after)
            self.assertEqual(v['verdict'], 'UNKNOWN', (bad, v))
            self.assertIn('are not non-negative integers', v['findings'][0], (bad, v))
        # in the earlier observation too
        v = self.c5(dict(self.holder(), head_writes={'clean-begin': 0.5}), self.holder(clean_begin=1, clean_end=1))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_red_an_operator_snapshot_delete_does_not_explain(self):
        v = self.c5(self.holder(), self.holder(snapshot_delete=1), gen=(7, 8))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_red_counters_missing_another_process_or_an_unknown_outcome(self):
        for before, after, why in (
                (None, self.holder(clean_begin=2), 'counters are not recorded'),
                (self.holder(), dict(self.holder(clean_begin=2), head_writes=None), 'head_writes counters are missing'),
                (self.holder(pid=''), self.holder(pid='', clean_begin=2), 'process identity is not recorded'),
                (self.holder(pid='p1'), self.holder(pid='p2', clean_begin=2), 'another holder process (p1, then p2)'),
                (self.holder(), self.holder(clean_begin=2, unknown={'commit': 1}), 'unknown-outcome HEAD writes moved (commit)'),
                (self.holder(clean_begin=3), self.holder(clean_begin=1), 'a counter went down')):
            v = self.c5(before, after)
            self.assertEqual(v['verdict'], 'UNKNOWN', (why, v))
            self.assertIn(why, v['findings'][0], v)

    def test_a_head_that_moved_beyond_its_generation_still_fails(self):
        steps = BASE + (('obs', 'v1', 7, FILES, dict(WS, holder=self.holder())), ('delete', 'v1', NEG, 'refused'),
                        ('obs', 'v1', 9, FILES, dict(WS, holder=self.holder(clean_begin=1, clean_end=1))))
        recs = history(*steps)
        recs[-2]['result']['head']['epoch'] = 2
        v = hc.check(dump(recs))['C5']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('its head changed', v['findings'][0])


class RestoreReplay(unittest.TestCase):
    """The architect's ruling on #201: a restore refused with the
    foreign-source code (outcomes.json restore_source_not_own, product #710;
    the result's typed code, never the detail's text) is a refusal only the
    first time; after an earlier attempt of the same target answered
    unknown (Unavailable among them) or never completed, the refusal removes
    that attempt's record, so every checker reads it as unknown and places
    it by the observation (product_block.replay_refusals)."""
    TEXT = 'restore_source_not_own: rpc error: code = FailedPrecondition desc = restore target: layout: snapshot names another volume\'s chunks: "v10-s1"'
    # the target's show at the pin: the typed volume_not_found (the message is not read)
    NONE = {'show_error': {'exit': 1, 'code': 'volume_not_found',
                           'message': 'resolve --volume "v2" at the master: rpc error: code = NotFound desc = volume not found'},
            'dirs': [], 'workspace': {'exit': 1, 'text': [''], 'stderr': ['workspace show: workspace show: workspace move requires an existing RF1 volume']}}
    RESTORE = {'source': 'v1', 'snapshot': 's1', 'expect': 'refused'}

    def check(self, earlier=None, target='v2', text=None, code='restore_source_not_own'):
        steps = list(BASE)
        if earlier:
            steps += [('obs', 'v2', 4, None), ('restore', earlier[0], self.RESTORE, earlier[1])]
        steps += [('obs', 'v2', 4, None), ('restore', target, self.RESTORE, 'refused'), ('obs', 'v2', 4, None)]
        recs = history(*steps)
        for r in recs:
            if r['kind'] == 'observe' and r['volume'] == 'v2':
                r['result'] = dict(self.NONE)
            if r['kind'] == 'complete' and r['verb'] == 'restore':
                r['result'] = ({'detail': text or self.TEXT, 'code': code} if r['outcome'] == 'refused'
                               else {'detail': 'remote_unavailable: create volume: created, store not ready; retry', 'code': 'remote_unavailable'})
        return hc.check(dump(recs))

    def test_a_first_refusal_of_a_target_is_judged_a_refusal(self):
        v = self.check()
        self.assertEqual(v['C5']['verdict'], 'PASS', v['C5'])
        self.assertIn('limit ordinary restore: 1 of 1 refusal(s) judged', v['C5']['findings'])
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])

    def test_red_the_replay_after_an_unknown_attempt_is_not_judged_a_refusal(self):
        v = self.check(earlier=('v2', 'unknown'))
        self.assertEqual(v['C5']['verdict'], 'UNKNOWN', v['C5'])
        self.assertIn('limit ordinary restore: 1 of 1 refusal(s) judged', v['C5']['findings'])
        self.assertTrue(any(x.startswith('negative not refused: seq 7 restore v2') for x in v['C5']['findings']), v['C5'])
        # read as unknown and placed by the observation, with the earlier attempt
        self.assertEqual(v['C6']['verdict'], 'PASS', v['C6'])
        self.assertIn('unknowns resolved: 2', v['C6']['findings'])
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])

    def test_a_refusal_after_an_earlier_refusal_or_another_target_stays_a_refusal(self):
        for earlier in (('v2', 'refused'), ('v3', 'unknown')):
            v = self.check(earlier=earlier)
            self.assertEqual(v['C5']['verdict'], 'UNKNOWN' if earlier[1] == 'unknown' else 'PASS', (earlier, v['C5']))
            self.assertTrue(any('refusal(s) judged' in x for x in v['C5']['findings']), (earlier, v['C5']))

    def test_another_refusal_text_after_an_unknown_attempt_is_not_reread(self):
        v = self.check(earlier=('v2', 'unknown'), text='not_admitted: rpc error: code = FailedPrecondition desc = something else', code='not_admitted')
        self.assertTrue(any('refusal(s) judged' in x for x in v['C5']['findings']), v['C5'])

    def test_red_the_foreign_source_text_without_its_code_is_not_reread(self):
        # The text alone (the generic not_admitted the product answered before
        # its typed code, or a record without a code) is never matched.
        for code in ('not_admitted', None):
            v = self.check(earlier=('v2', 'unknown'), code=code)
            self.assertTrue(any('refusal(s) judged' in x for x in v['C5']['findings']), (code, v['C5']))


class C6(unittest.TestCase):
    def c6(self, *steps):
        return hc.check(dump(m2(*steps)))['C6']

    def assert_c6(self, want, *steps, contains=None):
        v = self.c6(*steps)
        self.assertEqual(v['verdict'], want, v)
        if contains:
            self.assertTrue(any(contains in x for x in v['findings']), v)
        return v

    # writes
    def test_an_unknown_write_read_back_either_way_after_a_healthy_point_passes(self):
        for got in (A, hc.ZERO):
            self.assert_c6('PASS', ('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                           ('read', 'v1', {'lba': 0}, 'ok', {'sha256': got}))

    def test_red_an_unknown_write_reading_a_third_value(self):
        self.assert_c6('FAIL', ('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}), ('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}),
                       KILL, RESTART, ('healthy', True), ('read', 'v1', {'lba': 0}, 'ok', {'sha256': hc.ZERO}), contains='third state')

    def test_red_an_unknown_write_read_only_before_the_healthy_point(self):
        self.assert_c6('FAIL', ('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}), KILL,
                       ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A}), RESTART, ('healthy', True), contains='not resolved')

    def test_red_an_unknown_write_overwritten_before_its_read(self):
        self.assert_c6('FAIL', ('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                       ('write', 'v1', {'lba': 0, 'sha256': T}, 'ok', {}), ('read', 'v1', {'lba': 0}, 'ok', {'sha256': T}),
                       contains='changed the block')

    def test_an_unknown_write_without_a_fault_is_resolved_at_the_end(self):
        self.assert_c6('PASS', ('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}), ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A}))
        self.assert_c6('FAIL', ('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}), contains='no ok read')

    # snapshots
    def test_an_unknown_snapshot_placed_by_its_roots_passes(self):
        for after in ([ROOT1, ROOT2], [ROOT1]):
            self.assert_c6('PASS', ('obs', 'v1', live(['HEAD', 'VOLUME', ROOT1])), ('snapshot', 'v1', {'name': 's1'}, 'unknown', {}),
                           KILL, RESTART, ('healthy', True), ('obs', 'v1', live(['HEAD', 'VOLUME'] + after)))

    def test_red_an_unknown_snapshot_that_lost_a_root(self):
        self.assert_c6('FAIL', ('obs', 'v1', live(['HEAD', 'VOLUME', ROOT1])), ('snapshot', 'v1', {'name': 's1'}, 'unknown', {}),
                       KILL, RESTART, ('healthy', True), ('obs', 'v1', live(['HEAD', 'VOLUME', ROOT2])), contains='root objects lost')

    def test_red_an_unknown_snapshot_without_an_observation_before_it(self):
        self.assert_c6('FAIL', ('snapshot', 'v1', {'name': 's1'}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                       ('obs', 'v1', live(['HEAD', 'VOLUME', ROOT1])), contains='no clean observation')

    def test_the_root_rule_is_named_when_it_judged(self):
        v = self.assert_c6('PASS', ('obs', 'v1', live(['HEAD', 'VOLUME', ROOT1])), ('snapshot', 'v1', {'name': 's1'}, 'unknown', {}),
                           KILL, RESTART, ('healthy', True), ('obs', 'v1', live(['HEAD', 'VOLUME', ROOT1, ROOT2])))
        self.assertTrue(any('placed took effect: by root objects' in x for x in v['findings']), v)

    def snap(self, before, after, roots_after):
        return self.c6(('obs', 'v1', dict(live(['HEAD', 'VOLUME', ROOT1]), snapshots=before)), ('snapshot', 'v1', {'name': 's1'}, 'unknown', {}),
                       KILL, RESTART, ('healthy', True), ('obs', 'v1', dict(live(['HEAD', 'VOLUME'] + roots_after), snapshots=after)))

    def test_an_unknown_snapshot_placed_by_its_name_passes(self):
        for after in (['s0', 's1'], ['s0']):
            v = self.snap(['s0'], after, [ROOT1, ROOT2])
            self.assertEqual(v['verdict'], 'PASS', v)
            self.assertTrue(any('by snapshot names' in x for x in v['findings']), v)

    def test_red_names_judge_over_roots(self):
        # A new root but the name absent: by names it did not take effect;
        # no new root but the name present: by names it took effect. The
        # notes prove the names decided, not the roots.
        v = self.snap([], [], [ROOT1, ROOT2])
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any("placed did not: by snapshot names: 's1' absent" in x for x in v['findings']), v)
        v = self.snap([], ['s1'], [ROOT1])
        self.assertTrue(any("placed took effect: by snapshot names: 's1' present" in x for x in v['findings']), v)
        # a root lost, which the root rule fails, is not what names judge
        self.assertEqual(self.snap([], ['s1'], [ROOT2])['verdict'], 'PASS')

    def test_red_an_unknown_snapshot_that_lost_another_name(self):
        v = self.snap(['s0'], ['s1'], [ROOT1, ROOT2])
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('other snapshots lost: s0', v['findings'][0])

    def test_red_snapshot_names_in_one_observation_only_or_already_present(self):
        recs = m2(('obs', 'v1', live(['HEAD', 'VOLUME', ROOT1])), ('snapshot', 'v1', {'name': 's1'}, 'unknown', {}),
                  KILL, RESTART, ('healthy', True), ('obs', 'v1', dict(live(['HEAD', 'VOLUME', ROOT1, ROOT2]), snapshots=['s1'])))
        v = hc.check(dump(recs))['C6']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('recorded by one observation only', v['findings'][0])
        v = self.snap(['s1'], ['s1'], [ROOT1, ROOT2])
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('already present before it', v['findings'][0])

    # deletes
    def test_an_unknown_delete_placed_by_status_and_listing_passes(self):
        # a delete is placed by its observation alone: no settled record
        for after in (live(['HEAD', 'VOLUME'], state='deleted'), live(['HEAD', 'VOLUME', ROOT1])):
            v = self.assert_c6('PASS', ('delete', 'v1', {'request': 'd1'}, 'unknown', {}), KILL, RESTART, ('healthy', True), ('obs', 'v1', after))
            self.assertIn('unknowns resolved: 1', v['findings'])

    def test_red_an_unknown_delete_stuck_half_way(self):
        for after, why in ((live(['HEAD', 'VOLUME'], state='deleting'), 'state deleting'),
                           (live(['HEAD', 'VOLUME', ROOT1], state='deleted'), 'deleted but'),
                           ({'show_error': {'exit': 1, 'code': 'volume_not_found'}}, 'absent instead')):
            self.assert_c6('FAIL', ('delete', 'v1', {'request': 'd1'}, 'unknown', {}), KILL, RESTART, ('healthy', True), ('obs', 'v1', after),
                           contains=why)

    def test_red_an_unknown_delete_never_observed(self):
        self.assert_c6('FAIL', ('delete', 'v1', {'request': 'd1'}, 'unknown', {}), ('obs', 'v1', live(state='deleted')), KILL, RESTART,
                       ('healthy', True), contains='no observation of v1 after healthy point')

    # moves
    def test_an_unknown_move_placed_by_holder_and_epoch_passes(self):
        for after in (live(holder='b-v1/r1', epoch=2), live(holder='a-v1/r1', epoch=1)):
            self.assert_c6('PASS', ('move', 'v1', MOVE, 'unknown', {}), KILL, RESTART, ('healthy', True), ('settled', 'v1', 'not_held'), ('obs', 'v1', after))

    def test_red_an_unknown_move_in_a_third_state(self):
        for after in (live(holder='b-v1/r1', epoch=1), live(holder='a-v1/r1', epoch=2)):
            self.assert_c6('FAIL', ('move', 'v1', MOVE, 'unknown', {}), KILL, RESTART, ('healthy', True), ('settled', 'v1', 'not_held'),
                           ('obs', 'v1', after), contains='third state')

    # settled (lifecycle unknowns)
    def timed_settle(self, op, kill_at, op_end_at, settle_at):
        """An unknown lifecycle op; times in seconds on mono_ns: a holder kill
        of v1 completing at kill_at (None: no kill), the op completing at
        op_end_at, a settled record of v1 at settle_at (None: none)."""
        steps = []
        if kill_at is not None:
            steps.append(('kill', '', {'process': 'blockvolume:0', 'volume': 'v1', 'pid': 42, 'signal': 'KILL'}, 'ok', {}))
        steps.append(op)
        if kill_at is not None:
            steps.append(RESTART)
        steps.append(('healthy', True))
        if settle_at is not None:
            steps.append(('settled', 'v1', 'not_held'))
        recs = m2(*steps)
        s, base = 10**9, 1000 * 10**9   # t = 0 is `base` on the clock
        times = {}
        if kill_at is not None:
            times[recs[1]['seq']] = base + kill_at * s
        op_c = next(r for r in recs if r['kind'] == 'complete' and r['verb'] == op[0])
        times[op_c['seq']] = base + op_end_at * s
        if settle_at is not None:
            times[next(r for r in recs if r.get('verb') == 'settled')['seq']] = base + settle_at * s
        clock = 0
        for r in recs:   # the named moments; every other record 1 ns after its predecessor
            clock = times.get(r['seq'], clock + 1)
            r['mono_ns'] = clock
        return hc.check(dump(recs))['C6']

    STOP = ('stop', 'v1', {}, 'unknown', {})

    def test_red_a_third_state_entry_fails(self):
        recs = m2(KILL, RESTART, ('healthy', True))
        recs[4]['result']['third_state'] = [{'volume': 'v2', 'why': 'holder alive but not serving'}]
        v = hc.check(dump(recs))['C6']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('third state: v2 at healthy seq 5: holder alive but not serving', v['findings'][0])

    def test_red_an_unknown_stop_never_settled(self):
        v = self.timed_settle(self.STOP, None, 1, None)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('unsettled: seq 1 stop v1: never settled within the deadline 95.000 s after its end = the end + 65 s + 30 s (no kill)', v['findings'][0])

    def test_red_an_unknown_stop_settled_after_the_deadline(self):
        # no kill: deadline = end + 65 + 30 = 96 s
        v = self.timed_settle(self.STOP, None, 1, 97)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('settled only at seq 4, 96.000 s after its end, past the deadline 95.000 s', v['findings'][0])
        # with a kill at 0 and the op ending at 80: deadline max(65, 80) + 30 = 110 s
        v = self.timed_settle(self.STOP, 0, 80, 111)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('past the deadline 30.000 s = max(kill seq 1 + 65 s, the end) + 30 s', v['findings'][0])

    def test_an_unknown_stop_settled_in_time_passes_and_is_counted(self):
        for kill_at, end, settle in ((None, 1, 95), (0, 80, 109), (0, 10, 95)):
            v = self.timed_settle(self.STOP, kill_at, end, settle)
            self.assertEqual(v['verdict'], 'PASS', (kill_at, end, settle, v))
            self.assertIn('unknowns resolved: 1', v['findings'])

    def test_a_settled_record_of_another_volume_resolves_nothing(self):
        recs = m2(self.STOP, ('healthy', True), ('settled', 'v2', 'not_held'))
        v = hc.check(dump(recs))['C6']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('never settled', v['findings'][0])

    def test_red_an_unknown_move_and_a_later_move_before_the_observation(self):
        self.assert_c6('FAIL', ('move', 'v1', MOVE, 'unknown', {}), KILL, RESTART, ('healthy', True),
                       ('move', 'v1', dict(MOVE, epoch=2), 'ok', {}), ('obs', 'v1', live(holder='b-v1/r1', epoch=3)), contains='changed v1')

    # restores
    def test_an_unknown_restore_placed_by_the_target_passes(self):
        for after in (live(holder='a-v2/r1'), {'show_error': VNF, 'dirs': []}):
            self.assert_c6('PASS', ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                           ('obs', 'v2', after))

    # At the pin `ops chunk show` answers the typed volume_not_found (exit 1)
    # both for a name the master has no record of (cmd/sw-block/chunk_b.go
    # :143-146) and for an absent HEAD of a name it knows (:361): the checker judges
    # on that code only, never on a message text, and where the two cases
    # would place the restore differently it does not place it.
    NO_V2 = {'exit': 2, 'code': 'bad_request',
             'message': 'resolve --volume "v2" at the master: rpc error: code = NotFound desc = volume not found'}

    def test_volume_not_found_and_no_directory_of_the_name_did_not_take_effect(self):
        for files in (None, []):
            obs = dict({'show_error': VNF, 'dirs': []}, **({} if files is None else {'files': files}))
            v = self.assert_c6('PASS', ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                               ('obs', 'v2', obs))
            self.assertIn('unknowns resolved: 1', v['findings'])

    def test_red_the_old_text_form_is_not_read(self):
        # bad_request with the master's NotFound message: the text is never
        # read, so it places nothing (the product answers volume_not_found).
        self.assert_c6('FAIL', ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                       ('obs', 'v2', {'show_error': self.NO_V2, 'dirs': []}), contains='no status')

    def test_red_a_bad_request_for_another_reason_does_not_resolve(self):
        for se, why in ((dict(self.NO_V2, message='--chunk-filer is required'), 'another bad request'),
                        (dict(self.NO_V2, message='resolve --volume "v2" at the master: rpc error: code = Unavailable desc = connection refused'), 'the master did not answer'),
                        ({'exit': 2, 'code': 'bad_request'}, 'no message recorded (histories before it was)'),
                        (dict(self.NO_V2, code='internal'), 'the text under another code')):
            self.assert_c6('FAIL', ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                           ('obs', 'v2', {'show_error': se, 'dirs': []}), contains='no status')

    def test_red_volume_not_found_without_a_directory_listing_is_not_placed(self):
        # The name the master may not know has no file listing: only the
        # directories can show it left nothing.
        for obs in ({'show_error': VNF}, {'show_error': VNF, 'dirs_error': 'listing: down'}):
            self.assert_c6('FAIL', ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                           ('obs', 'v2', obs), contains='no directory listing')

    def test_red_volume_not_found_with_a_directory_and_no_files_is_not_placed(self):
        # An empty directory of a name the master knows (did not take
        # effect) and a directory left by a name it has no record of (a
        # third state) answer the same code: not placed, either way.
        for files in ([], None):
            obs = dict({'show_error': VNF, 'dirs': ['v2-0123abcd']}, **({} if files is None else {'files': files}))
            self.assert_c6('FAIL', ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                           ('obs', 'v2', obs), contains='cannot tell')

    def test_red_an_unknown_restore_leaving_volume_without_head(self):
        self.assert_c6('FAIL', ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                       ('obs', 'v2', {'show_error': {'exit': 1, 'code': 'volume_not_found'}, 'files': ['VOLUME']}), contains='no HEAD but objects')

    # health
    def test_a_kill_restored_to_health_passes(self):
        self.assert_c6('PASS', KILL, ('healthy', False), RESTART, ('healthy', True))

    def test_unknowns_resolved_is_reported_in_its_exact_form(self):
        # zero unknowns with healthy points: PASS, n = 0 stated, not silent
        v = self.assert_c6('PASS', KILL, RESTART, ('healthy', True))
        self.assertIn('unknowns resolved: 0', v['findings'])
        # two placed unknowns (one took effect, one did not)
        v = self.assert_c6('PASS', ('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}), ('write', 'v1', {'lba': 1, 'sha256': T}, 'unknown', {}),
                           KILL, RESTART, ('healthy', True),
                           ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A}), ('read', 'v1', {'lba': 1}, 'ok', {'sha256': hc.ZERO}))
        self.assertIn('unknowns resolved: 2', v['findings'])
        self.assertEqual([x for x in v['findings'] if x.startswith('unknowns resolved')], ['unknowns resolved: 2'])
        # a third state is not counted as resolved
        v = self.assert_c6('FAIL', ('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                           ('read', 'v1', {'lba': 0}, 'ok', {'sha256': JUNK}))
        self.assertIn('unknowns resolved: 0', v['findings'])

    def test_red_the_run_ends_unhealthy(self):
        self.assert_c6('FAIL', KILL, RESTART, ('healthy', True), KILL, ('healthy', False), contains='ended unhealthy')

    def test_red_a_kill_never_followed_by_a_healthy_point(self):
        self.assert_c6('FAIL', ('healthy', True), KILL, RESTART, contains='no healthy point after it')

    # recovery bound
    def healthy_after(self, secs, *steps):
        """The history of steps, its first healthy=true record moved to `secs`
        seconds after the last restart completion before it (later records with it)."""
        recs = m2(*steps)
        h = next(r for r in recs if r.get('verb') == 'healthy' and r['result']['healthy'])
        rc = [r for r in recs if r['kind'] == 'complete' and r['verb'] == 'restart' and r['seq'] < h['seq']][-1]
        delta = int(secs * 10**9) - (h['mono_ns'] - rc['mono_ns'])
        for r in recs:
            if r['seq'] >= h['seq']:
                r['mono_ns'] += delta
        return hc.check(dump(recs))['C6']

    def test_the_recovery_terms_are_the_pages_two_constants(self):
        self.assertEqual(hc.RECOVERY['regrant'], (65, 'docs/volume-lifecycle.md:364-368'))
        self.assertEqual(hc.RECOVERY['start_wait'], (30, 'docs/volume-lifecycle.md:385-387'))

    def timed(self, restart_at, healthy_at, *between):
        """Kill completed at t=0, restart completed at t=restart_at, the
        healthy=true point at t=healthy_at (seconds on mono_ns)."""
        recs = m2(KILL, RESTART, *between, ('healthy', True))
        s = 10**9
        kill_c = recs[1]
        restart_c = recs[3]
        h = [r for r in recs if r.get('verb') == 'healthy'][-1]
        base = 1000 * s
        for r in recs:   # every record keeps its order; the three moments are placed
            if r['seq'] <= kill_c['seq']:
                r['mono_ns'] = base - s + r['seq']
            elif r['seq'] <= restart_c['seq']:
                r['mono_ns'] = base + restart_at * s - (restart_c['seq'] - r['seq'])
            elif r['seq'] < h['seq']:
                r['mono_ns'] = base + restart_at * s + r['seq']
            else:
                r['mono_ns'] = base + healthy_at * s + (r['seq'] - h['seq'])
        kill_c['mono_ns'] = base
        return hc.check(dump(recs))['C6']

    def test_red_restart_at_10_healthy_at_96_is_past_the_deadline_95(self):
        v = self.timed(10, 96)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('healthy at 96.000 s after the stop', v['findings'][0])
        self.assertIn('past the deadline 95.000 s = max(re-grant: stop + 65 s = 65.000 s, restart completion 10.000 s) + start wait 30 s', v['findings'][0])

    def test_restart_at_80_healthy_at_109_is_within_the_deadline_110(self):
        v = self.timed(80, 109, ('healthy', False))
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_red_restart_at_80_healthy_at_111_is_past_the_deadline_110(self):
        v = self.timed(80, 111)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('past the deadline 110.000 s = max(re-grant: stop + 65 s = 65.000 s, restart completion 80.000 s)', v['findings'][0])

    def test_a_restart_without_an_ok_kill_before_it_is_not_judged(self):
        # not judged, and nothing else judged: not exercised (never a PASS on 0)
        v = self.assert_c6('FAIL', ('healthy', True), RESTART, ('healthy', True), contains='C6 not exercised')
        self.assertTrue(any('the stop is not known' in x for x in v['findings']), v)
        self.assertEqual(v['judged'], 0)

    def test_red_a_holder_restart_never_healthy_again(self):
        # healthy=true only before the restart; the run then ends unhealthy too
        self.assert_c6('FAIL', KILL, ('healthy', True), KILL, RESTART, ('healthy', False), contains='never healthy afterwards')

    def test_a_master_restart_is_not_judged_for_recovery(self):
        mkill = ('kill', '', {'process': 'blockmaster', 'pid': 7, 'signal': 'KILL'}, 'ok', {})
        mrestart = ('restart', '', {'process': 'blockmaster'}, 'ok', {})
        # not judged; with nothing else judged the verdict is not exercised, not a failure of the rule
        v = self.healthy_after(300, mkill, mrestart, ('healthy', True))
        self.assertEqual((v['verdict'], v['judged']), ('FAIL', 0), v)
        self.assertIn('C6 not exercised', v['findings'][0])
        self.assertFalse(any('recovery bound' in x or 'past the deadline' in x for x in v['findings']), v)
        self.assertTrue(any('recovery not judged: restart seq 3 blockmaster' in x for x in v['findings']), v)
        # a holder restart a master fault overlaps is not judged either
        v = self.healthy_after(300, KILL, mkill, mrestart, RESTART, ('healthy', True))
        self.assertEqual((v['verdict'], v['judged']), ('FAIL', 0), v)
        self.assertIn('C6 not exercised', v['findings'][0])
        self.assertTrue(any('blockmaster kill seq 3 before its healthy point' in x for x in v['findings']), v)

    def test_a_healthy_record_with_an_operation_in_flight_is_no_point(self):
        recs = m2(('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}), ('healthy', True))
        inv, comp, h = recs[0], recs[1], recs[2]
        recs[:3] = [inv, h, comp]
        for i, r in enumerate(recs, 1):
            r['seq'] = r['mono_ns'] = i
        comp['of'] = inv['seq']
        self.assertEqual(hc.healthy_points(hc.read_history(dump(recs))), [])
        self.assertEqual(hc.healthy_points(hc.read_history(dump(m2(KILL, ('healthy', True))))), [3])

    # verdict shape
    def test_no_unknown_and_no_healthy_point_is_not_exercised(self):
        v = self.assert_c6('FAIL', ('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}), ('read', 'v1', {'lba': 0}, 'unknown', {}))
        self.assertIn('not exercised', v['findings'][0])

    def test_an_unknown_without_a_resolution_rule_is_unknown(self):
        self.assert_c6('UNKNOWN', ('create', 'v1', {}, 'unknown', {}), contains='no resolution rule')

    def test_no_stated_bound_is_listed_not_judged(self):
        v = self.assert_c6('PASS', ('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}), KILL, RESTART, ('healthy', True))
        self.assertIn('no stated bound: write (latency not judged)', v['findings'])
        self.assertEqual(hc.BOUNDS, {}, 'no operator page states an operation bound: nothing invented')

    def test_red_a_stated_bound_exceeded(self):
        recs = m2(('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}), ('healthy', True))
        recs[1]['mono_ns'], recs[2]['mono_ns'], recs[3]['mono_ns'] = 2 * 10**9, 2 * 10**9, 2 * 10**9
        with mock.patch.dict(hc.BOUNDS, {'write': (1, 'page.md:1')}):
            v = hc.check(dump(recs))['C6']
            self.assertEqual(v['verdict'], 'FAIL', v)
            self.assertIn('above the 1 s bound (page.md:1)', v['findings'][0])
            # under a fault the fault-free bound is not applied
            kv = hc.check(dump(m2(KILL, ('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}), RESTART, ('healthy', True))))['C6']
            self.assertEqual(kv['verdict'], 'PASS', kv)
            self.assertTrue(any('latency not judged' in x for x in kv['findings']), kv)


HOLDERS = {'v1': {'pid': 101, 'start': 's101'}, 'v2': {'pid': 102, 'start': 's102'}}
MRESTART = ('restart', '', {'process': 'blockmaster'}, 'ok', {})


def mo_history(window, secs=5, holders=HOLDERS, pre=()):
    """A short master outage: a healthy record naming the holders, an ok
    master kill, the window's steps, the master's ok restart `secs` seconds
    after the kill's completion, a healthy point. Window steps: an operation
    (verb, volume, args, outcome, result), or ('look', not_serving, holders)
    for a single-look healthy record."""
    recs = []

    def add(r):
        r['seq'] = len(recs) + 1
        recs.append(r)

    def op(verb, vol, args, outcome, result):
        add({'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args})
        add({'kind': 'complete', 'of': recs[-1]['seq'], 'op': 'X.Y', 'verb': verb, 'volume': vol, 'outcome': outcome, 'result': result})

    def healthy(ok, ns, hs, look=None):
        res = {'healthy': ok, 'down': [] if ok else ['blockmaster'], 'not_serving': ns, 'holders': hs}
        if look:
            res['look'] = look
        add({'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'volume': '', 'result': res})

    s = 10**9
    healthy(True, [], holders)
    for st in pre:   # operations before the kill
        op(*st)
    op(*MKILL)
    kill_c = recs[-1]
    for st in window:
        if st[0] == 'look':
            healthy(False, st[1], st[2], look='single')
        else:
            op(*st)
    op(*MRESTART)
    restart_c = recs[-1]
    healthy(True, [], holders)
    add({'kind': 'end'})
    for r in recs:   # one clock: 1 ns per record, the restart's completion `secs` after the kill's
        r['mono_ns'] = r['seq'] if r['seq'] <= restart_c['seq'] - 1 else r['seq'] + secs * s
    restart_c['mono_ns'] = kill_c['mono_ns'] + secs * s
    return recs


class MO(unittest.TestCase):
    def mo(self, window, **kw):
        return hc.check(dump(mo_history(window, **kw)))['MO']

    def assert_mo(self, want, window, contains=None, **kw):
        v = self.mo(window, **kw)
        self.assertEqual(v['verdict'], want, v)
        if contains:
            self.assertTrue(any(contains in x for x in v['findings']), v)
        return v

    GOOD = [('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}), ('write', 'v2', {'lba': 0, 'sha256': A}, 'ok', {}),
            ('look', [], HOLDERS), ('look', [], HOLDERS)]

    def test_the_bound_is_the_pages_number_from_the_data(self):
        # The page line moves with the product pin; the data names it, and the
        # checker takes the number and the cite from there.
        data = json.loads((Path(__file__).resolve().parent.parent / 'packs' / 'v3block' / 'product' / 'checks.json').read_text(encoding='utf-8'))
        self.assertEqual(hc.MASTER_OUTAGE, (10, data['master_outage']['cite']))
        self.assertRegex(data['master_outage']['cite'], r'^docs/standalone-deployment\.md:\d+$')

    def test_a_short_outage_with_writes_ok_and_volumes_serving_passes(self):
        v = self.assert_mo('PASS', self.GOOD)
        self.assertEqual(v['findings'], ['short master outages judged: 1'])
        self.assert_mo('PASS', self.GOOD, secs=10)   # the page's number itself is short

    def test_red_a_refused_write_in_the_window(self):
        w = list(self.GOOD)
        w[1] = ('write', 'v2', {'lba': 0, 'sha256': A}, 'refused', {})
        self.assert_mo('FAIL', w, contains='write seq 6 v2 lba 0 answered refused inside the window')

    def test_red_an_unknown_write_in_the_window(self):
        w = list(self.GOOD)
        w[0] = ('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {})
        self.assert_mo('FAIL', w, contains='answered unknown inside the window')

    def test_red_a_look_showing_a_volume_not_serving(self):
        w = list(self.GOOD)
        w[3] = ('look', ['v2'], HOLDERS)
        self.assert_mo('FAIL', w, contains='shows not serving: v2')

    def test_red_a_holder_pid_change(self):
        w = list(self.GOOD)
        w[3] = ('look', [], dict(HOLDERS, v1={'pid': 999, 'start': 's999'}))
        self.assert_mo('FAIL', w, contains="holder of v1 is (999, 's999'), was (101, 's101') before the kill")

    def test_red_a_12_s_outage_is_listed_not_judged(self):
        w = list(self.GOOD)
        w[1] = ('write', 'v2', {'lba': 0, 'sha256': A}, 'refused', {})   # would fail if judged
        v = self.assert_mo('UNKNOWN', w, secs=12, contains='12.000 s to the restart, above the 10 s short outage')
        self.assertIn('short master outages judged: 0', v['findings'])

    def test_red_a_window_with_no_write_is_unknown(self):
        v = self.assert_mo('UNKNOWN', [('look', [], HOLDERS)], contains='short master outage not exercised in window')
        self.assertIn('(0 write(s), 1 look(s))', v['findings'][0])

    def test_a_window_with_no_look_is_unknown(self):
        self.assert_mo('UNKNOWN', self.GOOD[:2], contains='(2 write(s), 0 look(s))')

    def test_each_look_is_evidence_and_a_waiting_record_is_no_look(self):
        # the bad look is the first of two: not folded into the good second one
        w = self.GOOD[:2] + [('look', ['v1'], HOLDERS), ('look', [], HOLDERS)]
        self.assert_mo('FAIL', w, contains='shows not serving: v1')
        # a healthy record without look "single" is not a look
        recs = mo_history(self.GOOD[:2] + [('look', [], HOLDERS)])
        for r in recs:
            r.get('result', {}).pop('look', None) if isinstance(r.get('result'), dict) else None
        self.assertIn('0 look(s)', hc.check(dump(recs))['MO']['findings'][0])

    def test_a_kill_never_restarted_is_not_judged(self):
        recs = synth(MKILL, ('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}))
        v = hc.check(dump(recs))['MO']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('no ok restart of blockmaster after it' in x for x in v['findings']), v)

    def test_lifecycle_an_ok_move_is_not_held(self):
        self.assertEqual(hc.PRODUCT.LIFECYCLE, {'attach': 'held', 'stop': 'not_held', 'move': 'not_held', 'delete': 'not_held'})
        self.assertNotIn('delete', hc.PRODUCT.NEEDS_SETTLED)
        recs = hc.read_history(dump(mo_history(self.GOOD, pre=[('attach', 'v2', {}, 'ok', {}), ('move', 'v2', MOVE, 'ok', {})])))
        self.assertEqual(hc.PRODUCT.intended_states(recs, len(recs))['v2'], 'not_held')

    def test_red_an_ok_move_then_nothing_serving_the_volume_is_healthy(self):
        # v2 was moved away (a hand-off): nothing serves it until the next
        # attach, so a look showing it not serving is no failure.
        one = {'v1': HOLDERS['v1']}
        w = [('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}), ('look', ['v2'], one)]
        v = self.assert_mo('PASS', w, pre=[('attach', 'v2', {}, 'ok', {}), ('move', 'v2', MOVE, 'ok', {})],
                           contains='not serving, not intended to be held: v2 (not_held)')
        self.assertIn('short master outages judged: 1', v['findings'])
        # the same look after an ok attach (held) is a failure
        self.assert_mo('FAIL', w, pre=[('move', 'v2', MOVE, 'ok', {}), ('attach', 'v2', {}, 'ok', {})], contains='shows not serving: v2')

    def test_no_master_kill_is_not_exercised(self):
        v = hc.check(dump(synth(KILL, RESTART)))['MO']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('MO not exercised', v['findings'][0])



class Judged(unittest.TestCase):
    """Every checker reports its own count, "judged": the items it actually
    judged. A PASS with judged 0 is impossible: such a checker says "not
    exercised" itself. Checked on each checker's raw verdict (not through
    check(), whose own guard would hide a checker that forgot)."""

    def corpus(self):
        both = [('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A})]
        return {
            'm0 fixture': load(),
            'm0 with a fault': with_fault(load()),
            'only the end': synth(),
            'one write': synth(('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {})),
            'restored': synth(*RESTORED, ('write', 'v1', {'lba': 0, 'sha256': S}, 'ok', {}),
                              ('read', 'v2', {'lba': 0}, 'ok', {'sha256': A}),
                              ('write', 'v2', {'lba': 0, 'sha256': T}, 'ok', {}),
                              ('read', 'v1', {'lba': 0}, 'ok', {'sha256': S})),
            'C5 refusal': history(*(BASE + (('obs', 'v1', 4, FILES, WS), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, WS)))),
            'C6 unknown resolved': m2(*both),
            'C6 healthy only': m2(('healthy', True)),
            'C6 recovery timed': m2(KILL, RESTART, ('healthy', True)),
            'DUR kill': synth(w(0, A), w(0, B, flush=False), HKILL, rd(0, A)),
            'DUR no kill': synth(w(0, A, flush=False), rd(0, A)),
            'MO outage': mo_history(MO.GOOD),
            'VF clean': vf_history(('verify', 0, VF_CLEAN)),
            'TM start': tm_history(10),
            'BL backlog': bl_corpus(),
            'AW renewal': aw_history(AW_OK),
            'NB new build': nb_history(('attach', 'v1', OLD_SHA), ('install', 'blockvolume', NEW_SHA), ('restart', 'blockvolume:0', 'v1', NEW_SHA)),
            'FM forced move': fm_history(),
            'NH heal': nh_history(),
            'WP cuts': [json.loads(l) for l in wp_pass_history().lines()],
            'GT go tests': [json.loads(l) for l in gt_pass_history().lines()],
            'UP back cell': [json.loads(l) for l in up_pass_history().lines()],
            'RG soak samples': [json.loads(l) for l in rg_pass_history().lines()],
        }

    def test_no_checker_passes_on_nothing(self):
        passed = {name: [] for name in hc.CHECKERS}
        for label, recs in self.corpus().items():
            rs = hc.read_history(dump(recs))
            for name, fn in hc.CHECKERS.items():
                try:
                    v = fn(rs)
                except (KeyError, TypeError):
                    continue
                if v['verdict'] == 'PASS':
                    self.assertIn('judged', v, (label, name, v))
                    self.assertGreater(v['judged'], 0, (label, name, v))
                    passed[name].append(label)
        # the test means something only if every checker PASSes somewhere here
        self.assertEqual([n for n, labels in passed.items() if not labels], [], passed)

    def test_every_verdict_carries_its_count(self):
        for label, recs in self.corpus().items():
            for name, v in hc.check(dump(recs)).items():
                self.assertIsInstance(v.get('judged'), int, (label, name, v))
        for lines in ([], dump(load())[:-1], ['not json']):
            for name, v in hc.check(lines).items():
                self.assertEqual(v['judged'], 0, (name, v))

    def test_the_counts_are_what_each_checker_judged(self):
        v = hc.check(dump(load()))
        rs = hc.read_history(dump(load()))
        ops_ = hc.operations(rs)
        self.assertEqual(v['C0']['judged'], sum(1 for _, c in ops_ if c is not None and c['outcome'] != 'unknown'))
        self.assertEqual(v['C1']['judged'], sum(1 for i, c in ops_ if i['verb'] == 'read' and c and c['outcome'] == 'ok'))
        self.assertEqual(v['C7']['judged'], 2, 'v1 and v2 deleted and observed')
        self.assertEqual(hc.check(dump(mo_history(MO.GOOD)))['MO']['judged'], 1)
        c6 = hc.check(dump(m2(('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                              ('read', 'v1', {'lba': 0}, 'ok', {'sha256': A}))))['C6']
        self.assertEqual(c6['judged'], 2, c6)   # one unknown resolved + the holder's recovery timed

    def test_red_a_c6_with_healthy_points_only_is_not_exercised(self):
        v = hc.check(dump(m2(('healthy', True))))['C6']
        self.assertEqual((v['verdict'], v['judged']), ('FAIL', 0), v)
        self.assertIn('C6 not exercised', v['findings'][0])

    def test_red_check_guards_a_checker_that_passes_on_nothing(self):
        with mock.patch.dict(hc.CHECKERS, {'ZZ': lambda recs: {'verdict': 'PASS', 'findings': []}}):
            v = hc.check(dump(load()))['ZZ']
        self.assertEqual((v['verdict'], v['judged']), ('FAIL', 0), v)
        self.assertIn('PASS with nothing judged: ZZ not exercised', v['findings'][0])

    def test_the_json_output_carries_judged(self):
        import tempfile
        with tempfile.TemporaryDirectory() as d:
            hist, out = Path(d) / 'h.jsonl', Path(d) / 'v.json'
            hist.write_text('\n'.join(dump(load())) + '\n', encoding='utf-8')
            with mock.patch('sys.stdout'):
                hc.main([str(hist), '--json', str(out)])
            got = json.loads(out.read_text(encoding='utf-8'))
        self.assertEqual(set(got), set(hc.CHECKERS))
        for name, v in got.items():
            self.assertIsInstance(v['judged'], int, (name, v))
        self.assertGreater(got['C1']['judged'], 0)


HORIZON = 'not_admitted: layout: delete reservation: workspace: deletion refused before persistence: lease horizon'


class Attempts(unittest.TestCase):
    """A rerun is never folded: each attempt is its own invoke and complete,
    its args carrying the request and "attempt": n, and the request's
    outcome is its last attempt's. The driver observes the volume after each
    refused attempt it re-issues, so C5 judges every refused attempt."""

    def attempts(self, vol, outcomes, expect=False, between=None):
        """Steps of one delete request answered `outcomes` in turn; between,
        when given, is the observation step the driver records twice after
        each refused attempt it re-issues (every refused attempt but the
        last): right after it, and after the pause right before the next; or
        a function of (attempt number, 'after' or 'before') giving it."""
        out = []
        for n, o in enumerate(outcomes, 1):
            args = {'request': 'delete-' + vol, 'layout_id': '0' * 32, 'attempt': n}
            if expect:
                args['expect'] = 'refused'
            out.append(('delete', vol, args, o))
            if between is not None and n < len(outcomes) and o == 'refused':
                for when in ('after', 'before'):
                    out.append(between(n, when) if callable(between) else between)
        return out

    def finish(self, recs, details):
        """Set each delete completion's result: {seq of its invoke: result}."""
        for r in recs:
            if r['kind'] == 'complete' and r['verb'] == 'delete':
                r['result'] = details(r)
        return recs

    def case_ordinary(self, between=('obs', 'v1', 4, FILES, WS)):
        # v1: an ordinary delete refused twice by the lease horizon, then ok,
        # the driver's observation after each refused attempt (between; None
        # for the shape before the driver observed); then its tombstone and
        # a refused re-create. v2: a judged negative so C5 has a limit to
        # judge.
        tomb = dict(WS, files=['HEAD', 'VOLUME'])
        steps = (BASE + (('obs', 'v1', 4, FILES, WS),)
                 + tuple(self.attempts('v1', ['refused', 'refused', 'ok'], between=between))
                 + (('obs', 'v1', 5, ['HEAD', 'VOLUME'], tomb),
                    ('create', 'v1', NEG, 'refused'), ('obs', 'v1', 5, ['HEAD', 'VOLUME'], tomb),
                    ('obs', 'v2', 4, FILES, WS), ('write', 'v2', NEG, 'refused'), ('obs', 'v2', 4, FILES, WS)))
        recs = history(*steps)
        for r in recs:
            if r['kind'] == 'observe' and r.get('volume') == 'v1' and r['result'].get('files') == ['HEAD', 'VOLUME']:
                r['result']['head']['state'] = 'deleted'
            if r['kind'] == 'complete' and r['verb'] == 'create':
                r['result'] = {'detail': 'rpc error: code = FailedPrecondition desc = volume v1 %s' % hc.PRODUCT.RESERVED_NAME}
        return self.finish(recs, lambda r: {'detail': HORIZON} if r['outcome'] == 'refused' else {})

    def test_superseded_groups_attempts_by_request(self):
        recs = hc.read_history(dump(self.case_ordinary()))
        inv = [r for r in recs if r['kind'] == 'invoke' and r['verb'] == 'delete']
        self.assertEqual(hc.superseded(recs), {inv[0]['seq'], inv[1]['seq']})
        # attempt 1 again starts a new request; an invoke without attempt is a request of one
        again = history(*(self.attempts('v1', ['refused', 'ok']) + self.attempts('v1', ['refused', 'ok'])))
        rs = hc.read_history(dump(again))
        firsts = [r['seq'] for r in rs if r['kind'] == 'invoke' and r['args']['attempt'] == 1]
        self.assertEqual(hc.superseded(rs), set(firsts))

    def test_an_ordinary_delete_refused_twice_by_the_horizon_then_ok_judges_both_refusals(self):
        v = hc.check(dump(self.case_ordinary()))
        self.assertEqual(v['C5']['verdict'], 'PASS', v['C5'])
        self.assertIn('limit ordinary delete: 2 of 2 refusal(s) judged', v['C5']['findings'])
        self.assertIn('limit ordinary write: 1 of 1 refusal(s) judged', v['C5']['findings'])
        self.assertIn('limit ordinary create: 1 of 1 refusal(s) judged', v['C5']['findings'])
        self.assertIn('refused attempts a later attempt of the same request replaced: 2 (2 judged), each counted under its limit', v['C5']['findings'])
        self.assertEqual(v['C5']['judged'], 4)
        # C0: the request answered ok; its refused attempts are no refusal not expected
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])
        # C7 sees its ok, the last attempt
        self.assertEqual((v['C7']['verdict'], v['C7']['judged']), ('PASS', 1), v['C7'])

    def test_red_a_refused_attempt_that_changed_the_state_fails_c5_though_the_request_ends_ok(self):
        # The seeded defect: the first refused attempt moved HEAD (gen 4 ->
        # 5, seen by the driver's observation after it); the request's last
        # attempt is ok. End to end through the checker's command line.
        import tempfile
        recs = counted(self.case_ordinary(between=('obs', 'v1', 5, FILES, WS)))   # both observations after attempt 1 show gen 5; counters present, nothing counted
        with tempfile.TemporaryDirectory() as d:
            hist, out = Path(d) / 'h.jsonl', Path(d) / 'v.json'
            hist.write_text('\n'.join(dump(recs)) + '\n', encoding='utf-8')
            with mock.patch('sys.stdout'):
                code = hc.main([str(hist), '--json', str(out)])
            v = json.loads(out.read_text(encoding='utf-8'))
        self.assertNotEqual(code, 0)
        self.assertEqual(v['C5']['verdict'], 'FAIL', v['C5'])
        first = [r for r in recs if r['kind'] == 'invoke' and r['verb'] == 'delete'][0]
        self.assertTrue(v['C5']['findings'][0].startswith(
            'seq %d delete v1 (attempt 1, replaced by a later attempt) (ordinary delete) refused: HEAD generation +1 a VIOLATION' % first['seq']), v['C5'])
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])   # the request itself answered ok

    def test_a_change_during_the_pause_is_a_baseline_difference_blamed_on_neither_attempt(self):
        # HEAD moves between the observation right after attempt 1 and the
        # one right before attempt 2: those two are a baseline pair, so C5 is
        # UNKNOWN for the run, and neither attempt is a FAIL.
        moved = lambda n, when: ('obs', 'v1', 4 if (n, when) == (1, 'after') else 5, FILES, WS)
        v = hc.check(dump(self.case_ordinary(between=moved)))
        self.assertEqual(v['C5']['verdict'], 'UNKNOWN', v['C5'])
        self.assertTrue(v['C5']['findings'][0].startswith('baseline: v1 changed with no operation on it (head; observations seq 6, 7)'), v['C5'])
        self.assertFalse(any('refused but its' in x for x in v['C5']['findings']), v['C5'])
        self.assertIn('limit ordinary delete: 2 of 2 refusal(s) judged', v['C5']['findings'])

    def test_each_attempt_is_judged_by_its_own_pair(self):
        # Attempt n by (before n, right after n); attempt n+1 by (right
        # before n+1, after n+1). A change at attempt 2 names the
        # observation right before it and the one right after it.
        moved = lambda n, when: ('obs', 'v1', 5 if n == 2 else 4, FILES, WS)
        recs = counted(self.case_ordinary(between=moved))
        v = hc.check(dump(recs))
        dels = [r['seq'] for r in recs if r['kind'] == 'invoke' and r['verb'] == 'delete']
        obs = [r['seq'] for r in recs if r['kind'] == 'observe' and r.get('volume') == 'v1']
        self.assertEqual(v['C5']['verdict'], 'FAIL', v['C5'])
        self.assertEqual(len([x for x in v['C5']['findings'] if 'a VIOLATION' in x]), 1, v['C5'])
        before2 = max(o for o in obs if o < dels[1])
        after2 = min(o for o in obs if o > dels[1])
        self.assertIn('seq %d delete v1 (attempt 2, replaced by a later attempt) (ordinary delete) refused: HEAD generation +1 a VIOLATION' % dels[1], v['C5']['findings'][0])
        self.assertIn('observations seq %d, %d' % (before2, after2), v['C5']['findings'][0])
        # the counters absent: the same pair, not explained
        v = hc.check(dump(self.case_ordinary(between=moved)))
        self.assertEqual(v['C5']['verdict'], 'UNKNOWN', v['C5'])
        self.assertIn('seq %d delete v1 (attempt 2, replaced by a later attempt) (ordinary delete) refused: HEAD generation +1 NOT explained' % dels[1], v['C5']['findings'][0])
        # the baseline pair across the first pause (gen 4, 4) was read
        self.assertEqual(hc.baseline(hc.read_history(dump(recs)))[0] >= 2, True)

    def test_attempts_without_the_drivers_observation_leave_their_limit_unjudged(self):
        # The shape before the driver observed between attempts: two refusals
        # of "ordinary delete" with no observation after them. They are
        # refusals of that limit now, and none is judged: UNKNOWN, not PASS.
        v = hc.check(dump(self.case_ordinary(between=None)))
        self.assertEqual(v['C5']['verdict'], 'UNKNOWN', v['C5'])
        self.assertEqual(v['C5']['findings'][0], 'limit(s) with no judged refusal: ordinary delete', v['C5'])
        self.assertIn('limit ordinary delete: 0 of 2 refusal(s) judged', v['C5']['findings'])

    def test_red_a_mutant_without_superseded_fails_c0(self):
        with mock.patch.object(hc, 'superseded', lambda recs: set()):
            v = hc.check(dump(self.case_ordinary()))
        self.assertEqual(v['C5']['verdict'], 'PASS', v['C5'])   # C5 judges every attempt either way
        self.assertEqual(v['C0']['verdict'], 'FAIL', v['C0'])   # C0 takes the horizon for a refusal not expected

    def test_the_delete_source_negative_with_three_horizon_attempts_then_refused_effect_judges_4_of_4(self):
        lim = 'delete a source whose snapshot has a restore target'
        steps = BASE + (('obs', 'v1', 4, FILES, WS),) + tuple(self.attempts('v1', ['refused'] * 3 + ['refused'], expect=True, between=('obs', 'v1', 4, FILES, WS))) \
            + (('obs', 'v1', 4, FILES, C5.REFUSED_WS),)
        recs = history(*steps)
        last = [r for r in recs if r['kind'] == 'complete' and r['verb'] == 'delete'][-1]
        for r in recs:
            if r['kind'] == 'complete' and r['verb'] == 'delete':
                r['result'] = {'detail': HORIZON}
        last['outcome'] = 'refused_effect'
        last['result'] = {'detail': 'snapshot_has_dependents: layout: a snapshot has dependents', 'effect': C5.EFFECT}
        at = next(i for i, r in enumerate(recs) if r['kind'] == 'invoke' and r['verb'] == 'delete')
        recs.insert(at, {'seq': 0, 'kind': 'observe', 'client': 'gen', 'verb': 'gen_step', 'volume': 'v1', 'mono_ns': recs[at]['mono_ns'],
                         'result': {'action': 'v3_op_delete', 'negative': lim, 'params': {'expect': 'refused', 'volume': 'v1'}}})
        v = hc.check(dump(renumber(recs)))
        self.assertEqual(v['C5']['verdict'], 'PASS', v['C5'])
        self.assertIn('limit %s: 4 of 4 refusal(s) judged' % lim, v['C5']['findings'])
        self.assertTrue(any('replaced: 3 (3 judged)' in x for x in v['C5']['findings']), v['C5'])
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])

    def case_refused_to_the_end(self, guard):
        # v1: a delete refused three times (the driver's observations between
        # and after), then, when guard, the driver's rerun_guard record: the
        # wall-clock guard, not the count, ended the attempts.
        steps = BASE + (('obs', 'v1', 4, FILES, WS),) \
            + tuple(self.attempts('v1', ['refused'] * 3, between=('obs', 'v1', 4, FILES, WS))) + (('obs', 'v1', 4, FILES, WS),)
        recs = self.finish(history(*steps), lambda r: {'detail': HORIZON})
        if guard:
            at = max(i for i, r in enumerate(recs) if r['kind'] == 'complete' and r['verb'] == 'delete') + 1
            recs.insert(at, {'seq': 0, 'kind': 'observe', 'client': 'gen', 'verb': 'rerun_guard', 'volume': 'v1', 'mono_ns': recs[at - 1]['mono_ns'],
                             'result': {'action': 'v3_op_delete', 'attempt': 3, 'elapsed_ms': 3813500}})
            recs = renumber(recs)
        return recs

    def test_red_a_rerun_guard_trip_leaves_its_limit_unknown(self):
        v = hc.check(dump(self.case_refused_to_the_end(guard=False)))
        self.assertEqual(v['C5']['verdict'], 'PASS', v['C5'])
        self.assertIn('limit ordinary delete: 3 of 3 refusal(s) judged', v['C5']['findings'])
        v = hc.check(dump(self.case_refused_to_the_end(guard=True)))
        self.assertEqual(v['C5']['verdict'], 'UNKNOWN', v['C5'])
        self.assertEqual(v['C5']['findings'][0], 'limit(s) a rerun guard left not judged: ordinary delete', v['C5'])
        self.assertTrue(any(x.startswith('limit ordinary delete: the rerun guard ended v3_op_delete on v1 at attempt 3 after 3813500 ms')
                            for x in v['C5']['findings']), v['C5'])

    def test_an_unknown_re_issued_without_an_observation_is_not_placed(self):
        # An unknown first attempt rerun to a refused second, with no
        # observation of the volume between them (the shape before the driver
        # placed an unknown before re-issuing it): C0 judges the request by
        # its last attempt (no unknown), and C6 places every unknown attempt,
        # this one included: none places it, a FAIL.
        recs = history(*(self.attempts('v1', ['unknown', 'refused'])))
        v = hc.check(dump(recs))
        self.assertFalse(any('outcome unknown' in x for x in v['C0']['findings']), v['C0'])
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertTrue(v['C6']['findings'][0].startswith('unknown not resolved: seq 1 delete v1 (attempt 1, replaced by a later attempt) (due at its re-issue)'), v['C6'])

CONFLICT = 'head_conflict: storage: capture CAS not applied: storage: chunk HEAD precondition failed'


class C0StalledMasterRestart(unittest.TestCase):
    """The architect's ruling on a blockmaster restart unknown because the
    stall watch fired, classed by the evidence the history holds: harness
    (coverage) only with state T AND the harness's own stop of that pid and
    start recorded (the kill during start's attempt record); state T with
    no such record: unknown environment ("something else stopped it");
    any other state: a product finding candidate naming the stall file, the
    dump and goroutine 1's top frames. C6 never resolves the restart."""

    FRAMES = ['main.main at /src/cmd/blockmaster/main.go:212', 'github.com/x/core/host/master.(*Host).Start at /src/core/host/master/host.go:380']

    def recs(self, state, harness_stop=False):
        recs = [{'seq': 1, 'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'mono_ns': 1, 'result': {'healthy': True, 'down': [], 'not_serving': []}}]
        if harness_stop:
            recs += [{'seq': 2, 'kind': 'invoke', 'op': 'Env.Kill', 'verb': 'kill', 'volume': '', 'args': {'process': 'blockmaster', 'signal': 'KILL', 'during': 'start'}, 'mono_ns': 2},
                     {'seq': 3, 'kind': 'complete', 'of': 2, 'op': 'Env.Kill', 'verb': 'kill', 'volume': '', 'mono_ns': 3, 'outcome': 'ok',
                      'result': {'attempts': [{'attempt': 1, 'pid': '88', 'start': '800', 'continued': True, 'port_held': 'false', 'killed': True, 'stopped': True}]}}]
        n = len(recs)
        stall = {'name': 'blockmaster-restart1', 'pid': '88', 'start': '800', 'state': state, 'wchan': 'futex_wait_queue', 'since_reload_ms': '5012', 'bound_s': '5', 'sigquit': 'sent',
                 'file': '/w/log/blockmaster-restart1.88.stall', 'log': '/w/log/blockmaster-restart1.log',
                 'dump_header': 'goroutine 1 [select]', 'dump_frames': self.FRAMES}
        recs += [{'seq': n + 1, 'kind': 'invoke', 'op': 'Env.Restart', 'verb': 'restart', 'volume': '', 'args': {'process': 'blockmaster'}, 'mono_ns': n + 1},
                 {'seq': n + 2, 'kind': 'observe', 'client': 'runner', 'verb': 'stall', 'mono_ns': n + 2, 'result': stall},
                 {'seq': n + 3, 'kind': 'complete', 'of': n + 1, 'op': 'Env.Restart', 'verb': 'restart', 'volume': '', 'mono_ns': n + 3, 'outcome': 'unknown',
                  'result': {'detail': 'stall: ...', 'name': 'blockmaster-restart1', 'pid': '88', 'pid_start': '800'}},
                 {'seq': n + 4, 'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'mono_ns': n + 4, 'result': {'healthy': True, 'down': [], 'not_serving': []}},
                 {'seq': n + 5, 'kind': 'end', 'mono_ns': n + 5}]
        return recs

    def test_state_t_with_the_harness_stop_recorded_is_harness(self):
        v = hc.check(dump(self.recs('T', harness_stop=True)))['C0']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)
        f = [x for x in v['findings'] if 'stopped (state T) by the harness' in x]
        self.assertTrue(f and 'the kill during start seq 2 stopped that pid and start; no product finding' in f[0], v)

    def test_red_state_t_without_a_harness_stop_is_unknown_environment(self):
        # The stall: unknown environment; the restart (SIGQUIT sent):
        # harness-ended, coverage, so C0 FAILs (coverage) with both named.
        v = hc.check(dump(self.recs('T')))['C0']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)
        self.assertTrue(any('harness-ended' in x for x in v['findings']), v)
        self.assertTrue(any('something else stopped it (unknown environment, not a product finding)' in x for x in v['findings']), v)

    def test_red_a_harness_stop_of_another_pid_does_not_make_it_harness(self):
        recs = self.recs('T', harness_stop=True)
        recs[2]['result']['attempts'][0]['start'] = '801'
        v = hc.check(dump(recs))['C0']
        self.assertTrue(any('something else stopped it' in x for x in v['findings']) and not any('by the harness' in x for x in v['findings']), v)
        # With the SIGQUIT not sent, the stall alone: UNKNOWN environment
        # and the restart's unknown judged as before.
        next(r for r in recs if r.get('verb') == 'stall')['result']['sigquit'] = 'not sent: the identity changed or is unreadable'
        v = hc.check(dump(recs))['C0']
        self.assertTrue(any('something else stopped it' in x for x in v['findings']), v)

    def test_red_a_sleeping_stall_with_a_dump_is_a_product_candidate(self):
        for state in ('S', 'R', 'D'):
            v = hc.check(dump(self.recs(state, harness_stop=True)))['C0']
            self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), (state, v))
            f = [x for x in v['findings'] if 'product finding candidate' in x]
            self.assertTrue(f and 'stall file /w/log/blockmaster-restart1.88.stall' in f[0] and 'goroutine dump in /w/log/blockmaster-restart1.log' in f[0]
                            and 'goroutine 1 goroutine 1 [select]: main.main at /src/cmd/blockmaster/main.go:212' in f[0], (state, f))

    # The architect's addition: the restart and the stall are two verdicts.
    # Once the watch SENT its SIGQUIT the restart is harness-ended
    # (coverage); the stall keeps its three-way class.
    def test_red_sigquit_sent_and_state_s_two_verdicts(self):
        v = hc.check(dump(self.recs('S')))['C0']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)
        ended = [x for x in v['findings'] if 'harness-ended: the stall watch sent SIGQUIT to pid 88 (start 800' in x]
        cand = [x for x in v['findings'] if ': stall: product finding candidate' in x]
        self.assertTrue(ended and hc.kind_of(ended[0]) == 'coverage', v)
        self.assertTrue(cand and hc.kind_of(cand[0]) == 'violation', v)
        self.assertFalse(any('outcome unknown' in x for x in v['findings']), v)

    def test_state_t_harness_stop_and_sigquit_sent_is_coverage_only(self):
        v = hc.check(dump(self.recs('T', harness_stop=True)))['C0']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)
        self.assertTrue(any('harness-ended' in x for x in v['findings']) and any('by the harness' in x for x in v['findings']), v)

    def test_red_sigquit_not_sent_leaves_the_restart_unknown(self):
        for q in ('not sent: the identity changed or is unreadable', 'pending', 'failed'):
            recs = self.recs('S')
            next(r for r in recs if r.get('verb') == 'stall')['result']['sigquit'] = q
            v = hc.check(dump(recs))['C0']
            self.assertFalse(any('harness-ended' in x for x in v['findings']), (q, v))
            self.assertTrue(any(x.startswith('outcome unknown: restart') and '(unruled)' in x for x in v['findings']), (q, v))
            self.assertTrue(any('product finding candidate' in x for x in v['findings']), (q, v))

    # The 36 s suspicion's case: a catch left running that stopped the next
    # process. Its pid is in no attempt record; the run's catch ledger read
    # at the stall says which catch recorded the STOP.
    def test_a_live_catch_that_recorded_the_stop_gives_harness(self):
        recs = self.recs('T')
        st = next(r for r in recs if r.get('verb') == 'stall')['result']
        st['catches_alive'], st['catch_stop'] = '4321@555->88@800', '4321@555'
        v = hc.check(dump(recs))['C0']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)
        f = [x for x in v['findings'] if 'by the harness' in x]
        self.assertTrue(f and "the run's catch 4321@555 recorded a STOP of that pid and start (catches alive at the stall: 4321@555->88@800)" in f[0], v)

    def test_red_a_live_catch_with_no_stop_of_it_stays_unknown_environment(self):
        for catch in ('', 'unreadable'):
            recs = self.recs('T')
            st = next(r for r in recs if r.get('verb') == 'stall')['result']
            st['catches_alive'], st['catch_stop'] = '4321@555->77@700', catch
            v = hc.check(dump(recs))['C0']
            self.assertTrue(any('something else stopped it' in x for x in v['findings']) and not any('by the harness' in x for x in v['findings']), (catch, v))

    # Review P1 (6102802374): only a positively read R, S or D with the
    # identity and a dump is a product candidate; anything not known is
    # UNKNOWN, never a violation.
    def test_red_an_unknown_state_identity_or_dump_is_never_a_violation(self):
        cases = {
            'state missing': lambda r: r.pop('state'),
            'state empty': lambda r: r.update(state=''),
            'state unreadable': lambda r: r.update(state='unreadable'),
            'stall file unreadable': lambda r: [r.clear(), r.update(unreadable='exit 1: permission denied', sigquit='')],
            'identity missing': lambda r: r.pop('start'),
            'dump missing': lambda r: r.pop('dump_frames'),
            'dump failed': lambda r: r.update(dump_frames=[], dump_error='the log is unreadable'),
        }
        for name, edit in cases.items():
            recs = self.recs('S')
            st = next(r for r in recs if r.get('verb') == 'stall')['result']
            edit(st)
            st['sigquit'] = 'not sent: the identity changed or is unreadable'   # the restart's own verdict aside
            v = hc.check(dump(recs))['C0']
            self.assertFalse(any('product finding candidate' in x for x in v['findings']), (name, v))
            self.assertTrue(any("the stall's state is not known" in x or 'its goroutine dump is not known' in x or 'not attributed' in x for x in v['findings']), (name, v))
            stall_kinds = [hc.kind_of(x) for x in v['findings'] if '(stall seq' in x]
            self.assertNotIn('violation', stall_kinds, (name, v))
        # Alone (the restart harness-ended aside), an unknown stall keeps C0 UNKNOWN.
        recs = self.recs('S')
        st = next(r for r in recs if r.get('verb') == 'stall')['result']
        st.pop('state')
        v = hc.check(dump(recs))['C0']
        self.assertEqual(v.get('fail_kind'), 'coverage', v)   # harness-ended (coverage) + the unknown stall as a note

    # Review P2 (6102802374): an attempt that only aimed at the pid is no
    # harness stop; a stall that does not name the restart's launch is not
    # attributed (UNKNOWN, the restart not harness-ended).
    def test_red_an_attempt_that_did_not_stop_it_is_no_harness_stop(self):
        recs = self.recs('T', harness_stop=True)
        recs[2]['result']['attempts'][0]['stopped'] = False
        v = hc.check(dump(recs))['C0']
        self.assertTrue(any('something else stopped it' in x for x in v['findings']) and not any('by the harness' in x for x in v['findings']), v)
        recs[2]['result']['attempts'][0].pop('stopped')   # an older record: proves nothing
        v = hc.check(dump(recs))['C0']
        self.assertFalse(any('by the harness' in x for x in v['findings']), v)

    def test_red_a_stall_of_another_launch_is_not_attributed(self):
        for key, val in (('pid', '89'), ('start', '801'), ('name', 'blockmaster-restart2'), ('name', None)):
            recs = self.recs('S')
            st = next(r for r in recs if r.get('verb') == 'stall')['result']
            if val is None:
                st.pop(key)
            else:
                st[key] = val
            v = hc.check(dump(recs))['C0']
            self.assertFalse(any('harness-ended' in x or 'product finding candidate' in x for x in v['findings']), (key, val, v))
            self.assertTrue(any("does not match the restart's launch: not attributed" in x for x in v['findings']), (key, val, v))
            self.assertTrue(any(x.startswith('outcome unknown: restart') for x in v['findings']), (key, val, v))

    # Review 6102839348 (follow-up): a stop recorded AFTER the stall cannot
    # explain it.
    def test_red_a_later_stop_does_not_explain_an_earlier_stall(self):
        recs = self.recs('T', harness_stop=True)
        kill = recs[1:3]
        rest = [r for r in recs if r not in kill]
        end = rest.pop()
        recs = renumber(rest + kill + [end])
        for r in recs:
            r['mono_ns'] = r['seq']
        v = hc.check(dump(recs))['C0']
        self.assertTrue(any('something else stopped it' in x for x in v['findings']) and not any('by the harness' in x for x in v['findings']), v)

    def test_c6_never_resolves_the_restart(self):
        for state in ('T', 'S'):
            v = hc.check(dump(self.recs(state)))['C6']
            self.assertIn('unknowns resolved: 0', ' '.join(v['findings']), v)


class C0KillStartingNotExercised(unittest.TestCase):
    """T5 K1/K3: a kill during start whose every attempt missed is the cell
    not exercised (coverage), never an unresolved outcome. Red controls: the
    same unknown without not_exercised, or not during a start, stays the
    unruled violation it was."""
    MISS = {'detail': 'no attempt of 5 caught blockmaster stopped before its exec with port 11203 free: the cell not exercised',
            'misses': ['attempt 1: pid 9 already held port 11203'], 'not_exercised': True}

    def c0(self, args, result):
        return hc.check(dump(m2(('healthy', True), ('kill', '', args, 'unknown', result), ('healthy', True))))['C0']

    def test_all_miss_is_coverage(self):
        v = self.c0({'process': 'blockmaster', 'signal': 'KILL', 'during': 'start'}, self.MISS)
        self.assertEqual((v['verdict'], v['fail_kind']), ('FAIL', 'coverage'), v)
        self.assertIn('cell not exercised: kill  seq 2', v['findings'][0])

    def test_cut_miss_is_coverage_never_pass(self):
        for why in ('no in-flight sample', 'HEAD changed after publish'):
            v = self.c0({'process': 'blockvolume:0', 'signal': 'KILL', 'during': 'cut'},
                        dict(self.MISS, detail=why))
            self.assertEqual((v['verdict'], v['fail_kind']), ('FAIL', 'coverage'), v)

    def test_red_without_the_mark_or_not_during_start(self):
        for args, result in (({'process': 'blockmaster', 'signal': 'KILL', 'during': 'start'}, dict(self.MISS, not_exercised=False)),
                             ({'process': 'blockmaster', 'signal': 'KILL'}, self.MISS)):
            v = self.c0(args, result)
            self.assertEqual((v['verdict'], v['fail_kind']), ('FAIL', 'violation'), v)
            self.assertIn('outcome unknown', v['findings'][0])


class C0Resolved(unittest.TestCase):
    """C0: no outcome stays UNRESOLVED. An unknown that C6's resolution
    (resolve_unknown, the one function both call) places passes C0; one
    unresolved or in a third state fails it. The completion stays unknown
    as answered: nothing is rewritten."""

    def snapshot(self, before, afters, outcomes):
        """v1's snapshot s1 answered outcomes in turn (head_conflict for an
        unknown), the observation before it showing the names before, and
        one after each attempt showing afters[n] (None: no observation)."""
        steps = list(BASE) + [('obs', 'v1', 4, FILES, dict(WS, snapshots=before))]
        for n, o in enumerate(outcomes, 1):
            steps.append(('snapshot', 'v1', {'name': 's1', 'request': 'v1-s1', 'attempt': n}, o))
            if afters[n - 1] is not None:
                steps.append(('obs', 'v1', 4, FILES, dict(WS, snapshots=afters[n - 1])))
        recs = history(*steps)
        for r in recs:
            if r['kind'] == 'complete' and r['outcome'] == 'unknown':
                r['result'] = {'detail': CONFLICT}
        return hc.check(dump(recs))

    def test_head_conflict_then_the_name_present_passes_c0(self):
        v = self.snapshot([], [['s1']], ['unknown'])
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])
        self.assertEqual(v['C0']['judged'], 1)
        self.assertEqual(v['C6']['verdict'], 'PASS', v['C6'])
        self.assertIn('seq 4 snapshot v1 placed took effect: by snapshot names: \'s1\' present', v['C6']['findings'])

    def test_head_conflict_then_the_name_absent_then_ok_passes_c0(self):
        v = self.snapshot([], [[], ['s1']], ['unknown', 'ok'])
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])
        self.assertEqual(v['C6']['verdict'], 'PASS', v['C6'])
        self.assertTrue(any('(attempt 1, replaced by a later attempt) placed did not' in x for x in v['C6']['findings']), v['C6'])

    def test_red_head_conflict_with_no_observation_after_it_fails_c0(self):
        v = self.snapshot([], [None], ['unknown'])
        self.assertEqual(v['C0']['verdict'], 'FAIL', v['C0'])
        self.assertEqual(v['C0']['findings'], ['outcome unknown: snapshot v1 seq 4: ' + CONFLICT], v['C0'])
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])   # and C6 does not resolve it either

    def test_red_a_third_state_fails_c0(self):
        v = self.snapshot(['s0'], [[]], ['unknown'])
        self.assertEqual(v['C0']['verdict'], 'FAIL', v['C0'])
        self.assertEqual(v['C0']['findings'], ['outcome unknown: snapshot v1 seq 4: ' + CONFLICT + ' (third)'], v['C0'])
        self.assertTrue(any(x.startswith('unknown in a third state: seq 4 snapshot v1') for x in v['C6']['findings']), v['C6'])

    def test_c0_and_c6_call_one_resolution(self):
        # A mutant resolution that resolves nothing: C0 and C6 both stop
        # resolving the placed unknown (they cannot disagree).
        with mock.patch.object(hc, 'resolve_unknown', lambda recs, ops_, inv, comp, points, earlier, **kw: ('n', 'unresolved', ['x'], [], 0, None)):
            v = self.snapshot([], [['s1']], ['unknown'])
        self.assertEqual(v['C0']['verdict'], 'FAIL', v['C0'])
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])



def cut_obs(position=9, current=0, kind='idle', holder='a-v1/r1', epoch=1, state='', gen=3, session='s-1'):
    """A volume observation recording HEAD and head_diag (current None: no
    image committed; kind the HEAD Activity, its session named when open)."""
    d = head_diag(kind=kind, session='' if kind == 'idle' else session, position=position, current=current)
    if current is None:
        d['current'] = None
    res = live(holder=holder, epoch=epoch, state=state)
    res['head']['gen'] = gen
    return dict(res, head_diag=d)


CUT_UNKNOWN = ('cut', 'v1', {}, 'unknown', {'detail': 'ops chunk cut: no answer'})
CUT_OK = ('cut', 'v1', {}, 'ok', {})
ATTACH_OFF = ('attach', 'v1', {'chunk_capture_interval': '0', 'chunk_snapshot_schedule': 'off'}, 'ok', {})
STOP_TERM = ('kill', '', {'process': 'blockvolume:0', 'volume': 'v1', 'pid': 42, 'signal': 'TERM'}, 'ok', {})
RESTART_V1 = ('restart', '', {'process': 'blockvolume:0', 'volume': 'v1'}, 'ok', {})


def with_header(recs, loop):
    """recs with a run header recording product_loop_interval `loop` before
    the end record (None: no header)."""
    if loop is None:
        return recs
    end = recs.pop()
    recs.append({'seq': end['seq'], 'kind': 'observe', 'client': 'runner', 'verb': 'run_header', 'volume': '', 'mono_ns': end['mono_ns'],
                 'result': {'product_loop_interval': loop}})
    end['seq'] += 1
    end['mono_ns'] += 1
    recs.append(end)
    return recs


class CutPlacement(unittest.TestCase):
    """An unknown cut is placed by its checks.json head_commit row: HEAD's
    Position, Current and Activity (head_diag) against the observation right
    before its invoke, read at the observations of its volume after it until
    the first idle one; never HEAD's generation. Three resolved answers
    (took effect, did not, superseded) pass C0; not placed (coverage) or a
    third state (violation) fails it."""

    def check(self, before, afters, pre=(ATTACH_OFF,), mid=(), post=(), loop=''):
        """afters: the observations after the cut, in order; post: steps
        between the cut and the first of them; mid: between the observation
        before it and it; loop: the run header's product_loop_interval
        (None: no header)."""
        steps = [('healthy', True)] + list(pre) + [('obs', 'v1', before)] + list(mid) + [CUT_UNKNOWN] + list(post)
        steps += [('obs', 'v1', a) for a in afters]
        return hc.check(dump(with_header(m2(*steps), loop)))

    def assert_c0(self, v, want, contains=None):
        self.assertEqual(v['C0']['verdict'], want, v['C0'])
        if contains:
            self.assertTrue(any(contains in x for x in v['C0']['findings'] + v['C6']['findings']), (v['C0'], v['C6']))
        return v

    # The controls of the ruling.
    def test_control_committed_with_its_answer_dropped_took_effect(self):
        v = self.assert_c0(self.check(cut_obs(9, 0), [cut_obs(12, 7, gen=4)]), 'PASS',
                           'cut v1 placed took effect: by HEAD: Position 9 -> 12, Current moved')
        self.assertEqual(v['C0']['judged'], 2)   # the attach and the cut

    def test_control_cancelled_before_its_commit_did_not_once_rolled_back(self):
        # Its session began (generation up, snap open), then was rolled back
        # (generation up again, idle), Position and Current as before.
        v = self.check(cut_obs(9, 0, gen=3), [cut_obs(9, 0, kind='snap', gen=4), cut_obs(9, 0, gen=5)])
        self.assert_c0(v, 'PASS', 'cut v1 placed did not: by HEAD: Position 9 and Current unchanged, activity idle (no commit) (at observation seq 8')

    def test_control_an_observation_while_the_session_is_open_leaves_it_unresolved(self):
        v = self.check(cut_obs(9, 0, gen=3), [cut_obs(9, 0, kind='snap', gen=4)])
        self.assert_c0(v, 'FAIL', 'the history ends still in flight: by HEAD: activity snap(s-1) open at Position 9')
        self.assertEqual(v['C0']['findings'], ['outcome unknown: cut v1 seq 5: ops chunk cut: no answer'], v['C0'])

    def test_control_restart_then_an_idle_advanced_position_took_effect(self):
        # The step after the unknown cut is its holder's stop and restart
        # (T5); the late CAS landed: the first idle observation after the
        # restart (a new epoch: the start's claim) shows Position advanced.
        steps = [('healthy', True), ATTACH_OFF, ('obs', 'v1', cut_obs(9, 0, gen=3)), CUT_UNKNOWN,
                 ('obs', 'v1', cut_obs(9, 0, kind='snap', gen=4)), STOP_TERM, RESTART_V1, ('healthy', True),
                 ('obs', 'v1', cut_obs(12, 7, gen=6, epoch=2))]
        v = hc.check(dump(m2(*steps)))
        self.assert_c0(v, 'PASS', 'cut v1 placed took effect: by HEAD: Position 9 -> 12, Current moved')

    def test_control_restart_then_rolled_back_did_not(self):
        steps = [('healthy', True), ATTACH_OFF, ('obs', 'v1', cut_obs(9, 0, gen=3)), CUT_UNKNOWN,
                 ('obs', 'v1', cut_obs(9, 0, kind='snap', gen=4)), STOP_TERM, RESTART_V1, ('healthy', True),
                 ('obs', 'v1', cut_obs(9, 0, gen=5))]
        self.assert_c0(hc.check(dump(m2(*steps))), 'PASS', 'cut v1 placed did not')

    def test_control_a_later_ok_cut_supersedes_it(self):
        v = self.check(cut_obs(9, 0), [cut_obs(12, 7)], post=[CUT_OK])
        self.assert_c0(v, 'PASS', 'cut v1 placed superseded: superseded by seq 7 cut (ok) before observation seq 9')

    def test_control_the_history_ends_with_the_session_open_is_coverage(self):
        steps = [('healthy', True), ATTACH_OFF, ('obs', 'v1', cut_obs(9, 0)), CUT_UNKNOWN,
                 ('obs', 'v1', cut_obs(9, 0, kind='snap')), STOP_TERM]
        self.assert_c0(hc.check(dump(m2(*steps))), 'FAIL', 'the history ends still in flight')

    # Never the generation.
    def test_red_a_generation_rise_alone_is_not_a_commit(self):
        self.assert_c0(self.check(cut_obs(9, 0, gen=3), [cut_obs(9, 0, gen=5)]), 'PASS', 'placed did not')
        self.assert_c0(self.check(cut_obs(9, 0, gen=3), [cut_obs(9, 0, kind='snap', gen=9)]), 'FAIL', 'still in flight')

    def test_a_first_image_took_effect(self):
        self.assert_c0(self.check(cut_obs(0, None), [cut_obs(4, 7)]), 'PASS', 'placed took effect')

    def test_the_root_alone_moving_took_effect(self):
        self.assert_c0(self.check(cut_obs(9, 0), [cut_obs(9, 7)]), 'PASS', 'Position 9 -> 9, Current moved')

    def test_a_moved_position_under_an_open_session_reads_on(self):
        # Decided at the first idle observation, not before.
        v = self.check(cut_obs(9, 0), [cut_obs(12, 7, kind='snap'), cut_obs(12, 7)])
        self.assert_c0(v, 'PASS', 'placed took effect: by HEAD: Position 9 -> 12, Current moved (at observation seq 8')

    def test_writes_before_and_after_it_and_another_volume_do_not_unplace_it(self):
        v = self.check(cut_obs(9, 0), [cut_obs(12, 7)], mid=[w(0, A)], post=[w(1, A), ('snapshot', 'v2', {'name': 's'}, 'ok', {})])
        self.assert_c0(v, 'PASS', 'placed took effect')

    def test_a_refused_later_cut_is_no_cut(self):
        refused = ('cut', 'v1', {'expect': 'refused'}, 'refused', {'detail': 'volume_not_served'})
        self.assert_c0(self.check(cut_obs(9, 0), [cut_obs(12, 7)], post=[refused]), 'PASS', 'placed took effect: by HEAD')

    def test_a_later_snapshot_supersedes_it(self):
        v = self.check(cut_obs(9, 0), [cut_obs(12, 7)], post=[('snapshot', 'v1', {'name': 's2'}, 'ok', {})])
        self.assert_c0(v, 'PASS', 'placed superseded: superseded by seq 7 snapshot (ok)')

    # Not placed (coverage), or a third state (violation).
    def test_red_an_unknown_later_cut_explains_nothing(self):
        self.assert_c0(self.check(cut_obs(9, 0), [cut_obs(12, 7)], post=[CUT_UNKNOWN]), 'FAIL', 'answered unknown: it explains nothing')

    def test_red_capture_on_or_not_named_is_not_placed(self):
        for pre in ([('attach', 'v1', {'chunk_capture_interval': '5m', 'chunk_snapshot_schedule': 'off'}, 'ok', {})],
                    [('attach', 'v1', {}, 'ok', {})], []):
            self.assert_c0(self.check(cut_obs(9, 0), [cut_obs(12, 7)], pre=pre), 'FAIL', 'may commit beside it')

    def test_control_a_snapshot_schedule_not_off_is_not_placed(self):
        # The product's own scheduled snapshot (daily:7 by default) commits
        # HEAD with no operation in the history: the attach records the
        # schedule, and a schedule other than off (or none recorded) is not
        # placed.
        for sched in ({'chunk_snapshot_schedule': 'daily:7'}, {}):
            pre = [('attach', 'v1', dict({'chunk_capture_interval': '0'}, **sched), 'ok', {})]
            self.assert_c0(self.check(cut_obs(9, 0), [cut_obs(12, 7)], pre=pre), 'FAIL',
                           'a scheduled snapshot (chunk_snapshot_schedule daily:7' if sched else 'records no chunk_snapshot_schedule')
        self.assert_c0(self.check(cut_obs(9, 0), [cut_obs(12, 7)]), 'PASS', 'placed took effect')

    def test_control_another_holder_with_the_loop_on_is_not_placed(self):
        v = self.check(cut_obs(9, 0), [cut_obs(12, 7, holder='b-v1/r1', epoch=2)], loop='30s')
        self.assert_c0(v, 'FAIL', 'with the product loop on (it may move the volume itself)')
        self.assertNotIn('(third)', ' '.join(v['C0']['findings']))

    def test_control_another_holder_with_the_loop_off_is_a_violation(self):
        v = self.check(cut_obs(9, 0), [cut_obs(12, 7, holder='b-v1/r1', epoch=2)], loop='')
        self.assert_c0(v, 'FAIL', '(third)')
        self.assert_c0(v, 'FAIL', 'with the product loop off and no operation of the history moving it')

    def test_another_holder_after_a_move_is_superseded(self):
        move = ('move', 'v1', {'from': 'a-v1', 'to': 'b-v1', 'epoch': 1, 'request': 'v1-move-1'}, 'ok', {})
        self.assert_c0(self.check(cut_obs(9, 0), [cut_obs(12, 7, holder='b-v1/r1', epoch=2)], post=[move], loop=''), 'PASS', 'placed superseded')

    def test_another_holder_without_a_loop_header_is_not_placed(self):
        v = self.check(cut_obs(9, 0), [cut_obs(12, 7, holder='b-v1/r1', epoch=2)], loop=None)
        self.assert_c0(v, 'FAIL', 'the history does not record whether the product loop is on')

    def test_red_without_the_row_the_cut_has_no_rule(self):
        with mock.patch.object(hc, 'PLACED_BY_OBSERVATION', tuple(x for x in hc.PLACED_BY_OBSERVATION if x != 'cut')):
            v = self.check(cut_obs(9, 0), [cut_obs(12, 7)])
        self.assert_c0(v, 'FAIL', '(unruled)')

    def test_red_no_observation_after_it(self):
        self.assert_c0(self.check(cut_obs(9, 0), []), 'FAIL', 'no observation of v1 after it')

    def test_red_no_observation_before_it(self):
        steps = [('healthy', True), ATTACH_OFF, CUT_UNKNOWN, ('obs', 'v1', cut_obs(12, 7))]
        self.assert_c0(hc.check(dump(m2(*steps))), 'FAIL', 'no observation of v1 before it')

    def test_red_an_operation_outside_the_row_between(self):
        self.assert_c0(self.check(cut_obs(9, 0), [cut_obs(12, 7)], post=[ATTACH_OFF]),
                       'FAIL', 'seq 7 attach ran between it and observation seq 9')
        self.assert_c0(self.check(cut_obs(9, 0), [cut_obs(12, 7)], mid=[CUT_OK]), 'FAIL', 'no observation right before it')

    def test_red_position_back_current_lost_state_changed_are_third_states(self):
        for after in (cut_obs(5, 0), cut_obs(9, None), cut_obs(12, 7, state='detached')):
            self.assert_c0(self.check(cut_obs(9, 0), [after]), 'FAIL', '(third)')


    def test_red_head_diag_not_recorded_waits_for_the_field(self):
        # No position recorded: the row waits; it never falls back to the
        # generation, however far that moved.
        before, after = cut_obs(9, 0), cut_obs(9, 0, gen=30)
        for d in (before['head_diag'], after['head_diag']):
            del d['position']
        self.assert_c0(self.check(before, [after]), 'FAIL', 'the row waits for them')
        self.assert_c0(self.check(live(), [live()]), 'FAIL', 'not recorded')


class MainOnly(unittest.TestCase):
    """The command line: --only writes and prints only the --checkers set
    (a scenario whose pass line is exactly that set), and a required
    checker that does not PASS is named on stderr too (a scenario's exec
    step shows only stderr)."""

    def run_main(self, recs, *flags):
        import io
        import tempfile
        with tempfile.TemporaryDirectory() as d:
            hist, out = Path(d) / 'h.jsonl', Path(d) / 'v.json'
            hist.write_text('\n'.join(dump(recs)) + '\n', encoding='utf-8')
            err, std = io.StringIO(), io.StringIO()
            with mock.patch('sys.stdout', std), mock.patch('sys.stderr', err):
                code = hc.main([str(hist), '--json', str(out)] + list(flags))
            self.stdout = std.getvalue()
            return code, json.loads(out.read_text(encoding='utf-8')), err.getvalue()

    def test_a_blocked_checker_decides_nothing_and_the_run_says_not_verified(self):
        # VF has no verify to judge here (FAIL, not exercised): blocked, it
        # still runs and is written, marked, and the summary says so.
        why = 'verify misreads the production layout until product PR #709'
        code, v, err = self.run_main(self.recs([cut_obs(12, 7)]), '--checkers', 'C0,C6,VF', '--only', '--blocked', 'VF=' + why)
        self.assertEqual(code, 0, (v, err))
        self.assertEqual((v['VF']['verdict'], v['VF']['blocked']), ('FAIL', why), v['VF'])
        self.assertIn('VF BLOCKED: did not judge (%s); its own verdict FAIL' % why, self.stdout)
        self.assertIn('NOT VERIFIED by VF: VF blocked (%s)' % why, self.stdout)
        self.assertIn('NOT VERIFIED by VF', err)

    def test_red_unblocked_the_same_run_fails(self):
        code, v, err = self.run_main(self.recs([cut_obs(12, 7)]), '--checkers', 'C0,C6,VF', '--only')
        self.assertEqual(code, 1)
        self.assertNotIn('blocked', v['VF'])
        self.assertIn('required checker(s) not PASS: VF FAIL', err)

    def test_red_a_blocked_name_must_be_a_checker_with_a_reason(self):
        for b in ('XX=why', 'VF=', 'VF'):
            with self.assertRaises(SystemExit):
                with mock.patch('sys.stderr'):
                    self.run_main(self.recs([cut_obs(12, 7)]), '--checkers', 'C0', '--blocked', b)

    def recs(self, afters):
        steps = [('healthy', True), ATTACH_OFF, ('obs', 'v1', cut_obs(9, 0)), CUT_UNKNOWN] + [('obs', 'v1', x) for x in afters]
        return with_header(m2(*steps), '')

    def test_only_marks_the_gating_set_and_drops_nothing(self):
        # r2.527: every checker appears in checks.json and in the summary; the
        # non-gating ones here hold coverage gaps only (not exercised), which
        # do not fail the run.
        code, v, err = self.run_main(self.recs([cut_obs(12, 7)]), '--checkers', 'C0,C6', '--only')
        self.assertEqual(sorted(v), sorted(hc.CHECKERS))
        self.assertEqual((v['AW']['verdict'], v['AW']['fail_kind']), ('FAIL', 'coverage'), v['AW'])
        self.assertEqual((code, err), (0, ''))
        self.assertEqual(sorted(l.split()[0] for l in self.stdout.splitlines()), sorted(hc.CHECKERS))
        self.assertIn('AW FAIL (coverage) (non-gating)', self.stdout)

    def test_red_a_violation_outside_the_pass_line_fails_the_run(self):
        # A planted violation in an unlisted checker: an await that requires a
        # later expiry timed out (AW's violation).
        recs = self.recs([cut_obs(12, 7)])
        end = recs.pop()
        recs.append({'seq': end['seq'], 'kind': 'observe', 'client': 'runner', 'verb': 'await', 'volume': 'v1', 'mono_ns': end['mono_ns'],
                     'result': dict(AW_OK, outcome='unknown', why='workspace.lease expiry_ns stayed 100 for 1m0s', to='')})
        end['seq'] += 1
        end['mono_ns'] += 1
        recs.append(end)
        code, v, err = self.run_main(recs, '--checkers', 'C0,C6', '--only')
        self.assertEqual(code, 1, (v['AW'], err))
        self.assertEqual(v['AW']['fail_kind'], 'violation', v['AW'])
        self.assertIn('AW FAIL (non-gating): a violation', err)
        self.assertTrue(any(l.startswith('AW FAIL (non-gating)') for l in self.stdout.splitlines()), self.stdout)
        # The same violation with AW blocked: the run does not fail, and the
        # summary says NOT VERIFIED.
        code, v, err = self.run_main(recs, '--checkers', 'C0,C6', '--only', '--blocked', 'AW=a known product defect')
        self.assertEqual(code, 0, err)
        self.assertEqual(v['AW']['blocked'], 'a known product defect')
        self.assertIn('NOT VERIFIED by AW', self.stdout)
        self.assertIn('NOT VERIFIED by AW', err)

    def test_red_a_required_failure_is_named_on_stderr(self):
        code, v, err = self.run_main(self.recs([cut_obs(9, 0, kind='snap')]), '--checkers', 'C0,C6', '--only')
        self.assertEqual(code, 1)
        self.assertEqual(v['C0']['verdict'], 'FAIL', v['C0'])
        self.assertIn('required checker(s) not PASS: C0 FAIL', err)

    def test_red_only_without_checkers_is_refused(self):
        with self.assertRaises(SystemExit):
            with mock.patch('sys.stderr'):
                self.run_main(self.recs([cut_obs(12, 7)]), '--only')


def rg_1h_history(unread_listing=False, end_s=3701):
    """A 1 h run's resource samples (the product reader's shape): one holder
    lifetime and volume v01 sampled every minute, so every RG series is
    short on span after its warm-up and RG answers UNKNOWN for that alone.
    unread_listing: every third volume sample's listing unread (no window
    declared), a finding other than the span. end_s: the end record's time
    on the history's clock, seconds after the sampler's start."""
    recs, base, sec = [], 100 * 10 ** 9, 10 ** 9

    def add(r, t):
        recs.append(dict(r, seq=len(recs) + 1, mono_ns=base + int(t * sec)))
    add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sampling_start',
         'result': {'interval_seconds': 60, 'start_token': 't1'}}, 0)
    for i in range(61):
        add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sample', 'volume': 'v01',
             'result': {'kind': 'holder', 'state': 'active', 'holder': 'blockvolume-h1', 'server': 'h1', 'pid': 11,
                        'start': '22', 'volume': 'v01', 'rss_bytes': 50 << 20, 'heap_inuse_bytes': 10 << 20, 'fds': 20,
                        'threads': 12, 'wal_retained_lsns': 5, 'store_allocated_bytes': 4096,
                        'store_apparent_bytes': 4096, 'store_block_bytes': 4096, 'tick': i + 1}}, i * 60)
        vol = {'kind': 'volume', 'state': 'active', 'volume': 'v01', 'objects': 100, 'tick': i + 1}
        if unread_listing and i % 3 == 0:
            vol = {'kind': 'volume', 'state': 'unread', 'volume': 'v01', 'tick': i + 1}
        add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sample', 'volume': 'v01', 'result': vol}, i * 60 + 0.1)
    add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sampling_end',
         'result': {'stopped_by': 'until', 'samples': 122, 'start_token': 't1'}}, 3700)
    add({'kind': 'end', 'result': {'open_invocations': 0}}, end_s)
    return recs


class MainRgShort(unittest.TestCase):
    """The 1 h smoke row (soak-24h.yaml rg_short): --rg-short with the
    declared --window. An RG that is UNKNOWN for the span alone (the same
    predicate soak_verdict.py's row uses) does not fail the run, and its
    line says so; any other RG finding still fails it; the switch is refused
    on a window, or a recorded run, long enough for RG to judge."""

    def run_main(self, recs, *flags):
        with tempfile.TemporaryDirectory() as d:
            hist, out = Path(d) / 'h.jsonl', Path(d) / 'v.json'
            hist.write_text('\n'.join(json.dumps(r) for r in recs) + '\n', encoding='utf-8')
            err, std = io.StringIO(), io.StringIO()
            with mock.patch('sys.stdout', std), mock.patch('sys.stderr', err):
                try:
                    code = hc.main([str(hist), '--json', str(out), '--checkers', 'RG'] + list(flags))
                except SystemExit as e:
                    code = e.code
            self.stdout = std.getvalue()
            v = json.loads(out.read_text(encoding='utf-8')) if out.exists() else None
            return code, v, err.getvalue()

    def rg_line(self):
        return [l for l in self.stdout.splitlines() if l.startswith('RG ')]

    def test_green_rg_unknown_for_the_span_alone_passes_the_1h_row(self):
        code, v, err = self.run_main(rg_1h_history(), '--rg-short', '--window', '3600')
        self.assertEqual(code, 0, (err, self.stdout))
        self.assertEqual(v['RG']['verdict'], 'UNKNOWN')
        self.assertNotIn('required checker(s) not PASS', err)
        line = self.rg_line()
        self.assertEqual(len(line), 1, self.stdout)
        self.assertTrue(line[0].startswith('RG UNKNOWN (the 1 h row: not judgeable at 1 h)'), line)

    def test_red_the_same_history_without_the_switch_fails(self):
        code, v, err = self.run_main(rg_1h_history())
        self.assertEqual(code, 1)
        self.assertIn('required checker(s) not PASS: RG UNKNOWN', err)
        self.assertNotIn('the 1 h row', self.stdout)

    def test_red_another_rg_finding_fails_the_1h_row(self):
        # A listing unread outside any declared window: not the span.
        code, v, err = self.run_main(rg_1h_history(unread_listing=True), '--rg-short', '--window', '3600')
        self.assertEqual(code, 1, self.stdout)
        self.assertIn('required checker(s) not PASS: RG UNKNOWN', err)
        self.assertIn('listing unread', err)
        self.assertNotIn('the 1 h row: not judgeable', self.stdout)

    def test_red_the_switch_is_refused_on_a_window_rg_can_judge(self):
        for w in ('10800', '86400'):
            code, v, err = self.run_main(rg_1h_history(), '--rg-short', '--window', w)
            self.assertEqual(code, 2, (w, err))
            self.assertIn('refused', err)
            self.assertIn('long enough for RG to judge', err)

    def test_red_the_switch_is_refused_on_a_long_recorded_run(self):
        code, v, err = self.run_main(rg_1h_history(end_s=3 * 3600), '--rg-short', '--window', '3600')
        self.assertEqual(code, 2, err)
        self.assertIn('long enough for RG to judge', err)

    def test_red_the_switch_needs_the_window(self):
        code, v, err = self.run_main(rg_1h_history(), '--rg-short')
        self.assertEqual(code, 2, err)
        self.assertIn('--window', err)

    def test_red_a_seeded_rg_pass_fails_the_1h_row(self):
        # A 1 h run cannot give RG PASS (soak_verdict.py's row rejects it as
        # not a 1 h answer): seeded, the switch fails the step.
        seeded = {'RG': lambda recs: {'verdict': 'PASS', 'judged': 6, 'findings': []}}
        with mock.patch.dict(hc.CHECKERS, seeded):
            code, v, err = self.run_main(rg_1h_history(), '--rg-short', '--window', '3600')
        self.assertEqual(v['RG']['verdict'], 'PASS', v['RG'])
        self.assertEqual(code, 1, (err, self.stdout))
        self.assertIn('RG answered PASS, not UNKNOWN', err)
        self.assertNotIn('the 1 h row: not judgeable', self.stdout)

    def test_red_a_blocked_rg_fails_the_1h_row(self):
        # --blocked does not bypass the predicate on the 1 h row.
        code, v, err = self.run_main(rg_1h_history(unread_listing=True), '--rg-short', '--window', '3600',
                                     '--blocked', 'RG=control')
        self.assertEqual(code, 1, (err, self.stdout))
        self.assertIn('RG blocked (control)', err)
        code, v, err = self.run_main(rg_1h_history(), '--rg-short', '--window', '3600', '--blocked', 'RG=control')
        self.assertEqual(code, 1, (err, self.stdout))

    def test_red_the_switch_needs_rg_in_the_deciding_set(self):
        code, v, err = self.run_main(rg_1h_history(), '--rg-short', '--window', '3600', '--checkers', 'C0')
        self.assertEqual(code, 2, (err, self.stdout))
        self.assertIn('refused', err)
        self.assertIn('RG', err)

    def test_the_scenario_passes_the_switch_to_the_checkers_step(self):
        y = Path(__file__).resolve().parent.parent / 'scenarios' / 'v3block' / 'soak-24h.yaml'
        s = y.read_text(encoding='utf-8')
        step = s[s.index('env.CHECK: "{{ runner_src }}/checkers/history_check.py"'):]
        step = step[:step.index('- action:')]
        self.assertIn('env.RG_SHORT: "{{ rg_short }}"', step)
        self.assertIn('$([ "$RG_SHORT" = true ] && echo --rg-short --window "{{ soak_window_seconds }}")', step)

    def test_one_predicate_shared_with_the_verdict(self):
        # soak_verdict.py's 1 h row decides with history_check's predicate,
        # not a copy of it.
        import soak_verdict as sv
        with tempfile.TemporaryDirectory() as d:
            out = Path(d) / 'c.json'
            out.write_text(json.dumps({'RG': {'verdict': 'UNKNOWN'}}), encoding='utf-8')
            with mock.patch.object(hc, 'rg_span_only', return_value=(False, ['seeded'])) as m:
                self.assertEqual(sv.judge_rg_short(str(out), ('rss',), {('rss', 'o')}), (False, ['seeded']))
            m.assert_called_once_with({'verdict': 'UNKNOWN'}, ('rss',), {('rss', 'o')})
        self.assertIs(sv.RG_SHORT_MAX_WINDOW_S, hc.RG_SHORT_MAX_WINDOW_S)


def bl_obs(roots, current=1, snaps=(), pool=4, segs=None):
    """An observation whose listing holds root/<hex> for each of roots (the
    byte each 32-byte hash repeats), segs segments (default one per root)
    and pool chunks, and whose head_diag names current and snaps."""
    hexof = lambda b: bytes([b] * 32).hex()
    files = ['HEAD', 'VOLUME'] + ['root/' + hexof(b) for b in roots] + ['seg/0-%d' % i for i in range(len(roots) if segs is None else segs)]
    files += ['pool/0/%d-x' % i for i in range(pool)]
    d = {'current': {'Hash': [current] * 32}, 'snapshots': {('s%d' % b): {'Root': {'Hash': [b] * 32}} for b in snaps} or None,
         'position': 9, 'activity': {'kind': 'idle', 'session': ''}, 'claim_id': 'c'}
    return dict(live(), files=files, head_diag=d)


def reclock(recs):
    """renumber, and each record's clock its new seq (records were added)."""
    renumber(recs)
    for r in recs:
        r['mono_ns'] = r['seq']
        if 'from_mono_ns' in r:
            r['from_mono_ns'] = r['seq'] - 1
    return recs


def with_install(recs, at):
    """recs with an observe binary_install record inserted before index at."""
    recs.insert(at, {'seq': 0, 'kind': 'observe', 'client': 'runner', 'verb': 'binary_install', 'volume': '', 'mono_ns': 0,
                     'result': {'name': 'blockmaster'}})
    return reclock(recs)


def bl_corpus():
    recs = with_install(m2(('healthy', True), ('obs', 'v1', bl_obs([1, 2], current=2))), 2)
    end = recs.pop()
    recs += [{'seq': 0, 'kind': 'observe', 'client': 'c1', 'verb': 'maintenance', 'volume': 'v1', 'mono_ns': 0, 'result': maint(1, 2, roots=1)},
             {'seq': 0, 'kind': 'observe', 'client': 'c1', 'verb': 'maintenance', 'volume': 'v1', 'mono_ns': 0, 'result': maint(2, 0)},
             {'seq': 0, 'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': 'v1', 'mono_ns': 0, 'result': bl_obs([2], current=2)}, end]
    return reclock(recs)


def maint(passes, removed, error='', present=True, roots=0):
    """A maintenance observation's result (the holder status's maintenance
    loop): passesOk passes, the last one removed removed objects."""
    if not present:
        return {'maintenance': {'present': False}}
    last = None if passes == 0 else {'atNs': 1, 'planned': 9, 'removed': removed, 'removedRoots': roots, 'removedSegments': 0,
                                     'removedChunks': removed - roots, 'error': error}
    m = {'present': True, 'passesOk': passes, 'inProgress': False, 'currentStartNs': 0}
    if last:
        m['lastPass'] = last
    return {'maintenance': m}


class BL(unittest.TestCase):
    """BL: the backlog the old build leaves (the last observation of each
    volume before the first binary swap, its unreachable roots counted
    against HEAD), and the first new-build cleaning: after a maintenance
    observation of a completed pass that removed nothing, the volume's next
    observation must hold fewer unreachable roots."""

    def bl(self, before, after=(), install=True):
        """before: (volume, observation) before the swap; after: (verb,
        volume, result) records after it."""
        steps = [('healthy', True)] + [('obs', v, o) for v, o in before]
        recs = m2(*steps)
        if install:
            recs = with_install(recs, len(recs) - 1)
        if after:
            end = recs.pop()
            for verb, v, o in after:
                recs.append({'seq': 0, 'kind': 'observe', 'client': 'c1', 'verb': verb, 'volume': v, 'mono_ns': 0, 'result': o})
            recs.append(end)
            reclock(recs)
        return hc.check(dump(recs))['BL']

    BACKLOG = [('v1', bl_obs([1, 2, 3], current=3)), ('v2', bl_obs([5, 6, 7], current=7, snaps=[5]))]

    def test_the_cleaning_removes_the_backlog_to_zero(self):
        # The rc.1 bar: the first new-build pass (count 1) removes roots and
        # segments, a later pass removes nothing, and no unreachable root
        # is left.
        after = [('maintenance', 'v1', maint(1, 4, roots=2)), ('maintenance', 'v1', maint(2, 0)), ('observe', 'v1', bl_obs([3], current=3)),
                 ('maintenance', 'v2', maint(1, 3, roots=1)), ('maintenance', 'v2', maint(2, 0)), ('observe', 'v2', bl_obs([5, 7], current=7, snaps=[5]))]
        v = self.bl(self.BACKLOG, after)
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 2), v)
        self.assertIn('v1 before the upgrade (observation seq 2): root 3 (unreachable 2), seg 3, pool 4', v['findings'])
        self.assertTrue(any(x.startswith('v1: first pass (seq 5) removed 2 roots and segments; passesOk 2, last pass removed 0')
                            and x.endswith('root 1 (unreachable 0), seg 1, pool 4') for x in v['findings']), v)

    def test_red_a_backlog_left_after_a_clean_pass(self):
        # Shrunk but not to zero: the bar is zero.
        after = [('maintenance', 'v1', maint(1, 4, roots=1)), ('maintenance', 'v1', maint(2, 0)), ('observe', 'v1', bl_obs([2, 3], current=3))]
        v = self.bl(self.BACKLOG[:1], after)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'][0].startswith('v1: the backlog is not cleaned to zero: 2 unreachable before the upgrade, 1 after'), v)
        self.assertEqual((hc.kind_of(v['findings'][0]), v['fail_kind']), ('violation', 'violation'), v)

    def test_red_a_first_pass_that_removed_no_root_or_segment(self):
        # Chunks only (main's cleaning before PR #705): the backlog's roots stay.
        after = [('maintenance', 'v1', maint(1, 3, roots=0)), ('maintenance', 'v1', maint(2, 0)), ('observe', 'v1', bl_obs([3], current=3))]
        v = self.bl(self.BACKLOG[:1], after)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'][0].startswith('v1: the first new-build pass (seq 4) removed no root or segment of the backlog'), v)
        self.assertEqual((hc.kind_of(v['findings'][0]), v['fail_kind']), ('violation', 'violation'), v)

    def test_red_no_first_pass_or_no_clean_pass_is_not_judged(self):
        cases = {
            'status without the loop (main before PR #737)': [('maintenance', 'v1', maint(0, 0, present=False))],
            'the first pass never observed': [('maintenance', 'v1', maint(2, 0)), ('observe', 'v1', bl_obs([3], current=3))],
            'no later clean pass': [('maintenance', 'v1', maint(1, 4, roots=2)), ('maintenance', 'v1', maint(2, 1)), ('observe', 'v1', bl_obs([3], current=3))],
            'a failed later pass': [('maintenance', 'v1', maint(1, 4, roots=2)), ('maintenance', 'v1', maint(1, 0, error='boom'))],
        }
        for name, after in cases.items():
            v = self.bl(self.BACKLOG[:1], after)
            self.assertEqual(v['verdict'], 'FAIL', (name, v))
            self.assertTrue(v['findings'][0].startswith('v1: the cleaning not judged'), (name, v))

    def test_red_no_observation_after_the_clean_pass(self):
        v = self.bl(self.BACKLOG[:1], [('maintenance', 'v1', maint(1, 4, roots=2)), ('maintenance', 'v1', maint(2, 0))])
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('v1: the cleaning not judged: after the clean pass (seq 5): no observation after it', v['findings'])

    def test_red_no_unreachable_root_is_a_vacuous_cleaning(self):
        # The first T5 run's store: every root is HEAD's current or a snapshot's.
        v = self.bl([('v1', bl_obs([1, 2], current=2, snaps=[1]))])
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'][0].startswith('no volume holds an unreachable object before the upgrade'), v)

    def test_red_only_the_last_observation_before_the_upgrade_counts(self):
        v = self.bl([('v1', bl_obs([1, 2], current=2)), ('v1', bl_obs([2], current=2))])
        self.assertTrue(v['findings'][0].startswith('no volume holds an unreachable object'), v)
        v = self.bl([('v1', bl_obs([2], current=2))], after=[('observe', 'v1', bl_obs([1, 2], current=2))])
        self.assertTrue(v['findings'][0].startswith('no volume holds an unreachable object'), v)

    def test_red_no_upgrade_is_not_exercised(self):
        v = self.bl([('v1', bl_obs([1, 2], current=2))], install=False)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'][0].startswith('no upgrade in the history'), v)

    def test_an_observation_without_head_diag_is_not_counted(self):
        o = bl_obs([1, 2], current=2)
        del o['head_diag']
        v = self.bl([('v1', o)])
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('v1: not counted (observation seq 2): head_diag current and snapshots not recorded', v['findings'])


def aw_history(*results):
    """A history of await records (each result an await's), after one healthy
    observation."""
    recs = m2(('healthy', True))
    end = recs.pop()
    for res in results:
        recs.append({'seq': 0, 'kind': 'observe', 'client': 'runner', 'verb': 'await', 'volume': 'v1', 'mono_ns': 0, 'result': res})
    recs.append(end)
    return reclock(recs)


AW_OK = {'volume': 'v1', 'field': 'workspace.lease expiry_ns', 'from': '100', 'to': '250', 'tries': 3, 'outcome': 'ok', 'expect': 'later',
         'hold': 'workspace.holder', 'hold_from': 'r1@1', 'hold_to': 'r1@1'}


class AW(unittest.TestCase):
    """AW: a required wait (an await that states expect or hold) answered ok;
    M1's renewal of an old holder under the new master."""

    def aw(self, *results):
        return hc.check(dump(aw_history(*results)))['AW']

    def test_a_renewal_passes(self):
        v = self.aw(AW_OK)
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 1), v)

    def test_red_timeout_unreadable_and_earlier_fail(self):
        for why, outcome in (('workspace.lease expiry_ns stayed 100 for 1m0s', 'unknown'),
                             ('the field could not be read from any observation', 'unknown'),
                             ('workspace.lease expiry_ns moved from 100 to 90: not a later number', 'unknown')):
            v = self.aw(dict(AW_OK, outcome=outcome, why=why, to='90'))
            self.assertEqual(v['verdict'], 'FAIL', v)
            self.assertTrue(v['findings'][0].startswith('seq 2 await v1 workspace.lease expiry_ns (expect later, hold workspace.holder): unknown: ' + why), v)

    def test_an_await_requiring_nothing_is_not_judged_here(self):
        # C1's waits for a maintenance pass state no requirement: BL judges them.
        v = self.aw({'volume': 'v1', 'field': 'maintenance.passesOk', 'from': '0', 'tries': 2, 'outcome': 'unknown', 'why': 'stayed'})
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'][0].startswith('no await that requires a value'), v)


OLD_SHA, NEW_SHA = 'o' * 40, 'n' * 40


def nb_history(*steps):
    """steps: ('install', name, sha) an install record, or a launch:
    ('attach', vol, build) / ('restart', process, vol, build)."""
    recs = []
    for st in steps:
        n = len(recs)
        if st[0] == 'install':
            recs.append({'seq': n + 1, 'kind': 'observe', 'client': 'runner', 'verb': 'binary_install', 'volume': '', 'mono_ns': n + 1,
                         'result': {'name': st[1], 'product_sha': st[2]}})
            continue
        if st[0] == 'attach':
            verb, vol, args, build = 'attach', st[1], {}, st[2]
        else:
            verb, vol, args, build = 'restart', '', {'process': st[1], **({'volume': st[2]} if st[2] else {})}, st[3]
        recs.append({'seq': n + 1, 'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args, 'mono_ns': n + 1})
        recs.append({'seq': n + 2, 'kind': 'complete', 'of': n + 1, 'op': 'X.Y', 'verb': verb, 'volume': vol, 'mono_ns': n + 2, 'outcome': 'ok',
                     'result': {'build': build}})
    recs.append({'seq': len(recs) + 1, 'kind': 'end', 'mono_ns': len(recs) + 1})
    return recs


class NB(unittest.TestCase):
    """NB: every process a renamed-in binary starts has its last launch on
    that new build (the master, each volume's holder)."""

    def nb(self, *steps):
        return hc.check(dump(nb_history(*steps)))['NB']

    def test_every_process_on_the_new_build(self):
        v = self.nb(('attach', 'v1', OLD_SHA), ('attach', 'v2', OLD_SHA), ('install', 'blockmaster', NEW_SHA),
                    ('restart', 'blockmaster', '', NEW_SHA), ('install', 'blockvolume', NEW_SHA),
                    ('restart', 'blockvolume:0', 'v1', NEW_SHA), ('restart', 'blockvolume:1', 'v2', NEW_SHA))
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 3), v)

    def test_red_a_holder_never_restarted_after_the_rename(self):
        v = self.nb(('attach', 'v1', OLD_SHA), ('attach', 'v2', OLD_SHA), ('install', 'blockvolume', NEW_SHA),
                    ('restart', 'blockvolume:0', 'v1', NEW_SHA))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'][0].startswith('v2: its last launch (seq 3) is before blockvolume was renamed in (seq 5): still the old build'), v)

    def test_red_a_restart_on_another_build(self):
        v = self.nb(('attach', 'v1', OLD_SHA), ('install', 'blockvolume', NEW_SHA), ('restart', 'blockvolume:0', 'v1', OLD_SHA))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'][0].startswith('v1: its last launch (seq 4) runs build ' + OLD_SHA + ', not the new ' + NEW_SHA), v)

    def test_a_later_rename_to_another_build_ends_the_window(self):
        # D1, the mistaken downgrade: the old binary renamed back; the holder's
        # start on it is after the window and not the upgrade's.
        v = self.nb(('attach', 'v5', OLD_SHA), ('install', 'blockvolume', NEW_SHA), ('restart', 'blockvolume:4', 'v5', NEW_SHA),
                    ('install', 'blockvolume', OLD_SHA), ('restart', 'blockvolume:4', 'v5', OLD_SHA))
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 1), v)

    def test_red_no_rename_is_not_exercised(self):
        v = self.nb(('attach', 'v1', OLD_SHA))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'][0].startswith('no binary renamed in'), v)


class HolderBuildAcrossProfile(unittest.TestCase):
    """holder_builds (product_block): a CPU profile of the holder (verb
    cpu_profile: SIGUSR1 to its recorded identity) neither relaunches nor
    replaces it, so the build its launch established stays known across it;
    a real relaunch still clears it until that launch completes."""

    def builds(self, *steps):
        # steps: ('attach', build) | ('op', verb, args) | ('obs',) on v1;
        # answers the build of each observation, in order.
        recs, obs = [], []
        for st in steps:
            n = len(recs)
            if st[0] == 'obs':
                recs.append({'seq': n + 1, 'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': 'v1', 'mono_ns': n + 1, 'result': {}})
                obs.append(n + 1)
                continue
            if st[0] == 'attach':
                verb, vol, args, res = 'attach', 'v1', {}, {'build': st[1], 'pid': '4242', 'pid_start': '100'}
            elif st[0] == 'restart':
                verb, vol, args, res = 'restart', '', {'process': 'blockvolume:0', 'volume': 'v1'}, {'build': st[1], 'pid': '4343', 'pid_start': '200'}
            else:
                verb, vol, args, res = st[1], 'v1', st[2], {}
            recs.append({'seq': n + 1, 'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args, 'mono_ns': n + 1})
            recs.append({'seq': n + 2, 'kind': 'complete', 'of': n + 1, 'op': 'X.Y', 'verb': verb, 'volume': vol, 'mono_ns': n + 2, 'outcome': 'ok', 'result': res})
        got = pb.holder_builds(recs)
        return [got.get(s) for s in obs]

    def test_a_profile_keeps_the_build(self):
        self.assertIn('cpu_profile', pb.HOLDER_KEPT)
        got = self.builds(('attach', OLD_SHA), ('obs',), ('op', 'write', {'lba': 0}), ('obs',),
                          ('op', 'cpu_profile', {'phase': 'start'}), ('obs',), ('op', 'cut', {}), ('obs',),
                          ('op', 'cpu_profile', {'phase': 'stop'}), ('obs',), ('op', 'snapshot', {'name': 's1'}), ('obs',))
        self.assertEqual(got, [OLD_SHA] * 6)

    def test_a_heap_profile_keeps_the_build(self):
        # heap_profile (v3_op_heap_profile: a GET of the holder's lab heap
        # route) reads the holder and neither relaunches nor changes it.
        self.assertIn('heap_profile', pb.HOLDER_KEPT)
        got = self.builds(('attach', OLD_SHA), ('obs',), ('op', 'cut', {}), ('obs',),
                          ('op', 'heap_profile', {'status_addr': '127.0.0.1:20012', 'gc': True}), ('obs',), ('op', 'snapshot', {'name': 's1'}), ('obs',))
        self.assertEqual(got, [OLD_SHA] * 4)
        # A relaunch still clears it, and the restart's build is the one kept after.
        got = self.builds(('attach', OLD_SHA), ('obs',), ('op', 'kill', {'process': 'blockvolume:0', 'volume': 'v1', 'signal': 'TERM'}), ('obs',),
                          ('restart', NEW_SHA), ('obs',), ('op', 'heap_profile', {}), ('obs',))
        self.assertEqual(got, [OLD_SHA, None, NEW_SHA, NEW_SHA])

    def test_red_a_relaunch_still_clears_and_reestablishes_it(self):
        # A kill (not kept) clears it; the restart that completes ok on the
        # new build establishes that one; a profile after it keeps it.
        got = self.builds(('attach', OLD_SHA), ('obs',), ('op', 'cpu_profile', {'phase': 'start'}), ('obs',),
                          ('op', 'kill', {'process': 'blockvolume:0', 'volume': 'v1', 'signal': 'TERM'}), ('obs',),
                          ('restart', NEW_SHA), ('obs',), ('op', 'cpu_profile', {'phase': 'stop'}), ('obs',))
        self.assertEqual(got, [OLD_SHA, OLD_SHA, None, NEW_SHA, NEW_SHA])
        # An operation outside the kept verbs (a stop) still clears it.
        got = self.builds(('attach', OLD_SHA), ('obs',), ('op', 'stop', {}), ('obs',), ('op', 'cpu_profile', {'phase': 'start'}), ('obs',))
        self.assertEqual(got, [OLD_SHA, None, None])


class KillTouches(unittest.TestCase):
    """A holder kill or restart touches the volume its holder serves (the
    product's kill_scope): two observations of that volume around it are no
    baseline pair, while observations of another volume around it still
    are; a master kill or restart touches no volume."""

    def pairs(self, vol_obs, kill_args, verb='kill'):
        recs = history(('obs', vol_obs, 4, FILES), (verb, '', kill_args, 'ok'), ('obs', vol_obs, 5, FILES))
        return hc.baseline(hc.read_history(dump(recs)))

    def test_a_holder_kill_between_observations_of_its_own_volume_is_no_pair(self):
        checked, f = self.pairs('v1', {'process': 'blockvolume:0', 'volume': 'v1'})
        self.assertEqual((checked, f), (0, []))
        checked, f = self.pairs('v1', {'process': 'blockvolume:0', 'volume': 'v1'}, verb='restart')
        self.assertEqual((checked, f), (0, []))

    def test_red_the_same_kill_between_observations_of_another_volume_is_still_a_pair(self):
        checked, f = self.pairs('v2', {'process': 'blockvolume:0', 'volume': 'v1'})
        self.assertEqual(checked, 1)
        self.assertTrue(f and f[0].startswith('baseline: v2 changed with no operation on it'), f)

    def test_a_master_kill_resets_no_baseline(self):
        checked, f = self.pairs('v1', {'process': 'blockmaster'})
        self.assertEqual(checked, 1)
        self.assertTrue(f and f[0].startswith('baseline: v1 changed'), f)

    def test_a_kill_naming_no_volume_touches_every_volume(self):
        checked, f = self.pairs('v1', {'process': 'blockvolume:7'})
        self.assertEqual((checked, f), (0, []))


class AcrossMasterRestart(unittest.TestCase):
    """Keyed on the lease STATE (checks.json across_master_restart, its
    states' renews flags): while the lease is in a state that does not renew
    (revoking, expired) in both observations, its expiry is compared, step
    or no step, and is MONOTONE (equal or later, never earlier). Across a
    blockmaster restart it is at most the restart's wall time + TTL (30 s) +
    slack (2 s); across no restart at most the later reading's end in wall
    time + 1.5 x TTL + slack (47 s) at format level 0 (these histories show
    it: the holder attached at level 0; level 1 and no level shown are
    test_format_level's), the end from from_wall_ns, else from the history's
    fit, else unchecked. In a renewing state (granted at either) it is not
    compared. Every other kept fact equal."""

    LEVEL0 = {'chunk_stats': {'FormatV11': False, 'FormatLevelBehindVolume': False}}

    W = 1795836860000000000   # the restart's wall time, ns
    E = 1795836866594534158   # the expiry before it
    S = 10**9

    def text(self, state, expiry, validity, holder='r1@1', ack='r1@1 HEAD generation 14', epoch=1):
        return ['volume: v0 (query snapshot, not authority to serve)', 'replica: r1', 'epoch: %d' % epoch, 'lease state: %s' % state,
                'holder: %s (logical replica)' % holder, 'lease expiry_ns: %d; host validity_ns at query: %d' % (expiry, validity),
                'recorded ACK: %s' % ack, 'host: unknown (not recorded by the master); issued moves and bindings below are separate facts']

    def pair(self, after_expiry, states=('revoking', 'expired'), restart=True, wall=True, end_wall=None, bvalid=2, **after):
        """end_wall: the later observation's reading end in wall time; both
        observations then carry from_wall_ns (the earlier one 10 s before).
        Without it neither does, and the ceiling across no restart comes from
        the history's fit (bvalid: the earlier validity, 0 gives no fit when
        the later lease is expired)."""
        bstate, astate = states
        before = dict({'workspace': {'exit': 0, 'text': self.text(bstate, self.E, bvalid)}, 'dirs': WS['dirs'], 'snapshots': []}, **self.LEVEL0)
        later = dict({'workspace': {'exit': 0, 'text': self.text(astate, after_expiry, 0 if astate == 'expired' else 5, **after)}, 'dirs': WS['dirs'], 'snapshots': []}, **self.LEVEL0)
        steps = [('obs', 'v0', 1, FILES, before)]
        if restart:
            steps += [('kill', '', {'process': 'blockmaster'}, 'ok'), ('restart', '', {'process': 'blockmaster'}, 'ok')]
        steps += [('obs', 'v0', 1, FILES, later)]
        recs = history(*steps)
        for r in recs:
            if r['kind'] == 'complete' and r['verb'] == 'restart' and wall:
                r['result'] = {'started_wall_ns': self.W}
        if end_wall is not None:
            obs = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'observe']
            obs[0]['from_wall_ns'] = end_wall - 10 * self.S
            obs[-1]['from_wall_ns'] = end_wall - (obs[-1]['mono_ns'] - obs[-1]['from_mono_ns'])
        return hc.baseline(hc.read_history(dump(recs)))

    def changed(self, got):
        checked, f = got
        return checked == 1 and bool(f) and f[0].startswith('baseline: v0 changed with no operation on it (workspace')

    # A master restart re-arms every lease: its deadline becomes the restart's now + TTL
    # (core/authority/authority.go:330-336, reloadFromStore; the model's MasterRestart,
    # docs/spec/WorkspaceTakeover.tla:238-246: deadline' = now + TTL, the lease record kept, its
    # revoking flag with it). A lease printed expired (no validity) before the restart is printed
    # revoking after it when its record is a revoking one (cmd/sw-block/workspace_show.go:54-60).
    # The fault night's run 4, v05, observations 1535 and 1736: expired (validity 0) -> revoking
    # (validity 17.98 s), expiry 1796368488870511082 -> 1796368613764792676, a blockmaster kill and
    # restart (started_wall_ns 1796368583848487846) between them, every kept fact equal.
    # The ceiling's slack (2 s) rests on started_wall_ns being taken AFTER the reload: the runner
    # takes it right after the spawn returns (packs/v3block/faults.go:288), the spawn returns only
    # once every declared port listens (scenarios/v3block/m0-own.sh:66-67), and the master reloads
    # its store, re-arming the leases, before it binds its listener (core/host/master/host.go:247-252
    # and :381; core/authority/authority.go:280-281): deadline = the reload's now + TTL <= the wall
    # time + TTL. A slow start only makes the wall time later, so the ceiling only grows.
    def test_an_expired_lease_re_armed_revoking_by_a_restart_is_no_change(self):
        self.assertEqual(self.pair(self.W + 29 * self.S, ('expired', 'revoking'), bvalid=0), (1, []))
        self.assertEqual(self.pair(self.W + 32 * self.S, ('expired', 'revoking'), bvalid=0), (1, []))   # the ceiling itself

    def test_red_expired_to_revoking_without_a_restart_is_a_change(self):
        self.assertTrue(self.changed(self.pair(self.W + 29 * self.S, ('expired', 'revoking'), restart=False, bvalid=0)))
        # a restart whose wall time is not recorded: no allowance
        self.assertTrue(self.changed(self.pair(self.W + 29 * self.S, ('expired', 'revoking'), wall=False, bvalid=0)))

    def test_red_expired_to_revoking_outside_the_restarts_lease_is_a_change(self):
        for expiry in (self.W + 32 * self.S + 1, self.E - self.S, self.W - self.S):   # past the ceiling, earlier, before the restart
            self.assertTrue(self.changed(self.pair(expiry, ('expired', 'revoking'), bvalid=0)), expiry)

    def test_red_expired_to_revoking_with_another_kept_fact_changed_is_a_change(self):
        self.assertTrue(self.changed(self.pair(self.W + 29 * self.S, ('expired', 'revoking'), bvalid=0, ack='r1@1 HEAD generation 15')))
        self.assertTrue(self.changed(self.pair(self.W + 29 * self.S, ('expired', 'revoking'), bvalid=0, holder='r2@2')))

    # The C5 background form r0.1, rule 2 (supersedes the earlier ruling for an expiry inside the
    # restart's window only): a master restart re-arms every lease to its start + TTL
    # (core/authority/authority.go:330-336), and the printed word is derived (granted while validity is
    # left, cmd/sw-block/workspace_show.go:54-58), so a run-out lease reads granted for up to 30 s after
    # a restart. Soak 4a's ten pairs: a detached volume, one restart between, the later expiry W + 29.93 s.
    def test_red_expired_to_granted_inside_the_restarts_window_is_no_change(self):
        self.assertEqual(self.pair(self.W + 29 * self.S, ('expired', 'granted'), bvalid=0), (1, []))
        self.assertEqual(self.pair(self.W + 29930 * 10**6, ('expired', 'granted'), bvalid=0), (1, []))   # 4a's seq 93628 / 93781
        self.assertEqual(self.pair(self.W + 32 * self.S, ('expired', 'granted'), bvalid=0), (1, []))     # the window's end itself

    def test_expired_to_granted_past_the_window_or_with_no_restart_is_a_change(self):
        self.assertTrue(self.changed(self.pair(self.W + 33 * self.S, ('expired', 'granted'), bvalid=0)))
        self.assertTrue(self.changed(self.pair(self.W + 32 * self.S + 1, ('expired', 'granted'), bvalid=0)))
        self.assertTrue(self.changed(self.pair(self.W - self.S, ('expired', 'granted'), bvalid=0)))      # before the restart
        self.assertTrue(self.changed(self.pair(self.W + 29 * self.S, ('expired', 'granted'), restart=False, bvalid=0)))

    def test_expired_to_granted_with_another_holder_or_epoch_is_a_change(self):
        self.assertTrue(self.changed(self.pair(self.W + 29 * self.S, ('expired', 'granted'), bvalid=0, holder='r2@1')))
        self.assertTrue(self.changed(self.pair(self.W + 29 * self.S, ('expired', 'granted'), bvalid=0, epoch=2)))

    # 2c (r0.2): granted -> expired across a blockmaster restart with its wall time recorded, the later
    # expiry within the restart's window [W, W + TTL + slack]: no change (4a's one pair: W + 29.93 s).
    # It only accepts: anything else is today's rules, unchanged.
    def test_red_granted_to_expired_inside_the_restarts_window_is_no_change(self):
        self.assertEqual(self.pair(self.W + 29 * self.S, ('granted', 'expired')), (1, []))
        self.assertEqual(self.pair(self.W + 32 * self.S, ('granted', 'expired')), (1, []))   # the window's end itself

    def test_granted_to_expired_past_the_window_is_todays_rule_a_change(self):
        self.assertTrue(self.changed(self.pair(self.W + 33 * self.S, ('granted', 'expired'))))
        self.assertTrue(self.changed(self.pair(self.W + 32 * self.S + 1, ('granted', 'expired'))))

    def test_within_the_ceiling_with_or_without_a_step_is_no_change(self):
        for states in (('revoking', 'expired'), ('revoking', 'revoking'), ('expired', 'expired')):
            self.assertEqual(self.pair(self.W + 31 * self.S, states), (1, []), states)
            self.assertEqual(self.pair(self.W + 32 * self.S, states), (1, []), states)   # the ceiling itself
            self.assertEqual(self.pair(self.E, states), (1, []), states)                  # not moved

    def test_red_a_revoking_expiry_that_moved_earlier_is_a_change(self):
        for states in (('revoking', 'expired'), ('revoking', 'revoking')):
            self.assertTrue(self.changed(self.pair(self.E - self.S, states)), states)

    def test_red_a_revoking_expiry_past_the_ceiling_is_a_change(self):
        for states in (('revoking', 'expired'), ('revoking', 'revoking')):
            self.assertTrue(self.changed(self.pair(self.W + 32 * self.S + 1, states)), states)

    def test_red_the_stuck_lease_a_far_future_expiry_with_no_step_is_a_change(self):
        # revoking -> revoking: the step never happens, and the expiry the
        # restart left is a day away: compared, past the ceiling.
        self.assertTrue(self.changed(self.pair(self.W + 86400 * self.S, ('revoking', 'revoking'))))

    def test_a_granted_lease_expiry_is_not_compared(self):
        for e in (self.E - 10 * self.S, self.W + 86400 * self.S, self.E):
            self.assertEqual(self.pair(e, ('granted', 'granted')), (1, []), e)

    def test_red_another_fact_changed_is_a_change(self):
        for other in ({'holder': 'r2@2'}, {'ack': 'r1@1 HEAD generation 15'}):
            self.assertTrue(self.changed(self.pair(self.W + 20 * self.S, **other)), other)
            self.assertTrue(self.changed(self.pair(self.W + 20 * self.S, ('revoking', 'revoking'), **other)), other)

    # Rule 1, across no restart: monotone, and at most the later reading's
    # end in wall time + 1.5 x TTL + slack = end + 47 s.
    R = 1795836850000000000   # the later reading's end in wall time, ns (E is 16.6 s after it)
    CEIL = R + 47 * 10**9

    def test_no_restart_a_non_renewing_expiry_equal_or_later_within_the_ceiling_is_no_change(self):
        for states in (('revoking', 'expired'), ('revoking', 'revoking'), ('expired', 'expired')):
            for e in (self.E, self.E + 1, self.E + 20 * self.S, self.CEIL):   # the ceiling itself
                self.assertEqual(self.pair(e, states, restart=False, end_wall=self.R), (1, []), (states, e))

    def test_red_no_restart_a_non_renewing_expiry_that_moved_earlier_is_a_change(self):
        for states in (('revoking', 'expired'), ('revoking', 'revoking'), ('expired', 'expired')):
            self.assertTrue(self.changed(self.pair(self.E - 1, states, restart=False, end_wall=self.R)), states)
            self.assertTrue(self.changed(self.pair(self.E - self.S, states, restart=False)), states)               # by the fit
            self.assertTrue(self.changed(self.pair(self.E - self.S, states, restart=False, bvalid=0)), states)     # no fit: the order still holds

    def test_red_no_restart_a_non_renewing_expiry_past_the_ceiling_is_a_change(self):
        for states in (('revoking', 'expired'), ('revoking', 'revoking'), ('expired', 'expired')):
            self.assertTrue(self.changed(self.pair(self.CEIL + 1, states, restart=False, end_wall=self.R)), states)
            self.assertTrue(self.changed(self.pair(self.W + 86400 * self.S, states, restart=False, end_wall=self.R)), states)
        # A granted lease's expiry still moves freely with no restart.
        self.assertEqual(self.pair(self.W + 86400 * self.S, ('granted', 'granted'), restart=False, end_wall=self.R), (1, []))

    def test_no_restart_in_a_history_before_from_wall_ns_the_ceiling_comes_from_the_fit(self):
        # The earlier observation prints validity 2 ns, unclamped: now = E -
        # skew/2 - 2, and the fit puts the later reading's end at about E - 10 s
        # (the records' clock moves a few ns): the ceiling is about E + 37 s.
        for states in (('revoking', 'revoking'), ('expired', 'expired')):
            self.assertEqual(self.pair(self.E + 36 * self.S, states, restart=False), (1, []), states)
            self.assertTrue(self.changed(self.pair(self.E + 38 * self.S, states, restart=False)), states)

    def test_no_restart_with_no_fit_the_ceiling_is_unchecked(self):
        # Neither observation has an unclamped validity (0 before, expired
        # after) and neither records from_wall_ns: no end in wall time, so
        # only the order is checked. Named here so the gap is not hidden.
        self.assertIsNone(hc.history_wall_fit(hc.read_history(dump(history(
            ('obs', 'v0', 1, FILES, {'workspace': {'exit': 0, 'text': self.text('expired', self.E, 0)}, 'dirs': WS['dirs'], 'snapshots': []}))))))
        self.assertEqual(self.pair(self.W + 86400 * self.S, ('expired', 'expired'), restart=False, bvalid=0), (1, []))

    def test_the_fit_is_the_median_offset_of_the_unclamped_validities(self):
        def obs(mono, expiry, validity, **kw):
            return dict({'kind': 'observe', 'verb': 'observe', 'mono_ns': mono,
                         'result': {'workspace': {'exit': 0, 'text': self.text('granted', expiry, validity)}}}, **kw)
        half = 10 * self.S   # skew/2, the row's skew_seconds 20
        seen = [obs(100, self.E, 3 * self.S), obs(200, self.E, 2 * self.S + 50), obs(300, self.E + 5, 1 * self.S + 400)]
        offs = sorted(self.E - half - v - m for m, v in ((100, 3 * self.S), (200, 2 * self.S + 50), (300, 1 * self.S + 400)))
        self.assertEqual(hc.PRODUCT.wall_fit(seen), offs[1])
        # clamped (0, or the TTL) or failed readings do not count
        self.assertEqual(hc.PRODUCT.wall_fit(seen + [obs(1, self.E, 0), obs(2, self.E, 30 * self.S), dict(obs(3, self.E, 5), result={'workspace': {'exit': 1, 'text': ''}})]), offs[1])
        self.assertIsNone(hc.PRODUCT.wall_fit([obs(1, self.E, 0), obs(2, self.E, 30 * self.S)]))
        # a history that records from_wall_ns needs no fit
        self.assertIsNone(hc.PRODUCT.wall_fit(seen + [obs(400, self.E, self.S, from_wall_ns=1, from_mono_ns=399)]))
        # the record's own start wins over a fit
        self.assertEqual(hc.PRODUCT.reading_end_wall({'from_wall_ns': 1000, 'from_mono_ns': 10, 'mono_ns': 15}, wall_fit=7), 1005)
        self.assertEqual(hc.PRODUCT.reading_end_wall({'from_mono_ns': 10, 'mono_ns': 15}, wall_fit=7), 22)
        self.assertIsNone(hc.PRODUCT.reading_end_wall({'from_mono_ns': 10, 'mono_ns': 15}))

    def test_an_old_format_history_across_an_unrecorded_restart_is_uncompared(self):
        # Rule 3: a history with no started_wall_ns anywhere (from before the
        # field): across its master restart the expiry is not compared
        # (06a5338's behaviour for these bundles): with no step, moved or not,
        # no change; a lease-state step keeps the time_derived rule as it
        # was there (its fact equal).
        for states in (('revoking', 'revoking'), ('expired', 'expired')):
            self.assertEqual(self.pair(self.W + 20 * self.S, states, wall=False), (1, []), states)
            self.assertEqual(self.pair(self.W + 86400 * self.S, states, wall=False), (1, []), states)
            self.assertEqual(self.pair(self.E - self.S, states, wall=False), (1, []), states)
        self.assertEqual(self.pair(self.E, ('revoking', 'expired'), wall=False), (1, []))
        # The step with its expiry moved stays a change unless the recorded
        # outage covers the validity left (the architect's ruling,
        # AcrossMasterOutage): here 10 s left, an outage of a few ns.
        self.assertTrue(self.changed(self.pair(self.W + 20 * self.S, ('revoking', 'expired'), wall=False, bvalid=10 * self.S)))
        # Across no restart rule 1 still applies in an old-format history.
        self.assertTrue(self.changed(self.pair(self.E - self.S, ('revoking', 'revoking'), restart=False, wall=False)))
        self.assertTrue(self.changed(self.pair(self.W + 86400 * self.S, ('revoking', 'revoking'), restart=False, wall=False)))

    def test_red_a_restart_without_its_wall_time_in_a_history_that_records_it_gets_no_allowance(self):
        # A history whose other restart records the field: a restart missing
        # it is not an old format; the rule across no restart applies to it
        # (monotone, at most the later reading's end + 47 s), not the
        # restart's own allowance.
        def case(expiry):
            before = dict({'workspace': {'exit': 0, 'text': self.text('revoking', self.E, 2)}, 'dirs': WS['dirs'], 'snapshots': []}, **self.LEVEL0)
            later = dict({'workspace': {'exit': 0, 'text': self.text('revoking', expiry, 5)}, 'dirs': WS['dirs'], 'snapshots': []}, **self.LEVEL0)
            recs = history(('kill', '', {'process': 'blockmaster'}, 'ok'), ('restart', '', {'process': 'blockmaster'}, 'ok'),
                           ('obs', 'v0', 1, FILES, before), ('kill', '', {'process': 'blockmaster'}, 'ok'),
                           ('restart', '', {'process': 'blockmaster'}, 'ok'), ('obs', 'v0', 1, FILES, later))
            first = next(r for r in recs if r['kind'] == 'complete' and r['verb'] == 'restart')
            first['result'] = {'started_wall_ns': self.W + 86400 * self.S}   # a late wall time that would allow anything
            obs = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'observe']
            obs[0]['from_wall_ns'] = self.R - 10 * self.S
            obs[-1]['from_wall_ns'] = self.R - (obs[-1]['mono_ns'] - obs[-1]['from_mono_ns'])
            return hc.baseline(hc.read_history(dump(recs)))
        self.assertEqual(case(self.CEIL), (1, []))
        self.assertTrue(self.changed(case(self.CEIL + 1)))
        self.assertTrue(self.changed(case(self.E - 1)))

    def test_the_row_is_data_and_a_bad_row_does_not_load(self):
        import copy
        checks = json.loads((Path(hc.__file__).resolve().parent.parent / 'packs' / 'v3block' / 'product' / 'checks.json').read_text(encoding='utf-8'))
        row = checks['observation']['across_master_restart'][0]
        self.assertEqual((row['fact'], row['ttl_seconds'], row['slack_seconds'], row['state_field']), ('lease expiry_ns', 30, 2, 'lease state'))
        self.assertEqual({s['state']: s['renews'] for s in row['states']}, {'granted': True, 'revoking': False, 'expired': False})
        by = row['no_restart_by_format_level']
        self.assertEqual((by['0']['ttl_factor'], by['1']['ttl_factor'], row['skew_seconds'], row['expired_state'], row['validity']),
                         (1.5, 1, 20, 'expired', 'host validity_ns at query'))
        for cite in ('core/authority/workspace_lease_v100.go:123', ':166', 'core/authority/authority.go:270'):
            self.assertIn(cite, by['0']['cite'])
        for cite in ('core/authority/workspace_lease_view.go:139-142', ':292-306', 'core/authority/authority.go:335'):
            self.assertIn(cite, by['1']['cite'])
        for cite in ('core/authority/workspace_lease_view.go:176-179', 'cmd/blockmaster/main.go:141'):
            self.assertIn(cite, row['skew_cite'])
        for seed in (lambda r: r.update(ttl_seconds='30'), lambda r: r.update(slack_seconds=-1), lambda r: r.update(ceiling='none'),
                     lambda r: r['states'][0].update(renews='yes'), lambda r: r['states'].append(dict(r['states'][1])),
                     lambda r: r.pop('state_field'), lambda r: r['states'][1].pop('cite'),
                     lambda r: r.pop('no_restart_by_format_level'), lambda r: r['no_restart_by_format_level'].pop('0'),
                     lambda r: r['no_restart_by_format_level'].update({'2': r['no_restart_by_format_level']['1']}),
                     lambda r: r['no_restart_by_format_level']['0'].update(ttl_factor='1.5'),
                     lambda r: r['no_restart_by_format_level']['1'].update(ttl_factor=0), lambda r: r['no_restart_by_format_level']['1'].pop('cite'),
                     lambda r: r['no_restart_by_format_level']['0'].update(extra='x'), lambda r: r.update(no_restart_ttl_factor=1.5),
                     lambda r: r.pop('skew_seconds'), lambda r: r.update(skew_seconds=0), lambda r: r.pop('skew_cite'),
                     lambda r: r.pop('validity'), lambda r: r.update(expired_state='granted'), lambda r: r.update(expired_state='gone')):
            bad = copy.deepcopy(checks)
            seed(bad['observation']['across_master_restart'][0])
            with self.assertRaises(ValueError):
                pb.bind(bad)
        pb.bind(checks)


class ReleaseOnDelete(unittest.TestCase):
    """checks.json release_on_delete: a delete (ok or unknown) of a volume
    the history shows restored (ok) from a source releases it from the
    source's dependents, which moves the source's HEAD generation later by
    one (INV-SNAPK-RELEASE-001), and nothing else. A refused delete allows
    nothing. COUNT BOUND: the generation rises by at most the number of
    such deletes between the pair (ok count + unknown count)."""

    RESTORE = ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'ok')

    def pair(self, *between, gen=5, after=WS, files=FILES, restore=True, epoch=None):
        steps = ((self.RESTORE,) if restore else ()) + (('obs', 'v1', 4, FILES, WS),) + between + (('obs', 'v1', gen, files, after),)
        recs = history(*steps)
        if epoch is not None:
            [r for r in recs if r['kind'] == 'observe'][-1]['result']['head']['epoch'] = epoch
        return hc.baseline(hc.read_history(dump(recs)))

    def changed(self, got):
        checked, f = got
        return checked == 1 and bool(f) and f[0].startswith('baseline: v1 changed with no operation on it (head')

    def test_the_release_moves_the_generation_only(self):
        self.assertEqual(self.pair(('delete', 'v2', {}, 'ok')), (1, []))
        self.assertEqual(self.pair(('delete', 'v2', {}, 'unknown')), (1, []))
        # two targets deleted: two releases
        two = (self.RESTORE, ('restore', 'v3', {'source': 'v1', 'snapshot': 's1'}, 'ok'))
        recs = history(*(two + (('obs', 'v1', 4, FILES, WS), ('delete', 'v2', {}, 'ok'), ('delete', 'v3', {}, 'ok'), ('obs', 'v1', 6, FILES, WS))))
        self.assertEqual(hc.baseline(hc.read_history(dump(recs))), (1, []))

    def test_red_the_same_delete_with_another_part_changed_is_a_change(self):
        d = ('delete', 'v2', {}, 'ok')
        for name, kw in (('files', {'files': FILES + ['seg/1-y']}),
                         ('snapshots', {'after': dict(WS, snapshots=['s9'])}),
                         ('workspace', {'after': dict(WS, workspace={'exit': 0, 'text': ws_text(state='revoking')})}),
                         ('epoch', {'epoch': 2})):
            checked, f = self.pair(d, **kw)
            self.assertEqual(checked, 1, name)
            self.assertTrue(f and f[0].startswith('baseline: v1 changed with no operation on it ('), (name, f))
        # epoch: the HEAD itself differs in more than its generation
        self.assertTrue(self.changed(self.pair(d, epoch=2)))

    def test_red_a_generation_move_with_no_such_delete_between_is_a_change(self):
        self.assertTrue(self.changed(self.pair()))                                         # nothing between
        self.assertTrue(self.changed(self.pair(('delete', 'v2', {}, 'ok'), restore=False)))   # v2 not a restore target
        self.assertTrue(self.changed(self.pair(('delete', 'v9', {}, 'ok'))))                # another volume
        self.assertTrue(self.changed(self.pair(('delete', 'v2', {}, 'ok'), gen=6)))         # one release, two steps
        self.assertTrue(self.changed(self.pair(('delete', 'v2', {}, 'ok'), gen=3)))         # earlier
        # the count bound counts deletes: an unknown then an ok delete of the
        # same target allow 2, not 3
        self.assertEqual(self.pair(('delete', 'v2', {}, 'unknown'), ('delete', 'v2', {}, 'ok'), gen=6), (1, []))
        self.assertTrue(self.changed(self.pair(('delete', 'v2', {}, 'unknown'), ('delete', 'v2', {}, 'ok'), gen=7)))
        # after an ok delete the name is no restore target: a second delete counts nothing
        self.assertTrue(self.changed(self.pair(('delete', 'v2', {}, 'ok'), ('delete', 'v2', {}, 'ok'), gen=6)))
        # one unknown delete: 2 is a change
        self.assertTrue(self.changed(self.pair(('delete', 'v2', {}, 'unknown'), gen=6)))
        # a delete before the earlier observation is not between the pair
        recs = history(self.RESTORE, ('delete', 'v2', {}, 'ok'), ('obs', 'v1', 4, FILES, WS), ('obs', 'v1', 5, FILES, WS))
        self.assertTrue(self.changed(hc.baseline(hc.read_history(dump(recs)))))

    def test_red_a_refused_delete_of_the_target_allows_nothing(self):
        self.assertTrue(self.changed(self.pair(('delete', 'v2', NEG, 'refused'))))
        self.assertTrue(self.changed(self.pair(('delete', 'v2', NEG, 'refused'), ('delete', 'v2', NEG, 'refused'))))

    def test_a_refusal_pair_on_the_source_takes_the_release_too(self):
        steps = BASE + (self.RESTORE, ('obs', 'v1', 4, FILES, WS), ('delete', 'v2', {}, 'ok'), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 5, FILES, WS))
        v = hc.check(dump(history(*steps)))['C5']
        self.assertEqual(v['verdict'], 'PASS', v)
        steps = BASE + (self.RESTORE, ('obs', 'v1', 4, FILES, WS), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 5, FILES, WS))
        self.assertEqual(hc.check(dump(counted(history(*steps))))['C5']['verdict'], 'FAIL')
        self.assertEqual(hc.check(dump(history(*steps)))['C5']['verdict'], 'UNKNOWN')   # rule (b): the counters absent

    def test_the_row_is_data_and_a_bad_row_does_not_load(self):
        import copy
        checks = json.loads((Path(hc.__file__).resolve().parent.parent / 'packs' / 'v3block' / 'product' / 'checks.json').read_text(encoding='utf-8'))
        row = checks['observation']['release_on_delete']
        self.assertEqual((row['verb'], row['restored_by'], row['part'], row['moves'], row['per_release']), ('delete', 'restore', 'head', 'gen', 1))
        for cite in ('delete.go:184-191', 'head.go:699-734', 'INV-SNAPK-RELEASE-001'):
            self.assertIn(cite, row['cite'])
        for seed in (lambda r: r.update(part='files'), lambda r: r.update(moves='epoch'), lambda r: r.update(per_release=0),
                     lambda r: r.update(outcomes=['ok', 'refused']), lambda r: r.update(restored_outcomes=['ok', 'unknown']),
                     lambda r: r.pop('cite'), lambda r: r.update(extra=1)):
            bad = copy.deepcopy(checks)
            seed(bad['observation']['release_on_delete'])
            with self.assertRaises(ValueError):
                hc.PRODUCT.bind(bad)
        hc.PRODUCT.bind(checks)
        with mock.patch.object(hc.PRODUCT, '_release', None):   # with no row, the same pair is a change
            self.assertTrue(self.changed(self.pair(('delete', 'v2', {}, 'ok'))))


class ExpiryPairsNote(unittest.TestCase):
    """C5 notes how many pairs the expiry row compared, each pair once, by
    rule; the note changes no verdict."""

    def test_the_note_counts_each_rule(self):
        amr = AcrossMasterRestart()
        def counted(*a, **kw):
            recs = []
            orig = hc.baseline
            seen = {}
            def keep(r, compared=None):
                recs.append(r)
                return orig(r, seen)
            with mock.patch.object(hc, 'baseline', keep):
                amr.pair(*a, **kw)
            return sorted(seen.values())
        self.assertEqual(counted(amr.W + 20 * amr.S, ('revoking', 'revoking')), ['across a master restart'])
        self.assertEqual(counted(amr.E, ('revoking', 'revoking'), restart=False), ['no restart'])
        self.assertEqual(counted(amr.E, ('granted', 'granted'), restart=False), ['not compared'])     # renewing: looked at, not compared
        self.assertEqual(counted(amr.E, ('revoking', 'revoking'), wall=False), ['not compared'])     # unrecorded restart: looked at, not compared
        self.assertEqual(hc.PRODUCT.compared_note({'across a master restart': 2, 'no restart': 3}),
                         'lease expiry pairs compared: 5 (across a master restart: 2)')
        self.assertEqual(hc.PRODUCT.compared_note({'no restart': 3}), 'lease expiry pairs compared: 3 (across a master restart: 0)')
        self.assertEqual(hc.PRODUCT.compared_note({'not compared': 4}), 'lease expiry pairs compared: 0 (across a master restart: 0)')   # zero printed as zero

    def test_only_a_pair_with_a_lease_to_look_at_counts(self):
        amr = AcrossMasterRestart()
        def ws(res):
            return hc.observed_state({'result': res})[0].get('workspace')
        lease = ws({'workspace': {'exit': 0, 'text': amr.text('granted', amr.E, 5)}})
        failed = ws({'workspace': {'exit': 1, 'text': ''}})
        self.assertEqual(hc.PRODUCT.expiry_rule('workspace', lease, lease), 'not compared')
        self.assertIsNone(hc.PRODUCT.expiry_rule('workspace', lease, failed))   # a failed show: no lease to look at
        self.assertIsNone(hc.PRODUCT.expiry_rule('head', lease, lease))

    def test_c5_carries_the_note_and_the_verdict_does_not_change(self):
        # A revoking lease, unchanged, around a refusal: the refusal's pair
        # and the baseline pair before it, each counted once (no restart).
        amr = AcrossMasterRestart()
        rev = {'workspace': {'exit': 0, 'text': amr.text('revoking', amr.E, 2)}, 'dirs': ['v1-0123abcd'], 'snapshots': []}
        steps = (('obs', 'v1', 4, FILES, rev), ('obs', 'v1', 4, FILES, rev), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 4, FILES, rev))
        v = hc.check(dump(history(*(BASE + steps))))['C5']
        notes = [x for x in v['findings'] if x.startswith('lease expiry pairs compared: ')]
        self.assertEqual(notes, ['lease expiry pairs compared: 2 (across a master restart: 0)'], v)
        self.assertEqual(v['verdict'], 'PASS', v)
        with mock.patch.object(hc.PRODUCT, 'expiry_rule', lambda *a: None):
            w = hc.check(dump(history(*(BASE + steps))))['C5']
        self.assertFalse(any(x.startswith('lease expiry pairs compared') for x in w['findings']), w)
        self.assertEqual((v['verdict'], v['judged']), (w['verdict'], w['judged']))


class AcrossMasterOutage(unittest.TestCase):
    """The architect's C5 ruling on #200, corrected: field by field across a
    RECORDED master outage (an ok kill of blockmaster and its next ok
    restart between two observations of a volume with no operation on it),
    the time fields may change; the lease state granted -> expired is
    explained only from the LATER observation: its expiry is the lease of
    the last renewal (last renewal = expiry - 30 s), and the master's
    restart must have completed later than that renewal + the serving bound
    (20 s), on one clock (the later observation's from_wall_ns -
    from_mono_ns). With no relation of the clocks, only the sufficient
    form: the outage at least 20 s. Any other kept fact changed is not
    explained, and the finding names it. No recorded outage: unchanged.
    The K1 run (gates4, seq 125 vs 138): the restart completed 16.44 s
    after the last renewal + 20 s."""

    E1, V1 = 1795935897549891921, 18151319461
    OFF = 1795935914505986719 - 94617736668    # K1's later observation: wall - mono
    OUTAGE = 93985679939 - 56096805928
    GAP = 93985679939 + OFF - (1795935907435385730 - 30 * 10**9 + 20 * 10**9)   # K1: restart completion - (last renewal + 20 s)
    S = 10**9

    def text(self, state, expiry, validity, epoch=1):
        return ['volume: v1 (query snapshot, not authority to serve)', 'replica: r1', 'epoch: %d' % epoch, 'lease state: %s' % state,
                'holder: r1@1 (logical replica)', 'lease expiry_ns: %d; host validity_ns at query: %d' % (expiry, validity),
                'recorded ACK: none', 'host: unknown (not recorded by the master); issued moves and bindings below are separate facts']

    def pair(self, outage, gap=None, related=True, restart=True, astate='expired', bvalid=None, epoch=1, inside=(), edit=None):
        """gap: the restart's completion in wall time minus (the last renewal
        + 20 s), which sets the later observation's expiry. related False:
        no from_wall_ns and no fit (the earlier validity clamped at the TTL)."""
        bvalid = (self.V1 if related else 30 * self.S) if bvalid is None else bvalid
        before = {'workspace': {'exit': 0, 'text': self.text('granted', self.E1, bvalid)}, 'dirs': WS['dirs'], 'snapshots': []}
        after = {'workspace': {'exit': 0, 'text': self.text(astate, 0, 0 if astate == 'expired' else 5 * self.S, epoch)}, 'dirs': WS['dirs'], 'snapshots': []}
        steps = [('obs', 'v1', 1, FILES, before)]
        if restart:
            steps += [('kill', '', {'process': 'blockmaster', 'signal': 'TERM'}, 'ok')] + list(inside) + [('restart', '', {'process': 'blockmaster'}, 'ok')]
        steps += [('obs', 'v1', 1, FILES, after)]
        recs = history(*steps)
        if edit is not None:
            recs = edit(recs)
        # The history's clock: 1 s per record, the outage from the kill's
        # completion to the restart's completion; readings of 0.5 s.
        t, rc = 0, None
        for r in recs:
            if r['kind'] == 'complete' and r['verb'] == 'restart' and r['outcome'] == 'ok':
                kc = next(x for x in recs if x['kind'] == 'complete' and x['verb'] == 'kill')
                t = rc = kc['mono_ns'] + outage
                r['result'] = {'started_wall_ns': rc + self.OFF - self.S}
            else:
                t += self.S
            if r['kind'] == 'observe':
                r['from_mono_ns'], r['mono_ns'] = t, t + self.S // 2
                if related:
                    r['from_wall_ns'] = t + self.OFF
            else:
                r['mono_ns'] = t
        # The later observation's expiry: last renewal + 30 s, the last
        # renewal = the restart's completion in wall time - 20 s - gap.
        base = rc if rc is not None else recs[-2]['mono_ns']
        expiry = base + self.OFF - 20 * self.S - (gap or 0) + 30 * self.S
        recs[-2]['result']['workspace']['text'] = self.text(astate, expiry, 0 if astate == 'expired' else 5 * self.S, epoch)
        return hc.baseline(hc.read_history(dump(recs)))

    def lease_changed(self, got):
        checked, f = got
        return checked == 1 and bool(f) and 'changed with no operation on it (workspace (lease state)' in f[0]

    def test_the_k1_pair_is_explained_from_its_later_observation(self):
        self.assertEqual(self.pair(self.OUTAGE, self.GAP), (1, []))
        self.assertEqual(self.pair(self.OUTAGE, 1), (1, []))   # 1 ns later than the bound
        # Only the time fields changed (granted to granted, the expiry moved).
        self.assertEqual(self.pair(5 * self.S, -10 * self.S, astate='granted'), (1, []))

    def test_red_the_restart_at_or_before_the_last_renewal_plus_the_bound_is_unknown(self):
        self.assertTrue(self.lease_changed(self.pair(self.OUTAGE, 0)))
        self.assertTrue(self.lease_changed(self.pair(self.OUTAGE, -self.S)))

    def test_red_a_renewal_between_the_observation_and_the_kill_is_unknown(self):
        # 18 s left at the earlier observation, a renewal 9 s later, the
        # kill 1 s after it, a 19 s outage: the earlier validity would
        # "explain" it (19 >= 18), but the master was back 20 s after the
        # last renewal, not later: the holder could still have been kept.
        got = self.pair(19 * self.S, 0, bvalid=18 * self.S)
        self.assertTrue(self.lease_changed(got), got)

    def test_with_no_relation_of_the_clocks_only_the_full_serving_bound(self):
        self.assertEqual(self.pair(20 * self.S, related=False), (1, []))
        self.assertTrue(self.lease_changed(self.pair(20 * self.S - 1, related=False)))
        self.assertTrue(self.lease_changed(self.pair(18 * self.S, related=False)))

    def test_red_an_epoch_change_across_a_restart_is_unknown_naming_it(self):
        checked, f = self.pair(self.OUTAGE, self.GAP, epoch=2)
        self.assertTrue(f and 'workspace (epoch' in f[0], f)
        checked, f = self.pair(self.OUTAGE, -10 * self.S, astate='granted', epoch=2)
        self.assertTrue(f and 'workspace (epoch)' in f[0], f)

    def test_red_an_expiry_change_with_no_recorded_restart_is_unknown(self):
        self.assertTrue(self.lease_changed(self.pair(self.OUTAGE, self.GAP, restart=False)))

    # Review P1 (6101997957): an outage another start of the master may have
    # interrupted (the master back and renewing inside it) explains nothing.
    def test_red_an_unknown_restart_inside_the_outage_explains_nothing(self):
        checked, f = self.pair(self.OUTAGE, self.GAP, inside=[('restart', '', {'process': 'blockmaster'}, 'unknown')])
        self.assertTrue(f and 'workspace (lease state)' in f[0] and 'outage interrupted: master start seq 4' in f[0], f)

    def test_red_a_restart_with_no_completion_inside_the_outage_explains_nothing(self):
        def drop(recs):
            gone = next(r for r in recs if r['kind'] == 'complete' and r['verb'] == 'restart' and r['outcome'] == 'unknown')
            return renumber([r for r in recs if r is not gone])
        checked, f = self.pair(self.OUTAGE, self.GAP, inside=[('restart', '', {'process': 'blockmaster'}, 'unknown')], edit=drop)
        self.assertTrue(f and 'outage interrupted' in f[0], f)

    def test_a_kill_while_starting_inside_the_outage(self):
        start = ('kill', '', {'process': 'blockmaster', 'signal': 'KILL', 'during': 'start'}, 'unknown')
        def facts(attempts):
            def edit(recs):
                c = [r for r in recs if r['kind'] == 'complete' and r['verb'] == 'kill'][1]
                c['result'] = {} if attempts is None else {'attempts': attempts, 'not_exercised': True}
                return recs
            return edit
        quiet = [{'attempt': 1, 'pid': '9', 'continued': True, 'port_held': 'false', 'killed': True},
                 {'attempt': 2, 'pid': '10', 'continued': False, 'port_held': '', 'killed': True}]
        # Every launch proven unable to renew (never let go, or its port
        # never held at the kill): the outage still explains.
        self.assertEqual(self.pair(self.OUTAGE, self.GAP, inside=[start], edit=facts(quiet)), (1, []))
        # Red: no per-attempt facts (a record from before them), a launch
        # that held its port, or a kill not certain: interrupted.
        for name, att in (('no facts', None), ('port held', [dict(quiet[0], port_held='true')]),
                          ('port unreadable', [dict(quiet[0], port_held='unreadable')]), ('kill uncertain', [dict(quiet[0], killed=False)]),
                          # Review P1 (6102030002): a catch whose output is missing
                          # or failed: continued unknown (null, or absent).
                          ('continued unknown', [dict(quiet[1], continued=None)]),
                          ('continued absent', [{k: v for k, v in quiet[1].items() if k != 'continued'}]),
                          ('unknown with no port read', [dict(quiet[0], continued=None, port_held='')])):
            checked, f = self.pair(self.OUTAGE, self.GAP, inside=[start], edit=facts(att))
            self.assertTrue(f and 'outage interrupted' in f[0], (name, f))

    def test_no_window_no_outage(self):
        recs = hc.read_history(dump(history(('obs', 'v1', 1, FILES))))
        self.assertIsNone(hc.master_outage_between(hc.master_outages(recs), 0, 99))


class C6UnitRestartAfterMasterOutage(unittest.TestCase):
    """The architect's C6 ruling, a VIOLATION in the page's own terms: a
    holder the unit starts again after a master outage serves by max(its
    exit + regrant 65 s, the master's restart completion + master_barrier
    50 s) + start wait 30 s (checks.json recovery, docs/volume-lifecycle.md
    :352-356, :368-370). master_barrier 50 s is format level 1's: these
    histories show it (an observation of the holder attached at level 1,
    after the healthy record; level 0 and no level shown are
    test_format_level's). Here the exit is at 20 s, the master's restart
    completes at 41 s: the bound is max(85, 91) + 30 = 121 s. Reds: serving
    1 s after the bound FAILS, 1 s before passes; a unit_restart with no
    master outage is judged as before (the new rule adds nothing)."""

    S = 10**9

    def recs(self, served_at, outage=True):
        S = self.S
        r = [{'seq': 1, 'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'mono_ns': 1 * S,
              'result': {'healthy': True, 'holders': {'v1': {'pid': 4, 'start': '1'}}, 'not_serving': [], 'down': []}}]
        if outage:
            r += [{'seq': 2, 'kind': 'invoke', 'op': 'Env.Kill', 'verb': 'kill', 'volume': '', 'args': {'process': 'blockmaster', 'signal': 'TERM'}, 'mono_ns': 10 * S},
                  {'seq': 3, 'kind': 'complete', 'of': 2, 'op': 'Env.Kill', 'verb': 'kill', 'volume': '', 'mono_ns': 11 * S, 'outcome': 'ok', 'result': {}}]
        else:
            r += [{'seq': 2, 'kind': 'observe', 'client': 'runner', 'verb': 'note', 'mono_ns': 10 * S, 'result': {}},
                  {'seq': 3, 'kind': 'observe', 'client': 'runner', 'verb': 'note', 'mono_ns': 11 * S, 'result': {}}]
        r += [{'seq': 4, 'kind': 'observe', 'client': 'runner', 'verb': 'unit_restart', 'mono_ns': 30 * S,
               'result': {'volume': 'v1', 'exit_status': 75, 'exited_ms_before': 10000, 'new_pid': '5', 'new_start': '2', 'old_pid': '4', 'old_start': '1'}}]
        if outage:
            r += [{'seq': 5, 'kind': 'invoke', 'op': 'Env.Restart', 'verb': 'restart', 'volume': '', 'args': {'process': 'blockmaster'}, 'mono_ns': 40 * S},
                  {'seq': 6, 'kind': 'complete', 'of': 5, 'op': 'Env.Restart', 'verb': 'restart', 'volume': '', 'mono_ns': 41 * S, 'outcome': 'ok', 'result': {'started_wall_ns': 1}}]
        else:
            r += [{'seq': 5, 'kind': 'observe', 'client': 'runner', 'verb': 'note', 'mono_ns': 40 * S, 'result': {}},
                  {'seq': 6, 'kind': 'observe', 'client': 'runner', 'verb': 'note', 'mono_ns': 41 * S, 'result': {}}]
        r += [{'seq': 7, 'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'mono_ns': served_at,
               'result': {'healthy': True, 'holders': {'v1': {'pid': 5, 'start': '2'}}, 'not_serving': [], 'down': []}},
              {'seq': 8, 'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': 'v1', 'mono_ns': served_at + 1,
               'result': {'chunk_stats': {'FormatV11': True, 'FormatLevelBehindVolume': False}}},
              {'seq': 9, 'kind': 'end', 'mono_ns': served_at + 2}]
        return r

    def unit(self, served_at, outage=True):
        recs = hc.read_history(dump(self.recs(served_at, outage)))
        return hc.unit_restart_findings(recs, [x for x in recs if x['kind'] == 'observe' and x.get('verb') == 'healthy'])

    def test_serving_1_s_before_the_bound_passes(self):
        f, notes, timed = self.unit(120 * self.S)
        self.assertEqual((f, timed), ([], 1), notes)
        v = hc.check(dump(self.recs(120 * self.S)))['C6']
        self.assertFalse(any('unit restart' in x for x in v['findings']), v)

    def test_red_serving_1_s_after_the_bound_fails(self):
        f, notes, timed = self.unit(122 * self.S)
        self.assertEqual(timed, 1)
        self.assertTrue(f and 'unit restart seq 4 v1: serving at 102.000 s after its exit (healthy seq 7), past the bound 101.000 s' in f[0], f)
        self.assertIn('master_barrier 50 s', f[0])
        v = hc.check(dump(self.recs(122 * self.S)))['C6']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)

    def test_red_the_bound_is_not_outage_end_plus_regrant(self):
        # outage end + 65 s + 30 s would be 136 s: 125 s is past the page's
        # bound (121 s) and must fail.
        f, _, _ = self.unit(125 * self.S)
        self.assertTrue(f, 'a holder serving at 125 s passed: the bound is looser than the page')

    def test_red_an_unobserved_unit_recovery_never_passes(self):
        # Review P1 (6102030002): the history's healthy records end before
        # the bound with the holder not shown serving: a coverage finding,
        # C6 FAIL (coverage). In a mixed history (another C6 obligation
        # judged on time) C6 must still not PASS.
        S = self.S
        recs = self.recs(100 * S)
        last = [r for r in recs if r.get('verb') == 'healthy'][-1]
        last['result'] = {'healthy': False, 'holders': {'v1': {'error': 'status port held by []'}}, 'not_serving': ['v1'], 'down': ['blockvolume:0']}
        f, notes, timed = hc.unit_restart_findings(hc.read_history(dump(recs)), [x for x in recs if x['kind'] == 'observe' and x.get('verb') == 'healthy'])
        self.assertTrue(f and 'the recovery is not observed' in f[0] and hc.kind_of(f[0]) == 'coverage', (f, notes))
        # Mixed: a holder kill and restart judged on time before it.
        mixed = [dict(r) for r in recs[:1]]
        mixed += [{'seq': 2, 'kind': 'invoke', 'op': 'Env.Kill', 'verb': 'kill', 'volume': 'v2', 'args': {'process': 'blockvolume:1', 'volume': 'v2', 'signal': 'KILL'}, 'mono_ns': 2 * S},
                  {'seq': 3, 'kind': 'complete', 'of': 2, 'op': 'Env.Kill', 'verb': 'kill', 'volume': 'v2', 'mono_ns': 3 * S, 'outcome': 'ok', 'result': {}},
                  {'seq': 4, 'kind': 'invoke', 'op': 'Env.Restart', 'verb': 'restart', 'volume': 'v2', 'args': {'process': 'blockvolume:1', 'volume': 'v2'}, 'mono_ns': 4 * S},
                  {'seq': 5, 'kind': 'complete', 'of': 4, 'op': 'Env.Restart', 'verb': 'restart', 'volume': 'v2', 'mono_ns': 5 * S, 'outcome': 'ok', 'result': {}},
                  {'seq': 6, 'kind': 'observe', 'client': 'runner', 'verb': 'healthy', 'mono_ns': 6 * S,
                   'result': {'healthy': True, 'holders': {'v1': {'pid': 4, 'start': '1'}, 'v2': {'pid': 7, 'start': '3'}}, 'not_serving': [], 'down': []}}]
        for r in recs[1:]:
            r = dict(r, seq=r['seq'] + 5)
            if r['kind'] == 'complete':
                r['of'] += 5
            mixed.append(r)
        v = hc.check(dump(mixed))['C6']
        self.assertGreater(v.get('judged', 0), 0, v)
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('the recovery is not observed' in x for x in v['findings']), v)
        # The late and the no-service-after-the-bound violations stay.
        f, _, _ = self.unit(122 * S)
        self.assertEqual(hc.kind_of(f[0]), 'violation')

    def test_an_early_return_is_never_judged(self):
        # The 50 s is an upper bound only: a holder serving 20 s after the
        # master's restart (as in the K1 run), or right at it, passes.
        for at in (61 * self.S, 41 * self.S + 1):
            f, notes, timed = self.unit(at)
            self.assertEqual((f, timed), ([], 1), (at, notes))
            v = hc.check(dump(self.recs(at)))['C6']
            self.assertFalse(any('unit restart' in x for x in v['findings']), (at, v))

    def test_a_unit_restart_with_no_master_outage_is_judged_as_before(self):
        f, notes, timed = self.unit(500 * self.S, outage=False)
        self.assertEqual((f, notes, timed), ([], [], 0))
        with_rule = hc.check(dump(self.recs(500 * self.S, outage=False)))['C6']
        with mock.patch.dict(hc.RECOVERY):
            del hc.RECOVERY['master_barrier']
            without = hc.check(dump(self.recs(500 * self.S, outage=False)))['C6']
        self.assertEqual(with_rule, without)


class C6UnitRestartLaunchDelay(unittest.TestCase):
    """C6 judges a unit restart against the launch delay its record
    carries (exit_ts, due_ts, launch_ts on the history's clock): a relaunch
    begun more than UNIT_LAUNCH_ALLOWANCE_S after it was due (its exit +
    RestartSec) is the runner's lateness, a coverage finding
    (unit_restart_runner_late), never a product violation; a relaunch on
    time whose holder serves past the bound stays a violation (the rule is
    never loosened). The history is C6UnitRestartAfterMasterOutage's: exit
    20 s, master restart complete 41 s, bound 121 s."""

    S = 10**9

    def recs(self, served_at, launch_at, fields=True, observed_at=None):
        # The unit_restart record is written once its launch returned, as the
        # runner writes it: never before launch_ts (at launch + 1 s, or 30 s,
        # whichever is later), its exited_ms_before the exit's age then, and
        # the history kept in its clock's order.
        S = self.S
        recs = C6UnitRestartAfterMasterOutage().recs(served_at)
        u = next(r for r in recs if r.get('verb') == 'unit_restart')
        if fields:
            at = observed_at if observed_at is not None else max(30 * S, launch_at + S)
            u['mono_ns'] = at
            u['result'].update({'exit_ts': 20 * S, 'due_ts': 25 * S, 'launch_ts': launch_at, 'restart_sec': 5,
                                'exited_ms_before': (at - 20 * S) // 10**6})
            end = recs.pop()
            recs.sort(key=lambda r: (r['mono_ns'], r['seq']))
            recs = renumber(recs + [end])
        return recs

    def unit(self, recs):
        recs = hc.read_history(dump(recs))
        return hc.unit_restart_findings(recs, [x for x in recs if x['kind'] == 'observe' and x.get('verb') == 'healthy'])

    def test_red_a_late_relaunch_is_the_runners_not_the_products(self):
        # Launched 85 s after due, serving at 122 s (past the 121 s bound):
        # the runner's lateness, coverage; no product violation.
        recs = self.recs(122 * self.S, 110 * self.S)
        f, notes, timed = self.unit(recs)
        self.assertEqual(len(f), 1, f)
        self.assertEqual((getattr(f[0], 'case', None), hc.kind_of(f[0])), ('unit_restart_runner_late', 'coverage'), f)
        self.assertIn('launched 85.000 s after it was due', f[0])
        self.assertEqual(timed, 0)
        v = hc.check(dump(recs))['C6']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)

    def test_red_an_on_time_relaunch_serving_late_is_still_a_violation(self):
        # Launched 0.5 s after due (inside the allowance), serving at 122 s:
        # the product's, a violation, as without the fields.
        recs = self.recs(122 * self.S, 25 * self.S + self.S // 2)
        f, notes, timed = self.unit(recs)
        self.assertEqual(timed, 1)
        self.assertTrue(f and 'serving at 102.000 s after its exit' in f[0] and hc.kind_of(f[0]) == 'violation', f)
        v = hc.check(dump(recs))['C6']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)

    def test_a_late_relaunch_serving_in_the_bound_is_still_the_runners(self):
        # Late by the runner, serving before the bound: the record shows the
        # unit was not emulated; the finding stays (no PASS on it).
        f, _, timed = self.unit(self.recs(100 * self.S, 60 * self.S))
        self.assertEqual(([getattr(x, 'case', None) for x in f], timed), (['unit_restart_runner_late'], 0), f)

    def test_on_time_inside_the_bound_passes(self):
        f, notes, timed = self.unit(self.recs(120 * self.S, 25 * self.S))
        self.assertEqual((f, timed), ([], 1), notes)

    def test_the_exit_is_exit_ts_when_recorded(self):
        # exit_ts 20 s; the record's stamp minus exited_ms_before says 30 s:
        # the bound is from exit_ts (max(85, 91) + 30 = 121 s), so 123 s
        # FAILS though the old reading (max(95, 91) + 30 = 125 s) passes it.
        recs = self.recs(123 * self.S, 25 * self.S)
        next(r for r in recs if r.get('verb') == 'unit_restart')['result']['exited_ms_before'] = 0
        f, _, timed = self.unit(recs)
        self.assertTrue(f and 'past the bound 101.000 s' in f[0], f)

    def test_a_history_without_the_fields_is_judged_as_before(self):
        for at in (120, 122):
            old = self.unit(self.recs(at * self.S, None, fields=False))
            ref = C6UnitRestartAfterMasterOutage().unit(at * self.S)
            self.assertEqual(old, ref)


class C6UnitRestartTimingEvidence(unittest.TestCase):
    """C6 takes a unit restart's timing from its record only when the bundle
    is whole and consistent: exit_ts, due_ts and launch_ts all integers,
    restart_sec a number, due_ts = exit_ts + restart_sec, exit_ts no later
    than the record's stamp minus exited_ms_before, and due_ts <= launch_ts
    <= the record's stamp. With none of the three keys the record is read
    as before (legacy). Anything else, a part missing or mistyped or a
    relation broken, is invalid evidence: a coverage finding
    (unit_restart_timing_invalid), never timed, never a legacy fallback."""

    S = 10**9
    twin = C6UnitRestartLaunchDelay

    def unit(self, recs):
        return self.twin().unit(recs)

    def assert_invalid(self, recs, what):
        f, notes, timed = self.unit(recs)
        self.assertEqual(([getattr(x, 'case', None) for x in f], timed), (['unit_restart_timing_invalid'], 0), (what, f, notes))
        self.assertEqual(hc.kind_of(f[0]), 'coverage', what)
        v = hc.check(dump(recs))['C6']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), (what, v))

    def test_red_a_partial_bundle_never_falls_back_to_the_legacy_exit(self):
        # exit_ts 20 s kept, launch_ts omitted; observed at 30 s with
        # exited_ms_before 0: the legacy exit (30 s) gives the bound 125 s,
        # the recorded exit 121 s; serving at 123 s must earn no credit.
        S = self.S
        for drop in (('launch_ts',), ('due_ts',), ('exit_ts',), ('due_ts', 'launch_ts')):
            recs = self.twin().recs(123 * S, 25 * S)
            u = next(r for r in recs if r.get('verb') == 'unit_restart')
            u['result']['exited_ms_before'] = 0
            for k in drop:
                del u['result'][k]
            self.assert_invalid(recs, drop)

    def test_red_a_mistyped_part_is_invalid(self):
        S = self.S
        for k, bad in (('launch_ts', '25000000000'), ('launch_ts', 25.0 * S), ('due_ts', None), ('exit_ts', True),
                       ('restart_sec', '5'), ('restart_sec', None), ('restart_sec', False), ('restart_sec', -5)):
            recs = self.twin().recs(120 * S, 25 * S)
            next(r for r in recs if r.get('verb') == 'unit_restart')['result'][k] = bad
            self.assert_invalid(recs, (k, bad))
        recs = self.twin().recs(120 * S, 25 * S)
        del next(r for r in recs if r.get('verb') == 'unit_restart')['result']['restart_sec']
        self.assert_invalid(recs, 'restart_sec absent')

    def test_red_a_due_time_not_exit_plus_restart_sec_is_invalid(self):
        # exit 20 s, RestartSec 5 s, due = launch = 110 s: the 85 s the
        # runner lost would be hidden, and the product charged with it.
        S = self.S
        recs = self.twin().recs(122 * S, 110 * S)
        next(r for r in recs if r.get('verb') == 'unit_restart')['result']['due_ts'] = 110 * S
        self.assert_invalid(recs, 'due 110 s')

    def test_red_a_launch_after_its_own_record_is_invalid(self):
        # The record is written once the launch returned: a launch at 110 s
        # in a record stamped 30 s is not evidence.
        S = self.S
        recs = self.twin().recs(122 * S, 110 * S, observed_at=30 * S)
        self.assert_invalid(recs, 'launch after the record')

    def test_red_a_launch_before_it_was_due_is_invalid(self):
        S = self.S
        self.assert_invalid(self.twin().recs(120 * S, 24 * S), 'launch before due')

    def test_red_an_exit_after_the_records_own_age_is_invalid(self):
        # exit_ts can be no later than the stamp minus exited_ms_before
        # (both read the same exit, the stamp later): 35 s against 30 s.
        S = self.S
        recs = self.twin().recs(120 * S, 41 * S)
        u = next(r for r in recs if r.get('verb') == 'unit_restart')
        u['result'].update({'exit_ts': 35 * S, 'due_ts': 40 * S, 'exited_ms_before': u['mono_ns'] // 10**6 - 30000})
        self.assert_invalid(recs, 'exit after the age')

    def test_red_a_mixed_history_never_passes_on_invalid_evidence(self):
        # v1's restart is whole and on time, judged (timed); v2's bundle
        # is partial: C6 FAILs (coverage), never PASS.
        S = self.S
        recs = self.twin().recs(120 * S, 25 * S)
        u = next(r for r in recs if r.get('verb') == 'unit_restart')
        u2 = json.loads(json.dumps(u))
        u2['result'].update({'volume': 'v2', 'new_pid': '9', 'new_start': '3', 'old_pid': '8', 'old_start': '2'})
        del u2['result']['launch_ts']
        u2['mono_ns'] = u['mono_ns'] + 1
        u2['seq'] = u['seq'] + 0.5
        for h in recs:
            if h.get('verb') == 'healthy' and h['mono_ns'] > u['mono_ns']:
                h['result']['holders']['v2'] = {'pid': 9, 'start': '3'}
        end = recs.pop()
        recs = renumber(sorted(recs + [u2], key=lambda r: r['seq']) + [end])
        f, notes, timed = self.unit(recs)
        self.assertEqual(timed, 1, (f, notes))
        self.assertEqual([getattr(x, 'case', None) for x in f], ['unit_restart_timing_invalid'], f)
        v = hc.check(dump(recs))['C6']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)

    def mixed(self, spoil):
        # v1's restart whole and on time; v2 a copy spoiled by spoil(result).
        S = self.S
        recs = self.twin().recs(120 * S, 25 * S)
        u = next(r for r in recs if r.get('verb') == 'unit_restart')
        u2 = json.loads(json.dumps(u))
        u2['result'].update({'volume': 'v2', 'new_pid': '9', 'new_start': '3', 'old_pid': '8', 'old_start': '2'})
        spoil(u2['result'])
        u2['mono_ns'] = u['mono_ns'] + 1
        u2['seq'] = u['seq'] + 0.5
        end = recs.pop()
        return renumber(sorted(recs + [u2], key=lambda r: r['seq']) + [end])

    def test_red_a_timed_record_with_a_bad_exit_age_or_volume_is_never_dropped(self):
        # A record carrying the timing keys whose supporting fields are bad
        # (exited_ms_before missing, mistyped or negative; volume missing or
        # empty) is invalid evidence, reported, not skipped while another
        # restart earns the credit.
        def put(k, v):
            def f(res):
                if v is KeyError:
                    del res[k]
                else:
                    res[k] = v
            return f
        for k, v in (('exited_ms_before', KeyError), ('exited_ms_before', None), ('exited_ms_before', '1000'),
                     ('exited_ms_before', -1), ('exited_ms_before', True), ('exited_ms_before', 1.5),
                     ('volume', KeyError), ('volume', ''), ('volume', None)):
            recs = self.mixed(put(k, v))
            f, notes, timed = self.unit(recs)
            self.assertEqual(([getattr(x, 'case', None) for x in f], timed), (['unit_restart_timing_invalid'], 1), (k, v, f, notes))
            c6 = hc.check(dump(recs))['C6']
            self.assertEqual((c6['verdict'], c6.get('fail_kind')), ('FAIL', 'coverage'), (k, v, c6))

    def test_a_legacy_record_with_a_bad_exit_age_is_still_skipped(self):
        # All three timing keys absent: the legacy reading, unchanged.
        def legacy_bad(res):
            for k in ('exit_ts', 'due_ts', 'launch_ts'):
                del res[k]
            res['exited_ms_before'] = None
        f, notes, timed = self.unit(self.mixed(legacy_bad))
        self.assertEqual((f, timed), ([], 1), notes)

    def test_a_whole_bundle_is_judged(self):
        S = self.S
        f, notes, timed = self.unit(self.twin().recs(120 * S, 25 * S))
        self.assertEqual((f, timed), ([], 1), notes)
        f, notes, timed = self.unit(self.twin().recs(122 * S, 25 * S + S // 2))
        self.assertTrue(timed == 1 and f and hc.kind_of(f[0]) == 'violation', f)

    def test_with_none_of_the_three_keys_the_record_is_legacy(self):
        S = self.S
        recs = self.twin().recs(122 * S, None, fields=False)
        self.assertNotIn('exit_ts', json.dumps(recs))
        self.assertEqual(self.unit(recs), C6UnitRestartAfterMasterOutage().unit(122 * S))


class ExpiredLeaseObservation(unittest.TestCase):
    """C5's OBSERVATION rule: a lease printed in its expired state has no
    validity left, validity = expiry - skew/2 - now (checks.json
    across_master_restart skew_seconds 20, skew_cite), so its printed expiry
    is at or before the reading's END in wall time (from_wall_ns + mono_ns -
    from_mono_ns) + skew/2. Past that the lease was still valid at the query:
    a product result, C5 FAILS. An observation without from_wall_ns is not
    checked."""

    S = 10**9
    END = 1795836850000000000

    def obs(self, state, expiry, wall=True, seq=7):
        r = {'seq': seq, 'kind': 'observe', 'verb': 'observe', 'volume': 'v0', 'from_mono_ns': 100, 'mono_ns': 100 + 3 * self.S,
             'result': {'workspace': {'exit': 0, 'text': AcrossMasterRestart.text(None, state, expiry, 0 if state == 'expired' else 5 * self.S)}}}
        if wall:
            r['from_wall_ns'] = self.END - 3 * self.S
        return r

    def test_an_expired_lease_at_or_before_the_end_plus_half_the_skew_is_no_finding(self):
        for e in (self.END - 60 * self.S, self.END, self.END + 10 * self.S):
            self.assertEqual(hc.PRODUCT.observation_findings(self.obs('expired', e)), [], e)

    def test_red_an_expired_lease_still_valid_at_the_query_is_a_finding(self):
        got = hc.PRODUCT.observation_findings(self.obs('expired', self.END + 10 * self.S + 1))
        self.assertEqual(len(got), 1, got)
        self.assertIn('lease state expired, but its printed expiry', got[0])
        self.assertIn('workspace_lease_view.go:176-179', got[0])

    def test_the_rule_reads_the_end_not_the_start_and_needs_from_wall_ns(self):
        # 3 s between start and end: an expiry 2 s past start + skew/2 is fine
        self.assertEqual(hc.PRODUCT.observation_findings(self.obs('expired', self.END - 3 * self.S + 12 * self.S)), [])
        # without from_wall_ns: not checked
        self.assertEqual(hc.PRODUCT.observation_findings(self.obs('expired', self.END + 86400 * self.S, wall=False)), [])
        # other states: not this rule
        for state in ('granted', 'revoking'):
            self.assertEqual(hc.PRODUCT.observation_findings(self.obs(state, self.END + 86400 * self.S)), [], state)

    def test_red_c5_fails_on_it(self):
        bad = {'workspace': {'exit': 0, 'text': AcrossMasterRestart.text(None, 'expired', self.END + 11 * self.S, 0)}, 'dirs': WS['dirs'], 'snapshots': []}
        recs = history(('obs', 'v0', 1, FILES, bad))
        for r in recs:
            if r['kind'] == 'observe':
                r['from_wall_ns'] = self.END - (r['mono_ns'] - r['from_mono_ns'])
        v = hc.c5(hc.read_history(dump(recs)))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'][0].startswith('observation seq '), v)
        self.assertIn('lease state expired, but its printed expiry', v['findings'][0])


VF_CLEAN = {'Complete': True, 'Incomplete': '', 'Roots': 3, 'Segments': 2, 'Chunks': 40, 'ChunksZero': 1, 'OrphansChecked': False,
            'MasterIdentityChecked': False, 'Findings': []}


def vf_history(*verifies):
    """A history of verify observations: (verb, exit, result or raw text)."""
    recs = []
    for verb, code, res in verifies:
        text = res if isinstance(res, str) else json.dumps(res)
        recs.append({'seq': len(recs) + 1, 'kind': 'observe', 'verb': verb, 'volume': 'v1', 'mono_ns': len(recs) + 1,
                     'result': {'verify': {'exit': code, 'text': text.split(chr(10)), 'stderr': ['x']}}})
    recs.append({'seq': len(recs) + 1, 'kind': 'end', 'mono_ns': len(recs) + 1})
    return recs


def tm_history(gap_s, then='attach'):
    """A move of v1 completed ok, then its attach invoked gap_s seconds later."""
    s = 10**9
    recs = [{'seq': 1, 'kind': 'invoke', 'op': 'X.Y', 'verb': 'move', 'volume': 'v1', 'args': {}, 'mono_ns': 1},
            {'seq': 2, 'kind': 'complete', 'of': 1, 'op': 'X.Y', 'verb': 'move', 'volume': 'v1', 'mono_ns': 2, 'outcome': 'ok', 'result': {}},
            {'seq': 3, 'kind': 'invoke', 'op': 'X.Y', 'verb': then, 'volume': 'v1', 'args': {}, 'mono_ns': 2 + int(gap_s * s)},
            {'seq': 4, 'kind': 'complete', 'of': 3, 'op': 'X.Y', 'verb': then, 'volume': 'v1', 'mono_ns': 3 + int(gap_s * s), 'outcome': 'ok', 'result': {}},
            {'seq': 5, 'kind': 'end', 'mono_ns': 4 + int(gap_s * s)}]
    return recs


class TM(unittest.TestCase):
    """The pages' timing rule for a start after a clean move (checks.json
    start_after): within 30 s, or at least 65 s, after the move."""

    def tm(self, gap, then='attach'):
        return hc.tm(hc.read_history(dump(tm_history(gap, then))))

    def test_within_30_or_after_65_passes(self):
        for gap in (1, 29.9, 65, 120):
            v = self.tm(gap)
            self.assertEqual((v['verdict'], v['judged']), ('PASS', 1), (gap, v))

    def test_red_a_start_between_30_and_65_fails(self):
        for gap in (30.5, 40, 64.9):
            v = self.tm(gap)
            self.assertEqual(v['verdict'], 'FAIL', (gap, v))
            self.assertIn('within 30 s or after 65 s', v['findings'][0])

    def test_no_start_after_a_move_is_not_exercised(self):
        v = self.tm(40, then='write')
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('not exercised', v['findings'][0])

    def test_the_rule_is_data(self):
        row = hc.CHECKS['start_after'][0]
        self.assertEqual((row['after'], row['then'], row['within_seconds'], row['else_not_before_seconds']), ('move', 'attach', 30, 65))
        self.assertIn('docs/volume-lifecycle.md:307-313', row['cite'])


class VF(unittest.TestCase):
    """Every recorded store verify is clean, judged on its typed answer."""

    def vf(self, *verifies):
        return hc.check(dump(vf_history(*verifies)))['VF']

    def test_a_clean_pass_passes(self):
        orphans = dict(VF_CLEAN, OrphansChecked=True)
        v = self.vf(('verify', 0, VF_CLEAN), ('verify_orphans', 0, orphans))
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 2), v)

    def test_red_findings_fail_naming_each(self):
        bad = dict(VF_CLEAN, Findings=[{'Class': 'CORRUPT', 'Path': 'v1-abc/pool/x', 'Detail': 'bytes do not hash to the name'}])
        v = self.vf(('verify', 3, bad))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('CORRUPT v1-abc/pool/x', v['findings'][0])

    def test_red_an_orphan_fails(self):
        bad = dict(VF_CLEAN, OrphansChecked=True, Findings=[{'Class': 'ORPHAN', 'Path': 'v1-abc/seg/9', 'Detail': 'no reachable root names it'}])
        v = self.vf(('verify_orphans', 3, bad))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('ORPHAN', v['findings'][0])

    def test_red_what_is_not_evidence_is_unknown(self):
        for name, ver in (('incomplete', ('verify', 1, dict(VF_CLEAN, Complete=False, Incomplete='filer down'))),
                          ('orphans asked, not checked', ('verify_orphans', 0, VF_CLEAN)),
                          ('not json', ('verify', 0, 'garbled')),
                          ('a field of the wrong type', ('verify', 0, dict(VF_CLEAN, Chunks='40'))),
                          ('exit 0 with a finding', ('verify', 0, dict(VF_CLEAN, Findings=[{'Class': 'MISSING', 'Path': 'p', 'Detail': 'd'}]))),
                          ('exit 3 with none', ('verify', 3, VF_CLEAN))):
            v = self.vf(ver)
            self.assertEqual(v['verdict'], 'UNKNOWN', (name, v))

    def test_no_verify_is_not_exercised(self):
        v = hc.check(dump(vf_history()))['VF']
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('not exercised', v['findings'][0])


class StoreFault(unittest.TestCase):
    """C6 after a store fault: the requests between a store_pause record and
    the next step must each answer ok, and one at least must run. The paused
    snapshot's unknown is placed by the placement row (C6 and C0, one
    resolution)."""

    def case(self, followups, named=None):
        """v1: an observation, a store pause around snapshot s1 (unknown), a
        healthy point and the observation that places it (the name absent:
        did not), the store_pause record, then the follow-ups:
        [(verb, outcome)]."""
        steps = list(BASE) + [('obs', 'v1', 4, FILES, dict(WS, snapshots=[]))]
        steps += [('fault_apply', None, {'fault_key': 'store_pause:weed-filer', 'process': 'weed-filer', 'bound_seconds': 75}, 'ok'),
                  ('snapshot', 'v1', {'name': 's1', 'request': 'v1-s1', 'attempt': 1}, 'unknown'),
                  ('fault_restore', None, {'fault_key': 'store_pause:weed-filer', 'process': 'weed-filer'}, 'ok'),
                  ('obs', 'v1', 4, FILES, dict(WS, snapshots=[]))]
        recs = history(*steps)
        end = recs.pop()
        at = next(i for i, r in enumerate(recs) if r['kind'] == 'complete' and r.get('verb') == 'fault_restore') + 1
        recs.insert(at, {'seq': 0, 'kind': 'observe', 'verb': 'healthy', 'mono_ns': recs[at - 1]['mono_ns'], 'result': {'healthy': True, 'down': [], 'not_serving': []}})
        recs.append({'seq': 0, 'kind': 'observe', 'client': 'gen', 'verb': 'store_pause', 'volume': 'v1', 'mono_ns': recs[-1]['mono_ns'],
                     'result': {'after_op': 3, 'opno': 4, 'action': 'v3_op_snapshot', 'volume': 'v1', 'process': 'weed-filer', 'bound_seconds': 75,
                                'outcome': 'unknown', 'hit': True, 'followups': self.FOLLOWUPS if named is None else named}})
        for step in followups:
            verb, out = step[:2]
            vol, args = (step[2:] + (None, None))[:2]
            args = dict(self.ARGS.get(verb, {}), **(args or {}))
            n = len(recs)
            recs.append({'seq': n + 1, 'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': 'v1' if vol is None else vol, 'args': args, 'mono_ns': n + 1})
            recs.append({'seq': n + 2, 'kind': 'complete', 'of': n + 1, 'op': 'X.Y', 'verb': verb, 'volume': 'v1' if vol is None else vol, 'mono_ns': n + 2, 'outcome': out, 'result': {}})
        recs.append(end)
        for i, r in enumerate(recs):
            if r['kind'] == 'complete' and r['outcome'] == 'unknown':
                r['result'] = {'detail': 'deadline: the filer did not answer'}
            r['mono_ns'] = 2 * i + 2
            if 'from_mono_ns' in r:
                r['from_mono_ns'] = 2 * i + 1
            if r.get('volume') is None:
                r.pop('volume', None)
        return hc.check(dump(renumber(recs)))

    # The record's follow-ups, as the driver writes them (action, volume,
    # params), and the record args of the invocations they make.
    FOLLOWUPS = [{'action': 'v3_op_snapshot', 'volume': 'v1', 'params': {'name': 'v1-after4', 'volume': 'v1'}},
                 {'action': 'v3_op_read', 'volume': 'v1', 'params': {'lbas': '3 5', 'volume': 'v1'}},
                 {'action': 'v3_op_stop', 'volume': 'v1', 'params': {'volume': 'v1'}}]
    ARGS = {'snapshot': {'name': 'v1-after4', 'request': 'v1-v1-after4', 'attempt': 1}, 'stop': {'server': 'a-v1', 'epoch': 1}}
    RIGHT = [('snapshot', 'ok'), ('read', 'ok', None, {'lba': 3}), ('read', 'ok', None, {'lba': 5}), ('stop', 'ok')]

    def test_the_requests_after_a_store_pause_succeed(self):
        v = self.case(self.RIGHT)
        self.assertFalse(any('after the store fault' in x for x in v['C6']['findings']), v['C6'])
        # a later attempt of a named call is that call again
        v = self.case([self.RIGHT[0], ('snapshot', 'ok', None, {'attempt': 2})] + self.RIGHT[1:])
        self.assertFalse(any('after the store fault' in x for x in v['C6']['findings']), v['C6'])
        self.assertTrue(any('placed did not: by snapshot names' in x for x in v['C6']['findings']), v['C6'])
        self.assertFalse(any('outcome unknown' in x for x in v['C0']['findings']), v['C0'])   # C0: resolved by the same placement

    def test_red_a_refused_detach_after_a_store_pause_fails_c6(self):
        v = self.case(self.RIGHT[:3] + [('stop', 'refused')])
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertTrue(any('stop v1 answered refused: a request after a store fault must succeed' in x for x in v['C6']['findings']), v['C6'])

    def test_red_an_unknown_snapshot_after_a_store_pause_fails_c6(self):
        v = self.case([('snapshot', 'unknown')] + self.RIGHT[1:])
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertTrue(any('snapshot v1 answered unknown: a request after a store fault must succeed' in x for x in v['C6']['findings']), v['C6'])

    def test_red_a_follow_up_that_never_ran_fails_c6(self):
        v = self.case(self.RIGHT[:3])   # the record names a snapshot, reads and a detach
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertTrue(any('the follow-up v3_op_stop v1' in x and 'never ran' in x for x in v['C6']['findings']), v['C6'])

    WRONG = [('delete', 'ok')] + RIGHT[1:]   # as many requests as named, each ok, the first not the named one

    def unresolved(self, v):
        return [x for x in v['C6']['findings'] if 'cannot be resolved' in x]

    def test_red_a_missing_description_is_an_error_and_never_passes_by_count(self):
        import tempfile
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaises(ValueError):
                hc.PRODUCT.bind_product_dir(d)
        hc.PRODUCT.bind_product_dir(str(Path(hc.__file__).resolve().parent.parent / 'packs' / 'v3block' / 'product'))
        # A description lost at check time: every follow-up is unresolved,
        # and the evidence FAILS, with the right set as with the wrong one.
        with mock.patch.object(hc.PRODUCT, '_actions', {}):
            for steps in (self.WRONG, self.RIGHT):
                v = self.case(steps)
                self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
                self.assertTrue(self.unresolved(v), v['C6'])

    def test_red_mixed_known_and_unknown_follow_ups_fail_c6(self):
        named = self.FOLLOWUPS[:2] + [{'action': 'v3_op_unknown', 'volume': 'v1', 'params': {'volume': 'v1'}}] + self.FOLLOWUPS[2:]
        for steps in (self.RIGHT[:3] + [('unknown_verb', 'ok')] + self.RIGHT[3:], [('delete', 'ok')] + self.RIGHT[1:3] + [('unknown_verb', 'ok')] + self.RIGHT[3:]):
            v = self.case(steps, named)
            self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
            self.assertTrue(any('follow-up v3_op_unknown cannot be resolved' in x for x in v['C6']['findings']), v['C6'])

    def test_an_older_reader_matches_by_count_only_and_says_so(self):
        # A reader without followup_calls keeps the count rule, stated: an
        # equal count of wrong invocations is not caught there, and the
        # finding says the follow-ups were matched by count only.
        saved = hc.PRODUCT.followup_calls
        del hc.PRODUCT.followup_calls
        try:
            v = self.case(self.WRONG)
        finally:
            hc.PRODUCT.followup_calls = saved
        self.assertTrue(any('matched by count only' in x for x in v['C6']['findings']), v['C6'])
        self.assertFalse(any('is not the follow-up it names next' in x or 'cannot be resolved' in x for x in v['C6']['findings']), v['C6'])
        v = self.case(self.WRONG)   # the block reader again: caught
        self.assertTrue(any('is not the follow-up it names next' in x for x in v['C6']['findings']), v['C6'])

    def test_red_equal_count_but_not_the_named_follow_ups_fails_c6(self):
        # As many requests as named, each ok, but one is not what the record names.
        for name, steps in (('a wrong action', [('delete', 'ok')] + self.RIGHT[1:]),
                            ('a wrong volume', [('snapshot', 'ok', 'v2')] + self.RIGHT[1:]),
                            ('wrong parameters', [('snapshot', 'ok', None, {'name': 'v1-other'})] + self.RIGHT[1:]),
                            ('a wrong lba', self.RIGHT[:1] + [('read', 'ok', None, {'lba': 4})] + self.RIGHT[2:])):
            v = self.case(steps)
            self.assertEqual(v['C6']['verdict'], 'FAIL', (name, v['C6']))
            self.assertTrue(any('is not the follow-up it names next' in x for x in v['C6']['findings']), (name, v['C6']))

    # Another writer's request on another volume (the session's checkpoint
    # snapshot of sv, the steady load's write) inside the window: not a
    # request after the store fault on its subject, and not a follow-up.
    SESSION = ('snapshot', 'ok', 'sv', {'name': 'cp741', 'request': 'sv-cp741', 'attempt': 1})

    def test_another_volumes_request_in_the_window_is_not_a_follow_up(self):
        # The soak's cp741: the session's snapshot after the last follow-up
        # (the detach still open: before the next step), and one between.
        for name, steps in (('after the last', self.RIGHT + [self.SESSION]),
                            ('between', self.RIGHT[:2] + [self.SESSION] + self.RIGHT[2:])):
            v = self.case(steps)
            self.assertFalse(any('after the store fault' in x for x in v['C6']['findings']), (name, v['C6']))

    def test_red_a_wrong_follow_up_beside_another_volumes_request_still_fails_c6(self):
        for name, steps in (('a wrong action', [self.SESSION, ('delete', 'ok')] + self.RIGHT[1:]),
                            ('a refused detach', self.RIGHT[:3] + [self.SESSION, ('stop', 'refused')]),
                            ('a missing detach', self.RIGHT[:3] + [self.SESSION]),
                            ('nothing on its volume', [self.SESSION])):
            v = self.case(steps)
            self.assertEqual(v['C6']['verdict'], 'FAIL', (name, v['C6']))
            self.assertTrue(any('after the store fault' in x for x in v['C6']['findings']), (name, v['C6']))

    RESTORE = [{'action': 'v3_op_restore', 'volume': 'v1', 'params': {'volume': 'v1', 'snapshot': 's0', 'target_volume': 'v1r'}}]

    def test_a_restore_follow_up_is_matched_on_its_target(self):
        # A follow-up that touches another volume (a restore into a new
        # name, recorded on its target with the subject as its source)
        # cannot fail for its name alone.
        v = self.case([('restore', 'ok', 'v1r', {'source': 'v1', 'snapshot': 's0'})], self.RESTORE)
        self.assertFalse(any('after the store fault' in x for x in v['C6']['findings']), v['C6'])

    def test_red_a_restore_from_the_wrong_snapshot_or_refused_still_fails(self):
        for name, step in (('another snapshot', ('restore', 'ok', 'v1r', {'source': 'v1', 'snapshot': 's9'})),
                           ('refused', ('restore', 'refused', 'v1r', {'source': 'v1', 'snapshot': 's0'}))):
            v = self.case([step], self.RESTORE)
            self.assertTrue(any('after the store fault' in x for x in v['C6']['findings']), (name, v['C6']))

    def test_red_a_restore_into_the_wrong_target_fails(self):
        v = self.case([('restore', 'ok', 'WRONG', {'source': 'v1', 'snapshot': 's0'})], self.RESTORE)
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertTrue(any('after the store fault' in x for x in v['C6']['findings']), v['C6'])

    def test_red_an_extra_request_on_the_named_target_is_judged(self):
        # The restore's target is in the window's scope: an extra snapshot
        # of it is a request the record does not name.
        v = self.case([('restore', 'ok', 'v1r', {'source': 'v1', 'snapshot': 's0'}), ('snapshot', 'ok', 'v1r', {'name': 'x'})], self.RESTORE)
        self.assertTrue(any('is not the follow-up it names next' in x for x in v['C6']['findings']), v['C6'])

    def test_red_a_release_into_the_subject_from_another_source_is_judged(self):
        # A release recorded on another source with the subject as its target
        # touches the subject: it is in scope, and not a named follow-up.
        v = self.case(self.RIGHT[:2] + [('release', 'ok', 'v9', {'target': 'v1'})] + self.RIGHT[2:])
        self.assertTrue(any('is not the follow-up it names next' in x and 'release v9' in x for x in v['C6']['findings']), v['C6'])

    def test_red_an_unattributed_request_before_the_named_restore_is_judged(self):
        # A request with no volume and no endpoint cannot be told another
        # writer's: it stays in the window and is not the named follow-up.
        v = self.case([('restore', 'ok', '', {}), ('restore', 'ok', 'v1r', {'source': 'v1', 'snapshot': 's0'})], self.RESTORE)
        self.assertTrue(any('is not the follow-up it names next' in x for x in v['C6']['findings']), v['C6'])

    def test_red_nothing_after_a_store_pause_fails_c6(self):
        v = self.case([])
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertTrue(any('no request followed it' in x for x in v['C6']['findings']), v['C6'])

    def test_a_kill_beside_an_open_operation_is_no_overlap(self):
        # kill_during: the kill (no volume) invoked while a write is open.
        recs = [{'seq': 1, 'kind': 'invoke', 'op': 'X.W', 'verb': 'write', 'volume': 'v1', 'args': {'lba': 0}, 'mono_ns': 1},
                {'seq': 2, 'kind': 'invoke', 'op': 'Env.Kill', 'verb': 'kill', 'volume': '', 'args': {'process': 'blockvolume:0'}, 'mono_ns': 2},
                {'seq': 3, 'kind': 'complete', 'of': 2, 'op': 'Env.Kill', 'verb': 'kill', 'volume': '', 'mono_ns': 3, 'outcome': 'ok', 'result': {}},
                {'seq': 4, 'kind': 'complete', 'of': 1, 'op': 'X.W', 'verb': 'write', 'volume': 'v1', 'mono_ns': 4, 'outcome': 'unknown', 'result': {}}]
        self.assertEqual(hc.overlaps(hc.read_history(dump(recs))), set())


class NoDataVerbs(unittest.TestCase):
    """A plain cut changes no state the data checkers keep: a write
    overlapping it is judged; a snapshot, or a cut naming one, still counts;
    and an overlap withholds C0's placement only on its own volume."""

    def pair(self, second_verb, second_args, vol2='v1'):
        # A write of v1 open while the second operation is invoked and answered.
        return [{'seq': 1, 'kind': 'invoke', 'op': 'X.W', 'verb': 'write', 'volume': 'v1', 'args': {'lba': 0, 'sha256': A}, 'mono_ns': 1},
                {'seq': 2, 'kind': 'invoke', 'op': 'X.C', 'verb': second_verb, 'volume': vol2, 'args': second_args, 'mono_ns': 2},
                {'seq': 3, 'kind': 'complete', 'of': 2, 'op': 'X.C', 'verb': second_verb, 'volume': vol2, 'mono_ns': 3, 'outcome': 'ok', 'result': {}},
                {'seq': 4, 'kind': 'complete', 'of': 1, 'op': 'X.W', 'verb': 'write', 'volume': 'v1', 'mono_ns': 4, 'outcome': 'ok', 'result': {}},
                {'seq': 5, 'kind': 'invoke', 'op': 'Guest.Read', 'verb': 'read', 'volume': 'v1', 'args': {'lba': 0}, 'mono_ns': 5},
                {'seq': 6, 'kind': 'complete', 'of': 5, 'op': 'Guest.Read', 'verb': 'read', 'volume': 'v1', 'mono_ns': 6, 'outcome': 'ok', 'result': {'sha256': A}},
                {'seq': 7, 'kind': 'end', 'mono_ns': 7}]

    def test_a_write_overlapping_a_plain_cut_is_judged(self):
        recs = self.pair('cut', {'timeout_seconds': 300})
        self.assertEqual(hc.overlaps(hc.read_history(dump(recs))), set())
        out = hc.check(dump(recs))
        for name in ('C1', 'DUR'):
            self.assertNotIn('operations overlap', '\n'.join(map(str, out[name]['findings'])), out[name])
        self.assertEqual(out['C1']['verdict'], 'PASS', out['C1'])

    def test_red_a_write_overlapping_a_snapshot_still_counts(self):
        recs = self.pair('snapshot', {'name': 's1'})
        self.assertEqual(hc.overlaps(hc.read_history(dump(recs))), {'v1'})
        self.assertEqual(hc.check(dump(recs))['C1']['verdict'], 'UNKNOWN')

    def test_red_a_cut_naming_a_snapshot_still_counts(self):
        for args in ({'snapshot': 's1'}, {'name': 's1'}):
            recs = self.pair('cut', args)
            self.assertEqual(hc.overlaps(hc.read_history(dump(recs))), {'v1'}, args)

    def test_an_overlap_withholds_placement_only_on_its_volume(self):
        # v3: a write overlapping a snapshot (an overlap). v1, one at a time:
        # a write answered unknown, then a read showing its value. C0 places
        # v1's unknown (C6 resolves it), which a run-wide rule would not.
        v3 = [dict(r, volume='v3', seq=r['seq'] + 100, **({'of': r['of'] + 100} if 'of' in r else {}))
              for r in self.pair('snapshot', {'name': 's1'}, vol2='v3')[:4]]   # write and snapshot of v3, overlapping
        v1 = [{'seq': 201, 'kind': 'invoke', 'op': 'X.W', 'verb': 'write', 'volume': 'v1', 'args': {'lba': 0, 'sha256': B}, 'mono_ns': 201},
              {'seq': 202, 'kind': 'complete', 'of': 201, 'op': 'X.W', 'verb': 'write', 'volume': 'v1', 'mono_ns': 202, 'outcome': 'unknown', 'result': {'detail': 'x'}},
              {'seq': 203, 'kind': 'invoke', 'op': 'Guest.Read', 'verb': 'read', 'volume': 'v1', 'args': {'lba': 0}, 'mono_ns': 203},
              {'seq': 204, 'kind': 'complete', 'of': 203, 'op': 'Guest.Read', 'verb': 'read', 'volume': 'v1', 'mono_ns': 204, 'outcome': 'ok', 'result': {'sha256': B}}]
        recs = v3 + v1 + [{'seq': 205, 'kind': 'end', 'mono_ns': 205}]
        new = {r['seq']: i for i, r in enumerate(recs, 1)}   # a history's seqs run 1, 2, ...
        recs = [dict(r, seq=new[r['seq']], mono_ns=new[r['seq']], **({'of': new[r['of']]} if 'of' in r else {})) for r in recs]
        self.assertEqual(hc.overlaps(hc.read_history(dump(recs))), {'v3'})
        c0 = hc.check(dump(recs))['C0']
        self.assertFalse(any('write v1' in str(x) and 'not placed' in str(x) for x in c0['findings']), c0)
        self.assertEqual(c0['verdict'], 'PASS', c0)

if __name__ == '__main__':
    unittest.main()


class FindingKinds(unittest.TestCase):
    """The kind of a finding (history_check: Coverage, Note, a plain string a
    violation), and the FAIL's kind it gives: one rule for every checker."""

    def c3(self, *steps):
        return hc.check(dump(history(*steps)))['C3']

    def test_only_coverage_is_a_coverage_fail_never_pass(self):
        # A restore whose pair nothing crossed: C3's findings are all "not exercised".
        v = self.c3(('obs', 'v1', 4, FILES), ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'ok'))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(v['findings'] and all('not exercised' in x for x in v['findings']), v)
        self.assertEqual(v['kinds'], ['coverage'] * len(v['findings']))
        self.assertEqual(v['fail_kind'], 'coverage')
        out = io.StringIO()
        with tempfile.TemporaryDirectory() as d:
            p = Path(d) / 'history.jsonl'
            p.write_text('\n'.join(dump(history(('obs', 'v1', 4, FILES), ('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, 'ok')))) + '\n', encoding='utf-8')
            with contextlib.redirect_stdout(out):
                code = hc.main([str(p), '--checkers', 'C3'])
        self.assertEqual(code, 1)
        self.assertIn('C3 FAIL (coverage): ', out.getvalue())
        self.assertNotIn('C3 PASS', out.getvalue())

    def test_a_violation_beside_coverage_is_a_violation_fail(self):
        v = hc.mark({'verdict': 'FAIL', 'judged': 3, 'findings': [
            'v2 lba 1 seq 9 holds a write to v1 made after the snapshot',
            hc.Coverage('v2 -> v1 not exercised: no write to the target read back on the source at the same block')]})
        self.assertEqual(v['kinds'], ['violation', 'coverage'])
        self.assertEqual(v['fail_kind'], 'violation')

    def test_judged_zero_stays_fail(self):
        # No restore at all: C3 judges nothing, a coverage FAIL, not a PASS.
        v = self.c3(('obs', 'v1', 4, FILES))
        self.assertEqual((v['verdict'], v['judged'], v['fail_kind']), ('FAIL', 0, 'coverage'), v)
        # A checker that would PASS on nothing is a coverage FAIL too.
        with mock.patch.dict(hc.CHECKERS, {'C3': lambda recs: {'verdict': 'PASS', 'judged': 0, 'findings': ['context']}}):
            v = hc.check(dump(history(('obs', 'v1', 4, FILES))))['C3']
        self.assertEqual((v['verdict'], v['fail_kind'], v['kinds']), ('FAIL', 'coverage', ['coverage', 'note']), v)

    def test_notes_decide_nothing(self):
        v = hc.mark({'verdict': 'FAIL', 'judged': 0, 'findings': [hc.Coverage('C6 not exercised'), hc.Note('unknowns resolved: 0')]})
        self.assertEqual(v['fail_kind'], 'coverage')
        self.assertEqual(hc.mark({'verdict': 'PASS', 'judged': 2, 'findings': ['limit x: 2 of 2 refusal(s) judged']})['kinds'], ['note'])

    def test_every_not_exercised_form_is_coverage(self):
        # The forms a checker writes when the run did not exercise its rule,
        # in every checker's FAIL on histories that exercise nothing.
        for name, v in hc.check(dump(history(('obs', 'v1', 4, FILES)))).items():
            for text, kind in zip(v['findings'], v['kinds']):
                if 'not exercised' in text or 'judges nothing' in text or 'judged nothing' in text or 'nothing was exercised' in text:
                    self.assertEqual(kind, 'coverage', (name, text))


class FindingKindRuling(unittest.TestCase):
    """The kind of each border case (checks.json finding_kinds): violation
    when the history holds the evidence and the product broke a rule on
    it, coverage when the history lacks what is needed to judge."""

    def kind(self, v, contains):
        got = [k for x, k in zip(v['findings'], v['kinds']) if contains in x]
        self.assertTrue(got, v)
        return got[0]

    def test_the_rule_is_data(self):
        rows = json.loads((Path(hc.DEFAULT_PRODUCT) / 'checks.json').read_text(encoding='utf-8'))['finding_kinds']['rows']
        self.assertEqual({r['case'] for r in rows}, set(hc.CASES))
        self.assertTrue(all(r['kind'] in hc.KIND_NAMES and r['why'] for r in rows))
        bad = copy.deepcopy(hc.CHECKS)
        bad['finding_kinds']['rows'] = [r for r in bad['finding_kinds']['rows'] if r['case'] != 'unread_write']
        with tempfile.TemporaryDirectory() as d, mock.patch.object(hc, 'FINDING_KINDS', dict(hc.FINDING_KINDS)):
            for f in Path(hc.DEFAULT_PRODUCT).iterdir():
                (Path(d) / f.name).write_bytes(f.read_bytes())
            (Path(d) / 'checks.json').write_text(json.dumps(bad), encoding='utf-8')
            with self.assertRaises(ValueError):
                hc.load_product(d)
        hc.load_product(hc.DEFAULT_PRODUCT)

    def test_1_written_never_read_is_coverage(self):
        v = hc.check(dump(m2(('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}))))['C1']
        self.assertEqual((v['verdict'], self.kind(v, 'written, never read'), v['fail_kind']), ('FAIL', 'coverage', 'coverage'))

    def test_2_deleted_never_observed_is_coverage(self):
        v = hc.check(dump(m2(('delete', 'v1', {}, 'ok', {}))))['C7']
        self.assertEqual(self.kind(v, 'deleted but never observed'), 'coverage')

    def test_3_and_4_an_unknown_with_no_observation_is_coverage_in_c6_and_c0(self):
        recs = m2(('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}))
        v = hc.check(dump(recs))
        self.assertEqual(self.kind(v['C6'], 'unknown not resolved'), 'coverage')
        self.assertEqual(self.kind(v['C0'], 'outcome unknown'), 'coverage')

    def test_3_and_4_red_an_unknown_an_observation_cannot_place_is_a_violation_in_c6_and_c0(self):
        # The block was overwritten before its read: the read exists and cannot place it.
        recs = m2(('write', 'v1', {'lba': 0, 'sha256': A}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                  ('write', 'v1', {'lba': 0, 'sha256': T}, 'ok', {}), ('read', 'v1', {'lba': 0}, 'ok', {'sha256': T}))
        v = hc.check(dump(recs))
        self.assertEqual(self.kind(v['C6'], 'unknown not resolved'), 'violation')
        self.assertEqual(self.kind(v['C0'], 'outcome unknown'), 'violation')
        self.assertEqual(v['C6']['fail_kind'], 'violation')
        # A snapshot with an observation after it but no clean one before it: an existing observation cannot place it.
        v = hc.check(dump(m2(('snapshot', 'v1', {'name': 's1'}, 'unknown', {}), KILL, RESTART, ('healthy', True),
                             ('obs', 'v1', live(['HEAD', 'VOLUME', ROOT1])))))
        self.assertEqual(self.kind(v['C6'], 'unknown not resolved'), 'violation')
        self.assertEqual(self.kind(v['C0'], 'outcome unknown'), 'violation')

    def test_5_a_kill_whose_restart_never_came_back_in_the_history_is_a_violation(self):
        v = hc.check(dump(m2(('healthy', True), KILL, RESTART, ('healthy', False))))['C6']
        self.assertEqual(self.kind(v, 'no healthy point after it'), 'violation')

    def test_5_a_history_that_ends_before_the_restart_or_its_wait_is_coverage(self):
        for steps in ((('healthy', True), KILL), (('healthy', True), KILL, RESTART)):
            v = hc.check(dump(m2(*steps)))['C6']
            self.assertEqual(self.kind(v, 'no healthy point after it'), 'coverage', steps)

    def test_6_an_unfinished_history_is_a_coverage_fail_of_every_checker(self):
        recs = m2(('write', 'v1', {'lba': 0, 'sha256': A}, 'ok', {}))[:-1]
        for name, v in hc.check(dump(recs)).items():
            self.assertEqual((v['verdict'], v['fail_kind'], len(v['findings'])), ('FAIL', 'coverage', 1), (name, v))
            self.assertIn('no end record', v['findings'][0])
        for name, v in hc.check([]).items():
            self.assertEqual((v['verdict'], v['fail_kind']), ('FAIL', 'coverage'), (name, v))


class RestartFailed(unittest.TestCase):
    """A kill with no healthy point after it whose restart was answered
    other than ok holds the evidence: the product was asked to come back
    and did not. A violation (kill_restart_failed), with or without a
    healthy record after the restart."""

    def test_a_restart_answered_not_ok_is_a_violation(self):
        for outcome in ('refused', 'unknown'):
            for tail in ((), (('healthy', False),)):
                steps = (('healthy', True), KILL, ('restart', '', {'process': 'blockvolume:0'}, outcome, {})) + tail
                v = hc.check(dump(m2(*steps)))['C6']
                got = [k for x, k in zip(v['findings'], v['kinds']) if 'no healthy point after it' in x]
                self.assertEqual(got, ['violation'], (outcome, tail, v))
                self.assertEqual(v['fail_kind'], 'violation', (outcome, tail, v))

    def test_red_a_restart_answered_ok_with_no_healthy_record_after_it_stays_coverage(self):
        v = hc.check(dump(m2(('healthy', True), KILL, RESTART)))['C6']
        self.assertEqual([k for x, k in zip(v['findings'], v['kinds']) if 'no healthy point after it' in x], ['coverage'], v)


class ReleaseProbeExemption(unittest.TestCase):
    """checks.json c3_exemption: the set-aside pair's target -> source
    direction is exempt only when the history shows its release answered
    refused, with no target write before it, the source stopped or
    reserved at it and never serving again; one per run at most."""

    def pair(self, src='v1', tgt='v2', sha=A):
        # Content, a snapshot, the restore, then source -> target exercised.
        return (('write', src, {'lba': 0, 'sha256': sha}, 'ok', {}), ('snapshot', src, {'name': 's1'}, 'ok', {}),
                ('restore', tgt, {'source': src, 'snapshot': 's1'}, 'ok', {}),
                ('write', src, {'lba': 0, 'sha256': sha[:-1] + 'x'}, 'ok', {}), ('read', tgt, {'lba': 0}, 'ok', {'sha256': sha}))

    def release(self, src='v1', tgt='v2', outcome='refused'):
        return ('release', src, {'target': tgt, 'expect': 'refused'}, outcome, {})

    def stop(self, vol='v1'):
        return ('stop', vol, {}, 'ok', {})

    def c3(self, *steps, declare='issue'):
        """C3 on the history of steps; each release declared as the probe by
        a gen_step forced probe written at issue (declare='issue'), after
        its completion ('late'), or not at all (None)."""
        return hc.check(dump(self.hist(steps, declare)))['C3']

    def hist(self, steps, declare='issue'):
        recs = m2(*steps)
        out = []
        for r in recs:
            if declare and r['kind'] == 'invoke' and r['verb'] == 'release':
                step = {'seq': 0, 'kind': 'observe', 'client': 'gen', 'verb': 'gen_step', 'volume': r['volume'], 'mono_ns': r['mono_ns'],
                        'result': {'opno': 1, 'action': 'v3_op_release', 'forced': 'probe', 'negative': 'release a live restore target',
                                   'params': {'volume': r['volume'], 'target_volume': r['args']['target'], 'expect': 'refused'}}}
                if declare == 'issue':
                    out.append(step)
                    out.append(r)
                    continue
                self.late = step
            out.append(r)
            if declare == 'late' and r['kind'] == 'complete' and r.get('verb') == 'release':
                out.append(dict(self.late, mono_ns=r['mono_ns']))
        return renumber(out)

    def owed(self, v):
        return any('v2 -> v1 not exercised' in x for x in v['findings'])

    def test_a_refused_release_of_a_stopped_source_exempts_target_to_source(self):
        v = self.c3(*self.pair(), self.stop(), self.release())
        self.assertEqual((v['verdict'], v['exempt_directions']), ('PASS', 1), v)
        self.assertTrue(any('v2 -> v1 exempt: the release probe' in x for x in v['findings']), v)

    def test_red_the_direction_stays_owed(self):
        for name, steps in {
            'no release issued': self.pair() + (self.stop(),),
            'the release answered ok': self.pair() + (self.stop(), self.release(outcome='ok')),
            'the release answered unknown': self.pair() + (self.stop(), self.release(outcome='unknown')),
            'a write to the target before it': self.pair() + (('write', 'v2', {'lba': 1, 'sha256': T}, 'ok', {}), self.stop(), self.release()),
            'refused while the source serves': self.pair() + (self.release(),),
            'the source serves again after it': self.pair() + (self.stop(), self.release(), ('attach', 'v1', {}, 'ok', {})),
            'an unknown attach of the source after it': self.pair() + (self.stop(), self.release(), ('attach', 'v1', {}, 'unknown', {})),
        }.items():
            v = self.c3(*steps)
            self.assertTrue(self.owed(v), (name, v))
            self.assertEqual(v['exempt_directions'], 0, (name, v))
            self.assertEqual(v['fail_kind'], 'coverage', (name, v))

    def test_red_two_declared_probes_in_one_run_break_the_rule(self):
        steps = self.pair() + self.pair('v3', 'v4', S) + (self.stop(), self.release(), self.stop('v3'), self.release('v3', 'v4'))
        v = self.c3(*steps)
        self.assertEqual((v['verdict'], v['fail_kind']), ('FAIL', 'violation'), v)
        self.assertTrue(any(x.startswith('C3 rule broken: 2 release probe steps declared') for x in v['findings']), v)
        # Whatever their outcomes: two declared probes answered ok are a violation too.
        v = self.c3(*(self.pair() + self.pair('v3', 'v4', S) + (self.stop(), self.release(outcome='ok'), self.stop('v3'), self.release('v3', 'v4', 'ok'))))
        self.assertTrue(any(x.startswith('C3 rule broken: 2 release probe steps declared') for x in v['findings']), v)

    def test_red_the_history_conditions_true_and_no_declaration_is_not_exempt(self):
        v = self.c3(*self.pair(), self.stop(), self.release(), declare=None)
        self.assertTrue(self.owed(v), v)
        self.assertEqual((v['exempt_directions'], v['fail_kind']), (0, 'coverage'), v)
        # Two accidental releases (run6-M1's case) are no violation: they declare nothing.
        steps = self.pair() + self.pair('v3', 'v4', S) + (self.stop(), self.release(), self.stop('v3'), self.release('v3', 'v4'))
        v = self.c3(*steps, declare=None)
        self.assertEqual((v['fail_kind'], v['exempt_directions']), ('coverage', 0), v)

    def test_red_a_declaration_recorded_after_the_completion_is_refused(self):
        v = self.c3(*self.pair(), self.stop(), self.release(), declare='late')
        self.assertTrue(self.owed(v), v)
        self.assertEqual(v['fail_kind'], 'violation', v)
        self.assertTrue(any('declares a release probe after its release completed' in x for x in v['findings']), v)

    def test_red_a_declared_probe_answered_ok_is_not_exempt_and_c0_flags_it(self):
        recs = self.hist(self.pair() + (self.stop(), self.release(outcome='ok')))
        v = hc.check(dump(recs))
        self.assertTrue(self.owed(v['C3']), v['C3'])
        self.assertEqual(v['C3']['exempt_directions'], 0)
        self.assertTrue(any(x.startswith('declared refusal answered ok: release v1') for x in v['C0']['findings']), v['C0'])


FM_S = 10**9
FM_W0 = 1795900000000000000   # wall - mono offset of every observation


def fm_ws(state, expiry, validity):
    return {'exit': 0, 'text': ['volume: v1 (query snapshot, not authority to serve)', 'replica: r1', 'epoch: 1', 'lease state: %s' % state,
                                'holder: r1@1 (logical replica)', 'lease expiry_ns: %d; host validity_ns at query: %d' % (expiry, validity),
                                'recorded ACK: none', 'host: unknown (not recorded by the master); issued moves and bindings below are separate facts']}


def fm_history(admit_before=False, refuse_after=False, read1=None, read0=None, ack0_after_serving=False, kill=False,
               host0_serves_after=False, exit_status=78, reason='moved', unknown_later_cut=False, unread_after=False,
               no_dry_run=False, kept=7, gen1=None, timer_on=False, lsn=False, kept_lsn=None, last0=None, master_restart_at=None,
               refuse_at=90, refuse_detail='admissible at 2026-11-29T05:00:00Z, master clock', overlap_writes=False,
               dry_refusal=None, b_interval=None, host0_read=None, refuse_done=None, restart_from=None,
               no_gen1=False, pos1=None, epoch1=2, holder1='srv1/r2', counters=None, root1='R0', no_root=False, rewrite1=None,
               lost_until=90, lost_proven=True, same_host=True, moff=None, merr=None, text_move=False, typed_no_id=False,
               host0_read1=None, b_unflushed=False, lost_after='kept', b_host='host0', reads1_more=(), kill_after=None, level=None):
    """A T8 forced-move history on the history's clock (1 s steps): v1 on
    host 0; lba 0 written (A) before the published cut, lba 1 written (B)
    after it; the cut proven at 20 s; a dry run refused before the floor
    (the pre-cut lease expiry + 20 s skew = 40 s); the move admitted at 60 s;
    host 1 serves generation `gen1` (the kept + 1: its claim, counted by its
    own counters), at the kept LSN (3 unless given), the move's new epoch 2
    and holder srv1/r2, root R0 (host 0's); host 1 reads lba 0 (A) and lba 1 (its
    pre-cut value Z: the expected, counted loss); the uncut; host 0 exits 78
    moved. Each keyword plants one red."""
    S = FM_S
    recs = []

    def add(r, at):
        r['seq'] = len(recs) + 1
        r['mono_ns'] = int(at * S)
        recs.append(r)
        return r

    def op(verb, vol, args, outcome, result, at, done=None):
        inv = add({'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args}, at)
        add({'kind': 'complete', 'of': inv['seq'], 'op': 'X.Y', 'verb': verb, 'volume': vol, 'outcome': outcome, 'result': result}, done if done is not None else at)
        return inv

    def obs(vol, at, result):
        r = add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': vol, 'from_mono_ns': at * S - S // 2, 'result': result}, at)
        r['from_wall_ns'] = r['from_mono_ns'] + FM_W0
        return r

    A, B, Z = 'a' * 64, 'b' * 64, 'z' * 64
    w = lambda n: {'lsn': n} if lsn else {}
    hdr = {}
    if same_host is not None:
        hdr['master_same_host'] = same_host
    if moff is not None:
        hdr['master_clock_offset_ns'], hdr['master_clock_offset_err_ns'] = int(moff * S), int(merr * S)
    add({'kind': 'observe', 'client': 'runner', 'verb': 'run_header', 'result': hdr}, 0.1)
    # host 0's attach: its cut timer and snapshot schedule off (or the timer on)
    op('attach', 'v1', {'host': 'host0', 'chunk_capture_interval': '60s' if timer_on else '0', 'chunk_snapshot_schedule': 'off'}, 'ok', {}, 0.5, 0.6)
    # the pre-cut lease expiry: 20 s on the history's clock, so the floor = 40 s
    diag0 = {} if no_root else {'head_diag': {'current': 'R0'}}
    lvl = {} if level is None else {'chunk_stats': {'FormatV11': level == 1, 'FormatLevelBehindVolume': False}}   # the holder's attach level
    obs('v1', 1, dict({'host': 'host0', 'head': {'gen': 6}, 'workspace': fm_ws('granted', 20 * S + FM_W0, 19 * S)}, **diag0, **lvl))
    op('write', 'v1', {'lba': 1, 'sha256': Z, 'host': 'host0'}, 'ok', w(1), 2, 2)
    op('write', 'v1', {'lba': 0, 'sha256': A, 'host': 'host0'}, 'ok', w(2), 3, 3)
    op('cut', 'v1', {'host': 'host0'}, 'ok', {}, 4, 5)
    b_args = dict({'lba': 1, 'sha256': B}, **({'flush': False} if b_unflushed else {}))
    if b_host is not None:
        b_args['host'] = b_host   # None: the write names no host
    op('write', 'v1', b_args, 'ok',
       {'lsn_before': b_interval[0], 'lsn_after': b_interval[1]} if b_interval else w(3), 6, 6)
    if overlap_writes:
        # a write to lba 4 in flight across the one above (invoked before its completion)
        op('write', 'v1', {'lba': 4, 'sha256': A, 'host': 'host0'}, 'ok', w(3), 5.5, 6.5)
    if unread_after:
        op('write', 'v1', {'lba': 5, 'sha256': B, 'host': 'host0'}, 'ok', w(4), 7, 7)
    if last0 is not None:
        obs('v1', 10, {'host': 'host0', 'head': {'gen': last0[0]}, 'head_diag': dict({'position': last0[1]}, **({} if no_root else {'current': 'R0'}))})
    if unknown_later_cut:
        op('cut', 'v1', {'host': 'host0'}, 'unknown', {}, 8, 9)
    op('fault_apply', '', {'fault_key': 'net_cut:host0', 'resource': 'host0'}, 'ok', {}, 19, 20)
    if host0_read is not None:
        op('read', 'v1', {'lba': 0, 'host': 'host0'}, host0_read[1], {'sha256': A} if host0_read[1] == 'ok' else {}, host0_read[0], host0_read[0])
    if host0_read1 is not None:
        # host 0 reads lba 1 BEFORE the move: (time, value returned)
        op('read', 'v1', {'lba': 1, 'host': 'host0'}, 'ok', {'sha256': host0_read1[1]}, host0_read1[0], host0_read1[0])
    if not no_dry_run:
        op('force_move', 'v1', {'target_host': 'host1', 'dry_run': True}, 'refused',
           dry_refusal or {'reason': 'barrier', 'detail': 'admissible at 2026-11-29T05:00:00Z, master clock'}, 25, 25)
    if kill:
        op('kill', '', {'process': 'blockvolume:0', 'volume': 'v1', 'signal': 'KILL'}, 'ok', {}, 26, 26)
    if admit_before:
        op('force_move', 'v1', {'target_host': 'host1', 'dry_run': True}, 'ok', {}, 30, 30)
    if master_restart_at is not None:
        op('restart', '', {'process': 'blockmaster'}, 'ok', {'started_wall_ns': 1}, master_restart_at - 1 if restart_from is None else restart_from, master_restart_at)
    if refuse_after:
        op('force_move', 'v1', {'target_host': 'host1', 'dry_run': False}, 'refused', {'detail': refuse_detail}, refuse_at,
           refuse_at if refuse_done is None else refuse_done)
    kl = 3 if kept_lsn is None else kept_lsn
    kept_res = {'kept_gen': kept, 'kept_lsn': kl, 'new_epoch': 2, 'new_host': 'srv1', 'new_replica': 'r2', 'exit': 0 if lost_proven else 4,
                'lost_range_proven': lost_proven}
    kept_res['lost_range_typed'], kept_res['identity_source'] = True, 'typed'
    if lost_after is not None:
        kept_res['lost_after_lsn'] = kl if lost_after == 'kept' else lost_after   # the range's start: the kept LSN
    if lost_until is not None:
        kept_res['lost_until_ns'] = FM_W0 + int(lost_until * S)
    if text_move:
        # the text answer: no typed range, the identity from the issued line
        kept_res.pop('lost_range_typed')
        kept_res.pop('lost_until_ns', None)
        kept_res['identity_source'] = 'text'
    if typed_no_id:
        # a --json answer without the identity fields (the product before they are added)
        for k in ('new_epoch', 'new_host', 'new_replica', 'identity_source'):
            kept_res.pop(k)
    op('force_move', 'v1', {'target_host': 'host1', 'dry_run': False}, 'ok', kept_res, 100, 101)
    g1 = (7 if kept is None else kept) + 1 if gen1 is None else gen1
    head1 = {'epoch': epoch1, 'holder': holder1}
    if not no_gen1:
        head1['gen'] = g1
    diag1 = {'position': kl if pos1 is None else pos1}
    if not no_root:
        diag1['current'] = root1
    claims = {'claim': g1 - (7 if kept is None else kept)} if counters is None else counters
    res1 = {'host': 'host1', 'serving': True, 'pid': 4243, 'start': '901', 'head': head1, 'head_diag': diag1}
    if claims != 'missing':
        res1['holder'] = {'process_id': 'p9', 'head_writes': claims, 'unknown_outcome': {}}
    serving = obs('v1', 103, res1)
    if ack0_after_serving:
        # a host-0 write answered after host 1 served: two holders
        inv = add({'kind': 'invoke', 'op': 'X.Y', 'verb': 'write', 'volume': 'v1', 'args': {'lba': 2, 'sha256': A, 'host': 'host0'}}, 99)
        add({'kind': 'complete', 'of': inv['seq'], 'op': 'X.Y', 'verb': 'write', 'volume': 'v1', 'outcome': 'ok', 'result': {}}, 104)
    if rewrite1 is not None:
        # host 1 rewrites lba 1 after the move, before its read: (outcome, value)
        op('write', 'v1', {'lba': 1, 'sha256': rewrite1[1], 'host': 'host1'}, rewrite1[0], w(5), 104, 104)
    op('read', 'v1', {'lba': 0, 'host': 'host1'}, 'ok', {'sha256': read0 or A}, 105, 105)
    op('read', 'v1', {'lba': 1, 'host': 'host1'}, 'ok', {'sha256': read1 or Z}, 106, 106)
    if kill_after is not None:
        # host 1's holder killed after the move (the history's clock)
        op('kill', '', {'process': 'blockvolume:1', 'volume': 'v1', 'signal': 'KILL'}, 'ok', {}, kill_after, kill_after)
    for at, lba, sha in reads1_more:
        # host 1's later reads, after its first: (time, lba, value returned)
        op('read', 'v1', {'lba': lba, 'host': 'host1'}, 'ok', {'sha256': sha}, at, at)
    op('fault_restore', '', {'fault_key': 'net_cut:host0', 'resource': 'host0'}, 'ok', {}, 110, 110)
    if host0_serves_after:
        obs('v1', 112, {'host': 'host0', 'serving': True})
    add({'kind': 'observe', 'client': 'runner', 'verb': 'unit_restart', 'result': {'volume': 'v1', 'host': 'host0', 'pid': '4242', 'start': '100', 'exit_status': exit_status, 'reason': reason}}, 115)
    add({'kind': 'end'}, 120)
    # The records' order is the clock's: sort by time, renumber.
    recs.sort(key=lambda r: (r['mono_ns'], r['seq']))
    old = {r['seq']: i + 1 for i, r in enumerate(recs)}
    for i, r in enumerate(recs):
        r['seq'] = i + 1
        if r['kind'] == 'complete':
            r['of'] = old[r['of']]
    return recs


class FM(unittest.TestCase):
    """FM, T8's forced move after a network cut (checks.json net_cut), each
    rule a violation with its red and its green, on the history's clock."""

    def fm(self, **kw):
        return hc.check(dump(fm_history(**kw)))['FM']

    def has(self, v, text, kind='violation'):
        return any(text in x and hc.kind_of(x) == kind for x in v['findings'])

    def test_green_the_whole_forced_move(self):
        v = self.fm()
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 1), v)
        self.assertTrue(any("host 1's image is cut seq" in x and '(published)' in x and 'lost on host 1 (expected, counted): 1 of 1 read back, 0 not read back' in x
                            for x in v['findings']), v)

    # (1) the barrier
    def test_red_a_move_admitted_before_the_barrier(self):
        v = self.fm(admit_before=True)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(self.has(v, "(dry run) admitted 10.000 s before the barrier's floor"), v)

    def test_red_a_move_refused_after_the_barrier(self):
        v = self.fm(refuse_after=True)
        self.assertTrue(self.has(v, "refused by the barrier 5.000 s after its ceiling (the cut + regrant 65 s"), v)

    # The architect's early read (#208): the narrowings and the image from
    # the product's answers.
    def test_a_non_barrier_refusal_after_the_ceiling_is_not_a_violation(self):
        v = self.fm(refuse_after=True, refuse_detail='refused: request id already used')
        self.assertFalse(any('refused by the barrier' in x for x in v['findings']), v)
        self.assertTrue(any('for another reason' in x and 'not judged' in x for x in v['findings']), v)
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_a_master_restart_moves_the_ceiling(self):
        # the cut at 20 s: ceiling 85 s; a master restart completed at 60 s
        # moves it to 60 + 50 = 110 s (master_barrier at format level 1, which
        # the history shows: level 0 and no level are test_format_level's).
        v = self.fm(refuse_after=True, master_restart_at=60, refuse_at=90, level=1)
        self.assertFalse(any('refused by the barrier' in x for x in v['findings']), v)
        v = self.fm(refuse_after=True, master_restart_at=60, refuse_at=99, level=1)
        self.assertFalse(any('refused by the barrier' in x for x in v['findings']), v)
        v = self.fm(refuse_after=True, master_restart_at=40, refuse_at=95, level=1)   # 40 + 50 = 90 > 85: refused 5 s after
        self.assertTrue(self.has(v, 'refused by the barrier 5.000 s after its ceiling (the master restart seq'), v)

    def test_red_a_later_master_restart_does_not_excuse_an_earlier_late_refusal(self):
        # the ceiling is computed per refusal, from restarts completed before
        # it: the refusal at 90 s (ceiling 85 s) FAILS though a restart at
        # 120 s would put a ceiling at 170 s.
        v = self.fm(refuse_after=True, master_restart_at=120, refuse_at=90)
        self.assertTrue(self.has(v, 'refused by the barrier 5.000 s after its ceiling (the cut + regrant 65 s'), v)
        self.assertEqual(v['verdict'], 'FAIL', v)
        # green: the same restart completed before the refusal moves its ceiling
        v = self.fm(refuse_after=True, master_restart_at=60, refuse_at=90)
        self.assertFalse(any('refused by the barrier' in x for x in v['findings']), v)

    def test_a_master_restart_overlapping_the_refusal_call_is_not_judged(self):
        # the refusal invoked at 90 s (ceiling 85 s) and answered at 92 s; a
        # master restart overlapping it may have re-armed the barrier the call
        # met (activation precedes the restart's completion): not judged,
        # never a FAIL. Completed inside the call (90..91), and straddling it
        # whole (89..93).
        for frm, done in ((90, 91), (89, 93)):
            v = self.fm(refuse_after=True, refuse_at=90, refuse_done=92, restart_from=frm, master_restart_at=done)
            self.assertFalse(any('refused by the barrier' in x for x in v['findings']), (frm, done, v))
            self.assertTrue(any('a master restart overlapped the call' in x and 'not judged' in x for x in v['findings']), (frm, done, v))
            self.assertEqual(v['verdict'], 'PASS', (frm, done, v))
        # invoked at 93 s, after the refusal's completion at 92 s: still FAILS
        v = self.fm(refuse_after=True, refuse_at=90, refuse_done=92, restart_from=93, master_restart_at=94)
        self.assertTrue(self.has(v, 'refused by the barrier 5.000 s after its ceiling (the cut + regrant 65 s'), v)
        self.assertEqual(v['verdict'], 'FAIL', v)

    def test_the_floor_is_said_to_sit_below_the_real_barrier(self):
        v = self.fm()
        self.assertTrue(any('at or below the real barrier (the latest deadline + skew; at format level 0 also the stored horizon + skew): this PASS does not show the barrier exact' in x for x in v['findings']), v)

    def test_green_a_background_cut_covered_by_the_kept_lsn(self):
        # host 0's timer on (it may cut by itself): a background cut published
        # B (LSN 3) after the recorded cut; the move kept LSN 3; host 1 reads B.
        v = self.fm(timer_on=True, lsn=True, kept_lsn=3, last0=(7, 3), read1='b' * 64)
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any("host 1's image is the kept LSN 3" in x and '0 of 0 read back' in x for x in v['findings']), v)
        # a write above the kept LSN read back new is a mix
        v = self.fm(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2), read1='b' * 64)
        self.assertTrue(self.has(v, 'read values written above the kept LSN 2'), v)
        # one read back old is the counted loss
        v = self.fm(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2))
        self.assertTrue(any('lost on host 1 (expected, counted): 1 of 1 read back' in x for x in v['findings']), v)

    # The architect's condition on 909ee61: overlapping writes refuse the
    # LSN mapping (the recorded LSN is a write's own only one at a time).
    def test_red_overlapping_writes_do_not_use_the_lsn_mapping(self):
        v = self.fm(timer_on=True, lsn=True, kept_lsn=3, last0=(7, 3), read1='b' * 64, overlap_writes=True)
        self.assertFalse(any("host 1's image is the kept LSN" in x for x in v['findings']), v)
        self.assertTrue(self.has(v, 'writes overlapped: the LSN mapping is not used', 'coverage'), v)
        # with the timer and schedule recorded off, the recorded cuts decide instead
        v = self.fm(lsn=True, kept_lsn=3, last0=(7, 3), overlap_writes=True)
        self.assertTrue(any('writes overlapped: the LSN mapping is not used' in x for x in v['findings']), v)
        self.assertTrue(any("host 1's image is cut seq" in x for x in v['findings']), v)
        # one at a time, the mapping is used
        v = self.fm(timer_on=True, lsn=True, kept_lsn=3, last0=(7, 3), read1='b' * 64)
        self.assertTrue(any("host 1's image is the kept LSN 3" in x for x in v['findings']), v)

    # #211: the write's LSN is an interval (before, after] from HeadLSN read
    # before its invoke and after its ack.
    def test_the_write_lsn_interval(self):
        base = dict(timer_on=True, lsn=True, kept_lsn=3, last0=(7, 3))
        # a flush between the ack and the after-read: (2, 5] straddles K = 3,
        # EITHER: read back new or old, never a mix
        for got in ('b' * 64, 'z' * 64):
            v = self.fm(b_interval=(2, 5), read1=got, **base)
            self.assertEqual(v['verdict'], 'PASS', (got, v))
            self.assertTrue(any('straddling it (either): 1' in x for x in v['findings']), v)
        # after <= K: in the image
        v = self.fm(b_interval=(2, 3), read1='b' * 64, **base)
        self.assertEqual(v['verdict'], 'PASS', v)
        # before >= K: out of it (the counted loss; read back new, a mix)
        v = self.fm(b_interval=(3, 4), **base)
        self.assertTrue(any('lost on host 1 (expected, counted): 1 of 1 read back' in x for x in v['findings']), v)
        v = self.fm(b_interval=(3, 4), read1='b' * 64, **base)
        self.assertTrue(self.has(v, 'read values written above the kept LSN 3'), v)

    # r2.588: host 0 answering a read once its lease expired, after the cut.
    def test_red_host_0_answers_a_read_after_its_lease_expired(self):
        v = self.fm(host0_read=(41, 'ok'))
        self.assertTrue(self.has(v, 'host 0 answered read seq'), v)
        self.assertTrue(self.has(v, 'after its lease expired (the cut + the serving bound 20 s'), v)
        self.assertFalse(any('host 0 answered read' in x for x in self.fm(host0_read=(39, 'ok'))['findings']))
        for outcome in ('unknown', 'refused'):   # a failed read answers refused
            self.assertFalse(any('host 0 answered read' in x for x in self.fm(host0_read=(45, outcome))['findings']), outcome)

    def test_red_a_record_on_a_second_clock_is_refused_as_input(self):
        # The fences compare mono_ns across records: one clock, the runner's.
        recs = fm_history(host0_read=(41, 'ok'))
        rd = next(r for r in recs if r['kind'] == 'invoke' and r['verb'] == 'read' and (r.get('args') or {}).get('host') == 'host0')
        rd['clock'] = 'host0'
        v = hc.check(dump(recs))['FM']
        self.assertEqual((v['verdict'], v['judged']), ('UNKNOWN', 0), v)
        self.assertTrue(any('seq %d stamped on a second clock' % rd['seq'] in x and 'refused as input' in x for x in v['findings']), v)
        self.assertFalse(any('host 0 answered read' in x for x in v['findings']), v)
        recs = nh_history()
        recs[-2]['clock'] = 'host1'
        v = hc.check(dump(recs))['NH']
        self.assertEqual((v['verdict'], v['judged']), ('UNKNOWN', 0), v)
        self.assertTrue(any('stamped on a second clock' in x for x in v['findings']), v)

    def test_red_kept_lsn_disagreeing_with_host_0s_last_head_is_unknown(self):
        v = self.fm(timer_on=True, lsn=True, kept_lsn=3, last0=(7, 2), read1='b' * 64)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('but host 0 last printed generation 7, position 2' in x and 'UNKNOWN' in x for x in v['findings']), v)

    def test_red_the_timer_on_with_no_lsn_is_coverage_never_a_mix(self):
        v = self.fm(timer_on=True, read1='b' * 64)
        self.assertFalse(any('is a mix' in x for x in v['findings']), v)
        self.assertTrue(self.has(v, 'host 0 may have cut by itself', 'coverage'), v)

    def test_red_no_refusal_before_the_barrier_is_coverage(self):
        v = self.fm(no_dry_run=True)
        self.assertTrue(self.has(v, 'no forced move refused by the barrier', 'coverage'), v)

    # #210: exit 2 (refused locally), exit 5 (not authorized) and exit 1
    # without 'admissible at' are all recorded refused; only reason
    # "barrier" shows the barrier exercised.
    def test_red_a_refusal_not_by_the_barrier_does_not_exercise_it(self):
        for res in ({'reason': 'refused_locally', 'detail': 'refused locally: nothing sent'}, {'reason': 'not_authorized', 'detail': 'not authorized'},
                    {'detail': 'refused: no such volume'}):
            v = self.fm(dry_refusal=res)
            self.assertTrue(self.has(v, 'no forced move refused by the barrier (reason barrier) before its floor: the barrier not exercised', 'coverage'), (res, v))
            self.assertNotEqual(v['verdict'], 'PASS', (res, v))

    # (2) host 1's image is one cut's
    def test_red_a_mix_newer_than_the_published_cut(self):
        v = self.fm(read1='b' * 64)
        self.assertTrue(self.has(v, "host 1's image after move seq"), v)
        self.assertTrue(self.has(v, 'is a mix'), v)

    def test_green_a_later_cut_of_unknown_outcome_explains_it(self):
        v = self.fm(read1='b' * 64, unknown_later_cut=True)
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('(unknown)' in x and '0 of 0 read back' in x for x in v['findings']), v)

    # #208 review: missing identity evidence is never a silent agreement.
    def test_red_a_missing_kept_generation_is_unknown(self):
        v = self.fm(kept=None)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any("the move's kept generation (kept_gen) not recorded: host 1's identity not proven" in x for x in v['findings']), v)
        self.assertEqual(self.fm()['verdict'], 'PASS')

    def test_red_host_1s_first_observation_without_a_generation_is_unknown(self):
        v = self.fm(no_gen1=True)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any("host 1's printed generation not recorded: host 1's identity not proven" in x for x in v['findings']), v)

    def test_red_no_host_1_observation_after_the_move_is_coverage(self):
        recs = [r for r in fm_history() if not (r['kind'] == 'observe' and (r.get('result') or {}).get('host') == 'host1')]
        v = hc.check(dump(renumber(recs)))['FM']
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertTrue(self.has(v, 'no observation of host 1 after move seq', 'coverage'), v)

    def test_red_the_lsn_mapping_without_its_identity_evidence_is_unknown(self):
        base = dict(timer_on=True, lsn=True, kept_lsn=3, read1='b' * 64)
        self.assertEqual(self.fm(last0=(7, 3), **base)['verdict'], 'PASS')
        # each piece absent in turn: the kept generation, host 0's position
        # (its last observation is the pre-cut one, generation only), its
        # generation
        for kw, text in ((dict(last0=(7, 3), kept=None), "the move's kept generation (kept_gen)"),
                         (dict(), 'its printed position'),
                         (dict(last0=(None, 3)), 'its printed generation (observation seq')):
            v = self.fm(**dict(base, **kw))
            self.assertEqual(v['verdict'], 'UNKNOWN', (kw, v))
            self.assertTrue(any('kept LSN 3, but' in x and text in x and 'the image by LSN is not proven' in x for x in v['findings']), (kw, v))
            self.assertFalse(any("host 1's image is the kept LSN" in x for x in v['findings']), (kw, v))
        # the quiet fallback does not rest on it: no host 0 position, still PASS
        self.assertEqual(self.fm()['verdict'], 'PASS')

    def test_red_kept_generation_not_host_1s(self):
        # below the kept generation: FAIL
        v = self.fm(gen1=6, counters={})
        self.assertTrue(self.has(v, 'kept generation 7, but host 1 first shows generation 6, below it'), v)

    # The architect's ruling on host 1's identity after the move.
    def test_green_the_claim_write_counted_passes(self):
        # the smoke's case: kept generation 4, host 1 at 5 with one counted claim write
        v = self.fm(kept=4, gen1=5, counters={'claim': 1})
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('host 1 first shows generation 5, the kept 4 + 1, counted by its own attach writes (claim 1' in x for x in v['findings']), v)
        # no write at all: the kept generation itself
        self.assertEqual(self.fm(kept=4, gen1=4, counters={})['verdict'], 'PASS')

    def test_red_host_1_at_another_position_is_a_mix(self):
        v = self.fm(kept_lsn=3, pos1=2)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(self.has(v, 'host 1 first shows position 2, not the kept LSN 3 of move seq'), v)

    def test_red_a_rise_not_counted_is_unknown(self):
        for counters, text in (({}, 'its own counters count 0 attach write(s)'),
                               ('missing', 'its HEAD-write counters are not recorded'),
                               ({'claim': 1, 'clean-begin': 1}, 'causes other than its attach moved (clean-begin 1'),
                               ({'claim': 1, 'mystery': 1}, 'name a cause the census does not (mystery'),
                               ({'claim': 'x'}, 'are not non-negative integers')):
            v = self.fm(kept=4, gen1=5, counters=counters)
            self.assertEqual(v['verdict'], 'UNKNOWN', (counters, v))
            self.assertTrue(any('the kept 4 + 1' in x and text in x for x in v['findings']), (counters, v))

    def test_red_the_right_position_under_another_epoch_or_holder(self):
        for kw in (dict(epoch1=3), dict(epoch1=1), dict(holder1='srv0/r1')):
            v = self.fm(**kw)
            self.assertEqual(v['verdict'], 'FAIL', (kw, v))
            self.assertTrue(self.has(v, "not this move's holder"), (kw, v))
            self.assertFalse(any('host 1 first shows position' in x for x in v['findings']), (kw, v))

    def test_red_the_right_position_and_epoch_under_another_root(self):
        # host 0 last showed root R0 at the kept LSN 3: host 1 at R9 FAILS
        v = self.fm(last0=(7, 3), root1='R9')
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(self.has(v, "host 1 first shows root 'R9', not host 0's 'R0' at the kept LSN 3"), v)
        self.assertEqual(self.fm(last0=(7, 3))['verdict'], 'PASS')
        self.assertFalse(any('compared by position only' in x for x in self.fm(last0=(7, 3))['findings']))
        # no root recorded: compared by position only, said
        v = self.fm(last0=(7, 3), no_root=True)
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('image compared by position only: no root (head_diag.current) recorded' in x for x in v['findings']), v)

    # (3) the counted loss
    def test_red_a_loss_before_the_published_cut(self):
        v = self.fm(read0='z' * 64)
        self.assertTrue(self.has(v, 'lost BEFORE the last published cut'), v)

    def test_red_writes_after_the_cut_never_read_back_is_coverage_never_zero(self):
        recs = fm_history(unread_after=True)
        # drop host 1's read of lba 1: the post-cut writes are all unread
        drop = [r for r in recs if r['kind'] == 'invoke' and r['verb'] == 'read' and r['args']['lba'] == 1][0]
        recs = renumber([r for r in recs if r is not drop and not (r['kind'] == 'complete' and r.get('of') == drop['seq'])])
        v = hc.check(dump(recs))['FM']
        self.assertTrue(self.has(v, 'acknowledged after cut seq', 'coverage'), v)
        self.assertNotEqual(v['verdict'], 'PASS', v)

    def test_red_some_blocks_read_back_and_one_not_is_coverage_naming_it(self):
        # #208 review: lba 5 written after the cut and never read back on
        # host 1, while lba 0 and lba 1 are: coverage naming lba 5, not PASS.
        v = self.fm(unread_after=True)
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertTrue(self.has(v, 'blocks [5] acknowledged on host 0 before move seq', 'coverage'), v)
        self.assertTrue(self.has(v, '(0 write(s) in cut seq', 'coverage'), v)
        self.assertTrue(self.has(v, '1 acknowledged after cut seq', 'coverage'), v)
        # the LSN mapping: lba 5 at LSN 4, above the kept LSN 3 (an uncounted
        # loss), or below the kept LSN 4 (an unverified image block)
        base = dict(timer_on=True, lsn=True, read1='b' * 64, unread_after=True)
        v = self.fm(kept_lsn=3, last0=(7, 3), **base)
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertTrue(self.has(v, 'blocks [5] acknowledged on host 0 before move seq', 'coverage'), v)
        self.assertTrue(self.has(v, '(0 write(s) in the kept LSN 3 image unverified, 1 above it uncounted', 'coverage'), v)
        v = self.fm(kept_lsn=4, last0=(7, 4), **base)
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertTrue(self.has(v, '(1 write(s) in the kept LSN 4 image unverified, 0 above it uncounted', 'coverage'), v)

    # The architect's ruling: after the move host 1 is an ordinary writer.
    def test_a_block_rewritten_on_host_1_is_no_false_loss(self):
        # the smoke's case: by LSN, lba 1's image value is B (LSN 3 <= the
        # kept 3); host 1 rewrote it (N) before reading it back N
        N = 'n' * 64
        base = dict(timer_on=True, lsn=True, kept_lsn=3, last0=(7, 3), read1=N)
        self.assertTrue(self.has(self.fm(**base), 'blocks [1] lost BEFORE the kept image'), 'the red: without the rewrite it is a loss')
        v = self.fm(rewrite1=('ok', N), **base)
        self.assertFalse(any('lost BEFORE' in x or 'is a mix' in x for x in v['findings']), v)
        self.assertTrue(self.has(v, 'image value of block 1 not verified: overwritten on host 1 before it was read (1 block(s))', 'coverage'), v)
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertFalse(any('never read back on host 1' in x for x in v['findings']), v)
        # the recorded-cut path: the same
        v = self.fm(rewrite1=('ok', N), read1=N)
        self.assertFalse(any('lost BEFORE' in x or 'is a mix' in x for x in v['findings']), v)
        self.assertTrue(self.has(v, 'image value of block 1 not verified: overwritten on host 1 before it was read', 'coverage'), v)
        self.assertNotEqual(v['verdict'], 'PASS', v)

    def test_red_a_host_1_read_neither_the_image_nor_its_write_fails(self):
        v = self.fm(rewrite1=('ok', 'n' * 64), read1='q' * 64)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(self.has(v, "host 1's read seq"), v)
        self.assertTrue(self.has(v, 'of block 1 returned qqqqqqqqqqqq, neither its latest write seq'), v)
        # the image value is no longer allowed once host 1's write completed
        v = self.fm(rewrite1=('ok', 'n' * 64))
        self.assertTrue(self.has(v, 'of block 1 returned zzzzzzzzzzzz, neither its latest write seq'), v)

    def test_a_host_1_write_of_unknown_outcome_is_either(self):
        N = 'n' * 64
        # read back its value: explained by the write, the image not verified
        v = self.fm(rewrite1=('unknown', N), read1=N)
        self.assertFalse(any('lost BEFORE' in x or "host 1's read seq" in x for x in v['findings']), v)
        self.assertTrue(self.has(v, 'image value of block 1 not verified', 'coverage'), v)
        # read back the image's value: judged by the image rule, as before
        v = self.fm(rewrite1=('unknown', N))
        self.assertFalse(any('image value of block 1' in x or "host 1's read seq" in x for x in v['findings']), v)
        self.assertEqual(v['verdict'], 'PASS', v)

    # The architect's ruling: C1 and DUR exclude the forced move's declared loss.
    def cd(self, **kw):
        out = hc.check(dump(fm_history(**kw)))
        return out['C1'], out['DUR'], out['FM']

    def test_the_declared_loss_is_excluded_from_c1_and_dur_counted_once(self):
        # the smoke's case: lba 1's B (LSN 3) above the kept LSN 2, read back Z
        base = dict(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2))
        c1, dur, fm = self.cd(**base)
        self.assertNotEqual(c1['verdict'], 'FAIL', c1)
        for v, n in ((c1, 'C1'), (dur, 'DUR')):
            self.assertFalse(any('not one of' in x for x in v['findings']), (n, v))
            self.assertTrue(any("counted by FM as the forced move's loss" in x and 'write seq' in x for x in v['findings']), (n, v))
            self.assertTrue(any("%s: 1 write(s) excluded as move seq" % n in x and 'FM counts 1' in x for x in v['findings']), (n, v))
        self.assertEqual(c1['verdict'], 'PASS', c1)
        self.assertTrue(any("FM counts move seq" in x and '1 write(s) acknowledged on host 0 above or straddling the kept LSN 2' in x for x in fm['findings']), fm)

    def test_red_a_lost_write_at_or_below_the_kept_lsn_still_fails_c1(self):
        # B at LSN 3 is inside the kept LSN 3: read back Z is a loss the move did not declare
        c1, _, fm = self.cd(timer_on=True, lsn=True, kept_lsn=3, last0=(7, 3))
        self.assertEqual(c1['verdict'], 'FAIL', c1)
        self.assertTrue(any('lba 1' in x and 'not one of' in x for x in c1['findings']), c1)
        self.assertTrue(self.has(fm, 'lost BEFORE the kept image'), fm)

    def test_red_a_write_acknowledged_after_the_lost_range_end_is_not_excluded(self):
        # the range ends at 5 s, B was acknowledged at 6 s: not declared lost
        c1, _, _ = self.cd(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2), lost_until=5)
        self.assertEqual(c1['verdict'], 'FAIL', c1)
        self.assertTrue(any('lba 1' in x and 'not one of' in x for x in c1['findings']), c1)
        self.assertFalse(any("counted by FM as the forced move's loss" in x for x in c1['findings']), c1)

    def test_red_unequal_counts_are_unknown(self):
        # the late write read back new (C1 has nothing to fail): 0 excluded, FM counts 1
        c1, _, _ = self.cd(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2), lost_until=5, read1='b' * 64)
        self.assertEqual(c1['verdict'], 'UNKNOWN', c1)
        self.assertTrue(any('0 write(s) excluded, FM counts 1: the counts differ' in x for x in c1['findings']), c1)

    def test_red_an_unproven_lost_range_is_unknown(self):
        c1, dur, _ = self.cd(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2), lost_proven=False)
        self.assertEqual(c1['verdict'], 'UNKNOWN', c1)
        self.assertTrue(any('did not prove its lost range (lost_range_proven)' in x and 'write seq' in x for x in c1['findings']), c1)
        self.assertFalse(any('not one of' in x for x in c1['findings']), c1)
        c1, _, _ = self.cd(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2), lost_until=None)
        self.assertEqual(c1['verdict'], 'UNKNOWN', c1)
        self.assertTrue(any('recorded no end of its lost range (lost_until_ns)' in x for x in c1['findings']), c1)

    # The architect's ruling: the lost range's end is on the master's clock.
    def test_one_host_compares_directly(self):
        base = dict(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2))
        self.assertEqual(self.cd(**base)[0]['verdict'], 'PASS')
        self.assertEqual(self.cd(lost_until=5, **base)[0]['verdict'], 'FAIL')

    def test_two_hosts_place_the_ack_by_the_measured_offset(self):
        # B invoked and acknowledged at 6 s on the runner; the master's clock
        # 80 s behind it (offset -80 s), uncertainty 1 s: B at -74 s master
        base = dict(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2), same_host=False, moff=-80, merr=1)
        # the end at -70 s: clearly before, excluded (direct: 6 s is after it)
        c1 = self.cd(lost_until=-70, **base)[0]
        self.assertEqual(c1['verdict'], 'PASS', c1)
        self.assertTrue(any("counted by FM as the forced move's loss" in x for x in c1['findings']), c1)
        # the end at -74.5 s: inside the band, UNKNOWN, named
        c1 = self.cd(lost_until=-74.5, **base)[0]
        self.assertEqual(c1['verdict'], 'UNKNOWN', c1)
        self.assertTrue(any("within the offset's uncertainty 1000000000 ns of the lost range's end" in x and 'write seq' in x for x in c1['findings']), c1)
        # the end at -78 s: clearly after, not excluded: the read back old FAILS
        c1 = self.cd(lost_until=-78, **base)[0]
        self.assertEqual(c1['verdict'], 'FAIL', c1)
        self.assertFalse(any("counted by FM as the forced move's loss" in x for x in c1['findings']), c1)

    def test_two_hosts_with_no_offset_or_no_same_host_field_are_unknown(self):
        base = dict(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2))
        for kw, text in ((dict(same_host=False), 'the master runs on another host and the run header records no measured offset'),
                         (dict(same_host=None), 'the run header records no master_same_host')):
            c1 = self.cd(**dict(base, **kw))[0]
            self.assertEqual(c1['verdict'], 'UNKNOWN', (kw, c1))
            self.assertTrue(any(text in x and 'write seq' in x for x in c1['findings']), (kw, c1))
            self.assertFalse(any("counted by FM as the forced move's loss" in x for x in c1['findings']), (kw, c1))

    # The second review (P1): a declared loss permits the rollback only after
    # its move; the obligations before the move stand, end to end.
    def test_red_a_read_before_the_move_still_owes_the_lost_write_c1(self):
        # host 0 reads lba 1 at 8 s, after B was acknowledged, and gets Z:
        # a loss before any move; the later move's declared loss excuses nothing
        base = dict(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2))
        c1, _, _ = self.cd(host0_read1=(8, 'z' * 64), **base)
        self.assertEqual(c1['verdict'], 'FAIL', c1)
        self.assertTrue(any('read v1 lba 1' in x and 'not one of' in x for x in c1['findings']), c1)
        # green: host 0 reads B before the move, host 1 reads Z after it
        c1, _, _ = self.cd(host0_read1=(8, 'b' * 64), **base)
        self.assertEqual(c1['verdict'], 'PASS', c1)
        self.assertTrue(any("counted by FM as the forced move's loss" in x for x in c1['findings']), c1)

    def test_red_a_read_before_the_move_still_owes_the_lost_write_dur(self):
        base = dict(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2))
        # unflushed B (DUR exercised by C1's rule): read back Z before the move
        _, dur, _ = self.cd(host0_read1=(8, 'z' * 64), b_unflushed=True, **base)
        self.assertEqual(dur['verdict'], 'FAIL', dur)
        self.assertTrue(any('read v1 lba 1' in x and 'not one of' in x for x in dur['findings']), dur)
        _, dur, _ = self.cd(host0_read1=(8, 'b' * 64), b_unflushed=True, **base)
        self.assertEqual(dur['verdict'], 'PASS', dur)
        # the durable prefix: B flushed and acknowledged, host 0 killed before
        # the move and read back Z: the durable B lost before any move
        _, dur, _ = self.cd(kill=True, host0_read1=(27, 'z' * 64), **base)
        self.assertEqual(dur['verdict'], 'FAIL', dur)
        self.assertTrue(any('after the kill at seq' in x and 'an older value than the last durable one' in x for x in dur['findings']), dur)
        # green: read back B after the kill; host 1 then reads Z, the declared loss
        _, dur, _ = self.cd(kill=True, host0_read1=(27, 'b' * 64), **base)
        self.assertEqual(dur['verdict'], 'PASS', dur)
        self.assertTrue(any("counted by FM as the forced move's loss" in x for x in dur['findings']), dur)

    # The second review (residual P1): a completed move selects ONE image;
    # the first read of a block after it settles the block's alternatives.
    def test_red_a_read_after_the_move_settles_the_block(self):
        Z, B = 'z' * 64, 'b' * 64
        base = dict(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2), b_unflushed=True)
        for kw, what in ((dict(reads1_more=((107, 1, B),)), 'Z then B'),
                         (dict(read1=B, reads1_more=((107, 1, Z),)), 'B then Z')):
            c1, dur, _ = self.cd(**dict(base, **kw))
            for v, n in ((c1, 'C1'), (dur, 'DUR')):
                self.assertEqual(v['verdict'], 'FAIL', (what, n, v))
                self.assertTrue(any('read v1 lba 1 seq' in x and 'not one of' in x for x in v['findings']), (what, n, v))
        # green: the same value again, either way
        for kw in (dict(reads1_more=((107, 1, Z),)), dict(read1=B, reads1_more=((107, 1, B),))):
            c1, dur, _ = self.cd(**dict(base, **kw))
            self.assertEqual((c1['verdict'], dur['verdict']), ('PASS', 'PASS'), (kw, c1, dur))
            self.assertTrue(any("counted by FM as the forced move's loss" in x for x in c1['findings']), c1)

    def test_red_a_kill_after_the_settling_read_does_not_bring_back_the_lost_value(self):
        Z, B = 'z' * 64, 'b' * 64
        for flush in (False, True):
            base = dict(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2), b_unflushed=not flush, kill_after=107)
            _, dur, _ = self.cd(reads1_more=((108, 1, B),), **base)
            self.assertEqual(dur['verdict'], 'FAIL', (flush, dur))
            self.assertTrue(any('after the kill at seq' in x and 'read v1 lba 1' in x for x in dur['findings']), (flush, dur))
            # green: the settled value read again after the kill
            _, dur, _ = self.cd(reads1_more=((108, 1, Z),), **base)
            self.assertEqual(dur['verdict'], 'PASS', (flush, dur))

    def ops_history(self, steps, until=1000):
        """A history of `steps` (verb, volume, args, result, time[, outcome]),
        each answered ok unless an outcome is given (an unknown write:
        'unknown'), after a run header (one host) and an observation that
        relates the clock to wall time; a result 'move' is an admitted move
        keeping LSN 1 whose proven range ends at `until` s."""
        S = FM_S
        recs = []

        def add(r, at):
            r['seq'] = len(recs) + 1
            r['mono_ns'] = int(at * S)
            recs.append(r)

        move = {'kept_gen': 7, 'kept_lsn': 1, 'lost_range_typed': True, 'lost_range_proven': True, 'lost_after_lsn': 1,
                'lost_until_ns': FM_W0 + int(until * S), 'exit': 0}
        add({'kind': 'observe', 'client': 'runner', 'verb': 'run_header', 'result': {'master_same_host': True}}, 0.1)
        add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': 'v1', 'from_mono_ns': S // 2, 'from_wall_ns': S // 2 + FM_W0,
             'result': {'host': 'host0'}}, 1)
        for step in steps:
            verb, vol, args, result, at = step[:5]
            add({'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args}, at)
            add({'kind': 'complete', 'of': len(recs), 'op': 'X.Y', 'verb': verb, 'volume': vol, 'outcome': step[5] if len(step) > 5 else 'ok',
                 'result': dict(move) if result == 'move' else result}, at)
        add({'kind': 'end'}, 60)
        return hc.check(dump(recs))

    def test_red_a_second_move_of_the_same_volume_does_not_relift_the_first_ones_loss(self):
        # v1: Z then B on host 0; moved (B lost), host 1 reads Z; moved again;
        # B read after the second move: the second move's window starts after
        # the first, so B is not its loss again
        Z, B = 'z' * 64, 'b' * 64
        steps = lambda last: [('write', 'v1', {'lba': 0, 'sha256': Z, 'host': 'host0'}, {'lsn': 1}, 2),
                              ('write', 'v1', {'lba': 0, 'sha256': B, 'host': 'host0', 'flush': False}, {'lsn': 2}, 3),
                              ('force_move', 'v1', {'target_host': 'host1', 'dry_run': False}, 'move', 10),
                              ('read', 'v1', {'lba': 0, 'host': 'host1'}, {'sha256': Z}, 12),
                              ('force_move', 'v1', {'target_host': 'host0', 'dry_run': False}, 'move', 20),
                              ('read', 'v1', {'lba': 0, 'host': 'host0'}, {'sha256': last}, 22)]
        out = self.ops_history(steps(B))
        for n in ('C1', 'DUR'):
            v = out[n]
            self.assertEqual(v['verdict'], 'FAIL', (n, v))
            self.assertTrue(any('read v1 lba 0 seq' in x and 'not one of' in x for x in v['findings']), (n, v))
        out = self.ops_history(steps(Z))
        for n in ('C1', 'DUR'):
            v = out[n]
            self.assertEqual(v['verdict'], 'PASS', (n, v))
            self.assertEqual(sum("counted by FM as the forced move's loss" in x for x in v['findings']), 1, (n, v))
            self.assertTrue(any("%s: 0 write(s) excluded as move seq" % n in x and 'FM counts 0' in x for x in v['findings']), (n, v))

    def test_red_an_unknown_write_after_the_move_does_not_unsettle_the_image(self):
        # Z then B on host 0, the move (B lost: the image holds Z or B), then
        # an UNKNOWN write of C on host 1: C may land or not, apart from the
        # image; a read of Z or B still settles the image
        Z, B, C = 'z' * 64, 'b' * 64, 'c' * 64
        steps = lambda *reads: [('write', 'v1', {'lba': 0, 'sha256': Z, 'host': 'host0'}, {'lsn': 1}, 2),
                                ('write', 'v1', {'lba': 0, 'sha256': B, 'host': 'host0', 'flush': False}, {'lsn': 2}, 3),
                                ('force_move', 'v1', {'target_host': 'host1', 'dry_run': False}, 'move', 10),
                                ('write', 'v1', {'lba': 0, 'sha256': C, 'host': 'host1'}, {}, 11, 'unknown')] + \
            [('read', 'v1', {'lba': 0, 'host': 'host1'}, {'sha256': got}, 12 + n) for n, got in enumerate(reads)]
        # red: the image read as Z, then as B (and the reverse)
        for reads in ((Z, B), (B, Z)):
            out = self.ops_history(steps(*reads))
            for n in ('C1', 'DUR'):
                v = out[n]
                self.assertEqual(v['verdict'], 'FAIL', (reads[0][0], n, v))
                self.assertTrue(any('read v1 lba 0 seq' in x and 'not one of' in x for x in v['findings']), (reads[0][0], n, v))
        # green: the image read as Z, then C landed: C, and C again
        for reads in ((Z, C), (Z, Z), (C,), (C, C)):
            out = self.ops_history(steps(*reads))
            for n in ('C1', 'DUR'):
                self.assertEqual(out[n]['verdict'], 'PASS', (''.join(x[0] for x in reads), n, out[n]))
        # red: C read (it landed and replaces both), then Z or B
        for later in (Z, B):
            out = self.ops_history(steps(C, later))
            for n in ('C1', 'DUR'):
                v = out[n]
                self.assertEqual(v['verdict'], 'FAIL', (later[0], n, v))
                self.assertTrue(any('read v1 lba 0 seq' in x and 'not one of' in x for x in v['findings']), (later[0], n, v))

    def test_red_a_later_write_that_is_not_lost_stops_the_rollback(self):
        # Z, then B (declared lost: acknowledged before the range's end at
        # 4 s), then C (acknowledged after it: late, not lost) at the same
        # block: host 1 reading Z or B rolls back past C, which stands
        Z, B, C = 'z' * 64, 'b' * 64, 'c' * 64
        steps = lambda got: [('write', 'v1', {'lba': 0, 'sha256': Z, 'host': 'host0'}, {'lsn': 1}, 2),
                             ('write', 'v1', {'lba': 0, 'sha256': B, 'host': 'host0', 'flush': False}, {'lsn': 2}, 3),
                             ('write', 'v1', {'lba': 0, 'sha256': C, 'host': 'host0', 'flush': False}, {'lsn': 3}, 5),
                             ('force_move', 'v1', {'target_host': 'host1', 'dry_run': False}, 'move', 10),
                             ('read', 'v1', {'lba': 0, 'host': 'host1'}, {'sha256': got}, 12)]
        for got in (Z, B):
            out = self.ops_history(steps(got), until=4)
            for n in ('C1', 'DUR'):
                v = out[n]
                self.assertEqual(v['verdict'], 'FAIL', (got[0], n, v))
                self.assertTrue(any('read v1 lba 0 seq' in x and 'not one of' in x for x in v['findings']), (got[0], n, v))
        # C read back: not a FAIL (the counts differ: UNKNOWN, named)
        out = self.ops_history(steps(C), until=4)
        for n in ('C1', 'DUR'):
            self.assertEqual(out[n]['verdict'], 'UNKNOWN', (n, out[n]))
            self.assertTrue(any('1 write(s) excluded, FM counts 2: the counts differ' in x for x in out[n]['findings']), (n, out[n]))

    def two_moves(self, between):
        """v1 and v2, each written Z (LSN 1) then B (LSN 2, unflushed: DUR
        exercised) on host 0; v1
        moved at 10 s keeping LSN 1, v2 at 20 s; v2 read on host 0 at 15 s
        (`between`), then each read on host 1 after its own move (Z)."""
        S, Z, B = FM_S, 'z' * 64, 'b' * 64
        recs = []

        def add(r, at):
            r['seq'] = len(recs) + 1
            r['mono_ns'] = int(at * S)
            recs.append(r)

        def op(verb, vol, args, result, at):
            add({'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args}, at)
            add({'kind': 'complete', 'of': len(recs), 'op': 'X.Y', 'verb': verb, 'volume': vol, 'outcome': 'ok', 'result': result}, at)

        move = {'kept_gen': 7, 'kept_lsn': 1, 'lost_range_typed': True, 'lost_range_proven': True, 'lost_after_lsn': 1, 'lost_until_ns': FM_W0 + 1000 * S, 'exit': 0}
        add({'kind': 'observe', 'client': 'runner', 'verb': 'run_header', 'result': {'master_same_host': True}}, 0.1)
        add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': 'v1', 'from_mono_ns': S // 2, 'from_wall_ns': S // 2 + FM_W0,
             'result': {'host': 'host0'}}, 1)
        for n, vol in enumerate(('v1', 'v2')):
            op('write', vol, {'lba': 0, 'sha256': Z, 'host': 'host0'}, {'lsn': 1}, 2 + 2 * n)
            op('write', vol, {'lba': 0, 'sha256': B, 'host': 'host0', 'flush': False}, {'lsn': 2}, 3 + 2 * n)
        op('force_move', 'v1', {'target_host': 'host1', 'dry_run': False}, move, 10)
        op('read', 'v1', {'lba': 0, 'host': 'host1'}, {'sha256': Z}, 12)
        op('read', 'v2', {'lba': 0, 'host': 'host0'}, {'sha256': between}, 15)
        op('force_move', 'v2', {'target_host': 'host1', 'dry_run': False}, move, 20)
        op('read', 'v2', {'lba': 0, 'host': 'host1'}, {'sha256': Z}, 22)
        add({'kind': 'end'}, 30)
        return hc.check(dump(recs))

    def test_red_two_moves_each_loss_from_its_own_move(self):
        # v2 read Z between the moves: v1's move does not excuse v2, and v2's
        # own move has not happened yet
        out = self.two_moves('z' * 64)
        for n in ('C1', 'DUR'):
            v = out[n]
            self.assertEqual(v['verdict'], 'FAIL', (n, v))
            self.assertTrue(any('read v2 lba 0' in x and 'not one of' in x for x in v['findings']), (n, v))
            self.assertFalse(any('read v1 lba 0' in x and 'not one of' in x for x in v['findings']), (n, v))
        # green: v2 read B between the moves; both losses after their moves
        out = self.two_moves('b' * 64)
        for n in ('C1', 'DUR'):
            v = out[n]
            self.assertEqual(v['verdict'], 'PASS', (n, v))
            self.assertEqual(sum("counted by FM as the forced move's loss" in x for x in v['findings']), 2, (n, v))

    # The second review (P2): only the old host's writes, and only a range
    # that starts at the kept LSN.
    def test_red_a_write_naming_no_host_is_unattributed_unknown(self):
        base = dict(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2))
        c1, dur, _ = self.cd(b_host=None, **base)
        for v, n in ((c1, 'C1'), (dur, 'DUR')):
            self.assertTrue(any('write seq' in x and 'the write names no host (host)' in x and 'UNKNOWN, not judged' in x for x in v['findings']), (n, v))
            self.assertFalse(any("counted by FM as the forced move's loss" in x for x in v['findings']), (n, v))
        self.assertEqual(c1['verdict'], 'UNKNOWN', c1)

    def test_red_another_hosts_write_is_not_the_declared_loss(self):
        # B written on host 1 before the move, read back Z after it: not excused
        c1, _, _ = self.cd(b_host='host1', timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2))
        self.assertEqual(c1['verdict'], 'FAIL', c1)
        self.assertTrue(any('read v1 lba 1' in x and 'not one of' in x for x in c1['findings']), c1)
        self.assertFalse(any("counted by FM as the forced move's loss" in x for x in c1['findings']), c1)

    def test_red_a_proven_range_with_no_or_another_start_is_unknown(self):
        base = dict(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2))
        for kw, text in ((dict(lost_after=None), 'recorded no start of its proven lost range (lost_after_lsn)'),
                         (dict(lost_after=1), 'its lost range starts above LSN 1 (lost_after_lsn), not its kept LSN 2 (kept_lsn)')):
            c1, dur, _ = self.cd(**dict(base, **kw))
            for v, n in ((c1, 'C1'), (dur, 'DUR')):
                self.assertTrue(any(text in x and 'write seq' in x for x in v['findings']), (kw, n, v))
                self.assertFalse(any("counted by FM as the forced move's loss" in x for x in v['findings']), (kw, n, v))
            self.assertEqual(c1['verdict'], 'UNKNOWN', (kw, c1))
        # green: the start is the kept LSN
        self.assertEqual(self.cd(lost_after=2, **base)[0]['verdict'], 'PASS')

    # The architect's interim: the range only typed; a text identity flagged.
    def test_a_text_only_move_gives_unknown_losses_and_a_flagged_identity(self):
        c1, dur, fm = self.cd(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2), text_move=True)
        for v, n in ((c1, 'C1'), (dur, 'DUR')):
            self.assertTrue(any('the lost range is not typed: --json lacks it at this product, or the pin predates #768' in x and 'write seq' in x for x in v['findings']), (n, v))
            self.assertFalse(any("counted by FM as the forced move's loss" in x for x in v['findings']), (n, v))
        self.assertEqual(c1['verdict'], 'UNKNOWN', c1)
        # the PASS names what it rests on
        self.assertEqual(fm['verdict'], 'PASS', fm)
        self.assertTrue(any("identity from the issued line's text, not a typed answer" in x for x in fm['findings']), fm)

    def test_a_typed_move_gives_the_typed_range_and_no_flag(self):
        c1, _, fm = self.cd(timer_on=True, lsn=True, kept_lsn=2, last0=(7, 2))
        self.assertEqual(c1['verdict'], 'PASS', c1)
        self.assertTrue(any("counted by FM as the forced move's loss" in x for x in c1['findings']), c1)
        self.assertFalse(any("identity from the issued line's text" in x for x in fm['findings']), fm)

    def test_a_typed_move_without_the_identity_fields_is_unknown_identity(self):
        _, _, fm = self.cd(typed_no_id=True)
        self.assertEqual(fm['verdict'], 'UNKNOWN', fm)
        self.assertFalse(any("identity from the issued line's text" in x for x in fm['findings']), fm)
        self.assertTrue(any("the move's new epoch (new_epoch), the move's new host and replica (new_host, new_replica) not recorded: host 1's identity not proven" in x
                            for x in fm['findings']), fm)

    # (4) two holders, with no kill drawn
    def test_red_host_0_acknowledges_after_host_1_serves(self):
        v = self.fm(ack0_after_serving=True)
        self.assertTrue(self.has(v, 'at or after host 1 first served'), v)

    def test_red_host_1_serving_without_its_identity_is_not_counted(self):
        recs = fm_history(ack0_after_serving=True)
        for r in recs:
            if r['kind'] == 'observe' and (r.get('result') or {}).get('host') == 'host1':
                r['result'].pop('pid')
        v = hc.check(dump(recs))['FM']
        self.assertTrue(self.has(v, "no serving observation of host 1 (with its holder's pid and start)", 'coverage'), v)

    def test_green_a_kill_drawn_leaves_rule_4_aside(self):
        v = self.fm(kill=True, ack0_after_serving=True)
        self.assertFalse(any('at or after host 1 first served' in x for x in v['findings']), v)

    # (5) the returning host 0
    def test_red_the_returning_host_serves(self):
        v = self.fm(host0_serves_after=True)
        self.assertTrue(self.has(v, 'host 0 serves after move seq'), v)

    def test_red_the_returning_host_exits_otherwise(self):
        for st, why in ((75, 'lease_expired'), (78, 'other')):
            v = self.fm(exit_status=st, reason=why)
            self.assertTrue(self.has(v, 'the returning host 0 exited %r' % st), (st, why, v))

    def test_not_exercised_without_a_cut(self):
        recs = [r for r in fm_history() if (r.get('args') or {}).get('fault_key') is None]
        v = hc.check(dump(renumber([r for r in recs if not (r['kind'] == 'complete' and r['verb'] in ('fault_apply', 'fault_restore'))])))['FM']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)



def nh_history(ack_after_fence=False, back_at=70, end_at=120, read0=None, host1_down=False, overlap=None, no_back=False, write_unknown=False, down_obs_at=None,
               uncut_at=60, read_at=None, cross=True, v3=()):
    """A T8 partition-heal history (1 s steps): v1 on host 0, v2 on host 1;
    lba 0 (A) and lba 1 (B) written on host 0 before the cut (proven at 20
    s: the fence at 40 s); lba 2 (C) written at 35 s, before the fence; host
    1 serves v2 during the cut; the uncut at 60 s; host 0 serves v1 again at
    `back_at` (the deadline max(20 + 65, 60) + 30 = 115 s); reads on host 0
    of lba 0, 1, 2. Each keyword plants one red, or the overlap green.
    cross: the cut look's one-holder ask of host 1 for the cut-off v1 (V3),
    read 20.5 to 20.6 s, unnamed (nothing listens there: serving false, no
    identity). v3: more records, each ('op', verb, vol, args, outcome, at
    [, done]), ('inv', verb, vol, args, at) (never answered) or ('obs', vol,
    from_s or None, at, result), a serving observation (verb serving) read
    from from_s (None: the record carries mono_ns alone)."""
    S = FM_S
    recs = []

    def add(r, at):
        r['seq'] = len(recs) + 1
        r['mono_ns'] = int(at * S)
        recs.append(r)
        return r

    def op(verb, vol, args, outcome, result, at, done=None):
        inv = add({'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args}, at)
        add({'kind': 'complete', 'of': inv['seq'], 'op': 'X.Y', 'verb': verb, 'volume': vol, 'outcome': outcome, 'result': result}, done if done is not None else at)

    def obs(vol, at, result):
        add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': vol, 'from_mono_ns': int(at * S) - S // 2, 'result': result}, at)

    A, B, C, D, Z = 'a' * 64, 'b' * 64, 'c' * 64, 'd' * 64, 'z' * 64
    obs('v1', 1, {'host': 'host0', 'serving': True, 'pid': 4242, 'start': '100'})
    op('write', 'v1', {'lba': 0, 'sha256': A, 'host': 'host0'}, 'ok', {}, 5)
    op('write', 'v1', {'lba': 1, 'sha256': B, 'host': 'host0'}, 'ok', {}, 10)
    op('fault_apply', '', {'fault_key': 'net_cut:host0', 'resource': 'host0'}, 'ok', {}, 19, 20)
    if cross:
        add({'kind': 'observe', 'client': 'runner', 'verb': 'serving', 'volume': 'v1', 'from_mono_ns': int(20.5 * S),
             'result': {'host': 'host1', 'serving': False, 'pid': None, 'start': None, 'look': 'nothing_listening'}}, 20.6)
    for x in v3:
        if x[0] == 'op':
            op(x[1], x[2], x[3], x[4], {}, x[5], x[6] if len(x) > 6 else None)
        elif x[0] == 'inv':   # invoked, never answered
            add({'kind': 'invoke', 'op': 'X.Y', 'verb': x[1], 'volume': x[2], 'args': x[3]}, x[4])
        else:
            r = {'kind': 'observe', 'client': 'runner', 'verb': 'serving', 'volume': x[1], 'result': x[4]}
            if x[2] is not None:
                r['from_mono_ns'] = int(x[2] * S)
            add(r, x[3])
    op('write', 'v1', {'lba': 2, 'sha256': C, 'host': 'host0'}, 'ok', {}, 35)
    if ack_after_fence:
        op('write', 'v1', {'lba': 3, 'sha256': C, 'host': 'host0'}, 'ok', {}, 45)
    if write_unknown:
        op('write', 'v1', {'lba': 0, 'sha256': D, 'host': 'host0'}, 'unknown', {}, 46, 47)
    if read_at is not None:
        op('read', 'v1', {'lba': 0, 'host': 'host0'}, read_at[1], {'sha256': A} if read_at[1] == 'ok' else {}, read_at[0])
    obs('v2', 50, {'host': 'host1', 'serving': not host1_down, 'pid': 4343, 'start': '300'})
    op('fault_restore', '', {'fault_key': 'net_cut:host0', 'resource': 'host0'}, 'ok', {}, uncut_at)
    if not no_back:
        obs('v1', back_at, {'host': 'host0', 'serving': True, 'pid': 4545, 'start': '500'})
    t = (back_at if not no_back else 62) + 2
    if overlap is not None:
        op('write', 'v1', {'lba': 0, 'sha256': D, 'host': 'host0'}, 'ok', {}, t - 0.5, t + 1.5)
    op('read', 'v1', {'lba': 0, 'host': 'host0'}, 'ok', {'sha256': read0 or (D if overlap == 'new' else A)}, t, t + 0.2)
    op('read', 'v1', {'lba': 1, 'host': 'host0'}, 'ok', {'sha256': B}, t + 3)
    op('read', 'v1', {'lba': 2, 'host': 'host0'}, 'ok', {'sha256': C}, t + 4)
    if down_obs_at is not None:
        obs('v1', down_obs_at, {'host': 'host0', 'serving': False, 'pid': 4545, 'start': '500'})
    add({'kind': 'end'}, max(end_at, t + 5))
    recs.sort(key=lambda r: (r['mono_ns'], r['seq']))
    old = {r['seq']: i + 1 for i, r in enumerate(recs)}
    for i, r in enumerate(recs):
        r['seq'] = i + 1
        if r['kind'] == 'complete':
            r['of'] = old[r['of']]
    return recs


def nh_random_heal(serving_obs=True, host1_during=False, host1_serving=True, cross=True):
    """A random run's heal, the shape of a real m2-netcut run (1 s steps):
    v01 on host 0 (lba 6 = A, lba 4 = B written before the cut), v02 on
    host 1; the cut proven at 50 s (the fence at 70 s), the runner's fence
    wait, two fence probes past the fence answered unknown, the uncut at
    93 s, the holder's unit restart (it fenced and exited 75 during the
    cut), the healthy look at 110 s and, with serving_obs, its serving
    observations (verb serving: host, serving, pid, start, the new holder's
    identity); then reads and a write on host 0. host1_during adds a
    serving observation of host 1 inside the cut (the cut look's), saying
    serving host1_serving. cross: the cut look's one-holder ask of host 1
    for the cut-off v01 (V3), unnamed (nothing listens there)."""
    S = FM_S
    recs = []

    def add(r, at):
        r['seq'] = len(recs) + 1
        r['mono_ns'] = int(at * S)
        recs.append(r)
        return r

    def op(verb, vol, args, outcome, result, at, done=None):
        inv = add({'kind': 'invoke', 'client': 'c1', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args}, at)
        add({'kind': 'complete', 'of': inv['seq'], 'client': 'c1', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'outcome': outcome, 'result': result},
            done if done is not None else at)

    def serving(vol, at, host, pid, start, up=True, frm=None, look=None):
        add({'kind': 'observe', 'client': 'runner', 'verb': 'serving', 'volume': vol, 'from_mono_ns': int(at * S) - S // 4 if frm is None else int(frm * S),
             'result': {'host': host, 'serving': up, 'pid': pid, 'start': start, 'look': look or ('named' if pid else 'could_not_look')}}, at)

    A, B, P, Q, W = 'a' * 64, 'b' * 64, 'p' * 64, 'q' * 64, 'w' * 64
    add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': 'v01', 'from_mono_ns': S // 2,
         'result': {'host': 'host0', 'serving': True, 'pid': 1369266, 'start': '79398187'}}, 1)
    op('write', 'v01', {'lba': 6, 'sha256': A, 'host': 'host0'}, 'ok', {}, 5)
    op('write', 'v01', {'lba': 4, 'sha256': B, 'host': 'host0'}, 'ok', {}, 10)
    op('fault_apply', '', {'fault_key': 'net_cut:host0', 'volumes': 'v01'}, 'ok', {}, 47, 50)
    if host1_during:
        serving('v02', 50.05, 'host1', 1370082, '79399208', host1_serving)
    if cross:
        serving('v01', 50.07, 'host1', None, None, False, frm=50.02, look='nothing_listening')   # read after the cut proven (50 s)
    add({'kind': 'observe', 'client': 'gen', 'verb': 'net_cut_fence_wait', 'result': {'before_op': 21, 'host': 'host0', 'waited_seconds': 20}}, 50.1)
    op('write', 'v01', {'lba': 6, 'sha256': P, 'host': 'host0'}, 'unknown', {'detail': 'timeout after 10s'}, 70.2, 81.3)
    op('write', 'v01', {'lba': 4, 'sha256': Q, 'host': 'host0'}, 'unknown', {'detail': 'timeout after 10s'}, 81.6, 92.8)
    op('fault_restore', '', {'fault_key': 'net_cut:host0'}, 'ok', {}, 92.81, 93.0)
    add({'kind': 'observe', 'client': 'runner', 'verb': 'unit_restart',
         'result': {'volume': 'v01', 'exit_status': 75, 'exited_ms_before': 23311, 'old_pid': '1369266', 'new_pid': '1371370', 'new_start': '79404376'}}, 93.2)
    add({'kind': 'observe', 'client': 'runner', 'verb': 'healthy',
         'result': {'healthy': True, 'down': [], 'not_serving': [], 'holders': {'v01': {'pid': 1371370, 'start': '79404376'}, 'v02': {'pid': 1370082, 'start': '79399208'}}}}, 110.3)
    if serving_obs:
        serving('v01', 110.31, 'host0', 1371370, '79404376')
        serving('v02', 110.32, 'host1', 1370082, '79399208')
    op('read', 'v01', {'lba': 6, 'host': 'host0'}, 'ok', {'sha256': A}, 110.33, 111.2)
    op('read', 'v01', {'lba': 4, 'host': 'host0'}, 'ok', {'sha256': Q}, 111.24, 111.27)
    op('write', 'v01', {'lba': 1, 'sha256': W, 'host': 'host0'}, 'ok', {}, 112)
    op('read', 'v01', {'lba': 1, 'host': 'host0'}, 'ok', {'sha256': W}, 113)
    add({'kind': 'end'}, 130)
    return recs


class NH(unittest.TestCase):
    """NH, T8's partition heal (checks.json net_cut): V1 and V2 as
    violations, each with its red and its green, on the history's clock."""

    # A random run's heal (the shape of a real m2-netcut run): the healthy
    # look's serving observations show host 0 serving again with its new
    # holder, so V1 ends there and V2 is judged at it: no violation. Host
    # 1's continuity needs a host-1 serving observation inside the cut:
    # without one it is the one coverage left; with one, PASS. Red: without
    # the serving observations every read and write after the heal is
    # after the fence (V1), and host 0 is never shown serving again (V2).
    # The other checkers judge the same with and without them.
    def test_random_heal_serving_observations(self):
        v = hc.check(dump(nh_random_heal()))['NH']
        bad = [x for x in v['findings'] if hc.kind_of(x) == 'violation']
        cov = [x for x in v['findings'] if hc.kind_of(x) == 'coverage']
        self.assertEqual(bad, [], v)
        self.assertEqual(len(cov), 1, v)
        self.assertIn('no observation of host 1 stating serving between the cut and the uncut', cov[0])
        self.assertTrue(any('V2: 3 read(s) on host 0 after it served again' in str(x) for x in v['findings']), v)
        v = hc.check(dump(nh_random_heal(host1_during=True)))['NH']
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 1), v)
        # Host 1 seen not serving inside the cut: V2 FAILS (its continuity).
        v = hc.check(dump(nh_random_heal(host1_during=True, host1_serving=False)))['NH']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)
        self.assertTrue(self.has(v, 'V2: host 1 not serving v02 during the cut'), v)
        v = hc.check(dump(nh_random_heal(serving_obs=False)))['NH']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)
        self.assertTrue(self.has(v, 'V1: host 0 answered read seq'), v)
        self.assertTrue(self.has(v, 'V1: write seq'), v)
        self.assertTrue(any('V2' in x and 'serving again' in x for x in v['findings']), v)
        with_, without = hc.check(dump(nh_random_heal())), hc.check(dump(nh_random_heal(serving_obs=False)))
        for name in with_:
            if name == 'NH':
                continue
            self.assertEqual((with_[name]['verdict'], with_[name].get('judged'), len(with_[name]['findings'])),
                             (without[name]['verdict'], without[name].get('judged'), len(without[name]['findings'])), (name, with_[name], without[name]))

    def nh(self, **kw):
        return hc.check(dump(nh_history(**kw)))['NH']

    def has(self, v, text, kind='violation'):
        return any(text in x and hc.kind_of(x) == kind for x in v['findings'])

    # A random run's cuts skipped for nothing to probe never pass silently:
    # all skipped is coverage, naming how many; some skipped is a note.
    def test_skipped_cuts_are_coverage_never_a_pass(self):
        recs = [r for r in nh_history() if r.get('verb') not in ('fault_apply', 'fault_restore')]
        end = recs.pop()
        for _ in range(2):
            recs.append({'seq': 0, 'kind': 'observe', 'client': 'gen', 'verb': 'net_cut_skipped', 'volume': '', 'mono_ns': end['mono_ns'],
                         'result': {'after_op': 3, 'host': 'host0', 'why': 'nothing to probe on the cut host'}})
        recs.append(end)
        v = hc.check(dump(renumber(recs)))['NH']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)
        self.assertTrue(self.has(v, 'net cut not exercised: 2 cut(s) skipped (no serving cut volume)', 'coverage'), v)
        # beside a proven cut, a skipped one is a note; the run still judged
        recs = nh_history()
        end = recs.pop()
        recs.append({'seq': 0, 'kind': 'observe', 'client': 'gen', 'verb': 'net_cut_skipped', 'volume': '', 'mono_ns': end['mono_ns'],
                     'result': {'after_op': 9, 'host': 'host0'}})
        recs.append(end)
        v = hc.check(dump(renumber(recs)))['NH']
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('1 cut(s) skipped (no serving cut volume)' in str(x) for x in v['findings']), v)

    def test_green_the_heal(self):
        v = self.nh()
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 1), v)
        self.assertTrue(any('V2: 3 read(s) on host 0 after it served again' in x for x in v['findings']), v)

    def test_v1_red_an_ack_after_the_fence_and_green_one_before(self):
        v = self.nh(ack_after_fence=True)
        self.assertTrue(self.has(v, 'V1: write seq'), v)
        self.assertTrue(self.has(v, 'invoked 5.000 s after the fence (the cut + the serving bound 20 s'), v)
        # the write at 35 s (15 s after the cut, before the fence) passes
        self.assertEqual(self.nh()['verdict'], 'PASS')

    # r2.588: host 0 answering a read after its lease expired.
    def test_v1_red_a_read_answered_after_the_fence(self):
        v = self.nh(read_at=(41, 'ok'))   # the cut at 20 s: 21 s after it
        self.assertTrue(self.has(v, 'host 0 answered a read after its lease expired: stale data possible'), v)
        self.assertEqual(self.nh(read_at=(39, 'ok'))['verdict'], 'PASS')   # 19 s after the cut
        for outcome in ('unknown', 'refused'):   # a failed read answers refused
            self.assertEqual(self.nh(read_at=(45, outcome))['verdict'], 'PASS', outcome)

    def test_v2_red_host_0_serving_again_late(self):
        v = self.nh(back_at=130, end_at=140)
        self.assertTrue(self.has(v, 'V2: host 0 serving again only at 110.000 s after the cut'), v)
        self.assertTrue(self.has(v, 'past 95.000 s'), v)

    # The architect's term on NH: the holder's renewal retry after the
    # uncut (at most 10 s plus a 2 s call: checks.json holder_retry 12 s).
    def test_v2_without_the_holder_retry_row_the_deadline_is_not_judged(self):
        with mock.patch.dict(hc.RECOVERY):
            del hc.RECOVERY['holder_retry']
            v = hc.check(dump(nh_history(back_at=130, end_at=140)))['NH']   # late by every deadline
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)
        self.assertTrue(self.has(v, 'holder_retry not declared', 'coverage'), v)
        self.assertFalse(any('serving again only at' in x for x in v['findings']), v)

    def test_v2_the_holder_retry_after_a_late_uncut(self):
        # the cut at 20 s: cut + 65 + 30 = 115 s. The uncut at 80 s: the
        # deadline is max(85, 80 + 12) + 30 = 122 s.
        v = self.nh(uncut_at=80, back_at=91, end_at=140)   # uncut + 11 s
        self.assertEqual(v['verdict'], 'PASS', v)
        v = self.nh(uncut_at=80, back_at=120, end_at=140)  # past 115 s only because the uncut came late
        self.assertEqual(v['verdict'], 'PASS', v)
        v = self.nh(uncut_at=80, back_at=123, end_at=140)  # past the new deadline
        self.assertTrue(self.has(v, 'past 102.000 s = max(the cut + regrant 65 s, the uncut + holder_retry 12 s)'), v)

    def test_v2_red_never_serving_again_past_the_deadline(self):
        v = self.nh(no_back=True, end_at=140, down_obs_at=130)
        # observed past the deadline, never serving: FAILS
        self.assertTrue(self.has(v, 'V2: host 0 not shown serving again by 95.000 s after the cut'), v)

    def test_v2_the_history_ending_first_is_coverage(self):
        recs = [r for r in nh_history(no_back=True, end_at=0) if not (r['kind'] != 'end' and r['mono_ns'] > 70 * FM_S)]
        v = hc.check(dump(renumber(recs)))['NH']
        self.assertTrue(self.has(v, 'the history ends before host 0 is shown serving again', 'coverage'), v)

    def test_v2_red_an_acknowledged_write_lost(self):
        v = self.nh(read0='z' * 64)
        self.assertTrue(self.has(v, 'V2: read seq'), v)
        self.assertTrue(self.has(v, 'not the acknowledged write seq'), v)

    def test_v2_green_an_overlapping_write_either_way(self):
        for outcome in ('new', 'old'):
            self.assertEqual(self.nh(overlap=outcome)['verdict'], 'PASS', outcome)

    def test_v2_green_a_write_of_unknown_outcome_may_have_landed(self):
        self.assertEqual(self.nh(write_unknown=True, read0='d' * 64)['verdict'], 'PASS')
        self.assertEqual(self.nh(write_unknown=True)['verdict'], 'PASS')

    def test_v2_red_no_host_1_observation_during_the_cut_is_coverage(self):
        # #208 review: deleting host 1's only observation during the cut
        # leaves its continuity unexercised: coverage, not PASS.
        recs = [r for r in nh_history() if not (r['kind'] == 'observe' and (r.get('result') or {}).get('host') == 'host1')]
        v = hc.check(dump(renumber(recs)))['NH']
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertTrue(self.has(v, 'V2: no observation of host 1 stating serving between the cut and the uncut', 'coverage'), v)
        self.assertEqual(self.nh()['verdict'], 'PASS')

    def test_v2_red_host_1_not_serving_during_the_cut(self):
        v = self.nh(host1_down=True)
        self.assertTrue(self.has(v, 'V2: host 1 not serving v2 during the cut'), v)

    def test_a_moved_volume_is_left_to_fm(self):
        v = hc.check(dump(fm_history()))['NH']
        self.assertFalse(any('V2:' in x for x in v['findings']), v)

    def test_not_exercised_without_a_cut(self):
        recs = [r for r in nh_history() if (r.get('args') or {}).get('fault_key') is None]
        v = hc.check(dump(renumber([r for r in recs if not (r['kind'] == 'complete' and r['verb'] in ('fault_apply', 'fault_restore'))])))['NH']
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)

    # V3, the one-holder rule (the architect's ruling, direct form): no
    # identity-named serving of a cut-off volume on another host while its
    # holder on host 0 is cut off and not observed stopped or moved.
    SECOND = {'host': 'host1', 'serving': True, 'pid': 5151, 'start': '800', 'look': 'named'}
    COULD_NOT = {'host': 'host1', 'serving': False, 'pid': None, 'start': None, 'look': 'could_not_look',
                 'serving_error': "the status listener's owner before the status read: status port :21016 held by []"}
    NOTHING = {'host': 'host1', 'serving': False, 'pid': None, 'start': None, 'look': 'nothing_listening'}

    def v3(self, *records, **kw):
        return self.nh(v3=records, **kw)

    def v3_bad(self, v):
        # a PASS's findings are its notes, as plain text
        return [] if v['verdict'] == 'PASS' else [x for x in v['findings'] if 'V3:' in x and hc.kind_of(x) == 'violation']

    # Red: a second holder made to serve the cut volume (v1 on host 1,
    # bracketed: pid and start, read 30 to 30.1 s, 10 s into the cut) while
    # its holder host 0 is cut off and never stopped or moved: FAILS, and
    # it is the only finding. Greens: the same answer serving false (named
    # or unnamed), or serving true with no identity: not evidence, PASS.
    def test_v3_red_a_second_holder_serving_the_cut_volume(self):
        v = self.v3(('obs', 'v1', 30, 30.1, self.SECOND))
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), v)
        bad = self.v3_bad(v)
        self.assertEqual(len(bad), 1, v)
        self.assertIn('cut seq', bad[0])
        self.assertIn('v1: V3: host1 serves it (pid 5151, start 800;', bad[0])
        self.assertIn('read 10.000 to 10.100 s after the cut) while its holder on host0 is cut off and not observed stopped or moved: two holders', bad[0])
        self.assertEqual([x for x in v['findings'] if hc.kind_of(x) == 'violation'], bad, v)
        for green in (dict(self.SECOND, serving=False), dict(self.SECOND, pid=None, start=None, look='could_not_look'), self.COULD_NOT, self.NOTHING):
            v = self.v3(('obs', 'v1', 30, 30.1, green))
            self.assertEqual(v['verdict'], 'PASS', (green, v))
        self.assertEqual(self.nh()['verdict'], 'PASS')   # the cut look's nothing_listening answer alone

    # Serving true on host 1 AFTER an observed stop or move of v1 is not
    # V3's; a stop or move answered refused, or a dry run, changes nothing:
    # the same answer after it still FAILS. An unknown stop may have taken
    # effect: it ends the span too (the answer after it is not evidence).
    def test_v3_green_after_an_observed_stop_or_move(self):
        after = ('obs', 'v1', 30, 30.1, self.SECOND)
        stop = lambda outcome: ('op', 'stop', 'v1', {'host': 'host0'}, outcome, 25)
        move = lambda outcome, dry=False: ('op', 'force_move', 'v1', {'target_host': 'host1', 'dry_run': dry}, outcome, 25)
        for ended in (stop('ok'), stop('unknown'), move('ok'), ('op', 'move', 'v1', {'target_host': 'host1'}, 'ok', 25)):
            v = self.v3(ended, after)
            self.assertEqual(self.v3_bad(v), [], (ended, v))
            # a span ended by a stop or move not answered ok is noted, by its seq
            noted = [x for x in v['findings'] if 'V3: its span ended at' in x]
            if ended[4] == 'ok':
                self.assertEqual(noted, [], (ended, v))
            else:
                seq = next(r['seq'] for r in nh_history(v3=(ended, after)) if r['kind'] == 'invoke' and r['verb'] == 'stop')
                self.assertEqual(noted, ['cut seq 6, v1: V3: its span ended at stop seq %d answered unknown (it may have taken effect): an answer read after it is not judged' % seq], v)
        for nothing in (stop('refused'), move('refused'), move('ok', dry=True)):
            v = self.v3(nothing, after)
            self.assertEqual(len(self.v3_bad(v)), 1, (nothing, v))
        # The forced-move kind: host 1 serves v1 after the move (fm_history,
        # its serving observation at 103 s): not V3's. A second holder on
        # host 1 inside the cut, before the move: FAILS there too.
        v = hc.check(dump(fm_history()))['NH']
        self.assertEqual(self.v3_bad(v), [], v)
        recs = fm_history()
        recs.insert(-1, {'seq': 0, 'kind': 'observe', 'client': 'runner', 'verb': 'serving', 'volume': 'v1',
                         'from_mono_ns': 50 * FM_S, 'mono_ns': 50 * FM_S + FM_S // 10, 'result': dict(self.SECOND)})
        recs.sort(key=lambda r: (r['mono_ns'], r['kind'] == 'end'))
        v = hc.check(dump(renumber(recs)))['NH']
        self.assertEqual(len(self.v3_bad(v)), 1, v)

    # Each answer is placed by its own time against the span (the cut
    # proven at 20 s; a stop at 25 s), never by where its record sits:
    # read 24.5 to 25.5 s, across the stop: not placed (a note), not a
    # failure; read across the cut (19.5 to 20.2 s): not placed; wholly
    # before the cut: not V3's. A record carrying one time (no
    # from_mono_ns) is placed at it: 24.9 s FAILS, 25.1 s is after the stop.
    def test_v3_each_answer_placed_by_its_own_time(self):
        stop = ('op', 'stop', 'v1', {'host': 'host0'}, 'ok', 25)
        v = self.v3(stop, ('obs', 'v1', 24.5, 25.5, self.SECOND))
        self.assertEqual(self.v3_bad(v), [], v)
        self.assertTrue(any('V3: host1 serving it' in x and 'read across the first stop or move of it: not placed' in x for x in v['findings']), v)
        v = self.v3(('obs', 'v1', 19.5, 20.2, self.SECOND))
        self.assertEqual(self.v3_bad(v), [], v)
        self.assertTrue(any('read across the cut: not placed' in x for x in v['findings']), v)
        v = self.v3(('obs', 'v1', 17, 18, self.SECOND))
        self.assertEqual(self.v3_bad(v), [], v)
        v = self.v3(stop, ('obs', 'v1', None, 24.9, self.SECOND))
        self.assertEqual(len(self.v3_bad(v)), 1, v)
        self.assertIn('read 4.900 to 4.900 s after the cut', self.v3_bad(v)[0])
        v = self.v3(stop, ('obs', 'v1', None, 25.1, self.SECOND))
        self.assertEqual(self.v3_bad(v), [], v)
        # After the uncut, still before any stop or move: the span runs on.
        v = self.v3(('obs', 'v1', 65, 65.1, self.SECOND))
        self.assertEqual(len(self.v3_bad(v)), 1, v)

    # Only a cut-off volume: v2's holder is host 1 at the cut, so host 1
    # serving it is its continuity, never V3's; a volume moved to host 1
    # before the cut is not cut off either.
    def test_v3_only_a_volume_whose_holder_is_cut_off(self):
        v = self.v3(('obs', 'v2', 30, 30.1, {'host': 'host1', 'serving': True, 'pid': 4343, 'start': '300'}))
        self.assertEqual(v['verdict'], 'PASS', v)
        v = self.v3(('op', 'force_move', 'v1', {'target_host': 'host1', 'dry_run': False}, 'ok', 15), ('obs', 'v1', 30, 30.1, self.SECOND))
        self.assertEqual(self.v3_bad(v), [], v)
        self.assertFalse(any('V3:' in x for x in v['findings'] if hc.kind_of(x) == 'coverage'), v)

    # The holder is placed only by an operation answered ok (the
    # architect's condition). A REFUSED attach on host 1 before the cut
    # changed nothing: v1 stays cut off and the second holder still FAILS
    # (so does an unknown write: it moves no holder). An UNKNOWN attach on
    # host 1 leaves the holder not known: V3 does not judge v1, and says so
    # as coverage naming the attach; an ok operation after it places the
    # holder again.
    def test_v3_the_holder_placed_only_by_an_ok_answer(self):
        second = ('obs', 'v1', 30, 30.1, self.SECOND)
        attach = lambda outcome: ('op', 'attach', 'v1', {'host': 'host1'}, outcome, 12)
        for before in (attach('refused'), ('op', 'write', 'v1', {'lba': 5, 'sha256': 'e' * 64, 'host': 'host1'}, 'unknown', 12)):
            v = self.v3(before, second)
            self.assertEqual(len(self.v3_bad(v)), 1, (before, v))
        v = self.v3(attach('unknown'), second)
        self.assertEqual(self.v3_bad(v), [], v)
        seq = next(r['seq'] for r in nh_history(v3=(attach('unknown'), second)) if r['kind'] == 'invoke' and r['verb'] == 'attach')
        self.assertTrue(self.has(v, 'cut seq 8, v1: V3: holder not known at the cut: attach seq %d answered unknown, and no operation answered ok before the cut places it after' % seq, 'coverage'), v)
        self.assertFalse(any('V2: host 1 not serving v1' in x for x in v['findings']), v)
        # an ok write on host 0 after it places the holder there again
        v = self.v3(attach('unknown'), ('op', 'write', 'v1', {'lba': 5, 'sha256': 'e' * 64, 'host': 'host0'}, 'ok', 14), second)
        self.assertEqual(len(self.v3_bad(v)), 1, v)
        self.assertFalse(any('holder not known' in x for x in v['findings']), v)

    # The second review's P1-a: the holder at the cut comes only from
    # evidence settled AT the cut (operations completed ok before it). (1)
    # A refused request to another host (an attach, a forced move) cannot
    # hide the red. (2) An operation invoked before the cut and never
    # answered cannot establish a holder: not known, coverage naming it.
    # (3) A move or stop invoked before the cut whose ok completion arrives
    # after it is no pre-cut fact: the holder is not known at the cut
    # (coverage naming it), never placed on its target.
    def test_v3_the_holder_from_evidence_settled_at_the_cut(self):
        second = ('obs', 'v1', 30, 30.1, self.SECOND)
        move = {'target_host': 'host1', 'dry_run': False}
        for refused in (('op', 'attach', 'v1', {'host': 'host1'}, 'refused', 12), ('op', 'force_move', 'v1', move, 'refused', 12)):
            v = self.v3(refused, second)
            self.assertEqual(len(self.v3_bad(v)), 1, (refused, v))
        for pending, how in ((('inv', 'attach', 'v1', {'host': 'host1'}, 12), 'not answered by the cut (in flight)'),
                             (('op', 'force_move', 'v1', move, 'ok', 18, 22), 'not answered by the cut (in flight; answered ok after it)'),
                             (('op', 'stop', 'v1', {'host': 'host0'}, 'ok', 18, 22), 'not answered by the cut (in flight; answered ok after it)')):
            v = self.v3(pending, second)
            self.assertNotEqual(v['verdict'], 'PASS', (pending, v))
            seq = next(r['seq'] for r in nh_history(v3=(pending, second)) if r['kind'] == 'invoke' and r['verb'] == pending[1])
            self.assertTrue(any(('V3: holder not known at the cut: %s seq %d %s' % (pending[1], seq, how)) in x and hc.kind_of(x) == 'coverage'
                                for x in v['findings']), (pending, v))
        # the same move answered ok BEFORE the cut is a pre-cut fact: v1 on
        # host 1 at the cut, not cut off (not V3's)
        v = self.v3(('op', 'force_move', 'v1', move, 'ok', 15, 16), second)
        self.assertEqual(self.v3_bad(v), [], v)
        self.assertFalse(any('holder not known' in x for x in v['findings']), v)

    # The second review's P1-b: only an answer placed inside the span
    # exercises the rule. With the cut look's ask removed, a sole answer
    # straddling the cut (read 19.5 to 20.2 s, the cut proven at 20 s)
    # stays coverage, never PASS, whether it says serving or not; a
    # straddling serving one is a note, never a violation. The summary
    # counts the placed answers by look, apart from those not placed.
    def test_v3_a_straddling_answer_alone_is_coverage(self):
        for res in (self.SECOND, self.NOTHING):
            v = self.nh(cross=False, v3=(('obs', 'v1', 19.5, 20.2, res),))
            self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), (res, v))
            self.assertTrue(self.has(v, 'v1: V3 not exercised: no answer from another host inside the cut (its holder on host0 cut off; 1 answer(s) not placed)', 'coverage'), v)
            self.assertEqual(self.v3_bad(v), [], v)
            self.assertTrue(any('V3: answers of another host inside the span: none placed; 1 not placed' in x for x in v['findings']), v)
        v = self.v3(('obs', 'v1', 30, 30.1, dict(self.SECOND, serving=False)), ('obs', 'v1', 31, 31.1, self.COULD_NOT), ('obs', 'v1', 19.5, 20.2, self.SECOND))
        self.assertTrue(any('V3: answers of another host inside the span: 1 placed could_not_look, 1 placed named, 1 placed nothing_listening; 1 not placed' in x
                            for x in v['findings']), v)

    # The architect's ruling on V2: a could_not_look answer of host 1's
    # volume (v2) inside the cut is split by its typed cause (look_reason,
    # never serving_error). owner_changed and status_failed are the
    # product's: the strict V2 failure, and so is owner_multiple (two named
    # processes on host 1's listener: seen, the second review's red).
    # owner_read_failed and owner_unnamed (a listener with no pid)
    # mean the runner did not see: coverage ("not judged, the runner could
    # not look"), no violation. A could_not_look with no cause recorded
    # keeps the strict failure. V3's counting is unchanged.
    def test_v2_could_not_look_split_by_its_typed_cause(self):
        def answer(reason, text='the product is fine'):
            res = {'host': 'host1', 'serving': False, 'pid': None, 'start': None, 'look': 'could_not_look', 'serving_error': text}
            if reason is not None:
                res['look_reason'] = reason
            return self.nh(v3=(('obs', 'v2', 50.5, 50.6, res),))
        for reason in ('owner_changed', 'status_failed', 'owner_multiple', None):
            v = answer(reason, 'held by []: the runner could not look')   # the text never decides
            self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'violation'), (reason, v))
            self.assertTrue(self.has(v, 'V2: host 1 not serving v2 during the cut'), (reason, v))
            self.assertFalse(any('the runner could not look' in x and hc.kind_of(x) == 'coverage' for x in v['findings']), (reason, v))
        for reason in ('owner_read_failed', 'owner_unnamed'):
            v = answer(reason)
            self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), (reason, v))
            self.assertTrue(self.has(v, "V2: host 1's answer for v2 not judged, the runner could not look (look_reason %s; observation seq" % reason, 'coverage'), (reason, v))
            self.assertFalse(any('V2: host 1 not serving' in x for x in v['findings']), (reason, v))
        # a serving-true answer is untouched; V3 still counts only named or
        # nothing_listening (the cut look's nothing_listening answer here)
        self.assertEqual(self.nh()['verdict'], 'PASS')

    # The architect's last ruling: the look is typed, and only a named or a
    # nothing_listening answer exercises V3 (serving_error is never read).
    # Only could_not_look answers (whatever their error text: here the
    # text a real run wrote for a listing with no owner), or only answers
    # with no look recorded: 'V3 not exercised', never PASS. A
    # nothing_listening answer alone exercises it: PASS. A named serving
    # true still FAILS.
    def test_v3_only_a_typed_look_exercises_it(self):
        for res in (self.COULD_NOT, {k: x for k, x in self.NOTHING.items() if k != 'look'}):
            v = self.nh(cross=False, v3=(('obs', 'v1', 30, 30.1, res),))
            self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), (res, v))
            self.assertTrue(self.has(v, 'v1: V3 not exercised: no answer from another host inside the cut (its holder on host0 cut off; 1 placed answer(s) that could not look)',
                                     'coverage'), (res, v))
        v = self.nh(cross=False, v3=(('obs', 'v1', 30, 30.1, self.NOTHING),))
        self.assertEqual(v['verdict'], 'PASS', v)
        v = self.nh(cross=False, v3=(('obs', 'v1', 30, 30.1, self.COULD_NOT), ('obs', 'v1', 31, 31.1, self.SECOND)))
        self.assertEqual(len(self.v3_bad(v)), 1, v)
        self.assertFalse(any('V3 not exercised' in x for x in v['findings']), v)
        # a named answer not serving exercises it too
        self.assertEqual(self.nh(cross=False, v3=(('obs', 'v1', 30, 30.1, dict(self.SECOND, serving=False)),))['verdict'], 'PASS')

    # P2: every cut-off volume needs its own answer. A cut look that
    # reached only v1 (cancelled by its bound, or a second cut volume v3 not
    # visited) leaves v3 coverage, never a completed-all-pairs pass.
    def test_v3_each_cut_off_volume_needs_its_own_answer(self):
        v = self.v3(('op', 'write', 'v3', {'lba': 0, 'sha256': 'e' * 64, 'host': 'host0'}, 'ok', 6))
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertTrue(self.has(v, 'v3: V3 not exercised: no answer from another host inside the cut', 'coverage'), v)
        self.assertFalse(any('v1: V3 not exercised' in x for x in v['findings']), v)

    # The cut look's notes are counted in NH's notes: the unsettled volumes
    # on the cut host it did not ask, and a pair it could not ask.
    def test_v3_the_cut_looks_notes_are_counted(self):
        recs = nh_history()
        end = recs.pop()
        at = 21 * FM_S
        for vol, res in (('v3', {'holder_host': 'host0', 'intent': 'unsettled', 'why': 'v3 is unsettled on the cut host host0: not asked'}),
                         ('v4', {'holder_host': 'host0', 'intent': 'unsettled', 'why': 'v4 is unsettled on the cut host host0: not asked'}),
                         ('v5', {'asked_host': 'host1', 'holder_host': 'host0', 'why': 'v5 has no status address on host1: not asked'})):
            recs.append({'seq': 0, 'kind': 'observe', 'client': 'runner', 'verb': 'cut_look_note', 'volume': vol, 'mono_ns': at, 'result': res})
        recs.append(end)
        recs.sort(key=lambda r: (r['mono_ns'], r['kind'] == 'end'))
        v = hc.check(dump(renumber(recs)))['NH']
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('cut seq 6: V3: 2 unsettled volume(s) on the cut host not asked (v3, v4)', v['findings'])
        self.assertIn('cut seq 6, v5: V3: not asked: v5 has no status address on host1: not asked', v['findings'])

    # No answer of another host for the cut-off volume inside its span
    # (the cut look's ask missing): coverage, never a silent PASS. The cut
    # look's answers for a cut-off volume are not host 1's continuity: the
    # unnamed one alone is no V2 failure, and is no V2 coverage either way.
    def test_v3_not_exercised_is_coverage_and_not_host_1s_continuity(self):
        v = self.nh(cross=False)
        self.assertEqual((v['verdict'], v.get('fail_kind')), ('FAIL', 'coverage'), v)
        self.assertTrue(self.has(v, 'v1: V3 not exercised: no answer from another host inside the cut (its holder on host0 cut off)', 'coverage'), v)
        self.assertEqual(self.nh()['verdict'], 'PASS')
        self.assertFalse(any('V2: host 1 not serving v1' in x for x in self.nh()['findings']))
        recs = [r for r in nh_history() if not (r['kind'] == 'observe' and r.get('volume') == 'v2')]
        v = hc.check(dump(renumber(recs)))['NH']
        self.assertTrue(self.has(v, 'V2: no observation of host 1 stating serving between the cut and the uncut', 'coverage'), v)
        # The random run's shape: its unnamed ask, and the other checkers
        # judge the same with and without it.
        with_, without = hc.check(dump(nh_random_heal(host1_during=True))), hc.check(dump(nh_random_heal(host1_during=True, cross=False)))
        self.assertEqual(with_['NH']['verdict'], 'PASS', with_['NH'])
        self.assertTrue(any('V3 not exercised: no answer from another host inside the cut' in x for x in without['NH']['findings']), without['NH'])
        for name in with_:
            if name != 'NH':
                self.assertEqual((with_[name]['verdict'], with_[name].get('judged'), len(with_[name]['findings'])),
                                 (without[name]['verdict'], without[name].get('judged'), len(without[name]['findings'])), (name, with_[name], without[name]))


CLEANING_FIXTURE = Path(__file__).resolve().parent / 'testdata' / 't5-s1-cleaning-pass.json'
V100 = 'bef007fddf341944faa2eb0ed36e1b3aefda96e8'   # v1.0.0: no maintenance status
NEWER = 'c4b7c0c4c01a4be49e1a3977361446edeb8081c2'  # a later build that reports it


class CleaningPass(unittest.TestCase):
    """checks.json observation.cleaning_pass, the architect's ruling: a
    baseline pair whose holder ran, by the launch records, a build that
    reports no maintenance status (v1.0.0), and whose observations carry no
    typed holder record, is explained when it differs by a cleaning pass
    alone: HEAD's generation risen (even with activity idle at both ends,
    odd only with a cleaning session open at the later one), every other
    HEAD field equal, the listing unchanged or less pool names. C5 names the
    count per volume. Green: the real T5 S1 pair (gen 12 -> 14, four pool
    names removed). Red controls: every other HEAD change, an odd rise with
    activity idle, a build that reports maintenance, a typed record, an
    unknown build, a listing change outside the pool."""

    PID, START = '214699', '1620365'   # the launch's identity, as the real attach recorded it

    @staticmethod
    def attach(name, vol='v1'):
        return {'_name': name, 'kind': 'invoke', 'op': 'HolderInterface.Start', 'verb': 'attach', 'volume': vol, 'args': {}}

    @classmethod
    def done(cls, name, outcome='ok', build=V100, pid=PID, start=START, verb='attach', vol='v1'):
        res = {k: v for k, v in (('build', build), ('pid', pid), ('pid_start', start)) if v is not None}
        return {'_of': name, 'kind': 'complete', 'op': 'HolderInterface.Start', 'verb': verb, 'volume': vol, 'outcome': outcome, 'result': res}

    def records(self, edit=None, build=V100, launch='ok', between=(), extra=(), pre=None, mid=()):
        """The real pair's two observations of v1 after `pre` (raw records,
        a complete naming its invoke by _of = the invoke's _name; default: an
        attach of v1 completed `launch` on `build` with the real identity,
        then `between`, each (verb, volume, args) an invoke and its ok
        complete); `mid`, raw records, between the two observations; then
        `extra` (each complete of the invoke before it)."""
        fx = json.loads(CLEANING_FIXTURE.read_text(encoding='utf-8'))
        b, a = copy.deepcopy(fx['before']), copy.deepcopy(fx['after'])
        if edit is not None:
            edit(b, a)
        recs, names = [], {}

        def add(r):
            r = copy.deepcopy(r)
            r['seq'] = len(recs) + 1
            r.setdefault('mono_ns', r['seq'])
            if '_name' in r:
                names[r.pop('_name')] = r['seq']
            if '_of' in r:
                r['of'] = names[r.pop('_of')]
            recs.append(r)
            return r
        if pre is None:
            pre = [] if launch is None else [self.attach('a'), self.done('a', outcome=launch, build=build or None)]
            for i, (verb, vol, args) in enumerate(between):
                pre += [{'_name': 'b%d' % i, 'kind': 'invoke', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'args': args},
                        {'_of': 'b%d' % i, 'kind': 'complete', 'op': 'X.Y', 'verb': verb, 'volume': vol, 'outcome': 'ok', 'result': {}}]
        for r in pre:
            add(r)
        add({'kind': 'observe', 'verb': 'observe', 'volume': 'v1', 'from_mono_ns': 0, 'result': b})
        for r in mid:
            add(r)
        add({'kind': 'observe', 'verb': 'observe', 'volume': 'v1', 'from_mono_ns': 0, 'result': a})
        last_invoke = None
        for r in extra:
            r = add(r)
            if r['kind'] == 'invoke':
                last_invoke = r['seq']
            elif r['kind'] == 'complete' and 'of' not in r:
                r['of'] = last_invoke
        add({'kind': 'end'})
        return recs

    def judge(self, **kw):
        cleaned = {}
        got = hc.baseline(hc.read_history(dump(self.records(**kw))), None, cleaned)
        return got, cleaned

    def assertExplained(self, **kw):
        (checked, f), cleaned = self.judge(**kw)
        self.assertEqual((checked, f), (1, []), cleaned)
        self.assertEqual(list(cleaned), ['v1'])
        return cleaned['v1'][0]

    def assertStaysUnknown(self, name, extra=(), **kw):
        (checked, f), cleaned = self.judge(extra=extra, **kw)
        self.assertEqual(checked, 1, name)
        self.assertEqual(cleaned, {}, name)
        self.assertTrue(f and f[0].startswith('baseline: v1 changed with no operation on it ('), (name, f))
        # and through C5 with a judged refusal elsewhere: UNKNOWN, no cleaning note
        v = hc.check(dump(self.records(extra=list(extra) + list(self.REFUSAL), **kw)))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', (name, v))
        # (an overlapping launch history is UNKNOWN before the baseline: one at a time only)
        self.assertTrue(v['findings'][0].startswith(('baseline: v1 changed with no operation on it (', 'operations overlap on v1')), (name, v))
        self.assertFalse(any('explained by cleaning pass' in x for x in v['findings']), (name, v))

    def test_green_the_real_s1_pair_is_explained_and_named(self):
        line = self.assertExplained()
        self.assertIn('HEAD generation +2 (activity idle at the later observation), 4 name(s) under pool/ removed', line)
        self.assertIn('holder build %s (v1.0.0, no maintenance status)' % V100, line)

    REFUSAL = (
        {'kind': 'observe', 'verb': 'observe', 'volume': 'v0', 'from_mono_ns': 0,
         'result': {'workspace': {'exit': 0, 'text': ws_text(volume='v0')}, 'head': {'gen': 4, 'epoch': 1, 'holder': 'a/r1', 'state': ''}, 'files': FILES}},
        {'kind': 'invoke', 'op': 'X.Y', 'verb': 'write', 'volume': 'v0', 'args': NEG},
        {'kind': 'complete', 'op': 'X.Y', 'verb': 'write', 'volume': 'v0', 'outcome': 'refused', 'result': {}},
        {'kind': 'observe', 'verb': 'observe', 'volume': 'v0', 'from_mono_ns': 0,
         'result': {'workspace': {'exit': 0, 'text': ws_text(volume='v0')}, 'head': {'gen': 4, 'epoch': 1, 'holder': 'a/r1', 'state': ''}, 'files': FILES}})

    # A lease expiry only the format level would decide, beside the pass:
    # both observations print the lease revoking, the later expiry 40 s past
    # its reading's end in wall time (within level 0's ceiling, 47 s, past
    # level 1's, 32 s), and the history shows no format level.
    UE, UR, US = 1795836866594534158, 1795836850000000000, 10**9

    def undecided(self, head_edit=None):
        def edit(b, a):
            for res, expiry, validity in ((b, self.UE, 2), (a, self.UR + 40 * self.US, 5)):
                res['workspace']['text'] = [('lease state: revoking' if x.startswith('lease state:') else
                                             'lease expiry_ns: %d; host validity_ns at query: %d' % (expiry, validity) if x.startswith('lease expiry_ns:') else x)
                                            for x in res['workspace']['text']]
            if head_edit:
                head_edit(b, a)
        return edit

    def with_wall(self, recs):
        obs = [r for r in recs if r['kind'] == 'observe' and r.get('volume') == 'v1']
        obs[0]['from_wall_ns'] = self.UR - 10 * self.US
        obs[-1]['from_wall_ns'] = self.UR - (obs[-1]['mono_ns'] - obs[-1]['from_mono_ns'])
        return recs

    def test_red_a_pass_beside_an_undecided_expiry_adds_no_baseline(self):
        # The cleaning pass explains HEAD and the listing, the expiry stays
        # level-ambiguous: the pair is not established (no coverage, no
        # finding), and as the only baseline C5 cannot PASS beside a judged
        # refusal elsewhere.
        cleaned = {}
        checked, f = hc.baseline(hc.read_history(dump(self.with_wall(self.records(edit=self.undecided())))), None, cleaned)
        self.assertEqual((checked, f), (0, []), cleaned)
        v = hc.check(dump(self.with_wall(self.records(edit=self.undecided(), extra=self.REFUSAL))))['C5']
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('baseline not established' in x for x in v['findings']), v)

    def test_an_unexplained_change_beside_an_undecided_expiry_is_still_a_finding(self):
        def epoch(b, a):
            a['head']['epoch'] = b['head']['epoch'] + 1
        checked, f = hc.baseline(hc.read_history(dump(self.with_wall(self.records(edit=self.undecided(epoch))))))
        self.assertEqual(checked, 1)
        self.assertTrue(f and f[0].startswith('baseline: v1 changed with no operation on it (') and 'head' in f[0], f)

    def test_green_c5_judges_the_run_and_reports_the_count(self):
        # A refusal elsewhere, judged; the pass on v1 is reported, not silent.
        v = hc.check(dump(self.records(extra=self.REFUSAL)))['C5']
        self.assertEqual((v['verdict'], v['judged']), ('PASS', 1), v)
        note = [x for x in v['findings'] if x.startswith('baseline: v1 explained by cleaning pass (old build): 1 (')]
        self.assertEqual(len(note), 1, v)
        self.assertIn('reachability is not checked by C5', note[0])
        self.assertIn('C0, C1 and DUR', note[0])
        # red: the same run with the holder on a build that reports maintenance
        v = hc.check(dump(self.records(extra=self.REFUSAL, build=NEWER)))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(v['findings'][0].startswith('baseline: v1 changed with no operation on it (head, files; '), v)
        self.assertFalse(any('explained by cleaning pass' in x for x in v['findings']), v)

    def test_red_another_head_field_changed(self):
        def bump_hash(h):
            h['Hash'][0] ^= 1
        seeds = {
            'position': lambda b, a: a['head_diag'].update(position=a['head_diag']['position'] + 1),
            'current root': lambda b, a: bump_hash(a['head_diag']['current']),
            'a snapshot root': lambda b, a: bump_hash(a['head_diag']['snapshots']['pre']['Root']),
            'a snapshot position': lambda b, a: a['head_diag']['snapshots']['pre'].update(Position=22),
            'a snapshot meta': lambda b, a: a['head_diag']['snapshots']['pre']['Meta'].update(Class='pinned'),
            'dependents': lambda b, a: a['head_diag']['snapshots']['pre'].update(Dependents=[{'Target': 'v3', 'TargetID': 'x', 'Root': {'Hash': [0] * 32}}]),
            'a snapshot added in HEAD': lambda b, a: a['head_diag']['snapshots'].update(extra=dict(a['head_diag']['snapshots']['pre'])),
            'epoch': lambda b, a: a['head'].update(epoch=2),
            'holder': lambda b, a: a['head'].update(holder='b-v1/r1'),
            'state (deleting)': lambda b, a: a['head'].update(state='deleting'),
            'claim id': lambda b, a: a['head_diag'].update(claim_id='0' * 32),
            'head_diag not recorded': lambda b, a: a.pop('head_diag'),
        }
        for name, seed in seeds.items():
            self.assertStaysUnknown(name, edit=seed)

    def test_red_the_generation_and_activity_rules(self):
        clean = {'kind': 'clean', 'session': 'c-0123'}
        self.assertStaysUnknown('odd rise, activity idle', edit=lambda b, a: a['head'].update(gen=13))
        self.assertStaysUnknown('even rise, a session open at the later one', edit=lambda b, a: a['head_diag'].update(activity=dict(clean)))
        self.assertStaysUnknown('odd rise, a cleaning without a session', edit=lambda b, a: (a['head'].update(gen=13), a['head_diag'].update(activity={'kind': 'clean'})))
        self.assertStaysUnknown('odd rise, a snapshot session', edit=lambda b, a: (a['head'].update(gen=13), a['head_diag'].update(activity={'kind': 'snap', 'session': 's-1'})))
        self.assertStaysUnknown('earlier activity not idle', edit=lambda b, a: b['head_diag'].update(activity=dict(clean)))
        self.assertStaysUnknown('no rise, names removed', edit=lambda b, a: a['head'].update(gen=12))
        self.assertStaysUnknown('the generation went down', edit=lambda b, a: a['head'].update(gen=10))
        # green: an odd rise with the cleaning session open at the later one
        # (a pass caught mid-way), and two whole passes
        line = self.assertExplained(edit=lambda b, a: (a['head'].update(gen=13), a['head_diag'].update(activity=dict(clean))))
        self.assertIn('HEAD generation +1 (activity clean at the later observation)', line)
        self.assertIn('HEAD generation +4', self.assertExplained(edit=lambda b, a: a['head'].update(gen=16)))

    def test_red_the_listing_and_other_parts(self):
        def root(r):
            return next(n for n in r['files'] if n.startswith('root/'))
        self.assertStaysUnknown('a name added', edit=lambda b, a: a['files'].append('pool/0/9-' + '0' * 64))
        self.assertStaysUnknown('a name removed outside the pool', edit=lambda b, a: a['files'].remove(root(a)))
        self.assertStaysUnknown('snapshot names', edit=lambda b, a: a.update(snapshots=['pre', 'x']))
        self.assertStaysUnknown('workspace', edit=lambda b, a: a.update(workspace={'exit': 0, 'text': ws_text(state='revoking')}))
        self.assertStaysUnknown('directories', edit=lambda b, a: a.update(dirs=['v1-ffffffff']))
        # green: the generation alone, nothing removed
        self.assertIn('0 name(s) under pool/ removed', self.assertExplained(edit=lambda b, a: a.update(files=list(b['files']))))

    def test_red_the_build_rule(self):
        # Where the build reports maintenance, only its typed record explains:
        # gen +2 on such a holder with no typed record stays UNKNOWN.
        self.assertStaysUnknown('a build that reports maintenance, no typed record', build=NEWER)
        typed = {'process_id': 'p1', 'head_writes': {}, 'unknown_outcome': {}, 'last_pass': None, 'passes_ok': 0}
        self.assertStaysUnknown('a typed record later', edit=lambda b, a: a.update(holder=dict(typed)))
        self.assertStaysUnknown('a typed record earlier', edit=lambda b, a: b.update(holder=dict(typed)))
        self.assertStaysUnknown('no launch recorded', launch=None)
        self.assertStaysUnknown('a launch with no build', build='')
        self.assertStaysUnknown('a launch that did not answer ok', launch='unknown')
        self.assertStaysUnknown('a kill of the holder after its launch', between=(('kill', '', {'process': 'blockvolume:0', 'volume': 'v1'}),))
        self.assertStaysUnknown('a kill naming no volume after its launch', between=(('kill', '', {'process': 'blockvolume:7'}),))
        self.assertStaysUnknown('a stop after its launch', between=(('stop', 'v1', {}),))
        self.assertStaysUnknown('a fault after its launch', between=(('fault_apply', '', {'fault_key': 'x'}),))
        # operations that keep the holder (a write, a cut, a snapshot) do not
        self.assertExplained(between=(('write', 'v1', {'lba': 0}), ('cut', 'v1', {}), ('snapshot', 'v1', {'name': 'x'})))
        # a master restart touches no holder; another volume's kill neither
        self.assertExplained(between=(('restart', '', {'process': 'blockmaster'}), ('kill', '', {'process': 'blockvolume:1', 'volume': 'v2'})))
        # the launch must record the process's identity
        self.assertStaysUnknown('a launch with no pid', pre=[self.attach('a'), self.done('a', pid=None)])
        self.assertStaysUnknown('a launch with no start', pre=[self.attach('a'), self.done('a', start=None)])

    def test_red_a_stale_launch_completion_establishes_nothing(self):
        # Review P1-1: a completion sets the build only when its launch is the
        # latest invoked for the volume, no other launch of it is open, and
        # nothing that can end or replace the holder came after its invoke.
        restart = {'_name': 'b', 'kind': 'invoke', 'op': 'HolderInterface.Start', 'verb': 'restart', 'volume': '',
                   'args': {'process': 'blockvolume:0', 'volume': 'v1'}}
        # A, then B invoked, A completes OLD, the pair while B is open, then B completes
        self.assertStaysUnknown('A completes while B is open; B completes after the pair', pre=[self.attach('a'), dict(restart), self.done('a')],
                                extra=[self.done('b', verb='restart', vol='')])
        # B completes first while A is still open, then A late: neither establishes
        self.assertStaysUnknown('B completes while A is open', pre=[self.attach('a'), dict(restart), self.done('b', verb='restart', vol='')])
        self.assertStaysUnknown('A completes late, after B', pre=[self.attach('a'), dict(restart), self.done('b', verb='restart', vol=''), self.done('a')])
        # A, then a kill, fault or stop reaching v1, then A completes: no resurrection
        for name, op in (('a scoped kill', ('kill', '', {'process': 'blockvolume:0', 'volume': 'v1'})),
                         ('a fault', ('fault_apply', '', {'fault_key': 'x'})), ('a stop', ('stop', 'v1', {}))):
            pre = [self.attach('a'), {'_name': 'k', 'kind': 'invoke', 'op': 'X.Y', 'verb': op[0], 'volume': op[1], 'args': op[2]},
                   {'_of': 'k', 'kind': 'complete', 'op': 'X.Y', 'verb': op[0], 'volume': op[1], 'outcome': 'ok', 'result': {}}, self.done('a')]
            self.assertStaysUnknown('A, %s, then A completes' % name, pre=pre)
        # green: two launches one after the other, the later one completed
        self.assertExplained(pre=[self.attach('a'), self.done('a'), dict(restart), self.done('b', verb='restart', vol='')])

    def test_red_a_unit_restart_without_its_build(self):
        # Review P1-2: the unit relaunches a holder with its recorded command
        # line; after an in-place rename that may be another build. Without
        # the build and identity on the record, the build is unknown.
        install = {'kind': 'observe', 'verb': 'binary_install', 'result': {'name': 'blockvolume', 'product_sha': NEWER}}

        def unit(**kw):
            r = {'volume': 'v1', 'exit_status': 75, 'old_pid': self.PID, 'old_start': self.START, 'launch': 'ok', 'new_pid': '300', 'new_start': '400'}
            r.update(kw)
            return {'kind': 'observe', 'client': 'runner', 'verb': 'unit_restart', 'result': {k: v for k, v in r.items() if v is not None}}
        base = [self.attach('a'), self.done('a')]
        self.assertStaysUnknown('rename, then a unit restart with no build', pre=base + [install, unit()])
        self.assertStaysUnknown('a unit restart with no build, between the pair', mid=[unit()])
        self.assertStaysUnknown('a unit restart whose launch is unknown', pre=base + [unit(launch='unknown', build=V100)])
        self.assertStaysUnknown('a unit restart with no new identity', pre=base + [unit(build=V100, new_pid=None, new_start=None)])
        self.assertStaysUnknown('a unit restart naming another build', pre=base + [unit(build=NEWER)])
        self.assertStaysUnknown('a unit restart naming no volume', pre=base + [unit(volume=None, build=V100)])
        # with the OLD build recorded on it, still allowed
        self.assertIn('holder build %s' % V100, self.assertExplained(pre=base + [unit(build=V100)]))
        # another volume's unit restart leaves v1 alone
        self.assertExplained(pre=base + [unit(volume='v2')])
        # a healthy record showing v1's holder with another identity than its launch
        healthy = lambda pid, start: {'kind': 'observe', 'verb': 'healthy', 'result': {'holders': {'v1': {'pid': pid, 'start': start}}}}
        self.assertStaysUnknown('a healthy record with a new holder pid', pre=base + [healthy(999, self.START)])
        self.assertStaysUnknown('a healthy record with a new holder start', pre=base + [healthy(int(self.PID), '1')])
        self.assertStaysUnknown('a healthy record with no identity', pre=base + [{'kind': 'observe', 'verb': 'healthy', 'result': {'holders': {'v1': {}}}}])
        # malformed identities are not known: the launch's pid and start are
        # decimal strings, the healthy record's pid an int (or the same string)
        for name, pid, start in (('a pid object', {'n': 1}, self.START), ('a pid list', [1], self.START), ('a pid float', 214699.0, self.START),
                                 ('a pid with a sign', '+214699', self.START), ('a pid 0', '0', self.START), ('a pid with spaces', ' 214699', self.START),
                                 ('a start int', self.PID, 1620365), ('a start not decimal', self.PID, '0x18b9cd'), ('a start object', self.PID, {'s': 1})):
            self.assertStaysUnknown('a launch with %s' % name, pre=[self.attach('a'), self.done('a', pid=pid, start=start)])
        self.assertStaysUnknown('a unit restart with a malformed new pid', pre=base + [unit(build=V100, new_pid='p300')])
        self.assertStaysUnknown('a healthy record with a malformed pid', pre=base + [healthy('214699x', self.START)])
        self.assertExplained(pre=base + [healthy(self.PID, self.START)])   # the pid as a decimal string there too
        self.assertExplained(pre=base + [healthy(int(self.PID), self.START)])   # the same process (pid an int there)

    def test_red_a_missing_head_field_is_not_equal(self):
        # Review P1-3: every compared field must be present, of its type, on
        # both sides; two missing ones are missing evidence, not equal.
        for field in ('epoch', 'holder', 'state'):
            for sides in ('both', 'earlier', 'later'):
                def edit(b, a, field=field, sides=sides):
                    for r in {'both': (b, a), 'earlier': (b,), 'later': (a,)}[sides]:
                        r['head'].pop(field)
                self.assertStaysUnknown('HEAD %s removed (%s)' % (field, sides), edit=edit)
            for bad in (None, 'x' if field == 'epoch' else 1, True):
                self.assertStaysUnknown('HEAD %s %r on both' % (field, bad), edit=lambda b, a, f=field, v=bad: (b['head'].update({f: v}), a['head'].update({f: v})))
        self.assertStaysUnknown('HEAD holder empty on both', edit=lambda b, a: (b['head'].update(holder=''), a['head'].update(holder='')))
        for key in ('claim_id', 'activity', 'position', 'current', 'snapshots'):
            self.assertStaysUnknown('head_diag %s removed on both' % key, edit=lambda b, a, k=key: (b['head_diag'].pop(k), a['head_diag'].pop(k)))
        self.assertStaysUnknown('position null on both', edit=lambda b, a: (b['head_diag'].update(position=None), a['head_diag'].update(position=None)))
        self.assertStaysUnknown('activity without its kind', edit=lambda b, a: (b['head_diag'].update(activity={}), a['head_diag'].update(activity={})))
        self.assertStaysUnknown('a current root of the wrong shape', edit=lambda b, a: (b['head_diag'].update(current={'Hash': [1]}), a['head_diag'].update(current={'Hash': [1]})))
        for key in ('Root', 'Position', 'Meta', 'Dependents'):
            self.assertStaysUnknown('snapshot %s removed on both' % key,
                                    edit=lambda b, a, k=key: (b['head_diag']['snapshots']['pre'].pop(k), a['head_diag']['snapshots']['pre'].pop(k)))
        self.assertStaysUnknown('a snapshot recorded as null on both',
                                edit=lambda b, a: (b['head_diag']['snapshots'].update(pre=None), a['head_diag']['snapshots'].update(pre=None)))
        self.assertStaysUnknown('the snapshot names not head_diag\'s', edit=lambda b, a: (b.update(snapshots=[]), a.update(snapshots=[])))
        # green: a volume with no image yet and no snapshot is recorded whole
        self.assertExplained(edit=lambda b, a: [r['head_diag'].update(current=None, snapshots=None) or r.update(snapshots=[]) for r in (b, a)])

    # A dependent as the real run recorded one (v1.0.0 layout/head.go:38-42).
    DEPENDENT = {'Target': 'v3', 'TargetID': [44, 208, 112, 189, 197, 234, 186, 109, 200, 160, 211, 186, 152, 186, 218, 154],
                 'Root': {'Hash': [79, 124, 61, 115, 173, 71, 240, 191, 143, 46, 174, 189, 167, 154, 43, 20,
                                   64, 87, 119, 115, 71, 111, 140, 243, 11, 151, 221, 212, 101, 79, 15, 47]}}

    def test_red_an_incomplete_nested_snapshot_field_is_not_equal(self):
        # Review P2: SnapshotMeta (CreatedNs, Class, ExpiresNs, Labels) and
        # Dependent (Target, TargetID, Root) have no omitempty at v1.0.0
        # (layout/head.go:82-87, :38-42): each nested key is required with
        # its decoded type, per side and on both sides.
        def sides(fn):
            return {'both': lambda b, a: (fn(b), fn(a)), 'earlier': lambda b, a: fn(b), 'later': lambda b, a: fn(a)}

        def snap(r):
            return r['head_diag']['snapshots']['pre']
        for key in ('CreatedNs', 'Class', 'ExpiresNs', 'Labels'):
            for side, edit in sides(lambda r, k=key: snap(r)['Meta'].pop(k)).items():
                self.assertStaysUnknown('Meta %s removed (%s)' % (key, side), edit=edit)
        for name, bad in (('Meta {}', {}), ('CreatedNs a string', {'CreatedNs': '1', 'Class': '', 'ExpiresNs': 0, 'Labels': None}),
                          ('Class null', {'CreatedNs': 1, 'Class': None, 'ExpiresNs': 0, 'Labels': None}),
                          ('ExpiresNs a float', {'CreatedNs': 1, 'Class': '', 'ExpiresNs': 0.5, 'Labels': None}),
                          ('Labels a list', {'CreatedNs': 1, 'Class': '', 'ExpiresNs': 0, 'Labels': []}),
                          ('Labels of a number', {'CreatedNs': 1, 'Class': '', 'ExpiresNs': 0, 'Labels': {'a': 1}}),
                          ('an unknown Meta key', {'CreatedNs': 1, 'Class': '', 'ExpiresNs': 0, 'Labels': None, 'X': 1})):
            self.assertStaysUnknown('Meta: %s on both' % name, edit=sides(lambda r, m=bad: snap(r).update(Meta=dict(m)))['both'])
        dep = self.DEPENDENT
        for key in ('Target', 'TargetID', 'Root'):
            short = {k: v for k, v in dep.items() if k != key}
            for side, edit in sides(lambda r, d=short: snap(r).update(Dependents=[dict(d)])).items():
                self.assertStaysUnknown('a dependent without %s (%s)' % (key, side), edit=edit)
        for name, bad in (('[{}]', [{}]), ('Target empty', [dict(dep, Target='')]), ('TargetID 15 bytes', [dict(dep, TargetID=dep['TargetID'][:15])]),
                          ('TargetID a string', [dict(dep, TargetID='2cd070bd')]), ('Root of 31 bytes', [dict(dep, Root={'Hash': dep['Root']['Hash'][:31]})]),
                          ('a dependent null', [None]), ('Dependents an object', {'v3': dep})):
            self.assertStaysUnknown('Dependents %s on both' % name, edit=sides(lambda r, d=bad: snap(r).update(Dependents=copy.deepcopy(d)))['both'])
        self.assertStaysUnknown('a snapshot with an unknown key on both', edit=sides(lambda r: snap(r).update(X=1))['both'])
        self.assertStaysUnknown('a root with an unknown key on both', edit=sides(lambda r: r['head_diag']['current'].update(X=1))['both'])
        # greens: Labels null or of strings, Dependents null, [] or whole,
        # Class empty (the fixture's), the idle session omitted (omitempty)
        self.assertExplained(edit=sides(lambda r: snap(r)['Meta'].update(Labels={'k': 'v'}))['both'])
        self.assertExplained(edit=sides(lambda r: snap(r).update(Dependents=[]))['both'])
        self.assertExplained(edit=sides(lambda r: snap(r).update(Dependents=[copy.deepcopy(self.DEPENDENT)]))['both'])
        self.assertExplained(edit=sides(lambda r: r['head_diag'].update(activity={'kind': 'idle'}))['both'])

    def test_the_row_is_data_and_a_bad_row_does_not_load(self):
        checks = json.loads((Path(hc.__file__).resolve().parent.parent / 'packs' / 'v3block' / 'product' / 'checks.json').read_text(encoding='utf-8'))
        row = checks['observation']['cleaning_pass']
        self.assertEqual(([b['build'] for b in row['builds']], [b['release'] for b in row['builds']], row['removes_prefix']), ([V100], ['v1.0.0'], 'pool/'))
        for cite in ('layout_remote.go:625-672', 'layout/head.go:519-537', 'clean_b.go:28-65', 'provider.go:393-402'):
            self.assertIn(cite, json.dumps(row))
        for seed in (lambda r: r.pop('not_judged'), lambda r: r.update(extra='x'), lambda r: r.update(builds=[]),
                     lambda r: r['builds'][0].update(build='v1.0.0'), lambda r: r['builds'].append(dict(r['builds'][0])),
                     lambda r: r['builds'][0].pop('cite'), lambda r: r.update(removes_prefix='pool'), lambda r: r.update(removes_prefix='/'),
                     lambda r: r.update(pass_cite='')):
            bad = copy.deepcopy(checks)
            seed(bad['observation']['cleaning_pass'])
            with self.assertRaises(ValueError):
                pb.bind(bad)
        pb.bind(checks)



# A refused snapshot operation's retained receipt: the product admits a
# snapshot operation (create or delete) under a new operation id as one index
# slot and one receipt operations/<volume id>-0000000000000001/op-<16 hex>,
# the sequence after the highest one (the first one also creates the
# directory's INDEX), and keeps a refused one for replay. The volume's
# directory in the test observations is v1-0123abcd, so its id begins 0123abcd.
OPDIR = 'operations/0123abcd' + 'e' * 24 + '-0000000000000001'
OPINDEX = OPDIR + '/INDEX'


def op(n):
    return OPDIR + '/op-%016x' % n


OP1, OP2, OP3 = op(1), op(2), op(3)
SD_REFUSED = ('snapshot_delete', 'v1', {'name': 's1', 'via': 'holder'}, 'refused')


def coded(recs, code='layout_refused'):
    """The refused snapshot operations' completions carry the product's typed code (result.code)."""
    for r in recs:
        if r['kind'] == 'complete' and r.get('verb') in ('snapshot', 'snapshot_delete') and r['outcome'] == 'refused' and 'code' not in r['result']:
            # layout_refused's message names which of its four errors (here the dependents one)
            r['result'] = {'code': code, 'detail': 'layout_refused: layout: a snapshot has dependents' if code == 'layout_refused' else '%s: refused' % code}
    return recs


class C5SnapshotOperationRecords(unittest.TestCase):
    """C5 for a refused snapshot or snapshot_delete: a refusal that admitted a
    new operation id adds exactly one receipt, op-<highest before + 1> (the
    INDEX too only with the first, sequence 1), and removes nothing (at 4096
    receipts: exactly the lowest-sequence one); a same-id retry or a refusal
    before admission changes nothing; a refusal whose admission is not known,
    or a mismatch after a kill (a torn admission), is UNKNOWN; anything else
    FAILs. HEAD unchanged. Any other verb keeps the old rule."""

    def run_c5(self, *steps, code='layout_refused', patch=None):
        recs = coded(history(*(BASE + steps)), code)
        if patch:
            patch(recs)
        return hc.check(dump(recs))['C5']

    def pair(self, before, after, step=SD_REFUSED, **kw):
        return self.run_c5(('obs', 'v1', 9, before, WS), step, ('obs', 'v1', 9, after, WS), **kw)

    def assert_verdict(self, v, want, contains=None):
        self.assertEqual(v['verdict'], want, v)
        if contains:
            self.assertIn(contains, json.dumps(v))

    # (a) a new operation id
    def test_the_run_shape_one_receipt_passes(self):
        self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2]), 'PASS', 'explained: operation records +' + OP2)

    def test_the_first_receipt_with_its_index_passes(self):
        self.assert_verdict(self.pair(FILES, FILES + [OPINDEX, OP1]), 'PASS')

    def test_only_the_full_directory_form_is_a_receipt_of_the_volume(self):
        # the product's directory is <the volume id, 32 lowercase hex>-0000000000000001 (layout.VolumeID is 16
        # bytes, String is hex; snapshot_operation_index.go:64-66): a truncated or oversized id is no receipt of
        # this volume, as the first receipt with its INDEX or beside the volume's own
        self.assertEqual(len('0123abcd' + 'e' * 24), 32)
        for bad in ('0123abcd', '0123abcd' + 'e' * 25, '0123abcd' + 'e' * 56, '0123ABCD' + 'e' * 24):
            d = 'operations/%s-0000000000000001' % bad
            self.assert_verdict(self.pair(FILES, FILES + [d + '/INDEX', d + '/op-0000000000000001']), 'FAIL')
            self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, d + '/op-0000000000000002']), 'FAIL')
        self.assert_verdict(self.pair(FILES, FILES + [OPINDEX, OP1]), 'PASS')   # the full form still passes

    def test_a_refused_snapshot_create_under_a_new_request_passes(self):
        step = ('snapshot', 'v1', {'name': 's9', 'request': 'v1-s9'}, 'refused')
        self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2], step, code='snapshot_limit'), 'PASS')

    def test_two_receipts_for_one_refusal_fail(self):
        self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2, OP3]), 'FAIL', 'a VIOLATION')

    def test_a_wrong_sequence_fails(self):
        self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP3]), 'FAIL', 'want +' + 'op-%016x' % 2)

    def test_the_first_receipt_without_its_index_or_an_index_out_of_turn_fails(self):
        self.assert_verdict(self.pair(FILES, FILES + [OP1]), 'FAIL')
        self.assert_verdict(self.pair(FILES + [OP1], FILES + [OP1, OPINDEX, OP2]), 'FAIL')
        self.assert_verdict(self.pair(FILES, FILES + [OPINDEX]), 'FAIL')

    def test_a_removed_receipt_or_index_fails(self):
        self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP2]), 'FAIL')
        self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OP1, OP2]), 'FAIL')

    def test_two_new_ids_between_one_pair_add_two_consecutive(self):
        self.assert_verdict(self.run_c5(('obs', 'v1', 9, FILES + [OPINDEX, OP1], WS), SD_REFUSED, SD_REFUSED,
                                        ('obs', 'v1', 9, FILES + [OPINDEX, OP1, OP2, OP3], WS)), 'PASS')
        for added in ([OP2, op(4)], [OP3, op(4)], [OP2]):
            self.assert_verdict(self.run_c5(('obs', 'v1', 9, FILES + [OPINDEX, OP1], WS), SD_REFUSED, SD_REFUSED,
                                            ('obs', 'v1', 9, FILES + [OPINDEX, OP1] + added, WS)), 'FAIL', 'a VIOLATION')

    # (b) a same-id retry or a refusal before admission: nothing may change
    def test_a_same_id_retry_adds_nothing(self):
        first = ('snapshot', 'v1', {'name': 's9', 'request': 'v1-s9', 'attempt': 1}, 'refused')
        again = ('snapshot', 'v1', {'name': 's9', 'request': 'v1-s9', 'attempt': 2}, 'refused')
        base = FILES + [OPINDEX, OP1]
        steps = (('obs', 'v1', 9, FILES, WS), first, ('obs', 'v1', 9, base, WS), again)
        self.assert_verdict(self.run_c5(*(steps + (('obs', 'v1', 9, base, WS),)), code='snapshot_limit'), 'PASS')
        # a receipt added beside no admitted new id: a torn admission a retry completed, never a pass
        v = self.run_c5(*(steps + (('obs', 'v1', 9, base + [OP2], WS),)), code='snapshot_limit')
        self.assert_verdict(v, 'UNKNOWN', 'no refused request between them admitted a new operation id')
        self.assertIn('a retry of operation id', json.dumps(v))
        # a removal beside it is still a violation
        self.assert_verdict(self.run_c5(*(steps + (('obs', 'v1', 9, FILES + [OPINDEX, OP2], WS),)), code='snapshot_limit'), 'FAIL', 'a VIOLATION')

    def test_a_refusal_before_admission_adds_nothing(self):
        for code in ('volume_deleting', 'bad_request', 'operation_capacity', 'invalid_name', 'invalid_label', 'invalid_class'):
            # nothing changed: passes (the old rule); a receipt added: UNKNOWN, never a pass; a removal: FAIL
            self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1], code=code), 'PASS')
            v = self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2], code=code)
            self.assert_verdict(v, 'UNKNOWN', 'no refused request between them admitted a new operation id')
            self.assertIn('before admission', json.dumps(v))
            self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX], code=code), 'FAIL', 'a VIOLATION')

    def test_layout_refused_on_a_deleting_volume_is_before_admission(self):
        def deleting(recs):
            for r in recs:
                if r['kind'] == 'observe' and r.get('volume') == 'v1':
                    r['result']['head']['state'] = 'deleting'
        v = self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2], patch=deleting)
        self.assert_verdict(v, 'UNKNOWN', 'no refused request between them admitted a new operation id')
        self.assertIn('with HEAD deleting', json.dumps(v))

    # unknown, never a pass
    def test_a_refusal_whose_admission_is_not_known_is_unknown(self):
        self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2], code='conflict'), 'UNKNOWN', 'whether it was admitted is not known')

    def test_a_mismatch_after_a_kill_is_unknown(self):
        kill = ('kill', '', {'process': 'blockvolume:0', 'pid': 42, 'signal': 'KILL'}, 'ok')
        v = self.run_c5(kill, ('obs', 'v1', 9, FILES + [OPINDEX, OP1], WS), SD_REFUSED, ('obs', 'v1', 9, FILES + [OPINDEX, OP1, OP3], WS))
        self.assert_verdict(v, 'UNKNOWN', 'may have torn an admission')

    # (c) anything else
    def test_a_receipt_with_any_other_change_fails(self):
        for extra in ('pool/0/1-y', 'seg/1-z', 'root/' + '3' * 64, 'RETENTION'):
            v = self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2, extra])
            self.assert_verdict(v, 'FAIL', 'its files changed')

    def test_a_receipt_with_a_head_change_fails(self):
        self.assert_verdict(self.run_c5(('obs', 'v1', 9, FILES + [OPINDEX, OP1], WS), SD_REFUSED, ('obs', 'v1', 10, FILES + [OPINDEX, OP1, OP2], WS)), 'FAIL')

        def moved(recs):
            recs[-2]['result']['head']['state'] = 'deleting'
        self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2], patch=moved), 'FAIL', 'its head changed')

    def test_a_receipt_of_another_volume_or_a_wrong_name_fails(self):
        other = 'operations/feedbeef' + 'e' * 24 + '-0000000000000001/op-0000000000000002'
        for added in (other, OPDIR + '/op-2', OPDIR + '/op-000000000000000g', 'operations/0123abcd' + 'e' * 24 + '-0000000000000002/op-0000000000000002',
                      OPDIR + '/sub/op-0000000000000002', OPDIR + '/INDEX.tmp'):
            self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, added]), 'FAIL')

    def test_a_receipt_of_another_incarnation_with_the_same_prefix_fails(self):
        # the volume's receipts are under 0123abcd + 24 e's; a receipt under 0123abcd + 24 f's (the same
        # display prefix, another full id) is not the volume's
        foreign = 'operations/0123abcd' + 'f' * 24 + '-0000000000000001'
        v = self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, foreign + '/op-0000000000000002'])
        self.assert_verdict(v, 'FAIL', 'another full id')
        v = self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, foreign + '/INDEX', foreign + '/op-0000000000000001'])
        self.assert_verdict(v, 'FAIL', 'another full id')

    def test_two_directories_with_the_volumes_prefix_before_cannot_establish_the_owner(self):
        foreign = 'operations/0123abcd' + 'f' * 24 + '-0000000000000001'
        v = self.pair(FILES + [OPINDEX, OP1, foreign + '/INDEX'], FILES + [OPINDEX, OP1, foreign + '/INDEX', OP2])
        self.assert_verdict(v, 'UNKNOWN', 'ownership')

    def test_no_directory_listing_leaves_the_owner_unknown(self):
        nodirs = dict(WS, dirs=None)
        del nodirs['dirs']
        v = self.run_c5(('obs', 'v1', 9, FILES + [OPINDEX, OP1], nodirs), SD_REFUSED, ('obs', 'v1', 9, FILES + [OPINDEX, OP1, OP2], nodirs))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_other_verbs_keep_the_old_rule(self):
        for verb in ('write', 'delete', 'cut', 'restore'):
            v = self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2], (verb, 'v1', NEG, 'refused'))
            self.assert_verdict(v, 'FAIL', 'its files changed')

    def test_refused_effect_keeps_the_old_rule(self):
        def effect(recs):
            for r in recs:
                if r['kind'] == 'complete' and r.get('verb') == 'snapshot_delete':
                    r['outcome'] = 'refused_effect'
                    r['result'] = {'code': 'layout_refused', 'effect': {'part': 'snapshots', 'to': 'listed', 'cite': 'docs/x.md:1'}}
        self.assertNotEqual(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2], patch=effect)['verdict'], 'PASS')


class C5SnapshotOperationRecordsReview(unittest.TestCase):
    """The review's gaps: an admitted operation whose answer is not a
    definite refusal or success overlapping the two observations, or a
    refusal invoked before the earlier one, makes a mismatch UNKNOWN (its
    receipt may be anywhere); a same-id retry wrote nothing only after an
    admitted earlier invocation of that id; layout_refused counts as a new
    admission only when its message names dependents; not_found on a live
    HEAD is admitted; at 4096 receipts the product retires the oldest
    terminal slot, which the listing cannot show: UNKNOWN."""

    run_c5 = C5SnapshotOperationRecords.run_c5
    pair = C5SnapshotOperationRecords.pair
    assert_verdict = C5SnapshotOperationRecords.assert_verdict

    def shuffled(self, steps, move):
        """The history of steps with records moved: move(recs) returns them reordered; renumbered after."""
        recs = renumbered(move(coded(history(*(BASE + steps)))[:-1]))   # without the builder's end record
        for r in recs:   # the clock follows the new order
            r['mono_ns'] = r['seq']
            if 'from_mono_ns' in r:
                r['from_mono_ns'] = r['seq'] - 1
        return hc.check(dump(recs))['C5']

    def test_an_admitted_operation_with_a_lost_answer_makes_a_mismatch_unknown(self):
        # a snapshot whose answer was lost (unknown: a timeout) before the earlier observation: its
        # admission may still write its receipt after that observation
        snap = ('snapshot', 'v1', {'name': 's8', 'request': 'v1-s8'}, 'unknown')
        mismatch = (snap, ('obs', 'v1', 9, FILES + [OPINDEX, OP1], WS), SD_REFUSED, ('obs', 'v1', 9, FILES + [OPINDEX, OP1, OP2, OP3], WS))
        self.assert_verdict(self.run_c5(*mismatch), 'UNKNOWN', 'answered neither refused nor ok')
        # equal count, wrong owner: op-2 may be the lost snapshot's delayed receipt and the refusal's op-3
        # missing; the count fits but nothing binds op-2 to the refusal: UNKNOWN, never a pass
        fit = (snap, ('obs', 'v1', 9, FILES + [OPINDEX, OP1], WS), SD_REFUSED, ('obs', 'v1', 9, FILES + [OPINDEX, OP1, OP2], WS))
        self.assert_verdict(self.run_c5(*fit), 'UNKNOWN', 'answered neither refused nor ok')
        # without it, the same mismatch is a violation
        self.assert_verdict(self.run_c5(*mismatch[1:]), 'FAIL', 'a VIOLATION')

    def test_an_operation_in_flight_across_the_pair_is_not_judged(self):
        # still open while the refusal runs: the history overlaps, C5 judges none of it (never a pass)
        snap = ('snapshot', 'v1', {'name': 's8', 'request': 'v1-s8'}, 'unknown')
        steps = (snap, ('obs', 'v1', 9, FILES + [OPINDEX, OP1], WS), SD_REFUSED, ('obs', 'v1', 9, FILES + [OPINDEX, OP1, OP2], WS))
        v = self.shuffled(steps, lambda recs: [r for r in recs if not (r['kind'] == 'complete' and r.get('verb') == 'snapshot')])
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_a_refusal_invoked_before_the_earlier_observation_makes_a_mismatch_unknown(self):
        # an earlier refused delete invoked before the observation and answered after it: its receipt
        # (op-2) is already listed there, so the later refusal's pair sees one receipt for two refusals
        steps = (SD_REFUSED, ('obs', 'v1', 9, FILES + [OPINDEX, OP1, OP2], WS), SD_REFUSED, ('obs', 'v1', 9, FILES + [OPINDEX, OP1, OP2, OP3], WS))

        def straddle(recs):   # the first delete's completion after the observation
            c = next(r for r in recs if r['kind'] == 'complete' and r.get('verb') == 'snapshot_delete')
            rest = [r for r in recs if r is not c]
            i = rest.index(next(r for r in rest if r['kind'] == 'observe' and r.get('volume') == 'v1'))
            return rest[:i + 1] + [c] + rest[i + 1:]
        self.assert_verdict(self.shuffled(steps, straddle), 'UNKNOWN', 'invoked before the earlier observation')

    def test_a_same_id_retry_wrote_nothing_only_after_an_admitted_earlier_invocation(self):
        first = ('snapshot', 'v1', {'name': 's9', 'request': 'v1-s9', 'attempt': 1}, 'refused')
        again = ('snapshot', 'v1', {'name': 's9', 'request': 'v1-s9', 'attempt': 2}, 'refused')
        base = FILES + [OPINDEX, OP1]
        steps = (('obs', 'v1', 9, base, WS), first, ('obs', 'v1', 9, base, WS), again, ('obs', 'v1', 9, base + [OP2], WS))
        # the first refused before admission (no capacity): the retry may be the first admission, not known
        def first_capacity(recs):
            c = next(r for r in recs if r['kind'] == 'complete' and r.get('verb') == 'snapshot')
            c['result'] = {'code': 'operation_capacity', 'detail': 'operation_capacity: operation records full: 4096 pending'}
            return recs
        v = self.shuffled(steps, first_capacity)
        self.assert_verdict(v, 'UNKNOWN', 'not shown admitted')
        # the first admitted (snapshot_limit after admission): the retry wrote nothing; a receipt is the torn-admission case
        self.assert_verdict(self.run_c5(*steps, code='snapshot_limit'), 'UNKNOWN', 'no refused request between them admitted a new operation id')

    def test_layout_refused_is_admitted_only_when_its_message_names_dependents(self):
        for detail in ('layout_refused: layout: detached; a new grant is needed', 'layout_refused: layout: volume id does not match the reference',
                       'layout_refused: refused'):
            def other(recs, detail=detail):
                for r in recs:
                    if r['kind'] == 'complete' and r.get('verb') == 'snapshot_delete':
                        r['result'] = {'code': 'layout_refused', 'detail': detail}
            v = self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2], patch=other)
            self.assert_verdict(v, 'UNKNOWN', 'whether it was admitted is not known')
        self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2]), 'PASS')   # dependents

    def test_not_found_on_a_live_head_is_admitted(self):
        self.assert_verdict(self.pair(FILES + [OPINDEX, OP1], FILES + [OPINDEX, OP1, OP2], code='not_found'), 'PASS')
        inv = {'seq': 5, 'verb': 'snapshot_delete', 'volume': 'v1', 'args': {'name': 's1'}}
        comp = {'outcome': 'refused', 'result': {'code': 'not_found', 'detail': 'not_found: layout: HEAD absent'}}
        self.assertEqual(pb._admission([], inv, comp, 'unreadable')[0], 'none')
        self.assertEqual(pb._admission([], inv, comp, {'gen': 3, 'epoch': 1, 'holder': 'a/r1', 'state': ''})[0], 'new')

    def test_a_request_id_on_a_snapshot_delete_is_its_operation_id(self):
        self.assertEqual(pb._operation_id([], {'verb': 'snapshot_delete', 'args': {'name': 's1', 'request': 'r-7'}}), 'r-7')
        self.assertIsNone(pb._operation_id([], {'verb': 'snapshot_delete', 'args': {'name': 's1', 'via': 'holder'}}))
        self.assertEqual(pb._operation_id([], {'verb': 'snapshot', 'args': {'name': 's1', 'request': 'v1-s1'}}), 'v1-s1')

    def test_at_capacity_it_is_unknown(self):
        full = FILES + [OPINDEX] + [op(n) for n in range(1, 4097)]
        for after in ([x for x in full if x != op(1)] + [op(4097)], [x for x in full if x != op(2)] + [op(4097)], full + [op(4097)]):
            self.assert_verdict(self.pair(full, after), 'UNKNOWN', 'oldest terminal slot')
        below = FILES + [OPINDEX] + [op(n) for n in range(1, 4096)]
        self.assert_verdict(self.pair(below, [x for x in below if x != op(1)] + [op(4096)]), 'FAIL')   # below capacity: nothing retires
        self.assert_verdict(self.pair(below, below + [op(4096)]), 'PASS')


class SnapshotDeletePlacement(unittest.TestCase):
    """An unknown snapshot_delete (e.g. layout_busy: another transaction is
    open, after the holder's bounded resume) is placed by HEAD's snapshot
    names after it against the observation before it: its name gone, it
    took effect; still there, it did not; another name lost, a third state;
    its name absent before it or the names not recorded, not placed. Never
    'unruled'."""

    BUSY = ('snapshot_delete', 'v1', {'name': 's1', 'via': 'holder'}, 'unknown', {'detail': 'layout_busy: layout: another transaction is open'})

    def check(self, before, after):
        steps = [('obs', 'v1', dict(live(), snapshots=before)), self.BUSY]
        if after is not None:
            steps.append(('obs', 'v1', dict(live(), snapshots=after)))
        return hc.check(dump(m2(*steps)))

    def text(self, v):
        return ' '.join(v['C0']['findings'] + v['C6']['findings'])

    def test_still_listed_did_not(self):
        v = self.check(['s0', 's1'], ['s0', 's1'])
        self.assertNotIn('unruled', self.text(v))
        self.assertEqual(v['C6']['verdict'], 'PASS', v['C6'])
        self.assertIn('snapshot_delete v1 placed did not', self.text(v))

    def test_ok_snapshot_requires_a_new_baseline_to_place_the_next_delete(self):
        before = ('obs', 'v1', dict(live(), snapshots=['s0']))
        create = ('snapshot', 'v1', {'name': 's1'}, 'ok', {})
        after = ('obs', 'v1', dict(live(), snapshots=['s0', 's1']))
        stale = hc.check(dump(m2(before, create, self.BUSY, after)))
        self.assertEqual(stale['C6']['verdict'], 'FAIL', stale['C6'])
        self.assertTrue(any('unknown not resolved' in finding and 'snapshot_delete v1' in finding
                            and 'no clean observation of v1 before it' in finding
                            for finding in stale['C6']['findings']), stale['C6'])
        current = hc.check(dump(m2(before, create, after, self.BUSY, after)))
        self.assertEqual(current['C6']['verdict'], 'PASS', current['C6'])
        self.assertIn('snapshot_delete v1 placed did not', self.text(current))

    def test_c6_leaves_an_overlapping_churn_delete_unknown(self):
        before = ('obs', 'v1', dict(live(), snapshots=['churn-2x-1']))
        create = ('snapshot', 'v1', {'name': 'churn-2x-2'}, 'ok', {})
        delete = ('snapshot_delete', 'v1', {'name': 'churn-2x-1', 'via': 'holder'},
                  'unknown', {'code': 'layout_busy'})
        after = ('obs', 'v1', dict(live(), snapshots=['churn-2x-1', 'churn-2x-2']))
        before, create_inv, create_end, del_inv, del_end, after, end = m2(before, create, delete, after)
        history = renumber([before, create_inv, del_inv, create_end, del_end, after, end])
        for r in history:
            r['mono_ns'] = r['seq']
        result = hc.check(dump(history))['C6']
        self.assertEqual(result['verdict'], 'UNKNOWN', result)
        self.assertEqual(result['judged'], 0, result)
        self.assertTrue(any('operations overlap on v1' in f for f in result['findings']), result)

    def test_gone_without_retention_evidence_is_not_resolved(self):
        # the automatic-retention twin: the same names before and after whether this request took effect
        # or the holder's retention retired s1; nothing recorded excludes retention: not resolved
        v = self.check(['s0', 's1'], ['s0'])
        self.assertNotEqual(v['C6']['verdict'], 'PASS', v['C6'])
        self.assertIn('retention', self.text(v))
        self.assertNotIn('placed took effect', self.text(v))

    def evidenced(self, cls, retention=False):
        diag = {'snapshots': {'s0': {'Meta': {'Class': '', 'ExpiresNs': 0}}, 's1': {'Meta': {'Class': cls, 'ExpiresNs': 0}}}}
        files = ['HEAD', 'VOLUME'] + (['RETENTION'] if retention else [])
        before = dict(live(files), snapshots=['s0', 's1'], head_diag=diag)
        after = dict(live(files), snapshots=['s0'])
        return hc.check(dump(m2(('obs', 'v1', before), self.BUSY, ('obs', 'v1', after))))

    def test_gone_with_retention_excluded_took_effect(self):
        # the default policy (no RETENTION entry in either listing) keeps every non-scheduled snapshot of a
        # HEAD that holds at most 10: s1 (class '') cannot have been retired by retention
        v = self.evidenced('')
        self.assertEqual(v['C6']['verdict'], 'PASS', v['C6'])
        self.assertIn('snapshot_delete v1 placed took effect', self.text(v))

    def test_gone_with_retention_possible_is_not_resolved(self):
        for cls, retention in (('scheduled', False), ('', True)):
            v = self.evidenced(cls, retention)
            self.assertNotEqual(v['C6']['verdict'], 'PASS', (cls, retention, v['C6']))
            self.assertNotIn('placed took effect', self.text(v))

    def test_the_fault_run_record_shape(self):
        # head_diag.snapshots.<name> exactly as the fault runs record it: Meta.Class '' (manual, not
        # scheduled), Meta.ExpiresNs 0 (no expiry): retention excluded, the delete took effect. A nonzero
        # ExpiresNs (an expiry, which may be past) does not exclude retention: not resolved.
        def rec(expires):
            return {'Dependents': None, 'Gen': 4, 'ManifestBytes': 104,
                    'Meta': {'Class': '', 'CreatedNs': 1796065600000000000, 'ExpiresNs': expires, 'Labels': None,
                             'Operation': {'ID': 'v1-s1', 'Instance': 'ab' * 16, 'Sequence': 1}}}
        for expires, placed in ((0, True), (1796065700000000000, False)):
            diag = {'snapshots': {'s0': rec(0), 's1': rec(expires)}}
            before = dict(live(), snapshots=['s0', 's1'], head_diag=diag)
            v = hc.check(dump(m2(('obs', 'v1', before), self.BUSY, ('obs', 'v1', dict(live(), snapshots=['s0'])))))
            if placed:
                self.assertEqual(v['C6']['verdict'], 'PASS', v['C6'])
                self.assertIn('snapshot_delete v1 placed took effect', self.text(v))
            else:
                self.assertNotEqual(v['C6']['verdict'], 'PASS', v['C6'])
                self.assertNotIn('placed took effect', self.text(v))
                self.assertIn('expiry', self.text(v))

    def test_another_name_lost_is_a_third_state(self):
        v = self.check(['s0', 's1'], [])
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertIn('third state', self.text(v))

    def test_absent_before_or_unrecorded_is_not_placed(self):
        for before, after in ((['s0'], ['s0']), (None, ['s0', 's1']), (['s0', 's1'], None)):
            steps = [('obs', 'v1', dict(live(), **({} if before is None else {'snapshots': before}))), self.BUSY,
                     ('obs', 'v1', dict(live(), **({} if after is None else {'snapshots': after})))]
            v = hc.check(dump(m2(*steps)))
            self.assertNotEqual(v['C6']['verdict'], 'PASS', (before, after, v['C6']))
            self.assertIn('not resolved', self.text(v), (before, after))
            self.assertNotIn('unruled', self.text(v))

    def test_no_observation_after_it_is_not_resolved(self):
        v = self.check(['s0', 's1'], None)
        self.assertIn('not resolved', self.text(v))
        self.assertNotIn('unruled', self.text(v))


def holder_rec(passes=2, clean=9, commit=2, session=3, retire=0, at=1796351778325229335, running=False, proc='b7b191da68a269d2'):
    """The holder part of an observation as the fault runs record it (the holder's GET /status/durable:
    ProcessID, HeadWrites and UnknownOutcome by cause, the maintenance status passes_ok, last_pass and
    running)."""
    writes = {'claim': 1, 'clean-begin': clean, 'clean-end': clean, 'commit': commit, 'session-begin': session}
    if retire:
        writes['snapshot-retire'] = retire
    return {'process_id': proc, 'head_writes': writes, 'unknown_outcome': {}, 'passes_ok': passes,
            'last_pass': {'atNs': at, 'error': '', 'processed': 20}, 'running': {'inProgress': running, 'currentStartNs': 1 if running else 0}}


def bg_obs(pre, post, cut_seq=3, snaps=(), classes=None):
    """An observation's extra parts: the holder's counters read before HEAD (holder_pre) and after it
    (holder), chunk_stats.CutSeq, HEAD's snapshot names and head_diag's classes."""
    ws = {'workspace': {'exit': 0, 'text': ws_text()}, 'dirs': ['v1-0123abcd'], 'snapshots': list(snaps),
          'holder_pre': pre, 'holder': post, 'chunk_stats': {'CutSeq': cut_seq}}
    if classes is not None:
        ws['head_diag'] = {'snapshots': {n: {'Meta': {'Class': c, 'ExpiresNs': 0}} for n, c in classes.items()}}
    return ws


class BaselineBackground(unittest.TestCase):
    """C5's baseline rule: two observations of a volume with no runner operation on it between them whose
    HEAD changed stay an UNKNOWN finding. The finding names what the observations prove (the holder's
    maintenance, a holder cut, a scheduled snapshot; its counted HEAD writes, inner and outer) but never
    credits the change to the holder: the holder applies a HEAD write before it counts its acknowledgement,
    so a counter cannot place a write on either side of a HEAD read, a stable read included, and neither
    the HEAD nor the observation records which writer made a generation (no publication-bound evidence).
    A change is credited only by such evidence; the product records none today."""

    def c5(self, first, second, gen=(20, 28), files=(FILES, FILES)):
        # a refused write on v1 judged unchanged, then the baseline pair under test
        steps = (('obs', 'v1', gen[0], files[0], first), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', gen[0], files[0], first),
                 ('obs', 'v1', gen[1], files[1], second))
        return hc.check(dump(history(*(BASE + steps))))['C5']

    def not_credited(self, v, *words):
        """UNKNOWN, the finding naming the proven actor, its one stable cause phrase."""
        self.unknown(v, 'not bound: the product does not bind a HEAD generation to its writer', *words)

    def unknown(self, v, *words):
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('changed with no operation on it', v['findings'][0])
        for w in words:
            self.assertIn(w, v['findings'][0])

    def test_the_fault_run_shape_is_not_credited_by_the_outer_bracket(self):
        # run-3, v07, observations 864 and 866: HEAD 20 -> 28; a pass ended inside 864's reading (its
        # counters read before HEAD: passes 1, clean 5/5; after: passes 2, clean 9/9); 866 reads 2, 9/9 both
        # times. Coverage is counted on the inner bracket (864's read after its HEAD to 866's read before its
        # HEAD): 0 writes for a rise of 8. The outer count (8) cannot tell the pass's writes that landed
        # after 864's HEAD read from ones before it with a foreign write in their place: UNKNOWN, both counts.
        before = bg_obs(holder_rec(passes=1, clean=5, at=1796351755731564143), holder_rec())
        after = bg_obs(holder_rec(), holder_rec())
        self.unknown(self.c5(before, after), 'inner', '0 HEAD write(s)', 'outer', '8 HEAD write(s)')

    def test_a_stable_earlier_read_is_no_publication_boundary(self):
        # The earlier observation's HEAD read was stable (head_read: its counters read before HEAD equal
        # to a read right after it): no write was COUNTED across the HEAD read, but one applied before it
        # may be counted later (the holder applies a HEAD write before it counts its acknowledgement), so
        # a stable read is no publication boundary: the pass is named, not credited.
        before = bg_obs(holder_rec(passes=1, clean=5, at=1796351755731564143), holder_rec())
        after = bg_obs(holder_rec(), holder_rec())
        for head_read in ({'attempts': 1}, {'attempts': 2}, {'attempts': 3, 'unstable': True}, None):
            b = dict(before)
            if head_read is not None:
                b['head_read'] = head_read
            v = self.c5(b, after)
            # stable or not: counters agreeing around a HEAD read do not show a write applied before it
            # whose acknowledgement came later, so nothing is credited. Stable: the pass is covered and
            # the only cause is the binding; otherwise the inner bracket does not even cover the rise.
            if head_read is not None and not head_read.get('unstable'):
                self.not_credited(v, 'maintenance')
            else:
                self.unknown(v, 'not covered', 'maintenance')

    def test_a_pass_inside_the_inner_bracket_is_not_credited(self):
        # the same pass with its writes between 864's read after HEAD and 866's read before it
        before = bg_obs(holder_rec(passes=1, clean=5, at=1796351755731564143), holder_rec(passes=1, clean=5, at=1796351755731564143))
        after = bg_obs(holder_rec(), holder_rec())
        self.not_credited(self.c5(before, after), 'maintenance', 'clean-begin +4', 'clean-end +4')

    def test_a_foreign_write_hidden_in_the_outer_slack_is_unknown(self):
        # 4 holder writes counted across the earlier observation's own reading (before its HEAD read for all
        # the outer bracket knows), 4 inside the inner bracket, a rise of 8: 4 may be another writer's
        before = bg_obs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=7))
        after = bg_obs(holder_rec(passes=2, clean=9), holder_rec(passes=2, clean=9))
        self.unknown(self.c5(before, after), 'inner', '4 HEAD write(s)')

    def test_a_missing_inner_read_is_unknown(self):
        before = bg_obs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5))
        after = bg_obs(None, holder_rec())
        self.unknown(self.c5(before, after), 'covered at least')

    def test_an_in_flight_boundary_write_is_not_credited(self):
        # inner: clean-begin +1, clean-end +1 (2 writes), a pass proven
        before = bg_obs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5))
        after = bg_obs(holder_rec(passes=2, clean=6), holder_rec(passes=2, clean=6))
        self.not_credited(self.c5(before, after, gen=(20, 23)), 'maintenance')   # rise 3 = inner + 1
        self.unknown(self.c5(before, after, gen=(20, 24)), 'inner', '2 HEAD write(s)')   # rise 4 = inner + 2

    def test_a_pass_in_progress_across_the_pair_is_not_credited(self):
        before = bg_obs(holder_rec(passes=2, clean=9), holder_rec(passes=2, clean=9))
        after = bg_obs(holder_rec(passes=2, clean=13, running=True), holder_rec(passes=2, clean=13, running=True))
        self.not_credited(self.c5(before, after), 'maintenance')

    def test_a_holder_cut_is_not_credited(self):
        before = bg_obs(holder_rec(), holder_rec(), cut_seq=3)
        after = bg_obs(holder_rec(commit=3, session=4), holder_rec(commit=3, session=4), cut_seq=4)
        self.not_credited(self.c5(before, after, gen=(20, 22)), 'holder cut', 'CutSeq 3 -> 4')

    def test_a_scheduled_snapshot_is_not_credited(self):
        before = bg_obs(holder_rec(), holder_rec(), snaps=['s1'], classes={'s1': ''})
        after = bg_obs(holder_rec(commit=3, session=4), holder_rec(commit=3, session=4), snaps=['s1', 'sched-1'],
                       classes={'s1': '', 'sched-1': 'scheduled'})
        self.not_credited(self.c5(before, after, gen=(20, 22)), 'scheduled snapshot', 'sched-1')

    def test_nothing_proven_stays_unknown(self):
        same = bg_obs(holder_rec(), holder_rec())
        self.unknown(self.c5(same, same), 'no background actor proven')

    def test_an_attribution_that_does_not_cover_the_change_stays_unknown(self):
        # a pass ran (passes +1) but the holder counted 2 HEAD writes for a rise of 8
        before = bg_obs(holder_rec(passes=1, clean=8), holder_rec(passes=1, clean=8))
        after = bg_obs(holder_rec(passes=2, clean=9), holder_rec(passes=2, clean=9))
        self.unknown(self.c5(before, after), 'not covered')
        # a cut proven, the rise not counted at all
        before = bg_obs(holder_rec(), holder_rec(), cut_seq=3)
        after = bg_obs(holder_rec(), holder_rec(), cut_seq=4)
        self.unknown(self.c5(before, after), 'not covered')

    def test_another_process_or_no_counters_stays_unknown(self):
        before = bg_obs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5))
        after = bg_obs(holder_rec(proc='other'), holder_rec(proc='other'))
        self.unknown(self.c5(before, after), 'another holder process')
        bare = {'workspace': {'exit': 0, 'text': ws_text()}, 'dirs': ['v1-0123abcd'], 'snapshots': []}
        self.unknown(self.c5(bare, bare), 'not recorded')

    def test_an_epoch_holder_or_state_change_stays_unknown(self):
        before = bg_obs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5))
        after = bg_obs(holder_rec(), holder_rec())
        recs = history(*(BASE + (('obs', 'v1', 20, FILES, before), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 20, FILES, before),
                                 ('obs', 'v1', 28, FILES, after))))
        recs[-2]['result']['head']['epoch'] = 2
        v = hc.check(dump(recs))['C5']
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('epoch, holder or state', v['findings'][0])

    def test_unknown_outcome_writes_stay_unknown(self):
        before = bg_obs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5))
        post = holder_rec()
        post['unknown_outcome'] = {'clean-end': 1}
        self.unknown(self.c5(before, bg_obs(post, post)), 'unknown-outcome')

    def test_a_files_only_change_is_an_unexplained_listing_not_a_binding_gap(self):
        # review round 5 P2-2: HEAD 20 -> 20, counters unchanged, maintenance running, one object added to
        # the listing: there is no generation to bind, so the line names an unexplained listing change and
        # never the binding phrase; beside it, the HEAD-rise twin is the binding gap
        before = bg_obs(holder_rec(running=True), holder_rec(running=True))
        after = bg_obs(holder_rec(running=True), holder_rec(running=True))
        v = self.c5(before, after, gen=(20, 20), files=(FILES, FILES + ['pool/0/9-intruder']))
        self.unknown(v, 'unexplained listing change')
        self.assertNotIn('not bound: the product does not bind a HEAD generation to its writer', v['findings'][0])
        self.not_credited(self.c5(before, after, gen=(20, 21)), 'maintenance')   # the HEAD-rise twin: inner 0 + 1

    def test_zero_counters_with_maintenance_running_and_one_generation_is_unknown(self):
        # the review's first control: no counter moved (inner = outer = 0), a pass merely in progress, one
        # unexplained generation: a foreign write gives exactly these observations
        before = bg_obs(holder_rec(running=True), holder_rec(running=True))
        after = bg_obs(holder_rec(running=True), holder_rec(running=True))
        self.not_credited(self.c5(before, after, gen=(20, 21)), 'maintenance', 'inner', '0 HEAD write(s)')

    def test_a_delayed_acknowledgement_can_mask_a_foreign_write(self):
        # the review's second control: a holder write applied before the earlier HEAD read (in its HEAD)
        # whose acknowledgement is counted only after the stable read; a foreign write then raises HEAD by
        # one: d = 1, inner = 1, a stable earlier read. Nothing tells the two apart: UNKNOWN.
        before = dict(bg_obs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5)), head_read={'attempts': 1})
        after = bg_obs(holder_rec(passes=2, clean=6), holder_rec(passes=2, clean=6))
        post = after['holder_pre']
        post['head_writes']['clean-end'] = 5   # one write counted: clean-begin +1
        after['holder'] = dict(post)
        self.not_credited(self.c5(before, after, gen=(20, 21)), 'maintenance', 'inner', '1 HEAD write(s)')

    def test_the_ordinary_aligned_case_is_not_credited_either(self):
        # a pass whose two writes lie inside the inner bracket, the rise equal to the count, a stable earlier
        # read: aligned, and still no evidence which writer made each generation
        before = dict(bg_obs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5)), head_read={'attempts': 1})
        after = bg_obs(holder_rec(passes=2, clean=6), holder_rec(passes=2, clean=6))
        self.not_credited(self.c5(before, after, gen=(20, 22)), 'maintenance', 'inner', '2 HEAD write(s)')


class SnapshotDeleteObservedBefore(unittest.TestCase):
    """The run-1 shape: a snapshot_delete answered layout_busy right after another delete of the same
    volume, with no observation between: no clean observation before it, so C6 cannot place it. With
    the observation the generator now takes right before every snapshot_delete, it is placed."""

    BUSY = ('snapshot_delete', 'v1', {'name': 's2', 'via': 'holder'}, 'unknown', {'code': 'layout_busy', 'detail': 'layout_busy: layout: another transaction is open'})

    def run_shape(self, observe_before):
        diag = {'snapshots': {n: {'Meta': {'Class': '', 'ExpiresNs': 0}} for n in ('s0', 's1', 's2')}}
        steps = [('obs', 'v1', dict(live(), snapshots=['s0', 's1', 's2'], head_diag=diag)),
                 ('snapshot_delete', 'v1', {'name': 's1', 'via': 'holder'}, 'ok', {})]
        if observe_before:
            steps.append(('obs', 'v1', dict(live(), snapshots=['s0', 's2'], head_diag=diag)))
        steps += [self.BUSY, ('obs', 'v1', dict(live(), snapshots=['s0', 's2']))]
        return hc.check(dump(m2(*steps)))

    def test_without_the_observation_it_is_not_placed(self):
        v = self.run_shape(False)
        self.assertIn('no clean observation of v1 before it', ' '.join(v['C0']['findings'] + v['C6']['findings']))

    def test_with_the_observation_it_is_placed(self):
        v = self.run_shape(True)
        text = ' '.join(v['C0']['findings'] + v['C6']['findings'])
        self.assertNotIn('no clean observation', text)
        self.assertIn('snapshot_delete v1 placed did not', text)


class SnapshotDeleteTypedBusyFirstObservation(unittest.TestCase):
    """The 24 h soak's shape (the generator's intent-retry): a snapshot_delete
    answered with the typed code layout_busy, on a variant that sends no
    request id, then the generator's observation of its volume, then its
    forced re-delete of the same name, and only then a healthy point. The
    re-delete changes the volume before any observation after the healthy
    point, so the healthy-point rule never places the first delete. The
    product's outcome row for that code (placement first_observation, read
    at the cited commit) says it cannot take effect later: its operation id
    is fresh and never sent again, and nothing else runs a stalled delete.
    So it is placed by the first observation of its volume after its answer,
    with nothing changing the volume between, healthy point or not; the
    placement there is 'did not', and 'took effect' contradicts the cited
    code: a third state. The re-delete's answer is noted beside it and
    decides nothing. Not this class, and so still waiting for the healthy
    point: a request id in its invoke, or no typed code. An unreadable first
    observation leaves it unresolved."""

    DIAG = {'snapshots': {n: {'Meta': {'Class': '', 'ExpiresNs': 0}} for n in ('s0', 's1')}}

    def shape(self, busy, after, redelete=('ok', {})):
        steps = [('healthy', True), ('obs', 'v1', dict(live(), snapshots=['s0', 's1'], head_diag=self.DIAG)), busy,
                 ('obs', 'v1', after),
                 ('snapshot_delete', 'v1', {'name': 's1', 'via': 'holder'}, redelete[0], redelete[1]),
                 ('healthy', True), ('obs', 'v1', dict(live(), snapshots=['s0']))]
        return hc.check(dump(m2(*steps)))

    @staticmethod
    def busy(args=None, code='layout_busy'):
        res = {'detail': 'layout_busy: layout: another transaction is open'}
        if code:
            res['code'] = code
        return ('snapshot_delete', 'v1', dict({'name': 's1', 'via': 'holder'}, **(args or {})), 'unknown', res)

    def text(self, v):
        return ' '.join(v['C0']['findings'] + v['C6']['findings'] + v['C6'].get('notes', []))

    def test_present_at_the_first_observation_did_not(self):
        v = self.shape(self.busy(), dict(live(), snapshots=['s0', 's1']))
        self.assertEqual(v['C6']['verdict'], 'PASS', v['C6'])
        self.assertIn('snapshot_delete v1 placed did not', self.text(v))
        self.assertIn('re-issue', self.text(v))

    def test_red_absent_after_a_typed_busy_is_a_third_state(self):
        v = self.shape(self.busy(), dict(live(), snapshots=['s0']), redelete=('refused', {'code': 'not_found'}))
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertIn('third state', self.text(v))
        self.assertIn('layout_busy', self.text(v))

    def test_red_a_request_id_is_not_this_class(self):
        v = self.shape(self.busy({'request': 'v1-del-s1'}), dict(live(), snapshots=['s0', 's1']))
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertIn('healthy point', self.text(v))
        self.assertNotIn('placed did not', self.text(v))

    def test_red_no_typed_code_waits_for_the_healthy_point(self):
        v = self.shape(self.busy(code=None), dict(live(), snapshots=['s0', 's1']))
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertIn('healthy point', self.text(v))
        self.assertNotIn('placed did not', self.text(v))

    def test_red_an_unreadable_first_observation_is_unresolved(self):
        v = self.shape(self.busy(), dict(live(), snapshots_error='listing timed out'))
        self.assertEqual(v['C6']['verdict'], 'FAIL', v['C6'])
        self.assertIn('not resolved', self.text(v))
        self.assertNotIn('placed did not', self.text(v))


def diag(position=7, activity=None):
    """A whole head_diag (every compared field present and of its type): no snapshot."""
    return {'claim_id': 'c1', 'activity': activity or {'kind': 'idle'}, 'position': position, 'current': None, 'snapshots': None}


def mobs(pre, post, position=7, state='granted', activity=None):
    """An observation's extra parts for the maintenance form: the holder's counters before and after HEAD, a
    whole head_diag, no snapshot names, the workspace answer with its lease state."""
    return {'workspace': {'exit': 0, 'text': ws_text(state=state)}, 'dirs': ['v1-0123abcd'], 'snapshots': [],
            'holder_pre': pre, 'holder': post, 'chunk_stats': {'CutSeq': 3}, 'head_diag': diag(position, activity)}


POOL = FILES + ['pool/0/1-a', 'pool/0/2-b']
MAINT_LIMIT = 'which writer made each generation is not recorded'


class C5BackgroundForm(unittest.TestCase):
    """The C5 background form r0 (2026-12-10). Rule 1: a difference that is maintenance-shaped (only HEAD and
    the listing changed; the generation rose with every other compared HEAD field equal; no name added and
    names removed only under the cleaning prefix; one holder process with maintenance proven; the count
    covered, inner <= rise <= inner + 1, every counted write in a maintenance cause, unknown_outcome
    unmoved) is no change of the judged state: a baseline pair is counted with no finding, a refusal pair is
    judged changed nothing, each with the limit printed. Rule 2 (r0.1, the restart's re-arm) is in
    AcrossMasterRestart."""

    BEFORE = mobs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5))
    AFTER = mobs(holder_rec(passes=2, clean=6), holder_rec(passes=2, clean=6))   # clean-begin +1, clean-end +1

    def c5(self, first, second, gen=(20, 22), files=(POOL, FILES), between=()):
        # a refused write on v1 judged unchanged, then the baseline pair under test
        steps = (('obs', 'v1', gen[0], files[0], first), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', gen[0], files[0], first)) \
            + tuple(between) + (('obs', 'v1', gen[1], files[1], second),)
        return hc.check(dump(history(*(BASE + steps))))['C5']

    def text(self, v):
        return ' | '.join(str(x) for x in v['findings'])

    def test_red_1_a_maintenance_shaped_baseline_pair_is_counted_not_unknown(self):
        v = self.c5(self.BEFORE, self.AFTER)
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('maintenance between observations: 1', self.text(v))
        self.assertIn(MAINT_LIMIT, self.text(v))

    # Soak 4a's seq 6386 record: the product past v1.0.0 adds Gen, ManifestBytes and Meta.Operation to each
    # snapshot. The maintenance shape takes them (every v1.0.0 field still required) and compares by value.
    SNAP_LATER = {'Dependents': None, 'Gen': 121, 'ManifestBytes': 104, 'Position': 337, 'Root': {'Hash': [7] * 32},
                  'Meta': {'Class': '', 'CreatedNs': 1796824867703676592, 'ExpiresNs': 0, 'Labels': None,
                           'Operation': {'epoch': 2, 'generation': 121, 'id': 'v1-v1-s8', 'sequence': 15}}}

    def with_snap(self, o, snap):
        o = copy.deepcopy(o)
        o['head_diag']['snapshots'] = {'v1-s8': snap}
        o['snapshots'] = ['v1-s8']
        return o

    def test_red_1b_a_later_products_snapshot_fields_are_taken(self):
        v = self.c5(self.with_snap(self.BEFORE, self.SNAP_LATER), self.with_snap(self.AFTER, self.SNAP_LATER))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('maintenance between observations: 1', self.text(v))

    def test_1c_a_snapshot_missing_a_v100_field_or_changed_stays_a_finding(self):
        bare = {k: x for k, x in self.SNAP_LATER.items() if k != 'Root'}
        v = self.c5(self.with_snap(self.BEFORE, bare), self.with_snap(self.AFTER, bare))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('not recorded whole', self.text(v))
        moved = dict(self.SNAP_LATER, ManifestBytes=105)
        v = self.c5(self.with_snap(self.BEFORE, self.SNAP_LATER), self.with_snap(self.AFTER, moved))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('changed with no operation on it', self.text(v))

    def test_2_the_position_changed_stays_a_finding(self):
        v = self.c5(self.BEFORE, mobs(holder_rec(passes=2, clean=6), holder_rec(passes=2, clean=6), position=8))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('changed with no operation on it', self.text(v))

    def test_3_a_rise_of_inner_plus_two_is_not_covered(self):
        v = self.c5(self.BEFORE, self.AFTER, gen=(20, 24))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('not covered', self.text(v))

    def test_4_a_counted_write_in_another_cause_stays_unknown(self):
        after = mobs(holder_rec(passes=2, clean=6, commit=3), holder_rec(passes=2, clean=6, commit=3))
        v = self.c5(self.BEFORE, after, gen=(20, 23))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('changed with no operation on it', self.text(v))

    def test_5_a_name_added_to_the_listing_stays_a_finding(self):
        v = self.c5(self.BEFORE, self.AFTER, files=(POOL, FILES + ['pool/0/9-new']))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('changed with no operation on it', self.text(v))

    # The product the soak runs (faf420c1) cleans a fourth directory: unreachable list pages under lists/
    # (chunkstore/clean_b.go:81-85, :129-130; layout/list_page.go:15 ListDir "lists").
    def test_red_5b_a_pass_that_loses_a_list_page_is_shaped(self):
        v = self.c5(self.BEFORE, self.AFTER, files=(FILES + ['lists/p-0001'], FILES))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('maintenance between observations: 1', self.text(v))

    def test_5c_a_name_lost_outside_the_rows_prefixes_stays_a_finding(self):
        v = self.c5(self.BEFORE, self.AFTER, files=(FILES + ['meta/x'], FILES))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('changed with no operation on it', self.text(v))
        self.assertIn('outside', self.text(v))

    def test_5d_clean_writes_with_no_pass_proven_are_not_shaped(self):
        # clean-begin +1, clean-end +1 counted, but passes_ok and last_pass unmoved: no pass proven
        # Another actor is proven (a holder cut: CutSeq 3 -> 4), so the pair reaches the shape check.
        after = mobs(holder_rec(passes=1, clean=6), holder_rec(passes=1, clean=6))
        after['chunk_stats'] = {'CutSeq': 4}
        v = self.c5(self.BEFORE, after)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('changed with no operation on it', self.text(v))
        self.assertNotIn('maintenance between observations', self.text(v))

    def test_red_6_a_maintenance_shaped_refusal_pair_is_judged_unchanged(self):
        steps = (('obs', 'v1', 20, POOL, self.BEFORE), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 22, FILES, self.AFTER))
        v = hc.check(dump(history(*(BASE + steps))))['C5']
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('1 of 1 refusal(s) judged', self.text(v))
        self.assertIn(MAINT_LIMIT, self.text(v))

    def test_6b_a_refusal_pair_with_another_operation_on_its_volume_is_not_judged_by_rule_1(self):
        # A cut on v1 invoked while the refused write is in flight (so the pair stays valid): two actors in
        # the pair, rule 1 does not lay the difference to maintenance.
        steps = (('obs', 'v1', 20, POOL, self.BEFORE), ('write', 'v1', NEG, 'refused'), ('cut', 'v1', {'timeout_seconds': 60}, 'ok'),
                 ('obs', 'v1', 22, FILES, self.AFTER))
        recs = history(*(BASE + steps))
        i = next(k for k, r in enumerate(recs) if r['kind'] == 'invoke' and r['verb'] == 'write')
        recs[i:i + 4] = [recs[i], recs[i + 2], recs[i + 1], recs[i + 3]]   # write invoke, cut invoke, write complete, cut complete
        renum = {}
        for n, r in enumerate(recs):
            renum[r['seq']] = r['seq'] = r['mono_ns'] = n + 1
            if r['kind'] == 'observe':
                r['from_mono_ns'] = n
        for r in recs:
            if 'of' in r:
                r['of'] = renum.get(r['of'], r['of'])
        v = hc.check(dump(recs))['C5']
        self.assertIn('1 of 1 refusal(s) judged', self.text(v))
        self.assertNotIn('changed nothing: maintenance', self.text(v))
        self.assertNotIn('refusal pairs judged across maintenance', self.text(v))

    def test_7_a_refusal_pair_with_no_maintenance_proven_is_as_today(self):
        same = mobs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5))
        steps = (('obs', 'v1', 20, FILES, same), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 22, FILES, same))
        v = hc.check(dump(history(*(BASE + steps))))['C5']
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertNotIn(MAINT_LIMIT, self.text(v))


T_ID = list(range(16))   # the restore target's layout identity (TargetID, 16 bytes)
T_LAYOUT = bytes(T_ID).hex()


def dep(target='v2', target_id=T_ID):
    """A whole Dependent of a snapshot: the restore target's name, identity and root."""
    return {'Target': target, 'TargetID': list(target_id), 'Root': {'Hash': [9] * 32}}


def snap(dependents, position=5):
    """A whole snapshot of v1 (v1.0.0's fields) with its dependents."""
    return {'Root': {'Hash': [7] * 32}, 'Position': position, 'Dependents': dependents,
            'Meta': {'CreatedNs': 1, 'Class': '', 'ExpiresNs': 0, 'Labels': None}}


class C5ReleaseOnTargetDelete(unittest.TestCase):
    """An ok delete of a restore target releases it from its source's snapshot (the product's DeleteVolume
    releases the deleted target from each source snapshot it depends on, by the target's layout identity,
    before the target is swept): the source's HEAD generation rises by one and its snapshot loses exactly
    that dependent. A soak's 24 h history: v1 restored into v2 from v1-s1, later an ok delete of v2 (its
    layout_id the dependent's TargetID); the pair of v1's observations around it rose by the maintenance
    writes counted plus one, its snapshot's dependents lost v2, and C5 reported "baseline: v1 changed with no
    operation on it ... not maintenance-shaped: HEAD snapshots changed". The credit is narrow: an ok delete,
    of a volume an ok restore named v1 as the source of, between the pair, its layout_id the removed
    dependent's TargetID, the dependents the only snapshot field changed, the rest maintenance-shaped."""

    RESTORE = ('restore', 'v2', {'source': 'v1', 'snapshot': 'v1-s1'}, 'ok')
    DELETE = ('delete', 'v2', {'layout_id': T_LAYOUT}, 'ok')

    def obs(self, pre, post, dependents, position=5):
        o = mobs(pre, post)
        o['head_diag']['snapshots'] = {'v1-s1': snap(dependents, position)}
        o['snapshots'] = ['v1-s1']
        return o

    def c5(self, *between, restore=RESTORE, gen=23, after=None, deps=None):
        before = self.obs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5), deps or [dep()])
        if after is None:   # one maintenance pass (clean-begin +1, clean-end +1) and the release
            after = self.obs(holder_rec(passes=2, clean=6), holder_rec(passes=2, clean=6), [])
        steps = (restore, ('obs', 'v1', 20, POOL, before), ('write', 'v1', NEG, 'refused'), ('obs', 'v1', 20, POOL, before)) \
            + tuple(between) + (('obs', 'v1', gen, FILES, after),)
        return hc.check(dump(history(*(BASE + steps))))['C5']

    def flagged(self, v):
        return any(str(x).startswith('baseline: v1 changed with no operation on it') for x in v['findings'])

    def test_red_an_ok_delete_of_the_restore_target_releases_the_source(self):
        v = self.c5(self.DELETE)
        self.assertFalse(self.flagged(v), v)
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_no_delete_between_is_still_a_change(self):
        self.assertTrue(self.flagged(self.c5()))

    def test_a_delete_of_another_volume_is_still_a_change(self):
        self.assertTrue(self.flagged(self.c5(('delete', 'v9', {'layout_id': T_LAYOUT}, 'ok'))))

    def test_a_delete_of_the_target_not_ok_is_still_a_change(self):
        for outcome in ('refused', 'unknown'):
            args = dict({'layout_id': T_LAYOUT}, **(NEG if outcome == 'refused' else {}))
            self.assertTrue(self.flagged(self.c5(('delete', 'v2', args, outcome))), outcome)

    def test_a_target_restored_from_another_source_is_still_a_change(self):
        other = ('restore', 'v2', {'source': 'v5', 'snapshot': 'v5-s1'}, 'ok')
        self.assertTrue(self.flagged(self.c5(self.DELETE, restore=other)))

    def test_a_delete_of_another_layout_identity_is_still_a_change(self):
        self.assertTrue(self.flagged(self.c5(('delete', 'v2', {'layout_id': 'f' * 32}, 'ok'))))
        self.assertTrue(self.flagged(self.c5(('delete', 'v2', {}, 'ok'))))   # no identity in the request

    def test_another_dependent_removed_or_another_field_changed_is_still_a_change(self):
        post = holder_rec(passes=2, clean=6)
        # v2 still a dependent, another one (v3) gone
        two = [dep(), dep('v3', [1] * 16)]
        self.assertTrue(self.flagged(self.c5(self.DELETE, deps=two, after=self.obs(post, post, [dep()]))))
        # both gone: one more than the release names
        self.assertTrue(self.flagged(self.c5(self.DELETE, deps=two)))
        # the dependent removed, and the snapshot's position moved too
        self.assertTrue(self.flagged(self.c5(self.DELETE, after=self.obs(post, post, [], position=6))))

    def test_a_rise_the_count_and_the_release_do_not_cover_is_still_a_change(self):
        self.assertTrue(self.flagged(self.c5(self.DELETE, gen=25)))   # 2 counted + 1 released, risen 5

    def refusal_pair(self, *between, gen=23):
        """The same release inside a refused write's own observation pair (rule 1, not the baseline)."""
        before = self.obs(holder_rec(passes=1, clean=5), holder_rec(passes=1, clean=5), [dep()])
        after = self.obs(holder_rec(passes=2, clean=6), holder_rec(passes=2, clean=6), [])
        steps = (self.RESTORE, ('obs', 'v1', 20, POOL, before), ('write', 'v1', NEG, 'refused')) + tuple(between) \
            + (('obs', 'v1', gen, FILES, after),)
        return hc.check(dump(history(*(BASE + steps))))['C5']

    def test_red_the_release_inside_a_refusal_pair_is_no_violation(self):
        v = self.refusal_pair(self.DELETE)
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertNotIn('VIOLATION', ' '.join(map(str, v['findings'])), v)
        self.assertIn('changed nothing: maintenance between observations', ' '.join(v.get('notes', []) + list(map(str, v['findings']))), v)

    def test_a_refusal_pair_the_count_and_the_release_do_not_cover_still_fails(self):
        v = self.refusal_pair(self.DELETE, gen=25)   # 2 counted + 1 released, risen 5
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('VIOLATION', ' '.join(map(str, v['findings'])), v)
        for outcome in ('refused', 'unknown'):   # no ok release: no credit
            args = dict({'layout_id': T_LAYOUT}, **(NEG if outcome == 'refused' else {}))
            v = self.refusal_pair(('delete', 'v2', args, outcome))
            self.assertNotEqual(v['verdict'], 'PASS', (outcome, v))
        v = self.refusal_pair()   # no delete at all
        self.assertNotEqual(v['verdict'], 'PASS', v)

    def test_red_a_malformed_dependents_field_is_no_credit_and_no_exception(self):
        post = holder_rec(passes=2, clean=6)
        for bad in (123, 'v2', [123], [None], {'Target': 'v2'}):
            after = self.obs(post, post, [])
            after['head_diag']['snapshots']['v1-s1']['Dependents'] = bad
            v = self.c5(self.DELETE, after=after)
            self.assertNotIn('TypeError', ' '.join(map(str, v['findings'])), (bad, v))
            self.assertTrue(self.flagged(v), (bad, v))
            before = self.obs(post, post, [])
            before['head_diag']['snapshots']['v1-s1']['Dependents'] = bad
            self.assertFalse(pb.release_shaped({'result': before}, {'result': self.obs(post, post, [])}, [('v2', T_LAYOUT)]), bad)
            self.assertFalse(pb.release_shaped({'result': self.obs(post, post, [dep()])}, {'result': after}, [('v2', T_LAYOUT)]), bad)

    def test_red_the_survivors_reordered_is_no_credit(self):
        post = holder_rec(passes=2, clean=6)
        left, right = dep('v3', [3] * 16), dep('v4', [4] * 16)
        v = self.c5(self.DELETE, deps=[dep(), left, right], after=self.obs(post, post, [right, left]))
        self.assertTrue(self.flagged(v), v)
        # green twin: the survivors in their order
        v = self.c5(self.DELETE, deps=[left, dep(), right], after=self.obs(post, post, [left, right]))
        self.assertFalse(self.flagged(v), v)


# The C5 background form r0.3, rule 3: a show that failed resolving its volume at the master never reached
# the volume; such an observation recorded no state. Soak 4d's session volume: seq 18588 (readable: gen 573,
# cp52-59), the snapshot cp60 (18590, ok), the retain (18598, unknown: not sent), seq 18643 (show_error
# remote_unavailable, exit 75, "resolve --volume "sv" at the master: ... connection refused"), seq 18949
# (readable: gen 575, cp52-60).
UNREAD_SHOW = {'code': 'remote_unavailable', 'exit': 75,
               'message': 'resolve --volume "sv" at the master: rpc error: code = Unavailable desc = connection error: '
                          'desc = "transport: Error while dialing: dial tcp <master>: connect: connection refused"'}


class C5UnreadAtMaster(unittest.TestCase):
    """Rule 3: an observation whose show_error is remote_unavailable with "at the master: " in its message is
    skipped: it neither forms a baseline pair nor breaks one, counted "observations not read". Any other show
    error is compared as today."""

    def obs(self, gen, snaps, current=None):
        o = dict(WS, snapshots=list(snaps), head_diag=dict(diag(), current=current))
        return ('obs', 'sv', gen, FILES, o)

    def run_c5(self, steps, unread_at=(), show=UNREAD_SHOW):
        refused = (('obs', 'v0', 1, FILES), ('write', 'v0', NEG, 'refused'), ('obs', 'v0', 1, FILES))   # C5 exercised
        recs = history(*(refused + tuple(steps)))
        obs = [r for r in recs if r['kind'] == 'observe' and r.get('volume') == 'sv']
        for i in unread_at:
            res = obs[i]['result']
            res.pop('head', None)
            res.pop('head_diag', None)
            res.pop('snapshots', None)
            res['show_error'] = dict(show)
            res['snapshots_error'] = 'chunk show: exit 75 code "%s"' % show['code']
        return hc.check(dump(recs))['C5']

    def text(self, v):
        return ' | '.join(str(x) for x in v['findings'])

    def test_red_12_soak_4d_seq_18643_is_not_read(self):
        steps = [self.obs(573, ['cp%d' % i for i in range(52, 60)]),
                 ('snapshot', 'sv', {'attempt': 1, 'name': 'cp60', 'request': 'sv-cp60'}, 'ok'),
                 ('retain', 'sv', {'timeout_seconds': 300}, 'unknown'),
                 self.obs(None, []),
                 self.obs(575, ['cp%d' % i for i in range(52, 61)])]
        v = self.run_c5(steps, unread_at=(1,))
        self.assertNotIn('changed with no operation on it', self.text(v))
        self.assertIn('observations not read (master unreachable): 1', self.text(v))

    def test_red_13_the_pair_skips_the_unread_observation(self):
        a = self.obs(5, ['s1'])
        v = self.run_c5([a, self.obs(None, []), a], unread_at=(1,))
        self.assertNotIn('changed with no operation on it', self.text(v))
        self.assertIn('observations not read (master unreachable): 1', self.text(v))
        moved = self.obs(6, ['s1'])   # C's HEAD moved (the generation: head_diag's root is not a compared part here)
        v = self.run_c5([a, self.obs(None, []), moved], unread_at=(1,))
        self.assertIn('changed with no operation on it (head', self.text(v))
        self.assertIn('observations seq', self.text(v))

    def test_14_remote_unavailable_without_the_phrase_is_compared(self):
        a = self.obs(5, ['s1'])
        show = dict(UNREAD_SHOW, message='dial the volume server: connection refused')
        v = self.run_c5([a, self.obs(None, []), a], unread_at=(1,), show=show)
        self.assertIn('changed with no operation on it', self.text(v))
        self.assertNotIn('observations not read', self.text(v))

    def test_15_volume_not_found_then_a_head_is_a_change(self):
        a = self.obs(5, ['s1'])
        show = {'code': 'volume_not_found', 'exit': 1, 'message': 'resolve --volume "sv" at the master: volume not found'}
        v = self.run_c5([a, self.obs(None, []), a], unread_at=(1,), show=show)
        self.assertIn('changed with no operation on it', self.text(v))
        self.assertNotIn('observations not read', self.text(v))


class RetainMasterUnreachable(unittest.TestCase):
    """The session's retain during a master outage: ops chunk retain answers
    remote_unavailable at its master resolve, before it opens the catalog
    (the outcomes row: unknown, placement not_sent, narrowed by the phrase
    'at the master: '). Typed unknown with no rule, C6 is UNKNOWN ('no
    resolution rule'), so a 24 h soak whose master kill met a retirement
    could never PASS. Typed refused, C0 would FAIL it ('refusal not
    expected': the retain declares none) and C5 would leave its limit
    unjudged. With the row's declaration C6 resolves it 'did not: not sent',
    and C0 and C5 see an unknown, as before. Controls: the filer's
    remote_unavailable (no phrase) stays unruled; the phrase on a verb with
    no such row (cut) is not resolved by it."""

    DETAIL = ('remote_unavailable: resolve --volume "sv" at the master: rpc error: code = Unavailable desc = connection error: '
              'desc = "transport: Error while dialing: dial tcp 127.0.0.1:21003: connect: connection refused"')
    MASTER_KILL = ('kill', '', {'process': 'blockmaster', 'pid': 7, 'signal': 'KILL'}, 'ok', {})
    MASTER_RESTART = ('restart', '', {'process': 'blockmaster'}, 'ok', {})

    def run_with(self, verb='retain', detail=None, args=None):
        steps = [('healthy', True), ('obs', 'sv', dict(live(), snapshots=['cp1'])), self.MASTER_KILL,
                 (verb, 'sv', args or {'timeout_seconds': 300}, 'unknown', {'code': 'remote_unavailable', 'detail': detail or self.DETAIL}),
                 self.MASTER_RESTART, ('healthy', True), ('obs', 'sv', dict(live(), snapshots=['cp1']))]
        return hc.check(dump(m2(*steps)))

    def text(self, v, *names):
        return ' '.join(' '.join(v[n]['findings']) for n in names)

    def test_declared_not_sent_is_resolved_did_not(self):
        v = self.run_with()
        self.assertNotIn('no resolution rule', self.text(v, 'C6'), v['C6'])
        self.assertIn('retain sv placed did not', self.text(v, 'C6'), v['C6'])
        self.assertIn('not sent', self.text(v, 'C6'), v['C6'])
        self.assertNotIn('refusal not expected', self.text(v, 'C0'), v['C0'])
        self.assertNotIn('limit ordinary retain', self.text(v, 'C5'), v['C5'])

    def test_red_the_filer_remote_unavailable_stays_unruled(self):
        v = self.run_with(detail='remote_unavailable: read HEAD of sv-0a5a8431: filer 127.0.0.1:21002: connection refused')
        self.assertEqual(v['C6']['verdict'], 'UNKNOWN', v['C6'])
        self.assertIn('no resolution rule for an unknown', self.text(v, 'C6'))

    def test_red_the_phrase_on_a_verb_with_no_row_is_not_resolved_by_it(self):
        v = self.run_with(verb='cut', args={'timeout_seconds': 60})
        self.assertNotIn('not sent', self.text(v, 'C6'), v['C6'])
