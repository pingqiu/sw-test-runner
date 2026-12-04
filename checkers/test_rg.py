"""Controls of RG, resource growth over a soak's samples (packs/v3block
sample_resources.go: one resource_sample observe record per holder and per
volume each interval). Each red control is a seeded history RG must catch:
a steady leak, a WAL that never drains, a store file allocated beyond its
size; the green one is every series on a plateau. A series with too few
samples after the warm-up is never read as bounded."""
import contextlib
import io
import json
import tempfile
import unittest
from pathlib import Path

import history_check as hc

MiB = 1 << 20
H = 3600 * 10**9   # one hour in ns


class RGHist:
    """A synthetic history as the sampler writes it: each tick, one holder
    sample per holder and one volume sample per volume, then the end."""

    def __init__(self):
        self.recs = []

    def _add(self, r):
        r['seq'] = len(self.recs) + 1
        self.recs.append(r)

    def sample(self, t_ns, kind, result):
        self._add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sample', 'mono_ns': t_ns,
                   'volume': result.get('volume'), 'result': dict(result, kind=kind)})
        return self

    def run(self, hours, every_min=5, holders=('blockvolume-a-v01',), volumes=('v01',), **series):
        """series: name -> f(hours) -> value (None: not measured); names
        rss, heap, fds, threads, wal, objects, allocated, apparent."""
        def val(name, t, default):
            f = series.get(name)
            return default if f is None else f(t)
        n = int(hours * 60 / every_min)
        for i in range(n + 1):
            t = i * every_min / 60.0
            ns = int(t * H) + 1000
            for h in holders:
                self.sample(ns, 'holder', {'holder': h, 'volume': 'v01', 'pid': 4242, 'start': '777',
                                           'rss_bytes': val('rss', t, 40 * MiB), 'heap_inuse_bytes': val('heap', t, 10 * MiB),
                                           'heap_sys_bytes': 16 * MiB, 'fds': val('fds', t, 40), 'threads': val('threads', t, 12),
                                           'wal_retained_lsns': val('wal', t, sawtooth(t)),
                                           'store_apparent_bytes': val('apparent', t, 512 * MiB),
                                           'store_allocated_bytes': val('allocated', t, 300 * MiB), 'absent': {}})
            for v in volumes:
                self.sample(ns, 'volume', {'volume': v, 'objects': val('objects', t, 140), 'store_dir': v + '-0123abcd', 'absent': {}})
        return self

    def end(self):
        self._add({'kind': 'end', 'mono_ns': self.recs[-1]['mono_ns'] + 1 if self.recs else 1, 'result': {'open_invocations': 0}})
        return self

    def lines(self):
        return [json.dumps(r) for r in self.recs]


def sawtooth(t):
    """A WAL that fills for 25 min and drains to its floor, every 30 min."""
    phase = (t * 60) % 30
    return int(phase * 40) if phase < 25 else 0


def plateau(top, noise=0):
    """Rises over the first hour, then flat (with a small wobble)."""
    return lambda t: int(top * min(t, 1.0) + (noise if int(t * 12) % 2 else -noise))


def rg_pass_history():
    """The green history: 24 h, every series on a plateau, the WAL draining."""
    return RGHist().run(24, rss=plateau(40 * MiB, MiB // 4), heap=plateau(10 * MiB, MiB // 8), fds=plateau(40, 1), threads=plateau(12),
                        objects=plateau(140, 2)).end()


def rg(h):
    return hc.check(h.lines())['RG']


class RG(unittest.TestCase):
    def test_plateau_passes(self):
        v = rg(rg_pass_history())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['judged'], 6)   # rss, heap_inuse, fds, threads, wal of the holder; objects of the volume
        text = ' '.join(v['findings'])
        for key in ('rss', 'heap_inuse', 'fds', 'threads', 'wal', 'objects'):
            self.assertIn(key, text)

    def test_red_seeded_rss_leak_fails(self):
        # +5 MiB/h, steady: slope above 2 MiB/h and every 4 h window above the one before.
        v = rg(RGHist().run(24, rss=lambda t: int(30 * MiB + 5 * MiB * t), heap=plateau(10 * MiB), fds=plateau(40), threads=plateau(12),
                            objects=plateau(140)).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        bad = [f for f in v['findings'] if 'UNBOUNDED' in f]
        self.assertEqual(len(bad), 1, v['findings'])
        self.assertIn('rss blockvolume-a-v01', bad[0])
        self.assertIn('5', bad[0])

    def test_a_steep_rise_that_levels_off_is_bounded(self):
        # Rises 6 MiB/h for the first 12 h, then flat: the slope over hours
        # 1-24 is above the bound (about 2.8 MiB/h), but the last 4 h are not
        # above every earlier window: bounded.
        v = rg(RGHist().run(24, rss=lambda t: int(30 * MiB + 6 * MiB * min(t, 12)), heap=plateau(10 * MiB), fds=plateau(40),
                            threads=plateau(12), objects=plateau(140)).end())
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_red_fd_and_object_growth_fail(self):
        v = rg(RGHist().run(24, rss=plateau(40 * MiB), heap=plateau(10 * MiB), fds=lambda t: 40 + int(3 * t), threads=plateau(12),
                            objects=lambda t: 140 + int(25 * t)).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        text = ' '.join(f for f in v['findings'] if 'UNBOUNDED' in f)
        self.assertIn('fds blockvolume-a-v01', text)
        self.assertIn('objects v01', text)

    def test_too_few_samples_is_unknown_never_pass(self):
        # 1.5 h: the warm-up and half an hour; nothing judged.
        v = rg(RGHist().run(1.5, rss=plateau(40 * MiB), heap=plateau(10 * MiB), fds=plateau(40), threads=plateau(12), objects=plateau(140)).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertEqual(v['judged'], 0)
        # No samples at all.
        v = rg(RGHist().sample(1000, 'other', {}).end())
        self.assertNotEqual(v['verdict'], 'PASS', v)

    def test_null_values_are_not_samples(self):
        # A holder whose values were not read (null): its series has no
        # points; with no judged series of a kind, RG is UNKNOWN.
        v = rg(RGHist().run(24, rss=lambda t: None, heap=lambda t: None, fds=lambda t: None, threads=lambda t: None, wal=lambda t: None,
                            allocated=lambda t: None, objects=plateau(140)).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_sawtooth_wal_that_drains_passes_one_that_never_drains_fails(self):
        base = dict(rss=plateau(40 * MiB), heap=plateau(10 * MiB), fds=plateau(40), threads=plateau(12), objects=plateau(140))
        self.assertEqual(rg(RGHist().run(24, wal=sawtooth, **base).end())['verdict'], 'PASS')
        # Drains for the first 10 h, then stays between 900 and 1000 LSNs: the
        # last windows never come back near the floor.
        stuck = lambda t: sawtooth(t) if t < 10 else 900 + int((t * 60) % 10) * 10
        v = rg(RGHist().run(24, wal=stuck, **base).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('wal blockvolume-a-v01', ' '.join(f for f in v['findings'] if 'never' in f))

    def test_red_store_allocated_beyond_its_size_fails(self):
        v = rg(RGHist().run(24, rss=plateau(40 * MiB), heap=plateau(10 * MiB), fds=plateau(40), threads=plateau(12), objects=plateau(140),
                            allocated=lambda t: 600 * MiB if t > 20 else 300 * MiB).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('allocated', ' '.join(v['findings']))


class RGGates(unittest.TestCase):
    """RG decides the exit code only where a scenario names it (NAMED_ONLY)."""

    def main(self, h, *argv):
        with tempfile.TemporaryDirectory() as d:
            p = Path(d) / 'history.jsonl'
            p.write_text('\n'.join(h.lines()) + '\n', encoding='utf-8')
            out, err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                code = hc.main([str(p)] + list(argv))
            return code, out.getvalue(), err.getvalue()

    def test_named_rg_gates(self):
        code, out, err = self.main(rg_pass_history(), '--checkers', 'RG', '--only')
        self.assertEqual(code, 0, out + err)
        self.assertIn('RG PASS', out)
        leak = RGHist().run(24, rss=lambda t: int(30 * MiB + 5 * MiB * t), heap=plateau(10 * MiB), fds=plateau(40), threads=plateau(12),
                            objects=plateau(140)).end()
        code, out, err = self.main(leak, '--checkers', 'RG', '--only')
        self.assertEqual(code, 1, out + err)
        self.assertIn('RG FAIL', out)

    def test_rg_unnamed_decides_nothing(self):
        self.assertIn('RG', hc.NAMED_ONLY)
        code, out, err = self.main(RGHist().end(), '--checkers', 'C0', '--only')
        self.assertIn('RG UNKNOWN (not named)', out)


class RGRefined(unittest.TestCase):
    """The review's four refinements: the late slope, the coverage behind a
    verdict, blockmaster named as not covered, the store cap's one-block
    tolerance."""

    base = dict(rss=plateau(40 * MiB), heap=plateau(10 * MiB), fds=plateau(40), threads=plateau(12), objects=plateau(140))

    def run_with(self, **over):
        series = dict(self.base)
        series.update(over)
        return rg(RGHist().run(24, **series).end())

    def test_red_slow_leak_under_an_early_spike_fails(self):
        # 2.5 MiB/h with a 30 MiB heap spike over hours 12-16: that window's
        # mean is above the last one's, which the old plateau test read as
        # bounded. Whole-span slope about 2.7 MiB/h, the last 8 h's 2.5 MiB/h
        # (above half the bound): UNBOUNDED.
        v = self.run_with(heap=lambda t: int(30 * MiB + 2.5 * MiB * t + (30 * MiB if 12 <= t < 16 else 0)))
        self.assertEqual(v['verdict'], 'FAIL', v)
        bad = [f for f in v['findings'] if 'UNBOUNDED' in f]
        self.assertEqual(len(bad), 1, v['findings'])
        self.assertIn('heap_inuse blockvolume-a-v01', bad[0])
        self.assertIn('last 8 h', bad[0])

    def test_a_rise_that_levels_off_passes_on_its_late_slope(self):
        # 6 MiB/h for 12 h, then flat: whole-span slope above the bound, the
        # last 8 h's near 0: bounded.
        v = self.run_with(rss=lambda t: int(30 * MiB + 6 * MiB * min(t, 12)))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('levels off', ' '.join(v['findings']))

    def test_a_pass_states_its_coverage(self):
        # Two holders (one judged over 24 h, one only 1.5 h) and two volumes.
        h = RGHist().run(24, holders=('blockvolume-a-sv',), volumes=('sv', 'v01'), **self.base)
        short = RGHist().run(1.5, holders=('blockvolume-a-v02',), volumes=(), **self.base)
        last = h.recs[-1]['mono_ns']
        for r in short.recs:   # after the long run on the history's clock
            h._add(dict(r, mono_ns=last + r['mono_ns']))
        v = rg(h.end())
        self.assertEqual(v['verdict'], 'PASS', v)
        cov = v['coverage']
        self.assertEqual(cov['rss'], {'judged': 1, 'owners': ['blockvolume-a-sv pid 4242 start 777'], 'not_judged': 1})
        self.assertEqual(cov['objects'], {'judged': 2, 'owners': ['sv', 'v01'], 'not_judged': 0})
        text = ' '.join(v['findings'])
        self.assertIn('coverage: rss judged on 1 series (blockvolume-a-sv pid 4242 start 777)', text)
        self.assertIn('n = 1', text)

    def test_blockmaster_is_named_not_covered(self):
        v = rg(rg_pass_history())
        self.assertIn('blockmaster: not covered by this run', ' '.join(v['findings']))
        self.assertIn('blockmaster', v['coverage']['not_covered'])
        # Named on a FAIL too.
        v = self.run_with(rss=lambda t: int(30 * MiB + 5 * MiB * t))
        self.assertIn('blockmaster: not covered by this run', ' '.join(v['findings']))

    def test_store_cap_allows_one_filesystem_block(self):
        apparent = 512 * MiB
        # No block size recorded: 4096 assumed, and said.
        v = self.run_with(allocated=lambda t: apparent + 4096)
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('4096 assumed', ' '.join(v['findings']))
        v = self.run_with(allocated=lambda t: apparent + 2 * 4096 if t > 20 else apparent)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('allocated beyond its size', ' '.join(v['findings']))
        # A recorded block size is the tolerance.
        h = RGHist().run(24, allocated=lambda t: apparent + 1024, **self.base)
        for r in h.recs:
            if r['result'].get('kind') == 'holder':
                r['result']['store_block_bytes'] = 512
        self.assertEqual(rg(h.end())['verdict'], 'FAIL')
        h = RGHist().run(24, allocated=lambda t: apparent + 512, **self.base)
        for r in h.recs:
            if r['result'].get('kind') == 'holder':
                r['result']['store_block_bytes'] = 512
        self.assertEqual(rg(h.end())['verdict'], 'PASS')


class RGCapCoverage(unittest.TestCase):
    """The store cap is judged on its own evidence: a run whose samples never
    hold both the allocated and the apparent bytes has not judged it."""

    base = RGRefined.base

    def test_complete_cap_passes_exceeded_fails_missing_is_unknown(self):
        self.assertEqual(rg(RGHist().run(24, **self.base).end())['verdict'], 'PASS')
        over = rg(RGHist().run(24, allocated=lambda t: 600 * MiB, **self.base).end())
        self.assertEqual(over['verdict'], 'FAIL', over)
        # Every growth series bounded, the allocated bytes never read: UNKNOWN, never PASS.
        v = rg(RGHist().run(24, allocated=lambda t: None, **self.base).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('store cap', ' '.join(v['findings']))
        self.assertEqual(v['coverage']['store_cap']['judged'], 0)


def restarted(period_h, f):
    """Holder samples re-keyed as a process restarted every period_h hours:
    a new pid each lifetime, f(hours into the lifetime) its value."""
    def pid(t):
        return 4000 + int(t // period_h)
    return pid, lambda t: f(t % period_h)


class RGLifetimes(unittest.TestCase):
    """A holder's series is one process lifetime (name, pid, start): a
    restart starts a new series with its own warm-up."""

    base = RGRefined.base

    def hist(self, period_h, f):
        pid, val = restarted(period_h, f)
        h = RGHist().run(24, **dict(self.base, rss=val))
        for r in h.recs:
            res = r['result']
            if res.get('kind') == 'holder':
                t = (r['mono_ns'] - 1000) / H
                res['pid'], res['start'] = pid(t), str(100 + int(t // period_h))
        return h.end()

    def test_red_a_leak_hidden_by_restarts_fails_per_lifetime(self):
        # +5 MiB/h within each 6 h lifetime, back to 30 MiB at each restart:
        # keyed by name alone the sawtooth's slope is near 0; per lifetime it
        # is 5 MiB/h.
        v = rg(self.hist(6, lambda u: int(30 * MiB + 5 * MiB * u)))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertGreaterEqual(len([f for f in v['findings'] if 'UNBOUNDED: rss blockvolume-a-v01 pid' in f]), 3, v['findings'])

    def test_each_lifetime_has_its_own_warm_up(self):
        v = rg(self.hist(12, lambda u: int(40 * MiB)))
        self.assertEqual(v['verdict'], 'PASS', v)
        owners = v['coverage']['rss']['owners']
        self.assertEqual(owners, ['blockvolume-a-v01 pid 4000 start 100', 'blockvolume-a-v01 pid 4001 start 101'])
        self.assertEqual(v['coverage']['rss']['not_judged'], 1)
        # The second lifetime begins at hour 12: its judged span starts at 13
        # (the sample at hour 24 is a third lifetime's first, too short).
        self.assertIn('rss blockvolume-a-v01 pid 4001 start 101: slope', ' '.join(v['findings']))
        self.assertIn('hours 13.0-23.9', ' '.join(f for f in v['findings'] if 'rss blockvolume-a-v01 pid 4001' in f))


if __name__ == '__main__':
    unittest.main()
