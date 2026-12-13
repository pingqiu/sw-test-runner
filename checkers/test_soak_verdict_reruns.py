"""V2 on soak 4f's records: declared reruns of a refused delete, and the
startup-wait exemption across a runner kill and restart of the holder.

The fixtures are soak 4f's own raw records (runner b64cab84, product faf420c1,
seed 20261216), cut from its closed history:
  testdata/soak4f-delete-free-cases.jsonl.gz: the run and generator headers,
    then per volume (v29 v27 v09 v22 f010 f012) every record from its move
    (when within 300 s) or 130 s before its first refused delete to its final
    ok one, plus the master fault records in that span. 4f judged its nine
    refused attempts (delete.free, refused not_admitted "live until T") V2
    FAILs; each request then answered ok on its rerun with the same request id.
  testdata/soak4f-v19-busy-sequence.jsonl.gz: seqs 400400-404410, every v19
    record plus fault_kill and the session checkpoints. 4f judged the
    snapshot delete of v19-s55 UNKNOWN "settled 611 s after the first busy
    answer": its first busy answer (op 400591) was followed by a runner kill
    of v19's holder (400595) before the next observation, so the startup-wait
    exemption, which asked for the same holder process before and after, did
    not hold, and that answer started the 600 s clock.
"""
import datetime
import gzip
import json
import os
import shutil
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import soak_verdict as sv  # noqa: E402
from test_soak_verdict import REAL_TABLE, Run  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
DELETES = os.path.join(HERE, 'testdata', 'soak4f-delete-free-cases.jsonl.gz')
V19 = os.path.join(HERE, 'testdata', 'soak4f-v19-busy-sequence.jsonl.gz')
REFUSED = (498868, 531368, 544757, 647925, 647966, 738242, 738284, 738333, 745380)
FINAL_OK = (498891, 531400, 544852, 648053, 738409, 745423)
V19_KILLS = (400595, 401852, 402944)
V19_RESTARTS = (400803, 402096, 403193)


def records(path):
    with gzip.open(path, 'rt', encoding='utf-8') as fh:
        return [json.loads(line) for line in fh if line.strip()]


def v2(recs, table=None):
    """V2 of a history of recs against the table (the pack's by default)."""
    d = tempfile.mkdtemp(prefix='soakv-reruns-')
    try:
        hist = os.path.join(d, 'history.jsonl')
        with open(hist, 'w', encoding='utf-8') as fh:
            for r in recs:
                fh.write(json.dumps(r) + '\n')
        checks = os.path.join(d, 'checks.json')
        with open(checks, 'w', encoding='utf-8') as fh:
            fh.write('{}')
        tp = REAL_TABLE
        if table is not None:
            tp = os.path.join(d, 'expectations.json')
            with open(tp, 'w', encoding='utf-8') as fh:
                json.dump(table, fh)
        v = sv.judge(hist, checks, [], window_s=300, gap_limit_s=300, untyped_share=0.05, expectations=tp,
                     sampler_streams=('holder:holder', 'volume'), session_volume='sv')
        return v['conditions']['V2'], v['reasons']
    finally:
        shutil.rmtree(d)


def real_table():
    with open(REAL_TABLE, encoding='utf-8') as fh:
        return json.load(fh)


class DeclaredRerunsTest(unittest.TestCase):
    def test_admitted_delete_success_respects_printed_horizon(self):
        with open(os.path.join(os.path.dirname(REAL_TABLE), 'actions.json'), encoding='utf-8') as fh:
            actions = json.load(fh)['actions']
        delete = next(action for action in actions if action['action'] == 'v3_op_delete')
        self.assertEqual(delete['retry']['replay']['every_seconds'], sv.DELETE_REPLAY_PERIOD_S)

        def candidate(replay_at, admitted=True, skew_ns=2 * sv.S, sweep_ns=20 * sv.S):
            run = Run()
            # Wall 2026-12-12T00:00:00Z is the invoke for the first attempt.
            wall = datetime.datetime(2026, 12, 12, tzinfo=datetime.timezone.utc)
            header = {} if skew_ns is None else {'workspace_max_clock_skew_ns': skew_ns}
            run.obs('run_header', 0.02, header)
            args = {'request': 'delete-v02'}
            rule = {'opname': 'MoveAdmission.DelMark', 'row': 'delete.free'}
            if admitted:
                outcome = 'unknown'
                body = {'detail': 'not_admitted: retry the same --request-id after 2026-12-12T00:00:10Z',
                        'exit': 75, 'retryable': True}
            else:
                outcome = 'refused'
                body = {'detail': 'not_admitted: workspace delete: live until 2026-12-12T00:00:10Z'}
            first = run.op('delete', 'v02', args, outcome, dict(body, code='not_admitted'), 500, **rule)
            next(rec for rec in run.recs if rec['seq'] == first).update(
                from_mono_ns=run.base + 500 * sv.S, from_wall_ns=int(wall.timestamp()) * sv.S)
            # Keep the sweep separate from the exact admission timestamp.
            finish = run.op('delete', 'v02', args, 'ok', {}, 511, **rule)
            invoke_ns = run.base + 500 * sv.S + replay_at
            next(rec for rec in run.recs if rec['seq'] == finish)['mono_ns'] = invoke_ns
            next(rec for rec in run.recs if rec.get('of') == finish)['mono_ns'] = invoke_ns + sweep_ns
            table = real_table()
            table['rows'].append(next(row for row in run.table['rows'] if row['id'] == 'test.any'))
            return v2(run.recs, table)[0]

        bound = 15 * sv.S  # printed horizon + 2s skew + 3s poll
        self.assertEqual(candidate(bound)['row_fail_count'], 0)
        late = candidate(bound + 1)
        self.assertEqual(late['row_fail_count'], 1, late['row_fails'])
        self.assertIn('successful replay was invoked after its printed horizon', late['row_fails'][0])
        self.assertEqual(late['declared_reruns']['product'], 1)
        self.assertEqual(candidate(bound + sv.S, admitted=False)['row_fail_count'], 0)
        self.assertEqual(candidate(bound, skew_ns=None)['rows']['unknown'], 1)

    def test_admitted_delete_barrier_requires_a_typed_answer_and_same_request_settlement(self):
        for exit_code, retryable, settles, want_fails in (
            (75, True, True, 0), (1, True, True, 1),
            (75, False, True, 1), (75, True, False, 1),
        ):
            with self.subTest(exit_code=exit_code, retryable=retryable, settles=settles):
                recs = records(DELETES)
                for rec in recs:
                    if rec.get('of') == REFUSED[0]:
                        rec['outcome'] = 'unknown'
                        rec['result'].update(
                            exit=exit_code, retryable=retryable,
                            detail='not_admitted: retry the same --request-id after 2026-12-11T11:19:50.989395096Z')
                    if not settles and rec.get('seq') == FINAL_OK[0]:
                        rec['args']['request'] = 'different-delete-request'
                got, _ = v2(recs)
                self.assertEqual(got['row_fail_count'], want_fails, got['row_fails'])

    def test_4f_refused_deletes_answered_ok_on_their_rerun_are_inside(self):
        got, reasons = v2(records(DELETES))
        self.assertEqual(got['row_fail_count'], 0, got['row_fails'])
        self.assertEqual(got['rows']['fail'], 0, got['rows'])
        # Each was sent before the product's own "live until": counted, a
        # harness gap the generator's lease rule closes.
        self.assertEqual(got['declared_reruns'], {'harness': 9, 'product': 0}, got)
        self.assertTrue(any('V2 declared reruns: 9 refusal(s)' in r and 'delete v29 invoke seq 498868: live until +4.2 s' in r
                            for r in reasons), reasons)

    def test_red_the_table_without_rerun_codes_keeps_4fs_nine_fails(self):
        table = real_table()
        for row in table['rows'] if isinstance(table, dict) else table:
            row.pop('rerun_codes', None)
        got, _ = v2(records(DELETES), table)
        self.assertEqual(got['row_fail_count'], 9, got['row_fails'])
        self.assertEqual(sorted(int(x.split('invoke seq ')[1].split(')')[0]) for x in got['row_fails']), list(REFUSED))

    def test_red_a_refusal_with_no_ok_rerun_stays_a_fail(self):
        # Drop v29's final ok (invoke 498891 and its completion): its refused
        # attempt has no ok on the same request id after it.
        recs = [r for r in records(DELETES) if r.get('seq') != 498891 and r.get('of') != 498891]
        got, _ = v2(recs)
        self.assertEqual(got['row_fail_count'], 1, got['row_fails'])
        self.assertIn('invoke seq 498868', got['row_fails'][0])
        self.assertIn('no ok on the same request id after it', got['row_fails'][0])
        self.assertEqual(got['declared_reruns'], {'harness': 8, 'product': 0}, got)

    def test_red_a_refusal_past_its_own_live_until_is_a_product_finding(self):
        # v29's refusal names a "live until" 4.2 s after its invoke; moved 60 s
        # earlier it lies before the invoke: refused past its own barrier.
        recs = records(DELETES)
        for r in recs:
            if r.get('of') == 498868:
                r['result']['detail'] = r['result']['detail'].replace('live until 2026-12-11T11:19:50.989395096Z',
                                                                      'live until 2026-12-11T11:18:50.989395096Z')
        got, _ = v2(recs)
        self.assertEqual(got['row_fail_count'], 1, got['row_fails'])
        self.assertIn('a product finding', got['row_fails'][0])
        self.assertEqual(got['declared_reruns'], {'harness': 8, 'product': 1}, got)

    def test_red_a_live_until_equal_to_the_invoke_is_a_product_finding(self):
        # The boundary: "live until" exactly at the invoke's wall time (from
        # the same anchor the verdict uses) is not after it.
        recs = records(DELETES)
        d = tempfile.mkdtemp(prefix='soakv-reruns-')
        try:
            hist = os.path.join(d, 'history.jsonl')
            with open(hist, 'w', encoding='utf-8') as fh:
                for r in recs:
                    fh.write(json.dumps(r) + '\n')
            rd = sv.read(hist)
        finally:
            shutil.rmtree(d)
        sent = sv.wall_at(rd, rd.v2_invokes[498868][0])
        secs, ns = divmod(sent, sv.S)
        at = datetime.datetime.fromtimestamp(secs, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S') + '.%09dZ' % ns
        for r in recs:
            if r.get('of') == 498868:
                r['result']['detail'] = r['result']['detail'].replace('2026-12-11T11:19:50.989395096Z', at)
        got, _ = v2(recs)
        self.assertEqual(got['row_fail_count'], 1, got['row_fails'])
        self.assertIn('a product finding', got['row_fails'][0])
        self.assertEqual(got['declared_reruns'], {'harness': 8, 'product': 1}, got)

    def test_red_a_refusal_whose_live_until_is_not_recorded_stays_a_fail(self):
        recs = records(DELETES)
        for r in recs:
            if r.get('of') == 498868:
                r['result']['detail'] = 'not_admitted: workspace delete refused'
        got, _ = v2(recs)
        self.assertEqual(got['row_fail_count'], 1, got['row_fails'])
        self.assertIn('is not recorded', got['row_fails'][0])


class StartupWaitAcrossRestartsTest(unittest.TestCase):
    def test_4f_v19_busy_delete_across_a_holder_restart_settles_inside(self):
        got, _ = v2(records(V19))
        self.assertEqual(got['row_unknowns'], [], got)
        self.assertEqual(got['rows']['unknown'], 0, got['rows'])
        self.assertEqual(got['busy_startup_wait_restarts'], 1, got)

    def test_red_without_the_runner_kill_records_4fs_611_s_stays_unknown(self):
        recs = [r for r in records(V19) if r.get('seq') not in V19_KILLS + V19_RESTARTS
                and r.get('of') not in V19_KILLS + V19_RESTARTS]
        got, _ = v2(recs)
        self.assertEqual(got['rows']['unknown'], 1, got['rows'])
        self.assertIn('settled 611 s after the first busy answer', got['row_unknowns'][0])

    def test_red_a_kill_with_no_restart_before_the_observation_is_not_spanned(self):
        recs = [r for r in records(V19) if r.get('seq') != 400803 and r.get('of') != 400803]
        got, _ = v2(recs)
        self.assertEqual(got['rows']['unknown'], 1, got['rows'])

    def test_the_third_restart_inside_one_snapshot_delete_is_judged_by_the_busy_bound(self):
        # One snapshot delete answered busy across n runner kills and restarts
        # of v01's holder, each new holder in its own startup wait. At most
        # STARTUP_RESTARTS_MAX (2) such answers are exempt; the third is
        # judged by the ordinary rule (here never cleared: UNKNOWN).
        def holder(pid):
            return {'process_id': pid, 'passes_ok': 0, 'head_writes': {'list-advance': 0}}

        stats = {'CutsOK': 0, 'CutsNoop': 0, 'CutsFailed': 0, 'DirtyChunks': 1}

        def run(n, dirty_after=1):
            r = Run()
            with open(REAL_TABLE, encoding='utf-8') as fh:
                r.table = fh.read()
            for rec in r.recs:
                if rec.get('verb') == 'write':
                    if rec.get('kind') == 'invoke':
                        rec['args']['expect_row'] = 'write.attached'
                    rec['volume'] = 'other'
            at = 1793
            for k in range(n):
                r.obs('observe', at, {'snapshots': ['v01-s13'], 'holder': holder('h%d' % k), 'chunk_stats': dict(stats)},
                      volume='v01')
                r.op('snapshot_delete', 'v01', {'name': 'v01-s13', 'via': 'holder'}, 'unknown', {'code': 'layout_busy'},
                     at + 1, dt=30, opname='SnapshotRemoval.DeleteSnap', row='snapdel.free')
                r.runner_op('Env.Kill', 'kill', {'pid': 1, 'process': 'blockvolume:1', 'signal': 'KILL', 'volume': 'v01'},
                            at + 32, at + 32.01)
                r.runner_op('Env.Restart', 'restart', {'process': 'blockvolume:1', 'volume': 'v01'}, at + 33, at + 35)
                at += 40
            r.obs('observe', at, {'snapshots': ['v01-s13'], 'holder': holder('h%d' % n),
                                  'chunk_stats': dict(stats, DirtyChunks=dirty_after)}, volume='v01')
            return r.judge()['conditions']['V2']

        got = run(2)
        self.assertEqual((got['busy_startup_wait'], got['busy_startup_wait_restarts']), (2, 2), got)
        self.assertEqual(got['row_unknowns'], [], got)
        # Red control: a new holder with no dirty chunks is not in a startup
        # wait (nothing holds its maintenance pass).
        got = run(1, dirty_after=0)
        self.assertEqual(got['busy_startup_wait_restarts'], 0, got)
        got = run(3)
        self.assertEqual((got['busy_startup_wait'], got['busy_startup_wait_restarts']), (2, 2), got)
        self.assertEqual(got['rows']['unknown'], 1, got['rows'])
        self.assertIn('never cleared', got['row_unknowns'][0])


if __name__ == '__main__':
    unittest.main()
