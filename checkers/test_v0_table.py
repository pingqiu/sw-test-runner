"""Controls of the V0 baseline table writer (scenarios/v3block/v0-table.py):
it reads the history alone, one row per operation, every value from a typed
record; a source the history lacks reads "not reported", never 0; a
projection is a power fit whose exponent is printed, labelled projected."""
import contextlib
import importlib.util
import io
import json
import math
import tempfile
import unittest
from pathlib import Path

import history_check as hc

TABLE = Path(__file__).resolve().parent.parent / 'scenarios' / 'v3block' / 'v0-table.py'
_spec = importlib.util.spec_from_file_location('v0_table', TABLE)
vt = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(vt)

NR = 'not reported'
MIB = 1048576
STORE = 'SeaweedFS_filerStore_request_total{store="leveldb2",type="%s"}'
HTTP = 'SeaweedFS_filer_request_total{code="200",type="GET"}'


class Hist:
    """A synthetic V0 history, as the executor writes it. The filer's
    counters grow by `filer` finds per operation and 1 insert; the holder's
    and the master's peaks are read and reset by every observation."""

    def __init__(self):
        self.recs, self.t = [], 0
        self.finds, self.inserts, self.gets = 100, 10, 5
        self.hpid, self.mpid = 'p1', 1000

    def _add(self, r, dt=1000000):
        self.t += dt
        r['seq'] = len(self.recs) + 1
        r['mono_ns'] = self.t
        self.recs.append(r)
        return r['seq']

    def header(self, pattern='perchunk', tags='swblock_lab_bigvol'):
        self._add({'kind': 'observe', 'client': 'runner', 'verb': 'run_header',
                   'result': {'product_loop_interval': '', 'scale_pattern': pattern, 'build_tags': tags}})

    def op(self, verb, vol, args=None, outcome='ok', result=None, ms=5, op='M.A', finds=0):
        s = self._add({'kind': 'invoke', 'client': 'c1', 'op': op, 'verb': verb, 'volume': vol, 'args': args or {}})
        self.finds += finds
        self.inserts += 1 if finds else 0
        self._add({'kind': 'complete', 'of': s, 'client': 'c1', 'op': op, 'verb': verb, 'volume': vol, 'outcome': outcome, 'result': result or {}}, dt=ms * 1000000)

    def counters(self):
        return {STORE % 'find': self.finds, STORE % 'insert': self.inserts, HTTP: self.gets}

    def observe(self, vol, cut_seq=None, last_cut=None, head=None, heap=None, rss=None, pid='p1', last_pass=None, holder=True,
                dirty=0, snaps=(), hwm=None, mhwm=None, filer=True, peaks='reset'):
        res = {'head': {'gen': 1}, 'snapshots': list(snaps)}
        if filer:
            res['filer_counters_start'] = self.counters()
        if holder:
            res['holder'] = {'process_id': pid, 'head_writes': {}, 'unknown_outcome': {}, 'last_pass': last_pass, 'passes_ok': 0}
        res['chunk_stats'] = None if cut_seq is None else {'CutSeq': cut_seq, 'LastCut': last_cut, 'DirtyChunks': dirty}
        res['memory'] = None if heap is None else {'HeapAllocBytes': heap, 'RSSBytes': rss}
        res['head_bytes'] = head
        if not holder:
            # No holder listening: the step answers no process.
            res['holder_proc'] = {'pid': None, 'start': None, 'VmHWMBytes': None, 'VmRSSBytes': None, 'reset': False, 'why': 'nothing listening'}
        if hwm is not None:
            res['holder_proc'] = {'pid': 42 if pid == 'p1' else 43, 'start': pid, 'VmHWMBytes': hwm, 'VmRSSBytes': hwm // 2, 'reset': peaks == 'reset', 'why': ''}
        if mhwm is not None:
            res['master_proc'] = {'pid': self.mpid, 'start': str(self.mpid), 'VmHWMBytes': mhwm, 'VmRSSBytes': mhwm, 'reset': peaks == 'reset', 'why': ''}
        elif filer:
            res['master_proc'] = {'pid': None, 'start': None, 'VmHWMBytes': None, 'VmRSSBytes': None, 'reset': False, 'why': 'nothing listening'}
        if filer:
            self.gets += 2   # the observation's own listing reads
            res['filer_counters_end'] = self.counters()
        self._add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': vol, 'from_mono_ns': self.t + 1, 'result': res})

    def verify(self, vol, depth='bindings', ms=40, code=0):
        self.t += ms * 1000000
        self.recs.append({'seq': len(self.recs) + 1, 'kind': 'observe', 'client': 'c1', 'verb': 'verify', 'volume': vol,
                          'from_mono_ns': self.t - ms * 1000000, 'mono_ns': self.t,
                          'result': {'verify': {'exit': code, 'text': ['{"Complete":true}']}, 'verify_depth': depth}})

    def await_pass(self, vol, outcome='ok'):
        self._add({'kind': 'observe', 'client': 'runner', 'verb': 'await', 'volume': vol,
                   'result': {'volume': vol, 'field': 'holder.passes_ok', 'from': '0', 'to': '1', 'tries': 2, 'outcome': outcome, 'start': 'last'}}, dt=30 * 1000000)

    def write(self, d):
        p = Path(d) / 'history.jsonl'
        p.write_text(''.join(json.dumps(r) + '\n' for r in self.recs), encoding='utf-8')
        return str(p)


def v0_history(size=1 << 40, pattern='perchunk', wall=1.0):
    """The scenario's ruled operations, each between observations."""
    h = Hist()
    h.header(pattern)
    lc = {'CandidateChunks': 7, 'UploadedChunks': 6, 'BarrierPauseNs': 2500000}
    chunks = size // (4 * MIB)
    h.observe('v1', holder=False, mhwm=50 * MIB)
    h.op('create', 'v1', {'size_bytes': size}, ms=int(3 * wall))
    h.observe('v1', holder=False, mhwm=52 * MIB)
    h.op('attach', 'v1', {'server': 'a-v1'}, ms=int(100 * wall))
    h.observe('v1', cut_seq=0, head=40, heap=10 * MIB, rss=50 * MIB, hwm=60 * MIB, mhwm=52 * MIB)
    if pattern == 'perchunk':
        h.op('fill', 'v1', {'round': 'p2', 'chunks': chunks}, ms=int(1000 * wall))
        h.observe('v1', cut_seq=0, head=40, heap=11 * MIB, rss=60 * MIB, dirty=chunks, hwm=70 * MIB, mhwm=52 * MIB)
    h.op('cut', 'v1', {'timeout_seconds': 300}, ms=int(2000 * wall), finds=int(30 * wall),
         result={'stats': {'candidateChunks': chunks, 'uploadedChunks': chunks, 'barrierPauseNs': 1500000}, 'noop': False})
    h.observe('v1', cut_seq=1, last_cut=lc, head=300, heap=200 * MIB, rss=400 * MIB, hwm=int(512 * MIB * wall), mhwm=52 * MIB)
    h.op('write', 'v1', {'lba': 0, 'round': 'c1'})
    h.observe('v1', cut_seq=1, last_cut=lc, head=300, heap=200 * MIB, rss=400 * MIB, dirty=1, hwm=400 * MIB, mhwm=52 * MIB)
    h.op('cut', 'v1', {'timeout_seconds': 300}, ms=int(50 * wall), finds=3,
         result={'stats': {'candidateChunks': 1, 'uploadedChunks': 1, 'barrierPauseNs': 900000}})
    h.observe('v1', cut_seq=2, last_cut=lc, head=310, heap=200 * MIB, rss=400 * MIB, hwm=401 * MIB, mhwm=52 * MIB)
    h.verify('v1', ms=int(900 * wall))
    h.observe('v1', cut_seq=2, last_cut=lc, head=310, heap=200 * MIB, rss=400 * MIB, hwm=401 * MIB, mhwm=52 * MIB)
    # A snapshot cuts: its stats come from LastCut, CutSeq 2 -> 3.
    h.op('snapshot', 'v1', {'name': 's1'}, ms=int(60 * wall), finds=2)
    h.observe('v1', cut_seq=3, last_cut={'CandidateChunks': 0, 'UploadedChunks': 0, 'BarrierPauseNs': 400000}, head=420,
              heap=201 * MIB, rss=401 * MIB, snaps=['s1'], hwm=402 * MIB, mhwm=52 * MIB)
    h.op('kill', '', {'process': 'blockvolume:0', 'volume': 'v1', 'signal': 'TERM'}, ms=200)
    h.observe('v1', holder=False, snaps=['s1'], mhwm=52 * MIB)
    h.op('restart', '', {'process': 'blockvolume:0', 'volume': 'v1'}, ms=int(400 * wall))
    h.observe('v1', cut_seq=0, head=420, heap=90 * MIB, rss=300 * MIB, pid='p2', snaps=['s1'], hwm=310 * MIB, mhwm=52 * MIB)
    h.op('cut', 'v1', {'timeout_seconds': 300}, ms=int(70 * wall), result={'stats': {'candidateChunks': 1, 'uploadedChunks': 0, 'barrierPauseNs': 0}})
    h.observe('v1', cut_seq=1, last_cut=lc, head=420, heap=95 * MIB, rss=310 * MIB, pid='p2', snaps=['s1'], hwm=320 * MIB, mhwm=52 * MIB)
    # Cleaning at N = 1: the snapshot delete, then the await of the pass.
    h.op('snapshot_delete', 'v1', {'name': 's1', 'via': 'holder'}, ms=20, finds=1)
    h.observe('v1', cut_seq=1, last_cut=lc, head=330, pid='p2', hwm=330 * MIB, mhwm=52 * MIB, peaks='read')
    h.observe('v1', cut_seq=1, last_cut=lc, head=330, pid='p2', hwm=350 * MIB, mhwm=52 * MIB, peaks='read',
              last_pass={'atNs': 9, 'planned': 4, 'plannedChunks': 2, 'plannedRoots': 1, 'plannedSegments': 1})
    h.await_pass('v1')
    h.observe('v1', cut_seq=1, last_cut=lc, head=330, pid='p2', hwm=350 * MIB, mhwm=52 * MIB,
              last_pass={'atNs': 9, 'planned': 4, 'plannedChunks': 2, 'plannedRoots': 1, 'plannedSegments': 1})
    h.observe('v2', holder=False, mhwm=52 * MIB)
    h.op('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, ms=int(300 * wall))
    h.observe('v2', holder=False, mhwm=52 * MIB)
    h.op('attach', 'v2', {'server': 'a-v2'}, ms=int(500 * wall))
    h.observe('v2', cut_seq=0, head=50, heap=30 * MIB, rss=80 * MIB, pid='p3', mhwm=52 * MIB)
    h.observe('v1', cut_seq=1, last_cut=lc, head=420, heap=95 * MIB, rss=310 * MIB, pid='p2', hwm=320 * MIB, mhwm=52 * MIB)
    h.op('kill', '', {'process': 'blockmaster', 'signal': 'TERM'}, ms=100)
    h.observe('v1', cut_seq=1, last_cut=lc, head=420, heap=95 * MIB, rss=310 * MIB, pid='p2', hwm=320 * MIB)
    h.mpid = 1001
    h.op('restart', '', {'process': 'blockmaster'}, ms=int(800 * wall))
    h.observe('v1', cut_seq=1, last_cut=lc, head=420, heap=95 * MIB, rss=310 * MIB, pid='p2', hwm=320 * MIB, mhwm=int(80 * MIB * wall))
    h.op('stop', 'v2', {'server': 'a-v2', 'epoch': 1}, ms=300)
    h.observe('v2', holder=False, mhwm=80 * MIB)
    h.op('delete', 'v2', {'layout_id': 'x', 'request': 'delete-v2', 'attempt': 1}, ms=int(600 * wall))
    h.observe('v2', holder=False, mhwm=80 * MIB)
    return h


def rows_by_op(rows):
    return {(r['volume'], r['op']): r for r in rows}


class Rows(unittest.TestCase):
    def setUp(self):
        self.rows = vt.rows_of(v0_history().recs, 'r1')
        self.by = rows_by_op(self.rows)

    def test_one_row_per_operation_verify_and_cleaning(self):
        ops = [(r['volume'], r['op'], r['after']) for r in self.rows]
        self.assertEqual(ops, [
            ('v1', 'create#1', '-'), ('v1', 'attach#1', 'create'), ('v1', 'fill#1', 'attach'), ('v1', 'cut#1', 'fill'),
            ('v1', 'write#1', 'cut'), ('v1', 'cut#2', 'write'), ('v1', 'verify(bindings)#1', 'cut'), ('v1', 'snapshot#1', 'verify(bindings)'),
            ('v1', 'kill#1', 'snapshot'), ('v1', 'restart#1', 'kill'), ('v1', 'cut#3', 'restart'), ('v1', 'snapshot_delete#1', 'cut'),
            ('v1', 'clean#1', 'snapshot_delete'), ('v2', 'restore#1', '-'), ('v2', 'attach#1', 'restore'),
            ('v1', 'kill#2', 'clean'), ('v1', 'restart#2', 'kill'), ('v2', 'stop#1', 'attach'), ('v2', 'delete#1', 'stop')])

    def test_s_pattern_measures_and_tags(self):
        for r in self.rows:
            self.assertEqual((r['S'], r['pattern'], r['build_tags']), (1 << 40, 'perchunk', 'swblock_lab_bigvol'), r)
            self.assertTrue(r['measures'].startswith('present chunks'), r['measures'])
        z = vt.rows_of(v0_history(pattern='zero').recs, 'r1')
        self.assertTrue(all(r['measures'].startswith('chunk indices only') for r in z))
        self.assertTrue(all('not a stand-in for perchunk' in r['measures'] for r in z))

    def test_c_n_v(self):
        self.assertEqual((self.by[('v1', 'cut#1')]['C'], self.by[('v1', 'cut#2')]['C']), (262144, 1))
        self.assertEqual((self.by[('v1', 'verify(bindings)#1')]['N'], self.by[('v1', 'cut#3')]['N'], self.by[('v1', 'clean#1')]['N']), (0, 1, 1))
        self.assertEqual((self.by[('v1', 'create#1')]['V'], self.by[('v1', 'attach#1')]['V'], self.by[('v2', 'attach#1')]['V'], self.by[('v2', 'delete#1')]['V']), (0, 1, 2, 2))
        # No holder status before the create or the restart: C not reported.
        self.assertEqual((self.by[('v1', 'create#1')]['C'], self.by[('v1', 'restart#1')]['C']), (NR, NR))

    def test_a_cut_from_its_answer(self):
        r = self.by[('v1', 'cut#1')]
        self.assertEqual((r['candidates'], r['uploaded'], r['pause_ms'], r['cut_source'], r['wall_ms']), (262144, 262144, 1.5, 'answer', 2000.0))
        self.assertEqual((r['head_bytes'], r['heap_mib'], r['rss_mib'], r['holder_peak_mib']), (300, 200.0, 400.0, 512.0))
        # A 0 the product reported is a 0.
        r = self.by[('v1', 'cut#3')]
        self.assertEqual((r['uploaded'], r['pause_ms']), (0, 0.0))

    def test_another_operation_from_last_cut_when_cut_seq_rose(self):
        r = self.by[('v1', 'snapshot#1')]
        self.assertEqual((r['candidates'], r['uploaded'], r['pause_ms'], r['cut_source']), (0, 0, 0.4, 'LastCut'))
        r = self.by[('v1', 'write#1')]
        # The holder reported no pass yet (lastPass absent): "no pass", a fact.
        self.assertEqual((r['candidates'], r['cut_source'], r['cleaning']), ('no cut', 'CutSeq unchanged', 'no pass'))

    def test_the_filer_requests_of_the_window(self):
        r = self.by[('v1', 'cut#1')]
        self.assertEqual((r['filer_store'], r['filer_store_total'], r['filer_http_total']), ({'find': 30, 'insert': 1}, 31, 0))
        r = self.by[('v1', 'write#1')]
        self.assertEqual((r['filer_store'], r['filer_store_total']), ({'find': 0, 'insert': 0}, 0))

    def test_the_cleaning_row(self):
        r = self.by[('v1', 'clean#1')]
        self.assertEqual(r['cleaning'], {'planned': 4, 'chunks': 2, 'roots': 1, 'segments': 1})
        self.assertEqual((r['outcome'], r['wall_ms'], r['holder_peak_mib']), ('ok', 52.0, 350.0))
        # The polling observations' own listing reads are inside the window.
        self.assertEqual((r['filer_store_total'], r['filer_http_total']), (2, 2))

    def test_peaks(self):
        # The holder started during the attach: its whole life is the window.
        self.assertEqual(self.by[('v1', 'attach#1')]['holder_peak_mib'], 60.0)
        self.assertEqual(self.by[('v1', 'restart#1')]['holder_peak_mib'], 310.0)
        # The master restarted: its new process's peak.
        self.assertEqual(self.by[('v1', 'restart#2')]['master_peak_mib'], 80.0)
        self.assertEqual(self.by[('v1', 'create#1')]['master_peak_mib'], 52.0)

    def test_the_master_restart_and_the_verify(self):
        r = self.by[('v1', 'restart#2')]
        self.assertEqual((r['wall_ms'], r['outcome']), (800.0, 'ok'))
        r = self.by[('v1', 'verify(bindings)#1')]
        self.assertEqual((r['wall_ms'], r['outcome'], r['S']), (900.0, 'exit 0', 1 << 40))

    def test_the_restore_target_takes_its_sources_size(self):
        self.assertEqual(self.by[('v2', 'attach#1')]['S'], 1 << 40)

    def test_segment_and_manifest_counts_are_never_reported(self):
        for r in self.rows:
            for k in ('segment_reads', 'segment_writes', 'manifest_reads', 'manifest_writes'):
                self.assertEqual(r[k], NR, (r['op'], k))


class NotReportedNeverZero(unittest.TestCase):
    """Red controls: every absent source reads "not reported", never 0."""

    def test_absent_sources(self):
        h = Hist()
        h.header()
        h.op('create', 'v1', {'size_bytes': 1 << 30})
        h.observe('v1', holder=False, filer=False)   # no chunk_stats, memory, head_bytes, holder, peaks, filer
        # A cut whose answer carries no stats (an unknown), between
        # observations that hold none: nothing to take its numbers from.
        h.op('cut', 'v1', {}, outcome='unknown', result={'detail': 'timeout after 330s'})
        h.observe('v1', holder=False, filer=False)
        rows = rows_by_op(vt.rows_of(h.recs, 'r1'))
        r = rows[('v1', 'cut#1')]
        for k in ('C', 'candidates', 'uploaded', 'pause_ms', 'head_bytes', 'heap_mib', 'rss_mib', 'holder_peak_mib', 'master_peak_mib',
                  'cleaning', 'cut_source', 'filer_store', 'filer_store_total', 'filer_http_total'):
            self.assertEqual(r[k], NR, k)
        for k, v in r.items():
            if k in ('N', 'V'):
                continue
            self.assertFalse(v == 0 and not isinstance(v, bool), '%s reads 0 with no source' % k)

    def test_no_header_no_create_no_observation(self):
        h = Hist()
        h.op('cut', 'v1', {}, result={})
        r = vt.rows_of(h.recs, 'r1')[0]
        for k in ('S', 'C', 'N', 'pattern', 'measures', 'build_tags', 'candidates', 'head_bytes', 'heap_mib', 'rss_mib', 'cleaning', 'filer_store_total'):
            self.assertEqual(r[k], NR, k)

    def test_cut_seq_across_a_restart_is_not_compared(self):
        # CutSeq counts in one holder process: another process after the
        # operation makes the two readings incomparable.
        h = Hist()
        h.observe('v1', cut_seq=5, last_cut={'CandidateChunks': 1}, pid='p1')
        h.op('restart', '', {'process': 'blockvolume:0', 'volume': 'v1'})
        h.observe('v1', cut_seq=1, last_cut={'CandidateChunks': 9}, pid='p2')
        r = vt.rows_of(h.recs, 'r1')[0]
        self.assertEqual((r['candidates'], r['cut_source']), (NR, NR))

    def test_last_cut_without_its_fields(self):
        h = Hist()
        h.observe('v1', cut_seq=1, last_cut={}, head=10, heap=1, rss=1)
        h.op('snapshot', 'v1', {'name': 's'})
        h.observe('v1', cut_seq=2, last_cut={'CandidateChunks': None}, head=None, heap=1, rss=None)
        r = vt.rows_of(h.recs, 'r1')[0]
        self.assertEqual((r['candidates'], r['uploaded'], r['pause_ms'], r['head_bytes'], r['rss_mib']), (NR, NR, NR, NR, NR))

    def test_a_peak_not_reset_in_the_window_is_not_reported(self):
        # The same process, read but not reset before: its VmHWM may be older.
        h = Hist()
        h.observe('v1', cut_seq=1, hwm=900 * MIB, mhwm=90 * MIB, peaks='read')
        h.op('cut', 'v1', {}, result={})
        h.observe('v1', cut_seq=2, hwm=900 * MIB, mhwm=90 * MIB)
        r = vt.rows_of(h.recs, 'r1')[0]
        self.assertEqual((r['holder_peak_mib'], r['master_peak_mib']), (NR, NR))

    def test_a_counter_that_went_back_is_not_reported(self):
        h = Hist()
        h.observe('v1', cut_seq=1)
        h.finds = 3   # the filer restarted: its counters began again
        h.op('cut', 'v1', {}, result={})
        h.observe('v1', cut_seq=2)
        r = vt.rows_of(h.recs, 'r1')[0]
        self.assertEqual((r['filer_store'], r['filer_store_total'], r['filer_http_total']), (NR, NR, NR))

    def test_red_a_writer_that_defaults_to_zero_is_caught(self):
        # The seeded defect: a finish() that writes 0 for an absent value.
        # The same assertion as above fails on it.
        bad = lambda row: {k: (0 if row.get(k) is None else row[k]) for k in vt.COLUMNS}
        h = Hist()
        h.op('cut', 'v1', {}, result={})
        good = vt.rows_of(h.recs, 'r1')[0]
        orig = vt.finish
        try:
            vt.finish = bad
            seeded = vt.rows_of(h.recs, 'r1')[0]
        finally:
            vt.finish = orig
        self.assertEqual(good['candidates'], NR)
        self.assertEqual(seeded['candidates'], 0, 'the seeded defect did not take')
        self.assertNotEqual(seeded['candidates'], NR)


class Projection(unittest.TestCase):
    SIZES = (64 << 30, 256 << 30, 1 << 40)

    def rows(self, walls):
        rows = []
        for i, (s, w) in enumerate(zip(self.SIZES, walls)):
            rows += vt.rows_of(v0_history(s, wall=w).recs, 'r%d' % (i + 1))
        return rows

    def test_a_linear_measure_projects_linearly_with_its_exponent(self):
        proj, fits = vt.project(self.rows((1.0, 4.0, 16.0)), 10 << 40, 'perchunk')
        by = {r['op']: r for r in proj}
        r = by['cut#1']
        self.assertEqual((r['S'], r['outcome'], r['run']), (10 << 40, 'projected', 'projected'))
        self.assertTrue(r['basis'].startswith('projected: power fit over sizes 68719476736, 274877906944, 1099511627776'), r['basis'])
        # 2000 ms at 64 GiB, x4 per x4 in S: S^1, so 10 TiB (160 x 64 GiB) is 320000 ms.
        self.assertAlmostEqual(r['wall_ms'], 320000.0, places=0)
        self.assertIn('wall_ms ~ S^1.00 (r2 1.000, 3 sizes)', r['fit'])
        f = [f for f in fits if f['op'] == 'cut#1' and f['measure'] == 'wall_ms'][0]
        self.assertAlmostEqual(f['exponent'], 1.0, places=6)
        self.assertEqual(r['segment_reads'], NR)
        self.assertEqual(r['cleaning'], NR)

    def test_red_a_quadratic_measure_shows_as_quadratic_never_linear(self):
        # wall x16 per x4 in S: S^2. A linear projection would give 32000 x
        # 160 / 16 ... the power fit gives 2000 x 160^2.
        proj, fits = vt.project(self.rows((1.0, 16.0, 256.0)), 10 << 40, 'perchunk')
        r = {x['op']: x for x in proj}['cut#1']
        self.assertIn('wall_ms ~ S^2.00', r['fit'])
        self.assertAlmostEqual(r['wall_ms'], 2000.0 * 160 ** 2, delta=1.0)
        # What a straight line through the points would have said instead.
        xs = [s / float(64 << 30) for s in self.SIZES]
        ys = [2000.0, 32000.0, 512000.0]
        mx, my = sum(xs) / 3, sum(ys) / 3
        slope = sum((x - mx) * (y - my) for x, y in zip(xs, ys)) / sum((x - mx) ** 2 for x in xs)
        linear = my + slope * (160 - mx)
        self.assertGreater(abs(r['wall_ms'] - linear), 0.5 * r['wall_ms'], 'the projection is the linear one')

    def test_a_constant_measure_has_exponent_zero(self):
        proj, _ = vt.project(self.rows((1.0, 4.0, 16.0)), 10 << 40, 'perchunk')
        r = {x['op']: x for x in proj}['cut#2']
        # The one-chunk cut's head_bytes is 310 at every size.
        self.assertIn('head_bytes ~ S^0.00', r['fit'])
        self.assertEqual(r['head_bytes'], 310.0)

    def test_red_no_projection_from_one_size_over_a_measured_size_or_of_zeros(self):
        rows = vt.rows_of(v0_history(64 << 30).recs, 'r1')
        self.assertEqual(vt.project(rows, 10 << 40, 'perchunk'), ([], []))
        rows += vt.rows_of(v0_history(256 << 30).recs, 'r2')
        self.assertEqual(vt.project(rows, 256 << 30, 'perchunk'), ([], []))
        self.assertEqual(vt.project(rows, 10 << 40, 'zero'), ([], []))
        # A measure that is 0 is not fitted: the restart-then-cut uploaded 0.
        proj, _ = vt.project(rows, 10 << 40, 'perchunk')
        r = {x['op']: x for x in proj}['cut#3']
        self.assertEqual(r['uploaded'], NR)
        self.assertIn('uploaded not fitted (a value of 0 or less)', r['fit'])

    def test_power_fit(self):
        b, k, r2 = vt.power_fit([(1, 3.0), (2, 12.0), (4, 48.0)])
        self.assertAlmostEqual(b, 2.0)
        self.assertAlmostEqual(k, 3.0)
        self.assertAlmostEqual(r2, 1.0)
        self.assertIsNone(vt.power_fit([(1, 3.0), (1, 4.0)]))
        self.assertIsNone(vt.power_fit([(1, 0.0), (2, 4.0)]))
        self.assertTrue(math.isfinite(vt.power_fit([(1, 2.0), (2, 2.0)])[0]))


class Main(unittest.TestCase):
    def test_writes_json_and_markdown_from_the_history_alone(self):
        with tempfile.TemporaryDirectory() as d:
            hs = []
            for i, s in enumerate((64 << 30, 256 << 30)):
                sub = Path(d, str(i))
                sub.mkdir()
                hs.append(v0_history(s).write(sub))
            out_j, out_m = str(Path(d) / 't.json'), str(Path(d) / 't.md')
            self.assertEqual(vt.main(hs + ['--json', out_j, '--md', out_m, '--project-size', str(10 << 40)]), 0)
            j = json.loads(Path(out_j).read_text(encoding='utf-8'))
            self.assertEqual(j['columns'], list(vt.COLUMNS))
            self.assertEqual(len([r for r in j['rows'] if r['basis'] == 'measured']), 38)
            self.assertTrue(j['fits'])
            md = Path(out_m).read_text(encoding='utf-8')
            self.assertTrue(md.startswith('Pattern perchunk measures: present chunks'), md[:80])
            self.assertIn('| r1 | 68719476736 |', md)
            self.assertIn('| projected | 10995116277760 |', md)
            self.assertIn('Fits (projected values are labelled projected):', md)
            self.assertIn(NR, md)


class Checkers(unittest.TestCase):
    """The scenario's checkers read a V0 history (its fill verb too)."""

    def test_c0_passes_a_v0_history(self):
        h = v0_history()
        h._add({'kind': 'end', 'result': {'open_invocations': 0}})
        lines = [json.dumps(r) for r in h.recs]
        with contextlib.redirect_stdout(io.StringIO()):
            v = hc.check(lines)
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])


if __name__ == '__main__':
    unittest.main()
