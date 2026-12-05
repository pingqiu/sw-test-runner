"""Controls of the M1 filer table writer (scenarios/m1/m1-table.py): it reads
the driver's history alone; every percentile is recomputed from the raw cpl
records (nearest rank, the driver's integer rule) and a summary that
disagrees is flagged; a source the history lacks reads "not reported",
never 0; a row more than 25% off its prediction, or a p99 past the 100 ms
ceiling, is flagged; the ladder's log-log exponent comes with its r^2."""
import importlib.util
import json
import math
import tempfile
import unittest
from pathlib import Path

TABLE = Path(__file__).resolve().parent.parent / 'scenarios' / 'm1' / 'm1-table.py'
_spec = importlib.util.spec_from_file_location('m1_table', TABLE)
mt = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(mt)

NR = 'not reported'
MS = 1_000_000


class Hist:
    """A synthetic driver history, one invocation per (phase, point, attempt)
    as the driver writes it: a run record first, an end record last
    (unless truncated), inv/cpl pairs, the driver's own summaries (nearest
    rank), env records; a measure invocation's admission, a fill
    invocation's step, histogram and final rate, consistent with its
    creates."""

    def __init__(self):
        self.recs, self.id, self.t = [], 0, 1_000_000_000
        self.invs = {}          # (phase, point, attempt) -> inv id
        self.truncated = set()  # inv ids written without an end record

    def inv_for(self, phase, point, attempt=1):
        key = (phase, point, attempt)
        if key not in self.invs:
            self.invs[key] = 1000 + len(self.invs)
        return self.invs[key]

    def op(self, op, phase, point, n, c, durs, outcome='ok', variant='', sub=None, volume='m1v0-aaaaaaaa', attempt=1):
        inv = self.inv_for(phase, point, attempt)
        for d in durs:
            self.id += 1
            self.t += d + 10
            key = {'op': op, 'phase': phase, 'point': point, 'n': n, 'c': c}
            if variant:
                key['variant'] = variant
            self.recs.append(dict(k='inv', inv=inv, id=self.id, t_ns=self.t - d, volume=volume, **key))
            r = dict(k='cpl', inv=inv, id=self.id, outcome=outcome, dur_ns=d, t_ns=self.t, volume=volume, **key)
            if sub:
                r['sub'] = [{'m': m, 'ns': f(d), 'o': outcome} for m, f in sub.items()]
            self.recs.append(r)
        return self

    def summarize(self, op, phase, point, n, c, durs, variant='', field='dur_ns', fudge=0, attempt=1, outcome='ok'):
        s = sorted(durs)

        def rank(q):
            return s[max(1, (len(s) * q + 9999) // 10000) - 1] if s else None
        key = {'op': op, 'phase': phase, 'point': point, 'n': n, 'c': c}
        if variant:
            key['variant'] = variant
        p50 = rank(5000)
        self.recs.append(dict(k='sum', inv=self.inv_for(phase, point, attempt), field=field, outcome=outcome, count=len(s),
                              ok=len(s) if outcome == 'ok' else 0, refused=len(s) if outcome == 'refused' else 0,
                              unknown=len(s) if outcome == 'unknown' else 0, violations=0,
                              p50_ns=None if p50 is None else p50 + fudge, p99_ns=rank(9900), p999_ns=rank(9990), wall_ns=1, source='cpl', **key))
        return self

    def env(self, point, phase='measure', when='before', attempt=1, **fields):
        self.recs.append(dict(k='env', inv=self.inv_for(phase, point, attempt), phase=phase, point=point, when=when, t_ns=self.t, **fields))
        return self

    def rec(self, inv_phase, inv_point, attempt=1, **fields):
        """Any other record of that invocation."""
        self.recs.append(dict(inv=self.inv_for(inv_phase, inv_point, attempt), **fields))
        return self

    def truncate(self, phase, point, attempt=1):
        self.truncated.add(self.inv_for(phase, point, attempt))
        return self

    def records(self):
        head, tail = [], []
        for (phase, point, attempt), inv in self.invs.items():
            head.append({'k': 'run', 'inv': inv, 'phase': phase, 'point': point})
            mine = [r for r in self.recs if r.get('inv') == inv]
            if phase == 'measure':
                n = next((r.get('n') for r in mine if r.get('k') == 'cpl'), None)
                head.append({'k': 'admission', 'inv': inv, 'point': point, 'n': n, 'admitted': True})
            if phase == 'fill':
                creates = [r for r in mine if r.get('k') == 'cpl' and r.get('op') == 'LayoutStore.Create']
                outs = {o: sum(1 for r in creates if r['outcome'] == o) for o in ('ok', 'refused', 'unknown')}
                target = creates[0]['n'] if creates else 0
                c = creates[0]['c'] if creates else 64
                if not any(r.get('k') == 'step' for r in mine):
                    tail.append({'k': 'hist', 'inv': inv, 'op': 'LayoutStore.Create', 'phase': 'fill', 'point': point, 'n': target, 'c': c,
                                 'field': 'dur_ns', 'count': len(creates), 'buckets': [], 'outcomes': {o: v for o, v in outs.items() if v}})
                    tail.append({'k': 'rate', 'inv': inv, 'op': 'LayoutStore.Create', 'phase': 'fill', 'point': point, 'n': target, 'c': c,
                                 'done': len(creates), 'total': len(creates), 't_ns': self.t})
                    tail.append({'k': 'step', 'inv': inv, 'point': point, 'target': target, 'present': 0, 'attempted': len(creates),
                                 'ok': outs['ok'], 'refused': outs['refused'], 'unknown': outs['unknown'], 'c': c, 'wall_ns': 1_000_000_000,
                                 'present_after': target, 'established': True})
            if inv not in self.truncated:
                tail.append({'k': 'end', 'inv': inv, 'phase': phase, 'point': point, 'ok': True})
        return head + self.recs + tail

    def write(self):
        f = tempfile.NamedTemporaryFile('w', suffix='.jsonl', delete=False)
        for r in self.records():
            f.write(json.dumps(r) + '\n')
        f.close()
        return f.name


def row(table, point, measure, c, outcome='ok'):
    for r in table['rows']:
        if r['point'] == point and r['measure'] == measure and r['c'] == c and r.get('outcome', 'ok') == outcome:
            return r
    return None


class PercentilesFromSamples(unittest.TestCase):
    def test_nearest_rank_is_the_drivers_integer_rule(self):
        s = list(range(1, 1001))
        self.assertEqual(mt.nearest_rank(s, 5000), 500)
        self.assertEqual(mt.nearest_rank(s, 9900), 990)
        self.assertEqual(mt.nearest_rank(s, 9990), 999)
        self.assertEqual(mt.nearest_rank([7], 9990), 7)
        self.assertIsNone(mt.nearest_rank([], 5000))

    def test_row_percentiles_are_recomputed_and_a_disagreeing_summary_is_flagged(self):
        durs = [(i * 7919) % 1000 * 1000 + 200_000 for i in range(1, 501)]
        h = Hist().op('LayoutStore.Stat', 'measure', 'n100000', 100000, 1, durs)
        h.summarize('LayoutStore.Stat', 'measure', 'n100000', 100000, 1, durs, fudge=5)
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n100000', 'lookup', 1)
        s = sorted(durs)
        self.assertEqual(r['count'], 500)
        self.assertEqual(r['p50_ns'], s[249])
        self.assertEqual(r['p99_ns'], s[494])
        self.assertEqual(r['p999_ns'], s[499])
        self.assertTrue(any('summary' in f and 'n100000' in f for f in t['flags']), t['flags'])

    def test_create_metadata_row_comes_from_the_createentry_sub_call(self):
        durs = [3 * MS] * 100
        h = Hist().op('LayoutStore.Create', 'fill', 'n100000', 100000, 64, durs,
                      sub={'Blobs.Put': lambda d: d // 2, 'Filer.CreateEntry': lambda d: d // 3})
        t = mt.build(mt.load(h.write()))
        self.assertEqual(row(t, 'n100000', 'create (whole, with the needle)', 64)['p50_ns'], 3 * MS)
        self.assertEqual(row(t, 'n100000', 'create (metadata, CreateEntry)', 64)['p50_ns'], MS)


class NotReported(unittest.TestCase):
    def test_absent_sources_read_not_reported_never_zero(self):
        h = Hist().op('LayoutStore.Stat', 'measure', 'n100000', 100000, 1, [500_000] * 10)
        h.env('n100000', filer_rss_kb=1024)  # no store_bytes, no store type, no weed version
        t = mt.build(mt.load(h.write()))
        e = [x for x in t['env'] if x['point'] == 'n100000'][0]
        self.assertEqual(e['store_bytes'], NR)
        self.assertEqual(e['filer_store'], NR)
        self.assertEqual(e['weed_version'], NR)
        self.assertEqual(e['filer_rss_kb'], 1024)
        md = mt.render_md(t)
        self.assertIn(NR, md)
        # a measure absent from the history (c = 64 lookups) is a row "not reported"
        r = row(t, 'n100000', 'lookup', 64)
        self.assertIsNotNone(r)
        self.assertEqual(r['p50'], NR)
        self.assertEqual(r['count'], NR)

    def test_a_fit_with_fewer_than_three_points_is_not_reported(self):
        h = Hist()
        for n in (100000, 300000):
            h.op('LayoutStore.Stat', 'measure', 'n%d' % n, n, 1, [500_000] * 10)
        t = mt.build(mt.load(h.write()))
        f = [x for x in t['fits'] if x['measure'] == 'lookup' and x['c'] == 1 and x['stat'] == 'p50'][0]
        self.assertEqual(f['exponent'], NR)


class Flags(unittest.TestCase):
    def test_a_row_more_than_25_percent_off_is_flagged_and_one_within_is_not(self):
        h = Hist()
        # c = 1 lookup predicted p50 0.2 to 1 ms, p99 < 5 ms (r1 addition 1)
        h.op('LayoutStore.Stat', 'measure', 'n300000', 300000, 1, [1_200_000] * 100)  # p50 1.2 ms: within 1.25 ms
        h.op('LayoutStore.Stat', 'measure', 'n300000', 300000, 64, [13_000_000] * 100)  # p50 13 ms: > 10 ms x 1.25
        t = mt.build(mt.load(h.write()))
        ok = row(t, 'n300000', 'lookup', 1)
        off = row(t, 'n300000', 'lookup', 64)
        self.assertFalse(any('OFF' in j for j in ok['judged']), ok['judged'])
        self.assertTrue(any('OFF' in j and 'p50' in j for j in off['judged']), off['judged'])
        self.assertTrue(any('lookup' in f and 'c=64' in f for f in t['flags']), t['flags'])

    def test_a_p99_past_100_ms_is_the_ceiling(self):
        h = Hist().op('LayoutStore.UpdateHead', 'measure', 'n300000', 300000, 64, [5 * MS] * 90 + [150 * MS] * 10,
                      sub={'Filer.UpdateEntry': lambda d: d})
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n300000', 'HEAD conditional update', 64)
        self.assertTrue(any('CEILING' in j for j in r['judged']), r['judged'])
        self.assertTrue(any('CEILING' in f for f in t['flags']))

    def test_the_prediction_column_is_the_plans_text(self):
        h = Hist().op('LayoutStore.Stat', 'measure', 'n300000', 300000, 1, [500_000] * 10)
        t = mt.build(mt.load(h.write()))
        self.assertIn('p50 0.2 to 1 ms, p99 < 5 ms', ' '.join(row(t, 'n300000', 'lookup', 1)['prediction']))


class PostDelete(unittest.TestCase):
    def test_the_remaining_volumes_are_judged_against_the_measure_right_before_the_delete(self):
        h = Hist()
        h.op('LayoutStore.Stat', 'measure', 'n300000', 300000, 1, [400_000] * 50)
        h.op('LayoutStore.Stat', 'measure', 'predelete', 300000, 1, [500_000] * 50)
        h.op('LayoutStore.Stat', 'measure', 'postdelete-0m', 300000, 1, [700_000] * 50)  # +40% vs predelete
        h.op('LayoutStore.Stat', 'measure', 'postdelete-10m', 300000, 1, [550_000] * 50)  # +10%
        t = mt.build(mt.load(h.write()))
        now, later = row(t, 'postdelete-0m', 'lookup', 1), row(t, 'postdelete-10m', 'lookup', 1)
        self.assertTrue(any('OFF' in j and 'predelete' in j for j in now['judged']), now['judged'])
        self.assertFalse(any('OFF' in j for j in later['judged']), later['judged'])


class ColdPoint(unittest.TestCase):
    """Ruling 239-a(3): the cold point is judged as cold only when its
    residency just before the measure was at most 5% (typed cold)."""

    def hist(self, typed, fraction):
        h = Hist().op('LayoutStore.Stat', 'measure', 'n30000000', 30_000_000, 1, [500_000] * 50)
        h.op('LayoutStore.Stat', 'measure', 'cold', 30_000_000, 1, [8 * MS] * 50)  # p50 8 ms: OFF vs cold 1 to 3 ms
        if typed:
            h.recs.append({'k': 'residency', 'inv': h.inv_for('measure', 'cold'), 'point': 'cold', 'when': 'before-measure', 'bytes': 1000,
                           'resident_bytes': int(fraction * 1000), 'fraction': fraction, 'max': 0.05, 'typed': typed, 't_ns': 1})
        return mt.build(mt.load(h.write()))

    def test_a_cold_point_is_judged_as_cold(self):
        t = self.hist('cold', 0.01)
        r = row(t, 'cold', 'lookup', 1)
        self.assertTrue(any('OFF' in j for j in r['judged']), r['judged'])
        self.assertEqual(r['cold'], 'cold')

    def test_a_point_over_5_percent_resident_is_cold_not_cold_shown_and_not_judged_as_cold(self):
        t = self.hist('cold_not_cold', 0.2)
        r = row(t, 'cold', 'lookup', 1)
        self.assertEqual(r['cold'], 'cold_not_cold')
        self.assertFalse(any('OFF' in j for j in r['judged']), r['judged'])
        self.assertTrue(any('cold_not_cold' in j for j in r['judged']), r['judged'])
        self.assertIn('cold_not_cold', mt.render_md(t))

    def test_an_unmeasured_cold_point_is_not_judged_as_cold(self):
        t = self.hist(None, 0)
        r = row(t, 'cold', 'lookup', 1)
        self.assertTrue(r['cold'].startswith('cold_unmeasured'), r['cold'])
        self.assertFalse(any('OFF' in j for j in r['judged']), r['judged'])


class ColdEvidence(unittest.TestCase):
    """Review item 6: the cold type is bound to the measured invocation: its
    own residency record, read before its first operation, with a non-empty
    store, resident bytes within it, the fraction their ratio and at most
    0.05. Missing, stale or contradictory evidence is cold_unmeasured, never
    inherited from another attempt."""

    def cold(self, h, attempt=1, durs=None):
        h.op('LayoutStore.Stat', 'measure', 'n30000000', 30_000_000, 1, [500_000] * 50)
        return h.op('LayoutStore.Stat', 'measure', 'cold', 30_000_000, 1, durs or [8 * MS] * 50, attempt=attempt)

    def residency(self, h, attempt=1, t_ns=1, bytes_=1000, resident=10, fraction=None, typed='cold'):
        h.rec('measure', 'cold', attempt, k='residency', point='cold', when='before-measure', bytes=bytes_, resident_bytes=resident,
              fraction=resident / bytes_ if fraction is None and bytes_ else fraction, max=0.05, typed=typed, t_ns=t_ns)
        return h

    def judged_as_cold(self, t):
        r = row(t, 'cold', 'lookup', 1)
        return r, any('OFF' in j for j in r['judged'])

    def test_a_prior_attempts_cold_record_does_not_qualify_a_later_measure_without_one(self):
        h = Hist()
        self.cold(h, attempt=1, durs=[8 * MS] * 3)
        self.residency(h, attempt=1)
        h.truncate('measure', 'cold', 1)
        self.cold(h, attempt=2)
        r, judged = self.judged_as_cold(mt.build(mt.load(h.write())))
        self.assertTrue(r['cold'].startswith('cold_unmeasured'), r['cold'])
        self.assertFalse(judged, r['judged'])

    def test_typed_cold_with_fraction_020_is_contradictory(self):
        h = self.residency(self.cold(Hist()), resident=200, fraction=0.20, typed='cold')
        r, judged = self.judged_as_cold(mt.build(mt.load(h.write())))
        self.assertTrue(r['cold'].startswith('cold_unmeasured') and 'contradict' in r['cold'], r['cold'])
        self.assertFalse(judged, r['judged'])

    def test_a_residency_read_after_the_measure_began_is_stale(self):
        h = self.residency(self.cold(Hist()), t_ns=10**18)
        r, judged = self.judged_as_cold(mt.build(mt.load(h.write())))
        self.assertTrue(r['cold'].startswith('cold_unmeasured'), r['cold'])
        self.assertFalse(judged)

    def test_an_empty_store_is_unmeasured(self):
        h = self.residency(self.cold(Hist()), bytes_=0, resident=0, fraction=None)
        r, judged = self.judged_as_cold(mt.build(mt.load(h.write())))
        self.assertTrue(r['cold'].startswith('cold_unmeasured'), r['cold'])
        self.assertFalse(judged)

    def test_valid_evidence_at_most_5_percent_is_cold_and_judged(self):
        h = self.residency(self.cold(Hist()), resident=50)
        r, judged = self.judged_as_cold(mt.build(mt.load(h.write())))
        self.assertEqual(r['cold'], 'cold')
        self.assertTrue(judged, r['judged'])


class Ceiling(unittest.TestCase):
    """Ruling 239-a(4): the ceiling (p99 > 100 ms) is judged at every step,
    and the first N where it is crossed is reported."""

    def test_a_ceiling_at_a_middle_step_is_reported_with_its_first_crossing_n(self):
        h = Hist()
        for n, p99 in ((1_000_000, 20), (3_000_000, 150), (10_000_000, 60), (30_000_000, 140)):
            h.op('LayoutStore.Stat', 'measure', 'n%d' % n, n, 64, [5 * MS] * 98 + [p99 * MS] * 2, sub={'Filer.LookupEntry': lambda d: d})
        t = mt.build(mt.load(h.write()))
        c = [x for x in t['ceilings'] if x['measure'] == 'lookup' and x['c'] == 64]
        self.assertEqual(len(c), 1, t['ceilings'])
        self.assertEqual(c[0]['first_n'], 3_000_000)
        self.assertEqual(c[0]['crossed'], ['n3000000', 'n30000000'])
        self.assertTrue(any('CEILING' in j for j in row(t, 'n3000000', 'lookup', 64)['judged']))
        self.assertTrue(any('first crossed at N=3000000' in f for f in t['flags']), t['flags'])

    def test_no_crossing_reports_none(self):
        h = Hist()
        for n in (1_000_000, 3_000_000, 10_000_000):
            h.op('LayoutStore.Stat', 'measure', 'n%d' % n, n, 1, [MS] * 100, sub={'Filer.LookupEntry': lambda d: d})
        t = mt.build(mt.load(h.write()))
        c = [x for x in t['ceilings'] if x['measure'] == 'lookup' and x['c'] == 1][0]
        self.assertEqual(c['first_n'], 'none')

    def test_values_are_judged_at_the_top_step_only(self):
        h = Hist()
        h.op('LayoutStore.Stat', 'measure', 'n1000000', 1_000_000, 1, [3 * MS] * 100)  # OFF vs 0.2 to 1 ms, but not the top
        h.op('LayoutStore.Stat', 'measure', 'n3000000', 3_000_000, 1, [500_000] * 100)
        t = mt.build(mt.load(h.write()))
        self.assertFalse(any('OFF' in j for j in row(t, 'n1000000', 'lookup', 1)['judged']))


def full_shard(h, point, n, pages_ns):
    """One full-shard listing: one Filer.ListEntries sub-call per page."""
    h.id += 1
    d = sum(pages_ns) + 1000
    h.t += d
    key = {'op': 'LayoutStore.ListChunkCandidates', 'phase': 'measure', 'point': point, 'n': n, 'c': 1, 'variant': 'full'}
    inv = h.inv_for('measure', point)
    h.recs.append(dict(k='inv', inv=inv, id=h.id, t_ns=h.t - d, **key))
    h.recs.append(dict(k='cpl', inv=inv, id=h.id, outcome='ok', dur_ns=d, t_ns=h.t, pages=len(pages_ns), entries=1000 * len(pages_ns),
                       sub=[{'m': 'Filer.ListEntries', 'ns': x, 'o': 'ok'} for x in pages_ns], **key))


class Composite(unittest.TestCase):
    """A composite row (several product calls per operation) is reported, not
    judged against the per-call ceiling; its per-call column is."""

    def test_a_full_shard_of_ten_12_ms_pages_is_not_a_ceiling(self):
        h = Hist()
        for _ in range(10):
            full_shard(h, 'n300000', 300000, [12 * MS] * 10)
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n300000', 'list, a full shard', 1)
        self.assertGreater(r['p99_ns'], 100 * MS)  # the total, reported
        self.assertTrue(r['composite'])
        self.assertEqual(r['per_call_p99_ns'], 12 * MS)
        self.assertFalse(any('CEILING' in j for j in r['judged']), r['judged'])
        self.assertFalse(any('CEILING' in f for f in t['flags']), t['flags'])
        self.assertIn('composite', mt.render_md(t))

    def test_one_page_over_100_ms_is(self):
        h = Hist()
        for i in range(10):  # 2 pages of every 10 over 100 ms: the per-call p99 is 150 ms
            full_shard(h, 'n300000', 300000, [12 * MS] * 8 + [150 * MS] * 2)
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n300000', 'list, a full shard', 1)
        self.assertEqual(r['per_call_p99_ns'], 150 * MS)
        self.assertTrue(any('CEILING' in j and 'filer call' in j for j in r['judged']), r['judged'])
        c = [x for x in t['ceilings'] if x['measure'] == 'list, a full shard'][0]
        self.assertEqual(c['first_n'], 300000)


class CeilingPerFilerCall(unittest.TestCase):
    """Review item 5: the ceiling is per filer call, for every row. A row's
    whole operation is reported; the ceiling is judged on its filer calls
    (each timed alone, of the row's outcome), never on an operation that is
    more than one call."""

    def create(self, put_ms, entry_ms, n=100):
        h = Hist().op('LayoutStore.Create', 'fill', 'n300000', 300000, 64, [(put_ms + entry_ms) * MS] * n,
                      sub={'Blobs.Put': lambda d: put_ms * MS, 'Filer.CreateEntry': lambda d: entry_ms * MS})
        return mt.build(mt.load(h.write()))

    def test_a_150_ms_create_of_75_ms_put_and_75_ms_createentry_is_not_a_ceiling(self):
        t = self.create(75, 75)
        r = row(t, 'n300000', 'create (whole, with the needle)', 64)
        self.assertEqual((r['p99_ns'], r['per_call_p99_ns']), (150 * MS, 75 * MS))
        self.assertFalse(any('CEILING' in j for j in r['judged']), r['judged'])
        self.assertFalse(any('CEILING' in f for f in t['flags']), t['flags'])

    def test_a_create_whose_createentry_passes_100_ms_is(self):
        t = self.create(5, 150)
        r = row(t, 'n300000', 'create (whole, with the needle)', 64)
        self.assertTrue(any(j.startswith('CEILING: filer call p99 150.000') for j in r['judged']), r['judged'])

    def test_a_row_with_no_filer_call_timed_is_not_judged_against_the_ceiling(self):
        h = Hist().op('LayoutStore.Stat', 'measure', 'n300000', 300000, 1, [150 * MS] * 10)
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n300000', 'lookup', 1)
        self.assertFalse(any(j.startswith('CEILING') for j in r['judged']), r['judged'])
        self.assertTrue(any('no filer call timed' in j for j in r['judged']), r['judged'])


class AtThirtyMillion(unittest.TestCase):
    """A value the plan names at 30 M is judged only when the top step is
    30 M; otherwise it reads 'not judged (top step N=...)'."""

    def test_a_ladder_topping_at_300k_does_not_judge_values_at_30m(self):
        h = Hist()
        h.op('LayoutStore.Create', 'fill', 'n300000', 300000, 64, [10 * MS] * 100,
             sub={'Blobs.Put': lambda d: d // 2, 'Filer.CreateEntry': lambda d: d // 2})  # 5 ms metadata: OFF vs 1 to 3 at 30 M
        h.env('n300000', store_bytes=82_000_000)  # vs 6 to 15 GB at 30 M
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n300000', 'create (metadata, CreateEntry)', 64)
        self.assertFalse(any('OFF' in j for j in r['judged']), r['judged'])
        self.assertTrue(any('not judged (top step N=300000)' in j for j in r['judged']), r['judged'])
        e = [x for x in t['env'] if x['point'] == 'n300000'][0]
        self.assertFalse(any('OFF' in j for j in e['judged']), e['judged'])
        self.assertTrue(any('not judged (top step N=300000)' in j for j in e['judged']), e['judged'])

    def test_a_ladder_topping_at_30m_judges_them(self):
        h = Hist()
        h.op('LayoutStore.Create', 'fill', 'n30000000', 30_000_000, 64, [10 * MS] * 100,
             sub={'Blobs.Put': lambda d: d // 2, 'Filer.CreateEntry': lambda d: d // 2})
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n30000000', 'create (metadata, CreateEntry)', 64)
        self.assertTrue(any('OFF' in j for j in r['judged']), r['judged'])


class Invocations(unittest.TestCase):
    """Review item 3: the history is joined by invocation and op id before
    anything is judged. Only a complete, coherent invocation counts (its run
    and end records, unique and matching inv/cpl pairs, summaries whose
    counts reconcile, a fill's step reconciled with its histogram and rate);
    one complete invocation per point, never pooled with another attempt."""

    def lookups(self, h, durs, attempt=1):
        return h.op('LayoutStore.Stat', 'measure', 'n300000', 300000, 1, durs, attempt=attempt)

    def test_a_truncated_measure_with_an_unmatched_invocation_is_not_judged(self):
        h = self.lookups(Hist(), [500_000])
        h.rec('measure', 'n300000', k='inv', id=99999, op='LayoutStore.Stat', phase='measure', point='n300000', n=300000, c=1, t_ns=1)
        h.truncate('measure', 'n300000')
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n300000', 'lookup', 1)
        self.assertEqual(r['count'], NR)
        self.assertTrue(any('not judged' in j and 'no end record' in j and 'unmatched' in j for j in r['judged']), r['judged'])

    def test_an_unmatched_invocation_alone_makes_it_incomplete(self):
        h = self.lookups(Hist(), [500_000] * 10)
        h.rec('measure', 'n300000', k='inv', id=99999, op='LayoutStore.Stat', phase='measure', point='n300000', n=300000, c=1, t_ns=1)
        t = mt.build(mt.load(h.write()))
        self.assertEqual(row(t, 'n300000', 'lookup', 1)['count'], NR)

    def test_repeated_complete_attempts_are_not_pooled(self):
        h = self.lookups(Hist(), [1 * MS] * 10)
        self.lookups(h, [3 * MS] * 10, attempt=2)
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n300000', 'lookup', 1)
        self.assertEqual(r['count'], NR)
        self.assertTrue(any('2 complete attempts' in j for j in r['judged']), r['judged'])

    def test_a_failed_attempt_then_a_complete_one_uses_the_complete_one_alone(self):
        h = self.lookups(Hist(), [1 * MS] * 7)
        h.truncate('measure', 'n300000')
        self.lookups(h, [3 * MS] * 10, attempt=2)
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n300000', 'lookup', 1)
        self.assertEqual((r['count'], r['p50_ns']), (10, 3 * MS))

    def test_a_summary_whose_count_conflicts_makes_it_incomplete(self):
        h = self.lookups(Hist(), [500_000] * 10)
        h.summarize('LayoutStore.Stat', 'measure', 'n300000', 300000, 1, [500_000] * 9)
        t = mt.build(mt.load(h.write()))
        self.assertEqual(row(t, 'n300000', 'lookup', 1)['count'], NR)

    def test_a_fill_whose_step_disagrees_with_its_histogram_is_not_judged(self):
        h = Hist().op('LayoutStore.Create', 'fill', 'n300000', 300000, 64, [2 * MS] * 10,
                      sub={'Blobs.Put': lambda d: d // 2, 'Filer.CreateEntry': lambda d: d // 2})
        base = dict(op='LayoutStore.Create', phase='fill', point='n300000', n=300000, c=64)
        h.rec('fill', 'n300000', k='hist', field='dur_ns', count=10, buckets=[], outcomes={'ok': 9, 'unknown': 1}, **base)
        h.rec('fill', 'n300000', k='rate', done=10, total=10, t_ns=1, **base)
        h.rec('fill', 'n300000', k='step', point='n300000', target=300000, present=0, attempted=10, ok=10, refused=0, unknown=0, c=64,
              wall_ns=1, present_after=300000, established=True)
        t = mt.build(mt.load(h.write()))
        r = row(t, 'n300000', 'create (metadata, CreateEntry)', 64)
        self.assertEqual(r['count'], NR)
        self.assertTrue(any('histogram' in j for j in r['judged']), r['judged'])

    def test_a_fill_not_established_is_not_judged(self):
        h = Hist().op('LayoutStore.Create', 'fill', 'n300000', 300000, 64, [2 * MS] * 10)
        base = dict(op='LayoutStore.Create', phase='fill', point='n300000', n=300000, c=64)
        h.rec('fill', 'n300000', k='hist', field='dur_ns', count=10, buckets=[], outcomes={'ok': 10}, **base)
        h.rec('fill', 'n300000', k='rate', done=10, total=10, t_ns=1, **base)
        h.rec('fill', 'n300000', k='step', point='n300000', target=300000, present=0, attempted=10, ok=10, refused=0, unknown=0, c=64,
              wall_ns=1, present_after=299999, established=False)
        t = mt.build(mt.load(h.write()))
        self.assertEqual(row(t, 'n300000', 'create (whole, with the needle)', 64)['count'], NR)


class Outcomes(unittest.TestCase):
    """Review item 4: one distribution per outcome. A prediction for a
    successful operation reads its ok samples only; refused and unknown get
    their own rows; a sub-call is filtered by its own outcome."""

    def test_fast_unknown_lookups_do_not_make_a_fast_ok_p99(self):
        h = Hist().op('LayoutStore.Stat', 'measure', 'n300000', 300000, 1, [200_000] * 99, outcome='unknown')
        h.op('LayoutStore.Stat', 'measure', 'n300000', 300000, 1, [40 * MS])
        t = mt.build(mt.load(h.write()))
        ok, unk = row(t, 'n300000', 'lookup', 1), row(t, 'n300000', 'lookup', 1, 'unknown')
        self.assertEqual((ok['count'], ok['p99_ns']), (1, 40 * MS))
        self.assertEqual((unk['count'], unk['p99_ns']), (99, 200_000))
        # the ok p99 of 40 ms is judged OFF vs c = 1 lookup p99 < 5 ms; the unknown row is not judged
        self.assertTrue(any('OFF' in j and 'p99' in j for j in ok['judged']), ok['judged'])
        self.assertFalse(any('OFF' in j for j in unk['judged']), unk['judged'])

    def test_a_sub_call_is_filtered_by_its_own_outcome(self):
        sub = {'Blobs.Put': lambda d: MS, 'Filer.CreateEntry': lambda d: d - MS}
        h = Hist().op('LayoutStore.Create', 'fill', 'n300000', 300000, 64, [2 * MS] * 10, sub=sub)
        h.op('LayoutStore.Create', 'fill', 'n300000', 300000, 64, [51 * MS] * 10, outcome='refused', sub=sub)
        t = mt.build(mt.load(h.write()))
        ok = row(t, 'n300000', 'create (metadata, CreateEntry)', 64)
        ref = row(t, 'n300000', 'create (metadata, CreateEntry)', 64, 'refused')
        self.assertEqual((ok['count'], ok['p99_ns']), (10, MS))
        self.assertEqual((ref['count'], ref['p99_ns']), (10, 50 * MS))

    def test_cas_refusals_at_c64_have_their_own_row_and_the_ok_row_is_successes_only(self):
        h = Hist().op('LayoutStore.UpdateHead', 'measure', 'n300000', 300000, 64, [2 * MS] * 10)
        h.op('LayoutStore.UpdateHead', 'measure', 'n300000', 300000, 64, [9 * MS] * 30, outcome='refused')
        t = mt.build(mt.load(h.write()))
        ok = row(t, 'n300000', 'HEAD conditional update', 64)
        ref = row(t, 'n300000', 'HEAD conditional update', 64, 'refused')
        self.assertEqual((ok['count'], ok['p50_ns'], ref['count'], ref['p50_ns']), (10, 2 * MS, 30, 9 * MS))
        self.assertEqual(ok['refused_share'], '0.7500')
        self.assertTrue(any('refused path no slower' in j for j in ref['judged']), ref['judged'])

    def test_the_stale_path_is_its_refused_row(self):
        h = Hist().op('LayoutStore.UpdateHead', 'measure', 'n300000', 300000, 1, [2 * MS] * 10)
        h.op('LayoutStore.UpdateHead', 'measure', 'n300000', 300000, 1, [MS] * 5, outcome='refused', variant='stale')
        t = mt.build(mt.load(h.write()))
        st = row(t, 'n300000', 'HEAD update, stale gen (refused path)', 1, 'refused')
        self.assertEqual((st['count'], st['p50_ns']), (5, MS))
        self.assertIsNone(row(t, 'n300000', 'HEAD update, stale gen (refused path)', 1))


class Coverage(unittest.TestCase):
    """Review item 7: a fit or a 'none' crossing is a statement about the
    whole ladder: unavailable until every intended point is present, with
    the missing points shown."""

    def ladder(self, skip):
        h = Hist()
        for n in (1_000_000, 3_000_000, 10_000_000, 30_000_000):
            p = 'n%d' % n
            if n == skip:  # the point's measure ran, without lookups
                h.op('LayoutStore.UpdateHead', 'measure', p, n, 1, [2 * MS] * 10, sub={'Filer.UpdateEntry': lambda d: d})
                continue
            h.op('LayoutStore.Stat', 'measure', p, n, 1, [int(200_000 * (n / 1e6) ** 0.05)] * 20, sub={'Filer.LookupEntry': lambda d: d})
        return mt.build(mt.load(h.write()))

    def test_four_intended_points_with_one_lookup_missing_give_no_exponent_and_no_none_crossing(self):
        t = self.ladder(skip=10_000_000)
        f = [x for x in t['fits'] if x['measure'] == 'lookup' and x['c'] == 1 and x['stat'] == 'p50'][0]
        self.assertTrue(str(f['exponent']).startswith('not available'), f)
        self.assertIn('n10000000', ' '.join(f['judged']) + str(f['points']))
        c = [x for x in t['ceilings'] if x['measure'] == 'lookup' and x['c'] == 1 and x['outcome'] == 'ok'][0]
        self.assertNotEqual(c['first_n'], 'none')
        self.assertIn('n10000000', str(c['first_n']))

    def test_the_complete_ladder_is_fitted_and_shows_none(self):
        t = self.ladder(skip=None)
        f = [x for x in t['fits'] if x['measure'] == 'lookup' and x['c'] == 1 and x['stat'] == 'p50'][0]
        self.assertIsInstance(f['exponent'], float)
        c = [x for x in t['ceilings'] if x['measure'] == 'lookup' and x['c'] == 1 and x['outcome'] == 'ok'][0]
        self.assertEqual(c['first_n'], 'none')

    def test_the_intended_ladder_can_be_given(self):
        h = Hist()
        for n in (1_000_000, 3_000_000, 10_000_000):
            h.op('LayoutStore.Stat', 'measure', 'n%d' % n, n, 1, [500_000] * 20, sub={'Filer.LookupEntry': lambda d: d})
        t = mt.build(mt.load(h.write()), ladder=[1_000_000, 3_000_000, 10_000_000, 30_000_000])
        f = [x for x in t['fits'] if x['measure'] == 'lookup' and x['c'] == 1 and x['stat'] == 'p50'][0]
        self.assertTrue(str(f['exponent']).startswith('not available'), f)


class Fits(unittest.TestCase):
    def test_loglog_exponent_and_r2(self):
        pts = [(n, 3.0 * n ** 0.5) for n in (1e6, 3e6, 1e7, 3e7)]
        e, r2 = mt.fit_loglog(pts)
        self.assertAlmostEqual(e, 0.5, places=9)
        self.assertAlmostEqual(r2, 1.0, places=9)

    def test_ladder_fit_flags_an_exponent_past_its_prediction(self):
        h = Hist()
        for n in (1_000_000, 3_000_000, 10_000_000):
            d = int(200_000 * (n / 1e6) ** 0.5)  # exponent 0.5: predicted < 0.1
            h.op('LayoutStore.Stat', 'measure', 'n%d' % n, n, 1, [d] * 20)
        t = mt.build(mt.load(h.write()))
        f = [x for x in t['fits'] if x['measure'] == 'lookup' and x['c'] == 1 and x['stat'] == 'p50'][0]
        self.assertAlmostEqual(f['exponent'], 0.5, places=2)
        self.assertTrue(any('OFF' in j for j in f['judged']), f)


if __name__ == '__main__':
    unittest.main()
