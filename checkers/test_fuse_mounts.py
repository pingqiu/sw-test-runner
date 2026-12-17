"""fuse_mounts.py under FUSE-JUDGE r0: for every row a planted fault (FAIL),
its control (PASS) and a history with a needed record missing or a
precondition not met (UNKNOWN); the reader's refusals; rule 4's fault
windows."""
import json
import os
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import fuse_mounts as fm  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
L = 4096


def whole(tag, ln=L):
    return {'segments': [[0, ln, tag]]}


class H:
    """A history builder. Records are one millisecond apart; wait() moves
    the recorder's clock on."""

    def __init__(self):
        self.recs, self.t, self.last_handle = [], 0, 1000

    def hid(self):
        self.last_handle += 1
        return self.last_handle

    def _add(self, r):
        self.t += 1000000
        r['seq'] = len(self.recs) + 1
        r['mono_ns'] = self.t
        self.recs.append(r)
        return r['seq']

    def wait(self, s):
        self.t += int(s * 1e9)

    def inv(self, client, verb, **args):
        r = {'kind': 'invoke', 'op': 'o%d' % (len(self.recs) + 1), 'verb': verb, 'args': args}
        if client:
            r['client'] = client
        return self._add(r)

    def done(self, of, outcome='ok', **result):
        if outcome == 'fail':
            result.setdefault('err', 'EIO')
        return self._add({'kind': 'complete', 'of': of, 'outcome': outcome, 'result': result})

    def op(self, client, verb, outcome='ok', result=None, **args):
        s = self.inv(client, verb, **args)
        self.done(s, outcome, **(result or {}))
        return s

    def mount(self, c, flags=(), ttl=60):
        return self.op(c, 'mount', flags=list(flags), weed_commit='e9261c42cc7a', cache_meta_ttl_sec=ttl, host='h-' + c)

    def open(self, c, path, handle, creat=False, outcome='ok', err=None):
        flags = ['wr', 'creat'] if creat else ['wr']
        if outcome == 'fail':
            return self.op(c, 'open', 'fail', {'err': err or 'ENOENT'}, path=path, flags=flags)
        return self.op(c, 'open', result={'handle': handle}, path=path, flags=flags)

    def write(self, c, handle, tag, off=0, ln=L, outcome='ok'):
        return self.op(c, 'write', outcome, handle=handle, tag=tag, off=off, len=ln)

    def read(self, c, handle, res=None, outcome='ok'):
        return self.op(c, 'read', outcome, res if outcome == 'ok' else None, handle=handle, off=0, len=L)

    def close(self, c, handle, outcome='ok', err=None):
        return self.op(c, 'close', outcome, {'err': err} if err else None, handle=handle)

    def get(self, path, tag=None, res=None, err=None):
        if err:
            return self.op(None, 'filer_get', 'fail', {'err': err}, path=path)
        return self.op(None, 'filer_get', result=res or whole(tag), path=path)

    def lookup(self, path):
        return self.op(None, 'filer_lookup', result={'size': L, 'mode': 0o644}, path=path)

    def lines(self, end=True, row=None, planned=None):
        recs = list(self.recs)
        if row is not None:   # the recorder writes it first; the reader takes it anywhere
            recs.append({'kind': 'row', 'seq': len(recs) + 1, 'mono_ns': self.t, 'row': row, 'cases_planned': planned})
        if end:
            recs.append({'kind': 'end', 'seq': len(recs) + 1, 'mono_ns': self.t + 1000000})
        return [json.dumps(r) for r in recs]

    def check(self, row, planned=1):
        """planned=None: no row record at all."""
        return fm.check(self.lines(row=None if planned is None else row, planned=planned), [row])[row]


class Case(unittest.TestCase):
    def verdict(self, h, row, want, has=None, planned=1):
        v = h.check(row, planned)
        self.assertEqual(v['verdict'], want, v)
        if has:
            self.assertTrue(any(has in f for f in v['findings']), (has, v))
        return v


# ---- rule 3a: cases and cases_planned; the mount record's commit (FUSE-JUDGE r1) ----
class Cases(Case):
    def test_control_as_many_cases_as_planned(self):
        self.assertEqual(self.verdict(fc1_case(), 'FC1', 'PASS')['cases'], 1)

    def test_no_cases_planned_is_unknown(self):
        self.verdict(fc1_case(), 'FC1', 'UNKNOWN', 'no cases_planned', planned=None)

    def test_fewer_cases_than_planned_is_unknown(self):
        self.verdict(fc1_case(), 'FC1', 'UNKNOWN', '1 of 2 planned cases', planned=2)

    def test_a_fail_with_fewer_cases_than_planned_stays_a_fail(self):
        # rule 3a as made exact: a short row cannot PASS, but a red does not turn grey because a case is missing
        v = self.verdict(fc1_case(seen=whole('B:1')), 'FC1', 'FAIL', 'the filer then answered short B:1', planned=2)
        self.assertIn('FC1: 1 of 2 planned cases', v['findings'])
        self.verdict(fc1_case(seen=whole('B:1')), 'FC1', 'FAIL', 'no cases_planned', planned=None)

    def test_a_fail_with_a_version_string_for_its_commit_is_unknown(self):
        h = fc1_case(seen=whole('B:1'))
        h.recs[0]['args']['weed_commit'] = '30GB 4.57'
        self.verdict(h, 'FC1', 'UNKNOWN', 'not a commit hash')

    def test_a_pair_missing_the_precondition_is_not_counted(self):
        v = self.verdict(fc2_case(setup=True), 'FC2', 'UNKNOWN', '1 of 2 planned cases', planned=2)
        self.assertEqual(v['cases'], 1)

    def test_a_recorded_row_needs_no_plan(self):
        h = H()
        h.mount('A')
        self.verdict(h, 'FC4', 'RECORDED', planned=None)

    def test_a_version_string_is_no_commit(self):
        h = fc1_case()
        h.recs[0]['args']['weed_commit'] = '30GB 4.57'
        self.verdict(h, 'FC1', 'UNKNOWN', 'not a commit hash')

    def test_a_row_record_needs_a_count(self):
        h = fc1_case()
        lines = h.lines(row='FC1', planned='five')
        self.assertIn('unreadable', fm.check(lines, ['FC1'])['FC1']['findings'][0])


# ---- FC-1 ----
def fc1_case(flags=(), seen=None, err=None, get=True, between=None, write_pending=False, creat=True,
             before_close=None, writes=(('A:2', 0),)):
    h = H()
    h.mount('A', flags)
    h.mount('B')
    h.open('A', '/m/f', 1, creat=creat)
    for t, off in writes[:-1]:
        h.write('A', 1, t, off=off)
    if before_close:
        before_close(h)
    if write_pending:
        h.inv('A', 'write', handle=1, tag='A:2', off=0, len=L)
    else:
        h.write('A', 1, writes[-1][0], off=writes[-1][1])
    h.close('A', 1)
    if between:
        between(h)
    if get:
        h.get('/m/f', res=seen or whole('A:2'), err=err)
    return h


class FC1(Case):
    def test_control_the_filer_holds_the_closed_write(self):
        self.verdict(fc1_case(), 'FC1', 'PASS')

    def test_planted_an_older_write(self):
        self.verdict(fc1_case(seen=whole('A:1')), 'FC1', 'FAIL', 'A:1')

    def test_planted_short(self):
        self.verdict(fc1_case(seen={'segments': [[0, 1024, 'A:2']]}), 'FC1', 'FAIL', 'short A:2')

    def test_planted_zeros_after_the_data(self):
        self.verdict(fc1_case(seen={'segments': [[0, 1024, 'A:2'], [1024, 3072, 'zeros']]}), 'FC1', 'FAIL', 'zeros')

    def test_planted_not_found(self):
        self.verdict(fc1_case(err='ENOENT'), 'FC1', 'FAIL', 'not found')

    def test_missing_filer_read(self):
        self.verdict(fc1_case(get=False), 'FC1', 'UNKNOWN', 'no answered filer_get')

    def test_pending_write(self):
        self.verdict(fc1_case(write_pending=True), 'FC1', 'UNKNOWN', 'not acknowledged')

    def test_an_append_or_two_tags_or_no_create_is_not_fc1s(self):
        for kw in ({'writes': (('A:2', 4096),)}, {'writes': (('A:1', 0), ('A:2', 0))}, {'creat': False}):
            self.verdict(fc1_case(**kw), 'FC1', 'UNKNOWN', 'not exercised')

    def test_another_clients_unlink_while_A_has_it_open(self):
        self.verdict(fc1_case(err='ENOENT', before_close=lambda h: h.op('B', 'unlink', path='/m/f')),
                     'FC1', 'UNKNOWN', 'between the open and the filer read')

    def test_another_handles_close_or_fsync_between(self):
        def other(verb):
            def f(h):
                h.open('A', '/m/f', 5)
                h.write('A', 5, 'A:9')
                h.op('A', verb, handle=5)
            return f
        for verb in ('close', 'fsync'):
            self.verdict(fc1_case(seen=whole('A:9'), between=other(verb)), 'FC1', 'UNKNOWN', 'another handle closed or synced')

    def test_writeback_cache_is_not_fc1s(self):
        self.verdict(fc1_case(flags=['writebackCache']), 'FC1', 'UNKNOWN', 'not exercised')

    def test_another_clients_unlink_between(self):
        self.verdict(fc1_case(err='ENOENT', between=lambda h: h.op('B', 'unlink', path='/m/f')),
                     'FC1', 'UNKNOWN', 'removed or renamed')

    def test_a_filer_error_other_than_enoent_is_unknown(self):
        self.verdict(fc1_case(err='EIO'), 'FC1', 'UNKNOWN', 'no answered filer_get')

    def test_another_clients_rename_onto_the_path(self):
        self.verdict(fc1_case(seen=whole('B:9'), between=lambda h: h.op('B', 'rename', path='/m/other', to='/m/f')),
                     'FC1', 'UNKNOWN', 'removed or renamed')

    def test_a_failed_uncut_leaves_the_window_open(self):
        def cut_failed_uncut(h):
            h.op('A', 'cut')
            h.op('A', 'uncut', 'fail')
        h = H()
        h.mount('A')
        cut_failed_uncut(h)
        h.open('A', '/m/f', 1, creat=True)
        h.write('A', 1, 'A:1')
        h.close('A', 1)
        h.get('/m/f', 'A:1')
        self.verdict(h, 'FC1', 'UNKNOWN', 'undeclared')
        h.op('A', 'uncut')                       # a later ok uncut ends the window
        h.open('A', '/m/f2', 2, creat=True)
        h.write('A', 2, 'A:2')
        h.close('A', 2)
        h.get('/m/f2', 'A:2')
        v = h.check('FC1')
        self.assertEqual(sum('undeclared' in f for f in v['findings']), 1, v)

    def test_a_cut_of_A_is_undeclared(self):
        self.verdict(fc1_case(between=lambda h: (h.op('A', 'cut'), h.op('A', 'uncut'))), 'FC1', 'UNKNOWN', 'undeclared')

    def test_a_filer_read_overlapping_the_close_does_not_count(self):
        h = H()
        h.mount('A')
        h.open('A', '/m/f', 1, creat=True)
        h.write('A', 1, 'A:1')
        c = h.inv('A', 'close', handle=1)
        h.get('/m/f', err='ENOENT')     # overlaps the close: no order
        h.done(c)
        h.get('/m/f', 'A:1')
        self.verdict(h, 'FC1', 'PASS')

    def test_a_filer_read_invoked_just_before_the_close_completes_is_not_after_it(self):
        h = H()
        h.mount('A')
        h.open('A', '/m/f', 1, creat=True)
        h.write('A', 1, 'A:1')
        c = h.inv('A', 'close', handle=1)
        g = h.inv(None, 'filer_get', path='/m/f')
        h.done(c)                        # the close completes 1 ms after the read was invoked
        h.done(g, 'fail', err='ENOENT')
        self.verdict(h, 'FC1', 'UNKNOWN', 'no answered filer_get')


# ---- FC-2 ----
def fc2_case(a='ok', b='fail', final='A:1', flags=(), exists=True, late_open=False, between=None, b_close_pending=False,
             setup=False):
    h = H()
    h.mount('A', flags)
    h.mount('B', flags)
    if setup:  # as the recorder does: A creates the file through a handle closed before the pair opens
        h.open('A', '/m/g', 9, creat=True)
        h.write('A', 9, 'A:0')
        h.close('A', 9)
    if exists:
        h.lookup('/m/g')
    h.open('A', '/m/g', 1)
    if late_open:
        ob = h.inv('B', 'open', path='/m/g', flags=['wr'])
    else:
        h.open('B', '/m/g', 2)
        h.write('B', 2, 'B:1')
    h.write('A', 1, 'A:1')
    h.close('A', 1, a, 'EIO' if a == 'fail' else None)
    if late_open:
        h.done(ob, handle=2)
        h.write('B', 2, 'B:1')
    if between:
        between(h)
    if b_close_pending:
        h.inv('B', 'close', handle=2)
    else:
        h.close('B', 2, b, 'ESTALE' if b == 'fail' else None)
    h.get('/m/g', res=final if isinstance(final, dict) else whole(final))
    return h


class FC2(Case):
    def test_control_one_close_failed_the_others_whole(self):
        v = self.verdict(fc2_case(), 'FC2', 'PASS')
        self.assertTrue(any('close failed with ESTALE' in f for f in v['findings']), v)

    def test_planted_both_ok(self):
        self.verdict(fc2_case(b='ok'), 'FC2', 'FAIL', '2 of the two closes ok')

    def test_planted_both_failed(self):
        self.verdict(fc2_case(a='fail'), 'FC2', 'FAIL', '0 of the two closes ok')

    def test_planted_the_failed_closers_tag(self):
        self.verdict(fc2_case(final='B:1'), 'FC2', 'FAIL', 'want the whole of A:1')

    def test_planted_mixed(self):
        self.verdict(fc2_case(final={'segments': [[0, 2048, 'A:1'], [2048, 2048, 'B:1']]}), 'FC2', 'FAIL', 'segments')

    def test_filer_eio_is_unknown(self):
        h = fc2_case()
        h.recs[-2]['outcome'] = 'fail'
        h.recs[-1].update(outcome='fail', result={'err': 'EIO'})
        self.verdict(h, 'FC2', 'UNKNOWN', 'no answered filer_get')

    def test_dlm_is_not_fc2s(self):
        self.verdict(fc2_case(flags=['dlm']), 'FC2', 'UNKNOWN', 'not exercised')

    def test_file_not_shown_to_exist(self):
        self.verdict(fc2_case(exists=False), 'FC2', 'UNKNOWN', 'not shown to exist')

    def test_an_open_not_before_both_closes(self):
        self.verdict(fc2_case(late_open=True), 'FC2', 'UNKNOWN', 'not before both closes')

    def test_a_pending_close(self):
        self.verdict(fc2_case(b_close_pending=True), 'FC2', 'UNKNOWN', 'pending')

    def test_a_handle_closed_before_the_other_opens_is_not_a_case(self):
        # Rehearsal r0: the setup handle that created the file was paired
        # with B's handle and its missing precondition made the row UNKNOWN.
        v = self.verdict(fc2_case(setup=True), 'FC2', 'PASS')
        self.assertFalse(any('not shown to exist' in f for f in v['findings']), v)

    def test_a_kill_of_A_is_undeclared(self):
        self.verdict(fc2_case(between=lambda h: h.op('A', 'kill')), 'FC2', 'UNKNOWN', 'undeclared')


# ---- FC-3 ----
def fc3_rep(h, i, b_opens, ttl_wait=0, after_listdir=None, mk_enoent=None):
    """b_opens: 'ok', 'enoent' or 'old' for each of B's opens after A's
    close. mk_enoent: A makes the directory first, and B's listdir fails
    that many times with ENOENT (or with each errno of a list), 0.1 s
    apart, before it lists."""
    d, path = '/m/d%d' % i, '/m/d%d/n' % i
    if mk_enoent is not None:
        h.op('A', 'mkdir', path=d, mode=0o755)
        for err in (['ENOENT'] * mk_enoent if isinstance(mk_enoent, int) else mk_enoent):
            h.op('B', 'listdir', 'fail', {'err': err}, path=d)
            h.wait(0.1)
    h.op('B', 'listdir', result={'names': []}, path=d)
    if after_listdir:
        after_listdir(h)
    h.wait(ttl_wait)
    h.open('A', path, 100 * i, creat=True)
    h.write('A', 100 * i, 'A:%d' % i)
    h.close('A', 100 * i)
    for j, k in enumerate(b_opens):
        h.wait(0.05)
        if k == 'enoent':
            h.open('B', path, None, outcome='fail', err='ENOENT')
            continue
        hd = 100 * i + 1 + j
        h.open('B', path, hd)
        h.read('B', hd, whole('A:%d' % i) if k == 'ok' else {'segments': [[0, 0, 'zeros']]})
        h.close('B', hd)


def fc3_case(reps, ttl_wait=0, delayed=(['ok'],), delay_from=None):
    """reps: the plain arm; delayed: the delayed arm's repetitions, under
    one sub_delay window of B (opened before the first of them, or by
    delay_from(h) inside it)."""
    h = H()
    h.mount('A')
    h.mount('B', ttl=60)
    for i, opens in enumerate(reps, 1):
        fc3_rep(h, i, opens, ttl_wait)
    if delayed:
        if not delay_from:
            h.op('B', 'sub_delay', delay_ms=200)
        for i, opens in enumerate(delayed, 501):
            fc3_rep(h, i, opens, ttl_wait, delay_from if i == 501 else None)
        h.op('B', 'sub_restore')
    return h


class FC3(Case):
    def test_mkdir_never_listed_gives_no_number(self):
        h = H()
        h.mount('A')
        h.mount('B')
        h.op('A', 'mkdir', path='/m/d', mode=0o755)
        h.op('B', 'listdir', 'fail', {'err': 'ENOENT'}, path='/m/d')
        h.op('B', 'listdir', path='/m/x', result={'names': []})
        hist = fm.History(*fm.read_history(h.lines()))
        self.assertIsNone(fm.mkdir_to_listed(hist, 'B', '/m/d', hist.ops[-1]))

    def test_mkdir_to_listed_recorded_per_arm(self):
        # FUSE-JUDGE r2: per arm, the time from A's mkdir to B's first ok listdir, and the ENOENT answers before it
        h = H()
        h.mount('A')
        h.mount('B', ttl=60)
        fc3_rep(h, 1, ['ok'], mk_enoent=1)
        fc3_rep(h, 2, ['ok'], mk_enoent=['ENOENT', 'EIO', 'ENOENT'])   # an EIO is not counted
        h.op('B', 'sub_delay', delay_ms=200)
        fc3_rep(h, 501, ['ok'], mk_enoent=3)
        h.op('B', 'sub_restore')
        fc3_rep(h, 3, ['ok'])                     # no mkdir in the history: nothing recorded for it
        v = h.check('FC3')
        p, d = v['by_arm']['plain']['numbers'], v['by_arm']['delayed']['numbers']
        self.assertEqual((p['listdir_not_found'], d['listdir_not_found']), (3, 3))
        self.assertEqual([round(x) for x in p['mkdir_to_listed_ms']], [104, 308])
        self.assertEqual([round(x) for x in d['mkdir_to_listed_ms']], [308])
        self.assertEqual(v['verdict'], 'PASS')

    def test_control_every_open_good(self):
        self.verdict(fc3_case([['ok', 'ok']]), 'FC3', 'PASS')

    def test_planted_not_found_after_the_close(self):
        v = self.verdict(fc3_case([['enoent', 'ok']]), 'FC3', 'FAIL', 'not found')
        self.assertEqual(v['by_arm']['plain']['numbers']['not_found'], 1)

    def test_planted_old_content(self):
        v = self.verdict(fc3_case([['old', 'ok']]), 'FC3', 'FAIL', 'zeros')
        self.assertEqual(v['by_arm']['plain']['numbers']['other_content'], 1)

    def test_directory_not_cached_within_the_ttl(self):
        self.verdict(fc3_case([['enoent', 'ok']], ttl_wait=61, delayed=()), 'FC3', 'UNKNOWN', 'not exercised')

    def test_an_open_without_its_read(self):
        h = fc3_case([['ok']], delayed=())
        h.open('B', '/m/d1/n', 99)
        self.verdict(h, 'FC3', 'UNKNOWN', 'no answered read')

    def test_distribution_over_30_repetitions(self):
        v = self.verdict(fc3_case([['enoent', 'ok']] * 30), 'FC3', 'FAIL')
        n = v['by_arm']['plain']['numbers']
        self.assertEqual((n['repetitions'], n['not_found']), (30, 30))
        self.assertEqual(n['delay_ms_p50'], n['delay_ms_max'])
        self.assertTrue(100 <= n['delay_ms_p50'] < 110, n)

    def test_fewer_than_30_gives_no_distribution(self):
        v = self.verdict(fc3_case([['ok']] * 29), 'FC3', 'PASS')
        self.assertNotIn('delay_ms_p50', v['by_arm']['plain']['numbers'])
        self.assertTrue(any('at least 30' in f for f in v['findings']))

    def test_arms_are_judged_apart(self):
        v = self.verdict(fc3_case([['ok']], delayed=[['enoent', 'ok']]), 'FC3', 'FAIL', 'FC3 delayed /m/d501/n')
        self.assertEqual({a: x['verdict'] for a, x in v['by_arm'].items()}, {'plain': 'PASS', 'delayed': 'FAIL'})
        self.assertEqual(v['by_arm']['delayed']['numbers']['not_found'], 1)
        self.assertEqual(v['cases'], 2)

    def test_the_plain_arm_alone_is_unknown(self):
        v = self.verdict(fc3_case([['ok']], delayed=()), 'FC3', 'UNKNOWN', 'FC3 delayed not exercised')
        self.assertEqual(v['by_arm']['plain']['verdict'], 'PASS')

    def test_a_delay_begun_after_the_listdir_is_undeclared(self):
        v = self.verdict(fc3_case([['ok']], delay_from=lambda h: h.op('B', 'sub_delay', delay_ms=200)), 'FC3', 'UNKNOWN')
        self.assertTrue(any('undeclared' in f for f in v['by_arm']['plain']['findings']), v)

    def test_a_restored_delay_ends_its_window(self):
        def earlier(h):
            h.op('A', 'sub_delay', delay_ms=200)
            h.op('A', 'sub_restore')
        h = H()
        h.mount('A')
        earlier(h)
        h.open('A', '/m/f', 1, creat=True)
        h.write('A', 1, 'A:2')
        h.close('A', 1)
        h.get('/m/f', 'A:2')
        self.verdict(h, 'FC1', 'PASS')

    def test_a_delay_is_an_undeclared_fault_for_another_row(self):
        self.verdict(fc1_case(between=lambda h: (h.op('A', 'sub_delay', delay_ms=200), h.op('A', 'sub_restore'))),
                     'FC1', 'UNKNOWN', 'undeclared')


# ---- FC-4 ----
class FC4(Case):
    def test_recorded_kinds(self):
        h = H()
        h.mount('A')
        h.mount('B')
        h.open('A', '/m/r', 1, creat=True)
        h.write('A', 1, 'A:1')
        h.close('A', 1)
        h.open('B', '/m/r', 2)
        h.open('A', '/m/r', 3)
        h.write('A', 3, 'A:2')
        h.close('A', 3)
        h.read('B', 2, whole('A:1'))
        h.read('B', 2, whole('A:2'))
        h.read('B', 2, {'segments': [[0, 2048, 'A:2'], [2048, 2048, 'A:1']]})
        h.read('B', 2, outcome='fail')
        v = h.check('FC4')
        self.assertEqual(v['verdict'], 'RECORDED', v)
        self.assertEqual(v['numbers'], {'old whole': 1, 'new whole': 1, 'mixed': 1, 'error': 1})

    def test_a_handle_opened_after_the_rewrite_is_not_counted(self):
        h = H()
        h.mount('A')
        h.mount('B')
        h.open('A', '/m/r', 1, creat=True)
        h.write('A', 1, 'A:1')
        h.close('A', 1)
        h.open('B', '/m/r', 2)
        h.read('B', 2, whole('A:1'))
        v = h.check('FC4')
        self.assertEqual(sum(v['numbers'].values()), 0, v)


# ---- FC-5 ----
def fc5_case(close='ok', exists=False, unlink_first=False, lookup=True, read=None, lookup_err=None):
    """A wrote A:1 and holds the handle; B unlinks; A may read through
    its handle (read: 'whole', 'other' or 'fail'); A closes; the filer
    is asked whether the name exists."""
    h = H()
    h.mount('A')
    h.mount('B')
    h.open('A', '/m/u', 1, creat=True)
    if unlink_first:
        h.op('B', 'unlink', path='/m/u')
    h.write('A', 1, 'A:1')
    if not unlink_first:
        h.op('B', 'unlink', path='/m/u')
    if read == 'fail':
        h.read('A', 1, outcome='fail')
    elif read:
        h.read('A', 1, whole('A:1') if read == 'whole' else {'segments': [[0, L, 'zeros']]})
    h.close('A', 1, close, 'ENOENT' if close == 'fail' else None)
    if lookup:
        if exists:
            h.lookup('/m/u')
        else:
            h.op(None, 'filer_lookup', 'fail', {'err': lookup_err or 'ENOENT'}, path='/m/u')
    return h


class FC5(Case):
    def test_control_the_name_stays_gone_whatever_the_close_said(self):
        self.verdict(fc5_case(), 'FC5', 'PASS')
        self.verdict(fc5_case(close='fail'), 'FC5', 'PASS')

    def test_planted_a_flush_recreated_the_name(self):
        self.verdict(fc5_case(exists=True), 'FC5', 'FAIL', 'exists again')

    def test_control_a_read_through_the_handle_returns_As_tag(self):
        self.verdict(fc5_case(read='whole'), 'FC5', 'PASS')

    def test_planted_the_read_through_the_handle_fails_or_differs(self):
        self.verdict(fc5_case(read='other'), 'FC5', 'FAIL', 'want the whole of A:1')
        self.verdict(fc5_case(read='fail'), 'FC5', 'FAIL', 'want the whole of A:1')

    def test_missing_or_failed_lookup(self):
        self.verdict(fc5_case(lookup=False), 'FC5', 'UNKNOWN', 'no answered filer_lookup')
        self.verdict(fc5_case(lookup_err='EIO'), 'FC5', 'UNKNOWN', 'no answered filer_lookup')

    def test_a_read_through_the_handle_pending_or_overlapping_the_close(self):
        h = H()
        h.mount('A')
        h.mount('B')
        h.open('A', '/m/u', 1, creat=True)
        h.write('A', 1, 'A:1')
        h.op('B', 'unlink', path='/m/u')
        rd = h.inv('A', 'read', handle=1, off=0, len=L)
        h.close('A', 1)
        h.op(None, 'filer_lookup', 'fail', {'err': 'ENOENT'}, path='/m/u')
        self.verdict(h, 'FC5', 'UNKNOWN', 'pending or not ordered')
        h.done(rd, segments=[[0, L, 'zeros']])      # answered after the close: still no order
        self.verdict(h, 'FC5', 'UNKNOWN', 'pending or not ordered')

    def test_unlink_before_the_write_is_not_fc5s(self):
        self.verdict(fc5_case(unlink_first=True), 'FC5', 'UNKNOWN', 'not exercised')


# ---- FC-6 ----
def fc6_case(flags=('writebackCache',), seen=None, kill_pending=False, extra=None):
    h = H()
    h.mount('A', flags)
    h.open('A', '/m/w', 1, creat=True)
    h.write('A', 1, 'A:1')
    h.close('A', 1)
    if extra:
        extra(h)
    if kill_pending:
        h.inv('A', 'kill')
    else:
        h.op('A', 'kill')
    h.get('/m/w', res=seen, err=None if seen else 'ENOENT')
    return h


class FC6(Case):
    def test_planted_lost_on_kill(self):
        v = self.verdict(fc6_case(extra=lambda h: h.wait(2)), 'FC6', 'FAIL', 'was killed')
        self.assertEqual({k: v['numbers'][k] for k in ('repetitions', 'lost')}, {'repetitions': 1, 'lost': 1})
        # the close's completion to the kill's invoke: 2 s and one record
        self.assertEqual(v['numbers']['close_to_kill_ms'], [['/m/w', 2001.0]])

    def test_control_the_named_kill_is_declared(self):
        self.verdict(fc6_case(seen=whole('A:1')), 'FC6', 'PASS')

    def test_kill_pending(self):
        self.verdict(fc6_case(kill_pending=True), 'FC6', 'UNKNOWN', 'kill pending')

    def test_no_writeback_is_not_fc6s(self):
        self.verdict(fc6_case(flags=()), 'FC6', 'UNKNOWN', 'not exercised')

    def test_another_fault_is_undeclared(self):
        self.verdict(fc6_case(seen=whole('A:1'), extra=lambda h: (h.op('A', 'cut'), h.op('A', 'uncut'))),
                     'FC6', 'UNKNOWN', 'undeclared')


# ---- FC-7 ----
def fc7_case(a='ok', b='fail', final='A:1', cut_s=16, flags=('dlm',), extra=None, get=True):
    h = H()
    h.mount('A', flags)
    h.mount('B', flags)
    h.open('A', '/m/l', 1)
    h.op('A', 'cut')
    h.wait(cut_s / 2)
    h.open('B', '/m/l', 2)
    h.wait(cut_s / 2)
    h.op('A', 'uncut')
    if extra:
        extra(h)
    h.write('A', 1, 'A:1')
    h.write('B', 2, 'B:1')
    h.close('A', 1, a, 'EIO' if a == 'fail' else None)
    h.close('B', 2, b, 'EIO' if b == 'fail' else None)
    if get:
        h.get('/m/l', res=whole(final))
    return h


class FC7(Case):
    def test_control_one_winner(self):
        self.verdict(fc7_case(), 'FC7', 'PASS')

    def test_control_B_wins(self):
        self.verdict(fc7_case(a='fail', b='ok', final='B:1'), 'FC7', 'PASS')

    def test_planted_both_ok(self):
        self.verdict(fc7_case(b='ok'), 'FC7', 'FAIL', '2 of the two closes ok')

    def test_planted_both_failed(self):
        self.verdict(fc7_case(a='fail'), 'FC7', 'FAIL', '0 of the two closes ok')

    def test_planted_the_failed_closers_tag(self):
        self.verdict(fc7_case(final='B:1'), 'FC7', 'FAIL', 'want the whole of A:1')

    def test_cut_too_short(self):
        self.verdict(fc7_case(cut_s=10), 'FC7', 'UNKNOWN', 'not exercised')

    def test_no_dlm(self):
        self.verdict(fc7_case(flags=()), 'FC7', 'UNKNOWN', 'not exercised')

    def test_missing_filer_read(self):
        self.verdict(fc7_case(get=False), 'FC7', 'UNKNOWN', 'no answered filer_get')

    def test_a_kill_of_B_is_undeclared(self):
        self.verdict(fc7_case(extra=lambda h: (h.op('B', 'kill'), h.mount('B', ['dlm']))), 'FC7', 'UNKNOWN', 'undeclared')


# ---- FC-8 ----
def fc8_case(sync='ok', cut_s=42, unlock=True, b_range=(0, 100), write=True, do_sync=None, during_cut=None,
             arm='leased', grant_s=18, b_after_s=5, b_lock='ok', before_lock=None):
    """FUSE-JUDGE r3: A locks; arm 'leased' waits 7 s before the cut,
    'fresh' cuts at once (A has held no lock before). B's blocking lock is
    invoked b_after_s into the cut and completes per b_lock: 'ok' at
    grant_s after the cut, 'fail', or 'pending' (never)."""
    h = H()
    h.mount('A', ['dlm'])
    h.mount('B', ['dlm'])
    if before_lock:
        before_lock(h)
    h.open('A', '/m/k', 1)
    h.op('A', 'lock', handle=1, range=[0, 100])
    if arm == 'leased':
        h.wait(7)
    elif not isinstance(arm, str):
        h.wait(arm)                                  # a gap given in seconds
    h.op('A', 'cut')
    h.wait(b_after_s)
    h.open('B', '/m/k', 2)
    lb = h.inv('B', 'lock', handle=2, range=list(b_range))
    if during_cut:
        during_cut(h)
    if b_lock == 'ok' and grant_s < cut_s:
        h.wait(grant_s - b_after_s)
        h.done(lb)
        h.wait(cut_s - grant_s)
    elif b_lock == 'fail':
        h.done(lb, 'fail', err='EINTR')
        h.wait(cut_s - b_after_s)
    else:
        h.wait(cut_s - b_after_s)
    h.op('A', 'uncut')
    if write:
        h.write('A', 1, 'A:1')
    if write if do_sync is None else do_sync:
        h.op('A', 'fsync', sync, {'err': 'EIO'} if sync == 'fail' else None, handle=1)
    if unlock:
        h.op('A', 'unlock', handle=1, range=[0, 100])
    if b_lock == 'ok' and grant_s >= cut_s:
        h.wait(grant_s - cut_s)
        h.done(lb)
    return h


def lock_and_release(gap_s):
    """A locks and unlocks another file, then waits gap_s before the case's lock."""
    def f(h):
        h.open('A', '/m/other', 9, creat=True)
        h.op('A', 'lock', handle=9, range=[0, 100])
        h.op('A', 'unlock', handle=9, range=[0, 100])
        h.close('A', 9)
        h.wait(gap_s)
    return f


class FC8(Case):
    def arm(self, h, arm):
        return h.check('FC8')['by_arm'][arm]

    def test_planted_A_never_told(self):
        v = self.verdict(fc8_case(), 'FC8', 'FAIL', 'was never told')
        self.assertEqual(v['by_arm']['leased']['numbers']['cut_to_grant_s'], [18.004])   # the builder's records are 1 ms apart
        self.assertEqual(v['by_arm']['fresh']['verdict'], 'UNKNOWN')

    def test_control_A_told_at_fsync(self):
        self.assertEqual(self.arm(fc8_case(sync='fail'), 'leased')['verdict'], 'PASS')

    def test_planted_8a_pending_is_a_fail_not_a_missing_case(self):
        # FUSE-JUDGE r3 8a with rule 2's exception: B's lock still pending when the uncut is invoked
        x = self.arm(fc8_case(arm='fresh', b_lock='pending', sync='fail'), 'fresh')
        self.assertEqual((x['verdict'], x['cases']), ('FAIL', 1), x)
        self.assertIn('is still pending: not released within 25 s', ' '.join(x['findings']))
        self.assertNotIn('never told', ' '.join(x['findings']))   # 8b is judged only when 8a holds

    def test_8a_granted_too_late_or_failed(self):
        x = self.arm(fc8_case(arm='fresh', grant_s=26), 'fresh')
        self.assertIn('was granted 26.0 s after the cut', ' '.join(x['findings']))
        self.assertEqual(x['numbers']['cut_to_grant_s'], [26.004])
        x = self.arm(fc8_case(arm='fresh', grant_s=50, sync='fail'), 'fresh')
        self.assertEqual(x['verdict'], 'FAIL', x)
        x = self.arm(fc8_case(arm='fresh', b_lock='fail', sync='fail'), 'fresh')
        self.assertIn('failed with EINTR', ' '.join(x['findings']))
        self.assertEqual(x['numbers']['cut_to_grant_s'], [None])

    def test_8a_released_at_25_s_passes(self):
        self.assertEqual(self.arm(fc8_case(arm='fresh', grant_s=24.9, sync='fail'), 'fresh')['verdict'], 'PASS')

    def test_the_arms(self):
        # leased: the cut at least 6 s after A's lock; fresh: within 1 s, and A held no lock in the 30 s before
        for gap, leased, fresh in ((7, 1, 0), (6.1, 1, 0), (5.5, 0, 0), (0, 0, 1), (0.5, 0, 1), (3, 0, 0), (1.5, 0, 0)):
            v = fc8_case(arm=gap if gap != 7 else 'leased', sync='fail').check('FC8')['by_arm']
            self.assertEqual((v['leased'].get('cases'), v['fresh'].get('cases')), (leased, fresh), gap)

    def test_fresh_needs_30_s_without_a_lock(self):
        v = fc8_case(arm='fresh', sync='fail', before_lock=lock_and_release(20)).check('FC8')['by_arm']['fresh']
        self.assertEqual((v['verdict'], v['cases']), ('UNKNOWN', 0), v)
        v = fc8_case(arm='fresh', sync='fail', before_lock=lock_and_release(31)).check('FC8')['by_arm']['fresh']
        self.assertEqual((v['verdict'], v['cases']), ('PASS', 1), v)

    def test_a_lock_never_released_before_is_not_fresh(self):
        def held(h):
            h.open('A', '/m/other', 9, creat=True)
            h.op('A', 'lock', handle=9, range=[0, 100])
            h.wait(40)
        v = fc8_case(arm='fresh', sync='fail', before_lock=held).check('FC8')['by_arm']['fresh']
        self.assertEqual(v['cases'], 0, v)

    def test_8a_judged_without_the_after_uncut_steps(self):
        # FUSE-JUDGE r3 R4: the after-uncut steps are 8b's precondition only
        for kw in ({'write': False}, {'unlock': False}, {'write': False, 'unlock': False}):
            x = self.arm(fc8_case(arm='fresh', b_lock='pending', **kw), 'fresh')
            self.assertEqual((x['verdict'], x['cases']), ('FAIL', 1), (kw, x))
        x = self.arm(fc8_case(unlock=False), 'leased')
        self.assertEqual((x['verdict'], x['cases']), ('UNKNOWN', 1), x)   # 8a held, 8b not judgeable

    def test_an_undeclared_fault_during_the_cut_leaves_8a_unjudged(self):
        def other_fault(h):
            h.op('B', 'sub_cut', mechanism='reset', length_s=1)
            h.op('B', 'sub_restore')
        x = self.arm(fc8_case(arm='fresh', b_lock='pending', during_cut=other_fault), 'fresh')
        self.assertEqual((x['verdict'], x['cases']), ('UNKNOWN', 0), x)
        self.assertIn('an undeclared fault overlaps the case', ' '.join(x['findings']))

    def test_an_earlier_trylock_counts_as_a_held_lock(self):
        def tried(h):
            h.open('A', '/m/other', 9, creat=True)
            h.op('A', 'trylock', handle=9, range=[0, 100])
            h.op('A', 'unlock', handle=9, range=[0, 100])
            h.wait(20)
        v = fc8_case(arm='fresh', sync='fail', before_lock=tried).check('FC8')['by_arm']['fresh']
        self.assertEqual(v['cases'], 0, v)

    def test_cut_shorter_than_40_s(self):
        self.verdict(fc8_case(cut_s=39), 'FC8', 'UNKNOWN', 'not exercised')

    def test_B_lock_later_than_10_s_into_the_cut(self):
        self.verdict(fc8_case(b_after_s=10.5), 'FC8', 'UNKNOWN', 'not exercised')

    def test_missing_unlock(self):
        self.verdict(fc8_case(unlock=False), 'FC8', 'UNKNOWN', 'did not write, sync and then unlock')

    def test_unlock_without_write_and_sync(self):
        self.verdict(fc8_case(write=False), 'FC8', 'UNKNOWN', 'did not write, sync and then unlock')

    def test_sync_without_write_or_write_without_sync(self):
        self.verdict(fc8_case(write=False, do_sync=True), 'FC8', 'UNKNOWN', 'did not write, sync and then unlock')
        self.verdict(fc8_case(do_sync=False), 'FC8', 'UNKNOWN', 'did not write, sync and then unlock')

    def test_an_operation_on_the_handle_during_the_cut(self):
        # a failure while the link is cut is the link's, not news of the lock: the precondition does not hold
        self.verdict(fc8_case(during_cut=lambda h: h.op('A', 'fsync', 'fail', {'err': 'EIO'}, handle=1)),
                     'FC8', 'UNKNOWN', 'between the cut and the uncut completion')

    def test_a_write_in_flight_across_the_cut(self):
        h = H()
        h.mount('A', ['dlm'])
        h.mount('B', ['dlm'])
        h.open('A', '/m/k', 1)
        h.op('A', 'lock', handle=1, range=[0, 100])
        h.wait(7)
        w = h.inv('A', 'write', handle=1, tag='A:0', off=0, len=L)
        h.op('A', 'cut')
        h.done(w)                                   # completes after the cut was invoked
        h.wait(5)
        h.open('B', '/m/k', 2)
        h.op('B', 'lock', handle=2, range=[0, 100])
        h.wait(37)
        h.op('A', 'uncut')
        h.write('A', 1, 'A:1')
        h.op('A', 'fsync', handle=1)
        h.op('A', 'unlock', handle=1, range=[0, 100])
        self.verdict(h, 'FC8', 'UNKNOWN', 'between the cut and the uncut completion')

    def test_an_operation_on_another_handle_during_the_cut_is_allowed(self):
        def other(h):
            h.open('A', '/m/other', 7, creat=True)
            h.close('A', 7)
        self.verdict(fc8_case(during_cut=other), 'FC8', 'FAIL', 'was never told')

    def test_another_range_is_not_fc8s(self):
        self.verdict(fc8_case(b_range=(200, 300)), 'FC8', 'UNKNOWN', 'not exercised')


# ---- FC-11 ----
def fc11_case(w=14, hold=6.5, grant_at=None, attempts=24, last_pending=False, fault=False, a_between=False,
              b_range=(0, 100), lost=0, early_grant=False, a_after=False, first_range=(0, 100), last_late=False,
              b_flags=('dlm',), first_delay=0.25, gap=0.25, err='EAGAIN', b_write=False, shared=True):
    """A locks, holds `hold` s, unlocks; w s later locks again; B tries a
    non-blocking lock every 0.25 s (`attempts` times; the one at index
    grant_at is granted); A unlocks; the filer's log is read."""
    h = H()
    h.mount('A', ['dlm'])
    h.mount('B', list(b_flags))
    h.open('A', '/m/k', 1, creat=True)
    if b_write:
        h.open('B', '/m/k', 2)
    else:   # FUSE-JUDGE r4: B's handle read-only
        h.op('B', 'open', result={'handle': 2}, path='/m/k', flags=['rd'])
    h.op('A', 'lock', handle=1, range=list(first_range))
    h.wait(hold)
    h.op('A', 'unlock', handle=1, range=list(first_range))
    if fault:
        h.op('B', 'sub_cut', mechanism='reset', length_s=1)
        h.op('B', 'sub_restore')
    if early_grant:
        h.op('B', 'trylock', handle=2, range=[0, 100], shared=shared)
        h.op('B', 'unlock', handle=2, range=[0, 100])
    h.wait(w)
    h.op('A', 'lock', handle=1, range=[0, 100])
    if a_between:
        h.write('A', 1, 'A:2')
    for i in range(attempts):
        h.wait(first_delay if i == 0 else gap)
        if (last_pending or last_late) and i == attempts - 1:
            t = h.inv('B', 'trylock', handle=2, range=list(b_range), shared=shared)
            if last_late:                     # completes after A's unlock was invoked
                u = h.inv('A', 'unlock', handle=1, range=[0, 100])
                h.done(t, 'fail', err='EAGAIN')
                h.done(u)
                h.op(None, 'filer_log', result={'lines': []}, pattern='lost to another session')
                return h
            break
        if i == grant_at:
            h.op('B', 'trylock', handle=2, range=list(b_range), shared=shared)
            break
        h.op('B', 'trylock', 'fail', {'err': err}, handle=2, range=list(b_range), shared=shared)
    if a_after:
        h.write('A', 1, 'A:3')
    h.op('A', 'unlock', handle=1, range=[0, 100])
    h.op(None, 'filer_log', result={'lines': ['lost to another session'] * lost}, pattern='lost to another session')
    return h


class FC11(Case):
    def test_control_B_never_granted(self):
        v = self.verdict(fc11_case(), 'FC11', 'PASS')
        self.assertEqual(v['numbers']['cases'], [['/m/k', 14.002, None, 0]])   # the builder's records are 1 ms apart

    def test_planted_grant_while_A_holds(self):
        v = self.verdict(fc11_case(grant_at=8, lost=1), 'FC11', 'FAIL', 'two holders')
        path, w, grant, lost = v['numbers']['cases'][0]
        self.assertEqual((path, w, lost), ('/m/k', 14.002, 1))
        self.assertAlmostEqual(grant, 2.25, places=1)

    def test_W_outside_13_to_16(self):
        for w in (12.4, 16.6):
            self.verdict(fc11_case(w=w), 'FC11', 'UNKNOWN', 'not exercised')
        for w in (12.6, 16.4):
            self.verdict(fc11_case(w=w), 'FC11', 'PASS')

    def test_first_lock_held_less_than_6_s(self):
        self.verdict(fc11_case(hold=5.9), 'FC11', 'UNKNOWN', 'not exercised')

    def test_an_attempt_pending_at_the_unlock(self):
        self.verdict(fc11_case(last_pending=True), 'FC11', 'UNKNOWN', 'not completed before')

    def test_a_fault_window_is_not_fc11s(self):
        self.verdict(fc11_case(fault=True), 'FC11', 'UNKNOWN', 'a fault window overlaps')

    def test_an_operation_of_A_before_its_unlock(self):
        self.verdict(fc11_case(a_between=True), 'FC11', 'UNKNOWN', 'not exercised')

    def test_another_range_is_not_fc11s(self):
        self.verdict(fc11_case(b_range=(200, 300)), 'FC11', 'UNKNOWN', 'not exercised')

    def test_r4_a_shared_grant_from_a_read_only_handle_is_two_holders(self):
        self.verdict(fc11_case(grant_at=3), 'FC11', 'FAIL', 'two holders')

    def test_r4_an_exclusive_attempt_or_a_write_handle_is_no_case(self):
        for kw in ({'shared': False}, {'b_write': True}, {'shared': False, 'b_write': True}):
            for grant in (None, 3):
                v = fc11_case(grant_at=grant, **kw).check('FC11')
                self.assertEqual((v['verdict'], v['cases']), ('UNKNOWN', 0), (kw, grant, v))

    def test_B_without_dlm_is_not_fc11s(self):
        # FUSE-JUDGE r3 R1: a lock on a mount without -dlm is local; its grant says nothing
        self.verdict(fc11_case(b_flags=(), grant_at=0), 'FC11', 'UNKNOWN', 'not exercised')

    def test_B_attempts_must_cover_the_sweep(self):
        # FUSE-JUDGE r3 R2: unless one is ok, the first within 0.5 s of A's second lock, at most 0.5 s apart, the last >= 5 s after it
        for kw in ({'attempts': 1}, {'attempts': 19}, {'first_delay': 0.6}, {'gap': 0.6}):
            v = fc11_case(**kw).check('FC11')
            self.assertEqual((v['verdict'], v['cases']), ('UNKNOWN', 0), (kw, v))
            self.assertIn("B's attempts do not cover", ' '.join(v['findings']), kw)
        self.verdict(fc11_case(attempts=21), 'FC11', 'PASS')
        self.verdict(fc11_case(attempts=12, gap=0.49), 'FC11', 'PASS')   # the builder adds 2 ms per attempt
        self.verdict(fc11_case(attempts=2, grant_at=1, gap=0.6), 'FC11', 'FAIL', 'two holders')   # an ok attempt is enough

    def test_a_grant_after_odd_refusals_is_still_the_finding(self):
        # C1: an ok -dlm attempt while A holds is the finding whatever the other attempts did
        self.verdict(fc11_case(grant_at=5, err='EIO'), 'FC11', 'FAIL', 'two holders')

    def test_only_EAGAIN_or_EACCES_says_held(self):
        # FUSE-JUDGE r3 R3
        self.verdict(fc11_case(err='EIO'), 'FC11', 'UNKNOWN', 'failed with EIO')
        self.verdict(fc11_case(err='EACCES'), 'FC11', 'PASS')

    def test_a_grant_at_the_first_attempt(self):
        self.verdict(fc11_case(grant_at=0), 'FC11', 'FAIL', 'two holders')

    def test_A_writes_before_its_unlock(self):
        self.verdict(fc11_case(a_after=True), 'FC11', 'UNKNOWN', 'not exercised')

    def test_an_attempt_completing_after_A_unlock_was_invoked(self):
        self.verdict(fc11_case(last_late=True), 'FC11', 'UNKNOWN', 'not completed before')

    def test_the_first_lock_on_another_range(self):
        self.verdict(fc11_case(first_range=(0, 50)), 'FC11', 'UNKNOWN', 'not exercised')

    def test_a_filer_log_without_lines_is_malformed(self):
        h = fc11_case()
        h.op(None, 'filer_log', result={}, pattern='x')
        self.verdict(h, 'FC11', 'UNKNOWN', 'an ok filer_log without a lines list')

    def test_a_grant_before_the_second_lock_does_not_count(self):
        self.verdict(fc11_case(early_grant=True), 'FC11', 'PASS')


# ---- FC-9 ----
def new_and_unlink_old(h, d):
    h.open('A', d + '/new', h.hid(), creat=True)
    h.close('A', h.last_handle)
    h.op('A', 'unlink', path=d + '/old')


def fc9_probes(h, d, kind='live'):
    """FUSE-JUDGE r2: A's three probe changes, each shown by B's listdir;
    kind 'live' (each within 1 s, each made after B showed the one before,
    all inside 10 s), 'two' (only two), 'slow' (the second shown 1.2 s after
    A's mkdir), 'early' (the second made before B's listing showed the
    first), 'cut' (another cut of B between the probes and the case's
    cut), 'hidden' (B's listing after the third does not show it), 'spread'
    (each fast, but the three over more than 10 s)."""
    names = ['old']
    for i in (1, 2, 3):
        if kind == 'two' and i == 3:
            return
        if kind == 'early' and i == 2:
            continue                       # made with the first, below
        h.op('A', 'mkdir', path='%s/p%d' % (d, i), mode=0o755)
        if kind == 'early' and i == 1:
            h.op('A', 'mkdir', path=d + '/p2', mode=0o755)
            names.append('p2')
        if kind == 'slow' and i == 2:
            h.wait(1.2)
        if not (kind == 'hidden' and i == 3):
            names.append('p%d' % i)
        h.op('B', 'listdir', result={'names': sorted(names)}, path=d)
        if kind == 'spread' and i < 3:
            h.wait(5)
    if kind == 'cut':
        h.op('B', 'sub_cut', mechanism='none', length_s=1)
        h.op('B', 'sub_restore')


def fc9_rep(h, d, mech, names=('new',), after_s=2.5, changes=new_and_unlink_old, extra=None, ls_pending=False,
            b_during=None, probes='live'):
    hd = h.hid()
    h.open('A', d + '/old', hd, creat=True)
    h.close('A', hd)
    h.op('B', 'listdir', result={'names': ['old']}, path=d)
    if probes:
        fc9_probes(h, d, probes)
    h.op('B', 'sub_cut', mechanism=mech, length_s=10)
    changes(h, d)
    if b_during:
        b_during(h)
    h.op('B', 'sub_restore')
    if extra:
        extra(h)
    h.wait(after_s)
    if ls_pending:
        h.inv('B', 'listdir', path=d)
    else:
        h.op('B', 'listdir', result={'names': list(names)}, path=d)


def fc9_case(mechs=('reset', 'drop', 'none'), **kw):
    """One repetition per mechanism, each in its own directory; kw shapes
    the first (reset) one, the others are clean controls."""
    h = H()
    h.mount('A')
    h.mount('B')
    for i, m in enumerate(mechs):
        fc9_rep(h, '/d%d' % i, m, **(kw if i == 0 else {}))
    return h


class FC9(Case):
    def test_control_fresh_listing_both_mechanisms(self):
        v = self.verdict(fc9_case(), 'FC9', 'PASS')
        self.assertEqual({m: x['verdict'] for m, x in v['by_mechanism'].items()}, {'reset': 'PASS', 'drop': 'PASS', 'none': 'PASS'})

    def test_planted_removed_name_shown(self):
        v = self.verdict(fc9_case(names=('new', 'old')), 'FC9', 'FAIL', "shows removed ['old']")
        self.assertEqual(v['by_mechanism']['reset']['numbers']['stale_seen'][0][0], '/d0/old')

    def test_planted_created_name_missing(self):
        self.verdict(fc9_case(names=()), 'FC9', 'FAIL', "misses created ['new']")

    def test_a_drop_fail_is_the_rows_fail(self):
        h = H()
        h.mount('A')
        h.mount('B')
        fc9_rep(h, '/d0', 'reset')
        fc9_rep(h, '/d1', 'drop', names=('new', 'old'))
        v = self.verdict(h, 'FC9', 'FAIL', 'FC9 drop /d1')
        self.assertEqual(v['by_mechanism']['reset']['verdict'], 'PASS')

    def test_one_mechanism_only_is_unknown(self):
        v = self.verdict(fc9_case(mechs=('reset', 'none')), 'FC9', 'UNKNOWN', 'FC9 drop not exercised')
        self.assertEqual(v['by_mechanism']['reset']['verdict'], 'PASS')

    def test_a_cut_without_a_live_stream_is_not_a_case(self):
        # FUSE-JUDGE r2: two probe changes, the second after B showed the first, each shown within 1 s
        for kind in (None, 'two', 'slow', 'early', 'cut', 'hidden', 'spread'):
            v = fc9_case(probes=kind).check('FC9')
            x = v['by_mechanism']['reset']
            self.assertEqual((x['verdict'], x.get('cases')), ('UNKNOWN', 0), (kind, x))
            self.assertEqual(v['by_mechanism']['drop']['verdict'], 'PASS', kind)

    def test_a_probe_shown_only_after_the_cut_does_not_count(self):
        h = H()
        h.mount('A')
        h.mount('B')
        hd = h.hid()
        h.open('A', '/d0/old', hd, creat=True)
        h.close('A', hd)
        h.op('B', 'listdir', result={'names': ['old']}, path='/d0')
        h.op('A', 'mkdir', path='/d0/p1', mode=0o755)
        h.op('B', 'listdir', result={'names': ['old', 'p1']}, path='/d0')
        h.op('A', 'mkdir', path='/d0/p2', mode=0o755)
        h.op('B', 'listdir', result={'names': ['old', 'p1', 'p2']}, path='/d0')
        h.op('A', 'mkdir', path='/d0/p3', mode=0o755)
        h.op('B', 'sub_cut', mechanism='reset', length_s=0)
        new_and_unlink_old(h, '/d0')
        h.op('B', 'sub_restore')
        h.op('B', 'listdir', result={'names': ['p1', 'p2', 'p3', 'new']}, path='/d0')   # within 1 s of p3, but after the cut
        h.wait(2.5)
        h.op('B', 'listdir', result={'names': ['p1', 'p2', 'p3', 'new']}, path='/d0')
        x = h.check('FC9')['by_mechanism']['reset']
        self.assertEqual((x['verdict'], x.get('cases')), ('UNKNOWN', 0), x)

    def test_a_live_stream_lets_a_planted_fail_through(self):
        self.verdict(fc9_case(names=('new', 'old')), 'FC9', 'FAIL', "shows removed ['old']")

    def test_planted_rename_away_still_shown(self):
        ren = lambda h, d: h.op('A', 'rename', path=d + '/old', to=d + '/moved')
        self.verdict(fc9_case(changes=ren, names=('old', 'moved')), 'FC9', 'FAIL', "shows removed ['old']")
        self.verdict(fc9_case(changes=ren, names=('old',)), 'FC9', 'FAIL', "misses created ['moved']")
        self.verdict(fc9_case(changes=ren, names=('moved',)), 'FC9', 'PASS')

    def test_control_created_then_removed_name_absent(self):
        def churn(h, d):
            hd = h.hid()
            h.open('A', d + '/x', hd, creat=True)
            h.close('A', hd)
            h.op('A', 'unlink', path=d + '/x')
        self.verdict(fc9_case(changes=churn, names=('old',)), 'FC9', 'PASS')
        self.verdict(fc9_case(changes=churn, names=('old', 'x')), 'FC9', 'FAIL', "shows removed ['x']")

    def test_rmdir_removes_a_name_mkdir_creates_one(self):
        def dirs(h, d):
            h.op('A', 'mkdir', path=d + '/sub', mode=0o755)
            h.op('A', 'unlink', path=d + '/old')
            h.op('A', 'rmdir', path=d + '/gone')
        self.verdict(fc9_case(changes=dirs, names=('sub',)), 'FC9', 'PASS')
        self.verdict(fc9_case(changes=dirs, names=('sub', 'gone')), 'FC9', 'FAIL', "shows removed ['gone']")
        self.verdict(fc9_case(changes=dirs, names=()), 'FC9', 'FAIL', "misses created ['sub']")

    def test_B_running_an_operation_during_the_cut(self):
        self.verdict(fc9_case(b_during=lambda h: h.op('B', 'stat', result={'size': 0, 'mode': 0o644}, path='/d0/old')),
                     'FC9', 'UNKNOWN', 'ran between the cut and the restore')

    def test_a_listing_inside_2s_is_recorded_not_judged(self):
        v = self.verdict(fc9_case(names=('new', 'old'), after_s=1), 'FC9', 'UNKNOWN', 'FC9 reset not exercised')
        self.assertEqual(v['by_mechanism']['reset']['numbers']['stale_seen'][0][0], '/d0/old')

    def test_pending_listing(self):
        self.verdict(fc9_case(ls_pending=True), 'FC9', 'UNKNOWN', 'pending')

    def test_a_link_cut_of_B_is_undeclared(self):
        self.verdict(fc9_case(extra=lambda h: (h.op('B', 'cut'), h.op('B', 'uncut'))), 'FC9', 'UNKNOWN', 'undeclared')

    def test_polled_listings_one_finding_per_case_and_its_ages(self):
        def polls(h):
            for t, names in ((0.5, ['new', 'old']), (2.0, ['new', 'old']), (0.5, ['new', 'old']), (0.25, ['new'])):
                h.wait(t)
                h.op('B', 'listdir', result={'names': names}, path='/d0')
        v = self.verdict(fc9_case(extra=polls), 'FC9', 'FAIL', 'FC9 reset /d0')
        self.assertEqual(len([f for f in v['findings'] if f.startswith('FC9 reset /d0')]), 1, v)
        (d, length, stale, fresh, from_cut), = v['by_mechanism']['reset']['numbers']['ages']
        self.assertEqual((d, length), ('/d0', 10))
        self.assertAlmostEqual(stale, 3.0, delta=0.02)
        self.assertAlmostEqual(fresh, 3.25, delta=0.02)
        self.assertTrue(0 < from_cut - fresh < 0.05, (from_cut, fresh))   # from the cut's completion: a few records more

    def test_the_control_is_a_third_mechanism(self):
        # FUSE-JUDGE r1: the control is a sub_cut with mechanism none that applies nothing, judged like the others
        v = self.verdict(fc9_case(mechs=('none', 'reset', 'drop'), names=('new', 'old')), 'FC9', 'FAIL', 'FC9 none /d0')
        self.assertEqual({m: x['verdict'] for m, x in v['by_mechanism'].items()},
                         {'none': 'FAIL', 'reset': 'PASS', 'drop': 'PASS'})
        self.verdict(fc9_case(mechs=('reset', 'drop')), 'FC9', 'UNKNOWN', 'FC9 none not exercised')

    def test_a_failed_restore_is_no_restore(self):
        h = H()
        h.mount('A')
        h.mount('B')
        h.open('A', '/d0/old', 1, creat=True)
        h.close('A', 1)
        h.op('B', 'listdir', result={'names': ['old']}, path='/d0')
        h.op('B', 'sub_cut', mechanism='reset', length_s=10)
        new_and_unlink_old(h, '/d0')
        h.op('B', 'sub_restore', 'fail')
        h.wait(3)
        h.op('B', 'listdir', result={'names': ['new']}, path='/d0')
        self.verdict(h, 'FC9', 'UNKNOWN', 'FC9 reset not exercised')


# ---- FC-10 ----
def fc10_case(arm='before', flags=(), close='ok', seen=None, mode=0o600, chmod='ok', other=None, path='/m/x',
              b_flags=None, pre=0o644, chmod_before_write=False):
    """A creates the file (A:1), the filer shows its mode (pre), A opens it
    for append and writes A:2 after it; B chmods to 0600 before or after
    A's close; then filer_get and filer_lookup."""
    h = H()
    h.mount('A', flags)
    h.mount('B', flags if b_flags is None else b_flags)
    h.open('A', path, 1, creat=True)
    h.write('A', 1, 'A:1')
    h.close('A', 1)
    if pre is not None:
        h.op(None, 'filer_lookup', result={'size': L, 'mode': pre}, path=path)
    h.op('A', 'open', result={'handle': 2}, path=path, flags=['wr', 'append'])
    ch = lambda: h.op('B', 'chmod', chmod, {'err': 'EAGAIN'} if chmod == 'fail' else None, path=path, mode=0o600)
    if chmod_before_write:
        ch()
    h.write('A', 2, 'A:2', off=L)
    if arm == 'before' and not chmod_before_write:
        ch()
    if other:
        other(h)
    h.close('A', 2, close, 'EIO' if close == 'fail' else None)
    if arm == 'after':
        ch()
    h.get(path, res=seen or {'segments': [[0, L, 'A:1'], [L, L, 'A:2']]})
    h.op(None, 'filer_lookup', result={'size': 2 * L, 'mode': mode}, path=path)
    return h


class FC10(Case):
    def test_control_each_arm_and_mode(self):
        for arm in ('before', 'after'):
            for fl in ((), ('concurrentWriteMerge',)):
                v = self.verdict(fc10_case(arm=arm, flags=fl), 'FC10', 'UNKNOWN', 'not exercised')
                key = '%s %s' % (arm, 'concurrentWriteMerge' if fl else 'default')
                self.assertEqual(v['by_arm'][key]['verdict'], 'PASS', (key, v))

    def test_planted_close_failed(self):
        self.verdict(fc10_case(close='fail'), 'FC10', 'FAIL', "A's close failed")

    def test_planted_mode_lost(self):
        self.verdict(fc10_case(arm='after', mode=0o644), 'FC10', 'FAIL', 'mode 0644, want 0600')

    def test_planted_append_missing(self):
        self.verdict(fc10_case(seen=whole('A:1')), 'FC10', 'FAIL', 'want the old content and the whole of A:2')

    def test_planted_old_content_short(self):
        self.verdict(fc10_case(seen={'segments': [[0, 64, 'A:1'], [L, L, 'A:2']]}), 'FC10', 'FAIL', 'want the old content')

    def test_a_handle_not_opened_for_append_is_not_a_case(self):
        h = fc10_case()
        for r in h.recs:
            if r.get('verb') == 'open' and r['args'].get('flags') == ['wr', 'append']:
                r['args']['flags'] = ['wr']
        self.assertEqual(self.verdict(h, 'FC10', 'UNKNOWN', 'not exercised')['cases'], 0)

    def test_preconditions_made_exact_are_not_cases(self):
        # FUSE-JUDGE r1 at 09:58Z: the chmod after A's write; both mounts carry exactly the arm's flags;
        # a filer_lookup before A's open shows a mode other than m
        for name, h in [('chmod before the write', fc10_case(chmod_before_write=True)),
                        ('writebackCache on both', fc10_case(flags=('writebackCache',))),
                        ('merge and dlm', fc10_case(flags=('concurrentWriteMerge', 'dlm'))),
                        ('B without the merge flag', fc10_case(flags=('concurrentWriteMerge',), b_flags=())),
                        ('no lookup before the open', fc10_case(pre=None)),
                        ('the mode already m', fc10_case(pre=0o600))]:
            v = h.check('FC10')
            self.assertEqual((v['verdict'], v['cases']), ('UNKNOWN', 0), (name, v))

    def test_a_failed_chmod_is_not_a_case(self):
        v = self.verdict(fc10_case(chmod='fail'), 'FC10', 'UNKNOWN', 'not exercised')
        self.assertEqual(v['cases'], 0)

    def test_another_operation_on_the_path(self):
        self.verdict(fc10_case(other=lambda h: h.op('B', 'stat', result={'size': L, 'mode': 0o644}, path='/m/x')),
                     'FC10', 'UNKNOWN', 'another operation on /m/x')

    def test_a_chmod_overlapping_the_close_has_no_arm(self):
        h = H()
        h.mount('A')
        h.mount('B')
        h.open('A', '/m/x', 1, creat=True)
        h.write('A', 1, 'A:1')
        h.close('A', 1)
        h.op('A', 'open', result={'handle': 2}, path='/m/x', flags=['wr', 'append'])
        h.write('A', 2, 'A:2', off=L)
        c = h.inv('A', 'close', handle=2)
        ch = h.inv('B', 'chmod', path='/m/x', mode=0o600)
        h.done(c)
        h.done(ch)
        h.get('/m/x', res={'segments': [[0, L, 'A:1'], [L, L, 'A:2']]})
        h.op(None, 'filer_lookup', result={'size': 2 * L, 'mode': 0o600}, path='/m/x')
        v = self.verdict(h, 'FC10', 'UNKNOWN', 'not exercised')
        self.assertEqual(v['cases'], 0)

    def test_judged_per_arm_and_mode_and_the_row_is_the_worst(self):
        h = H()
        for i, (fl, arm) in enumerate([((), 'before'), ((), 'after'), (('concurrentWriteMerge',), 'before'),
                                       (('concurrentWriteMerge',), 'after')]):
            h.mount('A', fl)
            h.mount('B', fl)
            p = '/m/y%d' % i
            h.open('A', p, 10 * i + 1, creat=True)
            h.write('A', 10 * i + 1, 'A:%d' % (10 * i + 1))
            h.close('A', 10 * i + 1)
            h.op(None, 'filer_lookup', result={'size': L, 'mode': 0o644}, path=p)
            h.op('A', 'open', result={'handle': 10 * i + 2}, path=p, flags=['wr', 'append'])
            h.write('A', 10 * i + 2, 'A:%d' % (10 * i + 2), off=L)
            ch = lambda: h.op('B', 'chmod', path=p, mode=0o600)
            if arm == 'before':
                ch()
            h.close('A', 10 * i + 2)
            if arm == 'after':
                ch()
            h.get(p, res={'segments': [[0, L, 'A:%d' % (10 * i + 1)], [L, L, 'A:%d' % (10 * i + 2)]]})
            h.op(None, 'filer_lookup', result={'size': 2 * L, 'mode': 0o600 if i != 3 else 0o644}, path=p)
        v = self.verdict(h, 'FC10', 'FAIL', 'mode 0644', planned=4)
        self.assertEqual({k: x['verdict'] for k, x in v['by_arm'].items()},
                         {'before default': 'PASS', 'after default': 'PASS', 'before concurrentWriteMerge': 'PASS',
                          'after concurrentWriteMerge': 'FAIL'})
        self.assertEqual(v['cases'], 4)
        v = self.verdict(h, 'FC10', 'FAIL', planned=5)
        self.assertIn('FC10: 4 of 5 planned cases', v['findings'])


# ---- the reader and rule 4 ----
class Reader(Case):
    def base(self):
        h = H()
        h.mount('A')
        return h

    def test_malformed_histories_are_unknown_for_every_row(self):
        cases = []
        h = self.base(); h.op('A', 'mmap', path='/m/f'); cases.append(('verb outside the set', h))
        h = self.base(); h.op(None, 'open', result={'handle': 1}, path='/m/f'); cases.append(('no client', h))
        h = H(); h.open('A', '/m/f', 1); cases.append(('no mount record', h))
        h = H(); h.op('A', 'mount', flags=[], host='x'); cases.append(('mount record without its fields', h))
        h = self.base(); h.open('A', '/m/f', 1); h.op('A', 'write', handle=1, off=0, len=1); cases.append(('write without tag', h))
        h = self.base(); h.write('A', 9, 'A:1'); cases.append(('handle no open answered', h))
        h = self.base(); h.mount('B'); h.open('A', '/m/f', 1); h.write('B', 1, 'B:1'); cases.append(("another mount's handle", h))
        h = self.base(); h.open('A', '/m/f', 1); h.open('A', '/m/g', 1); cases.append(('a handle id reused', h))
        h = self.base(); s = h.inv('A', 'stat', path='/m/f'); h._add({'kind': 'complete', 'of': s, 'outcome': 'fail', 'result': {}})
        cases.append(('a failure without its errno', h))
        h = self.base(); h.get('/m/f', res={'segments': [[0, 10]]}); cases.append(('a bad segment', h))
        h = self.base(); h.get('/m/f', res={'segments': [[0, 10, 'garbage']]}); cases.append(('a tag that is not writer:seq', h))
        h = self.base(); s = h.inv('A', 'stat', path='/m/f'); h.done(s); h.done(s); cases.append(('completed twice', h))
        h = self.base(); h.op('A', 'sub_cut', length_s=5); cases.append(('a sub_cut without its mechanism', h))
        h = self.base(); h.op('A', 'sub_cut', mechanism='slow', length_s=5); cases.append(('a sub_cut mechanism unknown', h))
        h = self.base(); h.op('A', 'sub_delay'); cases.append(('a sub_delay without its delay', h))
        h = self.base(); h.op('A', 'listdir', path='/m'); cases.append(('an ok listdir without names', h))
        h = self.base(); h.op('A', 'stat', result={'size': 1}, path='/m/x'); cases.append(('an ok stat without mode', h))
        h = self.base(); h.op(None, 'filer_lookup', result={'mode': 1}, path='/m/x'); cases.append(('an ok filer_lookup without size', h))
        h = self.base(); h.open('A', '/m/x', 77, creat=True); h.write('A', 77, 'A:9'); h.write('A', 77, 'A:9')
        cases.append(('a write tag used twice', h))
        h = self.base(); h.op('A', 'rename', path='/m/a'); cases.append(('a rename without to', h))
        h = self.base(); h.op('A', 'mkdir', path='/m/d'); cases.append(('a mkdir without its mode', h))
        h = self.base(); h.op('A', 'chmod', path='/m/f'); cases.append(('a chmod without its mode', h))
        h = self.base(); h.op('A', 'chmod', path='/m/f', mode='0644'); cases.append(('a mode that is not a number', h))
        h = self.base(); h.op('A', 'rmdir'); cases.append(('an rmdir without its path', h))
        h = self.base(); h.op('A', 'unlink'); cases.append(('an unlink without its path', h))
        h = self.base(); h.recs[0]['mono_ns'] = 10 ** 12; h.op('A', 'stat', path='/m/f'); cases.append(('clock backwards', h))
        for name, h in cases:
            out = fm.check(h.lines())
            for row, v in out.items():
                self.assertEqual(v['verdict'], 'UNKNOWN', (name, row, v))
                self.assertIn('history unreadable', v['findings'][0], (name, row))
        out = fm.check(self.base().lines(end=False))
        self.assertIn('no end record', out['FC1']['findings'][0])

    def test_fault_windows(self):
        h = self.base()
        k = h.op('A', 'kill')            # ends at the restart's completion
        h.wait(1)
        m = h.mount('A')
        r = h.op(None, 'fault_apply', fault_key='net1')   # never restored: to the end
        hist = fm.History(*fm.read_history(h.lines()))
        by = {w[0]: w for w in hist.faults}
        self.assertEqual(by[k][2], h.recs[m]['mono_ns'])   # recs[m] is the record after the mount's invoke: its completion
        self.assertEqual(by[r][2], hist.end)
        self.assertFalse(hist.undeclared(0, h.recs[k - 1]['mono_ns'] - 1))
        self.assertTrue(hist.undeclared(0, hist.end))
        self.assertTrue(hist.undeclared(0, hist.end, {k}))
        self.assertFalse(hist.undeclared(0, hist.end, {k, r}))

    def test_cli_exit_codes(self):
        d = tempfile.mkdtemp()
        p = os.path.join(d, 'h.jsonl')
        with open(p, 'w') as f:
            f.write('\n'.join(fc1_case().lines(row='FC1', planned=1)) + '\n')
        run = lambda *a: subprocess.run([sys.executable, '-I', os.path.join(HERE, 'fuse_mounts.py'), p] + list(a),
                                        capture_output=True, text=True)
        self.assertEqual(run('--checkers', 'FC1,FC4').returncode, 0)
        self.assertEqual(run('--checkers', 'FC99').returncode, 2)
        self.assertEqual(run('--checkers', '').returncode, 2)
        self.assertEqual(run().returncode, 1)   # FC2 and others not exercised: UNKNOWN


# ---- FC-12 (FUSE-JUDGE r6): appends of two mounts through O_APPEND handles ----

def fc12_case(flags=(), arm='clean', place=None, fail_fsync=None, get=True, b_opens_late=False, handover_ok=True,
              a_fsyncs_first=False, across=True, lift_early=False, reply_present=True, op_before_fsync=False,
              kill_fsync_ok=False, stamps=None):
    """A and B append to /fc12/f, which A created with tag A:1. Two records
    each, A then B. kill and cut: A's second record's fsync is across the
    fault and fails; after a kill A writes no more. handover: after A's first
    record A's mount is handed over, then A writes, B writes and fsyncs, A
    fsyncs. place: the filer's order of the records (tags), default the
    order written; fail_fsync: a tag whose fsync fails. kill_fsync_ok: the
    fsync across the kill completes ok (A:3 acknowledged); stamps: (kill_ns,
    done_ns) on the killed mount's host, in the kill's and the fsync's results."""
    h = H()
    h.mount('A', flags)
    h.mount('B', flags)
    path, ha0, ha, hb = '/fc12/f', h.hid(), h.hid(), h.hid()
    h.open('A', path, ha0, creat=True)
    h.write('A', ha0, 'A:1')
    h.close('A', ha0)
    h.op('A', 'open', result={'handle': ha}, path=path, flags=['wr', 'append'])
    if not b_opens_late:
        h.op('B', 'open', result={'handle': hb}, path=path, flags=['wr', 'append'])
    written = []

    def rec(c, hd, tag, ok=True):
        h.write(c, hd, tag)
        h.op(c, 'fsync', 'ok' if ok and tag != fail_fsync else 'fail', handle=hd)
        written.append(tag)

    rec('A', ha, 'A:2')
    if b_opens_late:
        h.op('B', 'open', result={'handle': hb}, path=path, flags=['wr', 'append'])
    rec('B', hb, 'B:1')
    if arm == 'handover' and not handover_ok:
        h.op('A', 'handover', 'fail', weed_commit='e9261c42cc7a')
        rec('A', ha, 'A:3')
        rec('B', hb, 'B:2')
    elif arm == 'handover' and a_fsyncs_first:
        h.op('A', 'handover', weed_commit='e9261c42cc7a')
        rec('A', ha, 'A:3')
        rec('B', hb, 'B:2')
    elif arm == 'handover':
        h.op('A', 'handover', weed_commit='e9261c42cc7a')
        h.write('A', ha, 'A:3')
        rec('B', hb, 'B:2')
        h.op('A', 'fsync', 'fail' if fail_fsync == 'A:3' else 'ok', handle=ha)
        written.insert(len(written) - 1, 'A:3')
    elif arm == 'cut_reply':
        # the filer's replies to A dropped across A:3's fsync (EIO), lifted after
        # it (or, lift_early, before it completed); then A writes two records,
        # the first refused (the handle settles), the second acknowledged
        h.write('A', ha, 'A:3')
        h.op('A', 'cut_reply')
        if op_before_fsync:
            h.op('A', 'listdir', result={'names': ['f']}, path='/fc12')
        f = h.inv('A', 'fsync', handle=ha)
        if lift_early:
            h.op('A', 'uncut_reply')
        h.done(f, 'fail')
        if not lift_early:
            h.op('A', 'uncut_reply')
        if reply_present:
            written.append('A:3')
        h.write('A', ha, 'A:4')
        h.op('A', 'fsync', 'fail', handle=ha)
        rec('A', ha, 'A:5')
        rec('B', hb, 'B:2')
    elif arm in ('kill', 'cut') and not across:
        # the fault across nothing: every fsync of A completed before the kill, or none inside the cut
        rec('A', ha, 'A:3')
        h.op('A', arm)
        if arm == 'cut':
            h.op('A', 'uncut')
        rec('B', hb, 'B:2')
    elif arm in ('kill', 'cut'):
        h.write('A', ha, 'A:3')
        if arm == 'cut':
            h.op('A', 'cut')
        f = h.inv('A', 'fsync', handle=ha)
        if arm == 'kill':
            h.op('A', 'kill', result={'kill_ns': stamps[0]} if stamps else None)
        h.done(f, 'ok' if kill_fsync_ok and arm == 'kill' else 'fail', **({'done_ns': stamps[1]} if stamps else {}))
        if kill_fsync_ok and arm == 'kill':
            written.append('A:3')
        if arm == 'cut':
            h.op('A', 'uncut')
        rec('B', hb, 'B:2')
    else:
        rec('A', ha, 'A:3')
        rec('B', hb, 'B:2')
    if arm != 'kill':
        h.close('A', ha)
    h.close('B', hb)
    order = written if place is None else place
    segs, off = [[0, L, 'A:1']], L
    for t in order:
        seg = t if isinstance(t, list) else [off, L, t]
        segs.append(seg)
        off = seg[0] + seg[1]
    if get:
        h.get(path, res={'segments': segs})
    if arm == 'kill':
        h.mount('A', flags)
    return h


class FC12(Case):
    def arm(self, h, key, want, has=None):
        """One arm's verdict: the row is the worst of its fifteen arms."""
        v = h.check('FC12')
        a = v['by_arm'][key]
        self.assertEqual(a['verdict'], want, v)
        if has:
            self.assertTrue(any(has in f for f in a['findings']), (has, a))
        return a

    def test_control_every_record_whole_once_in_order(self):
        for flags, mode in (((), 'default'), (('concurrentWriteMerge',), 'concurrentWriteMerge'), (('dlm',), 'dlm')):
            a = self.arm(fc12_case(flags), 'clean ' + mode, 'PASS')
            self.assertEqual(a['cases'], 1)

    def test_planted_the_second_writers_fsync_fails(self):
        self.verdict(fc12_case(fail_fsync='B:1', place=['A:2', 'A:3', 'B:2']), 'FC12', 'FAIL', 'an fsync failed')

    def test_planted_a_record_over_the_other(self):
        self.verdict(fc12_case(place=['A:2', [L, L, 'B:1'], 'A:3', 'B:2']), 'FC12', 'FAIL', 'overlap')

    def test_planted_a_record_twice(self):
        self.verdict(fc12_case(place=['A:2', 'B:1', 'A:3', 'B:2', 'A:3']), 'FC12', 'FAIL', 'in the file 2 times')

    def test_planted_an_acknowledged_record_missing(self):
        self.verdict(fc12_case(place=['A:2', 'A:3', 'B:2']), 'FC12', 'FAIL', 'B:1 is not in the file')

    def test_planted_a_writer_out_of_order(self):
        self.verdict(fc12_case(place=['A:3', 'B:1', 'A:2', 'B:2']), 'FC12', 'FAIL', 'out of its order')

    def test_planted_a_short_record(self):
        self.verdict(fc12_case(place=['A:2', [2 * L, 100, 'B:1']]), 'FC12', 'FAIL', 'want a whole record')

    def test_kill_record_across_it_absent_or_whole_once(self):
        for place in (['A:2', 'B:1', 'B:2'], ['A:2', 'B:1', 'A:3', 'B:2']):
            self.arm(fc12_case(arm='kill', place=place), 'kill default', 'PASS')

    def test_kill_counts_whether_it_landed_inside_the_fsync(self):
        a = self.arm(fc12_case(arm='kill'), 'kill default', 'PASS')
        self.assertEqual(a['numbers'], {'fsync across the kill failed or never completed': 1})

    def test_a_kill_whose_fsync_completed_ok_in_every_case_is_unknown(self):
        # r13 section 17: the fsync may have finished before the kill landed on the mount's machine
        a = self.arm(fc12_case(arm='kill', kill_fsync_ok=True), 'kill default', 'UNKNOWN',
                     'the kill did not land inside an fsync in any case')
        self.assertEqual(a['numbers'], {'fsync across the kill ok': 1})

    def test_a_kill_whose_fsync_completed_ok_is_still_judged_by_the_row(self):
        h = fc12_case(arm='kill', kill_fsync_ok=True, place=['A:2', 'B:1', 'B:2'])
        self.arm(h, 'kill default', 'FAIL', 'A:3 is not in the file')

    def test_kill_reports_the_mount_hosts_stamps(self):
        a = self.arm(fc12_case(arm='kill', stamps=(1000, 2000)), 'kill default', 'PASS')
        self.assertEqual(a['numbers']['kill stamped before the fsync completed (mount host clock)'], 1)
        a = self.arm(fc12_case(arm='kill', kill_fsync_ok=True, stamps=(3000, 2000)), 'kill default', 'UNKNOWN')
        self.assertEqual(a['numbers']['kill stamped after the fsync completed (mount host clock)'], 1)

    def test_cut_record_across_it_in_part_fails(self):
        self.verdict(fc12_case(arm='cut', place=['A:2', 'B:1', [2 * L + L, 10, 'A:3']]), 'FC12', 'FAIL', 'want a whole record')

    def test_handover_needs_every_fsync_ok(self):
        self.arm(fc12_case(arm='handover'), 'handover default', 'PASS')
        self.arm(fc12_case(arm='handover', fail_fsync='A:3', place=['A:2', 'B:1', 'B:2']), 'handover default', 'FAIL',
                 'an fsync failed')

    def test_a_handover_that_failed_is_no_case_of_the_arm(self):
        self.arm(fc12_case(arm='handover', handover_ok=False), 'handover default', 'UNKNOWN', 'the handover did not complete ok')

    def test_a_handover_without_the_rows_order_is_no_case(self):
        self.arm(fc12_case(arm='handover', a_fsyncs_first=True), 'handover default', 'UNKNOWN',
                 'no record of the other mount acknowledged between')

    def test_a_kill_across_no_fsync_is_no_case(self):
        self.arm(fc12_case(arm='kill', across=False), 'kill default', 'UNKNOWN', 'the kill is not across an fsync')

    def test_a_cut_with_no_fsync_inside_is_no_case(self):
        self.arm(fc12_case(arm='cut', across=False), 'cut default', 'UNKNOWN', 'no fsync of A invoked inside the cut')

    def test_cut_reply_with_the_record_across_the_drop_placed_once(self):
        a = self.arm(fc12_case(arm='cut_reply'), 'cut_reply default', 'PASS')
        self.assertEqual(a['numbers'], {'record across the drop in the file': 1})

    def test_cut_reply_with_the_record_across_the_drop_absent_in_every_case_is_unknown(self):
        # r10: the arm is for a reply lost after the filer applied the request
        a = self.arm(fc12_case(arm='cut_reply', reply_present=False), 'cut_reply default', 'UNKNOWN',
                     'the request did not reach the filer in any case')
        self.assertEqual(a['numbers'], {'record across the drop absent': 1})

    def test_cut_reply_with_another_operation_of_A_before_the_fsync_is_no_case(self):
        self.arm(fc12_case(arm='cut_reply', op_before_fsync=True), 'cut_reply default', 'UNKNOWN',
                 'the first operation of A after the arming is not an fsync')

    def test_cut_reply_record_across_the_drop_twice_fails(self):
        h = fc12_case(arm='cut_reply', place=['A:2', 'B:1', 'A:3', 'A:3', 'A:5', 'B:2'])
        self.arm(h, 'cut_reply default', 'FAIL', 'record A:3 is in the file 2 times')

    def test_cut_reply_lifted_before_the_fsync_completed_is_no_case(self):
        self.arm(fc12_case(arm='cut_reply', lift_early=True), 'cut_reply default', 'UNKNOWN',
                 'the first operation of A after the arming is not an fsync completed before the lift')

    def test_cut_reply_without_a_connection_before_the_drop_is_no_case(self):
        self.arm(fc12_case(arm='cut_reply', fail_fsync='A:2'), 'cut_reply default', 'UNKNOWN',
                 'no fsync of A completed ok before the arming')

    def test_opens_not_both_before_the_writes_is_no_case(self):
        self.verdict(fc12_case(b_opens_late=True), 'FC12', 'UNKNOWN', 'not exercised')

    def test_no_filer_read_after_both_is_unknown(self):
        self.verdict(fc12_case(get=False), 'FC12', 'UNKNOWN', 'no answered filer_get')



# ---- FC-13 (FUSE-JUDGE r5, r15 section 19, r16 section 20.2): publish with RENAME_NOREPLACE ----

D13 = 0.2   # the overlap's sub_delay d, in seconds


def fc13_case(arm='overlap', outcomes=('EEXIST', 'ok'), shared=None, loser_priv=True, absent_before=True,
              b_listed=None, list_after_a=False, delay=None, flags=(), a_s=4 * D13, b_at=1.5 * D13):
    """A and B write private files (tags A:1, B:1) and rename them onto
    /fc13/s/shared with noreplace. outcomes: A's and B's rename (ok or an
    errno name). overlap: A under a sub_delay of D13; A's rename invoked,
    B's invoked b_at later and answered at once, A's answered a_s after its
    start. after_*: B's invoked after A's completed; after_delayed lists the
    shared directory first under B's sub_delay (list_after_a: the listing
    after A's rename instead). shared: the shared name's content (default
    the winner's whole tag); loser_priv: the loser's private file still
    whole."""
    if b_listed is None:
        b_listed = arm == 'after_delayed'
    if delay is None:
        delay = arm == 'after_delayed'
    h = H()
    h.mount('A', flags)
    h.mount('B', flags)
    to, pa, pb = '/fc13/s/shared', '/fc13/pa/f', '/fc13/pb/f'
    if absent_before:
        h.op(None, 'filer_lookup', 'fail', {'err': 'ENOENT'}, path=to)
    else:
        h.lookup(to)
    for c, path in (('A', pa), ('B', pb)):
        hd = h.hid()
        h.open(c, path, hd, creat=True)
        h.write(c, hd, '%s:1' % c)
        h.close(c, hd)
    out = {}

    def done(s, c):
        o = outcomes[0 if c == 'A' else 1]
        h.done(s, 'ok') if o == 'ok' else h.done(s, 'fail', err=o)
        out[c] = o
    if arm == 'overlap':
        h.op('A', 'sub_delay', delay_ms=int(D13 * 1000))
        t0 = h.t
        sa = h.inv('A', 'rename', path=pa, to=to, noreplace=True)
        h.wait(b_at)
        done(h.inv('B', 'rename', path=pb, to=to, noreplace=True), 'B')
        h.wait(max(0, a_s - (h.t - t0) / 1e9))
        done(sa, 'A')
        h.op('A', 'sub_restore')
    else:
        if delay:
            h.op('B', 'sub_delay', delay_ms=200)
        if b_listed and not list_after_a:
            h.op('B', 'listdir', result={'names': []}, path='/fc13/s')
        done(h.inv('A', 'rename', path=pa, to=to, noreplace=True), 'A')
        if b_listed and list_after_a:
            h.op('B', 'listdir', result={'names': ['shared']}, path='/fc13/s')
        done(h.inv('B', 'rename', path=pb, to=to, noreplace=True), 'B')
        if delay:
            h.op('B', 'sub_restore')
    win = [c for c in 'AB' if out[c] == 'ok']
    if shared is not None:
        h.get(to, res=shared)
    elif win:
        h.get(to, '%s:1' % win[-1])
    else:
        h.get(to, err='ENOENT')
    for c, path in (('A', pa), ('B', pb)):
        if c in win:
            h.get(path, err='ENOENT')
        elif loser_priv:
            h.get(path, '%s:1' % c)
        else:
            h.get(path, err='ENOENT')
    return h


class FC13(Case):
    def arm(self, h, key, want, has=None):
        v = h.check('FC13')
        a = v['by_arm'][key]
        self.assertEqual(a['verdict'], want, v)
        if has:
            self.assertTrue(any(has in f for f in a['findings']), (has, a))
        return a

    def test_control_overlap_b_wins_a_refused_by_the_filer(self):
        v = fc13_case().check('FC13')
        self.assertEqual((v['verdict'], v['by_arm']['overlap']['cases']), ('PASS', 1), v)

    def test_after_arms_are_recorded_not_judged(self):
        for arm in ('after_fresh', 'after_delayed'):
            a = self.arm(fc13_case(arm, outcomes=('ok', 'EEXIST')), arm, 'RECORDED')
            self.assertEqual(a['cases'], 1, a)
        # a recorded arm keeps its findings
        self.arm(fc13_case('after_fresh', outcomes=('ok', 'ok')), 'after_fresh', 'RECORDED', 'want exactly one ok')

    def test_planted_both_renames_ok(self):
        a = self.arm(fc13_case(outcomes=('ok', 'ok')), 'overlap', 'FAIL', 'want exactly one ok and the other EEXIST')
        self.assertEqual(a['numbers'], {'both ok': 1})

    def test_owed_a_both_renames_refused(self):
        # owed (a) from the #396 review: zero renames ok must not pass
        self.arm(fc13_case(outcomes=('EEXIST', 'EEXIST')), 'overlap', 'FAIL', 'A failed with EEXIST, B failed with EEXIST')

    def test_planted_eio_is_a_fail_the_rename_ran_unchecked(self):
        self.arm(fc13_case(outcomes=('EIO', 'ok')), 'overlap', 'FAIL', 'A failed with EIO')

    def test_einval_or_enosys_is_no_case(self):
        for err in ('EINVAL', 'ENOSYS'):
            self.arm(fc13_case(outcomes=(err, 'ok')), 'overlap', 'UNKNOWN', 'the no-replace condition was not sent')

    def test_a_quick_refusal_is_the_kernels_and_no_case(self):
        a = self.arm(fc13_case(a_s=2 * D13 + 0.01), 'overlap', 'UNKNOWN', 'under 3.5 d')
        self.assertEqual(a['cases'], 0, a)

    def test_b_outside_the_window_is_no_overlap_case(self):
        for b_at in (0.5 * D13, 3.5 * D13):
            v = fc13_case(b_at=b_at).check('FC13')
            self.assertEqual(v['by_arm']['overlap']['cases'], 0, (b_at, v))

    def test_planted_the_shared_name_not_the_winners(self):
        self.arm(fc13_case(shared=whole('A:1')), 'overlap', 'FAIL', 'want the whole of B:1')

    def test_planted_the_losers_private_file_gone(self):
        self.arm(fc13_case(loser_priv=False), 'overlap', 'FAIL', 'want it still there')

    def test_the_shared_name_present_before_is_no_case(self):
        self.arm(fc13_case(absent_before=False), 'overlap', 'UNKNOWN', 'showing the shared name absent')

    def test_owed_b_a_listing_after_as_rename_is_not_after_delayed(self):
        # owed (b): after_delayed needs B's listing before A's rename
        v = fc13_case('after_delayed', outcomes=('ok', 'EEXIST'), list_after_a=True).check('FC13')
        self.assertEqual(v['by_arm']['after_delayed']['cases'], 0, v)
        self.assertEqual(fc13_case('after_delayed', outcomes=('ok', 'EEXIST')).check('FC13')['by_arm']['after_delayed']['cases'], 1)

    def test_a_listing_without_the_delay_is_neither_after_arm(self):
        v = fc13_case('after_fresh', b_listed=True).check('FC13')
        self.assertEqual([a['cases'] for a in v['by_arm'].values()], [0, 0, 0], v)

    def test_writeback_cache_is_no_case(self):
        v = fc13_case(flags=('writebackCache',)).check('FC13')
        self.assertEqual(v['by_arm']['overlap']['cases'], 0, v)


# ---- FC-15 (FUSE-JUDGE r7, r9; r15 section 19; r16 section 20.1): an append to a removed or recreated file ----

S0 = 1796900000 * 10 ** 9


def fc15_case(arm='removed', second_ok=False, end_present=None, b_secs=None, file_res=None, a_secs=(0, 0),
              unseen=False, fsync_late_s=0):
    """A creates /fc15/f (stamps a_secs, whole seconds past S0), opens it
    with append, writes and fsyncs A:2; B unlinks it; removed: a
    filer_lookup shows it absent; recreated: B creates it (stamps b_secs)
    and writes B:1 whole. Then A writes A:3; its fsync ok when second_ok.
    unseen: a sub_delay of A's (200 ms) from before the unlink until after
    that fsync; fsync_late_s waits before the fsync. End: filer_lookup
    (present when end_present, default: recreated) and filer_get (file_res,
    default B:1 whole)."""
    h = H()
    h.mount('A')
    h.mount('B')
    path, h0, ha = '/fc15/f', h.hid(), h.hid()
    h.op('A', 'open', result={'handle': h0, 'create_ns_before': S0 + a_secs[0] * 10 ** 9,
                              'create_ns_after': S0 + a_secs[1] * 10 ** 9 + 500}, path=path, flags=['wr', 'creat'])
    h.write('A', h0, 'A:1')
    h.close('A', h0)
    h.op('A', 'open', result={'handle': ha}, path=path, flags=['wr', 'append'])
    h.write('A', ha, 'A:2')
    h.op('A', 'fsync', handle=ha)
    if unseen:
        h.op('A', 'sub_delay', delay_ms=200)
    h.op('B', 'unlink', path=path)
    if arm == 'removed':
        h.op(None, 'filer_lookup', 'fail', {'err': 'ENOENT'}, path=path)
    else:
        hb = h.hid()
        b = b_secs or (0, 0)
        h.op('B', 'open', result={'handle': hb, 'create_ns_before': S0 + b[0] * 10 ** 9 + 600,
                                  'create_ns_after': S0 + b[1] * 10 ** 9 + 900}, path=path, flags=['wr', 'creat'])
        h.write('B', hb, 'B:1')
        h.close('B', hb)
    h.write('A', ha, 'A:3')
    h.wait(fsync_late_s)
    h.op('A', 'fsync', 'ok' if second_ok else 'fail', handle=ha)
    if unseen:
        h.op('A', 'sub_restore')
    h.close('A', ha)
    present = (arm != 'removed') if end_present is None else end_present
    if present:
        h.lookup(path)
        h.get(path, res=file_res or whole('B:1'))
    else:
        h.op(None, 'filer_lookup', 'fail', {'err': 'ENOENT'}, path=path)
        h.get(path, err='ENOENT')
    return h


class FC15(Case):
    def arm(self, h, key, want, has=None):
        v = h.check('FC15')
        a = v['by_arm'][key]
        self.assertEqual(a['verdict'], want, v)
        if has:
            self.assertTrue(any(has in f for f in a['findings']), (has, a))
        return a

    def test_seen_an_acknowledged_record_is_fc5s_and_passes(self):
        # r16 20.1: run 1's shape; the handle took the record, the name stays absent
        a = self.arm(fc15_case('removed', second_ok=True), 'removed seen', 'PASS')
        self.assertEqual(a['numbers'], {'acknowledged': 1})
        self.arm(fc15_case('recreated', b_secs=(2, 2), second_ok=True), 'recreated_later seen', 'PASS')

    def test_seen_planted_name_back(self):
        self.arm(fc15_case('removed', second_ok=True, end_present=True, file_res=whole('A:3')), 'removed seen', 'FAIL',
                 'the name is present at the end')

    def test_unseen_control_removed_refused_and_absent(self):
        self.assertEqual(self.arm(fc15_case('removed', unseen=True), 'removed unseen', 'PASS')['cases'], 1)

    def test_unseen_planted_acknowledged_and_name_back(self):
        h = fc15_case('removed', unseen=True, second_ok=True, end_present=True, file_res=whole('A:3'))
        self.arm(h, 'removed unseen', 'FAIL', 'was acknowledged')
        self.arm(h, 'removed unseen', 'FAIL', 'the name is present at the end')

    def test_unseen_control_recreated_later(self):
        self.arm(fc15_case('recreated', b_secs=(2, 2), unseen=True), 'recreated_later unseen', 'PASS')

    def test_unseen_planted_recreated_later_record_after_bs_content(self):
        h = fc15_case('recreated', b_secs=(2, 2), unseen=True, second_ok=True,
                      file_res={'segments': [[0, L, 'B:1'], [L, L, 'A:3']]})
        a = self.arm(h, 'recreated_later unseen', 'FAIL', 'want exactly the whole of B\'s B:1')
        self.assertEqual(a['numbers'], {'acknowledged': 1, "A's record in B's file": 1})

    def test_owed_d_record_in_bs_file_not_acknowledged_still_fails(self):
        # owed (d): the file must be exactly B's even when A's fsync failed
        for unseen in (False, True):
            arm = 'recreated_later %s' % ('unseen' if unseen else 'seen')
            self.arm(fc15_case('recreated', b_secs=(2, 2), unseen=unseen, file_res={'segments': [[0, L, 'B:1'], [L, L, 'A:3']]}),
                     arm, 'FAIL', 'want exactly the whole of B\'s B:1')

    def test_unseen_same_second_limit_shown_is_a_fail(self):
        h = fc15_case('recreated', b_secs=(0, 0), unseen=True, second_ok=True,
                      file_res={'segments': [[0, L, 'B:1'], [L, L, 'A:3']]})
        self.arm(h, 'recreated_same_second unseen', 'FAIL', 'was acknowledged')

    def test_unseen_same_second_with_the_limit_never_shown_is_unknown(self):
        self.arm(fc15_case('recreated', b_secs=(0, 0), unseen=True), 'recreated_same_second unseen', 'UNKNOWN',
                 'the limit is not shown')

    def test_seen_same_second_passes_without_the_limit(self):
        self.arm(fc15_case('recreated', b_secs=(0, 0), second_ok=True), 'recreated_same_second seen', 'PASS')

    def test_an_fsync_more_than_d_after_bs_last_operation_is_no_case(self):
        v = fc15_case('removed', unseen=True, fsync_late_s=0.3).check('FC15')
        self.assertEqual(sum(a['cases'] for a in v['by_arm'].values()), 0, v)
        self.assertTrue(any('more than d after' in f for f in v['findings']), v)

    def test_owed_c_a_pair_that_straddles_a_second_is_no_case(self):
        # owed (c): all four stamps decide; the before-stamps alone agree here, the after-stamps do not
        for a_secs, b_secs in (((0, 1), (1, 1)), ((0, 0), (0, 1))):
            v = fc15_case('recreated', a_secs=a_secs, b_secs=b_secs).check('FC15')
            self.assertEqual(sum(a['cases'] for a in v['by_arm'].values()), 0, (a_secs, b_secs, v))
            self.assertTrue(any('not decided' in f for f in v['findings']), v)

    def test_a_create_without_host_stamps_is_no_case(self):
        h = fc15_case('recreated', b_secs=(2, 2))
        for r in h.recs:
            r.get('result', {}).pop('create_ns_before', None)
        v = h.check('FC15')
        self.assertEqual(sum(a['cases'] for a in v['by_arm'].values()), 0, v)


# ---- the control as the detector (r16 sections 20.1, 20.2) ----

class AgainstControl(unittest.TestCase):
    def run_pair(self, prod, ctrl, row):
        return fm.against_control(fm.check(prod.lines(row=row, planned=1), [row]),
                                  fm.check(ctrl.lines(row=row, planned=1), [row]))[row]

    def test_fc15_unseen_counts_only_when_the_control_fails_it(self):
        prod = fc15_case('removed', unseen=True)
        bad = fc15_case('removed', unseen=True, second_ok=True, end_present=True, file_res=whole('A:3'))
        v = self.run_pair(prod, bad, 'FC15')
        self.assertEqual(v['by_arm']['removed unseen']['verdict'], 'PASS', v)
        v = self.run_pair(prod, fc15_case('removed', unseen=True), 'FC15')
        self.assertEqual(v['by_arm']['removed unseen']['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('the control did not fail this arm' in f for f in v['findings']), v)

    def test_a_product_fail_stays_a_fail(self):
        bad = fc15_case('removed', unseen=True, second_ok=True, end_present=True, file_res=whole('A:3'))
        v = self.run_pair(bad, fc15_case('removed', unseen=True), 'FC15')
        self.assertEqual((v['verdict'], v['by_arm']['removed unseen']['verdict']), ('FAIL', 'FAIL'), v)

    def test_fc13_overlap_counts_only_when_the_control_shows_both_ok(self):
        v = self.run_pair(fc13_case(), fc13_case(outcomes=('ok', 'ok')), 'FC13')
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertEqual(v['control']['overlap'], 'FAIL', v)
        v = self.run_pair(fc13_case(), fc13_case(), 'FC13')
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('both renames ok in no case' in f for f in v['findings']), v)



class NoControl(unittest.TestCase):
    def main(self, h, row, control=None):
        d = tempfile.mkdtemp()
        try:
            hp, jp = os.path.join(d, 'h.jsonl'), os.path.join(d, 'v.json')
            with open(hp, 'w', encoding='utf-8') as f:
                f.write('\n'.join(h.lines(row=row, planned=1)) + '\n')
            argv = [hp, '--checkers', row, '--json', jp]
            if control is not None:
                cp = os.path.join(d, 'c.jsonl')
                with open(cp, 'w', encoding='utf-8') as f:
                    f.write('\n'.join(control.lines(row=row, planned=1)) + '\n')
                argv += ['--control', cp]
            import contextlib
            import io
            with contextlib.redirect_stdout(io.StringIO()):
                fm.main(argv)
            with open(jp, encoding='utf-8') as f:
                return json.load(f)[row]
        finally:
            import shutil
            shutil.rmtree(d, ignore_errors=True)

    def test_without_a_control_history_the_detector_arms_are_unknown(self):
        v = self.main(fc15_case('removed', unseen=True), 'FC15')
        self.assertEqual(v['by_arm']['removed unseen']['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('no control history given' in f for f in v['findings']), v)
        v = self.main(fc13_case(), 'FC13')
        self.assertEqual((v['verdict'], v['by_arm']['overlap']['verdict']), ('UNKNOWN', 'UNKNOWN'), v)
        self.assertTrue(any('no control history given' in f for f in v['findings']), v)

    def test_with_the_control_history_they_count(self):
        bad = fc15_case('removed', unseen=True, second_ok=True, end_present=True, file_res=whole('A:3'))
        v = self.main(fc15_case('removed', unseen=True), 'FC15', control=bad)
        self.assertEqual(v['by_arm']['removed unseen']['verdict'], 'PASS', v)
        v = self.main(fc13_case(), 'FC13', control=fc13_case(outcomes=('ok', 'ok')))
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_a_seen_arm_needs_no_control(self):
        v = self.main(fc15_case('removed', second_ok=True), 'FC15')
        self.assertEqual(v['by_arm']['removed seen']['verdict'], 'PASS', v)

    def test_a_fail_stays_a_fail_without_a_control(self):
        v = self.main(fc15_case('removed', unseen=True, second_ok=True), 'FC15')
        self.assertEqual((v['verdict'], v['by_arm']['removed unseen']['verdict']), ('FAIL', 'FAIL'), v)


class Combine(unittest.TestCase):
    def test_one_stray_case_makes_the_row_unknown(self):
        # a case that fits no arm (e.g. create stamps straddling a second) leaves the row short of a PASS
        by = {'a': {'verdict': 'PASS'}, 'b': {'verdict': 'RECORDED'}}
        self.assertEqual(fm.combine(by), 'PASS')
        self.assertEqual(fm.combine(by, ['FC15 recreated /p: the create seconds are not decided']), 'UNKNOWN')
        self.assertEqual(fm.combine(dict(by, c={'verdict': 'FAIL'}), ['stray']), 'FAIL')
        self.assertEqual(fm.combine({'b': {'verdict': 'RECORDED'}}), 'UNKNOWN')

    def test_fc15_reports_a_stray_case(self):
        v = fc15_case('recreated', a_secs=(0, 1), b_secs=(1, 1)).check('FC15')
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertEqual(sum(a['cases'] for a in v['by_arm'].values()), 0, v)
        self.assertTrue(any('not decided' in f for f in v['findings']), v)


if __name__ == '__main__':
    unittest.main()
