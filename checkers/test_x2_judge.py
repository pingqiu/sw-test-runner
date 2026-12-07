"""Controls of the X2 judge (checkers/x2_judge.py): a mutation lands after its
caller's deadline. Each red control is a seeded history with one defect the
judge must catch (FAIL) or one missing piece of evidence it must not pass
over (UNKNOWN); the green ones have the shape of a passing armed run and of a
passing twin (the proxy unarmed)."""
import importlib.util
import unittest
from pathlib import Path

_spec = importlib.util.spec_from_file_location('x2_judge', Path(__file__).resolve().parent / 'x2_judge.py')
xj = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(xj)

CLI = '127.0.0.1:19691'
HEAD_DIR = '/x2/v001-0a1b2c3d'
GOOD = ['filer_chunk_condition']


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
        self.obs('filer_proxy_start', {'proxy': {'outcome': 'ok', 'pid': '900', 'pid_start': '77', 'listen': '127.0.0.1:19690',
                                                  'callers': {'cli': CLI}, 'control': '127.0.0.1:19692', 'error': ''}})

    def arm(self, mode='hold', n=1, dir=HEAD_DIR, name='HEAD', peer='cli', outcome='ok'):
        self.obs('filer_proxy_arm', {'proxy': {'outcome': outcome, 'http_status': 200, 'mode': mode, 'n': n,
                                                'methods': 'UpdateEntry', 'dir': dir, 'name': name, 'peer': peer, 'error': ''}})

    def record(self, lines):
        self.obs('filer_proxy_record', {'proxy': {'read': True, 'lines': lines, 'count': len(lines), 'truncated': False,
                                                   'bad_lines': 0, 'error': ''}})

    def head(self, snaps, gens=None, error=None):
        res = {'snapshots': sorted(snaps), 'head_diag': {'snapshots': {s: {'Gen': (gens or {}).get(s, 5)} for s in snaps}}}
        if error:
            res = {'head': 'unreadable', 'snapshots_error': error}
        self.obs('observe', res, 'v001')

    def chunk(self, guard='filer_chunk_condition', present=True, answered=True, http=200, code=None):
        self.obs('chunk_usage', {'chunk': {'answered': answered, 'http_status': http, 'code': code,
                                           'metadata_guard': guard if present else None, 'metadata_guard_present': present,
                                           'owner_pid': '501', 'owner_start': '88', 'owner_look': 'named', 'error': ''}}, 'v001')

    def delete(self, outcome, code='', guards=GOOD, rid='x2-r1', gen=5, name='s1'):
        i = self.add(kind='invoke', verb='snapshot_delete', volume='v001',
                     args={'name': name, 'request_id': rid, 'gen': gen, 'chunk_filer': CLI, 'via': 'cli'})
        res = {'metadata_guards': list(guards)}
        if code:
            res['code'] = code
            res['detail'] = code + ': m'
        self.add(kind='complete', of=i, verb='snapshot_delete', volume='v001', outcome=outcome, result=res)


def hold_line(landed=True, dir=HEAD_DIR, name='HEAD', peer='cli', held=True):
    return {'mode': 'hold', 'method': 'UpdateEntry', 'directory': dir, 'name': name, 'peer': peer, 'held': held,
            'applied_grpc_error': '', 'applied_reply_error': '' if landed else 'refused', 'landed': landed}


CHECKS = {'C0': {'verdict': 'PASS'}, 'VF': {'verdict': 'PASS'}}


def armed(first=('unknown', 'outcome_unknown'), settle=('s2',), after=('s2',), repeat=('ok', ''), lines=None,
          first_guards=GOOD, repeat_guards=GOOD, holder='filer_chunk_condition', holder_present=True, settle_error=None,
          repeat_rid='x2-r1', repeat_gen=5, arm=True):
    """An armed run: setup s1 and s2, the hold armed on v001's HEAD for the CLI
    caller, the first delete, the settle read, the holder's guard, the repeat,
    the read after it and the proxy's record."""
    h = Hist()
    h.proxy_start()
    h.head(['s1', 's2'])
    h.chunk()
    if arm:
        h.arm()
    h.delete(first[0], first[1], first_guards)
    h.head(list(settle), error=settle_error)
    h.chunk(holder, present=holder_present)
    h.delete(repeat[0], repeat[1], repeat_guards, rid=repeat_rid, gen=repeat_gen)
    h.head(list(after))
    h.record([hold_line()] if lines is None else lines)
    return h


def twin(first=('ok', ''), after=('s2',)):
    h = Hist()
    h.proxy_start()
    h.head(['s1', 's2'])
    h.chunk()
    h.delete(first[0], first[1])
    h.head(['s2'])
    h.chunk()
    h.delete('ok', '')
    h.head(list(after))
    h.record([])
    return h


def judge(h, mode='hold', checks=CHECKS):
    return xj.judge(h.recs, mode, checks=checks)


class Green(unittest.TestCase):
    def test_green_an_armed_run(self):
        j = judge(armed())
        self.assertEqual(j['verdict'], 'PASS', j)

    def test_green_the_held_write_not_yet_applied_then_the_repeat(self):
        # The settle read still lists s1 (its delete intent pending); the
        # repeat finishes it.
        j = judge(armed(settle=('s1', 's2')))
        self.assertEqual(j['verdict'], 'PASS', j)

    def test_green_a_repeat_answering_already_gone(self):
        j = judge(armed(repeat=('unknown', 'snapshot_not_found')))
        self.assertEqual(j['verdict'], 'PASS', j)

    def test_green_a_raw_deadline_and_no_progress_are_the_unknown_class(self):
        for code in ('deadline_exceeded', 'no_progress'):
            j = judge(armed(first=('unknown', code)))
            self.assertEqual(j['verdict'], 'PASS', (code, j))

    def test_green_the_twin(self):
        j = judge(twin(), mode='none')
        self.assertEqual(j['verdict'], 'PASS', j)


class RedFail(unittest.TestCase):
    def test_red_first_answer_ok_while_the_held_write_applied(self):
        j = judge(armed(first=('ok', '')))
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('held', ' '.join(j['fail']))

    def test_red_first_answer_refused_while_the_held_write_applied(self):
        j = judge(armed(first=('refused', 'conflict')))
        self.assertEqual(j['verdict'], 'FAIL', j)

    def test_red_the_repeat_removed_s2(self):
        j = judge(armed(after=()))
        self.assertEqual(j['verdict'], 'FAIL', j)
        self.assertIn('s2', ' '.join(j['fail']))

    def test_red_the_twin_repeat_removed_s2(self):
        j = judge(twin(after=()), mode='none')
        self.assertEqual(j['verdict'], 'FAIL', j)

    def test_red_the_safety_oracle_fails(self):
        j = judge(armed(), checks={'C0': {'verdict': 'FAIL'}, 'VF': {'verdict': 'PASS'}})
        self.assertEqual(j['verdict'], 'FAIL', j)


class RedUnknown(unittest.TestCase):
    def assertUnknown(self, j, why):
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn(why, ' '.join(j['unknown']))

    def test_red_no_hold_line_on_the_head_path(self):
        self.assertUnknown(judge(armed(lines=[hold_line(dir='/x2/v002-99999999')])), 'no hold line')

    def test_red_no_hold_line_for_the_cli_caller(self):
        self.assertUnknown(judge(armed(lines=[hold_line(peer='')])), 'no hold line')

    def test_red_an_empty_record_is_not_a_landed_injection(self):
        self.assertUnknown(judge(armed(lines=[])), 'no hold line')

    def test_red_a_hold_forwarded_unheld_is_not_a_hold(self):
        self.assertUnknown(judge(armed(lines=[hold_line(held=False)])), 'no hold line')

    def test_red_the_settle_read_is_not_typed(self):
        self.assertUnknown(judge(armed(settle_error='chunk show: exit 1 code "unavailable"')), 'settle read')

    def test_red_holder_guard_page_reread_only(self):
        self.assertUnknown(judge(armed(holder='page_reread_only')), 'precondition')

    def test_red_holder_guard_absent(self):
        self.assertUnknown(judge(armed(holder_present=False)), 'precondition')

    def test_red_a_fresh_delete_is_not_the_repeat(self):
        self.assertUnknown(judge(armed(repeat_rid='x2-other')), 'repeat')
        self.assertUnknown(judge(armed(repeat_gen=6)), 'repeat')

    def test_red_the_held_write_did_not_land(self):
        j = judge(armed(first=('refused', 'conflict'), lines=[hold_line(landed=False)]))
        self.assertUnknown(j, 'did not land')

    def test_red_an_unknown_outside_the_class(self):
        self.assertUnknown(judge(armed(first=('unknown', 'internal'))), 'unknown class')

    def test_red_no_injection_armed(self):
        self.assertUnknown(judge(armed(arm=False)), 'arm')

    def test_red_no_checkers_result(self):
        self.assertUnknown(judge(armed(), checks=None), 'checkers')

    def test_red_twin_first_delete_not_ok(self):
        self.assertUnknown(judge(twin(first=('unknown', 'no_progress')), mode='none'), 'twin')

    def test_red_a_twin_with_a_hold_line_is_not_unarmed(self):
        h = twin()
        h.record([hold_line()])
        self.assertUnknown(judge(h, mode='none'), 'unarmed')


class CliGuardIsAnObservation(unittest.TestCase):
    # The CLI's guard comes from a line it prints, not a typed field: the
    # precondition is the holder's typed metadata_guard alone; the CLI's is
    # recorded, and one that disagrees is a note.
    def notes(self, j):
        return ' '.join(j.get('notes') or [])

    def test_cli_guard_page_reread_only_is_a_note(self):
        j = judge(armed(first_guards=['page_reread_only']))
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertIn('disagrees with the holder', self.notes(j))

    def test_repeat_guard_page_reread_only_is_a_note(self):
        j = judge(armed(repeat_guards=['page_reread_only']))
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertIn('disagrees with the holder', self.notes(j))

    def test_cli_printed_no_guard_is_a_note(self):
        j = judge(armed(first_guards=[]))
        self.assertEqual(j['verdict'], 'PASS', j)
        self.assertIn('no guard line', self.notes(j))

    def test_cli_guards_are_recorded(self):
        j = judge(armed())
        self.assertEqual(j.get('notes'), [], j)
        self.assertTrue(j.get('cli_guards'), j)

    def test_cli_guard_cannot_stand_in_for_the_holder(self):
        j = judge(armed(holder_present=False))
        self.assertEqual(j['verdict'], 'UNKNOWN', j)
        self.assertIn('precondition', ' '.join(j['unknown']))


if __name__ == '__main__':
    unittest.main()
