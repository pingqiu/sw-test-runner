"""Controls of the upload-amplification replay (bench_amplify.py): it reads a
blkparse text trace of guest writes and the runner history's ok checkpoints,
and reports, per checkpoint interval and per chunk size, bytes written,
distinct bytes, chunks touched, would-upload bytes and their ratio. It is a
measurement: values only, no verdict. A ratio over zero changed bytes is "not
defined" (never 0 or inf); intervals without the trace's clock alignment are
UNKNOWN (never guessed); every line it does not use is counted by category."""
import json
import os
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

import bench_amplify as ba

KIB = 1024
MIB = 1024 * KIB
TOOL = Path(__file__).resolve().parent / 'bench_amplify.py'


def ev(t, sector, nsect, action='C', rwbs='W', dev='8,16', err=0, seq=[0]):
    """One blkparse default-format line: dev cpu seq time pid action rwbs
    sector + nsect [error]."""
    seq[0] += 1
    return '%5s %2d %8d %14.9f %5d  %s %3s %d + %d [%d]' % (dev, 1, seq[0], t, 4242, action, rwbs, sector, nsect, err)


def wr(t, byte, nbytes, **kw):
    """A completed write at byte offset `byte` of `nbytes` (both sector aligned)."""
    assert byte % 512 == 0 and nbytes % 512 == 0
    return ev(t, byte // 512, nbytes // 512, **kw)


class Hist:
    """A synthetic runner history: snapshot invoke/complete pairs on the
    runner's monotonic clock (ns since the file opened)."""

    def __init__(self):
        self.recs = []

    def _add(self, r):
        r['seq'] = len(self.recs) + 1
        self.recs.append(r)
        return r['seq']

    def snapshot(self, name, invoke_ns, complete_ns, outcome='ok', result=None, vol='v1', verb='snapshot'):
        op = 'SnapshotRemoval.Commit' if verb == 'snapshot' else 'Chunk.Cut'
        s = self._add({'kind': 'invoke', 'client': 'c1', 'op': op, 'verb': verb, 'volume': vol,
                       'args': {'attempt': 1, 'name': name, 'request': '%s-%s' % (vol, name)}, 'mono_ns': invoke_ns})
        c = {'kind': 'complete', 'of': s, 'client': 'c1', 'op': op, 'verb': verb, 'volume': vol,
             'mono_ns': complete_ns, 'outcome': outcome}
        if result is not None:
            c['result'] = result
        self._add(c)

    def observe(self, mono_ns, from_mono_ns, from_wall_ns):
        self._add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': 'v1', 'mono_ns': mono_ns,
                   'from_mono_ns': from_mono_ns, 'from_wall_ns': from_wall_ns, 'result': {}})

    def holder(self, from_ns, mono_ns, cut_seq, proc='p1', vol='v1'):
        """An observation of the holder's status: chunk_stats.CutSeq (the
        layer's successful cuts, in-process) and holder.process_id."""
        self._add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': vol, 'mono_ns': mono_ns,
                   'from_mono_ns': from_ns, 'from_wall_ns': 1700000000 * S + from_ns,
                   'result': {'chunk_stats': {'CutSeq': cut_seq, 'CutsOK': cut_seq, 'CutsNoop': 0},
                              'holder': {'process_id': proc}}})

    def lines(self):
        return [json.dumps(r) for r in self.recs]


S = 1000000000  # one second in ns


def run(trace_lines, hist, sizes=(64 * KIB, 256 * KIB, 1 * MIB, 4 * MIB), start=0, holder_cuts='off', **kw):
    tr = ba.parse_trace(trace_lines, device=kw.pop('device', None))
    verb = kw.pop('verb', 'snapshot')
    cps = ba.read_checkpoints(hist.lines(), verb=verb, volume=kw.pop('volume', None))
    hev = ba.read_holder_cuts(hist.lines(), volume=cps['volume'], cut_verbs=kw.pop('cut_verbs', ba.RUNNER_CUT_VERBS) + (verb,))
    return ba.replay(tr, cps, list(sizes), trace_start_mono_ns=start, holder_cuts=holder_cuts, holder_evidence=hev, **kw)


class DistinctBytes(unittest.TestCase):
    def test_overlapping_writes_counted_once(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        # [0, 4 KiB) and [2 KiB, 6 KiB): 8 KiB written, 6 KiB distinct.
        rep = run([wr(1.0, 0, 4 * KIB), wr(2.0, 2 * KIB, 4 * KIB)], h)
        iv = rep['intervals'][0]
        self.assertEqual(iv['writes'], 2)
        self.assertEqual(iv['bytes_written'], 8 * KIB)
        self.assertEqual(iv['distinct_bytes'], 6 * KIB)
        pc = iv['per_chunk'][str(64 * KIB)]
        self.assertEqual(pc['chunks'], 1)
        self.assertEqual(pc['would_upload_bytes'], 64 * KIB)
        self.assertAlmostEqual(pc['amplification'], 64 / 6, places=5)

    def test_same_range_twice_is_one_distinct(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        rep = run([wr(1.0, 8 * KIB, 4 * KIB), wr(1.5, 8 * KIB, 4 * KIB)], h)
        iv = rep['intervals'][0]
        self.assertEqual((iv['bytes_written'], iv['distinct_bytes']), (8 * KIB, 4 * KIB))

    def test_merge_ranges(self):
        self.assertEqual(ba.merge_ranges([(10, 20), (0, 5), (5, 8), (15, 30)]), [(0, 8), (10, 30)])
        self.assertEqual(ba.merge_ranges([]), [])


class ChunkBoundaries(unittest.TestCase):
    def test_write_spanning_a_boundary_touches_two_chunks(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        rep = run([wr(1.0, 64 * KIB - 4 * KIB, 8 * KIB)], h, sizes=(64 * KIB, 4 * MIB))
        iv = rep['intervals'][0]
        self.assertEqual(iv['per_chunk'][str(64 * KIB)]['chunks'], 2)
        self.assertEqual(iv['per_chunk'][str(64 * KIB)]['would_upload_bytes'], 128 * KIB)
        self.assertEqual(iv['per_chunk'][str(4 * MIB)]['chunks'], 1)

    def test_write_exactly_at_a_boundary_touches_one_chunk(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        # Starts exactly at chunk 1 and fills it: one chunk, amplification 1.
        rep = run([wr(1.0, 64 * KIB, 64 * KIB)], h, sizes=(64 * KIB,))
        pc = rep['intervals'][0]['per_chunk'][str(64 * KIB)]
        self.assertEqual((pc['chunks'], pc['would_upload_bytes'], pc['amplification']), (1, 64 * KIB, 1.0))

    def test_write_ending_exactly_at_a_boundary_touches_one_chunk(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        rep = run([wr(1.0, 60 * KIB, 4 * KIB)], h, sizes=(64 * KIB,))
        self.assertEqual(rep['intervals'][0]['per_chunk'][str(64 * KIB)]['chunks'], 1)

    def test_two_writes_in_one_chunk_count_one_chunk(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        rep = run([wr(1.0, 0, 4 * KIB), wr(1.1, 32 * KIB, 4 * KIB)], h, sizes=(64 * KIB,))
        self.assertEqual(rep['intervals'][0]['per_chunk'][str(64 * KIB)]['chunks'], 1)


class Intervals(unittest.TestCase):
    def test_writes_split_by_checkpoints(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        h.snapshot('s2', 20 * S, 21 * S)
        rep = run([wr(1.0, 0, 4 * KIB), wr(12.0, 1 * MIB, 4 * KIB), wr(13.0, 1 * MIB, 4 * KIB)], h)
        a, b = rep['intervals']
        self.assertEqual((a['checkpoint']['name'], a['writes'], a['distinct_bytes']), ('s1', 1, 4 * KIB))
        self.assertEqual((b['checkpoint']['name'], b['writes'], b['distinct_bytes']), ('s2', 2, 4 * KIB))
        t = rep['totals']
        self.assertEqual((t['writes'], t['bytes_written'], t['distinct_bytes']), (3, 12 * KIB, 8 * KIB))
        self.assertEqual(t['per_chunk'][str(4 * MIB)]['would_upload_bytes'], 8 * MIB)
        self.assertAlmostEqual(t['per_chunk'][str(4 * MIB)]['amplification'], 8 * MIB / (8 * KIB))

    def test_interval_without_writes_is_not_defined(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        h.snapshot('s2', 20 * S, 21 * S)
        rep = run([wr(1.0, 0, 4 * KIB)], h)
        empty = rep['intervals'][1]
        self.assertEqual((empty['writes'], empty['bytes_written'], empty['distinct_bytes']), (0, 0, 0))
        for cs in rep['chunk_sizes']:
            pc = empty['per_chunk'][str(cs)]
            self.assertEqual(pc['chunks'], 0)
            self.assertEqual(pc['would_upload_bytes'], 0)
            self.assertEqual(pc['amplification'], ba.NOT_DEFINED)
        md = ba.render_markdown(rep)
        self.assertIn('not defined', md)
        js = json.dumps(rep)
        self.assertNotIn('Infinity', js)
        self.assertNotIn('NaN', js)

    def test_no_writes_at_all_totals_not_defined(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        rep = run([], h)
        self.assertEqual(rep['totals']['per_chunk'][str(4 * MIB)]['amplification'], ba.NOT_DEFINED)
        self.assertEqual(rep['trace_whole']['per_chunk'][str(4 * MIB)]['amplification'], ba.NOT_DEFINED)

    def test_writes_after_the_last_checkpoint_reported_apart(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        rep = run([wr(1.0, 0, 4 * KIB), wr(30.0, 0, 8 * KIB)], h)
        self.assertEqual(rep['after_last_checkpoint'], {'writes': 1, 'bytes_written': 8 * KIB})
        self.assertEqual(rep['totals']['writes'], 1)
        # The alignment-free whole trace holds both.
        self.assertEqual(rep['trace_whole']['writes'], 2)
        self.assertEqual(rep['trace_whole']['distinct_bytes'], 8 * KIB)

    def test_not_ok_checkpoint_is_no_boundary(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S, outcome='refused', result={'code': 'head_conflict'})
        h.snapshot('s1', 12 * S, 13 * S)
        rep = run([wr(1.0, 0, 4 * KIB), wr(11.5, 1 * MIB, 4 * KIB)], h)
        self.assertEqual(len(rep['intervals']), 1)
        iv = rep['intervals'][0]
        self.assertEqual(iv['writes'], 2)
        self.assertEqual(iv['not_ok_checkpoints'], 1)

    def test_writes_inside_a_checkpoint_window_counted_and_boundary_choice(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        h.snapshot('s2', 20 * S, 21 * S)
        trace = [wr(1.0, 0, 4 * KIB), wr(10.5, 1 * MIB, 4 * KIB)]
        inv = run(trace, h, boundary='invoke')
        self.assertEqual(inv['intervals'][0]['in_checkpoint_window'], {'writes': 1, 'bytes_written': 4 * KIB})
        self.assertEqual((inv['intervals'][0]['writes'], inv['intervals'][1]['writes']), (1, 1))
        com = run(trace, h, boundary='complete')
        self.assertEqual((com['intervals'][0]['writes'], com['intervals'][1]['writes']), (2, 0))
        self.assertEqual(com['boundary'], 'complete')

    def test_first_interval_opens_at_trace_start(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        rep = run([wr(1.0, 0, 4 * KIB)], h, start=5 * S)
        iv = rep['intervals'][0]
        self.assertEqual(iv['start_ns'], 5 * S)
        self.assertIn(ba.COV_OPENS_AT_TRACE, iv['coverage'])

    def test_interval_before_the_trace_is_unknown(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        h.snapshot('s2', 30 * S, 31 * S)
        # The trace starts at 15 s: s1's interval lies wholly before it.
        rep = run([wr(1.0, 0, 4 * KIB)], h, start=15 * S)
        a, b = rep['intervals']
        self.assertEqual(a['writes'], ba.UNKNOWN)
        self.assertEqual(a['per_chunk'], ba.UNKNOWN)
        self.assertIn(ba.COV_BEFORE_TRACE, a['coverage'])
        self.assertEqual(b['writes'], 1)  # 16 s on the runner clock
        self.assertIn(ba.COV_OPENS_AT_TRACE, b['coverage'])
        self.assertEqual((rep['totals']['intervals_counted'], rep['totals']['intervals_unknown']), (1, 1))

    def test_interval_ending_after_the_last_trace_event_is_flagged(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        h.snapshot('s2', 20 * S, 21 * S)
        rep = run([wr(1.0, 0, 4 * KIB), ev(12.0, 0, 8, action='Q', rwbs='R')], h)
        self.assertNotIn(ba.COV_AFTER_TRACE_END, rep['intervals'][0]['coverage'])
        self.assertIn(ba.COV_AFTER_TRACE_END, rep['intervals'][1]['coverage'])


class TraceLines(unittest.TestCase):
    def test_malformed_and_skipped_lines_counted(self):
        lines = [
            wr(0.1, 0, 4 * KIB),                                   # used
            '',                                                    # blank
            'this is not a blkparse line',                         # unparsed
            ev(0.2, 0, 8, action='C', rwbs='R'),                   # other event (read completion)
            ev(0.3, 0, 8, action='Q', rwbs='W'),                   # other event (queued write)
            ev(0.4, 0, 8, action='C', rwbs='WS', err=-5),          # write completion with an error
            '  8,16  1  77  0.500000000  4242  C FWS 0 [0]',       # write completion without a length
            '  8,16  1  78  0.600000000  4242  C  WS 9 + x [0]',   # an event line with a broken payload
            ev(0.7, 0, 8, dev='8,32'),                             # other device (filter given)
            ev(0.8, 64, 8, action='C', rwbs='WFS'),                # used (FUA write)
            ev(0.9, 0, 8, action='C', rwbs='DS'),                  # other event (discard)
            'CPU1 (8,16):',                                        # summary from here on
            ' Reads Queued:           0,        0KiB\t Writes Queued:           2,        8KiB',
            'Total (8,16):',
            'Throughput (R/W): 0KiB/s / 8KiB/s',
        ]
        tr = ba.parse_trace(lines, device='8,16')
        c = tr['counts']
        self.assertEqual(c['lines'], len(lines))
        self.assertEqual(c['write_completions'], 2)
        self.assertEqual(c['blank'], 1)
        self.assertEqual(c['unparsed'], 2)
        self.assertEqual(c['other_event'], 3)
        self.assertEqual(c['write_error'], 1)
        self.assertEqual(c['write_no_length'], 1)
        self.assertEqual(c['other_device'], 1)
        self.assertEqual(c['summary'], 4)
        self.assertEqual(sum(v for k, v in c.items() if k != 'lines'), c['lines'])
        self.assertEqual(tr['unparsed_lines'], [3, 8])
        self.assertEqual([w[1:] for w in tr['writes']], [(0, 4 * KIB), (64 * 512, 4 * KIB)])

    def test_time_parsed_exactly_to_ns(self):
        tr = ba.parse_trace(['  8,16  1  1  12.000000007  1  C  W 0 + 8 [0]'])
        self.assertEqual(tr['writes'][0][0], 12 * S + 7)

    def test_zero_length_write_is_no_length(self):
        tr = ba.parse_trace([ev(0.1, 0, 0)])
        self.assertEqual((tr['counts']['write_no_length'], tr['writes']), (1, []))

    def test_write_devices_listed(self):
        tr = ba.parse_trace([ev(0.1, 0, 8, dev='8,16'), ev(0.2, 0, 8, dev='8,32')])
        self.assertEqual(tr['write_devices'], ['8,16', '8,32'])


class Alignment(unittest.TestCase):
    def test_missing_alignment_intervals_unknown(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S, result={'stats': {'uploadedChunks': 2}})
        rep = run([wr(1.0, 0, 4 * KIB)], h, start=None)
        self.assertIsNone(rep['alignment']['trace_start_mono_ns'])
        iv = rep['intervals'][0]
        for k in ('writes', 'bytes_written', 'distinct_bytes', 'per_chunk', 'in_checkpoint_window'):
            self.assertEqual(iv[k], ba.UNKNOWN, k)
        # The checkpoint's own count stays what the history says; its ratio needs the trace.
        self.assertEqual(iv['measured']['bytes'], 2 * 4 * MIB)
        self.assertEqual(iv['measured']['amplification'], ba.UNKNOWN)
        self.assertEqual(rep['totals'], ba.UNKNOWN)
        self.assertEqual(rep['after_last_checkpoint'], ba.UNKNOWN)
        # The whole trace needs no alignment.
        self.assertEqual(rep['trace_whole']['distinct_bytes'], 4 * KIB)
        self.assertIn('UNKNOWN', ba.render_markdown(rep))

    def test_alignment_from_wall_uses_nearest_observation(self):
        h = Hist()
        h.observe(mono_ns=2 * S, from_mono_ns=1 * S, from_wall_ns=1000 * S)
        h.observe(mono_ns=60 * S, from_mono_ns=59 * S, from_wall_ns=1058 * S + 3)
        mono, seq = ba.align_from_wall(h.lines(), 1050 * S)
        self.assertEqual((mono, seq), (51 * S - 3, 2))
        mono, seq = ba.align_from_wall(h.lines(), 1001 * S)
        self.assertEqual((mono, seq), (2 * S, 1))

    def test_alignment_from_wall_without_observation_is_none(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        self.assertEqual(ba.align_from_wall(h.lines(), 1000 * S), (None, None))


class Measured(unittest.TestCase):
    def test_snapshot_answer_without_count_is_not_reported(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        rep = run([wr(1.0, 0, 4 * KIB)], h)
        m = rep['intervals'][0]['measured']
        self.assertEqual((m['uploaded_chunks'], m['bytes'], m['amplification']), (ba.NOT_REPORTED,) * 3)
        self.assertEqual(m['label'], 'measured, count x chunk size')
        self.assertEqual(rep['totals']['measured']['bytes'], ba.NOT_REPORTED)

    def test_answer_with_count_measured_beside_replay(self):
        h = Hist()
        h.snapshot('c1', 10 * S, 11 * S, verb='cut',
                   result={'stats': {'uploadedChunks': 3, 'uploadedBytes': 5 * MIB}})
        rep = run([wr(1.0, 0, 4 * KIB)], h, verb='cut')
        m = rep['intervals'][0]['measured']
        self.assertEqual((m['uploaded_chunks'], m['bytes'], m['reported_bytes']), (3, 12 * MIB, 5 * MIB))
        self.assertAlmostEqual(m['amplification'], 12 * MIB / (4 * KIB))
        self.assertEqual(rep['totals']['measured']['bytes'], 12 * MIB)
        self.assertIn('measured, count x chunk size', ba.render_markdown(rep))


class ChunkSizes(unittest.TestCase):
    def test_parse_sizes(self):
        self.assertEqual(ba.parse_size('64K'), 64 * KIB)
        self.assertEqual(ba.parse_size('256KiB'), 256 * KIB)
        self.assertEqual(ba.parse_size('1M'), MIB)
        self.assertEqual(ba.parse_size('4MiB'), 4 * MIB)
        self.assertEqual(ba.parse_size('65536'), 64 * KIB)
        for bad in ('0', '-1', 'x', '1.5M', ''):
            with self.assertRaises(ValueError):
                ba.parse_size(bad)

    def test_default_sizes(self):
        self.assertEqual(ba.DEFAULT_CHUNK_SIZES, (64 * KIB, 256 * KIB, 1 * MIB, 4 * MIB))

    def test_order_kept_and_no_monotone_law_assumed(self):
        # [63 KiB, 65 KiB): at 64 KiB it straddles a boundary (2 chunks,
        # 128 KiB); at 96 KiB it sits in one (96 KiB). A smaller chunk gives a
        # larger ratio here: the tool computes it, asserts no law, and keeps
        # the order it was given.
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        rep = run([wr(1.0, 63 * KIB, 2 * KIB)], h, sizes=(96 * KIB, 64 * KIB))
        self.assertEqual(rep['chunk_sizes'], [96 * KIB, 64 * KIB])
        pc = rep['intervals'][0]['per_chunk']
        self.assertEqual(pc[str(96 * KIB)]['amplification'], 48.0)
        self.assertEqual(pc[str(64 * KIB)]['amplification'], 64.0)


class History(unittest.TestCase):
    def test_two_volumes_need_a_choice(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S, vol='v1')
        h.snapshot('s1', 12 * S, 13 * S, vol='v2')
        with self.assertRaises(ValueError):
            ba.read_checkpoints(h.lines())
        cps = ba.read_checkpoints(h.lines(), volume='v2')
        self.assertEqual([c['invoke_ns'] for c in cps['checkpoints']], [12 * S])

    def test_unparsed_history_lines_counted(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        cps = ba.read_checkpoints(h.lines() + ['{"seq": 3, "kind": "inv'])
        self.assertEqual(cps['unparsed'], 1)
        self.assertEqual(len(cps['checkpoints']), 1)

    def test_open_invocation_counted(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        lines = h.lines() + [json.dumps({'seq': 3, 'kind': 'invoke', 'op': 'SnapshotRemoval.Commit', 'verb': 'snapshot',
                                         'volume': 'v1', 'args': {'name': 's2'}, 'mono_ns': 20 * S})]
        self.assertEqual(ba.read_checkpoints(lines)['open'], 1)


class Cli(unittest.TestCase):
    def test_cli_writes_markdown_and_json_and_no_verdict(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        h.snapshot('s2', 20 * S, 21 * S)
        with tempfile.TemporaryDirectory() as d:
            tp, hp = os.path.join(d, 'trace.txt'), os.path.join(d, 'history.jsonl')
            jp, mp = os.path.join(d, 'out.json'), os.path.join(d, 'out.md')
            Path(tp).write_text('\n'.join([wr(1.0, 0, 4 * KIB), wr(12.0, 4 * MIB, 4 * KIB), 'junk']) + '\n')
            Path(hp).write_text('\n'.join(h.lines()) + '\n')
            p = subprocess.run([sys.executable, '-I', str(TOOL), '--trace', tp, '--history', hp,
                                '--trace-start-mono-ns', '0', '--out-json', jp, '--out-md', mp, '--holder-cuts', 'off'],
                               capture_output=True, text=True)
            self.assertEqual(p.returncode, 0, p.stderr)
            rep = json.loads(Path(jp).read_text())
            md = Path(mp).read_text()
        self.assertEqual(len(rep['intervals']), 2)
        self.assertEqual(rep['trace']['counts']['unparsed'], 1)
        self.assertIn('| s2 |', md)
        for word in ('PASS', 'FAIL'):
            self.assertNotIn(word, md)
            self.assertNotIn(word, json.dumps(rep))

    def test_cli_without_alignment_reports_unknown(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        with tempfile.TemporaryDirectory() as d:
            tp, hp = os.path.join(d, 'trace.txt'), os.path.join(d, 'history.jsonl')
            Path(tp).write_text(wr(1.0, 0, 4 * KIB) + '\n')
            Path(hp).write_text('\n'.join(h.lines()) + '\n')
            p = subprocess.run([sys.executable, '-I', str(TOOL), '--trace', tp, '--history', hp, '--holder-cuts', 'off'],
                               capture_output=True, text=True)
        self.assertEqual(p.returncode, 0, p.stderr)
        self.assertIn('UNKNOWN', p.stdout)

    def test_cli_two_write_devices_without_choice_refused(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        with tempfile.TemporaryDirectory() as d:
            tp, hp = os.path.join(d, 'trace.txt'), os.path.join(d, 'history.jsonl')
            Path(tp).write_text('\n'.join([ev(0.1, 0, 8, dev='8,16'), ev(0.2, 0, 8, dev='8,32')]) + '\n')
            Path(hp).write_text('\n'.join(h.lines()) + '\n')
            p = subprocess.run([sys.executable, '-I', str(TOOL), '--trace', tp, '--history', hp,
                                '--trace-start-mono-ns', '0', '--holder-cuts', 'off'], capture_output=True, text=True)
        self.assertEqual(p.returncode, 2)
        self.assertIn('--device', p.stderr)


class HolderCuts(unittest.TestCase):
    """The holder's own cuts (a periodic cut, a scheduled snapshot) are no
    runner operation: they show only as a rise of the observed CutSeq
    (successful cuts of the layer, in-process) beyond the runner's own cuts
    between two observations of one holder process. A chunk written on both
    sides of one uploads twice, which the plain replay cannot see."""

    def two_checkpoints_one_holder_cut(self):
        # s1 (cut 1) at 10 s; the holder cuts once between the readings at
        # 12 s and 20 s (CutSeq 1 -> 2, no runner operation between); s2 at 30 s.
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        h.holder(12 * S, 12 * S + 100, 1)
        h.holder(20 * S, 20 * S + 100, 2)
        h.snapshot('s2', 30 * S, 31 * S)
        h.holder(32 * S, 32 * S + 100, 3)
        return h

    def test_observed_holder_cut_inside_is_flagged_and_split(self):
        h = self.two_checkpoints_one_holder_cut()
        # chunk 0 written before the holder's cut window and again after it.
        trace = [wr(11.5, 0, 4 * KIB), wr(25.0, 0, 4 * KIB)]
        rep = run(trace, h, sizes=(4 * MIB,), holder_cuts='observed')
        a, b = rep['intervals']
        self.assertEqual(b['holder_cut_inside'], True)
        self.assertEqual(b['per_chunk'][str(4 * MIB)]['chunks'], 1)   # the plain replay: one chunk
        v = b['with_holder_cuts']
        self.assertEqual((v['holder_cuts_min'], v['holder_cuts_max']), (1, 1))
        pc = v['per_chunk'][str(4 * MIB)]
        # Split at the holder's cut: the chunk uploads in both sub-epochs.
        self.assertEqual((pc['chunks_low'], pc['chunks_high']), (2, 2))
        self.assertEqual((pc['would_upload_bytes_low'], pc['would_upload_bytes_high']), (8 * MIB, 8 * MIB))
        self.assertEqual(v['ambiguous_writes'], 0)
        ev = [e for e in rep['holder_cuts']['evidence'] if e['holder_cuts_min'] == 1]
        self.assertEqual(len(ev), 1)
        self.assertEqual((ev[0]['window_start_ns'], ev[0]['window_end_ns']), (12 * S, 20 * S + 100))
        self.assertEqual(rep['holder_cuts']['contradictions'], [])
        md = ba.render_markdown(rep)
        self.assertIn('With holder cuts', md)

    def test_write_inside_the_holder_cut_window_gives_bounds(self):
        h = self.two_checkpoints_one_holder_cut()
        # chunk 1 written while the holder's cut may or may not have happened.
        trace = [wr(11.5, 0, 4 * KIB), wr(15.0, 4 * MIB, 4 * KIB), wr(25.0, 0, 4 * KIB)]
        rep = run(trace, h, sizes=(4 * MIB,), holder_cuts='observed')
        v = rep['intervals'][1]['with_holder_cuts']
        pc = v['per_chunk'][str(4 * MIB)]
        self.assertEqual(v['ambiguous_writes'], 1)
        self.assertEqual((pc['chunks_low'], pc['chunks_high']), (2, 4))
        self.assertLessEqual(pc['chunks_low'], 3)   # the true value at any cut time in the window is 3
        self.assertGreaterEqual(pc['chunks_high'], 3)

    def test_no_bracketing_observation_is_unknown(self):
        h = self.two_checkpoints_one_holder_cut()
        rep = run([wr(1.0, 0, 4 * KIB)], h, holder_cuts='observed')
        # The first interval (trace start -> s1) has no observation before it.
        self.assertEqual(rep['intervals'][0]['holder_cut_inside'], ba.UNKNOWN)
        self.assertEqual(rep['intervals'][0]['with_holder_cuts'], ba.UNKNOWN)

    def test_bracketed_interval_without_holder_cut_is_false(self):
        h = Hist()
        h.holder(S // 2, S // 2 + 100, 0)
        h.snapshot('s1', 10 * S, 11 * S)
        h.holder(12 * S, 12 * S + 100, 1)          # s1's own cut only
        rep = run([wr(2.0, 0, 4 * KIB)], h, start=S, sizes=(4 * MIB,), holder_cuts='observed')
        iv = rep['intervals'][0]
        self.assertEqual(iv['holder_cut_inside'], False)
        v = iv['with_holder_cuts']
        self.assertEqual((v['holder_cuts_min'], v['holder_cuts_max']), (0, 0))
        pc = v['per_chunk'][str(4 * MIB)]
        self.assertEqual((pc['chunks_low'], pc['chunks_high']), (1, 1))

    def test_another_holder_process_is_unknown(self):
        h = Hist()
        h.holder(S // 2, S // 2 + 100, 5, proc='p1')
        h.snapshot('s1', 10 * S, 11 * S)
        h.holder(12 * S, 12 * S + 100, 1, proc='p2')   # a restart: CutSeq is in-process
        rep = run([wr(2.0, 0, 4 * KIB)], h, start=S, holder_cuts='observed')
        self.assertEqual(rep['intervals'][0]['holder_cut_inside'], ba.UNKNOWN)

    def test_not_ok_runner_cut_in_the_bracket_makes_a_range(self):
        # One extra cut between the readings, and a refused snapshot attempt
        # there too: the extra cut may be the refused attempt's or the holder's.
        h = Hist()
        h.holder(S // 2, S // 2 + 100, 0)
        h.snapshot('s1', 5 * S, 6 * S, outcome='refused', result={'code': 'head_conflict'})
        h.snapshot('s1', 10 * S, 11 * S)
        h.holder(12 * S, 12 * S + 100, 2)
        rep = run([wr(2.0, 0, 4 * KIB)], h, start=S, holder_cuts='observed')
        e = rep['holder_cuts']['evidence'][0]
        self.assertEqual((e['holder_cuts_min'], e['holder_cuts_max']), (0, 1))
        self.assertEqual(rep['intervals'][0]['holder_cut_inside'], ba.UNKNOWN)

    def test_fewer_cuts_than_runner_checkpoints_is_unknown(self):
        h = Hist()
        h.holder(S // 2, S // 2 + 100, 3)
        h.snapshot('s1', 10 * S, 11 * S)
        h.holder(12 * S, 12 * S + 100, 3)
        rep = run([], h, start=S, holder_cuts='observed')
        e = rep['holder_cuts']['evidence'][0]
        self.assertEqual((e['holder_cuts_min'], e['holder_cuts_max']), (ba.UNKNOWN, ba.UNKNOWN))
        self.assertIn('fewer', e['note'])
        self.assertEqual(rep['intervals'][0]['holder_cut_inside'], ba.UNKNOWN)

    def test_off_with_an_observed_holder_cut_is_a_contradiction(self):
        h = self.two_checkpoints_one_holder_cut()
        rep = run([wr(11.5, 0, 4 * KIB), wr(25.0, 0, 4 * KIB)], h, holder_cuts='off')
        self.assertEqual(rep['holder_cuts']['mode'], 'off')
        c = rep['holder_cuts']['contradictions']
        self.assertEqual(len(c), 1)
        self.assertEqual(c[0]['holder_cuts_min'], 1)
        self.assertEqual(rep['intervals'][1]['holder_cut_inside'], True)
        self.assertEqual(rep['intervals'][1]['with_holder_cuts'], ba.NOT_COMPUTED_OFF)
        self.assertIn('contradiction', ba.render_markdown(rep).lower())

    def test_off_without_holder_cuts_has_no_contradiction(self):
        h = Hist()
        h.holder(S // 2, S // 2 + 100, 0)
        h.snapshot('s1', 10 * S, 11 * S)
        h.holder(12 * S, 12 * S + 100, 1)
        rep = run([wr(2.0, 0, 4 * KIB)], h, start=S, holder_cuts='off')
        self.assertEqual(rep['holder_cuts']['contradictions'], [])

    def test_cli_requires_holder_cuts(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        with tempfile.TemporaryDirectory() as d:
            tp, hp = os.path.join(d, 'trace.txt'), os.path.join(d, 'history.jsonl')
            Path(tp).write_text(wr(1.0, 0, 4 * KIB) + '\n')
            Path(hp).write_text('\n'.join(h.lines()) + '\n')
            p = subprocess.run([sys.executable, '-I', str(TOOL), '--trace', tp, '--history', hp,
                                '--trace-start-mono-ns', '0'], capture_output=True, text=True)
            self.assertEqual(p.returncode, 2)
            self.assertIn('--holder-cuts', p.stderr)
            p = subprocess.run([sys.executable, '-I', str(TOOL), '--trace', tp, '--history', hp,
                                '--trace-start-mono-ns', '0', '--holder-cuts', 'observed'],
                               capture_output=True, text=True)
            self.assertEqual(p.returncode, 0, p.stderr)
            self.assertIn('With holder cuts', p.stdout)


class Partition(unittest.TestCase):
    """Every completed write is counted in exactly one interval or in the
    tail after the latest boundary, whatever the order the checkpoints were
    invoked and completed in; intervals run forward in the chosen boundary's
    order; a checkpoint whose window overlaps another's is flagged, since
    the side of the writes between them is not known."""

    def overlapping(self):
        # a runs 1-10 s, b runs 2-5 s: b is invoked before a completes.
        h = Hist()
        h.snapshot('a', 1 * S, 10 * S)
        h.snapshot('b', 2 * S, 5 * S)
        return h, [wr(3.0, 0, 4 * KIB), wr(7.0, 1 * MIB, 4 * KIB), wr(12.0, 2 * MIB, 4 * KIB)]

    def test_overlap_boundary_complete_counts_each_write_once(self):
        h, trace = self.overlapping()
        rep = run(trace, h, sizes=(4 * KIB,), boundary='complete')
        ivs = [(iv['checkpoint']['name'], iv['start_ns'], iv['end_ns'], iv['writes']) for iv in rep['intervals']]
        self.assertEqual(ivs, [('b', 0, 5 * S, 1), ('a', 5 * S, 10 * S, 1)])
        self.assertEqual(rep['totals']['writes'], 2)
        self.assertEqual(rep['after_last_checkpoint']['writes'], 1)
        self.assertEqual([iv['checkpoints_overlap'] for iv in rep['intervals']], [True, True])

    def test_overlap_boundary_invoke_counts_each_write_once(self):
        h, trace = self.overlapping()
        rep = run(trace, h, sizes=(4 * KIB,), boundary='invoke')
        ivs = [(iv['checkpoint']['name'], iv['start_ns'], iv['end_ns'], iv['writes']) for iv in rep['intervals']]
        self.assertEqual(ivs, [('a', 0, 1 * S, 0), ('b', 1 * S, 2 * S, 0)])
        self.assertEqual((rep['totals']['writes'], rep['after_last_checkpoint']['writes']), (0, 3))
        self.assertEqual([iv['checkpoints_overlap'] for iv in rep['intervals']], [True, True])
        self.assertIn('overlap', ba.render_markdown(rep))

    def test_separate_checkpoints_do_not_overlap(self):
        h = Hist()
        h.snapshot('s1', 10 * S, 11 * S)
        h.snapshot('s2', 20 * S, 21 * S)
        rep = run([wr(1.0, 0, 4 * KIB)], h)
        self.assertEqual([iv['checkpoints_overlap'] for iv in rep['intervals']], [False, False])

    def test_write_at_trace_start_on_a_boundary_counted_once(self):
        # A checkpoint boundary exactly at the trace start, and a write at time zero.
        h = Hist()
        h.snapshot('s0', 5 * S, 6 * S)
        h.snapshot('s1', 10 * S, 11 * S)
        rep = run([wr(0.0, 0, 4 * KIB)], h, start=5 * S)
        self.assertEqual(rep['intervals'][0]['writes'], ba.UNKNOWN)
        self.assertEqual(rep['totals']['writes'] + rep['after_last_checkpoint']['writes'], 1)

    def test_property_each_write_once_for_generated_orderings(self):
        import random
        for seed in range(200):
            rnd = random.Random(seed)
            h = Hist()
            n_cp = rnd.randint(0, 6)
            for k in range(n_cp):
                inv = rnd.randint(0, 40) * S // 2
                h.snapshot('c%d' % k, inv, inv + rnd.randint(0, 20) * S // 2,
                           outcome=rnd.choice(['ok', 'ok', 'ok', 'refused']))
            start = rnd.choice([0, 3 * S, 7 * S + 1])
            # writes on whole and half seconds hit boundaries exactly; some at time zero
            trace = [wr(rnd.randint(0, 50) / 2, rnd.randint(0, 64) * 4 * KIB, 4 * KIB) for _ in range(rnd.randint(0, 12))]
            for boundary in ('invoke', 'complete'):
                rep = run(trace, h, sizes=(64 * KIB,), start=start, boundary=boundary)
                ivs = rep['intervals']
                for x, y in zip(ivs, ivs[1:]):
                    self.assertLessEqual(x['end_ns'], y['end_ns'], (seed, boundary))
                for iv in ivs:
                    if iv['start_ns'] is not None:
                        self.assertLessEqual(iv['start_ns'], iv['end_ns'], (seed, boundary))
                counted = sum(iv['writes'] for iv in ivs if iv['writes'] != ba.UNKNOWN)
                self.assertEqual(counted + rep['after_last_checkpoint']['writes'], len(trace), (seed, boundary))
                self.assertEqual(rep['totals']['writes'], counted)


class TimeZero(unittest.TestCase):
    def test_help_names_blkparse_time_zero(self):
        p = subprocess.run([sys.executable, '-I', str(TOOL), '--help'], capture_output=True, text=True)
        self.assertEqual(p.returncode, 0)
        self.assertIn('time zero', p.stdout)
        self.assertIn('timestamp notes', p.stdout)


if __name__ == '__main__':
    unittest.main()
