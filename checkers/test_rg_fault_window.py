"""RG and a read inside a declared fault window that covers the store.

RG owes each volume its listing read (and each holder its identity read) in
at most RG_MAX_UNREAD_FRACTION of its samples. A volume sample (its listing,
read through the filer: the store) made inside a declared fault window
(checks.json unknown_windows) whose row covers the store is owed nothing: the listing reads the store the fault paused, so it
fails by design. It is neither counted unread nor counted as a sample owed,
and coverage.excused names it with its window. A read outside every window,
inside an undeclared fault, or inside a window whose row does not cover the
store still counts. "Covers the store": the row's declared scope is
shared_backend (its fault's process is the shared backend every volume's
store is on, the store a volume's listing reads), and its apply names no
volumes or names the sample's volume; a per_volume row's process is not the
shared store, so it covers no listing. A holder's identity is read from
the ownership ledger and the holder's status endpoint (proc_peak.py), not
from the store: a store window excuses no identity read.

The red is a cut of a real 1 h soak (testdata/rg-store-pause-window.jsonl,
built by testdata/make_rg_store_pause.py): the generator's own 75 s store
pause fell on one sweep, and that sweep's listings of v01, v02 and v03 went
unread. v02 (1 of 18) and v03 (1 of 19) are over 5 %, so RG gave a coverage
finding for each, and the 1 h row failed on it.
"""
import copy
import json
import unittest
from pathlib import Path

import history_check as hc

CUT = Path(__file__).resolve().parent / 'testdata' / 'rg-store-pause-window.jsonl'
APPLY, APPLY_OK, RESTORE, RESTORE_OK = 53, 54, 58, 59
UNREAD = {'v01': 55, 'v02': 56, 'v03': 57}   # the three listings unread inside the pause
KEY = 'store_pause:weed-filer'
WINDOW = {'fault_key': KEY, 'scope': 'shared_backend', 'apply_seq': APPLY, 'proof_seq': APPLY_OK, 'end_seq': RESTORE_OK}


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


def moved(recs, seqs, after):
    """recs with the records seqs moved to just after the record `after`,
    on its clock, renumbered."""
    take = [r for r in recs if r['seq'] in seqs]
    out = []
    for r in recs:
        if r['seq'] in seqs:
            continue
        out.append(r)
        if r['seq'] == after:
            out += [dict(x, mono_ns=r['mono_ns']) for x in take]
    return renumbered(out)


def rg(recs, rows=None):
    """RG on recs: through the whole check (the product's rows) or, given
    rows, RG alone over those rows."""
    if rows is None:
        return hc.check([json.dumps(r) for r in recs])['RG']
    return hc.rg(hc.read_history([json.dumps(r) for r in recs]), rows=rows)


def listing_findings(v):
    """The volumes RG's coverage findings name for an unread listing."""
    return sorted(str(x).split(':')[0] for x in v['findings']
                  if hc.kind_of(x) != 'note' and 'its listing unread' in str(x))


def rows_with(**row):
    """A test copy of the product rows, the store_pause row changed."""
    out = [dict(w) for w in hc.UNKNOWN_WINDOWS]
    for w in out:
        if w['fault_key_prefix'] == 'store_pause:':
            w.update(row)
    return tuple(out)


def with_apply_volumes(recs, volumes):
    recs = copy.deepcopy(recs)
    for r in recs:
        if r['seq'] == APPLY:
            r['args']['volumes'] = volumes
    return recs


class TheCut(unittest.TestCase):
    def test_the_cut_holds_the_pause_and_the_three_unread_listings(self):
        recs = {r['seq']: r for r in real()}
        self.assertEqual((recs[APPLY]['verb'], recs[APPLY_OK]['outcome'], recs[RESTORE]['verb'], recs[RESTORE_OK]['outcome']),
                         ('fault_apply', 'ok', 'fault_restore', 'ok'))
        self.assertEqual(recs[APPLY]['args']['fault_key'], KEY)
        for vol, seq in UNREAD.items():
            self.assertEqual((recs[seq]['result']['volume'], recs[seq]['result']['state']), (vol, 'unread'))
        unread = sorted(s for s, r in recs.items() if (r.get('result') or {}).get('state') == 'unread')
        self.assertEqual(unread, sorted(UNREAD.values()))

    def test_without_the_declared_rows_v02_and_v03_are_not_covered(self):
        # The parent's answer, kept: with no declared window the finding stands.
        v = rg(real(), rows=())
        self.assertEqual(listing_findings(v), ['v02', 'v03'], v['findings'])
        self.assertEqual(v['coverage']['uncovered'], ['v02', 'v03'])


class Excused(unittest.TestCase):
    def test_red_listings_unread_inside_the_declared_store_pause_are_excused_and_named(self):
        v = rg(real())
        self.assertEqual(listing_findings(v), [], v['findings'])
        self.assertEqual(v['coverage']['uncovered'], [])
        self.assertEqual(v['verdict'], 'UNKNOWN')   # the span alone: too few samples, never PASS
        # Owed nothing: neither unread nor a sample owed.
        self.assertFalse(set(UNREAD) & set(v['coverage']['unread']), v['coverage']['unread'])
        self.assertEqual(v['coverage']['excused'], {
            vol: {'read': 'listing', 'count': 1, 'seqs': [seq], 'windows': [WINDOW]} for vol, seq in UNREAD.items()})
        notes = '\n'.join(str(x) for x in v['findings'] if hc.kind_of(x) == 'note')
        for vol in UNREAD:
            self.assertIn('%s: its listing unread in 1 sample(s) excused' % vol, notes)
        self.assertIn('%s (apply seq %d' % (KEY, APPLY), notes)

    def test_an_unclosed_window_runs_to_the_end_of_the_history(self):
        recs = renumbered([r for r in real() if r['seq'] not in (RESTORE, RESTORE_OK)])
        v = rg(recs)
        self.assertEqual(listing_findings(v), [], v['findings'])
        self.assertEqual(sorted(v['coverage']['excused']), sorted(UNREAD))
        self.assertIsNone(v['coverage']['excused']['v02']['windows'][0]['end_seq'])


class StillCounted(unittest.TestCase):
    def test_red_the_same_listing_after_the_window_still_counts(self):
        recs = moved(real(), {UNREAD['v02'], UNREAD['v03']}, RESTORE_OK)
        v = rg(recs)
        self.assertEqual(listing_findings(v), ['v02', 'v03'], v['findings'])
        self.assertEqual(sorted(v['coverage']['excused']), ['v01'])

    def test_red_the_same_listing_before_the_apply_is_proven_still_counts(self):
        # Between the apply's invoke and its ok completion: no window yet.
        recs = moved(real(), {UNREAD['v02'], UNREAD['v03']}, APPLY)
        v = rg(recs)
        self.assertEqual(listing_findings(v), ['v02', 'v03'], v['findings'])

    def test_red_the_same_reads_inside_an_undeclared_fault_still_count(self):
        recs = copy.deepcopy(real())
        for r in recs:
            if r['seq'] in (APPLY, RESTORE):
                r['args']['fault_key'] = 'cpu_pause:weed-filer'   # no unknown_windows row names it
        v = rg(recs)
        self.assertEqual(listing_findings(v), ['v02', 'v03'], v['findings'])
        self.assertEqual(v['coverage']['excused'], {})

    def test_red_a_window_whose_row_does_not_cover_the_store_still_counts(self):
        # A per_volume row: its process serves some volumes, it is not the
        # shared store the listing reads; naming another volume or these.
        rows = rows_with(scope='per_volume')
        for named in ('v09', 'v02 v03'):
            v = rg(with_apply_volumes(real(), named), rows=rows)
            self.assertEqual(listing_findings(v), ['v02', 'v03'], (named, v['findings']))
            self.assertEqual(v['coverage']['excused'], {}, named)

    def test_a_shared_backend_window_naming_other_volumes_covers_only_those(self):
        v = rg(with_apply_volumes(real(), 'v01 v09'), rows=hc.UNKNOWN_WINDOWS)
        self.assertEqual(listing_findings(v), ['v02', 'v03'], v['findings'])
        self.assertEqual(sorted(v['coverage']['excused']), ['v01'])

    def test_the_product_rows_passed_explicitly_answer_as_the_whole_check(self):
        self.assertEqual(rg(real(), rows=hc.UNKNOWN_WINDOWS)['coverage']['excused'], rg(real())['coverage']['excused'])


class HolderIdentity(unittest.TestCase):
    """A holder's identity is read from the ownership ledger and the
    holder's status endpoint (sample_resources.go, proc_peak.py), not from
    the store the window paused: its failure inside the window still counts,
    as outside it."""

    def test_red_a_holder_identity_unread_inside_the_store_pause_still_counts(self):
        def holder(seq_after, recs):
            src = {r['seq']: r for r in recs}[seq_after]
            rec = {'kind': 'observe', 'client': 'c1', 'verb': 'resource_sample', 'volume': 'v02', 'mono_ns': src['mono_ns'],
                   'result': {'kind': 'holder', 'holder': 'blockvolume-a-v02', 'volume': 'v02', 'state': 'unread', 'tick': 18,
                              'pid': None, 'start': None, 'absent': {}}}
            out = []
            for r in recs:
                out.append(r)
                if r['seq'] == seq_after:
                    out.append(dict(rec, seq=-1))
            return renumbered(out)
        inside = holder(UNREAD['v03'], real())
        v = rg(inside)
        self.assertNotIn('blockvolume-a-v02', v['coverage']['excused'])
        self.assertIn('blockvolume-a-v02', v['coverage']['uncovered'])
        self.assertEqual(v['coverage']['unread']['blockvolume-a-v02']['identity']['whole']['unread'], 1)
        # The volumes' listings in the same window stay excused.
        self.assertEqual(sorted(v['coverage']['excused']), sorted(UNREAD))
        outside = holder(RESTORE_OK, real())
        v = rg(outside)
        self.assertIn('blockvolume-a-v02', v['coverage']['uncovered'])


if __name__ == '__main__':
    unittest.main()
