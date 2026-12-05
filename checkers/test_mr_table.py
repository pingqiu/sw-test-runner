"""Controls of the master-restart scale table (scenarios/v3block/mr-table.py):
it reads the history alone; the stop's invoke is t = 0; each holder's fence
and return are the await record's change and back, as seconds after the
stop; a value the history lacks reads "not reported", never 0."""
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

    def ready(self, vol, t, ready, reason=''):
        return self.add(kind='observe', verb='ready', volume=vol, from_mono_ns=t - S // 10, mono_ns=t,
                        result={'status': {'answered': True, 'ready': ready, 'not_ready_reason': reason}})

    def await_(self, vol, res):
        self.add(kind='observe', verb='await', volume=vol, mono_ns=0,
                 result=dict({'observe': 'v3_op_ready', 'field': 'status.ready'}, **res))


def ref(h, seq):
    r = h.recs[seq]
    return {'seq': seq, 'from_mono_ns': r['from_mono_ns'], 'mono_ns': r['mono_ns']}


class Table(unittest.TestCase):
    def test_fence_and_return_in_seconds_after_the_stop(self):
        h = Hist()
        h.op('kill', 100 * S, 101 * S, 'ok')
        h.op('restart', 101 * S, 137 * S, 'ok')
        a = h.ready('v001', 124 * S, True)
        b = h.ready('v001', 125 * S, False, 'lease_not_held')
        c = h.ready('v001', 140 * S, False, 'lease_not_held')
        d = h.ready('v001', 141 * S, True)
        h.await_('v001', {'outcome': 'ok', 'from': 'true', 'to': 'false', 'tries': 25,
                          'change': {'first': ref(h, b), 'last_before': ref(h, a)},
                          'back': {'outcome': 'ok', 'first': ref(h, d), 'last_before': ref(h, c), 'within_seconds': 150}})
        t = mt.table(h.recs)
        self.assertEqual(t['restart']['answered_s'], 37.0)
        v = t['volumes'][0]
        self.assertEqual((v['fenced'], v['fence_s_lo'], v['fence_s_hi'], v['not_ready_reason']), ('yes', 23.9, 25.0, 'lease_not_held'))
        self.assertEqual((v['back'], v['back_s_lo'], v['back_s_hi']), ('yes', 39.9, 41.0))
        self.assertIn('| v001 | yes | (23.9, 25.0] | lease_not_held | yes | (39.9, 41.0] |', mt.markdown(t))

    def test_red_no_fence_is_no_and_says_why(self):
        h = Hist()
        h.op('kill', 100 * S, 101 * S, 'ok')
        h.op('restart', 101 * S, 102 * S, 'ok')
        h.await_('v002', {'outcome': 'unknown', 'from': 'true', 'tries': 150, 'why': 'status.ready stayed true for 2m30s'})
        v = mt.table(h.recs)['volumes'][0]
        self.assertEqual((v['fenced'], v['back']), ('no', mt.NR))
        self.assertNotIn('fence_s_hi', v)
        self.assertIn('stayed true', v['why'])

    def test_red_not_back_within_the_bound(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        a = h.ready('v003', 20 * S, True)
        b = h.ready('v003', 21 * S, False, 'lease_not_held')
        h.await_('v003', {'outcome': 'ok', 'from': 'true', 'to': 'false',
                          'change': {'first': ref(h, b), 'last_before': ref(h, a)},
                          'back': {'outcome': 'unknown', 'last_before': ref(h, b), 'within_seconds': 150, 'why': 'did not come back'}})
        t = mt.table(h.recs)
        self.assertEqual(t['volumes'][0]['back'], 'no within 150 s')
        # No restart record: not reported, never 0.
        self.assertEqual((t['restart']['outcome'], t['restart']['answered_s']), (mt.NR, mt.NR))

    def test_red_a_restart_that_did_not_answer_has_no_answer_time(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        h.op('restart', S, 181 * S, 'unknown', {'detail': 'the master does not answer within 3m0s'})
        t = mt.table(h.recs)
        self.assertEqual((t['restart']['outcome'], t['restart']['answered_s']), ('unknown', mt.NR))
        self.assertIn('does not answer', t['restart']['detail'])


    def test_a_holder_that_stopped_answering_is_not_answering_with_its_exit(self):
        h = Hist()
        h.op('kill', 100 * S, 101 * S, 'ok')
        a = h.ready('v004', 114 * S, True)
        b = h.add(kind='observe', verb='ready', volume='v004', from_mono_ns=115 * S, mono_ns=116 * S,
                  result={'status': {'answered': False, 'ready': False, 'not_ready_reason': None, 'error': 'Connection refused'}})
        h.add(kind='observe', verb='unit_restart', mono_ns=131 * S,
              result={'volume': 'v004', 'exit_status': 75, 'exited_ms_before': 15500, 'restart_sec': 5})
        h.await_('v004', {'outcome': 'ok', 'from': 'true', 'to': 'false',
                          'change': {'first': ref(h, b), 'last_before': ref(h, a)}})
        v = mt.table(h.recs)['volumes'][0]
        self.assertEqual(v['reason'], 'not answering; exited status 75 by about 15.5 s after the stop (unit_restart seq 4)')
        self.assertIn('| v004 | yes | (13.9, 16.0] | not answering; exited status 75', mt.markdown(mt.table(h.recs)))

    def test_red_not_answering_without_an_exit_record_says_so_alone(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        a = h.ready('v005', 10 * S, True)
        b = h.add(kind='observe', verb='ready', volume='v005', from_mono_ns=11 * S, mono_ns=12 * S,
                  result={'status': {'answered': False, 'ready': False, 'not_ready_reason': None}})
        # A unit_restart of another volume, and one of v005 BEFORE the fence: neither is its exit.
        h.add(kind='observe', verb='unit_restart', mono_ns=13 * S, result={'volume': 'v006', 'exit_status': 75, 'exited_ms_before': 100})
        h.await_('v005', {'outcome': 'ok', 'from': 'true', 'to': 'false',
                          'change': {'first': ref(h, b), 'last_before': ref(h, a)}})
        self.assertEqual(mt.table(h.recs)['volumes'][0]['reason'], 'not answering')

    def test_a_holder_that_answers_not_ready_gives_its_reason(self):
        h = Hist()
        h.op('kill', 0, S, 'ok')
        a = h.ready('v006', 10 * S, True)
        b = h.ready('v006', 12 * S, False, 'lease_not_held')
        h.await_('v006', {'outcome': 'ok', 'from': 'true', 'to': 'false',
                          'change': {'first': ref(h, b), 'last_before': ref(h, a)}})
        self.assertEqual(mt.table(h.recs)['volumes'][0]['reason'], 'lease_not_held')

if __name__ == '__main__':
    unittest.main()
