"""Controls of the master-restart scale table (scenarios/v3block/mr-table.py):
it reads the history alone; the stop's invoke is t = 0. Per holder it reports
what was OBSERVED (readiness lost, kept, or no evidence; at the change, the
holder answering not ready or not answering) apart from what is PROVEN (a
fence only from the holder's own answer naming its lease: lease_not_held);
an exit is bound to an unavailable read only by the holder's identity and
episode; a value the history lacks reads "not reported", never 0."""
import importlib.util
import unittest
from pathlib import Path

TABLE = Path(__file__).resolve().parent.parent / 'scenarios' / 'v3block' / 'mr-table.py'
_spec = importlib.util.spec_from_file_location('mr_table', TABLE)
mt = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(mt)

S = 1_000_000_000


class Hist:
    def __init__(self):
        self.recs = []

    def add(self, **r):
        r['seq'] = len(self.recs)
        self.recs.append(r)
        return r['seq']

    def op(self, verb, t0, t1, outcome, result=None):
        i = self.add(kind='invoke', verb=verb, args={'process': 'blockmaster'}, mono_ns=t0)
        self.add(kind='complete', of=i, verb=verb, outcome=outcome, mono_ns=t1, result=result or {})

    def ready(self, vol, t, ready, reason='', pid='17195', start='57922'):
        return self.add(kind='observe', verb='ready', volume=vol, from_mono_ns=t - S // 10, mono_ns=t,
                        result={'status': {'answered': True, 'ready': ready, 'volume_id': vol, 'not_ready_reason': reason,
                                           'owner_pid': pid, 'owner_start': start, 'error': ''}})

    def gone(self, vol, t, error='URLError: Connection refused'):
        return self.add(kind='observe', verb='ready', volume=vol, from_mono_ns=t - S // 10, mono_ns=t,
                        result={'status': {'answered': False, 'ready': False, 'volume_id': None, 'not_ready_reason': None,
                                           'owner_pid': None, 'owner_start': None, 'error': error}})

    def exit(self, vol, t, pid='17195', start='57922', status=75, ago_ms=15500):
        return self.add(kind='observe', verb='unit_restart', mono_ns=t,
                        result={'volume': vol, 'exit_status': status, 'exited_ms_before': ago_ms, 'restart_sec': 5,
                                'old_pid': pid, 'old_start': start, 'new_pid': '58874', 'new_start': '65609'})

    def await_(self, vol, res):
        self.add(kind='observe', verb='await', volume=vol, mono_ns=0,
                 result=dict({'observe': 'v3_op_ready', 'field': 'status.ready'}, **res))


def ref(h, seq):
    r = h.recs[seq]
    return {'seq': seq, 'from_mono_ns': r['from_mono_ns'], 'mono_ns': r['mono_ns']}


def lost(h, vol, a, b, back=None):
    res = {'outcome': 'ok', 'from': 'true', 'to': 'false', 'tries': 20, 'readable': 20,
           'change': {'first': ref(h, b), 'last_before': ref(h, a)}}
    if back is not None:
        res['back'] = back
    h.await_(vol, res)


class Table(unittest.TestCase):
    def test_lost_readiness_and_return_in_seconds_after_the_stop(self):
        h = Hist()
        h.op('kill', 100 * S, 101 * S, 'ok')
        h.op('restart', 101 * S, 137 * S, 'ok')
        a = h.ready('v001', 124 * S, True)
        b = h.ready('v001', 125 * S, False, 'lease_not_held')
        c = h.ready('v001', 140 * S, False, 'lease_not_held')
        d = h.ready('v001', 141 * S, True)
        lost(h, 'v001', a, b, {'outcome': 'ok', 'first': ref(h, d), 'last_before': ref(h, c), 'within_seconds': 150})
        t = mt.table(h.recs)
        self.assertEqual(t['restart']['answered_s'], 37.0)
        v = t['volumes'][0]
        self.assertEqual((v['readiness'], v['lost_s_lo'], v['lost_s_hi']), ('lost', 23.9, 25.0))
        self.assertEqual(v['at_change'], 'answered not ready: lease_not_held')
        self.assertEqual(v['fence'], 'proven: lease_not_held')
        self.assertEqual((v['back'], v['back_s_lo'], v['back_s_hi']), ('yes', 39.9, 41.0))
        self.assertIn('| v001 | lost (23.9, 25.0] | answered not ready: lease_not_held | proven: lease_not_held |', mt.markdown(t))

    def test_red_one_failed_request_while_serving_is_lost_readiness_not_a_fence(self):
        # One request failed; the same holder (same pid and start) answered ready right after.
        h = Hist()
        h.op('kill', 0, S, 'ok')
        a = h.ready('v002', 10 * S, True)
        b = h.gone('v002', 11 * S, 'TimeoutError: timed out')
        c = h.ready('v002', 12 * S, True)
        lost(h, 'v002', a, b, {'outcome': 'ok', 'first': ref(h, c), 'last_before': ref(h, b), 'within_seconds': 150})
        v = mt.table(h.recs)['volumes'][0]
        self.assertEqual(v['readiness'], 'lost')
        self.assertEqual(v['at_change'], 'not answering: TimeoutError: timed out')
        self.assertEqual(v['fence'], 'not proven')
        self.assertEqual(v['exit'], 'unbound')

    def test_red_all_polls_unreadable_is_no_evidence(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.await_('v003', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 0,
                          'why': 'no try read status.ready within 2m30s'})
        v = mt.table(h.recs)['volumes'][0]
        self.assertEqual((v['readiness'], v['fence']), ('no evidence', 'not proven'))
        self.assertNotIn('lost_s_hi', v)

    def test_kept_readiness_is_not_no_evidence(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.await_('v004', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 150, 'ambiguous': 0, 'coverage': 'complete',
                          'termination': 'elapsed', 'why': 'status.ready stayed true for 2m30s'})
        v = mt.table(h.recs)['volumes'][0]
        self.assertEqual((v['readiness'], v['fence'], v['back']), ('kept', 'not proven', mt.NR))

    def test_a_holder_that_stopped_answering_binds_its_own_exit_as_a_shared_status(self):
        h = Hist()
        h.op('kill', 100 * S, 101 * S, 'ok')
        a = h.ready('v005', 114 * S, True)
        b = h.gone('v005', 116 * S)
        e = h.exit('v005', 131 * S)
        lost(h, 'v005', a, b)
        v = mt.table(h.recs)['volumes'][0]
        self.assertEqual(v['at_change'], 'not answering: URLError: Connection refused')
        self.assertEqual(v['fence'], 'not proven')
        self.assertEqual(v['exit'], 'pid 17195 exited status 75 by about 15.5 s after the stop (unit_restart seq %d; '
                                    'a status several exits share: not a proven cause)' % e)

    def test_red_recover_then_a_later_exit_is_not_bound(self):
        # Unavailable at 11 s, the same holder answered ready at 12 s, and exited much later.
        h = Hist()
        h.op('kill', 0, S, 'ok')
        a = h.ready('v006', 10 * S, True)
        b = h.gone('v006', 11 * S)
        h.ready('v006', 12 * S, True)
        h.exit('v006', 90 * S, ago_ms=1000)
        lost(h, 'v006', a, b)
        self.assertEqual(mt.table(h.recs)['volumes'][0]['exit'], 'unbound')

    def test_red_an_exit_of_another_holder_is_not_bound(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        a = h.ready('v007', 10 * S, True)
        b = h.gone('v007', 11 * S)
        h.exit('v007', 20 * S, pid='99999', start='1')
        lost(h, 'v007', a, b)
        self.assertEqual(mt.table(h.recs)['volumes'][0]['exit'], 'unbound')

    def test_red_a_restart_that_did_not_answer_has_no_answer_time(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.op('restart', S, 181 * S, 'unknown', {'detail': 'the master does not answer within 3m0s'})
        t = mt.table(h.recs)
        self.assertEqual((t['restart']['outcome'], t['restart']['answered_s']), ('unknown', mt.NR))
        self.assertIn('does not answer', t['restart']['detail'])

    def test_not_back_within_the_bound(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        a = h.ready('v008', 20 * S, True)
        b = h.gone('v008', 21 * S)
        lost(h, 'v008', a, b, {'outcome': 'unknown', 'last_before': ref(h, b), 'within_seconds': 150, 'coverage': 'complete',
                               'termination': 'elapsed', 'tries': 140, 'readable': 140, 'ambiguous': 0,
                               'why': 'status.ready did not come back to true within 2m30s of the move'})
        t = mt.table(h.recs)
        self.assertEqual(t['volumes'][0]['back'], 'no within 150 s')
        self.assertEqual((t['restart']['outcome'], t['restart']['answered_s']), (mt.NR, mt.NR))


    def test_red_a_relaunched_holder_waiting_for_its_lease_proves_no_fence(self):
        # The old holder stopped answering; a new process (another pid) answered lease_not_held.
        h = Hist()
        h.op('kill', 0, S, 'ok')
        a = h.ready('v009', 10 * S, True)
        b = h.gone('v009', 11 * S)
        h.ready('v009', 30 * S, False, 'lease_not_held', pid='58874', start='65609')
        lost(h, 'v009', a, b)
        self.assertEqual(mt.table(h.recs)['volumes'][0]['fence'], 'not proven')

    def test_red_readable_tries_that_did_not_cover_the_window_are_sampled_only(self):
        # One readable true, then the step cancelled: not kept.
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.await_('v010', {'outcome': 'unknown', 'from': 'true', 'tries': 1, 'readable': 1, 'coverage': 'partial',
                          'termination': 'cancelled', 'why': 'sampled only: 1 of 1 tries read status.ready'})
        v = mt.table(h.recs)['volumes'][0]
        self.assertEqual(v['readiness'], 'kept (1/1 readable)')
        self.assertIn('kept (1/1 readable)', mt.markdown(mt.table(h.recs)))
        self.assertEqual(mt.table(h.recs)['totals']['kept'], 0)
        # A record without coverage (an older await) is not a whole window either.
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.await_('v011', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 150, 'why': 'stayed'})
        self.assertEqual(mt.table(h.recs)['volumes'][0]['readiness'], 'kept (150/150 readable)')

    def test_red_a_return_wait_that_did_not_cover_its_window_is_unknown(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        a = h.ready('v012', 20 * S, True)
        b = h.gone('v012', 21 * S)
        lost(h, 'v012', a, b, {'outcome': 'unknown', 'last_before': ref(h, b), 'within_seconds': 150, 'coverage': 'partial',
                               'termination': 'cancelled', 'why': 'sampled only: 1 of 1 return tries read status.ready'})
        back = mt.table(h.recs)['volumes'][0]['back']
        self.assertTrue(back.startswith('unknown'), back)
        self.assertNotIn('no within', back)

    def test_red_two_readable_of_150_tries_is_not_kept(self):
        # From true, 2 readable of 150 tries: never kept, whatever the
        # record's coverage says, and out of the no-fence total.
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.await_('v013', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 2, 'ambiguous': 0,
                          'coverage': 'complete', 'termination': 'elapsed', 'why': 'status.ready stayed true for 2m30s'})
        h.await_('v014', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 150, 'ambiguous': 0,
                          'coverage': 'complete', 'termination': 'elapsed', 'why': 'status.ready stayed true for 2m30s'})
        h.await_('v015', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 150, 'ambiguous': 1,
                          'coverage': 'complete', 'termination': 'elapsed', 'why': 'status.ready stayed true for 2m30s'})
        t = mt.table(h.recs)
        rows = {v['volume']: v['readiness'] for v in t['volumes']}
        self.assertEqual(rows, {'v013': 'kept (2/150 readable)', 'v014': 'kept', 'v015': 'kept (150/150 readable)'})
        self.assertEqual(t['totals']['kept'], 1)
        self.assertIn('no lost readiness over a covered window (kept): 1 of 3', mt.markdown(t))

    def test_two_readable_of_150_with_partial_coverage_is_out_of_the_kept_total(self):
        # From true, 2 readable of 150 tries, coverage partial: the row shows
        # its counts and stays out of the kept (no-fence) total.
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.await_('v016', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 2, 'ambiguous': 0, 'unreadable': 148,
                          'coverage': 'partial', 'termination': 'elapsed',
                          'why': 'sampled only: 2 of 150 tries read status.ready (true; 148 unreadable, 0 ambiguous)'})
        t = mt.table(h.recs)
        self.assertEqual(t['volumes'][0]['readiness'], 'kept (2/150 readable)')
        self.assertEqual((t['totals']['kept'], t['totals']['kept_sampled']), (0, 1))
        md = mt.markdown(t)
        self.assertIn('no lost readiness over a covered window (kept): 0 of 1;', md)
        self.assertIn('kept but sampled (n/m readable, not counted as kept): 1;', md)
        self.assertIn('| v016 | kept (2/150 readable) (sampled: 2 of 150 tries readable', md)

    def test_red_a_contradictory_return_record_is_unknown_not_no_within(self):
        # coverage complete beside a cancelled wait, readable < tries, an
        # ambiguous try, or no counts at all: never "no within W".
        base = {'outcome': 'unknown', 'within_seconds': 150, 'coverage': 'complete', 'termination': 'elapsed',
                'tries': 140, 'readable': 140, 'ambiguous': 0, 'why': 'status.ready did not come back to true within 2m30s of the move'}
        for name, over in (('cancelled', {'termination': 'cancelled'}), ('readable below tries', {'readable': 139}),
                           ('ambiguous', {'ambiguous': 1}), ('no counts', {'tries': None, 'readable': None, 'ambiguous': None})):
            with self.subTest(name):
                h = Hist()
                h.op('kill', 0, S, 'ok')
                a = h.ready('v017', 20 * S, True)
                b = h.gone('v017', 21 * S)
                back = dict(base, last_before=ref(h, b), **over)
                back = {k: v for k, v in back.items() if v is not None}
                lost(h, 'v017', a, b, back)
                t = mt.table(h.recs)
                row = t['volumes'][0]['back']
                self.assertTrue(row.startswith('unknown'), row)
                md = mt.markdown(t)
                self.assertNotIn('no within', md)
                self.assertNotIn('did not come back', md)

    def test_red_a_downgraded_row_never_repeats_a_whole_window_claim(self):
        # The producer's "stayed ..." is not the table's fact once the row is
        # downgraded: the rendered row says what was sampled instead.
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.await_('v018', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 2, 'ambiguous': 0,
                          'coverage': 'complete', 'termination': 'elapsed', 'why': 'status.ready stayed true for 2m30s'})
        # an older record: no coverage, no counts
        h.await_('v019', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'why': 'status.ready stayed true for 2m30s'})
        h.await_('v020', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 150, 'why': 'status.ready stayed true for 2m30s'})
        md = mt.markdown(mt.table(h.recs))
        rows = [l for l in md.splitlines() if l.startswith('| v0')]
        self.assertEqual(len(rows), 3)
        for r in rows:
            self.assertNotIn('stayed', r)
        self.assertIn('| v018 | kept (2/150 readable) (sampled: 2 of 150 tries readable', md)
        self.assertIn('| v019 | no evidence (the await records no readable count: no whole-window answer)', md)
        self.assertIn('| v020 | kept (150/150 readable) (the await records no coverage: no whole-window answer)', md)

    def test_a_kept_row_keeps_its_whole_window_why(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.await_('v021', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 150, 'ambiguous': 0,
                          'coverage': 'complete', 'termination': 'elapsed', 'why': 'status.ready stayed true for 2m30s'})
        self.assertIn('| v021 | kept (status.ready stayed true for 2m30s) |', mt.markdown(mt.table(h.recs)))

    def test_red_a_zero_readable_row_never_repeats_a_whole_window_claim(self):
        # No try read the field, yet the producer said "stayed": the rendered
        # row says what was sampled in the table's words, the producer's
        # words kept apart.
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.await_('v022', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'readable': 0, 'ambiguous': 0,
                          'coverage': 'none', 'termination': 'elapsed', 'why': 'status.ready stayed true for 2m30s'})
        t = mt.table(h.recs)
        v = t['volumes'][0]
        self.assertEqual(v['readiness'], 'no evidence')
        self.assertEqual(v['producer_why'], 'status.ready stayed true for 2m30s')
        row = [l for l in mt.markdown(t).splitlines() if l.startswith('| v022 |')][0]
        self.assertNotIn('stayed', row)
        self.assertIn('| v022 | no evidence (sampled: 0 of 150 tries readable', row)

if __name__ == '__main__':
    unittest.main()
