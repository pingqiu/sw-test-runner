"""Controls of UP, the native upgrade v1.0 -> v1.1 and the old build put back
(history_check.up): a PASS history shaped like the v11-upgrade scenario's
back=after_cut cell, one seeded defect per FAIL rule, each UNKNOWN case, the
answers that are NOT the newer-version refusal, the coverage of a run with
no back cell, and a real run's history (testdata/v11-back-history.jsonl).

The real history: a v11-upgrade run, cell clean, back=after_cut, product
v1.0.2 (2a91bfe) and a v1.1 candidate (39bcac4). Trimmed for size: its read
and write operations are dropped (renumbered), each observation keeps only
head, head_version and show_error, and the run's work directory is
/work/w. It predates the holder starts' exit_status: the launcher's exit
records of that run said 75 for the old holder on v2 (no local store) and 1
for both old holder starts on v1 (a v1.1 local store)."""
import copy
import json
import unittest
from unittest import mock
from pathlib import Path

import history_check as hc
import product_block as pb

REAL = Path(__file__).resolve().parent / 'testdata' / 'v11-back-history.jsonl'
OLD = '2a91bfee9909871da2a52961c767e712992f707d'
NEW = '39bcac400827d471c3c9ed1bcea354340675e04a'
NEWER = ('layout: malformed: HEAD written by a newer version: use a newer binary '
         '(version %d; this binary reads only the v1.0 format)')
OPS = {'create': 'VolumeCreate.MarkReady', 'attach': 'HolderInterface.Start', 'restart': 'Env.Restart', 'kill': 'Env.Kill',
       'cut': 'HolderInterface.Commit', 'snapshot': 'SnapshotRemoval.Commit', 'move': 'MoveAdmission.IssueClean', 'stop': 'HolderInterface.Stop', 'read': 'HolderInterface.Read'}


class H:
    """A synthetic history: records in order, seq and the clock assigned."""

    def __init__(self):
        self.recs = []

    def add(self, r):
        r['seq'] = len(self.recs) + 1
        r['mono_ns'] = r['seq'] * 1000000
        self.recs.append(r)
        return r

    def op(self, verb, vol, args=None, outcome='ok', result=None):
        """An operation of verb on vol (a restart names its volume in args)."""
        v = '' if verb in ('restart', 'kill') else vol
        a = dict(args or {})
        if verb in ('restart', 'kill'):
            a.setdefault('process', 'blockvolume:0')
            a.setdefault('volume', vol)
        inv = self.add({'kind': 'invoke', 'client': 'c1', 'op': OPS[verb], 'verb': verb, 'volume': v, 'args': a})
        self.add({'kind': 'complete', 'of': inv['seq'], 'client': 'c1', 'op': OPS[verb], 'verb': verb, 'volume': v,
                  'outcome': outcome, 'result': dict(result or {})})
        return self

    def attach(self, vol, server, build, outcome='ok', **res):
        return self.op('attach', vol, {'server': server}, outcome, dict(res, build=build, pid='100'))

    def restart(self, vol, build=None, outcome='ok', **res):
        if build is not None:
            res['build'] = build
        return self.op('restart', vol, None, outcome, res)

    def install(self, name, sha):
        self.add({'kind': 'observe', 'client': 'runner', 'verb': 'binary_install',
                  'result': {'name': name, 'product_sha': sha, 'from': '/work/bin/' + ('new' if sha == NEW else 'old')}})
        return self

    def obs(self, vol, gen=None, version=None, refusal=None, show_error=None, state=''):
        res = {}
        if gen is not None:
            res['head'] = {'gen': gen, 'epoch': 1, 'holder': 'a-%s/r1' % vol, 'state': state}
        if version is not None:
            res['head_version'] = version
        if refusal is not None:
            res['show_error'] = {'exit': 1, 'code': 'internal', 'message': NEWER % refusal}
        if show_error is not None:
            res['show_error'] = show_error
        self.add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': vol, 'result': res})
        return self

    def lines(self):
        return [json.dumps(r) for r in self.recs + [{'seq': len(self.recs) + 1, 'kind': 'end', 'mono_ns': (len(self.recs) + 1) * 1000000}]]


def upgraded(v1_commit='ok', v2_restart_after_cut=False):
    """The upgrade and the first v1.1 commits, as the scenario runs them:
    v1 made by the old build, the master, holder and CLI upgraded, HEAD
    version 1 at a snapshot (answered v1_commit); v2 made under v1.1,
    version 1 at its first cut (with v2_restart_after_cut, its holder
    restarted between that cut and the next observation); v2 moved to host
    slot 1; v1's holder stopped."""
    h = H()
    h.op('create', 'v1').attach('v1', 'a-v1', OLD)
    h.obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
    h.install('blockmaster', NEW).install('blockvolume', NEW).attach('v1', 'a-v1', NEW)
    h.install('sw-block', NEW).install('v3ctl', NEW)
    h.obs('v1', 11, 0).op('snapshot', 'v1', {'name': 's4'}, v1_commit).obs('v1', 15, 1)
    h.op('create', 'v2').attach('v2', 'a-v2', NEW).obs('v2', 2, 0).op('cut', 'v2')
    if v2_restart_after_cut:
        h.op('kill', 'v2').restart('v2', NEW)
    h.obs('v2', 4, 1)
    h.op('move', 'v2', {'from': 'a-v2', 'to': 'b-v2'}).obs('v2', 6, 1, state='detached')
    h.op('kill', 'v1', {'signal': 'TERM'}).obs('v1', 15, 1)
    return h


def back(v2_exit=78, v1_exits=(78, 79), seed=None, **kw):
    """The back=after_cut cell on the upgraded history: the old holder and
    CLI installed; the old CLI refused on both version-1 HEADs; the old
    holder started on v2 (host slot 1, no local store) and twice on v1 (a
    v1.1 local store), each answer its exit status; the new CLI and holder
    reinstalled. seed(h, step) may replace a step."""
    seed = seed or (lambda h, step: False)
    h = upgraded(**kw)
    h.install('blockvolume', OLD).install('sw-block', OLD)
    if not seed(h, 'old cli v1'):
        h.obs('v1', refusal=1)
    h.obs('v2', refusal=1)
    if not seed(h, 'old attach v2'):
        h.attach('v2', 'b-v2', OLD, 'unknown', detail='blockvolume exited before serving', exit_status=v2_exit, exit_ns=1)
    h.obs('v2', refusal=1)
    for st in v1_exits:
        if not seed(h, 'old restart v1'):
            res = {'detail': 'start: m0-own: blockvolume-a-v1 (pid 7, start 8) is not running as launched', 'pid': '7'}
            if st is not None:
                res.update(exit_status=st, exit_ns=1)
            h.restart('v1', None, 'unknown', **res)
        h.obs('v1', refusal=1)
    h.op('kill', 'v1', {'signal': 'KILL'}, 'refused')
    h.install('sw-block', NEW)
    if not seed(h, 'new cli v1'):
        h.obs('v1', 15, 1)
    if not seed(h, 'new cli v2'):
        h.obs('v2', 6, 1, state='detached')
    h.install('blockvolume', NEW).restart('v1', NEW).obs('v1', 15, 1)
    h.attach('v2', 'b-v2', NEW).obs('v2', 7, 1)
    return h


def up(lines):
    return hc.check(lines)['UP']


class FirstChangedCommit(unittest.TestCase):
    """Every record the new build commits is version 1: the first changed
    commit (a delta cut) on an upgraded volume included."""

    def history(self, version_after, gen_after=13, holder=NEW, verb='cut'):
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD)
        h.obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
        h.install('blockmaster', NEW).install('blockvolume', NEW).attach('v1', 'a-v1', holder)
        h.install('sw-block', NEW).obs('v1', 11, 0)
        h.op(verb, 'v1', {'name': 's3'} if verb == 'snapshot' else None).obs('v1', gen_after, version_after)
        return h

    def test_red_a_changed_delta_cut_left_version_0(self):
        r = up(self.history(0).lines())
        self.assertEqual(r['verdict'], 'FAIL', r)
        self.assertTrue(any('cut seq' in x and 'left head_version 0' in x and 'not version 1' in x for x in r['findings']), r['findings'])

    def test_red_a_changed_snapshot_left_version_0(self):
        r = up(self.history(0, verb='snapshot').lines())
        self.assertEqual(r['verdict'], 'FAIL', r)

    def test_a_changed_cut_at_version_1_passes_this_rule(self):
        r = up(self.history(1).lines())
        self.assertFalse(any('not version 1' in x for x in r['findings']), r['findings'])

    def test_an_unchanged_cut_is_not_judged(self):
        r = up(self.history(0, gen_after=11).lines())
        self.assertFalse(any('not version 1' in x for x in r['findings']), r['findings'])

    def test_the_old_builds_commit_is_not_judged(self):
        r = up(self.history(0, holder=OLD).lines())
        self.assertFalse(any('not version 1' in x for x in r['findings']), r['findings'])


def up_pass_history():
    """UP's PASS history (for the checker-wide corpus)."""
    return back()


class Refusal(unittest.TestCase):
    """The newer-version refusal: code internal and exactly the product's
    text, any version N >= 1; nothing else is that refusal."""

    def obs(self, se):
        return {'kind': 'observe', 'verb': 'observe', 'volume': 'v1', 'result': {'show_error': se}}

    def test_the_refusal(self):
        for n in (1, 2, 17):
            self.assertEqual(pb.newer_version_refusal(self.obs({'exit': 1, 'code': 'internal', 'message': NEWER % n})), n)

    def test_not_that_refusal(self):
        for label, se in {
            'another code': {'exit': 1, 'code': 'not_found', 'message': NEWER % 1},
            'no code': {'exit': 1, 'message': NEWER % 1},
            'another internal message': {'exit': 1, 'code': 'internal', 'message': 'layout: malformed: HEAD: unexpected end of JSON input'},
            'no message': {'exit': 1, 'code': 'internal'},
            'a message not a string': {'exit': 1, 'code': 'internal', 'message': 1},
            'version 0': {'exit': 1, 'code': 'internal', 'message': NEWER % 0},
            'a prefix of the text': {'exit': 1, 'code': 'internal', 'message': 'layout: malformed: HEAD written by a newer version: use a newer binary'},
            'the text with more after it': {'exit': 1, 'code': 'internal', 'message': NEWER % 1 + '; retry'},
            'the text inside another': {'exit': 1, 'code': 'internal', 'message': 'show: ' + NEWER % 1},
            'a version not a number': {'exit': 1, 'code': 'internal', 'message': NEWER.replace('%d', 'x')},
        }.items():
            self.assertIsNone(pb.newer_version_refusal(self.obs(se)), label)
        self.assertIsNone(pb.newer_version_refusal({'kind': 'observe', 'verb': 'observe', 'volume': 'v1', 'result': {'head': {'gen': 1}}}))

    def test_each_negative_is_a_finding_where_the_refusal_is_due(self):
        for label, se in {'another code': {'exit': 1, 'code': 'not_found', 'message': NEWER % 1},
                          'another internal message': {'exit': 1, 'code': 'internal', 'message': 'layout: malformed: HEAD: bad'},
                          'no message': {'exit': 1, 'code': 'internal'}}.items():
            v = up(back(seed=lambda h, step: step == 'old cli v1' and bool(h.obs('v1', show_error=se))).lines())
            self.assertEqual(v['verdict'], 'FAIL', (label, v))
            self.assertTrue(any('not the newer-version refusal' in f for f in v['findings']), (label, v['findings']))


class Pass(unittest.TestCase):
    def test_the_back_cell_with_final_refusals_passes(self):
        v = up(back().lines())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertGreater(v['judged'], 0)

    def test_a_start_of_the_old_build_before_the_upgrade_is_not_judged(self):
        # The setup's attach by the old build (HEAD version 0, no v1.1 local
        # store) is no start item 4 judges.
        v = up(back().lines())
        setup = [r['seq'] for r in json.loads('[' + ','.join(back().lines()) + ']') if r.get('verb') == 'attach' and r['kind'] == 'invoke'][0]
        self.assertFalse(any('start seq %d (' % setup in f for f in v['findings']), v['findings'])


class StartWritesTheFormat(unittest.TestCase):
    """HEAD's version is the layout's format version: any HEAD writer, a
    holder start included, may raise it 0 -> 1 while the cluster format
    level is 1 (designed: the soak's v08 rose across a start with no
    commit). The allowance needs both: a start that may have written HEAD
    (not refused) and the level shown 1. A refused start alone, or a level
    shown 0, FAILS; a level the history does not show is UNKNOWN."""

    def new_build_start(self, outcome='ok'):
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0)
        h.install('blockvolume', NEW).install('sw-block', NEW).attach('v1', 'a-v1', NEW, outcome=outcome).obs('v1', 3, 1)
        return h

    def with_level(self, level):
        return mock.patch.object(hc.PRODUCT, 'format_level_at', lambda recs, seq: level, create=True)

    def test_red_the_level_not_recorded_is_unknown_not_a_note(self):
        # Not a violation, and placed UNKNOWN (this fixture has no back cell,
        # so its coverage gaps decide the verdict; the rise is not a FAIL).
        v = up(self.new_build_start().lines())
        self.assertNotEqual(v.get('fail_kind'), 'violation', v)
        self.assertTrue(any('the cluster format level is not recorded (during start seq' in f for f in v['findings']), v['findings'])
        self.assertFalse(any('turned version' in f for f in v['findings']), v['findings'])

    def test_the_soaks_shape_with_no_level_record_is_unknown(self):
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', NEW).obs('v1', 2, 0).attach('v1', 'a-v1', NEW).obs('v1', 3, 1)
        v = up(h.lines())
        self.assertNotEqual(v.get('fail_kind'), 'violation', v)
        self.assertTrue(any('so not placed' in f for f in v['findings']), v['findings'])

    def test_level_1_shown_is_a_note(self):
        with self.with_level(1):
            v = up(self.new_build_start().lines())
        self.assertTrue(any('a HEAD writer may write HEAD at its format version' in f for f in v['findings']), v['findings'])
        self.assertFalse(any('across start seq' in f and 'turned version' in f for f in v['findings']), v['findings'])

    def test_red_level_0_shown_fails(self):
        with self.with_level(0):
            v = up(self.new_build_start().lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('format level 0' in f for f in v['findings']), v['findings'])

    def start_seqs(self, h):
        """(invoke seq, complete seq) of the last attach in h."""
        recs = [json.loads(l) for l in h.lines()]
        inv = [r for r in recs if r['kind'] == 'invoke' and r.get('verb') == 'attach'][-1]
        comp = next(r for r in recs if r['kind'] == 'complete' and r.get('of') == inv['seq'])
        return inv['seq'], comp['seq']

    def test_red_a_refused_new_start_beside_an_ok_old_start_fails(self):
        # No single start is both not refused and able to write the newer
        # format: the new build's was refused, the old build's cannot.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0)
        h.install('blockvolume', NEW).install('sw-block', NEW).attach('v1', 'a-v1', NEW, outcome='refused')
        h.install('blockvolume', OLD).attach('v1', 'a-v1', OLD).obs('v1', 3, 1)
        with self.with_level(1):
            v = up(h.lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('turned version' in f for f in v['findings']), v['findings'])

    def test_red_a_start_that_ran_at_level_0_is_not_blessed_by_a_later_finalize(self):
        h = self.new_build_start()
        _, done = self.start_seqs(h)
        with mock.patch.object(hc.PRODUCT, 'format_level_at', lambda recs, seq: 0 if seq <= done else 1, create=True):
            v = up(h.lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('format level 0' in f for f in v['findings']), v['findings'])

    def test_a_level_change_during_the_start_is_not_placed(self):
        h = self.new_build_start()
        inv, done = self.start_seqs(h)
        with mock.patch.object(hc.PRODUCT, 'format_level_at', lambda recs, seq: 0 if seq <= inv else 1, create=True):
            v = up(h.lines())
        self.assertNotEqual(v.get('fail_kind'), 'violation', v)
        self.assertTrue(any('not placed' in f and 'format level' in f for f in v['findings']), v['findings'])

    def test_red_a_start_of_an_unknown_build_in_an_upgrade_is_not_a_note(self):
        # Only the CLI install is recorded and the attach reports no build:
        # that start may explain the rise, but it is no known writer of the
        # newer format, so the rise is not placed.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0)
        h.install('sw-block', NEW).attach('v1', 'a-v1', 'unknown').obs('v1', 3, 1)
        with self.with_level(1):
            v = up(h.lines())
        self.assertFalse(any('a start may write HEAD at its format version (0 -> 1, cluster' in f for f in v['findings']), v['findings'])
        self.assertNotEqual(v.get('fail_kind'), 'violation', v)
        self.assertTrue(any('of a build that is not known' in f for f in v['findings']), v['findings'])

    def moved(self, head_gen='4', cli_back_to_old=False):
        # The soak's v05: one build, version 0, an ok move whose answer shows
        # HEAD's gen advanced, version 1 after; no start or commit between.
        h = H()
        if cli_back_to_old:
            h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0)
            h.install('blockvolume', NEW).install('sw-block', NEW).install('sw-block', OLD)
        else:
            h.op('create', 'v1').attach('v1', 'a-v1', NEW).obs('v1', 2, 0)
        h.op('move', 'v1', {'from': 'a-v1', 'to': 'b-v1', 'epoch': 1}, result={'head_gen': head_gen, 'ack_gen': head_gen, 'new_epoch': '2', 'exit': 0})
        h.obs('v1', 4, 1)
        return h

    def test_red_a_move_that_wrote_head_at_level_1_is_a_note(self):
        with self.with_level(1):
            v = up(self.moved().lines())
        self.assertNotEqual(v.get('fail_kind'), 'violation', v)
        self.assertTrue(any('a HEAD writer may write HEAD at its format version' in f and 'move seq' in f for f in v['findings']), v['findings'])

    def test_red_a_move_that_wrote_head_with_no_level_is_not_placed(self):
        v = up(self.moved().lines())
        self.assertNotEqual(v.get('fail_kind'), 'violation', v)
        self.assertTrue(any('the cluster format level is not recorded (during move seq' in f for f in v['findings']), v['findings'])

    def test_red_any_operation_whose_answer_shows_head_gen_advanced_is_a_writer(self):
        # A verb the product declares a writer of the record (here stop, by
        # patching the declaration) whose answer shows the gen advanced.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', NEW).obs('v1', 2, 0)
        h.op('stop', 'v1', result={'head_gen': '3'}).obs('v1', 3, 1)
        with self.with_level(1), mock.patch.object(hc.PRODUCT, 'RECORD_WRITER_VERBS', ('move', 'stop')):
            v = up(h.lines())
        self.assertTrue(any('a HEAD writer may write HEAD at its format version' in f and 'stop seq' in f for f in v['findings']), v['findings'])

    def test_red_a_returned_gen_alone_is_no_evidence_of_a_write(self):
        # An old CLI move answers gen 4, then a new CLI read echoes gen 4: the
        # read wrote nothing, so the only writer is the old move: a FAIL.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0)
        h.install('blockvolume', NEW).install('sw-block', OLD)
        h.op('move', 'v1', {'from': 'a-v1', 'to': 'b-v1', 'epoch': 1}, result={'head_gen': '4', 'new_epoch': '2', 'exit': 0})
        h.install('sw-block', NEW).op('read', 'v1', {'lba': 0}, result={'head_gen': '4'}).obs('v1', 4, 1)
        with self.with_level(1):
            v = up(h.lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('with no ok cut or snapshot of v1 between' in f for f in v['findings']), v['findings'])

    def test_a_move_whose_head_gen_did_not_advance_is_no_writer(self):
        with self.with_level(1):
            v = up(self.moved(head_gen='2').lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('with no ok cut or snapshot of v1 between' in f for f in v['findings']), v['findings'])

    def test_a_move_by_the_old_cli_in_an_upgrade_is_no_writer(self):
        with self.with_level(1):
            v = up(self.moved(cli_back_to_old=True).lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('with no ok cut or snapshot of v1 between' in f for f in v['findings']), v['findings'])

    def test_red_only_a_refused_start_fails(self):
        # A refused attach wrote nothing: no HEAD writer explains the rise.
        with self.with_level(1):
            v = up(self.new_build_start(outcome='refused').lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('turned version' in f for f in v['findings']), v['findings'])


class Fail(unittest.TestCase):
    """One seeded defect per FAIL rule; each must name it."""

    def fails(self, h, text):
        v = up(h.lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertEqual(v['fail_kind'], 'violation', v)
        self.assertTrue(any(text in f for f in v['findings']), (text, v['findings']))
        return v

    def test_version_1_at_a_start_of_the_old_build(self):
        # The old build cannot write the newer format: a rise to 1 across
        # only its start stays a FAIL.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0)
        h.install('blockvolume', NEW).install('sw-block', NEW).install('blockvolume', OLD).attach('v1', 'a-v1', OLD).obs('v1', 3, 1)
        self.fails(h, 'across start seq')

    def test_version_2_at_a_start(self):
        # Only 0 -> 1 is the format the start may write; any other rise at a
        # start stays a FAIL.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0)
        h.install('blockvolume', NEW).install('sw-block', NEW).attach('v1', 'a-v1', NEW).obs('v1', 3, 2)
        self.fails(h, 'across start seq')

    def test_version_1_with_no_commit_between(self):
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).obs('v1', 3, 1)
        self.fails(h, 'no ok cut or snapshot of v1 between')

    def test_version_decreasing(self):
        h = upgraded()
        h.obs('v1', 16, 0)
        self.fails(h, 'head_version decreased')

    def test_old_cli_reading_a_version_1_head(self):
        self.fails(back(seed=lambda h, step: step == 'old cli v1' and bool(h.obs('v1', 15, 1))), 'the old build read a newer HEAD')

    def test_head_gen_changed_across_old_attempts(self):
        self.fails(back(seed=lambda h, step: step == 'new cli v1' and bool(h.obs('v1', 16, 1))), 'HEAD gen changed across the old build')

    def test_old_start_exit_75(self):
        v = self.fails(back(v2_exit=75), 'exit status 75')
        self.assertTrue(any('v2' in f and 'restart loop' in f for f in v['findings'] if 'exit status 75' in f), v['findings'])

    def test_old_start_exit_1(self):
        v = self.fails(back(v1_exits=(1, 78)), 'exit status 1')
        self.assertTrue(any('v1' in f for f in v['findings'] if 'exit status 1' in f), v['findings'])

    def test_old_holder_serving(self):
        self.fails(back(seed=lambda h, step: step == 'old attach v2' and bool(h.attach('v2', 'b-v2', OLD))), 'the old holder served')

    def test_old_holder_on_a_v11_local_store_with_a_version_0_head(self):
        # back=early: HEAD still version 0, the local store already v1.1.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
        h.install('blockvolume', NEW).install('sw-block', NEW).attach('v1', 'a-v1', NEW).obs('v1', 5, 0)
        h.op('kill', 'v1').install('blockvolume', OLD).install('sw-block', OLD).obs('v1', 5, 0)
        h.restart('v1', None, 'unknown', detail='blockvolume exited before serving', exit_status=1, exit_ns=1)
        self.fails(h, 'exit status 1')


class Unknown(unittest.TestCase):
    def unknown(self, h, text):
        v = up(h.lines())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any(text in f for f in v['findings']), (text, v['findings']))
        return v

    def test_a_start_without_its_exit_status(self):
        self.unknown(back(v1_exits=(None, 78)), 'no exit status recorded')

    def test_no_new_cli_observation_after_the_reinstall_before_the_new_start(self):
        v = self.unknown(back(seed=lambda h, step: step == 'new cli v2'), 'v2')
        self.assertTrue(any('HEAD gen across the old build' in f and 'v2' in f for f in v['findings']), v['findings'])

    def test_no_new_cli_observation_before_the_old_install(self):
        # The CLI never renamed in before the old build came back: the
        # observations before are by a CLI whose build the history does not
        # name, so none is the new CLI's.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
        h.install('blockvolume', NEW).attach('v1', 'a-v1', NEW).op('snapshot', 'v1').obs('v1', 6, 1)
        h.op('kill', 'v1').install('blockvolume', OLD).install('sw-block', OLD).obs('v1', refusal=1)
        h.restart('v1', None, 'unknown', detail='x', exit_status=78, exit_ns=1).obs('v1', refusal=1)
        h.install('sw-block', NEW).obs('v1', 6, 1).install('blockvolume', NEW).restart('v1', NEW).obs('v1', 6, 1)
        self.unknown(h, 'no observation by the new CLI before')

    def test_no_observation_with_head_version(self):
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2).op('cut', 'v1').obs('v1', 4)
        self.unknown(h, 'no observation records head_version')

    def test_a_rise_bracketing_only_an_unknown_commit(self):
        self.unknown(back(v1_commit='unknown'), 'not placed')

    def test_a_rise_across_a_commit_then_a_start(self):
        self.unknown(back(v2_restart_after_cut=True), 'not placed')

    def test_an_old_cli_observation_that_answered_nothing(self):
        self.unknown(back(seed=lambda h, step: step == 'old cli v1' and bool(h.obs('v1'))), 'answered neither')


class Coverage(unittest.TestCase):
    def test_no_back_cell_is_not_exercised_never_pass(self):
        v = up(upgraded().lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertEqual(v['fail_kind'], 'coverage', v)
        for item in ('newer-version refusal', 'zero writes', 'start answer'):
            self.assertTrue(any(item in f and 'not exercised' in f for f in v['findings']), (item, v['findings']))

    def test_no_observation_at_all(self):
        h = H()
        self.assertEqual(up(h.lines())['verdict'], 'UNKNOWN')


class RealRun(unittest.TestCase):
    """The real back=after_cut run (see the module docstring)."""

    def lines(self, exits=None):
        recs = [json.loads(l) for l in REAL.read_text(encoding='utf-8').splitlines() if l.strip()]
        if exits:
            # The launcher's exit records of that run, by the start they answer.
            inv = {r['seq']: r for r in recs if r['kind'] == 'invoke'}
            starts = [r for r in recs if r['kind'] == 'complete' and r['outcome'] != 'ok' and r['verb'] in ('attach', 'restart')]
            for r, st in zip(starts, exits):
                r['result'] = dict(r['result'], exit_status=st, exit_ns=1)
                self.assertIn(inv[r['of']]['verb'], ('attach', 'restart'))
        return [json.dumps(r) for r in recs]

    def test_as_recorded(self):
        # Item 1 passes (v1 rose at snapshot s4, v2 at its first cut); item 2
        # passes (five old-CLI shows refused with the typed answer); item 3:
        # v1's HEAD gen is 15 before and after, v2 has no new-CLI observation
        # between the CLI's reinstall and the new holder's attach (UNKNOWN,
        # named); item 4: the three old starts carry no exit status (the
        # history predates it): UNKNOWN each. Item 1b: the run's v1.1
        # candidate predates the fix that makes every v1.1 HEAD write version
        # 1, so snapshot s3 under the new build advanced v1's HEAD and left
        # it version 0: FAIL, the one violation. So FAIL, never PASS.
        v = up(self.lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        viol = [f for f in v['findings'] if hc.kind_of(f) == 'violation']
        self.assertEqual(len(viol), 1, viol)
        self.assertTrue('v1' in viol[0] and 'snapshot seq' in viol[0] and 'not version 1' in viol[0], viol)
        unknown = [f for f in v['findings'] if getattr(f, 'case', None) == 'unknown_unobserved']
        self.assertEqual(sum('no exit status recorded' in f for f in unknown), 3, unknown)
        self.assertEqual(sum('v2' in f and 'HEAD gen across the old build' in f for f in unknown), 1, unknown)
        self.assertFalse(any('v1' in f and 'HEAD gen across the old build' in f for f in unknown), unknown)

    def test_with_the_runs_exit_records(self):
        # The same history with the exit statuses the launcher recorded in
        # that run (attach of v2: 75; both restarts of v1: 1): FAIL naming
        # them; the restarts' build is the installed old blockvolume (they
        # carry no build: the launcher failed before the runner read it).
        v = up(self.lines(exits=(75, 1, 1)))
        self.assertEqual(v['verdict'], 'FAIL', v)
        viol = [f for f in v['findings'] if hc.kind_of(f) == 'violation']
        self.assertEqual(len(viol), 4, viol)   # the three starts, and item 1b's snapshot (above)
        self.assertEqual(sum('not version 1' in f for f in viol), 1, viol)
        self.assertEqual(sum('v2' in f and 'exit status 75' in f for f in viol), 1, viol)
        self.assertEqual(sum('v1' in f and 'exit status 1' in f for f in viol), 2, viol)


class NamedOnly(unittest.TestCase):
    """UP decides the exit code only where a scenario names it."""

    def run_main(self, h, *args):
        import contextlib
        import io
        import tempfile
        with tempfile.NamedTemporaryFile('w', suffix='.jsonl', delete=False, encoding='utf-8') as fh:
            fh.write('\n'.join(h.lines()) + '\n')
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            code = hc.main([fh.name] + list(args))
        Path(fh.name).unlink()
        return code, out.getvalue(), err.getvalue()

    def test_not_required_by_default(self):
        self.assertIn('UP', hc.NAMED_ONLY)
        code, out, err = self.run_main(back(v2_exit=75), '--checkers', 'C0')
        self.assertIn('UP FAIL (not named)', out)
        self.assertNotIn('UP', err)

    def test_named_it_gates(self):
        code, out, err = self.run_main(back(v2_exit=75), '--checkers', 'UP')
        self.assertEqual(code, 1)
        self.assertIn('UP FAIL', err)
        code, out, err = self.run_main(back(), '--checkers', 'UP')
        self.assertEqual(code, 0, (out, err))

    def test_not_a_non_gating_violation_under_only(self):
        code, out, err = self.run_main(back(v2_exit=75), '--checkers', 'C0', '--only')
        self.assertNotIn('UP FAIL (non-gating)', err)

    def test_the_v11_upgrade_scenario_names_it(self):
        text = (Path(__file__).resolve().parent.parent / 'scenarios' / 'v3block' / 'v11-upgrade.yaml').read_text(encoding='utf-8')
        self.assertTrue('checkers: "C0,C1,DUR,UP"' in text, 'v11-upgrade.yaml does not name UP in its checkers')


if __name__ == '__main__':
    unittest.main()
