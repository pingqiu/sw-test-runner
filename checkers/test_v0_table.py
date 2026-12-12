"""Controls of the V0 baseline table writer (scenarios/v3block/v0-table.py):
it reads the history alone, one row per operation, every value from a typed
record; a source the history lacks reads "not reported", never 0; only a
proved window is one operation's; a projection is a power fit of completed
ok work in one cohort, its exponent printed, labelled projected."""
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
    """A synthetic V0 history, as the executor writes it. Each operation adds
    `finds` filer finds (and one insert when it has any); each observation
    reads the counters first and last (its own listing adds 2 HTTP GETs in
    between), and reads the owned holder's and master's peaks (reset or
    read). Processes are launched inside operations (during), so their start
    (clock ticks of 10 ms) is later than the observation before's now_ticks."""

    def __init__(self):
        self.recs, self.t = [], 0
        self.finds, self.inserts, self.gets = 100, 10, 5
        self.holders = {}   # volume -> {pid, start, process_id, passes, last_pass}
        self.master = {'pid': 1000, 'start': '0'}

    def ticks(self):
        return self.t // 10000000

    def _add(self, r, dt=1000000):
        self.t += dt
        r['seq'] = len(self.recs) + 1
        r['mono_ns'] = self.t
        self.recs.append(r)
        return r['seq']

    def header(self, pattern='perchunk', tags='swblock_lab_bigvol', **extra):
        res = {'product_loop_interval': '', 'scale_pattern': pattern, 'build_tags': tags}
        res.update(extra)
        self._add({'kind': 'observe', 'client': 'runner', 'verb': 'run_header', 'result': res})

    def launch(self, vol, pid, process_id):
        self.holders[vol] = {'pid': pid, 'start': str(self.ticks()), 'process_id': process_id, 'passes': 0, 'last_pass': None}

    def op(self, verb, vol, args=None, outcome='ok', result=None, ms=5, finds=0, during=None, complete=True):
        s = self._add({'kind': 'invoke', 'client': 'c1', 'op': 'M.A', 'verb': verb, 'volume': vol, 'args': args or {}})
        self.t += ms * 1000000
        if during:
            during()
        self.finds += finds
        self.inserts += 1 if finds else 0
        if complete:
            self._add({'kind': 'complete', 'of': s, 'client': 'c1', 'op': 'M.A', 'verb': verb, 'volume': vol, 'outcome': outcome, 'result': result or {}}, dt=0)

    def counters(self):
        return {STORE % 'find': self.finds, STORE % 'insert': self.inserts, HTTP: self.gets}

    def proc(self, p, hwm, peaks):
        if p is None:
            return {'pid': None, 'start': None, 'VmHWMBytes': None, 'VmRSSBytes': None, 'reset': False, 'now_ticks': self.ticks(), 'why': 'port held by no process'}
        return {'pid': p['pid'], 'start': p['start'], 'VmHWMBytes': hwm, 'VmRSSBytes': hwm // 2, 'reset': peaks == 'reset', 'now_ticks': self.ticks(), 'why': ''}

    def observe(self, vol, cut_seq=None, last_cut=None, head=None, heap=None, rss=None, dirty=0, snaps=(),
                hwm=64 * MIB, mhwm=52 * MIB, filer=True, peaks='reset', extra=None):
        res = {'head': {'gen': 1}, 'snapshots': list(snaps)}
        if filer:
            res['filer_counters_start'] = self.counters()
        h = self.holders.get(vol)
        if h:
            res['holder'] = {'process_id': h['process_id'], 'head_writes': {}, 'unknown_outcome': {}, 'last_pass': h['last_pass'], 'passes_ok': h['passes'],
                             'running': h.get('running')}
        res['chunk_stats'] = None if cut_seq is None else {'CutSeq': cut_seq, 'LastCut': last_cut, 'DirtyChunks': dirty}
        res['memory'] = None if heap is None else {'HeapAllocBytes': heap, 'RSSBytes': rss}
        res['head_bytes'] = head
        if peaks:
            res['holder_proc'] = self.proc(h, hwm, peaks)
            res['master_proc'] = self.proc(self.master, mhwm, peaks)
        if filer:
            self.gets += 2   # the observation's own listing reads
            res['filer_counters_end'] = self.counters()
        res.update(extra or {})
        self._add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': vol, 'from_mono_ns': self.t + 1, 'result': res})

    def verify(self, vol, depth='bindings', ms=40, code=0):
        self.t += ms * 1000000
        self.recs.append({'seq': len(self.recs) + 1, 'kind': 'observe', 'client': 'c1', 'verb': 'verify', 'volume': vol,
                          'from_mono_ns': self.t - ms * 1000000, 'mono_ns': self.t,
                          'result': {'verify': {'exit': code, 'text': ['{"Complete":true}']}, 'verify_depth': depth}})

    def probe(self, vol, outcome='ok', span_ns=1234567890, start_to_end_ns=987654321, started_after=True, baseline_from='observe before the trigger',
              counts=None, deadline=False):
        """The runner-timed probe of a pass end after a snapshot delete (v3_op_await_maintenance): one observe record
        await_maintenance; span_ns its invoke_to_end_observed_ns, start_to_end_ns its observed_start_to_end_ns (None:
        no start seen), started_after its started_after_invoke (True, False or None)."""
        res = {'volume': vol, 'outcome': outcome, 'trigger': 'snapshot_delete', 'every_ms': 100, 'within_seconds': 1800, 'polls': 12,
               'passes_ok_before': 0, 'passes_ok_after': 1 if outcome == 'ok' else 0, 'baseline_from': baseline_from}
        if outcome == 'ok':
            res.update(trigger_mono_ns=self.t - 20000000, observed_mono_ns=self.t + span_ns - 20000000, invoke_to_end_observed_ns=span_ns,
                       observed_start_ns=None if start_to_end_ns is None else 9 - start_to_end_ns, observed_end_ns=9,
                       observed_start_to_end_ns=start_to_end_ns, pass_ns=None, paired=False,
                       pairing_why='the status records no pass start', started_after_invoke=started_after,
                       started_after_invoke_why='fixture', error='', planned=4, removed=4, pass_error_names_deadline=deadline)
            res.update(counts if counts is not None else
                       {'planned_chunks': 2, 'removed_chunks': 2, 'removed_roots': 1, 'removed_segments': 1})
        else:
            res['why'] = 'no new pass within 1800s'
        self._add({'kind': 'observe', 'client': 'runner', 'verb': 'await_maintenance', 'volume': vol, 'result': res}, dt=0)

    def await_pass(self, vol, outcome='ok'):
        self._add({'kind': 'observe', 'client': 'runner', 'verb': 'await', 'volume': vol,
                   'result': {'volume': vol, 'field': 'holder.passes_ok', 'from': '0', 'to': '1', 'tries': 2, 'outcome': outcome, 'start': 'last'}}, dt=30 * 1000000)

    def end(self):
        self._add({'kind': 'end', 'result': {'open_invocations': 0}})

    def write(self, d):
        p = Path(d) / 'history.jsonl'
        p.write_text(''.join(json.dumps(r) + '\n' for r in self.recs), encoding='utf-8')
        return str(p)


LC = {'CandidateChunks': 7, 'UploadedChunks': 6, 'BarrierPauseNs': 2500000}
PASS = {'atNs': 9, 'planned': 4, 'plannedChunks': 2, 'plannedRoots': 1, 'plannedSegments': 1}


def v0_history(size=1 << 40, pattern='perchunk', wall=1.0, tags='swblock_lab_bigvol', probe='ok'):
    """The scenario's ruled operations, each between observations; probe: the first cleaning's maintenance probe
    outcome (None: no probe)."""
    h = Hist()
    h.header(pattern, tags)
    chunks = size // (4 * MIB)
    h.observe('v1')
    h.op('create', 'v1', {'size_bytes': size}, ms=int(3 * wall))
    h.observe('v1')
    h.op('attach', 'v1', {'server': 'a-v1'}, ms=int(100 * wall), during=lambda: h.launch('v1', 42, 'p1'))
    h.observe('v1', cut_seq=0, head=40, heap=10 * MIB, rss=50 * MIB, hwm=60 * MIB)
    if pattern == 'perchunk':
        h.op('fill', 'v1', {'round': 'p2', 'chunks': chunks}, ms=int(1000 * wall))
        h.observe('v1', cut_seq=0, head=40, heap=11 * MIB, rss=60 * MIB, dirty=chunks, hwm=70 * MIB)
    h.op('cut', 'v1', {'timeout_seconds': 300}, ms=int(2000 * wall), finds=int(30 * wall),
         result={'stats': {'candidateChunks': chunks, 'uploadedChunks': chunks, 'barrierPauseNs': 1500000}, 'noop': False})
    h.observe('v1', cut_seq=1, last_cut=LC, head=300, heap=200 * MIB, rss=400 * MIB, hwm=int(512 * MIB * wall))
    h.op('write', 'v1', {'lba': 0, 'round': 'c1'})
    h.observe('v1', cut_seq=1, last_cut=LC, head=300, heap=200 * MIB, rss=400 * MIB, dirty=1, hwm=400 * MIB)
    h.op('cut', 'v1', {'timeout_seconds': 300}, ms=int(50 * wall), finds=3,
         result={'stats': {'candidateChunks': 1, 'uploadedChunks': 1, 'barrierPauseNs': 900000}})
    h.observe('v1', cut_seq=2, last_cut=LC, head=310, heap=200 * MIB, rss=400 * MIB, hwm=401 * MIB)
    h.verify('v1', ms=int(900 * wall))
    h.observe('v1', cut_seq=2, last_cut=LC, head=310, heap=200 * MIB, rss=400 * MIB, hwm=401 * MIB)
    # A snapshot cuts: its stats come from LastCut, CutSeq 2 -> 3.
    h.op('snapshot', 'v1', {'name': 's1'}, ms=int(60 * wall), finds=2)
    h.observe('v1', cut_seq=3, last_cut={'CandidateChunks': 0, 'UploadedChunks': 0, 'BarrierPauseNs': 400000}, head=420,
              heap=201 * MIB, rss=401 * MIB, snaps=['s1'], hwm=402 * MIB)
    h.op('kill', '', {'process': 'blockvolume:0', 'volume': 'v1', 'signal': 'TERM'}, ms=200, during=lambda: h.holders.pop('v1'))
    h.observe('v1', snaps=['s1'])
    h.op('restart', '', {'process': 'blockvolume:0', 'volume': 'v1'}, ms=int(400 * wall), during=lambda: h.launch('v1', 43, 'p2'))
    h.observe('v1', cut_seq=0, head=420, heap=90 * MIB, rss=300 * MIB, snaps=['s1'], hwm=310 * MIB)
    h.op('cut', 'v1', {'timeout_seconds': 300}, ms=int(70 * wall), result={'stats': {'candidateChunks': 1, 'uploadedChunks': 0, 'barrierPauseNs': 0}})
    h.observe('v1', cut_seq=1, last_cut=LC, head=420, heap=95 * MIB, rss=310 * MIB, snaps=['s1'], hwm=320 * MIB)
    # Cleaning at N = 1: the snapshot delete, then the await of the pass.
    h.op('snapshot_delete', 'v1', {'name': 's1', 'via': 'holder'}, ms=20, finds=1)
    if probe:
        h.probe('v1', outcome=probe)
    h.observe('v1', cut_seq=1, last_cut=LC, head=330, hwm=330 * MIB, peaks='read')
    h.holders['v1'].update(passes=1, last_pass=PASS)
    h.observe('v1', cut_seq=1, last_cut=LC, head=330, hwm=350 * MIB, peaks='read')
    h.await_pass('v1')
    h.observe('v1', cut_seq=1, last_cut=LC, head=330, hwm=350 * MIB)
    h.observe('v2')
    h.op('restore', 'v2', {'source': 'v1', 'snapshot': 's1'}, ms=int(300 * wall))
    h.observe('v2')
    h.op('attach', 'v2', {'server': 'a-v2'}, ms=int(500 * wall), during=lambda: h.launch('v2', 44, 'p3'))
    h.observe('v2', cut_seq=0, head=50, heap=30 * MIB, rss=80 * MIB, hwm=90 * MIB)
    h.observe('v1', cut_seq=1, last_cut=LC, head=420, heap=95 * MIB, rss=310 * MIB, hwm=320 * MIB)
    h.op('kill', '', {'process': 'blockmaster', 'signal': 'TERM'}, ms=100, during=lambda: setattr(h, 'master', None))
    h.observe('v1', cut_seq=1, last_cut=LC, head=420, heap=95 * MIB, rss=310 * MIB, hwm=320 * MIB)
    h.op('restart', '', {'process': 'blockmaster'}, ms=int(800 * wall), during=lambda: setattr(h, 'master', {'pid': 1001, 'start': str(h.ticks())}))
    h.observe('v1', cut_seq=1, last_cut=LC, head=420, heap=95 * MIB, rss=310 * MIB, hwm=320 * MIB, mhwm=int(80 * MIB * wall))
    h.observe('v2', cut_seq=0, head=50, hwm=90 * MIB)
    h.op('stop', 'v2', {'server': 'a-v2', 'epoch': 1}, ms=300, during=lambda: h.holders.pop('v2'))
    h.observe('v2')
    h.op('delete', 'v2', {'layout_id': 'x', 'request': 'delete-v2', 'attempt': 1}, ms=int(600 * wall))
    h.observe('v2')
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
            ('v1', 'maintenance#1', 'snapshot_delete'), ('v1', 'clean#1', 'snapshot_delete'), ('v2', 'restore#1', '-'), ('v2', 'attach#1', 'restore'),
            ('v1', 'kill#2', 'clean'), ('v1', 'restart#2', 'kill'), ('v2', 'stop#1', 'attach'), ('v2', 'delete#1', 'stop')])
        # Every window is proved but the snapshot delete's: the await of the
        # pass it kicked starts in it (its first try is that window's end).
        self.assertEqual([(r['op'], r['window']) for r in self.rows if r['window'] != 'proved'],
                         [('snapshot_delete#1', 'shared with: await'), ('maintenance#1', NR)])

    def test_s_pattern_measures_and_tags(self):
        for r in self.rows:
            self.assertEqual((r['S'], r['pattern'], r['build_tags']), (1 << 40, 'perchunk', 'swblock_lab_bigvol'), r)
            self.assertTrue(r['measures'].startswith('workload pattern perchunk'), r['measures'])
            self.assertIn('not an observed state', r['measures'])
        z = vt.rows_of(v0_history(pattern='zero').recs, 'r1')
        self.assertTrue(all(r['measures'].startswith('workload pattern zero') for r in z))
        self.assertTrue(all('not a stand-in for perchunk' in r['measures'] for r in z))

    def test_the_holder_memory_limit_from_the_attach(self):
        # The attach records the limit it passed; none passed is "default",
        # never 0; a 0 passed is 0; before any attach of the volume there is
        # no holder.
        self.assertIn('holder_memory_limit_mib', vt.COLUMNS)
        for mem, want in ((None, 'default'), (2048, 2048), (0, 0)):
            by = rows_by_op(vt.rows_of(small(SIZES[0], mem=mem).recs, 'r1'))
            self.assertEqual(by[('v1', 'create#1')]['holder_memory_limit_mib'], 'no holder', mem)
            for op in ('attach#1', 'cut#1', 'verify(bindings)#1'):
                self.assertEqual(by[('v1', op)]['holder_memory_limit_mib'], want, (mem, op))
        # A holder started again keeps its command line: the restart's rows
        # keep the attach's limit; the restore target's own attach decides v2's.
        for (vol, op), r in self.by.items():
            want = 'no holder' if op in ('create#1', 'restore#1') else 'default'
            self.assertEqual(r['holder_memory_limit_mib'], want, (vol, op))
        h = v0_history()
        for r in h.recs:
            if r.get('verb') == 'attach' and r['volume'] == 'v1' and r['kind'] == 'invoke':
                r['args']['holder_memory_limit_mib'] = 2048
        by = rows_by_op(vt.rows_of(h.recs, 'r1'))
        self.assertEqual([by[('v1', o)]['holder_memory_limit_mib'] for o in ('create#1', 'attach#1', 'restart#1', 'cut#3', 'kill#2')], ['no holder', 2048, 2048, 2048, 2048])
        self.assertEqual([by[('v2', o)]['holder_memory_limit_mib'] for o in ('restore#1', 'attach#1', 'delete#1')], ['no holder', 'default', 'default'])
        # A limit that is not a number in the record is not reported, never a value.
        h = small(SIZES[0], mem='2048')
        self.assertEqual(rows_by_op(vt.rows_of(h.recs, 'r1'))[('v1', 'cut#1')]['holder_memory_limit_mib'], NR)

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
        # The same holder counted no new pass: "no pass", a fact.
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
        # Launched inside the operation (start after the reading before).
        self.assertEqual(self.by[('v1', 'attach#1')]['holder_peak_mib'], 60.0)
        self.assertEqual(self.by[('v1', 'restart#1')]['holder_peak_mib'], 310.0)
        self.assertEqual(self.by[('v1', 'restart#2')]['master_peak_mib'], 80.0)
        # The same owned identity, reset by the observation before.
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


class MaintenanceProbe(unittest.TestCase):
    """The runner's probe of a pass end after a snapshot delete is its own row (op maintenance#N): delete_to_end_ms (the
    delete's invoke to the poll that saw a pass end), observed_start_to_end_ms (from a start seen running to an end
    seen; it may span more than one attempt: never a pass duration), started_after_invoke (the temporal flag: whether
    the pass that ended began after the invoke; never a cause), and the pass's counts; no other row changes: no
    window, no fit, no 'after'."""

    def row(self, **kw):
        h = Hist()
        h.header()
        h.op('create', 'v1', {'size_bytes': 1 << 30})
        h.op('snapshot_delete', 'v1', {'name': 's1'})
        h.probe('v1', **kw)
        return rows_by_op(vt.rows_of(h.recs, 'r1'))[('v1', 'maintenance#1')]

    def test_the_probe_row(self):
        rows = vt.rows_of(v0_history().recs, 'r1')
        r = rows_by_op(rows)[('v1', 'maintenance#1')]
        self.assertEqual((r['outcome'], r['delete_to_end_ms'], r['observed_start_to_end_ms'], r['started_after_invoke'], r['after'], r['S']),
                         ('ok', 1234.568, 987.654, True, 'snapshot_delete', 1 << 40))
        for k in ('wall_ms', 'window', 'candidates', 'pause_ms', 'cleaning', 'filer_store_total', 'holder_peak_mib', 'C', 'N'):
            self.assertEqual(r[k], NR, k)
        self.assertFalse(vt.eligible(r))
        for c in ('delete_to_end_ms', 'observed_start_to_end_ms', 'started_after_invoke'):
            self.assertEqual({x[c] for x in rows if x['op'] != 'maintenance#1'}, {NR}, c)

    def test_no_start_seen_has_no_start_to_end(self):
        self.assertNotIn(('v1', 'maintenance#1'), rows_by_op(vt.rows_of(v0_history(probe=None).recs, 'r1')))
        r = self.row(start_to_end_ns=None)
        self.assertEqual((r['delete_to_end_ms'], r['observed_start_to_end_ms']), (1234.568, NR))

    def test_the_pass_values_only_when_the_pass_began_after_the_invoke(self):
        # never a cause: the values are reported only with runner evidence that the pass began after the invoke
        # (started_after_invoke true); a pass that ended between the baseline and the delete is new at the first poll,
        # and its values are not the delete's pass's (F12 compares two passes, each with its own kick)
        cols = ('delete_to_end_ms', 'observed_start_to_end_ms', 'planned_chunks', 'removed_chunks', 'removed_roots', 'removed_segments',
                'pass_error_names_deadline')
        r = self.row(started_after=True)
        self.assertEqual(tuple(r[c] for c in cols) + (r['started_after_invoke'],), (1234.568, 987.654, 2, 2, 1, 1, False, True))
        for flag in (False, None):
            r = self.row(started_after=flag)
            self.assertEqual({r[c] for c in cols}, {NR}, flag)
            self.assertEqual(r['started_after_invoke'], NR if flag is None else flag)

    def test_each_cleanings_probe_is_its_own_row(self):
        # two snapshot deletes, each followed by its probe (F12: two passes, each with its own kick): maintenance#1
        # and maintenance#2, each from its own record, and no other row changes
        def hist(second):
            h = v0_history()
            recs = h.recs
            h2 = Hist()
            h2.recs, h2.t, h2.holders, h2.master = recs, h.t, h.holders, h.master
            h2.op('snapshot_delete', 'v1', {'name': 's11', 'via': 'holder'}, ms=20)
            if second:
                h2.probe('v1', span_ns=2500000000, start_to_end_ns=None)
            h2.observe('v1')
            return h2.recs
        rows = vt.rows_of(hist(True), 'r1')
        by = rows_by_op(rows)
        self.assertEqual((by[('v1', 'maintenance#1')]['delete_to_end_ms'], by[('v1', 'maintenance#2')]['delete_to_end_ms']), (1234.568, 2500.0))
        self.assertEqual((by[('v1', 'maintenance#2')]['observed_start_to_end_ms'], by[('v1', 'maintenance#2')]['after']), (NR, 'snapshot_delete'))
        others = [r for r in rows if not r['op'].startswith('maintenance#')]
        self.assertEqual(others, [r for r in vt.rows_of(hist(False), 'r1') if not r['op'].startswith('maintenance#')])

    def test_the_passes_counts_compare_two_probes(self):
        # F12: two passes, each its own kick; the first ends on its deadline having removed part, the second the rest
        h = v0_history(probe=None)
        h.op('snapshot_delete', 'v1', {'name': 's1x', 'via': 'holder'}, ms=20)
        h.probe('v1', counts={'planned_chunks': 9000, 'removed_chunks': 5000, 'removed_roots': 1, 'removed_segments': 40}, deadline=True)
        h.observe('v1')
        h.op('snapshot_delete', 'v1', {'name': 's11', 'via': 'holder'}, ms=20)
        h.probe('v1', counts={'planned_chunks': 4000, 'removed_chunks': 4000, 'removed_roots': 2, 'removed_segments': 30}, deadline=False)
        h.observe('v1')
        rows = vt.rows_of(h.recs, 'r1')
        by = rows_by_op(rows)
        cols = ('planned_chunks', 'removed_chunks', 'removed_roots', 'removed_segments', 'pass_error_names_deadline')
        self.assertEqual(tuple(by[('v1', 'maintenance#1')][c] for c in cols), (9000, 5000, 1, 40, True))
        self.assertEqual(tuple(by[('v1', 'maintenance#2')][c] for c in cols), (4000, 4000, 2, 30, False))
        # never fitted; no other row carries them
        for c in cols:
            self.assertIn(c, vt.COLUMNS)
            self.assertNotIn(c, vt.NUMERIC)
            self.assertEqual({r[c] for r in rows if not r['op'].startswith('maintenance#')}, {NR}, c)
        # an unknown probe: not reported
        r = self.row(outcome='unknown')
        self.assertEqual({r[c] for c in cols}, {NR})

    def test_an_unknown_probe_reports_no_measure(self):
        r = rows_by_op(vt.rows_of(v0_history(probe='unknown').recs, 'r1'))[('v1', 'maintenance#1')]
        self.assertEqual((r['outcome'], r['delete_to_end_ms'], r['observed_start_to_end_ms'], r['started_after_invoke']), ('unknown', NR, NR, NR))

    def test_red_the_probe_changes_no_other_row(self):
        with_probe = [r for r in vt.rows_of(v0_history().recs, 'r1') if r['op'] != 'maintenance#1']
        without = vt.rows_of(v0_history(probe=None).recs, 'r1')
        self.assertEqual(len(with_probe), len(without))
        for a, b in zip(with_probe, without):
            for k in vt.COLUMNS:
                self.assertEqual(a[k], b[k], (a['op'], k))

    def test_the_columns(self):
        for c in ('delete_to_end_ms', 'observed_start_to_end_ms', 'started_after_invoke'):
            self.assertIn(c, vt.COLUMNS)
            self.assertNotIn(c, vt.NUMERIC)  # never fitted or compared
        # never a pass duration, never a cause, never a claim that the pass bound was hit
        for c in ('pass_elapsed_ms', 'pass_ms', 'attributed', 'pass_deadline_hit'):
            self.assertNotIn(c, vt.COLUMNS)


class Retention(unittest.TestCase):
    """A retention pass at the cap (v3_op_retain, between observations of its volume) is its own row, retain#1, timed
    by its invoke and completion, in a cohort of its own (never fitted with another operation); its policy steps are
    rows of their own too."""

    def test_the_retain_row(self):
        h = v0_history()
        h.observe('v1', snaps=['s%d' % i for i in range(2, 12)])
        h.op('retain_policy', 'v1', {'keep_newest': 8, 'keep_younger_seconds': 0}, ms=40)
        h.observe('v1', snaps=['s%d' % i for i in range(2, 12)])
        h.op('retain', 'v1', {'timeout_seconds': 300}, ms=900, result={'deleted': ['s3'], 'refused': ['s2']})
        h.observe('v1', snaps=['s2'] + ['s%d' % i for i in range(4, 12)])
        rows = vt.rows_of(h.recs, 'r1')
        by = rows_by_op(rows)
        r = by[('v1', 'retain#1')]
        self.assertEqual((r['outcome'], r['wall_ms'], r['window'], r['N'], r['after']), ('ok', 900.0, 'proved', 10, 'retain_policy'))
        self.assertIn(('v1', 'retain_policy#1'), by)
        # its cohort is its own op: never fitted with another operation
        self.assertEqual(vt._key(r)[1], 'retain#1')
        self.assertNotEqual(vt._key(r)[1], vt._key(by[('v1', 'retain_policy#1')])[1])


class NotReportedNeverZero(unittest.TestCase):
    """Red controls: every absent source reads "not reported", never 0."""

    def test_absent_sources(self):
        h = Hist()
        h.header()
        h.op('create', 'v1', {'size_bytes': 1 << 30})
        h.observe('v1', filer=False, peaks=None)   # no chunk_stats, memory, head_bytes, holder, peaks, filer
        # A cut whose answer carries no stats (an unknown), between
        # observations that hold none: nothing to take its numbers from.
        h.op('cut', 'v1', {}, outcome='unknown', result={'detail': 'timeout after 330s'})
        h.observe('v1', filer=False, peaks=None)
        r = rows_by_op(vt.rows_of(h.recs, 'r1'))[('v1', 'cut#1')]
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
        self.assertEqual(r['window'], 'no boundary observation')

    def test_cut_seq_across_a_restart_is_not_compared(self):
        # CutSeq counts in one holder process: another process after the
        # operation makes the two readings incomparable.
        h = Hist()
        h.launch('v1', 42, 'p1')
        h.observe('v1', cut_seq=5, last_cut={'CandidateChunks': 1})
        h.op('restart', '', {'process': 'blockvolume:0', 'volume': 'v1'}, during=lambda: h.launch('v1', 43, 'p2'))
        h.observe('v1', cut_seq=1, last_cut={'CandidateChunks': 9})
        r = vt.rows_of(h.recs, 'r1')[0]
        self.assertEqual((r['candidates'], r['cut_source']), (NR, NR))

    def test_last_cut_without_its_fields(self):
        h = Hist()
        h.launch('v1', 42, 'p1')
        h.observe('v1', cut_seq=1, last_cut={}, head=10, heap=1, rss=1)
        h.op('snapshot', 'v1', {'name': 's'})
        h.observe('v1', cut_seq=2, last_cut={'CandidateChunks': None}, head=None, heap=1, rss=None)
        r = vt.rows_of(h.recs, 'r1')[0]
        self.assertEqual((r['candidates'], r['uploaded'], r['pause_ms'], r['head_bytes'], r['rss_mib']), (NR, NR, NR, NR, NR))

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


class FilerCounters(unittest.TestCase):
    """P1-2: a delta exists only where both readings report the series."""

    def window(self, before, after):
        h = Hist()
        h.observe('v1', extra={'filer_counters_end': before})
        h.op('cut', 'v1', {}, result={})
        h.observe('v1', extra={'filer_counters_start': after})
        r = vt.rows_of(h.recs, 'r1')[0]
        return r['filer_store'], r['filer_store_total'], r['filer_http_total']

    def test_both_readings_report_every_series(self):
        self.assertEqual(self.window({STORE % 'find': 3, HTTP: 1}, {STORE % 'find': 5, HTTP: 4}), ({'find': 2}, 2, 3))

    def test_red_empty_readings_are_not_zero(self):
        self.assertEqual(self.window({}, {}), (NR, NR, NR))

    def test_red_http_only_readings_make_no_store_requests(self):
        self.assertEqual(self.window({HTTP: 1}, {HTTP: 4}), (NR, NR, 3))

    def test_red_partial_readings(self):
        # The store family in the reading before only, HTTP in the one after only.
        self.assertEqual(self.window({STORE % 'find': 3}, {HTTP: 4}), ({'not comparable (one reading only)': 'find'}, NR, NR))

    def test_red_a_newly_appearing_series_is_not_a_baseline_zero(self):
        store, total, http = self.window({STORE % 'find': 3, HTTP: 1}, {STORE % 'find': 5, STORE % 'delete': 2, HTTP: 1})
        self.assertEqual(total, NR)
        self.assertEqual(store, {'find': 2, 'not comparable (one reading only)': 'delete'})
        self.assertEqual(http, 0)

    def test_red_a_counter_that_went_back(self):
        self.assertEqual(self.window({STORE % 'find': 9, HTTP: 1}, {STORE % 'find': 3, HTTP: 1}), (NR, NR, 0))


class Windows(unittest.TestCase):
    """P2-4: only a proved window is one operation's."""

    def test_red_an_intervening_operation_combines_the_window(self):
        # The scenario's old release, then stop, with no observation between.
        h = Hist()
        h.launch('v1', 42, 'p1')
        h.observe('v1', cut_seq=1, last_cut=LC)
        h.op('release', 'v1', {'target': 'v2'}, finds=4)
        h.op('stop', 'v1', {}, finds=6)
        h.observe('v1', cut_seq=2, last_cut=LC)
        rows = rows_by_op(vt.rows_of(h.recs, 'r1'))
        for op, other in (('release#1', 'stop'), ('stop#1', 'release')):
            r = rows[('v1', op)]
            self.assertEqual(r['window'], 'shared with: ' + other, op)
            for k in ('filer_store', 'filer_store_total', 'filer_http_total', 'holder_peak_mib', 'master_peak_mib', 'cleaning', 'candidates', 'cut_source'):
                self.assertEqual(r[k], NR, (op, k))

    def test_red_cleaning_needs_a_prior_reading_of_the_same_holder(self):
        h = Hist()
        h.launch('v1', 42, 'p1')
        h.observe('v1', peaks=None, filer=False, extra={'holder': None})   # no holder reading before
        h.op('snapshot_delete', 'v1', {'name': 's1'})
        h.holders['v1'].update(passes=1, last_pass=PASS)
        h.observe('v1')
        h.await_pass('v1')
        self.assertEqual(rows_by_op(vt.rows_of(h.recs, 'r1'))[('v1', 'clean#1')]['cleaning'], NR)

    def test_red_cleaning_in_another_holder_is_not_a_pass(self):
        h = Hist()
        h.launch('v1', 42, 'p1')
        h.observe('v1')
        h.op('snapshot_delete', 'v1', {'name': 's1'})
        h.launch('v1', 43, 'p2')
        h.holders['v1'].update(passes=1, last_pass=PASS)
        h.observe('v1')
        h.await_pass('v1')
        self.assertEqual(rows_by_op(vt.rows_of(h.recs, 'r1'))[('v1', 'clean#1')]['cleaning'], NR)

    def test_an_unchanged_holder_count_is_no_pass(self):
        h = Hist()
        h.launch('v1', 42, 'p1')
        h.holders['v1'].update(passes=3, last_pass=PASS)
        h.observe('v1')
        h.op('snapshot_delete', 'v1', {'name': 's1'})
        h.observe('v1')
        h.await_pass('v1', outcome='unknown')
        self.assertEqual(rows_by_op(vt.rows_of(h.recs, 'r1'))[('v1', 'clean#1')]['cleaning'], 'no pass')


class Overlaps(unittest.TestCase):
    """P2 (second round): a window is checked against every other
    operation's WORK INTERVAL, not its invocation's position."""

    def recs(self, events):
        # events: ('inv', name) | ('comp', name, outcome) | ('obs',) |
        # ('verify', from_offset_ms); one millisecond apart.
        h, seqs = Hist(), {}
        h.launch('v1', 42, 'p1')
        for e in events:
            if e[0] == 'inv':
                seqs[e[1]] = h._add({'kind': 'invoke', 'client': 'c1', 'op': 'M.A', 'verb': e[1], 'volume': 'v1', 'args': {}})
            elif e[0] == 'comp':
                h._add({'kind': 'complete', 'of': seqs[e[1]], 'client': 'c1', 'op': 'M.A', 'verb': e[1], 'volume': 'v1', 'outcome': e[2], 'result': {}})
            elif e[0] == 'obs':
                h.observe('v1', cut_seq=1, last_cut=LC)
            else:
                h.t += 1000000
                h.recs.append({'seq': len(h.recs) + 1, 'kind': 'observe', 'client': 'c1', 'verb': 'verify', 'volume': 'v1',
                               'from_mono_ns': h.t - e[1] * 1000000, 'mono_ns': h.t, 'result': {'verify': {'exit': 0, 'text': []}}})
        return rows_by_op(vt.rows_of(h.recs, 'r1'))

    def test_red_an_overlapping_earlier_operation(self):
        # invoke A, the observation before, invoke B, complete A, complete B,
        # the observation after: the work of A overlaps the window of B.
        rows = self.recs([('obs',), ('inv', 'snapshot'), ('obs',), ('inv', 'cut'), ('comp', 'snapshot', 'ok'), ('comp', 'cut', 'ok'), ('obs',)])
        r = rows[('v1', 'cut#1')]
        self.assertEqual(r['window'], 'shared with: snapshot')
        for k in ('filer_store_total', 'holder_peak_mib', 'cleaning', 'candidates'):
            self.assertEqual(r[k], NR, k)

    def test_red_an_open_or_unknown_earlier_operation(self):
        for name, ev in (('open', []), ('unknown', [('comp', 'snapshot', 'unknown')])):
            rows = self.recs([('obs',), ('inv', 'snapshot')] + ev + [('obs',), ('inv', 'cut'), ('comp', 'cut', 'ok'), ('obs',)])
            self.assertEqual(rows[('v1', 'cut#1')]['window'], 'shared with: snapshot', name)

    def test_red_a_timed_observation_that_starts_early(self):
        # A verify recorded after the cut, its reading started before the
        # observation before: it overlaps the window of the cut.
        rows = self.recs([('obs',), ('inv', 'cut'), ('comp', 'cut', 'ok'), ('verify', 10), ('obs',)])
        self.assertEqual(rows[('v1', 'cut#1')]['window'], 'shared with: verify')

    def test_sequential_operations_are_proved(self):
        rows = self.recs([('obs',), ('inv', 'snapshot'), ('comp', 'snapshot', 'ok'), ('obs',), ('inv', 'cut'), ('comp', 'cut', 'ok'), ('obs',)])
        self.assertEqual((rows[('v1', 'snapshot#1')]['window'], rows[('v1', 'cut#1')]['window']), ('proved', 'proved'))
        # The sequential combined control: two operations, no observation between.
        rows = self.recs([('obs',), ('inv', 'release'), ('comp', 'release', 'ok'), ('inv', 'stop'), ('comp', 'stop', 'ok'), ('obs',)])
        self.assertEqual((rows[('v1', 'release#1')]['window'], rows[('v1', 'stop#1')]['window']), ('shared with: stop', 'shared with: release'))


class Peaks(unittest.TestCase):
    """P2-5: a peak needs a reset of the SAME identity, or a launch inside
    the window; an unknown or changed identity alone proves nothing."""

    def peak(self, before, after):
        h = Hist()
        h.launch('v1', 42, 'p1')
        h.observe('v1', extra={'holder_proc': before})
        h.op('cut', 'v1', {}, result={})
        h.observe('v1', extra={'holder_proc': after})
        return vt.rows_of(h.recs, 'r1')[0]['holder_peak_mib']

    A = {'pid': 42, 'start': '700', 'VmHWMBytes': 900 * MIB, 'VmRSSBytes': 1, 'reset': True, 'now_ticks': 800, 'why': ''}

    def test_a_reset_of_the_same_identity(self):
        self.assertEqual(self.peak(dict(self.A), dict(self.A, reset=True)), 900.0)

    def test_red_a_read_without_a_reset(self):
        self.assertEqual(self.peak(dict(self.A, reset=False), dict(self.A)), NR)

    def test_red_an_unreadable_baseline(self):
        unread = {'pid': None, 'start': None, 'VmHWMBytes': None, 'VmRSSBytes': None, 'reset': False, 'now_ticks': None, 'why': 'listener read exit 1'}
        self.assertEqual(self.peak(unread, dict(self.A)), NR)

    def test_red_a_replaced_process_that_predates_the_reading(self):
        # Another identity after, started (tick 700) before the reading
        # before (tick 800): it may predate the operation.
        self.assertEqual(self.peak(dict(self.A, pid=41, start='100'), dict(self.A)), NR)

    def test_a_process_launched_after_the_reading(self):
        self.assertEqual(self.peak(dict(self.A, pid=41, start='100'), dict(self.A, start='801')), 900.0)


def small(size, cut_outcome='ok', cut_ms=2000, verify_exit=0, n=0, tags='t1', complete=True, v=1, mem=None, header=None):
    """A short history: create, attach (holder_memory_limit_mib mem, None:
    not passed), one cut (its outcome), one verify. header: more run
    header fields (a product_sha, a runner_sha)."""
    h = Hist()
    h.header('perchunk', tags, **(header or {}))
    for i in range(1, v):
        h.op('create', 'x%d' % i, {'size_bytes': size})
    h.observe('v1')
    h.op('create', 'v1', {'size_bytes': size})
    h.observe('v1')
    h.op('attach', 'v1', {} if mem is None else {'holder_memory_limit_mib': mem}, during=lambda: h.launch('v1', 42, 'p1'))
    snaps = ['s%d' % i for i in range(n)]
    h.observe('v1', cut_seq=0, dirty=size // (4 * MIB), snaps=snaps)
    h.op('cut', 'v1', {}, outcome=cut_outcome, ms=cut_ms, complete=complete,
         result={'stats': {'candidateChunks': size // (4 * MIB), 'uploadedChunks': 1, 'barrierPauseNs': 1000}} if cut_outcome == 'ok' else {'detail': 'x'})
    h.observe('v1', cut_seq=1, last_cut=LC, snaps=snaps)
    h.verify('v1', ms=cut_ms // 2, code=verify_exit)
    h.observe('v1', cut_seq=1, last_cut=LC, snaps=snaps)
    return h


SIZES = (64 << 30, 256 << 30, 1 << 40)


class Projection(unittest.TestCase):
    def rows(self, walls):
        rows = []
        for i, (s, w) in enumerate(zip(SIZES, walls)):
            rows += vt.rows_of(v0_history(s, wall=w).recs, 'r%d' % (i + 1))
        return rows

    def test_a_linear_measure_projects_linearly_with_its_exponent_and_ratios(self):
        proj, fits = vt.project(self.rows((1.0, 4.0, 16.0)), 10 << 40, 'perchunk')
        r = {x['op']: x for x in proj}['cut#1']
        self.assertEqual((r['S'], r['outcome'], r['run'], r['C'], r['N'], r['V']), (10 << 40, 'projected', 'projected', (10 << 40) // (4 * MIB), 0, 1))
        self.assertTrue(r['basis'].startswith('projected: power fit over sizes 68719476736, 274877906944, 1099511627776'), r['basis'])
        # 2000 ms at 64 GiB, x4 per x4 in S: S^1, so 10 TiB (160 x 64 GiB) is 320000 ms.
        self.assertAlmostEqual(r['wall_ms'], 320000.0, places=0)
        self.assertIn('wall_ms ~ S^1.00 (r2 1.000, 3 sizes; x4: x4.00, x4: x4.00)', r['fit'])
        f = [f for f in fits if f['op'] == 'cut#1' and f['measure'] == 'wall_ms'][0]
        self.assertAlmostEqual(f['exponent'], 1.0, places=6)
        self.assertFalse(f['weak'])
        self.assertEqual((r['segment_reads'], r['cleaning']), (NR, NR))

    def test_red_a_quadratic_measure_shows_as_quadratic_never_linear(self):
        proj, _ = vt.project(self.rows((1.0, 16.0, 256.0)), 10 << 40, 'perchunk')
        r = {x['op']: x for x in proj}['cut#1']
        self.assertIn('wall_ms ~ S^2.00', r['fit'])
        self.assertIn('x4: x16.00, x4: x16.00', r['fit'])
        self.assertAlmostEqual(r['wall_ms'], 2000.0 * 160 ** 2, delta=1.0)
        xs = [s / float(64 << 30) for s in SIZES]
        ys = [2000.0, 32000.0, 512000.0]
        mx, my = sum(xs) / 3, sum(ys) / 3
        slope = sum((x - mx) * (y - my) for x, y in zip(xs, ys)) / sum((x - mx) ** 2 for x in xs)
        self.assertGreater(abs(r['wall_ms'] - (my + slope * (160 - mx))), 0.5 * r['wall_ms'], 'the projection is the linear one')

    def test_a_weak_fit_is_marked(self):
        rows = []
        for i, (s, w) in enumerate(zip(SIZES, (1.0, 9.0, 3.0))):
            rows += vt.rows_of(v0_history(s, wall=w).recs, 'r%d' % (i + 1))
        proj, fits = vt.project(rows, 10 << 40, 'perchunk')
        f = [f for f in fits if f['op'] == 'cut#1' and f['measure'] == 'wall_ms'][0]
        self.assertTrue(f['weak'])
        self.assertIn('WEAK', {x['op']: x for x in proj}['cut#1']['fit'])

    def test_red_no_projection_from_one_size_over_a_measured_size_or_of_zeros(self):
        rows = vt.rows_of(v0_history(64 << 30).recs, 'r1')
        self.assertEqual(vt.project(rows, 10 << 40, 'perchunk'), ([], []))
        rows += vt.rows_of(v0_history(256 << 30).recs, 'r2')
        self.assertEqual(vt.project(rows, 256 << 30, 'perchunk'), ([], []))
        self.assertEqual(vt.project(rows, 10 << 40, 'zero'), ([], []))
        proj, _ = vt.project(rows, 10 << 40, 'perchunk')
        r = {x['op']: x for x in proj}['cut#3']
        self.assertEqual(r['uploaded'], NR)
        self.assertIn('uploaded not fitted (a value of 0 or less)', r['fit'])

    def test_red_failed_or_incomplete_work_never_enters_a_fit(self):
        # P1-1, through the real row builder and projector: ok cuts at 64 and
        # 256 GiB (S^1); at 1 TiB a refusal, an unknown, an open invocation, or
        # a verify that exited 3: each stays a diagnostic row, none is fitted.
        for name, bad in (('refused', dict(cut_outcome='refused', cut_ms=1)), ('unknown', dict(cut_outcome='unknown', cut_ms=330000)),
                          ('open', dict(complete=False, cut_ms=1)), ('verify exit 3', dict(verify_exit=3, cut_ms=1))):
            rows = vt.rows_of(small(SIZES[0]).recs, 'r1') + vt.rows_of(small(SIZES[1], cut_ms=8000).recs, 'r2') + vt.rows_of(small(SIZES[2], **bad).recs, 'r3')
            diag = rows_by_op([r for r in rows if r['run'] == 'r3'])
            self.assertIn(('v1', 'cut#1'), diag, name)
            proj, fits = vt.project(rows, 10 << 40, 'perchunk')
            by = {x['op']: x for x in proj}
            if name == 'verify exit 3':
                v = by['verify(bindings)#1']
                self.assertIn('2 sizes', v['fit'], name)
                self.assertEqual(diag[('v1', 'verify(bindings)#1')]['outcome'], 'exit 3')
            else:
                c = by['cut#1']
                self.assertIn('wall_ms ~ S^1.00 (r2 1.000, 2 sizes', c['fit'], name)
                self.assertAlmostEqual(c['wall_ms'], 2000.0 * 160, delta=1.0, msg=name)
                self.assertEqual([f['sizes'] for f in fits if f['op'] == 'cut#1' and f['measure'] == 'wall_ms'], [[SIZES[0], SIZES[1]]], name)

    def test_a_proven_cleaning_is_projected(self):
        proj, _ = vt.project(self.rows((1.0, 4.0, 16.0)), 10 << 40, 'perchunk')
        self.assertIn('clean#1', {x['op'] for x in proj})

    def test_red_an_unproven_cleaning_never_enters_a_fit(self):
        # P1 (second round), through rows_of and project: the await answered
        # ok, but no new pass of the same holder is proved (the holder was
        # replaced, or there was no reading before): diagnostic rows only.
        def unproven(size, how):
            h = Hist()
            h.header('perchunk', 't1')
            h.observe('v1')
            h.op('create', 'v1', {'size_bytes': size})
            h.observe('v1')
            h.op('attach', 'v1', {}, during=lambda: h.launch('v1', 42, 'p1'))
            if how == 'no reading before':
                h.observe('v1', extra={'holder': None})
            else:
                h.observe('v1')
            h.op('snapshot_delete', 'v1', {'name': 's1'}, ms=int(size >> 30))
            if how == 'replaced':
                h.launch('v1', 43, 'p2')
            h.holders['v1'].update(passes=1, last_pass=PASS)
            h.observe('v1')
            h.await_pass('v1', outcome='ok')
            return h
        for how in ('replaced', 'no reading before'):
            rows = vt.rows_of(unproven(SIZES[0], how).recs, 'r1') + vt.rows_of(unproven(SIZES[1], how).recs, 'r2')
            cleans = [r for r in rows if r['op'] == 'clean#1']
            self.assertEqual([(r['outcome'], r['cleaning']) for r in cleans], [('ok', NR), ('ok', NR)], how)
            proj, fits = vt.project(rows, 10 << 40, 'perchunk')
            self.assertNotIn('clean#1', {x['op'] for x in proj}, how)
            self.assertFalse([f for f in fits if f['op'] == 'clean#1'], how)

    def test_red_cohorts_never_mix_n_v_or_builds(self):
        # P2-3: the same cut at different N, V or build is not one S slope.
        for name, kw in (('N', dict(n=10)), ('V', dict(v=2)), ('tags', dict(tags='t2'))):
            rows = vt.rows_of(small(SIZES[0]).recs, 'r1') + vt.rows_of(small(SIZES[1], cut_ms=8000, **kw).recs, 'r2')
            proj, _ = vt.project(rows, 10 << 40, 'perchunk')
            self.assertNotIn('cut#1', {x['op'] for x in proj}, name)
        # Same cohort: projected, its labels the cohort's, whatever the order.
        a, b = vt.rows_of(small(SIZES[0], n=10).recs, 'r1'), vt.rows_of(small(SIZES[1], cut_ms=8000, n=10).recs, 'r2')
        p1, f1 = vt.project(a + b, 10 << 40, 'perchunk')
        p2, f2 = vt.project(b + a, 10 << 40, 'perchunk')
        self.assertEqual((p1, f1), (p2, f2))
        c = {x['op']: x for x in p1}['cut#1']
        self.assertEqual((c['N'], c['V'], c['build_tags'], c['C']), (10, 1, 't1', (10 << 40) // (4 * MIB)))

    def test_red_cohorts_never_mix_holder_memory_limits(self):
        # The holder's Go memory limit (the attach's holder_memory_limit_mib)
        # changes what a cut costs: rows under two limits are not one S slope.
        for a, b in ((None, 2048), (2048, 0), (None, 0)):
            rows = vt.rows_of(small(SIZES[0], mem=a).recs, 'r1') + vt.rows_of(small(SIZES[1], cut_ms=8000, mem=b).recs, 'r2')
            proj, fits = vt.project(rows, 10 << 40, 'perchunk')
            self.assertNotIn('cut#1', {x['op'] for x in proj}, (a, b))
        rows = vt.rows_of(small(SIZES[0], mem=2048).recs, 'r1') + vt.rows_of(small(SIZES[1], cut_ms=8000, mem=2048).recs, 'r2')
        proj, fits = vt.project(rows, 10 << 40, 'perchunk')
        c = {x['op']: x for x in proj}['cut#1']
        self.assertEqual(c['holder_memory_limit_mib'], 2048)
        self.assertEqual({f['holder_memory_limit_mib'] for f in fits if f['op'] == 'cut#1'}, {2048})
        md = vt.markdown(rows + proj, fits)
        self.assertIn('| holder_memory_limit_mib |', md.split('Fits')[1])

    def reattach(self, size, second, outcome, cut_ms=2000, stop_first=False):
        """create, attach (default limit) ok, [stop,] a second attach with
        limit `second` answered `outcome`, then one ok cut."""
        h = Hist()
        h.header('perchunk', 't1')
        h.observe('v1')
        h.op('create', 'v1', {'size_bytes': size})
        h.observe('v1')
        h.op('attach', 'v1', {}, during=lambda: h.launch('v1', 42, 'p1'))
        h.observe('v1', cut_seq=0, dirty=size // (4 * MIB))
        if stop_first:
            h.op('stop', 'v1', {})
            h.observe('v1', cut_seq=0, dirty=size // (4 * MIB))
        h.op('attach', 'v1', {'holder_memory_limit_mib': second}, outcome=outcome,
             result={'detail': 'endpoint :20012 already listens'} if outcome != 'ok' else {}, during=(lambda: h.launch('v1', 43, 'p2')) if outcome == 'ok' else None)
        h.observe('v1', cut_seq=0, dirty=size // (4 * MIB))
        h.op('cut', 'v1', {}, ms=cut_ms, result={'stats': {'candidateChunks': size // (4 * MIB), 'uploadedChunks': 1, 'barrierPauseNs': 1000}})
        h.observe('v1', cut_seq=1, last_cut=LC)
        return h

    def test_red_a_refused_reattach_keeps_the_running_holders_limit(self):
        # P2-2's witness: the refused attach (endpoints held) started
        # nothing; the cut ran on the default-limit holder.
        rows = vt.rows_of(self.reattach(SIZES[0], 2048, 'refused').recs, 'r1')
        by = rows_by_op(rows)
        self.assertEqual([by[('v1', o)]['holder_memory_limit_mib'] for o in ('attach#1', 'attach#2', 'cut#1')], ['default', 'default', 'default'])
        # Through project: it fits with a default-limit run, never a 2048 one.
        other = vt.rows_of(small(SIZES[1], cut_ms=8000).recs, 'r2')
        proj, fits = vt.project(rows + other, 10 << 40, 'perchunk')
        self.assertEqual({x['op']: x for x in proj}['cut#1']['holder_memory_limit_mib'], 'default')
        proj, _ = vt.project(rows + vt.rows_of(small(SIZES[1], cut_ms=8000, mem=2048).recs, 'r2'), 10 << 40, 'perchunk')
        self.assertNotIn('cut#1', {x['op'] for x in proj})

    def test_red_an_unknown_or_open_reattach_is_unknown(self):
        for outcome in ('unknown', 'refused_effect'):
            rows = vt.rows_of(self.reattach(SIZES[0], 2048, outcome).recs, 'r1')
            by = rows_by_op(rows)
            self.assertEqual([by[('v1', o)]['holder_memory_limit_mib'] for o in ('attach#1', 'attach#2', 'cut#1')], ['default', 'unknown', 'unknown'], outcome)
            # An unknown limit is in no cohort: not with default, not with 2048.
            for mem in (None, 2048):
                proj, _ = vt.project(rows + vt.rows_of(small(SIZES[1], cut_ms=8000, mem=mem).recs, 'r2'), 10 << 40, 'perchunk')
                self.assertNotIn('cut#1', {x['op'] for x in proj}, (outcome, mem))
        # An attach still open: its holder is not established.
        h = Hist()
        h.header('perchunk', 't1')
        h.observe('v1')
        h.op('create', 'v1', {'size_bytes': SIZES[0]})
        h.observe('v1')
        h.op('attach', 'v1', {}, during=lambda: h.launch('v1', 42, 'p1'))
        h.observe('v1', cut_seq=0)
        h.op('attach', 'v1', {'holder_memory_limit_mib': 2048}, complete=False)
        h.observe('v1', cut_seq=0)
        h.op('cut', 'v1', {})
        h.observe('v1', cut_seq=1, last_cut=LC)
        by = rows_by_op(vt.rows_of(h.recs, 'r1'))
        self.assertEqual([by[('v1', o)]['holder_memory_limit_mib'] for o in ('attach#2', 'cut#1')], ['unknown', 'unknown'])

    def test_a_successful_replacement_takes_its_limit(self):
        rows = vt.rows_of(self.reattach(SIZES[0], 2048, 'ok', stop_first=True).recs, 'r1')
        by = rows_by_op(rows)
        self.assertEqual([by[('v1', o)]['holder_memory_limit_mib'] for o in ('attach#1', 'stop#1', 'attach#2', 'cut#1')], ['default', 'default', 2048, 2048])
        other = vt.rows_of(small(SIZES[1], cut_ms=8000, mem=2048).recs, 'r2')
        proj, fits = vt.project(rows + other, 10 << 40, 'perchunk')
        self.assertEqual({x['op']: x for x in proj}['cut#1']['holder_memory_limit_mib'], 2048)
        proj, _ = vt.project(rows + vt.rows_of(small(SIZES[1], cut_ms=8000).recs, 'r2'), 10 << 40, 'perchunk')
        self.assertNotIn('cut#1', {x['op'] for x in proj})

    def test_power_fit(self):
        b, k, r2 = vt.power_fit([(1, 3.0), (2, 12.0), (4, 48.0)])
        self.assertAlmostEqual(b, 2.0)
        self.assertAlmostEqual(k, 3.0)
        self.assertAlmostEqual(r2, 1.0)
        self.assertIsNone(vt.power_fit([(1, 3.0), (1, 4.0)]))
        self.assertIsNone(vt.power_fit([(1, 0.0), (2, 4.0)]))
        self.assertTrue(math.isfinite(vt.power_fit([(1, 2.0), (2, 2.0)])[0]))
        self.assertEqual(vt.ratios([(1, 2.0), (4, 8.0), (16, 64.0)]), ['x4: x4.00', 'x4: x8.00'])


LAB = Path(__file__).resolve().parent / 'testdata' / 'v0-snapshot-shared-window.jsonl'


class SharedWithACleaningPass(unittest.TestCase):
    """A background cleaning pass of the holder (product-internal, no runner
    operation) inside an operation's window: the window is shared, its
    window measures are not the operation's, and the row is out of the fits.
    The red is a real lab history: perchunk 256 GiB, the snapshots at N 0,
    1 and 2 with their bracketing observations (the records the table reads,
    unchanged; an observation keeps only the fields the table reads). The
    snapshot at N 1 cost 8087 filer requests because the holder's pass
    (planned 21011) ran in its window; its neighbours cost 65."""

    def setUp(self):
        self.recs = vt.load(str(LAB))
        self.rows = vt.rows_of(self.recs, 'r1')
        self.by = {r['op']: r for r in self.rows}

    def test_the_lab_snapshot_is_shared_with_the_cleaning_pass(self):
        r = self.by['snapshot#2']
        self.assertEqual((r['N'], r['window']), (1, 'shared with: cleaning pass'))
        for k in ('filer_store', 'filer_store_total', 'filer_http_total', 'holder_peak_mib', 'master_peak_mib', 'cleaning', 'candidates', 'cut_source'):
            self.assertEqual(r[k], NR, k)
        self.assertFalse(vt.eligible(r))
        # Its neighbours stay proved, each its own 65 requests.
        for op, n in (('snapshot#1', 0), ('snapshot#3', 2)):
            r = self.by[op]
            self.assertEqual((r['N'], r['window'], r['filer_store_total']), (n, 'proved', 65), op)
            self.assertTrue(vt.eligible(r), op)

    def test_the_shared_row_is_out_of_the_fits(self):
        # The same history again at four times the size: the neighbours'
        # cohorts are fitted, the shared snapshot's is not.
        big = json.loads(json.dumps(self.recs))
        for r in big:
            if r.get('kind') == 'invoke' and r.get('verb') == 'create':
                r['args']['size_bytes'] *= 4
        rows = self.rows + vt.rows_of(big, 'r2')
        proj, fits = vt.project(rows, 10 << 40, 'perchunk')
        ops = {x['op'] for x in proj}
        self.assertIn('snapshot#1', ops)
        self.assertIn('snapshot#3', ops)
        self.assertNotIn('snapshot#2', ops)
        self.assertFalse([f for f in fits if f['op'] == 'snapshot#2'])

    def test_a_cuts_own_answer_is_kept_in_a_shared_window(self):
        h = Hist()
        h.launch('v1', 42, 'p1')
        h.observe('v1', cut_seq=1, last_cut=LC)
        h.op('cut', 'v1', {}, finds=8000, result={'stats': {'candidateChunks': 1, 'uploadedChunks': 1, 'barrierPauseNs': 7}},
             during=lambda: h.holders['v1'].update(passes=1, last_pass=PASS))
        h.observe('v1', cut_seq=2, last_cut=LC)
        r = vt.rows_of(h.recs, 'r1')[0]
        self.assertEqual(r['window'], 'shared with: cleaning pass')
        self.assertEqual((r['candidates'], r['uploaded'], r['pause_ms'], r['cut_source']), (1, 1, 0.0, 'answer'))
        self.assertEqual((r['filer_store_total'], r['cleaning']), (NR, NR))
        # A snapshot (no answer stats) in a shared window: its LastCut is not its own.
        h = Hist()
        h.launch('v1', 42, 'p1')
        h.observe('v1', cut_seq=1, last_cut=LC)
        h.op('snapshot', 'v1', {'name': 's'}, during=lambda: h.holders['v1'].update(passes=1, last_pass=PASS))
        h.observe('v1', cut_seq=2, last_cut=LC)
        r = vt.rows_of(h.recs, 'r1')[0]
        self.assertEqual((r['window'], r['candidates'], r['pause_ms'], r['cut_source']), ('shared with: cleaning pass', NR, NR, NR))
        self.assertFalse(vt.eligible(r))

    def test_a_pass_that_ended_in_the_window_by_its_wall_clock(self):
        # Another holder process after (passes_ok not comparable), but its
        # lastPass ended inside the window's wall-clock span.
        def run(at_offset_ms):
            h = Hist()
            h.launch('v1', 42, 'p1')
            h.observe('v1', cut_seq=1, last_cut=LC)
            h.recs[-1]['from_wall_ns'] = 10 ** 18
            h.op('restart', '', {'process': 'blockvolume:0', 'volume': 'v1'}, during=lambda: h.launch('v1', 43, 'p2'))
            h.holders['v1'].update(last_pass=dict(PASS, atNs=10 ** 18 + at_offset_ms * 1000000))
            h.observe('v1', cut_seq=0)
            h.recs[-1]['from_wall_ns'] = 10 ** 18 + 7 * 1000000
            return vt.rows_of(h.recs, 'r1')[0]['window']
        self.assertEqual(run(5), 'shared with: cleaning pass')
        # A pass that ended before the window began is not in it.
        self.assertEqual(run(-5), 'proved')

    def test_red_a_pass_running_at_either_observation(self):
        # A pass still running at the observation after (or spanning the
        # whole window) moves neither passes_ok nor lastPass.
        def run(at, running):
            h = Hist()
            h.launch('v1', 42, 'p1')
            if at == 'before':
                h.holders['v1']['running'] = running
            h.observe('v1', cut_seq=1, last_cut=LC)
            h.recs[-1]['from_wall_ns'] = 10 ** 18
            h.op('snapshot', 'v1', {'name': 's'}, finds=8000, during=lambda: h.holders['v1'].update(running=running if at == 'after' else None))
            h.observe('v1', cut_seq=2, last_cut=LC)
            h.recs[-1]['from_wall_ns'] = 10 ** 18 + 9 * 1000000
            return vt.rows_of(h.recs, 'r1')[0]
        for at in ('before', 'after'):
            for running in ({'inProgress': True, 'currentStartNs': 10 ** 18 + 1}, {'inProgress': True}, {'inProgress': False, 'currentStartNs': 10 ** 18 + 1}):
                r = run(at, running)
                self.assertEqual((r['window'], r['filer_store_total']), ('shared with: cleaning pass', NR), (at, running))
                self.assertFalse(vt.eligible(r))
        # Not running: inProgress false and no start (0), or a start after the window's end.
        for running in ({'inProgress': False, 'currentStartNs': 0}, {'inProgress': False, 'currentStartNs': 10 ** 18 + 10 ** 12}, None):
            self.assertEqual(run('after', running)['window'], 'proved', running)

    def test_red_a_cleaning_window_with_a_second_pass_is_shared(self):
        # The cleaning row owns ONE pass, the one it awaited: two new passes,
        # or another running at its observation after, share its window.
        def clean(passes, running=None):
            h = Hist()
            h.launch('v1', 42, 'p1')
            h.observe('v1')
            h.op('snapshot_delete', 'v1', {'name': 's1'}, finds=1)
            h.holders['v1'].update(passes=passes, last_pass=PASS, running=running)
            h.observe('v1')
            h.await_pass('v1')
            return rows_by_op(vt.rows_of(h.recs, 'r1'))[('v1', 'clean#1')]
        r = clean(1)
        self.assertEqual((r['window'], r['cleaning']), ('proved', {'planned': 4, 'chunks': 2, 'roots': 1, 'segments': 1}))
        self.assertTrue(vt.eligible(r))
        for passes, running in ((2, None), (3, None), (1, {'inProgress': True, 'currentStartNs': 5})):
            r = clean(passes, running)
            self.assertEqual(r['window'], 'shared with: cleaning pass', (passes, running))
            self.assertEqual(r['filer_store_total'], NR)
            self.assertFalse(vt.eligible(r), (passes, running))

    def test_the_cleaning_rows_own_pass_does_not_share_it(self):
        r = rows_by_op(vt.rows_of(v0_history().recs, 'r1'))[('v1', 'clean#1')]
        self.assertEqual(r['window'], 'proved')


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
            self.assertEqual(len([r for r in j['rows'] if r['basis'] == 'measured']), 40)  # 19 rows and one maintenance probe per run
            self.assertTrue(j['fits'])
            md = Path(out_m).read_text(encoding='utf-8')
            self.assertTrue(md.startswith('Pattern perchunk: workload pattern perchunk'), md[:80])
            self.assertIn('| r1 | 68719476736 |', md)
            self.assertIn('| projected | 10995116277760 |', md)
            self.assertIn('Fits (projected values are labelled projected; r2 below 0.99 is WEAK):', md)
            self.assertIn(NR, md)


def with_write(h):
    """h with one more operation at its end: a write between observations."""
    h.op('write', 'v1', {'lba': 0, 'round': 'c9'})
    h.observe('v1', cut_seq=1, last_cut=LC, dirty=1)
    return h


class BeforeAfter(unittest.TestCase):
    """The COST-TABLE after column: --before takes the JSON table an earlier
    invocation wrote (runs on an older build) and prints, per row and size,
    its value beside this invocation's, their ratio, each side's fits (power
    and a + b*S) and each side's builds. A row on one side only is shown,
    never dropped or matched to another."""

    def table(self, d, name, hists, *extra):
        """The JSON and markdown main() writes for these histories."""
        paths = []
        for i, h in enumerate(hists):
            sub = Path(d, '%s-%d' % (name, i))
            sub.mkdir()
            paths.append(h.write(sub))
        out_j, out_m = str(Path(d, name + '.json')), str(Path(d, name + '.md'))
        self.assertEqual(vt.main(paths + ['--json', out_j, '--md', out_m] + list(extra)), 0)
        return out_j, json.loads(Path(out_j).read_text(encoding='utf-8')), Path(out_m).read_text(encoding='utf-8')

    def compare(self, before, after, *extra):
        with tempfile.TemporaryDirectory() as d:
            bj, _, _ = self.table(d, 'before', before)
            return self.table(d, 'after', after, '--before', bj, *extra)[1:]

    @staticmethod
    def entry(j, op, measure, S=SIZES[0], basis='measured'):
        es = [e for e in j['comparison'] if (e['op'], e['measure'], e['S'], e['basis']) == (op, measure, S, basis)]
        assert len(es) == 1, (op, measure, es)
        return es[0]

    def test_a_before_table_beside_the_after_runs_with_the_ratio(self):
        j, md = self.compare([small(SIZES[0], cut_ms=2000)], [small(SIZES[0], cut_ms=3000, tags='t2')])
        e = self.entry(j, 'cut#1', 'wall_ms')
        self.assertEqual((e['before_value'], e['after_value'], e['ratio_after_before']), (2000.0, 3000.0, 1.5))
        self.assertEqual((e['before_n'], e['after_n'], e['after'], e['volume'], e['C']), (1, 1, 'attach', 'v1', 'C = S/4MiB'))
        # The rows' existing fields keep their meaning: the after runs only.
        self.assertEqual(j['columns'], list(vt.COLUMNS))
        self.assertEqual({r['run'] for r in j['rows']}, {'r1'})
        self.assertEqual({r['build_tags'] for r in j['rows']}, {'t2'})
        line = [l for l in md.splitlines() if l.startswith('| perchunk | cut#1 | attach | v1 |') and '| wall_ms |' in l]
        self.assertEqual(len(line), 1, md)
        self.assertIn('| 2000.0 | 3000.0 | 1.5 |', line[0])
        self.assertEqual(self.entry(j, 'cut#1', 'candidates')['ratio_after_before'], 1.0)
        # A before value of 0 has no ratio, never an infinity.
        self.assertEqual((vt.ratio_of(0, 5.0), vt.ratio_of(0.0, 0)), ('before is 0', 'before is 0'))
        self.assertEqual(vt.ratio_of(NR, 5.0), 'not comparable')

    def test_red_a_row_only_in_before(self):
        j, md = self.compare([with_write(small(SIZES[0]))], [small(SIZES[0])])
        e = self.entry(j, 'write#1', 'wall_ms')
        self.assertEqual((e['before_value'], e['after_value'], e['ratio_after_before'], e['after_fit']), (5.0, 'not in after', 'not in after', 'not in after'))
        self.assertEqual(e['before_n'], 1)
        self.assertIn('| write#1 |', md)
        self.assertIn('not in after', md)
        # The rows both sides have are still paired.
        self.assertEqual(self.entry(j, 'cut#1', 'wall_ms')['ratio_after_before'], 1.0)

    def test_red_a_row_only_in_after(self):
        j, md = self.compare([small(SIZES[0])], [with_write(small(SIZES[0]))])
        e = self.entry(j, 'write#1', 'wall_ms')
        self.assertEqual((e['before_value'], e['after_value'], e['ratio_after_before'], e['before_fit']), ('not in before', 5.0, 'not in before', 'not in before'))
        self.assertIn('not in before', md)

    def test_red_rows_of_another_cohort_are_never_paired(self):
        # The same cut at another size or another holder memory limit is not
        # the same row: each side shows it alone.
        j, _ = self.compare([small(SIZES[0])], [small(SIZES[1])])
        self.assertEqual(self.entry(j, 'cut#1', 'wall_ms', S=SIZES[0])['after_value'], 'not in after')
        self.assertEqual(self.entry(j, 'cut#1', 'wall_ms', S=SIZES[1])['before_value'], 'not in before')
        j, _ = self.compare([small(SIZES[0])], [small(SIZES[0], mem=2048)])
        es = [e for e in j['comparison'] if (e['op'], e['measure']) == ('cut#1', 'wall_ms')]
        self.assertEqual(sorted((e['holder_memory_limit_mib'] == 2048, e['before_value'] == 'not in before', e['after_value'] == 'not in after') for e in es),
                         [(False, False, True), (True, True, False)])

    def test_red_a_shared_or_failed_row_is_not_compared_as_a_value(self):
        # A refused cut on one side: its timing is not the operation's cost.
        j, _ = self.compare([small(SIZES[0])], [small(SIZES[0], cut_outcome='refused', cut_ms=1)])
        e = self.entry(j, 'cut#1', 'wall_ms')
        self.assertEqual(e['before_value'], 2000.0)
        self.assertTrue(str(e['after_value']).startswith('not eligible (outcome refused'), e['after_value'])
        self.assertEqual(e['ratio_after_before'], 'not comparable')

    def test_fits_of_each_side_power_and_affine(self):
        # After: 500 ms + 2 ms per GiB over three sizes: a + b*S recovers
        # both; before: one size, nothing fitted.
        after = [small(s, cut_ms=500 + 2 * (s >> 30)) for s in SIZES]
        j, md = self.compare([small(SIZES[0])], after)
        e = self.entry(j, 'cut#1', 'wall_ms', S=SIZES[1])
        af = e['after_fit']
        self.assertAlmostEqual(af['affine']['a'], 500.0, places=3)
        self.assertAlmostEqual(af['affine']['b'] * (1 << 30), 2.0, places=6)
        self.assertAlmostEqual(af['affine']['r2'], 1.0, places=6)
        self.assertEqual(af['sizes'], list(SIZES))
        self.assertLess(af['power']['exponent'], 1.0)   # the floor flattens the power fit
        self.assertEqual(e['before_fit'], 'not in before')
        e = self.entry(j, 'cut#1', 'wall_ms', S=SIZES[0])
        self.assertEqual(e['before_fit']['power'], 'not fitted (1 points)')
        self.assertEqual(e['before_fit']['affine'], 'not fitted (1 points)')
        self.assertIn('a 500, b 1.863e-09 (r2 1.000)', md)
        # Sizes in numeric order, never string order.
        self.assertEqual([e['S'] for e in j['comparison'] if (e['op'], e['measure']) == ('cut#1', 'wall_ms')], list(SIZES))

    def test_the_affine_fit_on_exact_data(self):
        a, b, r2 = vt.affine_fit([(s, 2.3 + 0.05 * s) for s in (10, 20, 40, 80)])
        self.assertAlmostEqual(a, 2.3, places=9)
        self.assertAlmostEqual(b, 0.05, places=9)
        self.assertAlmostEqual(r2, 1.0, places=9)
        a, b, _ = vt.affine_fit([(s, 2.3 + 0.05 * s) for s in SIZES])
        self.assertAlmostEqual(a, 2.3, places=3)
        self.assertAlmostEqual(b, 0.05, places=9)
        # A constant floor: b 0, a the floor (a power fit reads S^0 too).
        self.assertEqual(vt.affine_fit([(1, 7.0), (2, 7.0), (4, 7.0)])[:2], (7.0, 0.0))

    def test_red_fewer_than_three_points_are_not_fitted(self):
        self.assertIsNone(vt.affine_fit([(1, 3.0), (2, 4.0)]))
        self.assertIsNone(vt.affine_fit([(1, 3.0), (1, 4.0), (2, 5.0)]))   # three points, two sizes
        self.assertEqual(vt.fit_summary([(1, 3.0), (2, 4.0)], ['t1'])['affine'], 'not fitted (2 points)')
        # Through the projection: two sizes, the power fit and no affine one.
        rows = vt.rows_of(small(SIZES[0]).recs, 'r1') + vt.rows_of(small(SIZES[1], cut_ms=8000).recs, 'r2')
        _, fits = vt.project(rows, 10 << 40, 'perchunk')
        f = [f for f in fits if f['op'] == 'cut#1' and f['measure'] == 'wall_ms'][0]
        self.assertAlmostEqual(f['exponent'], 1.0, places=6)
        self.assertEqual(f['affine'], 'not fitted (2 points)')
        rows += vt.rows_of(small(SIZES[2], cut_ms=32000).recs, 'r3')
        _, fits = vt.project(rows, 10 << 40, 'perchunk')
        f = [f for f in fits if f['op'] == 'cut#1' and f['measure'] == 'wall_ms'][0]
        self.assertAlmostEqual(f['affine']['a'], 0.0, delta=1e-6)
        self.assertAlmostEqual(f['affine']['b'] * (64 << 30), 2000.0, places=3)
        self.assertIn('| a + b*S |', vt.markdown(rows, fits))

    def test_the_provenance_of_both_sides(self):
        before = [small(SIZES[0], header={'product_sha': 'aaa1111', 'runner_sha': 'bbb2222'})]
        after = [small(SIZES[0], tags='t2', header={'product_sha': 'ccc3333', 'runner_sha': 'ddd4444'})]
        j, md = self.compare(before, after)
        self.assertEqual(j['provenance'], [{'run': 'r1', 'product_sha': 'ccc3333', 'runner_sha': 'ddd4444', 'build_tags': 't2', 'from': 'run header'}])
        self.assertEqual(j['before_provenance'], [{'run': 'r1', 'product_sha': 'aaa1111', 'runner_sha': 'bbb2222', 'build_tags': 't1', 'from': 'run header'}])
        self.assertIn('| before | r1 | aaa1111 | bbb2222 | t1 | run header |', md)
        self.assertIn('| after | r1 | ccc3333 | ddd4444 | t2 | run header |', md)
        # A header without them: not reported, never a guess.
        j, md = self.compare([small(SIZES[0])], [small(SIZES[0])])
        self.assertEqual(j['provenance'][0]['product_sha'], NR)
        self.assertEqual(j['before_provenance'][0]['runner_sha'], NR)

    def test_a_before_table_that_records_no_provenance(self):
        # A table written before provenance was recorded: its builds come
        # from its rows' build_tags, its shas are not reported.
        with tempfile.TemporaryDirectory() as d:
            bj, b, _ = self.table(d, 'before', [small(SIZES[0], header={'product_sha': 'aaa1111'})])
            del b['provenance']
            Path(bj).write_text(json.dumps(b), encoding='utf-8')
            _, j, md = self.table(d, 'after', [small(SIZES[0])], '--before', bj)
        self.assertEqual(j['before_provenance'], [{'run': 'r1', 'product_sha': NR, 'runner_sha': NR, 'build_tags': 't1',
                                                   'from': 'rows (the before table records no provenance)'}])
        self.assertEqual(self.entry(j, 'cut#1', 'wall_ms')['ratio_after_before'], 1.0)

    def old_table(self, d, hist):
        """A before table written before the holder memory limit column
        (the runner set no limit then): the column gone from it."""
        bj, b, _ = self.table(d, 'before', [hist])
        b['columns'].remove('holder_memory_limit_mib')
        for r in b['rows']:
            del r['holder_memory_limit_mib']
        Path(bj).write_text(json.dumps(b), encoding='utf-8')
        return bj

    def test_a_table_without_the_limit_column_pairs_with_a_limit_not_set(self):
        # The column absent: the runner set no limit, the product default.
        # An after attach that passed none records "default" (no holder
        # before it): both are "not set by the runner", one key.
        with tempfile.TemporaryDirectory() as d:
            bj = self.old_table(d, small(SIZES[0], cut_ms=2000))
            _, j, md = self.table(d, 'after', [small(SIZES[0], cut_ms=3000)], '--before', bj)
        for op, ratio in (('cut#1', 1.5), ('create#1', 1.0), ('attach#1', 1.0)):
            e = self.entry(j, op, 'wall_ms')
            self.assertEqual((e['holder_memory_limit_mib'], e['ratio_after_before']), ('not set by the runner', ratio), op)
        self.assertEqual({e['holder_memory_limit_mib'] for e in j['comparison']}, {'not set by the runner'})
        self.assertIn('| not set by the runner |', md)
        # The rows keep their own column: what the attach passed.
        self.assertEqual({r['holder_memory_limit_mib'] for r in j['rows']}, {'no holder', 'default'})

    def test_red_a_limit_set_never_pairs_with_one_not_set(self):
        with tempfile.TemporaryDirectory() as d:
            bj = self.old_table(d, small(SIZES[0]))
            _, j, _ = self.table(d, 'after', [small(SIZES[0], mem=2048)], '--before', bj)
        es = [e for e in j['comparison'] if (e['op'], e['measure']) == ('cut#1', 'wall_ms')]
        self.assertEqual(sorted((str(e['holder_memory_limit_mib']), e['before_value'] == 'not in before', e['after_value'] == 'not in after') for e in es),
                         [('2048', True, False), ('not set by the runner', False, True)])
        # A before table WITH the column, its limit "not reported" (a limit
        # the record did not hold as a number): not the unset key, never paired.
        h = small(SIZES[0], mem='2048')
        j, _ = self.compare([h], [small(SIZES[0])])
        e = [e for e in j['comparison'] if (e['op'], e['measure'], e['holder_memory_limit_mib']) == ('cut#1', 'wall_ms', NR)]
        self.assertEqual([x['after_value'] for x in e], ['not in after'])

    def test_without_before_only_provenance_is_added(self):
        with tempfile.TemporaryDirectory() as d:
            _, j, md = self.table(d, 'only', [small(SIZES[0], header={'product_sha': 'aaa1111'})])
        self.assertEqual(sorted(j), ['columns', 'fits', 'measures', 'provenance', 'rows'])
        self.assertTrue(md.startswith('Pattern perchunk'), md[:40])
        self.assertIn('| this table | r1 | aaa1111 | not reported | t1 | run header |', md)
        self.assertNotIn('not in before', md)

    def test_red_a_file_that_is_not_a_table(self):
        with tempfile.TemporaryDirectory() as d:
            bad = Path(d, 'bad.json')
            bad.write_text(json.dumps({'fits': []}), encoding='utf-8')
            sub = Path(d, 'h')
            sub.mkdir()
            with contextlib.redirect_stderr(io.StringIO()) as err:
                self.assertEqual(vt.main([small(SIZES[0]).write(sub), '--before', str(bad)]), 2)
            self.assertIn('not a v0-table JSON', err.getvalue())


class Checkers(unittest.TestCase):
    """The scenario's checkers read a V0 history (its fill verb too)."""

    def test_c0_passes_a_v0_history(self):
        h = v0_history()
        h.end()
        lines = [json.dumps(r) for r in h.recs]
        with contextlib.redirect_stdout(io.StringIO()):
            v = hc.check(lines)
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])

    def test_a_profiled_cut(self):
        # v0-holder-profile.yaml: the profile's start and stop (verb
        # cpu_profile, ok) around the one-chunk cut. C0 passes them; each is
        # a row of its own, and the cut's window stays proved; a refused
        # profile not declared is C0's finding.
        def hist(stop_outcome):
            h = small(SIZES[0], mem=2048)
            h.op('cpu_profile', 'v1', {'phase': 'start', 'dir': '/w/log/cpu-profile'}, result={'path': '/w/log/cpu-profile/blockvolume-42-1.pprof'})
            h.observe('v1', cut_seq=1, last_cut=LC)
            h.op('write', 'v1', {'lba': 0, 'round': 'c1'})
            h.observe('v1', cut_seq=1, last_cut=LC, dirty=1)
            h.op('cut', 'v1', {}, result={'stats': {'candidateChunks': 1, 'uploadedChunks': 1, 'barrierPauseNs': 1000}})
            h.observe('v1', cut_seq=2, last_cut=LC)
            h.op('cpu_profile', 'v1', {'phase': 'stop', 'dir': '/w/log/cpu-profile'}, outcome=stop_outcome,
                 result={'path': '/w/log/cpu-profile/blockvolume-42-1.pprof', 'size_bytes': 4321} if stop_outcome == 'ok' else {'detail': 'no profile started'})
            h.observe('v1', cut_seq=2, last_cut=LC)
            h.end()
            return h
        h = hist('ok')
        with contextlib.redirect_stdout(io.StringIO()):
            v = hc.check([json.dumps(r) for r in h.recs])
        self.assertEqual(v['C0']['verdict'], 'PASS', v['C0'])
        by = rows_by_op(vt.rows_of(h.recs, 'r1'))
        self.assertEqual([by[('v1', o)]['window'] for o in ('cpu_profile#1', 'cut#2', 'cpu_profile#2')], ['proved'] * 3)
        self.assertEqual([by[('v1', o)]['holder_memory_limit_mib'] for o in ('cpu_profile#1', 'cut#2')], [2048, 2048])
        with contextlib.redirect_stdout(io.StringIO()):
            v = hc.check([json.dumps(r) for r in hist('refused').recs])
        self.assertEqual(v['C0']['verdict'], 'FAIL', v['C0'])


# The write's three timed parts (and the device lookup and the runner's wait
# for the I/O), as v3_op_write records them on an ok answer: ns.
PARTS = {'resolve_ns': 9000000, 'status_before_ns': 30000000, 'write_ns': 2000000, 'write_wait_ns': 205000000, 'status_after_ns': 31000000}


def with_parts_write(h, ms=279, parts=None):
    """h with one more write at its end, between observations, whose ok
    answer records the parts (parts None: an older history, none)."""
    h.op('write', 'v1', {'lba': 0, 'round': 'c9'}, ms=ms, result=dict(PARTS if parts is None else parts) if parts != {} else {})
    h.observe('v1', cut_seq=1, last_cut=LC, dirty=1)
    return h


class WriteParts(unittest.TestCase):
    """A guest write's wall is a composite: the device lookup, a holder
    status read, the direct write with its fsync, another status read. With
    the parts recorded, the write row's wall_ms is the write alone
    (write_ns, the I/O's own run time) and each other part is its own
    column, the composite (invoke to complete) kept in composite_ms. An
    older history without them says "parts not recorded" and keeps the
    composite under its old name (wall_ms); the two never meet in a fit or a
    before/after pair."""

    def write_row(self, h):
        rows = vt.rows_of(h.recs, 'r1')
        ws = [r for r in rows if r['op'] == 'write#1']
        self.assertEqual(len(ws), 1, rows)
        return ws[0]

    def test_red_the_write_row_measures_the_write_alone(self):
        r = self.write_row(with_parts_write(small(SIZES[2])))
        self.assertEqual((r['wall_ms'], r['wall_measure']), (2.0, vt.WALL_WRITE_ALONE), r)
        self.assertEqual((r['composite_ms'], r['resolve_ms'], r['status_before_ms'], r['write_wait_ms'], r['status_after_ms']),
                         (279.0, 9.0, 30.0, 205.0, 31.0), r)
        for col in ('wall_measure', 'composite_ms', 'resolve_ms', 'status_before_ms', 'write_wait_ms', 'status_after_ms'):
            self.assertIn(col, vt.COLUMNS)
        for col in ('composite_ms', 'resolve_ms', 'status_before_ms', 'write_wait_ms', 'status_after_ms'):
            self.assertIn(col, vt.NUMERIC)
        md = vt.markdown([r], [])
        self.assertIn('| 2.0 | write alone | 279.0 | 9.0 | 30.0 | 205.0 | 31.0 |', md)
        self.assertTrue(vt.eligible(r), r)

    def test_red_an_older_write_says_parts_not_recorded(self):
        r = self.write_row(with_parts_write(small(SIZES[2]), parts={}))
        self.assertEqual((r['wall_ms'], r['wall_measure'], r['composite_ms']), (279.0, vt.WALL_COMPOSITE, 279.0), r)
        self.assertIn('parts not recorded', vt.WALL_COMPOSITE)
        for col in ('resolve_ms', 'status_before_ms', 'write_wait_ms', 'status_after_ms'):
            self.assertEqual(r[col], 'parts not recorded', (col, r))
        # Every other operation keeps its wall as before.
        rows = vt.rows_of(with_parts_write(small(SIZES[2])).recs, 'r1')
        cut = [x for x in rows if x['op'] == 'cut#1'][0]
        self.assertEqual((cut['wall_ms'], cut['wall_measure'], cut['composite_ms'], cut['status_before_ms']), (2000.0, vt.WALL_OPERATION, NR, NR))

    def test_red_a_write_time_the_node_did_not_report_is_no_timing(self):
        parts = dict(PARTS)
        del parts['write_ns']
        parts['write_ns_unread'] = 'the node did not report the I/O run time'
        r = self.write_row(with_parts_write(small(SIZES[2]), parts=parts))
        self.assertEqual(r['wall_measure'], vt.WALL_WRITE_ALONE)
        self.assertIsNone(vt._num(r['wall_ms']), r)
        self.assertIn('the node did not report', r['wall_ms'])
        self.assertEqual((r['composite_ms'], r['status_before_ms']), (279.0, 30.0))
        self.assertFalse(vt.eligible(r))

    def test_red_the_write_alone_and_the_composite_never_share_a_fit(self):
        # An older history at one size (composite) and a newer one at
        # another (write alone): no write fit spans the two (the wall
        # measure is part of the cohort); two newer ones are fitted.
        rows = vt.rows_of(with_parts_write(small(SIZES[0]), ms=200, parts={}).recs, 'r1') + \
            vt.rows_of(with_parts_write(small(SIZES[1]), ms=800).recs, 'r2')
        _, fits = vt.project(rows, SIZES[2], 'perchunk')
        self.assertEqual([f for f in fits if f['op'] == 'write#1'], [], fits)
        rows = vt.rows_of(with_parts_write(small(SIZES[0]), ms=200).recs, 'r1') + \
            vt.rows_of(with_parts_write(small(SIZES[1]), ms=800).recs, 'r2')
        _, fits = vt.project(rows, SIZES[2], 'perchunk')
        wall = [f for f in fits if f['op'] == 'write#1' and f['measure'] == 'wall_ms']
        self.assertEqual([(f['wall_measure'], f['sizes']) for f in wall], [(vt.WALL_WRITE_ALONE, [SIZES[0], SIZES[1]])], fits)
        self.assertEqual(len([f for f in fits if f['op'] == 'write#1' and f['measure'] == 'composite_ms']), 1, fits)

    def test_red_the_write_alone_is_never_paired_with_a_composite(self):
        ba = BeforeAfter()
        j, _ = ba.compare([with_parts_write(small(SIZES[0]), parts={})], [with_parts_write(small(SIZES[0]))])
        es = sorted(((e['wall_measure'], e['before_value'], e['after_value']) for e in j['comparison']
                     if (e['op'], e['measure']) == ('write#1', 'wall_ms')), key=str)
        self.assertEqual(es, sorted([(vt.WALL_COMPOSITE, 279.0, 'not in after'), (vt.WALL_WRITE_ALONE, 'not in before', 2.0)], key=str), j['comparison'])
        # Each side keeps its composite in its own row, never paired.
        e = sorted(((x['wall_measure'], x['before_value'], x['after_value']) for x in j['comparison']
                    if (x['op'], x['measure']) == ('write#1', 'composite_ms')), key=str)
        self.assertEqual(e, sorted([(vt.WALL_COMPOSITE, 279.0, 'not in after'), (vt.WALL_WRITE_ALONE, 'not in before', 279.0)], key=str))

    def test_red_a_before_table_without_the_column_holds_composites(self):
        # A table written before the parts existed: its write rows' wall_ms
        # is the composite, its other rows' the operation's.
        with tempfile.TemporaryDirectory() as d:
            ba = BeforeAfter()
            bj, before, _ = ba.table(d, 'before', [with_parts_write(small(SIZES[0]), parts={})])
            for r in before['rows']:
                for col in ('wall_measure', 'composite_ms', 'resolve_ms', 'status_before_ms', 'write_wait_ms', 'status_after_ms'):
                    r.pop(col, None)
            Path(bj).write_text(json.dumps(before), encoding='utf-8')
            _, j, _ = ba.table(d, 'after', [with_parts_write(small(SIZES[0]), parts={})], '--before', bj)
        e = [e for e in j['comparison'] if (e['op'], e['measure']) == ('write#1', 'wall_ms')]
        self.assertEqual([(x['wall_measure'], x['before_value'], x['after_value']) for x in e], [(vt.WALL_COMPOSITE, 279.0, 279.0)], e)
        e = [e for e in j['comparison'] if (e['op'], e['measure']) == ('cut#1', 'wall_ms')]
        self.assertEqual([(x['wall_measure'], x['ratio_after_before']) for x in e], [(vt.WALL_OPERATION, 1.0)], e)


if __name__ == '__main__':
    unittest.main()
