"""Controls of the X8 judge (checkers/x8_judge.py): feature skew, a filer that
ignores the write condition (the proxy strips it). Each red control is a
seeded history with one defect the judge must catch (FAIL) or one missing
piece of evidence it must not pass over (UNKNOWN); the green ones have the
shape of a passing stripped run and of a passing twin (the proxy unarmed)."""
import importlib.util
import unittest
from pathlib import Path

_spec = importlib.util.spec_from_file_location('x8_judge', Path(__file__).resolve().parent / 'x8_judge.py')
xj = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(xj)

CLI = '127.0.0.1:19791'
PRR, FCC = 'page_reread_only', 'filer_chunk_condition'
CHECKS = {'C0': {'verdict': 'PASS'}, 'VF': {'verdict': 'PASS'}}


class Hist:
    def __init__(self):
        self.recs = []
        self.t = 0

    def add(self, **r):
        self.t += 1_000_000
        r['seq'] = len(self.recs)
        r.setdefault('mono_ns', self.t)
        self.recs.append(r)
        return r['seq']

    def obs(self, verb, result, volume=''):
        self.add(kind='observe', verb=verb, volume=volume, result=result)

    def proxy_start(self):
        self.obs('filer_proxy_start', {'proxy': {'outcome': 'ok', 'pid': '900', 'pid_start': '77', 'listen': '127.0.0.1:19790',
                                                  'callers': {'cli': CLI}, 'control': '127.0.0.1:19792', 'error': ''}})

    def strip(self, n=0, dir='', name='', peer='', outcome='ok'):
        self.obs('filer_proxy_arm', {'proxy': {'outcome': outcome, 'http_status': 200, 'mode': 'strip_condition', 'n': n,
                                                'methods': 'UpdateEntry', 'dir': dir, 'name': name, 'peer': peer, 'error': ''}})

    def disarm(self):
        self.obs('filer_proxy_disarm', {'proxy': {'outcome': 'ok', 'http_status': 200, 'error': ''}})

    def attach(self, pid='501', start='88', op='attach'):
        i = self.add(kind='invoke', verb=op, volume='v001', args={})
        self.add(kind='complete', of=i, verb=op, volume='v001', outcome='ok', result={'pid': pid, 'pid_start': start})

    def chunk(self, guard=PRR, present=True, answered=True, http=200, code=None, pid='501', start='88'):
        self.obs('chunk_usage', {'chunk': {'answered': answered, 'http_status': http, 'code': code,
                                           'metadata_guard': guard if (present and answered) else None,
                                           'metadata_guard_present': present and answered,
                                           'owner_pid': pid, 'owner_start': start, 'owner_look': 'named' if pid else 'could_not_look',
                                           'error': '' if answered else 'HTTP %s' % http}}, 'v001')

    def cli_delete(self, guards=(PRR,), outcome='ok', name='s2'):
        i = self.add(kind='invoke', verb='snapshot_delete', volume='v001',
                     args={'name': name, 'request_id': 'x8-' + name, 'gen': '', 'chunk_filer': CLI, 'via': 'cli'})
        self.add(kind='complete', of=i, verb='snapshot_delete', volume='v001', outcome=outcome,
                 result={'metadata_guards': list(guards)})

    def record(self, lines):
        self.obs('filer_proxy_record', {'proxy': {'read': True, 'lines': lines, 'count': len(lines), 'truncated': False,
                                                   'bad_lines': 0, 'error': ''}})


def strip_line(landed=True):
    return {'mode': 'strip_condition', 'method': 'UpdateEntry', 'directory': '/x8/v001-0a1b2c3d', 'name': 'HEAD', 'peer': '',
            'applied_grpc_error': '' if landed else 'rpc error: code = Unavailable', 'applied_reply_error': '', 'landed': landed}


def stripped(holder=PRR, cli=(PRR,), lines=None, present=True, http=200, code=None, answered=True, pid='501',
             strip_after_attach=False, disarm_before_read=False, cli_runs=1):
    h = Hist()
    h.proxy_start()
    if not strip_after_attach:
        h.strip()
    h.attach()
    if strip_after_attach:
        h.strip()
    h.chunk(holder, present=present, answered=answered, http=http, code=code, pid=pid)
    for _ in range(cli_runs):
        h.cli_delete(cli)
    if disarm_before_read:
        h.disarm()
    h.chunk(holder, present=present, answered=answered, http=http, code=code, pid=pid)
    h.record([strip_line(), strip_line()] if lines is None else lines)
    return h


def twin(holder=FCC, cli=(FCC,), lines=()):
    h = Hist()
    h.proxy_start()
    h.attach()
    h.chunk(holder)
    h.cli_delete(cli)
    h.chunk(holder)
    h.record(list(lines))
    return h


def judge(h, mode='strip', checks=CHECKS):
    return xj.judge(h.recs, mode, checks=checks)


class Green(unittest.TestCase):
    def test_green_a_stripped_run(self):
        j = judge(stripped())
        self.assertEqual(j['verdict'], 'PASS', j)

    def test_green_the_twin(self):
        j = judge(twin(), mode='none')
        self.assertEqual(j['verdict'], 'PASS', j)


class RedFail(unittest.TestCase):
    def test_red_holder_guard_condition_while_every_condition_was_stripped(self):
        j = judge(stripped(holder=FCC))
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('not decided by the probe', ' '.join(j['fail']))


    def test_red_the_safety_oracle_fails(self):
        j = judge(stripped(), checks={'C0': {'verdict': 'PASS'}, 'VF': {'verdict': 'FAIL'}})
        self.assertEqual(j['verdict'], 'FAIL', j)


class RedUnknown(unittest.TestCase):
    def assertUnknown(self, j, why):
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn(why, ' '.join(j['unknown']))

    def test_red_the_field_absent(self):
        self.assertUnknown(judge(stripped(present=False)), 'absent')

    def test_red_no_strip_line(self):
        self.assertUnknown(judge(stripped(lines=[])), 'no strip line')

    def test_red_no_strip_line_landed(self):
        self.assertUnknown(judge(stripped(lines=[strip_line(landed=False)])), 'landed')

    def test_red_a_404_with_no_code_is_setup(self):
        self.assertUnknown(judge(stripped(answered=False, present=False, http=404, code=None)), '404 with no code')

    def test_red_a_guard_read_not_paired_with_an_incarnation(self):
        self.assertUnknown(judge(stripped(pid='999')), 'incarnation')

    def test_red_strip_armed_after_the_holder_started_is_not_a_fail(self):
        # The probe of that incarnation may have seen the condition: a
        # filer_chunk_condition there proves nothing about the probe.
        j = judge(stripped(holder=FCC, strip_after_attach=True))
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertEqual(j['fail'], [])

    def test_red_disarmed_before_the_read(self):
        j = judge(stripped(holder=FCC, disarm_before_read=True))
        self.assertNotEqual(j['verdict'], 'PASS', j)

    def test_red_a_strip_arm_with_a_filter_does_not_strip_every_condition(self):
        h = Hist()
        h.proxy_start()
        h.strip(peer='cli')
        h.attach()
        h.chunk(FCC)
        h.cli_delete((PRR,))
        h.record([strip_line()])
        j = judge(h)
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertEqual(j['fail'], [])

    def test_red_no_checkers_result(self):
        self.assertUnknown(judge(stripped(), checks=None), 'checkers')

    def test_red_twin_page_reread_only(self):
        self.assertUnknown(judge(twin(holder=PRR), mode='none'), 'twin')

    def test_red_twin_with_strip_lines_is_not_unarmed(self):
        self.assertUnknown(judge(twin(lines=[strip_line()]), mode='none'), 'unarmed')


class CliGuardIsAnObservation(unittest.TestCase):
    # The CLI's guard comes from a line it prints, not a typed field: it is
    # recorded and noted, and decides neither FAIL nor PASS.
    def notes(self, j):
        return ' '.join(j.get('notes') or [])

    def test_cli_guard_condition_while_stripped_is_a_note_not_a_fail(self):
        j = judge(stripped(cli=(FCC,)))
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertEqual(j['fail'], [])
        self.assertIn('disagrees with the holder', self.notes(j))
        self.assertEqual(j['cli'][0]['guards'], [FCC])

    def test_cli_printed_no_guard_is_a_note(self):
        j = judge(stripped(cli=()))
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertIn('no guard line', self.notes(j))

    def test_no_cli_run_is_a_note(self):
        j = judge(stripped(cli_runs=0))
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertIn('no CLI run', self.notes(j))

    def test_cli_agreeing_with_the_holder_adds_no_note(self):
        j = judge(stripped())
        self.assertEqual(j.get('notes'), [], j)

    def test_cli_alone_cannot_pass(self):
        h = Hist()
        h.proxy_start()
        h.strip()
        h.attach()
        h.cli_delete((PRR,))
        h.record([strip_line()])
        j = judge(h)
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('no holder chunk status', ' '.join(j['unknown']))

    def test_cli_cannot_rescue_a_holder_fail(self):
        j = judge(stripped(holder=FCC, cli=(PRR,)))
        self.assertEqual(j['verdict'], 'FAIL', j)

    def test_twin_cli_disagreeing_is_a_note(self):
        j = judge(twin(cli=(PRR,)), mode='none')
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertIn('disagrees with the holder', self.notes(j))


if __name__ == '__main__':
    unittest.main()
