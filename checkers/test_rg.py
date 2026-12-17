"""Controls of RG, resource growth over a soak's samples (packs/v3block
sample_resources.go: one resource_sample observe record per holder and per
volume each interval). Each red control is a seeded history RG must catch:
a steady leak, a WAL that never drains, a store file allocated beyond its
size; the green one is every series on a plateau. A series with too few
samples after the warm-up is never read as bounded."""
import contextlib
import io
import itertools
import json
import tempfile
import unittest
from pathlib import Path

import history_check as hc

MiB = 1 << 20
H = 3600 * 10**9   # one hour in ns


_TOKENS = itertools.count(1)   # every synthetic sampler start its own token


class RGHist:
    """A synthetic history as the sampler writes it: each tick, one holder
    sample per holder and one volume sample per volume, then the end."""

    def __init__(self):
        self.recs = []
        self.started = False
        self.ticks = 0   # sweeps so far: a later sampler's ticks follow them

    def start(self, legacy=False):
        """The sampler's start record (its scope begins here), with its
        start_token; the sampler's end record carries the same token. A
        legacy sampler's start and end carry none."""
        t = self.recs[-1]['mono_ns'] + 1 if self.recs else 1
        self.token = None if legacy else 'tok-%d' % next(_TOKENS)
        res = {'until': ['gen_coverage', 'session_end']}
        if self.token:
            res['start_token'] = self.token
        self._add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sampling_start', 'mono_ns': t, 'result': res})
        self.started = True
        return self

    def op(self, t_ns, volume, verb='v3_op_write', args=None):
        """One operation on volume: its invoke and completion."""
        inv = {'kind': 'invoke', 'client': 'gen', 'op': 'Volume.Write', 'verb': verb, 'volume': volume, 'mono_ns': t_ns, 'result': {}}
        if args is not None:
            inv['args'] = args
        self._add(inv)
        self._add({'kind': 'complete', 'client': 'gen', 'op': 'Volume.Write', 'verb': verb, 'volume': volume, 'of': self.recs[-1]['seq'],
                   'outcome': 'ok', 'mono_ns': t_ns, 'result': {}})
        return self

    def activity(self, t_ns, verb, volume, result=None):
        """One session record (observe verb) on volume."""
        self._add({'kind': 'observe', 'client': 'c1', 'verb': verb, 'volume': volume, 'mono_ns': t_ns, 'result': result or {}})
        return self

    def checkpoint(self, t_ns, volume, name, retain=False, incomplete=False):
        """A session checkpoint cycle on volume, as the session writes it:
        its guest sync (a session_step naming the checkpoint), its snapshot
        invoke (args name; none when the cycle is incomplete), a retention
        (a retain invoke and its checkpoint_retire record) when retain, then
        its checkpoint_cycle record naming it."""
        self.activity(t_ns, 'session_step', volume, {'step': 'sync', 'checkpoint': name})
        if not incomplete:
            self.op(t_ns, volume, verb='snapshot', args={'name': name})
            if retain:
                self.op(t_ns, volume, verb='retain', args={'timeout_seconds': 60})
                self.activity(t_ns, 'checkpoint_retire', volume, {'retirement_path': 'retention', 'checkpoint': name, 'outcome': 'ok'})
        return self.activity(t_ns, 'checkpoint_cycle', volume, {'name': name, 'outcome': 'incomplete' if incomplete else 'ok'})

    def session(self, stop):
        """A session_end record (stopped_by stop) at the history's current end."""
        t = self.recs[-1]['mono_ns'] + 1 if self.recs else 1
        self._add({'kind': 'observe', 'client': 'c1', 'verb': 'session_end', 'volume': 'sv', 'mono_ns': t,
                   'result': {'outcome': 'ok' if stop != 'the session bound' else 'unknown', 'stopped_by': stop}})
        return self

    def _add(self, r):
        r['seq'] = len(self.recs) + 1
        self.recs.append(r)

    def sample(self, t_ns, kind, result):
        self._add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sample', 'mono_ns': t_ns,
                   'volume': result.get('volume'), 'result': dict(result, kind=kind)})
        return self

    def run(self, hours, every_min=5, holders=('blockvolume-a-v01',), volumes=('v01',), per_owner=None, ledger_unread=None, t0_h=0.0,
            load=None, load_volume='v01', master=None, activity=None, **series):
        """series: name -> f(hours) -> value (None: not measured); names
        rss, heap, fds, threads, wal, objects, allocated, apparent.
        per_owner: holder or volume -> {name: f} over series for that owner
        alone, and the sample's own fields ('state', 'pid', ...) as f.
        ledger_unread: f(hours) -> True at the sweeps whose holders'
        enumeration (the ownership ledger) went unread: a ledger record.
        t0_h: the hour this run's first sample is taken at (a later
        sampler continues the clock); every f reads the absolute hour.
        load: f(hours) -> the generator operations each tick (an invoke and
        its completion on load_volume), one a tick by default, or
        {volume: f} for several volumes: the run's load, which RG reads
        beside the series.
        master: f(hours) -> the blockmaster sample's fields (rss_bytes,
        authority_apparent_bytes, ...) each tick, or None: no master sample.
        activity: {verb: f(hours) -> records each tick} of a session on
        v01 (session_step records; checkpoint_cycle as a full cycle: its
        snapshot invoke named and its record naming it)."""
        per_owner = per_owner or {}
        owner = [None]
        if not self.started:
            self.start()

        def val(name, t, default):
            f = per_owner.get(owner[0], {}).get(name, series.get(name))
            return default if f is None else f(t)
        n = int(hours * 60 / every_min)
        tick0 = self.ticks
        self.ticks += n + 1
        for i in range(n + 1):
            t = t0_h + i * every_min / 60.0
            ns = int(t * H) + 1000
            for vol, f in (load.items() if isinstance(load, dict) else [(load_volume, load)]):
                for _ in range(f(t) if f else 1):
                    self.op(ns, vol)
            for verb, f in sorted((activity or {}).items()):
                for j in range(f(t)):
                    if verb == 'checkpoint_cycle':
                        self.checkpoint(ns, 'v01', 'cp-%d-%d' % (tick0 + i, j))
                    else:
                        self.activity(ns, verb, 'v01')
            if master:
                self.sample(ns, 'master', dict({'name': 'blockmaster', 'tick': tick0 + i + 1, 'state': 'active', 'pid': 5000, 'start': '900',
                                                'unread': [], 'absent': {}}, **master(t)))
            if ledger_unread and ledger_unread(t):
                self.sample(ns, 'ledger', {'tick': tick0 + i + 1, 'state': 'unread', 'why': 'the ownership ledger: exit 1'})
            for h in holders:
                owner[0] = h
                extra = {k: f(t) for k, f in per_owner.get(h, {}).items() if k in ('state', 'pid', 'start', 'unread', 'volume')}
                if 'state' in extra and extra['state'] is None:
                    del extra['state']   # a legacy sample: no state
                self.sample(ns, 'holder', dict({'holder': h, 'volume': 'v01', 'tick': tick0 + i + 1, 'pid': 4242, 'start': '777',
                                           'rss_bytes': val('rss', t, 40 * MiB), 'heap_inuse_bytes': val('heap', t, 10 * MiB),
                                           'heap_sys_bytes': 16 * MiB, 'fds': val('fds', t, 40), 'threads': val('threads', t, 12),
                                           'wal_retained_lsns': val('wal', t, sawtooth(t)),
                                           'store_apparent_bytes': val('apparent', t, 512 * MiB),
                                           'store_allocated_bytes': val('allocated', t, 300 * MiB), 'absent': {}}, **extra))
            for v in volumes:
                owner[0] = v
                extra = {k: f(t) for k, f in per_owner.get(v, {}).items() if k in ('state', 'unread')}
                self.sample(ns, 'volume', dict({'volume': v, 'tick': tick0 + i + 1, 'objects': val('objects', t, 140), 'store_dir': v + '-0123abcd', 'absent': {}}, **extra))
        return self

    def end(self, stopped_by='until', session_stop='planned duration', sampler_end=True, history_end=True):
        """The run's end: the generator's and the session's end records,
        the sampler's (stopped_by; none when sampler_end is False), then
        the history's end."""
        t = self.recs[-1]['mono_ns'] + 1 if self.recs else 1
        if session_stop is not None:
            self._add({'kind': 'observe', 'client': 'gen', 'verb': 'gen_coverage', 'mono_ns': t, 'result': {}})
            self._add({'kind': 'observe', 'client': 'c1', 'verb': 'session_end', 'volume': 'sv', 'mono_ns': t,
                       'result': {'outcome': 'ok' if session_stop != 'the session bound' else 'unknown', 'stopped_by': session_stop}})
        if sampler_end:
            self._add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sampling_end', 'mono_ns': t,
                       'result': {'samples': 289, 'stopped_by': stopped_by, 'until': ['gen_coverage', 'session_end'],
                                  'start_token': getattr(self, 'token', None)}})
        self.started = False   # a later run starts another sampler
        if history_end:
            self._add({'kind': 'end', 'mono_ns': t + 1, 'result': {'open_invocations': 0}})
        return self

    def lines(self):
        return [json.dumps(r) for r in self.recs]


def merge_in(h, extra):
    """h with the records extra (built in a scratch history) merged in by
    the clock, every record renumbered and each completion's reference
    repaired by the old-to-new seq map. Records at the same time keep h's
    first."""
    off = 10 ** 9
    extra = [dict(r, seq=r['seq'] + off, **({'of': r['of'] + off} if 'of' in r else {})) for r in extra]
    merged = sorted(h.recs + extra, key=lambda r: r['mono_ns'])
    remap = {}
    out = []
    for i, r in enumerate(merged, 1):
        remap[r['seq']] = i
        out.append(dict(r, seq=i))
    for r in out:
        if 'of' in r:
            r['of'] = remap[r['of']]
    h.recs = out
    return h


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
        for r in short.recs:   # after the long run on the history's clock, the same sampler (its samples alone)
            if r.get('verb') != 'resource_sampling_start' and r['kind'] not in ('invoke', 'complete'):
                h._add(dict(r, mono_ns=last + r['mono_ns']))
        v = rg(h.end())
        self.assertEqual(v['verdict'], 'PASS', v)
        cov = v['coverage']
        # Each judged series also carries its load comparison (coverage.load).
        drop = lambda c: {k: v for k, v in c.items() if k != 'load'}
        self.assertEqual(drop(cov['rss']), {'judged': 1, 'owners': ['blockvolume-a-sv pid 4242 start 777'], 'not_judged': 1})
        self.assertEqual(drop(cov['objects']), {'judged': 2, 'owners': ['sv', 'v01'], 'not_judged': 0, 'excluded_late_delete': 0})
        self.assertTrue(all(d['comparable'] for d in cov['rss']['load'].values()), cov['rss'])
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


class RGOwnerObligations(unittest.TestCase):
    """Every lifetime the sampler saw active owes its evidence: one owner's
    complete series is no proof for another's. Positively stopped or absent
    owners owe nothing; an owner whose values or identity went unread is
    uncovered (UNKNOWN) beyond RG_MAX_UNREAD_FRACTION of its samples."""

    base = RGRefined.base
    holders = ('blockvolume-a-v01', 'blockvolume-b-v02')
    unread_memory = {'rss': lambda t: None, 'heap': lambda t: None, 'unread': lambda t: ['heap_inuse_bytes', 'rss_bytes']}

    def run_with(self, per_owner, volumes=('v01',)):
        return rg(RGHist().run(24, holders=self.holders, volumes=volumes, per_owner=per_owner, **self.base).end())

    def test_red_an_active_holder_with_unread_memory_is_unknown(self):
        # a-v01 complete and bounded; b-v02 active (its identity read), its memory never read.
        v = self.run_with({'blockvolume-b-v02': dict(self.unread_memory, state=lambda t: 'active')})
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('blockvolume-b-v02 pid 4242 start 777', ' '.join(v['findings']))
        self.assertIn('rss_bytes', ' '.join(v['findings']))

    def test_a_positively_stopped_holder_owes_nothing(self):
        stopped = {k: (lambda t: None) for k in ('rss', 'heap', 'fds', 'threads', 'wal', 'allocated', 'apparent', 'pid', 'start')}
        v = self.run_with({'blockvolume-b-v02': dict(stopped, state=lambda t: 'stopped')})
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_red_a_holder_whose_identity_went_unread_is_unknown(self):
        unread = {k: (lambda t: None) for k in ('rss', 'heap', 'fds', 'threads', 'wal', 'allocated', 'apparent', 'pid', 'start')}
        v = self.run_with({'blockvolume-b-v02': dict(unread, state=lambda t: 'unread')})
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('blockvolume-b-v02', ' '.join(v['findings']))

    def test_a_few_unread_samples_are_tolerated_many_are_not(self):
        # Unread in 1 sample of 289 (about 0.3%): covered; in every fourth (25%): uncovered.
        few = {'rss': lambda t: None if abs(t - 12) < 0.01 else 40 * MiB, 'unread': lambda t: ['rss_bytes'] if abs(t - 12) < 0.01 else [],
               'state': lambda t: 'active'}
        self.assertEqual(self.run_with({'blockvolume-b-v02': few})['verdict'], 'PASS')
        many = {'rss': lambda t: None if int(t * 12) % 4 == 0 else 40 * MiB, 'unread': lambda t: ['rss_bytes'] if int(t * 12) % 4 == 0 else [],
                'state': lambda t: 'active'}
        v = self.run_with({'blockvolume-b-v02': many})
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_red_a_volume_whose_listing_went_unread_is_unknown_an_absent_one_owes_nothing(self):
        v = self.run_with({'v02': {'objects': lambda t: None, 'state': lambda t: 'unread'}}, volumes=('v01', 'v02'))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('v02', ' '.join(v['findings']))
        v = self.run_with({'v02': {'objects': lambda t: None, 'state': lambda t: 'absent'}}, volumes=('v01', 'v02'))
        self.assertEqual(v['verdict'], 'PASS', v)


class RGCapped(unittest.TestCase):
    """A soak a cap ended never PASSes RG: the sampler stopped by its
    duration (or its context) before the activities it waited for ended,
    no sampler end at all (the run cut), or an activity it waited for ended
    by its hard bound. RG says capped; a growth already found still FAILs."""

    base = RGRefined.base

    def test_an_uncapped_soak_passes(self):
        self.assertEqual(rg(RGHist().run(24, **self.base).end())['verdict'], 'PASS')

    def test_red_the_sampler_ended_by_its_duration_is_capped(self):
        for stop in ('duration', 'context'):
            v = rg(RGHist().run(24, **self.base).end(stopped_by=stop))
            self.assertEqual(v['verdict'], 'UNKNOWN', (stop, v))
            self.assertIn('capped', ' '.join(v['findings']))
            self.assertTrue(v['coverage']['capped'], v['coverage'])

    def test_red_no_sampler_end_is_capped(self):
        v = rg(RGHist().run(24, **self.base).end(sampler_end=False))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('capped', ' '.join(v['findings']))

    def test_red_a_session_ended_by_its_hard_bound_is_capped(self):
        v = rg(RGHist().run(24, **self.base).end(session_stop='the session bound'))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertIn('session_end', ' '.join(f for f in v['findings'] if 'capped' in f))

    def test_a_growth_found_in_a_capped_soak_still_fails(self):
        v = rg(RGHist().run(24, **dict(self.base, rss=lambda t: int(30 * MiB + 5 * MiB * t))).end(stopped_by='duration'))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('capped', ' '.join(v['findings']))


class RGCappedOccurrence(unittest.TestCase):
    """Every awaited activity's end record in the sampler's scope (from its
    start record) is judged, not only the last of its verb: a hard-bound
    stop is kept whatever record of the same verb follows. An activity that
    ended before the sampler started is not one it waited for."""

    base = RGRefined.base

    def capped(self, v):
        return [f for f in v['findings'] if 'capped' in f and 'session_end' in f]

    def test_red_capped_then_normal_session_stays_capped(self):
        h = RGHist().run(24, **self.base).session('the session bound').end(session_stop='planned duration')
        v = rg(h)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(self.capped(v), v)

    def test_normal_then_capped_session_is_capped(self):
        h = RGHist().run(24, **self.base).session('planned duration').end(session_stop='the session bound')
        v = rg(h)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(self.capped(v), v)

    def test_an_unrelated_earlier_activity_is_out_of_scope(self):
        h = RGHist().session('the session bound').start().run(24, **self.base).end()
        v = rg(h)
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['coverage']['capped'], [], v['coverage'])


class RGSamplerScopes(unittest.TestCase):
    """A history with more than one sampler: RG combines every sampler's
    samples, so it judges every sampler's scope for caps, never only the
    last one's. An activity that ended before any sampler started is out of
    every scope."""

    base = RGRefined.base

    def two(self, h, first_session=None):
        h.run(12, **self.base)
        if first_session:
            h.session(first_session)
        h.end(session_stop=None if first_session else 'planned duration', history_end=False)
        return h.run(12, t0_h=12 + 1 / 12.0, **self.base).end()

    def test_red_an_earlier_samplers_hard_cap_is_kept(self):
        v = rg(self.two(RGHist(), 'the session bound'))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([c for c in v['coverage']['capped'] if 'session_end' in c], v['coverage'])

    def test_two_uncapped_scopes_pass(self):
        v = rg(self.two(RGHist()))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['coverage']['capped'], [], v['coverage'])

    def test_a_cap_before_any_sampler_is_out_of_scope(self):
        v = rg(self.two(RGHist().session('the session bound')))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['coverage']['capped'], [], v['coverage'])

    def test_red_an_open_sampler_before_a_clean_one_is_not_dropped(self):
        # start A, A's awaited session ended by its hard bound, start B (A
        # never ends), a normal session end, B's end: A's samples are in the
        # combined series, so A's cap and its missing end both stand.
        h = RGHist().run(12, **self.base).session('the session bound')
        h.start().run(12, t0_h=12 + 1 / 12.0, **self.base).end()
        v = rg(h)
        self.assertNotEqual(v['verdict'], 'PASS', v)
        capped = ' '.join(v['coverage']['capped'])
        self.assertIn('session_end', capped, v['coverage'])
        self.assertIn('no resource_sampling_end of its own', capped, v['coverage'])

    def test_red_overlapping_samplers_are_capped(self):
        # start A, start B, A's end, B's end: two scopes overlap.
        h = RGHist().run(12, **self.base)
        a = h.token
        h.start()
        b = h.token
        h.run(12, t0_h=12 + 1 / 12.0, **self.base)
        h.token = a
        h.end(history_end=False)
        h.token = b
        h.end(session_stop=None)
        v = rg(h)
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertIn('overlap', ' '.join(v['coverage']['capped']), v['coverage'])

    def test_red_an_end_with_no_start_of_its_token_is_capped(self):
        h = RGHist().run(24, **self.base)
        h.token = 'tok-unknown'
        v = rg(h.end())
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertIn('no resource_sampling_start', ' '.join(v['coverage']['capped']), v['coverage'])

    def test_red_a_trailing_tokenless_end_is_capped(self):
        # A bound pair, then an end with no token and no start of its own.
        h = RGHist().run(24, **self.base).end(history_end=False)
        t = h.recs[-1]['mono_ns'] + 1
        h._add({'kind': 'observe', 'client': 'c1', 'verb': 'resource_sampling_end', 'mono_ns': t,
                'result': {'samples': 1, 'stopped_by': 'until', 'until': ['gen_coverage', 'session_end']}})
        h._add({'kind': 'end', 'mono_ns': t + 1, 'result': {'open_invocations': 0}})
        v = rg(h)
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertIn('unmatched', ' '.join(v['coverage']['capped']), v['coverage'])

    def test_a_matched_tokenless_legacy_pair_passes(self):
        h = RGHist().start(legacy=True).run(24, **self.base).end()
        self.assertNotIn('start_token', h.recs[0]['result'])
        v = rg(h)
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['coverage']['capped'], [], v['coverage'])

    def test_red_a_sampler_started_without_an_end_is_capped(self):
        h = self.two(RGHist())
        end = h.recs.pop()   # the history's end record, put back after a third start
        h.start()
        h._add(end)
        v = rg(h)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([c for c in v['coverage']['capped'] if 'no ' in c and 'end' in c], v['coverage'])


class RGLoadMatched(unittest.TestCase):
    """A flat series late in a soak is evidence of a plateau only when the
    late window carried load comparable to the early hours: RG reads the
    run's load from the history (operations by kind, per hour; per holder
    or volume where attributable to its volume, else run-wide), records it
    in coverage, and judges a growth series bounded only under comparable
    load; otherwise UNKNOWN, never PASS. A measured growth still FAILs."""

    base = RGRefined.base

    def test_red_load_ended_at_mid_run_flat_rss_is_unknown(self):
        v = rg(RGHist().run(24, load=lambda t: 1 if t < 12 else 0, **self.base).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'late window lighter than the early hours' in f and 'rss' in f], v['findings'])

    def test_red_load_ended_after_hour_one_is_unknown(self):
        v = rg(RGHist().run(24, load=lambda t: 1 if t < 1 else 0, **self.base).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'late window lighter than the early hours' in f], v['findings'])

    def test_a_plateau_after_a_load_step_passes(self):
        # The load steps once (up at hour 6, or down) and holds steady
        # through the late window; RSS settles at its new level.
        rss = lambda t: int(40 * MiB if t < 6 else 60 * MiB)
        for name, load in (('step up', lambda t: 1 if t < 6 else 3), ('step down', lambda t: 3 if t < 6 else 1)):
            v = rg(RGHist().run(24, load=load, **dict(self.base, rss=rss)).end())
            self.assertEqual(v['verdict'], 'PASS', (name, v))
            self.assertTrue(v['coverage']['rss']['load']['blockvolume-a-v01 pid 4242 start 777']['comparable'], (name, v['coverage']['rss']))

    def test_a_seeded_leak_under_steady_load_fails(self):
        v = rg(RGHist().run(24, load=lambda t: 2, **dict(self.base, rss=lambda t: int(30 * MiB + 5 * MiB * t))).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue([f for f in v['findings'] if 'UNBOUNDED' in f and 'rss' in f], v['findings'])

    def test_constant_load_flat_passes(self):
        v = rg(RGHist().run(24, **self.base).end())
        self.assertEqual(v['verdict'], 'PASS', v)
        load = v['coverage']['load']
        self.assertEqual(load['volumes']['v01']['gen_ops'][5], 12, load)   # one op a 5 min tick: 12 an hour
        self.assertEqual(v['coverage']['rss']['load']['blockvolume-a-v01 pid 4242 start 777']['attributed'], 'volume v01', v['coverage']['rss'])

    def test_constant_load_leak_fails(self):
        v = rg(RGHist().run(24, **dict(self.base, rss=lambda t: int(30 * MiB + 5 * MiB * t))).end())
        self.assertEqual(v['verdict'], 'FAIL', v)

    def test_leak_with_the_load_ended_still_fails(self):
        v = rg(RGHist().run(24, load=lambda t: 1 if t < 12 else 0, **dict(self.base, rss=lambda t: int(30 * MiB + 5 * MiB * t))).end())
        self.assertEqual(v['verdict'], 'FAIL', v)

    def test_attribution_is_the_holders_volume_else_run_wide(self):
        # v01 has no load of its own (all on v02): its holder's series is
        # judged on the run-wide load, constant: PASS.
        v = rg(RGHist().run(24, volumes=('v01', 'v02'), load={'v02': lambda t: 1}, **self.base).end())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['coverage']['rss']['load']['blockvolume-a-v01 pid 4242 start 777']['attributed'], 'run-wide', v['coverage']['rss'])

    def test_red_own_volume_load_ended_while_another_goes_on_is_unknown(self):
        # v01's own load ends at hour 12 while v02's goes on: the v01 holder
        # is judged on v01's own load, not the run's.
        v = rg(RGHist().run(24, volumes=('v01', 'v02'), load={'v01': lambda t: 1 if t < 12 else 0, 'v02': lambda t: 1}, **self.base).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'late window lighter than the early hours' in f and 'blockvolume-a-v01' in f], v['findings'])


    def test_red_per_op_leak_under_a_lighter_late_window_is_not_pass(self):
        # A leak that grows per operation: 2.4 MiB/h under the early load (5
        # an hour tick, above the 2 MiB/h bound), 1.44 MiB/h in the late
        # window at 0.6 of it (3). Each late hour carries more than
        # RG_LOAD_FRACTION of the early median, the whole-series slope is
        # under the bound and the raw late slope is under it too, so the
        # unscaled reading is "bounded". Scaled by the load ratio the late
        # slope is 2.4 MiB/h, above the bound: never PASS.
        rss = lambda t: int(30 * MiB + (2.4 * MiB * t if t < 12 else 2.4 * MiB * 12 + 1.44 * MiB * (t - 12)))
        v = rg(RGHist().run(24, load=lambda t: 5 if t < 12 else 3, **dict(self.base, rss=rss)).end())
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'scaled to the early load' in f], v['findings'])

    def test_a_plateau_under_a_lighter_late_window_passes(self):
        # Flat RSS with the late load at 0.6 of the early median: scaled,
        # the late slope is still about 0: PASS.
        v = rg(RGHist().run(24, load=lambda t: 5 if t < 12 else 3, **self.base).end())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['coverage']['rss']['load']['blockvolume-a-v01 pid 4242 start 777']['load_ratio'], 0.6, v['coverage']['rss'])


class RGReported(unittest.TestCase):
    """The blockmaster's RSS and its authority store's bytes on disk are
    reported with their slope (whole span after the warm-up, and the last
    8 h) in coverage, never judged: a steep series of theirs neither FAILs
    nor holds a PASS back."""

    base = RGRefined.base

    def test_red_blockmaster_series_are_reported_never_judged(self):
        grow = lambda t: {'rss_bytes': int(60 * MiB + 10 * MiB * t), 'authority_apparent_bytes': int(1 * MiB + 2 * MiB * t),
                          'authority_allocated_bytes': int(2 * MiB + 2 * MiB * t)}
        v = rg(RGHist().run(24, master=grow, **self.base).end())
        self.assertEqual(v['verdict'], 'PASS', v)   # the holders' and volumes' series decide; the master's never
        rep = v['coverage']['reported']
        rss = rep['blockmaster rss blockmaster pid 5000 start 900']
        self.assertAlmostEqual(rss['slope_per_h'], 10 * MiB, delta=MiB / 10)
        self.assertAlmostEqual(rss['late_slope_per_h'], 10 * MiB, delta=MiB / 10)
        self.assertEqual(rss['unit'], 'bytes')
        self.assertIn('blockmaster authority_apparent blockmaster', rep)
        self.assertIn('blockmaster authority_allocated blockmaster', rep)
        self.assertTrue([f for f in v['findings'] if 'reported, not judged' in f and 'rss' in f], v['findings'])

    def test_no_master_sample_reports_nothing(self):
        v = rg(RGHist().run(24, **self.base).end())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['coverage']['reported'], {}, v['coverage'])


class RGLoadAttribution(unittest.TestCase):
    """Review round 2: the load a series is held to. Every driving kind's
    stopped-early load is checked on its own; a generator's invokes on a
    session's volume count as the generator's unless the session owns them
    (by the records: its checkpoints' names, its retention records), and
    load whose owner cannot be told is UNKNOWN, never dropped; a lifetime
    keeps the first volume it was attributed to, a missing volume never
    broadens its evidence and a conflicting one is UNKNOWN; and the fraction
    rule's boundary: exactly half is comparable, below half is not."""

    base = RGRefined.base
    owner = 'blockvolume-a-v01 pid 4242 start 777'

    def rss_load(self, v):
        return v['coverage']['rss']['load'][self.owner]

    # P1-1: each kind's stopped-early load on its own.
    def test_red_one_kind_ends_early_while_another_continues_is_unknown(self):
        # Checkpoint cycles end in hour 1 while session steps go on (each
        # cycle's sync is itself a session step, so the cycles are the kind
        # that can end alone).
        v = rg(RGHist().run(24, load=lambda t: 0, activity={'session_step': lambda t: 1,
                                                            'checkpoint_cycle': lambda t: 1 if t < 1 else 0}, **self.base).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'checkpoint_cycles' in f and 'late window lighter' in f], v['findings'])

    def test_both_kinds_continuing_pass(self):
        v = rg(RGHist().run(24, load=lambda t: 0, activity={'session_step': lambda t: 1, 'checkpoint_cycle': lambda t: 1}, **self.base).end())
        self.assertEqual(v['verdict'], 'PASS', v)

    # P1-2: generator invokes on a session's volume.
    def test_red_generator_and_session_overlapping_on_one_volume(self):
        # The generator's load on v01 ends at hour 12 while the session on
        # v01 goes on: the generator's drop shows (UNKNOWN).
        v = rg(RGHist().run(24, load=lambda t: 1 if t < 12 else 0, activity={'session_step': lambda t: 1, 'checkpoint_cycle': lambda t: 1},
                            **self.base).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'gen_ops' in f and 'late window lighter' in f], v['findings'])

    def test_red_sequential_use_of_one_volume_counts_the_generator(self):
        # The generator on v01 all run, a session on v01 only in hour 22:
        # the generator's invokes are never dropped for it.
        v = rg(RGHist().run(24, activity={'session_step': lambda t: 1 if 22 <= t < 23 else 0,
                                          'checkpoint_cycle': lambda t: 1 if 22 <= t < 23 else 0}, **self.base).end())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['coverage']['load']['volumes']['v01']['gen_ops'][5], 12, v['coverage']['load'])

    def test_the_sessions_own_checkpoints_are_not_generator_load(self):
        v = rg(RGHist().run(24, load=lambda t: 0, activity={'session_step': lambda t: 1, 'checkpoint_cycle': lambda t: 1}, **self.base).end())
        self.assertEqual(sum(v['coverage']['load']['volumes']['v01']['gen_ops']), 0, v['coverage']['load'])

    def session_with_retain(self, claimed):
        h = RGHist().run(24, activity={'session_step': lambda t: 1, 'checkpoint_cycle': lambda t: 1}, **self.base)
        # A retain invoke on the session's volume in hour 13: inside a cycle
        # whose retention record claims it, or alone, claimed by nothing.
        at = int(13.5 * H)
        e = RGHist()
        if claimed:
            e.checkpoint(at, 'v01', 'cp-retain', retain=True)
        else:
            e.op(at, 'v01', verb='retain', args={'timeout_seconds': 60})
        return merge_in(h, e.recs).end()

    def test_red_an_unowned_retain_during_the_session_is_unknown(self):
        v = rg(self.session_with_retain(claimed=False))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'ambiguous' in f], v['findings'])

    def test_a_retain_the_session_records_is_its_own(self):
        v = rg(self.session_with_retain(claimed=True))
        self.assertEqual(v['verdict'], 'PASS', v)

    # P2-3: a lifetime's volume, stable and fail-closed.
    def busy_v02(self, volume):
        # v01's own load ends at hour 12; v02 is independently busy all run.
        return RGHist().run(24, volumes=('v01', 'v02'), load={'v01': lambda t: 1 if t < 12 else 0, 'v02': lambda t: 1},
                            per_owner={'blockvolume-a-v01': {'volume': volume}}, **self.base).end()

    def test_red_a_missing_volume_keeps_the_established_one(self):
        v = rg(self.busy_v02(lambda t: 'v01' if t < 20 else None))
        d = self.rss_load(v)
        self.assertEqual(d['attributed'], 'volume v01', d)
        self.assertFalse(d['comparable'], d)

    def test_red_a_conflicting_volume_is_unknown_named(self):
        v = rg(self.busy_v02(lambda t: 'v01' if t < 20 else 'v02'))
        d = self.rss_load(v)
        self.assertFalse(d['comparable'], d)
        self.assertIn('v01', d['attributed'])
        self.assertIn('v02', d['attributed'])
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'conflict' in f and 'v02' in f], v['findings'])

    # The fraction rule's boundary.
    def test_exactly_half_of_the_early_median_is_comparable(self):
        v = rg(RGHist().run(24, load=lambda t: 4 if t < 12 else 2, **self.base).end())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(self.rss_load(v)['comparable'], self.rss_load(v))

    def test_just_below_half_of_the_early_median_is_unknown(self):
        # 48 an hour early; 23 an hour late (one tick an hour with 1, not 2).
        late = lambda t: 1 if abs(t * 12 - round(t * 12)) < 1e-9 and int(round(t * 12)) % 12 == 0 else 2
        v = rg(RGHist().run(24, load=lambda t: 4 if t < 12 else late(t), **self.base).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertFalse(self.rss_load(v)['comparable'], self.rss_load(v))


class RGLoadBinding(unittest.TestCase):
    """Review round 3: a session's invoke is bound to the cycle that made
    it (its sync step to its checkpoint_cycle record, on its volume), never
    told by a name alone; the stopped-kind evidence is the series' own
    interval; a lifetime's volume is read from its identity-bound samples,
    whatever metric they read."""

    base = RGRefined.base
    owner = 'blockvolume-a-v01 pid 4242 start 777'

    def gen_snapshots(self, names, until_h):
        """One generator snapshot a tick on v01, named by names(tick), until hour until_h."""
        def write(h, t, i):
            if t < until_h:
                h.op(int(t * H) + 1000, 'v01', verb='snapshot', args={'name': names(i)})
        return write

    def run_with(self, gen=None, cycles=None, hours=24, **kw):
        """24 h on v01: session steps every tick; a session checkpoint cycle
        a tick named cycles(i) (or None); gen(h, t, i) generator invokes."""
        h = RGHist()
        h.run(0, load=lambda t: 0, **self.base)   # the sampler's start (no load)
        n = int(hours * 12)
        for i in range(n + 1):
            t = i / 12.0
            ns = int(t * H) + 1000
            if gen:
                gen(h, t, i)
            h.activity(ns, 'session_step', 'v01')
            if cycles and cycles(i):
                h.checkpoint(ns, 'v01', cycles(i), **kw)
        return h

    def merge_samples(self, h):
        """h's session and invokes with a 24 h sampler's samples, in clock order."""
        s = RGHist().run(24, load=lambda t: 0, **self.base)
        body = [r for r in s.recs if r.get('verb') == 'resource_sample']
        merged = sorted([r for r in h.recs if r.get('verb') != 'resource_sampling_start'] + body, key=lambda r: r['mono_ns'])
        out = RGHist().start()
        for r in merged:
            r = dict(r)
            if r['kind'] == 'complete':
                r['of'] = out.recs[-1]['seq']
            out._add(r)
        return out.end()

    # P1: a name alone binds nothing.
    def test_red_an_earlier_unrelated_snapshot_of_a_later_cycles_name_stays_generator_load(self):
        # The generator snapshots dup-i until hour 11.5; the session's cycle at
        # tick i + 150 later uses the same name dup-i.
        h = self.run_with(gen=self.gen_snapshots(lambda i: 'dup-%d' % i, 11.5), cycles=lambda i: 'dup-%d' % (i - 150) if i >= 150 else 'own-%d' % i)
        v = rg(self.merge_samples(h))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'gen_ops' in f], v['findings'])

    def test_red_an_incomplete_cycles_name_claims_nothing(self):
        # The generator snapshots inc-i until hour 11.5; later incomplete cycles
        # (no snapshot invoked) name inc-i.
        # Cycles own-i complete every tick, and incomplete inc-(i-150) after hour 12.5.
        hh = RGHist()
        hh.run(0, load=lambda t: 0, **self.base)
        for i in range(24 * 12 + 1):
            t = i / 12.0
            ns = int(t * H) + 1000
            self.gen_snapshots(lambda j: 'inc-%d' % j, 11.5)(hh, t, i)
            hh.activity(ns, 'session_step', 'v01')
            hh.checkpoint(ns, 'v01', 'own-%d' % i)
            if i >= 150:
                hh.checkpoint(ns, 'v01', 'inc-%d' % (i - 150), incomplete=True)
        v = rg(self.merge_samples(hh))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'gen_ops' in f], v['findings'])

    def test_red_same_name_reuse_binds_each_cycle_its_own_invoke(self):
        # The session reuses one name every tick; one generator snapshot of
        # that name between two cycles is the generator's.
        h = self.run_with(cycles=lambda i: 'reused')
        h = self.insert_gen_snapshot(h, 6.04, 'reused')
        v = rg(self.merge_samples(h))
        self.assertEqual(sum(v['coverage']['load']['volumes']['v01']['gen_ops']), 1, v['coverage']['load'])

    def insert_gen_snapshot(self, h, at_h, name):
        e = RGHist()
        e.op(int(at_h * H), 'v01', verb='snapshot', args={'name': name})
        return merge_in(h, e.recs)

    def test_sequential_use_with_snapshots_counts_the_generator(self):
        # The generator snapshots (its own names) on v01 all run; a session
        # on v01 only in hour 22.
        h = RGHist()
        h.run(0, load=lambda t: 0, **self.base)
        for i in range(24 * 12 + 1):
            t = i / 12.0
            ns = int(t * H) + 1000
            h.op(ns, 'v01', verb='snapshot', args={'name': 'g-%d' % i})
            if 22 <= t < 23:
                h.activity(ns, 'session_step', 'v01')
                h.checkpoint(ns, 'v01', 'cp-%d' % i)
        v = rg(self.merge_samples(h))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['coverage']['load']['volumes']['v01']['gen_ops'][5], 12, v['coverage']['load'])

    # P2: the stopped-kind evidence is the series' own interval.
    def test_red_a_replacement_lifetime_after_an_earlier_session_stays_comparable(self):
        # Lifetime 1 (pid 1) for hours 0-10 with a session on v01; lifetime 2
        # (pid 2) for hours 10-34 with the generator's steady load only.
        life = {'pid': lambda t: 1 if t < 10 else 2, 'start': lambda t: '100' if t < 10 else '200'}
        v = rg(RGHist().run(34, per_owner={'blockvolume-a-v01': life}, activity={'session_step': lambda t: 1 if t < 10 else 0},
                            **self.base).end())
        d = v['coverage']['rss']['load']['blockvolume-a-v01 pid 2 start 200']
        self.assertTrue(d['comparable'], d)

    def test_a_genuine_stop_within_the_lifetime_is_unknown(self):
        v = rg(RGHist().run(24, activity={'session_step': lambda t: 1 if t < 5 else 0}, **self.base).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'session_steps ended' in f], v['findings'])

    # P3: the volume from identity evidence, whatever metric was read.
    def odd_sample(self, volume):
        # One identity-bound sample at hour 15 names volume with no metric read.
        at = 15.0
        bad = lambda t: abs(t - at) < 1e-9
        p = {'volume': lambda t: volume if bad(t) else 'v01', 'unread': lambda t: ['rss_bytes'] if bad(t) else [],
             'state': lambda t: 'active' if bad(t) else None}
        return RGHist().run(24, per_owner={'blockvolume-a-v01': p}, **dict(self.base, rss=lambda t: None if bad(t) else 40 * MiB)).end()

    def test_red_an_unread_sample_naming_another_volume_is_a_conflict(self):
        v = rg(self.odd_sample('v02'))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'conflict' in f and 'v02' in f], v['findings'])

    def test_an_unread_sample_without_a_volume_changes_nothing(self):
        v = rg(self.odd_sample(None))
        self.assertEqual(v['verdict'], 'PASS', v)


class RGClaimUnique(unittest.TestCase):
    """Review round 4: a cycle claims an invoke only when exactly one
    candidate (same verb, volume and name, not yet claimed) is in its
    window; two or more leave every candidate ambiguous (never gen_ops),
    and the series held to that load is UNKNOWN. For the snapshot the
    window is the cycle's sync step to its record; for a delete-fallback,
    the cycle's sync step (or its previous retirement record) to the
    retirement record."""

    base = RGRefined.base

    def soak(self):
        """24 h on v01: the generator's steady writes, the session's steps
        and a bound checkpoint cycle every tick."""
        b = RGLoadBinding('test_sequential_use_with_snapshots_counts_the_generator')
        h = b.run_with(gen=lambda h, t, i: h.op(int(t * H) + 1000, 'v01'), cycles=lambda i: 'own-%d' % i)
        return b.merge_samples(h)

    def at(self, hh, mm, ss):
        return int((hh + mm / 60.0 + ss / 3600.0) * H)

    def contested_snapshot(self, sync, foreign, own, cycle, foreign_too=True):
        e = RGHist()
        e.activity(sync, 'session_step', 'v01', {'step': 'sync', 'checkpoint': 'cx'})
        if foreign_too:
            e.op(foreign, 'v01', verb='snapshot', args={'name': 'cx'})
        e.op(own, 'v01', verb='snapshot', args={'name': 'cx'})
        e.activity(cycle, 'checkpoint_cycle', 'v01', {'name': 'cx', 'outcome': 'ok'})
        return merge_in(self.soak(), e.recs)

    def contested_delete(self, sync, owned, foreign, retire, cycle, foreign_too=True):
        e = RGHist()
        e.activity(sync, 'session_step', 'v01', {'step': 'sync', 'checkpoint': 'cd'})
        e.op(sync + 1, 'v01', verb='snapshot', args={'name': 'cd'})
        e.op(owned, 'v01', verb='snapshot_delete', args={'name': 'old'})
        if foreign_too:
            e.op(foreign, 'v01', verb='snapshot_delete', args={'name': 'old'})
        e.activity(retire, 'checkpoint_retire', 'v01', {'retirement_path': 'delete-fallback', 'name': 'old', 'checkpoint': 'cd', 'outcome': 'ok'})
        e.activity(cycle, 'checkpoint_cycle', 'v01', {'name': 'cd', 'outcome': 'ok'})
        return merge_in(self.soak(), e.recs)

    def assert_ambiguous(self, h):
        v = rg(h)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'ambiguous' in f], v['findings'])

    def test_red_a_foreign_snapshot_of_the_same_name_in_the_bracket_is_ambiguous(self):
        self.assert_ambiguous(self.contested_snapshot(self.at(13, 10, 1.0), self.at(13, 10, 1.5), self.at(13, 10, 2.0), self.at(13, 10, 3.0)))

    def test_red_a_foreign_snapshot_across_the_hour_is_ambiguous(self):
        self.assert_ambiguous(self.contested_snapshot(self.at(13, 59, 59.900), self.at(13, 59, 59.950), self.at(14, 0, 0.010),
                                                      self.at(14, 0, 0.020)))

    def test_red_a_foreign_delete_of_the_same_name_in_the_window_is_ambiguous(self):
        self.assert_ambiguous(self.contested_delete(self.at(13, 10, 1.0), self.at(13, 10, 1.5), self.at(13, 10, 2.0), self.at(13, 10, 2.5),
                                                    self.at(13, 10, 3.0)))

    def test_red_a_foreign_delete_across_the_hour_is_ambiguous(self):
        self.assert_ambiguous(self.contested_delete(self.at(13, 59, 59.900), self.at(13, 59, 59.990), self.at(14, 0, 0.010),
                                                    self.at(14, 0, 0.015), self.at(14, 0, 0.020)))

    def test_a_single_candidate_snapshot_still_claims(self):
        v = rg(self.contested_snapshot(self.at(13, 59, 59.900), None, self.at(14, 0, 0.010), self.at(14, 0, 0.020), foreign_too=False))
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_a_single_candidate_delete_still_claims(self):
        v = rg(self.contested_delete(self.at(13, 59, 59.900), self.at(13, 59, 59.990), None, self.at(14, 0, 0.015), self.at(14, 0, 0.020),
                                     foreign_too=False))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(sum(v['coverage']['load']['volumes']['v01']['gen_ops']), 289, v['coverage']['load'])   # the writes only


class RGUnreadLate(unittest.TestCase):
    """Beside each owner lifetime's whole-span unread count per value, RG
    reports the count over its last 8 h (the window of the late slope).
    Report only: the verdict rule is the whole-span fraction."""

    def test_unread_over_the_last_8h_is_reported_beside_the_whole_span(self):
        # rss unread in every 10th sample of the last 8 h only: about 3.4% of
        # the whole span (tolerated, PASS), 10% of the last 8 h.
        late = lambda t: t >= 16 and int(t * 12) % 10 == 0
        b = {'rss': lambda t: None if late(t) else 40 * MiB, 'unread': lambda t: ['rss_bytes'] if late(t) else [], 'state': lambda t: 'active'}
        v = rg(RGHist().run(24, holders=('blockvolume-a-v01', 'blockvolume-b-v02'), per_owner={'blockvolume-b-v02': b}, **RGRefined.base).end())
        self.assertEqual(v['verdict'], 'PASS', v)
        got = v['coverage']['unread']['blockvolume-b-v02 pid 4242 start 777']['rss_bytes']
        self.assertEqual(got['whole']['unread'], got['last_8h']['unread'])
        self.assertEqual(got['whole']['samples'], 289)
        self.assertEqual(got['last_8h']['samples'], 97)
        self.assertGreater(got['last_8h']['fraction'], 0.09)
        self.assertLess(got['whole']['fraction'], 0.05)
        self.assertIn('over the last 8 h', ' '.join(v['findings']))


class RGUnreadLateReads(unittest.TestCase):
    """The last-8 h disclosure covers every owed read, not only an active
    lifetime's values: a holder's identity and a volume's listing unread
    (keyed by its name, its identity explicitly unbound: no process is
    assumed), and the holders' enumeration (the ownership ledger, by
    sweep). A suffix of about one hour unread at the end of 24 h is under
    the whole span's 5% (tolerated, PASS) and about 12% of the last 8 h,
    reported beside it."""

    suffix = staticmethod(lambda t: t > 23)

    def check(self, v, key, read, bound_to):
        self.assertEqual(v['verdict'], 'PASS', v)
        got = v['coverage']['unread'][key][read]
        self.assertEqual(got['whole']['unread'], 12, got)
        self.assertEqual(got['whole']['samples'], 289, got)
        self.assertEqual(got['last_8h']['unread'], 12, got)
        self.assertEqual(got['last_8h']['samples'], 97, got)
        self.assertLess(got['whole']['fraction'], 0.05)
        self.assertGreater(got['last_8h']['fraction'], 0.1)
        self.assertIn(bound_to, got['bound_to'])
        line = [f for f in v['findings'] if key in f and read in f]
        self.assertTrue(line and '12 of 97 over the last 8 h' in line[0], v['findings'])

    def test_red_suffix_identity_unread(self):
        b = {'state': lambda t: 'unread' if self.suffix(t) else 'active', 'unread': lambda t: []}
        v = rg(RGHist().run(24, holders=('blockvolume-a-v01', 'blockvolume-b-v02'), per_owner={'blockvolume-b-v02': b}, **RGRefined.base).end())
        self.check(v, 'blockvolume-b-v02', 'identity', 'unbound')

    def test_red_suffix_listing_unread(self):
        o = {'state': lambda t: 'unread' if self.suffix(t) else 'active', 'unread': lambda t: []}
        v = rg(RGHist().run(24, volumes=('v01', 'v02'), per_owner={'v02': o}, **RGRefined.base).end())
        self.check(v, 'v02', 'listing', 'v02')

    def test_red_suffix_ledger_unread(self):
        v = rg(RGHist().run(24, ledger_unread=self.suffix, **RGRefined.base).end())
        self.check(v, 'ledger', 'enumeration', 'sweep')


class RGFailKeepsDisclosure(unittest.TestCase):
    """A measured growth FAIL keeps its precedence and still carries the
    read-gap disclosure computed beside it: coverage.unread with the whole
    and last-8 h counts, coverage.uncovered, and their notes."""

    leak = dict(RGRefined.base, rss=lambda t: int(30 * MiB + 5 * MiB * t))
    late = staticmethod(lambda t: t > 23)

    def test_red_growth_fail_keeps_the_late_gaps(self):
        o = {'state': lambda t: 'unread' if self.late(t) else 'active', 'unread': lambda t: []}
        v = rg(RGHist().run(24, holders=('blockvolume-a-v01', 'blockvolume-b-v02'), volumes=('v01', 'v02'),
                            per_owner={'blockvolume-b-v02': o, 'v02': o}, ledger_unread=self.late, **self.leak).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue([f for f in v['findings'] if 'UNBOUNDED' in f], v['findings'])
        unread = v['coverage'].get('unread', {})
        for key, read in (('blockvolume-b-v02', 'identity'), ('v02', 'listing'), ('ledger', 'enumeration')):
            got = unread.get(key, {}).get(read)
            self.assertTrue(got, (key, read, unread))
            self.assertEqual(got['last_8h']['unread'], 12, got)
            self.assertTrue([f for f in v['findings'] if key in f and read in f and '12 of 97 over the last 8 h' in f], (key, v['findings']))
        self.assertEqual(v['coverage'].get('uncovered'), [], v['coverage'])

    def test_red_growth_fail_keeps_the_uncovered(self):
        o = {'state': lambda t: 'unread' if t > 20 else 'active', 'unread': lambda t: []}
        v = rg(RGHist().run(24, holders=('blockvolume-a-v01', 'blockvolume-b-v02'), per_owner={'blockvolume-b-v02': o}, **self.leak).end())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertIn('blockvolume-b-v02', v['coverage'].get('uncovered', []), v['coverage'])
        self.assertTrue([f for f in v['findings'] if 'blockvolume-b-v02' in f and 'not covered' in f], v['findings'])


class RGModernBlockSize(unittest.TestCase):
    """A modern sample (one with a state) owes its measured block size: a
    null is never the assumed 4096. Legacy samples (no state) keep the
    named fallback."""

    def test_red_modern_samples_without_a_block_size_are_no_cap_evidence(self):
        h = RGHist().run(24, allocated=lambda t: 512 * MiB + 1024, **RGRefined.base)
        for r in h.recs:
            res = r['result']
            if res.get('kind') == 'holder':
                res['state'], res['store_block_bytes'], res['unread'] = 'active', None, ['store_block_bytes']
        v = rg(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertEqual(v['coverage']['store_cap']['judged'], 0)
        self.assertIn('store_block_bytes', ' '.join(v['findings']))

    def test_legacy_samples_keep_the_named_fallback(self):
        v = rg(RGHist().run(24, allocated=lambda t: 512 * MiB + 4096, **RGRefined.base).end())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('legacy', ' '.join(v['findings']))


WALL0 = 1_765_000_000 * 10**9   # the runner's wall clock (Unix ns) at mono 0


class RGConserved(unittest.TestCase):
    """A volume attached with its
    maintenance pass off (chunk_maintenance_interval "0": no cleaning) grows
    its objects by design, so the objects slope does not judge it. Its
    listed objects are judged by conservation instead: per sample window,
    the growth is at most what the holder logged as written (uploaded +
    root_writes + segment_writes of its cut-phase lines) plus one operation
    receipt per snapshot or snapshot_delete request, and the count never
    falls (nothing removes an object with the pass off). Pool volumes keep
    the generic slope bound."""

    per_tick = 5   # logged writes per tick: uploaded 3, root 1, segment 1
    base = dict(rss=plateau(40 * MiB), heap=plateau(10 * MiB), fds=plateau(40), threads=plateau(12), objects=plateau(140))

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.addCleanup(setattr, hc, 'HOLDER_LOGS', getattr(hc, 'HOLDER_LOGS', None))

    def history(self, hours=8, extra_at=None, missing_at=None, maint='0', snapshot_every=1, logs=True, delete_at=None, uploaded=3, flat_at=None, changed=True, retain=False,
                per_retain=0, receipts_before=0, late_delete_at=None):
        """sv: attached with the pass off (maint), each 5 min tick one
        session snapshot (a receipt) and one cut-phase line logged a minute
        before the sample (uploaded + 1 root + 1 segment); its listed
        objects grow by exactly that. extra_at: from that hour on, 3 objects
        no log line or receipt explains (above the fixed records' 2);
        missing_at: from that hour on, 10 objects gone (more than a
        window's growth: the count falls); flat_at: that hour's sample no
        higher than the one before (no receipt of its snapshot)."""
        ticks = int(hours * 12)
        manifest = 1 if changed else 0   # a root and a segment per changed image
        grow = uploaded + 2 * manifest + (1 if snapshot_every else 0) + (per_retain if retain else 0)

        def objects(t):
            i = int(round(t * 12))
            n = 1000 + grow * i
            if extra_at is not None and i >= int(extra_at * 12):
                n += 3
            if missing_at is not None and i >= int(missing_at * 12):
                n -= 10
            if flat_at is not None and i == int(flat_at * 12):
                n -= grow
            return n
        h = RGHist()
        h.start()
        h.recs[-1]['result'].update(interval_seconds=300, sweep_budget_seconds=60)
        h.op(500, 'sv', verb='attach', args={'chunk_maintenance_interval': maint, 'chunk_capture_interval': '0'})
        for k in range(receipts_before):   # earlier snapshot requests on the volume (receipts held before the samples)
            h.op(600, 'sv', verb='snapshot', args={'name': 'old-%d' % k})
        lines = []
        for i in range(1, ticks + 1):
            ns = int(i / 12.0 * H) + 1000
            if snapshot_every and i % snapshot_every == 0:
                verb = 'snapshot_delete' if delete_at is not None and i == int(delete_at * 12) else 'snapshot'
                h.op(ns - 120 * 10**9, 'sv', verb=verb, args={'name': 'cp-%d' % i})
            if retain:
                h.op(ns - 100 * 10**9, 'sv', verb='retain', args={'timeout_seconds': 60})
            wall = (WALL0 + ns - 60 * 10**9) // 10**9
            stamp = __import__('time').strftime('%Y/%m/%d %H:%M:%S', __import__('time').gmtime(wall))
            lines.append('%s level=INFO storage: cut phases phase_scope=publication work_scope=attempt volume="sv" holder="host-a" epoch=1 '
                         'h=%d noop=false candidates=%d compared=0 staged=0 uploaded=%d manifest_read_ms=0.000 segment_writes_ms=0.000 '
                         'commit_check_ms=0.000 root_reads=0 segment_reads=0 root_writes=%d segment_writes=%d manifest_bytes_written=0 '
                         'candidates_ms=0.000 compare_prepare_ms=0.000 upload_ms=0.000 commit_ms=0.000 head_write_ms=0.000 '
                         'settle_ms=0.000 total_ms=1.000 err=""' % (stamp, i, uploaded, uploaded, manifest, manifest))
        scratch = RGHist().run(hours, volumes=('v01', 'sv'), per_owner={'sv': {'objects': objects}}, **self.base)
        merge_in(h, [r for r in scratch.recs if r['verb'] == 'resource_sample'])
        if late_delete_at is not None:   # a delete of sv, refused, at that hour
            d = RGHist()
            d._add({'kind': 'invoke', 'client': 'gen', 'op': 'Volume.Delete', 'verb': 'delete', 'volume': 'sv', 'mono_ns': int(late_delete_at * H), 'result': {}})
            d._add({'kind': 'complete', 'client': 'gen', 'op': 'Volume.Delete', 'verb': 'delete', 'volume': 'sv', 'of': d.recs[-1]['seq'],
                    'outcome': 'refused', 'mono_ns': int(late_delete_at * H) + 1000, 'result': {}})
            merge_in(h, d.recs)
        for r in h.recs:
            if r.get('verb') == 'resource_sample':
                r['from_wall_ns'] = WALL0 + r['mono_ns']
        h.end()
        log = Path(self.tmp.name) / 'blockvolume-a.123.log'
        log.write_text('\n'.join(lines) + '\n', encoding='utf-8')
        hc.HOLDER_LOGS = [str(log)] if logs else None
        return h

    def sv_findings(self, v):
        return [f for f in v['findings'] if 'objects sv' in f]

    def test_green_growth_as_logged_passes(self):
        # 72 objects an hour, far above the generic 20: conserved, so not UNBOUNDED.
        v = rg(self.history())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertIn('sv', v['coverage']['objects']['owners'])
        self.assertTrue([f for f in self.sv_findings(v) if 'conserved' in f], v['findings'])

    def test_red_a_late_delete_excludes_a_conserved_series(self):
        # The exclusion is checked before the conservation dispatch: a delete
        # of sv (refused) in its late window excludes it, RG UNKNOWN.
        v = rg(self.history(late_delete_at=6))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if f.startswith('excluded: late delete: objects sv')], v['findings'])
        self.assertEqual(v['coverage']['objects']['excluded_late_delete'], 1)

    def test_red_planted_extra_object_fails_as_a_leak(self):
        v = rg(self.history(extra_at=5))
        self.assertEqual(v['verdict'], 'FAIL', v)
        leak = [f for f in v['findings'] if f.startswith('LEAK: objects sv')]
        self.assertEqual(len(leak), 1, v['findings'])
        self.assertIn('grew 579, 480 logged + 96 receipt(s)', leak[0])
        self.assertIn('3 object(s) beyond', leak[0])

    def test_red_planted_missing_object_fails_as_a_removal(self):
        v = rg(self.history(missing_at=5))
        self.assertEqual(v['verdict'], 'FAIL', v)
        gone = [f for f in v['findings'] if f.startswith('REMOVAL: objects sv')]
        self.assertEqual(len(gone), 1, v['findings'])

    def test_red_growth_below_its_receipts_fails_as_a_shortfall(self):
        v = rg(self.history(flat_at=5))
        self.assertEqual(v['verdict'], 'FAIL', v)
        short = [f for f in v['findings'] if f.startswith('SHORTFALL: objects sv')]
        self.assertEqual(len(short), 1, v['findings'])
        self.assertIn('grew 0', short[0])

    def test_ok_retains_on_an_unchanged_image_pass(self):
        # A retain is a HEAD transition and writes no receipt: an unchanged
        # image grows by its snapshot's receipt alone, retains or not.
        v = rg(self.history(uploaded=0, changed=False, retain=True))
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_red_an_object_per_retain_fails_as_a_leak(self):
        # A planted object per retain: no receipt explains it.
        v = rg(self.history(retain=True, per_retain=1))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue([f for f in v['findings'] if f.startswith('LEAK: objects sv')], v['findings'])

    def test_past_the_receipt_trim_removal_and_shortfall_are_not_judged(self):
        # Once the volume's receipt requests reach the product's trim (4096
        # held), an old receipt may be deleted: a fall or a shortfall after
        # that point is not judged, and the note says from where.
        v = rg(self.history(receipts_before=4096 - 30, missing_at=5, flat_at=4))
        self.assertEqual(v['verdict'], 'UNKNOWN', v['findings'])   # that span is not vouched for
        # A run that stays below the trim keeps PASS.
        self.assertEqual(rg(self.history(receipts_before=4096 - 200))['verdict'], 'PASS')
        self.assertIn('receipt trim', ' '.join(self.sv_findings(v)))
        # Below it, the same plants fail.
        v = rg(self.history(receipts_before=0, missing_at=5, flat_at=4))
        self.assertEqual(v['verdict'], 'FAIL', v)

    def test_a_reuse_below_the_logged_count_passes(self):
        # Fewer new objects than logged writes (an EnsureObject that reused an
        # existing content-named entry): never a removal while the count rises.
        h = self.history()
        for r in h.recs:
            res = r.get('result') or {}
            if r.get('verb') == 'resource_sample' and res.get('volume') == 'sv' and res.get('objects'):
                res['objects'] -= int(round(r['mono_ns'] / H * 12)) // 2   # one write in two reused
        v = rg(h)
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_without_the_holder_logs_it_is_unknown_never_pass_or_unbounded(self):
        v = rg(self.history(logs=False))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertFalse([f for f in v['findings'] if 'UNBOUNDED' in f], v['findings'])
        self.assertIn('--holder-logs', ' '.join(self.sv_findings(v)))

    def test_a_completed_delete_window_is_not_judged(self):
        # A snapshot delete writes intent pages no log line counts: its window
        # is noted, not judged, even with an extra object in it.
        v = rg(self.history(delete_at=5, extra_at=5))
        self.assertNotIn('FAIL', v['verdict'], v['findings'])
        self.assertIn('snapshot_delete', ' '.join(self.sv_findings(v)))

    def test_pass_on_keeps_the_generic_slope_bound(self):
        # The same 72/h on a volume whose pass runs (the default 1h): UNBOUNDED.
        v = rg(self.history(maint='1h'))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue([f for f in v['findings'] if f.startswith('UNBOUNDED: objects sv')], v['findings'])

    def test_pool_volume_keeps_the_generic_bound_beside_a_conserved_one(self):
        h = self.history()
        for r in h.recs:
            res = r.get('result') or {}
            if r.get('verb') == 'resource_sample' and res.get('volume') == 'v01' and res.get('kind') == 'volume':
                res['objects'] = 140 + int(25 * r['mono_ns'] / H)
        v = rg(h)
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue([f for f in v['findings'] if f.startswith('UNBOUNDED: objects v01')], v['findings'])
        self.assertFalse([f for f in v['findings'] if 'UNBOUNDED: objects sv' in f], v['findings'])


class RGReceipts(unittest.TestCase):
    """A volume with its maintenance pass on is judged by the objects slope on
    its objects minus the operation receipts the history accounts for: one per
    snapshot or snapshot_delete request on it answered ok before the sample
    (RESOURCE_CONSERVED receipt_verbs), capped at receipt_trim (the product
    trims old receipts once a volume holds 4096). The bound stays 20/h. Soak
    4d's sv to h1.94: objects 281 -> 508, receipts 11 -> 230, everything else
    flat (the pass removes what it should)."""

    base = dict(rss=plateau(40 * MiB), heap=plateau(10 * MiB), fds=plateau(40), threads=plateau(12), objects=plateau(140))

    def history(self, hours=8, per_tick=10, extra_per_h=0, receipts_before=0, verb='snapshot', head_version=1):
        ticks = int(hours * 12)

        def objects(t):
            i = int(round(t * 12))
            return 281 + per_tick * i + int(extra_per_h * i / 12)
        h = RGHist()
        h.start()
        h.recs[-1]['result'].update(interval_seconds=300, sweep_budget_seconds=60)
        h.op(500, 'sv', verb='attach', args={'chunk_maintenance_interval': '1h', 'chunk_capture_interval': '0'})
        if head_version is not None:   # the volume's observation: its HEAD's version
            h._add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': 'sv', 'mono_ns': 550, 'result': {'head_version': head_version}})
        for k in range(receipts_before):
            h.op(600, 'sv', verb='snapshot', args={'name': 'old-%d' % k})
        for i in range(1, ticks + 1):
            ns = int(i / 12.0 * H) + 1000
            for j in range(per_tick):
                h.op(ns - 120 * 10**9 + j, 'sv', verb=verb, args={'name': 'cp-%d-%d' % (i, j)})
        scratch = RGHist().run(hours, volumes=('v01', 'sv'), per_owner={'sv': {'objects': objects}}, **self.base)
        merge_in(h, [r for r in scratch.recs if r['verb'] == 'resource_sample'])
        h.end()
        return h

    def sv_unbounded(self, v):
        return [f for f in v['findings'] if 'UNBOUNDED' in str(f) and 'objects sv' in str(f)]

    def text(self, v):
        return ' | '.join(str(f) for f in v['findings'])

    def test_red_receipts_alone_are_not_growth(self):
        # 120 objects an hour, every one a receipt of an ok request: not above 20/h.
        v = rg(self.history())
        self.assertEqual(self.sv_unbounded(v), [], v['findings'])
        self.assertIn('receipts subtracted', self.text(v))

    def test_red_snapshot_deletes_write_receipts_too(self):
        v = rg(self.history(verb='snapshot_delete'))
        self.assertEqual(self.sv_unbounded(v), [], v['findings'])

    def test_a_leak_beside_the_receipts_still_fails(self):
        # The control: 30 objects an hour no request accounts for, above the 20/h bound.
        v = rg(self.history(extra_per_h=30))
        self.assertTrue(self.sv_unbounded(v), v['findings'])

    def test_the_subtraction_is_capped_at_the_trim(self):
        # Past its 4096th request the product trims old receipts: the subtraction stops growing,
        # so the receipts written after it count as growth again (120/h).
        v = rg(self.history(receipts_before=4096))
        self.assertTrue(self.sv_unbounded(v), v['findings'])
        self.assertIn('4096', self.text(v))

    def test_requests_not_answered_ok_subtract_nothing(self):
        # Answered ok, not invoked: a refused request writes no receipt, so 120/h with every request
        # refused is growth.
        h = self.history()
        for r in h.recs:
            if r['kind'] == 'complete' and r.get('verb') == 'snapshot':
                r['outcome'] = 'refused'
        v = rg(h)
        self.assertTrue(self.sv_unbounded(v), v['findings'])

    def test_other_verbs_subtract_nothing(self):
        # Only the receipt verbs (snapshot, snapshot_delete) write receipts: 120/h beside ok writes is growth.
        v = rg(self.history(verb='v3_op_write'))
        self.assertTrue(self.sv_unbounded(v), v['findings'])

    # A snapshot delete writes a receipt only on a version-1 HEAD; on version 0 it is v1.0's name-only
    # delete and writes none (seaweed-block core/host/volume/chunk_control.go:1155-1158,
    # core/frontend/chunkstore/snapshot_delete_target.go:10-17).
    def test_red_deletes_on_a_version_0_head_subtract_nothing(self):
        v = rg(self.history(verb='snapshot_delete', head_version=0))
        self.assertTrue(self.sv_unbounded(v), v['findings'])

    def test_red_deletes_with_no_observation_of_the_head_subtract_nothing(self):
        v = rg(self.history(verb='snapshot_delete', head_version=None))
        self.assertTrue(self.sv_unbounded(v), v['findings'])

    def test_snapshots_on_a_version_0_head_still_subtract(self):
        # A snapshot writes its receipt changed image or not, at either version.
        v = rg(self.history(verb='snapshot', head_version=0))
        self.assertEqual(self.sv_unbounded(v), [], v['findings'])


class RGSteadyLoadVolume(unittest.TestCase):
    """The 24 h soak's steady load volume (soak-24h.yaml load_volume ld,
    v3_capacity_load): set up about 0.02 h into the history (its create,
    attach and first cut, as soak 4f's session volume at 0.013 h), then
    written at a fixed rate to the end. RG judges its holder's series and
    its objects series on its own load: the setup calls are the same kind
    (gen_ops) as the load that goes on, so they never count as a load that
    ended. The control: the same volume whose load ends before the late
    window is not judged (late window lighter)."""

    base = RGRefined.base
    shape = dict(holders=('blockvolume-a-ld',), volumes=('ld',), load_volume='ld', t0_h=0.02,
                 per_owner={'blockvolume-a-ld': {'volume': lambda t: 'ld'}})

    def history(self, load):
        h = RGHist().start()
        for k, verb in enumerate(('create', 'attach', 'cut', 'observe')):
            h.op(int(0.013 * H) + k, 'ld', verb=verb)
        return h.run(24, load=load, **dict(self.base, **self.shape)).end()

    def test_green_a_steady_load_volume_on_4fs_clock_is_judged(self):
        v = rg(self.history(lambda t: 3))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['judged'], 6, v)   # rss, heap_inuse, fds, threads, wal of ld's holder; objects of ld
        for name in ('rss', 'heap_inuse', 'fds', 'threads'):
            load = v['coverage'][name]['load']
            key = next(k for k in load if k.startswith('blockvolume-a-ld '))
            self.assertTrue(load[key]['comparable'], (name, load))
            self.assertEqual(load[key]['attributed'], 'volume ld', (name, load))

    def test_red_the_same_volume_with_its_load_ended_before_the_late_window_is_not_judged(self):
        v = rg(self.history(lambda t: 3 if t < 12 else 0))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'late window lighter than the early hours' in f and 'blockvolume-a-ld' in f],
                        v['findings'])


class RGSetupBeforeSession(unittest.TestCase):
    """A session volume set up by the scenario inside its holder's warm-up
    (create, attach, cut, retain policy: four invokes, gen_ops, at about
    0.01 h), then a session whose own load (checkpoint cycles and session
    steps) is steady to the end. The warm-up is not judged, so the setup
    invokes there are no load that ended: the series are comparable."""

    base = RGRefined.base
    owner = 'blockvolume-a-v01 pid 4242 start 777'

    def history(self, cycles=lambda t: 1):
        h = RGHist().start()
        for k, verb in enumerate(('create', 'attach', 'cut', 'retain_policy')):
            h.op(int(0.01 * H) + k, 'v01', verb=verb)
        return h.run(24, t0_h=0.02, load=lambda t: 0, activity={'session_step': lambda t: 1, 'checkpoint_cycle': cycles},
                     **self.base).end()

    def test_setup_invokes_in_the_warm_up_only_are_comparable(self):
        steady = {h: 12 for h in range(24)}
        ok, why, det = hc._rg_load_matched(0.02, 24.0, {'gen_ops': {0: 4}, 'checkpoint_cycles': steady, 'session_steps': steady},
                                           times={'gen_ops': [int(0.01 * H) + k for k in range(4)]})
        self.assertTrue(ok, (why, det))
        self.assertNotIn('ended', det)

    def test_green_setup_in_the_warm_up_then_a_steady_session_passes(self):
        v = rg(self.history())
        self.assertEqual(v['coverage']['load']['volumes']['v01']['gen_ops'][0], 4, v['coverage']['load'])
        self.assertEqual(v['verdict'], 'PASS', v)
        for name in ('rss', 'heap_inuse', 'fds', 'threads'):
            self.assertTrue(v['coverage'][name]['load'][self.owner]['comparable'], (name, v['coverage'][name]['load']))

    # The negative controls: load inside the series' own interval still
    # decides, the warm-up included; only load before its first sample does not.
    def assertLighter(self, v, *words):
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertFalse(v['coverage']['rss']['load'][self.owner]['comparable'], v['coverage']['rss']['load'])
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'late window lighter' in f and all(w in f for w in words)],
                        v['findings'])

    def session_and_gen(self, gen, cycles=lambda t: 1):
        return RGHist().run(24, t0_h=0.02, load=gen, activity={'session_step': lambda t: 1, 'checkpoint_cycle': cycles},
                            **self.base).end()

    def test_red_a_kind_in_hours_2_to_5_then_none_ended(self):
        # (a) gen_ops in hours 2-5 only: under the early median (0), ended.
        self.assertLighter(rg(self.session_and_gen(lambda t: 1 if 2 <= t < 6 else 0)), 'gen_ops ended')

    def test_red_a_kind_in_the_early_median_then_none_is_lighter(self):
        # (a) gen_ops in hours 2-7: in the early median (12), none late.
        self.assertLighter(rg(self.session_and_gen(lambda t: 1 if 2 <= t < 8 else 0)), 'gen_ops 0 in hour')

    def test_red_a_driving_kind_under_half_late_is_lighter(self):
        # (b) the session's cycles at 2 a tick early, 0 or 1 late (under half).
        v = rg(self.session_and_gen(lambda t: 0, cycles=lambda t: 2 if t < 12 else int(round(t * 12)) % 2))
        self.assertLighter(v, 'checkpoint_cycles')

    def test_red_load_only_before_the_first_sample_is_never_comparable(self):
        # (c) the setup invokes and nothing after: no load in the series' hours.
        h = RGHist().start()
        for k, verb in enumerate(('create', 'attach', 'cut', 'retain_policy')):
            h.op(int(0.01 * H) + k, 'v01', verb=verb)
        v = rg(h.run(24, t0_h=0.02, load=lambda t: 0, **self.base).end())
        self.assertNotEqual(v['verdict'], 'PASS', v)
        d = v['coverage']['rss']['load'][self.owner]
        self.assertFalse(d['comparable'], d)

    def test_red_load_after_the_first_sample_in_its_hour_still_ended(self):
        # (d) gen_ops after t0 (0.02 h) inside hour 0 (at 0.5 h), none later:
        # the series' own load, warm-up or not: ended.
        e = RGHist()
        for k in range(4):
            e.op(int(0.5 * H) + k, 'v01', verb='create')
        h = merge_in(RGHist().run(24, t0_h=0.02, load=lambda t: 0, activity={'session_step': lambda t: 1, 'checkpoint_cycle': lambda t: 1},
                                  **self.base), e.recs).end()
        self.assertLighter(rg(h), 'gen_ops ended: 4')

    def test_red_load_after_t0_in_its_hour_still_ended_given_the_clocks(self):
        # (d) on _rg_load_matched with the records' clocks.
        steady = {h: 12 for h in range(24)}
        ok, why, det = hc._rg_load_matched(0.02, 24.0, {'gen_ops': {0: 4}, 'checkpoint_cycles': steady, 'session_steps': steady},
                                           times={'gen_ops': [int(0.5 * H) + k for k in range(4)]})
        self.assertFalse(ok, det)
        self.assertEqual(det['ended'], {'gen_ops': 4}, det)


class RGIdleVolume(unittest.TestCase):
    """RG-IDLE: a pool volume's objects series whose volume had no operation
    at all across its whole late window (the random run moved its load to
    other volumes) is judged by net zero growth: its objects at the last
    sample must not exceed its objects at the first sample after its last
    operation. A maintenance spike in between is allowed when it returns. An
    operation is any record naming the volume other than the reads the
    product names (RESOURCE_IDLE reads: the sample, the generator's step
    record, a store observation); an invoke is an operation from its invoke
    to its completion, to the end of the history when it has none. A late
    window that is neither comparable to the early hours nor fully idle stays
    UNKNOWN, and only the objects series is judged this way."""

    base = RGRefined.base

    def history(self, v02_objects, v02_load=lambda t: 1 if t < 6 else 0, extra=None):
        # v01 (the holder's volume) under steady load: every holder series
        # and v01's objects PASS, so the verdict is v02's objects alone.
        h = RGHist().run(24, volumes=('v01', 'v02'), load={'v01': lambda t: 1, 'v02': v02_load},
                         per_owner={'v02': {'objects': v02_objects}}, **self.base)
        if extra:
            merge_in(h, extra(RGHist()).recs)
        return h.end()

    def objects_v02(self, v):
        return v['coverage']['objects'].get('load', {}).get('v02', {})

    # The ruling's red control: an idle volume rising by one object an hour.
    def test_red_an_idle_volume_rising_one_object_an_hour_fails(self):
        v = rg(self.history(lambda t: 50 if t < 6 else 50 + int(t - 6)))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue([f for f in v['findings'] if f.startswith('IDLE GROWTH: objects v02') and 'rose from 50' in f], v['findings'])

    # The ruling's green control: a maintenance spike that returns.
    def test_green_an_idle_volume_with_a_returning_spike_passes(self):
        v = rg(self.history(lambda t: 50 + (30 if 15 <= t < 15.5 else 0) if t >= 6 else 50))
        self.assertEqual(v['verdict'], 'PASS', v)
        det = self.objects_v02(v)
        self.assertEqual(det.get('idle', {}).get('judged'), 'net zero growth', det)
        self.assertIn('v02', v['coverage']['objects']['owners'], v['coverage']['objects'])

    def test_green_an_idle_volume_flat_passes(self):
        v = rg(self.history(lambda t: 50))
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_an_idle_volume_that_ends_lower_passes(self):
        v = rg(self.history(lambda t: 50 if t < 12 else 40))
        self.assertEqual(v['verdict'], 'PASS', v)

    # Neither class: a partial late window stays UNKNOWN.
    def test_red_a_partial_late_window_stays_unknown(self):
        # Two ops an hour late against an early median of 12: lighter, not idle.
        v = rg(self.history(lambda t: 50, v02_load=lambda t: 1 if t < 12 else (1 if int(t * 12) % 6 == 0 else 0)))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'objects v02' in f and 'late window lighter' in f], v['findings'])

    def test_red_one_operation_inside_the_late_window_is_not_idle(self):
        v = rg(self.history(lambda t: 50, extra=lambda x: x.op(int(20 * H), 'v02')))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'objects v02' in f and 'its bound not judged' in f], v['findings'])

    def test_red_an_operation_completing_inside_the_late_window_is_not_idle(self):
        def extra(x):
            x._add({'kind': 'invoke', 'client': 'gen', 'verb': 'v3_op_write', 'volume': 'v02', 'mono_ns': int(10 * H), 'result': {}})
            x._add({'kind': 'complete', 'client': 'gen', 'verb': 'v3_op_write', 'volume': 'v02', 'of': x.recs[-1]['seq'],
                    'outcome': 'unknown', 'mono_ns': int(18 * H), 'result': {}})
            return x
        v = rg(self.history(lambda t: 50, extra=extra))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_red_an_invoke_never_completed_is_not_idle(self):
        def extra(x):
            x._add({'kind': 'invoke', 'client': 'gen', 'verb': 'v3_op_write', 'volume': 'v02', 'mono_ns': int(10 * H), 'result': {}})
            return x
        v = rg(self.history(lambda t: 50, extra=extra))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_red_a_record_other_than_a_read_inside_the_late_window_is_not_idle(self):
        v = rg(self.history(lambda t: 50, extra=lambda x: x.activity(int(20 * H), 'disconnect', 'v02')))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_reads_inside_the_late_window_keep_it_idle(self):
        def extra(x):
            for hh in range(7, 24):
                x.activity(int(hh * H) + 7, 'gen_step', 'v02', {'action': 'v3_op_observe'})
                x.activity(int(hh * H) + 8, 'observe', 'v02', {'files': ['HEAD']})
            return x
        v = rg(self.history(lambda t: 50, extra=extra))
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_the_baseline_is_the_first_sample_after_the_last_operation(self):
        # The last operation's object lands with it (hour 6): 50 -> 51, then
        # flat: net zero from the first sample after it.
        v = rg(self.history(lambda t: 50 if t < 6 else 51))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(self.objects_v02(v)['idle']['baseline'], 51, self.objects_v02(v))

    def test_red_a_holder_series_on_an_idle_volume_is_not_judged_by_it(self):
        # Only objects: the holder of an idle volume keeps the load rule.
        v = rg(RGHist().run(24, load=lambda t: 1 if t < 6 else 0, **self.base).end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue([f for f in v['findings'] if 'rss' in f and 'late window lighter' in f], v['findings'])
        self.assertIn('v01', v['coverage']['objects']['owners'], v['coverage']['objects'])

    def test_a_volume_with_no_operation_of_its_own_keeps_the_run_wide_load(self):
        # No operation on v02 anywhere: its series is held to the run-wide
        # load, as before, never to RG-IDLE (no last operation to measure from).
        v = rg(self.history(lambda t: 50, v02_load=lambda t: 0))
        det = self.objects_v02(v)
        self.assertEqual(det['attributed'], 'run-wide', det)
        self.assertNotIn('idle', det)


class RGIdleVolumeReview(unittest.TestCase):
    """RG-IDLE, review round 1. An operation on a volume is any record that
    names it in any role: its volume field, or an argument naming it or one
    of its snapshots (a restore names its source in args). Classification
    comes first: an idle late window is judged by RG-IDLE alone (a spike
    that returns to its baseline passes), every other series keeps the slope
    rule. A volume with any operation of its own is held to its own windows,
    never to the run-wide load. Window boundaries are integer nanoseconds."""

    case = RGIdleVolume()

    def test_red_a_late_restore_naming_the_volume_only_as_its_source_is_not_idle(self):
        v = rg(self.case.history(lambda t: 50, extra=lambda x: x.op(20 * H, 'v03', verb='restore', args={'source': 'v02', 'snapshot': 's1'})))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertNotIn('idle', self.case.objects_v02(v))

    def test_red_a_restore_naming_one_of_its_snapshots_is_not_idle(self):
        def extra(x):
            x.op(2 * H, 'v02', verb='snapshot', args={'name': 'v02-s1'})
            return x.op(20 * H, 'v03', verb='restore', args={'snapshot': 'v02-s1'})
        v = rg(self.case.history(lambda t: 50, extra=extra))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)

    def test_green_an_idle_spike_that_returns_to_its_baseline_passes(self):
        v = rg(self.case.history(lambda t: 10050 if 22 <= t < 24 else 50))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertFalse([f for f in v['findings'] if f.startswith('UNBOUNDED')], v['findings'])
        self.assertEqual(self.case.objects_v02(v)['idle']['judged'], 'net zero growth')

    def test_red_early_activity_without_a_load_count_is_held_to_its_own_windows(self):
        # A non-read record on v02 at hour 5 and no load-kind count: v02 is
        # idle after it, and +1 object while idle FAILs (not the run-wide
        # load's PASS).
        v = rg(self.case.history(lambda t: 50 if t < 10 else 51, v02_load=lambda t: 0,
                                 extra=lambda x: x.activity(5 * H, 'disconnect', 'v02')))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue([f for f in v['findings'] if f.startswith('IDLE GROWTH: objects v02')], v['findings'])

    def test_red_an_operation_at_the_late_windows_first_nanosecond_is_not_idle(self):
        # The series' samples run from 1000 ns to 24 h + 1000 ns: its late
        # window opens at 16 h + 1000 ns exactly.
        v = rg(self.case.history(lambda t: 50, extra=lambda x: x.op(16 * H + 1000, 'v02')))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertNotIn('idle', self.case.objects_v02(v))

    def test_an_operation_one_nanosecond_before_the_late_window_leaves_it_idle(self):
        v = rg(self.case.history(lambda t: 50, extra=lambda x: x.op(16 * H + 999, 'v02')))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(self.case.objects_v02(v)['idle']['judged'], 'net zero growth')


class RGLateDeleteExcluded(unittest.TestCase):
    """A volume's objects series whose volume has a delete record (an invoke
    of the product's delete verb naming it, whatever its answer) in the
    series' late window is excluded from RG and counted (coverage objects
    excluded_late_delete, finding 'excluded: late delete'): RG is then
    UNKNOWN, never PASS. The soak's generator never deletes a volume whose
    series RG judges, so the count is 0 in a run as planned."""

    case = RGIdleVolume()

    def history(self, v02_objects, v02_load=lambda t: 1 if t < 6 else 0, at_h=20.0, outcome='ok', sample_inside=True):
        # A delete of v02 at at_h (its invoke 500 ns before that tick's
        # sample, its complete 1000 ns after: the sample inside its span
        # when sample_inside), v02's samples after the complete dropped
        # when it is ok.
        inv, comp = int(at_h * H) + 500, int(at_h * H) + 2000
        if not sample_inside:
            inv = comp = int(at_h * H) + 2000

        def more(x):
            x._add({'kind': 'invoke', 'client': 'gen', 'op': 'Volume.Delete', 'verb': 'delete', 'volume': 'v02', 'mono_ns': inv, 'result': {}})
            x._add({'kind': 'complete', 'client': 'gen', 'op': 'Volume.Delete', 'verb': 'delete', 'volume': 'v02', 'of': x.recs[-1]['seq'],
                    'outcome': outcome, 'mono_ns': comp, 'result': {}})
            return x
        h = RGHist().run(24, volumes=('v01', 'v02'), load={'v01': lambda t: 1, 'v02': v02_load},
                         per_owner={'v02': {'objects': v02_objects}}, **self.case.base)
        if outcome == 'ok':
            h.recs = [r for r in h.recs if not (r.get('verb') == 'resource_sample' and r.get('volume') == 'v02' and r['mono_ns'] > comp)]
        merge_in(h, more(RGHist()).recs)
        return rg(h.end())

    def excluded(self, v):
        return [f for f in v['findings'] if f.startswith('excluded: late delete: objects v02')]

    def test_red_an_ok_delete_ending_an_idle_volume_is_excluded(self):
        v = self.history(lambda t: 50)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertEqual(len(self.excluded(v)), 1, v['findings'])
        self.assertEqual(v['coverage']['objects']['excluded_late_delete'], 1)

    def test_red_growth_before_a_late_delete_is_excluded_not_passed(self):
        v = self.history(lambda t: 50 if t < 6 else 50 + int(t - 6))
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertEqual(len(self.excluded(v)), 1, v['findings'])

    def test_red_a_refused_delete_on_a_loaded_volume_is_excluded(self):
        # Steady load to the end (comparable), a refused delete at 20 h.
        v = self.history(lambda t: 50, v02_load=lambda t: 1, outcome='refused')
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertEqual(len(self.excluded(v)), 1, v['findings'])

    def test_red_the_same_tick_value_tie_is_excluded(self):
        # The review's tie: sample 51 before the invoke, 50 during the delete.
        h = RGHist().run(24, volumes=('v01', 'v02'), load={'v01': lambda t: 1, 'v02': lambda t: 1 if t < 6 else 0},
                         per_owner={'v02': {'objects': lambda t: 50}}, **self.case.base)
        tick = 20 * H + 1000
        h.recs = [r for r in h.recs if not (r.get('verb') == 'resource_sample' and r.get('volume') == 'v02' and r['mono_ns'] > tick)]
        sample = max((r for r in h.recs if r.get('verb') == 'resource_sample' and r.get('volume') == 'v02'), key=lambda r: r['mono_ns'])
        sample['result']['objects'] = 51
        delete = RGHist().op(tick, 'v02', verb='delete')
        delete.recs[-1]['mono_ns'] = tick + 1
        completion = delete.recs.pop()
        delete._add(dict(sample, result=dict(sample['result'], objects=50)))
        delete._add(completion)
        merge_in(h, delete.recs)
        v = rg(h.end())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertEqual(len(self.excluded(v)), 1, v['findings'])

    def test_a_delete_before_the_late_window_is_not_excluded(self):
        # A refused delete at 3 h, under load: the volume idle from 6 h.
        v = self.history(lambda t: 50, at_h=3.0, outcome='refused')
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(self.excluded(v), [])
        self.assertEqual(v['coverage']['objects']['excluded_late_delete'], 0)

    def test_no_delete_counts_zero(self):
        v = rg(self.case.history(lambda t: 50))
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['coverage']['objects']['excluded_late_delete'], 0)

    def test_a_late_operation_recorded_after_the_last_sample_at_its_tick_is_not_a_delete(self):
        # The review's receipt-order history: a snapshot invoke and complete
        # at the last sample's tick, no delete: not idle, not excluded.
        v = rg(self.case.history(lambda t: 51 if t == 24 else 50,
                                 extra=lambda x: x.op(24 * H + 1000, 'v02', verb='snapshot', args={'name': 's1'})))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertNotIn('idle', self.case.objects_v02(v))
        self.assertEqual(self.excluded(v), [])


    def short_delete(self, last_sample_h, delete_h):
        # v02 under load for its first 15 minutes, its samples to
        # last_sample_h, an ok delete invoked at delete_h and completed
        # just after its last sample.
        h = RGHist().run(24, volumes=('v01', 'v02'), load={'v01': lambda t: 1, 'v02': lambda t: 1 if t < 0.25 else 0},
                         per_owner={'v02': {'objects': lambda t: 50}}, **self.case.base)
        last = int(last_sample_h * H) + 1000
        h.recs = [r for r in h.recs if not (r.get('verb') == 'resource_sample' and r.get('volume') == 'v02' and r['mono_ns'] > last)]
        delete = RGHist().op(int(delete_h * H) + 999, 'v02', verb='delete')
        delete.recs[-1]['mono_ns'] = last + 1
        merge_in(h, delete.recs)
        return rg(h.end())

    def test_a_short_series_with_a_late_delete_stays_a_not_judged_note(self):
        # The review's fixture: samples to 2 h (one hour after the warm-up,
        # under RG's 2 h), an ok delete spanning its last sample. Too short
        # for RG to judge (RG's own test, on the whole series): a not-judged
        # note, not excluded, not counted.
        v = self.short_delete(2.0, 2.0)
        self.assertEqual(v['coverage']['objects']['excluded_late_delete'], 0, v['coverage']['objects'])
        self.assertEqual(self.excluded(v), [])
        self.assertTrue([f for f in v['findings'] if f.startswith('objects v02') and 'fewer than RG judges' in f], v['findings'])
        self.assertNotIn('v02', v['coverage']['objects']['owners'])

    def test_red_the_short_test_is_on_the_whole_series_not_cut_at_the_delete(self):
        # Samples to 3.5 h (2.5 h after the warm-up: RG judges it), the ok
        # delete invoked at 2 h (cut there, under RG's 2 h): judged by RG's
        # test on the whole series, so excluded, never a short note.
        v = self.short_delete(3.5, 2.0)
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertEqual(len(self.excluded(v)), 1, v['findings'])
        self.assertEqual(v['coverage']['objects']['excluded_late_delete'], 1)

class RGReceiptOrder(unittest.TestCase):
    """The receipts subtracted from an objects sample are the ok receipt
    requests whose complete was recorded before the sample: by clock, and at
    one clock tick by record order (the complete's seq below the sample's).
    A receipt completed after the sample at its tick is not yet in it."""

    def test_red_a_receipt_completed_after_the_sample_at_its_tick_is_not_subtracted(self):
        # Samples at one tick, seq 5 and 7; a receipt completed there at seq 6.
        got = hc._rg_minus_receipts([(100, 5, 10), (100, 7, 10)], [(100, 6)], 9)
        self.assertEqual(got, [(100, 10), (100, 9)])

    def test_receipts_by_clock_and_the_trim_cap(self):
        got = hc._rg_minus_receipts([(50, 1, 10), (150, 9, 12), (250, 20, 13)], [(100, 3), (120, 4), (200, 12)], 2)
        self.assertEqual(got, [(50, 10), (150, 10), (250, 11)])
