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

ZERO = hc.ZERO

REAL = Path(__file__).resolve().parent / 'testdata' / 'v11-back-history.jsonl'
OLD = '2a91bfee9909871da2a52961c767e712992f707d'
NEW = '39bcac400827d471c3c9ed1bcea354340675e04a'
NEWER = ('layout: malformed: HEAD written by a newer version: use a newer binary '
         '(version %d; this binary reads only the v1.0 format)')
OPS = {'create': 'VolumeCreate.MarkReady', 'attach': 'HolderInterface.Start', 'restart': 'Env.Restart', 'kill': 'Env.Kill',
       'cut': 'HolderInterface.Commit', 'snapshot': 'SnapshotRemoval.Commit', 'move': 'MoveAdmission.IssueClean',
       'finalize_format': 'FormatGate.Finalize', 'retire_host': 'FormatGate.Retire', 'force_move': 'HolderInterface.ForcedMove',
       'write': 'Guest.Write', 'read': 'Guest.Read', 'delete': 'MoveAdmission.DelMark', 'stop': 'HolderInterface.Stop'}


class H:
    """A synthetic history: records in order, seq and the clock assigned."""

    def __init__(self):
        self.recs = []
        self.offset = 0

    def add(self, r):
        r['seq'] = len(self.recs) + 1
        r['mono_ns'] = r['seq'] * 1000000 + self.offset
        self.recs.append(r)
        return r

    def wait(self, seconds):
        """Let seconds pass on the history's clock before the next record."""
        self.offset += int(seconds * 1000000000)
        return self

    def op(self, verb, vol, args=None, outcome='ok', result=None):
        """An operation of verb on vol (a restart names its volume in args)."""
        v = '' if verb in ('restart', 'kill', 'finalize_format', 'retire_host') else vol
        a = dict(args or {})
        if verb in ('restart', 'kill') and vol != 'blockmaster':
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

    def obs(self, vol, gen=None, version=None, refusal=None, show_error=None, state='', level=None, behind=False, assigned=None, epoch=1,
            upass=None):
        """An observation of vol; level (0 or 1) records the holder's layer
        as the format gate's build reports it (chunk_stats FormatV11 and
        FormatLevelBehindVolume), assigned its /status FormatLevel, upass
        its upgrade compare pass state (chunk_stats UpgradePass.State)."""
        res = {}
        if level is not None:
            res['chunk_stats'] = {'CutSeq': 1, 'FormatV11': bool(level) or behind, 'FormatLevelBehindVolume': behind}
        if upass is not None:
            res.setdefault('chunk_stats', {})['UpgradePass'] = {'State': upass, 'Compared': 0, 'Total': 4}
        if assigned is not None:
            res['format_level'] = assigned
        if gen is not None:
            res['head'] = {'gen': gen, 'epoch': epoch, 'holder': 'a-%s/r1' % vol, 'state': state}
        if version is not None:
            res['head_version'] = version
        if refusal is not None:
            res['show_error'] = {'exit': 1, 'code': 'internal', 'message': NEWER % refusal}
        if show_error is not None:
            res['show_error'] = show_error
        self.add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': vol, 'result': res})
        return self

    def header(self, cell, back=None):
        res = {'product_loop_interval': '', 'upgrade_cell': cell}
        if back is not None:
            res['upgrade_back'] = back
        self.add({'kind': 'observe', 'client': 'runner', 'verb': 'run_header', 'result': res})
        return self

    def finalize(self, outcome='ok', level=1, already=False, hosts=None, detail=None):
        if outcome == 'ok':
            res = {'exit': 0, 'format_level': level, 'already': already}
        elif hosts is not None:
            res = {'exit': 2, 'result': 'refused', 'typed_reason': 'FORMAT_HOSTS_TOO_OLD', 'reason': 'hosts_too_old', 'hosts_too_old': list(hosts),
                   'detail': detail or 'format finalize refused: hosts with a volume or a report do not read format level 1'}
        else:
            res = {'exit': 1, 'detail': detail or 'sw-block: cluster finalize-format: dial: refused'}
        return self.op('finalize_format', '', {}, outcome, res)

    def retire(self, server, outcome='ok'):
        return self.op('retire_host', '', {'server': server}, outcome, {'exit': 0 if outcome == 'ok' else 1})

    def force_move(self, vol, target, dry=True, outcome='refused', detail=None, typed=None):
        res = {'exit': 0 if dry else 1}
        if detail is not None:
            res['detail'] = detail
        if typed is not None:
            res['typed_reason'] = typed
        return self.op('force_move', vol, {'target_host': target, 'target_server': target, 'dry_run': dry, 'request': vol + '-force-1', 'confirm': vol + '@1'}, outcome, res)

    def lines(self):
        return [json.dumps(r) for r in self.recs + [{'seq': len(self.recs) + 1, 'kind': 'end', 'mono_ns': (len(self.recs) + 1) * 1000000 + self.offset}]]


def upgraded(v1_commit='ok', v2_restart_after_cut=False):
    """The upgrade and the first v1.1 commits, as the scenario's clean cell
    runs them (products #933, #942: an upgraded cluster stays at format
    level 0 until the finalize; a holder runs the level it attached at): v1
    made by the old build; the master, holder and CLI upgraded, v1's holder
    attached at level 0 (HEAD version 0); v2 made at level 0 on a-v2 (its
    placement counts for the finalize, product #952); the finalize, v1
    observed before and after it (HEAD unchanged; no host retired, no
    master restart); v1 and v2 each sealed and attached again at level 1; HEAD version 1 at v1's
    snapshot (answered v1_commit) and at v2's first cut (with
    v2_restart_after_cut, its holder restarted between that cut and the
    next observation); v2 moved to host slot 1; v1's holder stopped. The
    holders at level 0 show no compare pass (State ""); each attach at
    level 1 after the seal shows the seeded upgrade."""
    h = H().header('clean')
    h.op('create', 'v1').attach('v1', 'a-v1', OLD)
    h.obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
    h.install('blockmaster', NEW).install('blockvolume', NEW).attach('v1', 'a-v1', NEW)
    h.install('sw-block', NEW).install('v3ctl', NEW)
    h.obs('v1', 6, 0, level=0, upass='')
    h.op('create', 'v2').attach('v2', 'a-v2', NEW).obs('v2', 2, 0, level=0, upass='')
    h.obs('v1', 6, 0, level=0, upass='').finalize('ok').obs('v1', 6, 0, level=0, upass='')
    h.op('move', 'v1', {'from': 'a-v1', 'to': 'a-v1'}).attach('v1', 'a-v1', NEW).obs('v1', 8, 0, level=1, upass='seeded')
    h.op('move', 'v2', {'from': 'a-v2', 'to': 'a-v2'}).attach('v2', 'a-v2', NEW).obs('v2', 4, 0, level=1, upass='seeded')
    h.obs('v1', 11, 0, level=1, upass='seeded').op('snapshot', 'v1', {'name': 's4'}, v1_commit).obs('v1', 15, 1)
    h.obs('v2', 4, 0, level=1, upass='seeded').op('cut', 'v2')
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
    """A record the new build commits follows the level its holder attached
    at: version 1 at level 1 (the first changed commit, a delta cut, on an
    upgraded volume included), version 0 at level 0; no level recorded is
    UNKNOWN, never PASS."""

    def history(self, version_after, gen_after=13, holder=NEW, verb='cut', level=1, behind=False):
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD)
        h.obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
        h.install('blockmaster', NEW).install('blockvolume', NEW).attach('v1', 'a-v1', holder)
        h.install('sw-block', NEW).obs('v1', 11, 1 if behind else 0, level=level, behind=behind)
        h.op(verb, 'v1', {'name': 's3'} if verb == 'snapshot' else None).obs('v1', gen_after, version_after)
        return h

    def test_red_a_version_1_head_committed_at_level_0(self):
        r = up(self.history(1, level=0).lines())
        self.assertEqual(r['verdict'], 'FAIL', r)
        self.assertTrue(any('cut seq' in x and 'attached at format level 0' in x and 'not version 0' in x for x in r['findings']), r['findings'])

    def test_a_version_0_head_committed_at_level_0_passes_this_rule(self):
        r = up(self.history(0, level=0).lines())
        self.assertFalse(any('not version 0' in x or 'not version 1' in x for x in r['findings']), r['findings'])

    def test_no_level_recorded_is_unknown_never_pass(self):
        for version in (0, 1):
            r = up(self.history(version, level=None).lines())
            self.assertFalse(any('not version' in x for x in r['findings']), r['findings'])
            self.assertTrue(any('records the format level it attached at: not judged' in x for x in r['findings']), r['findings'])

    def test_behind_a_version_1_head_is_noted_not_judged_as_level_0(self):
        r = up(self.history(1, level=0, behind=True).lines())
        self.assertFalse(any('not version' in x for x in r['findings']), r['findings'])
        self.assertTrue(any('behind a version-1' in x for x in r['findings']), r['findings'])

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
        r = up(self.history(0, holder=OLD, level=None).lines())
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

    def test_the_version_1_heads_follow_the_finalize_and_a_start_at_level_1(self):
        # The model as the scenario runs it: no observation reads a version-1
        # HEAD before the ok finalize (not already), and each volume's first
        # one follows a start of its holder observed at level 1.
        recs = [json.loads(l) for l in back().lines()]
        fin = [r['seq'] for r in recs if r['kind'] == 'complete' and r.get('verb') == 'finalize_format'
               and r['outcome'] == 'ok' and r['result'].get('already') is False]
        self.assertEqual(len(fin), 1, fin)
        for vol in ('v1', 'v2'):
            first = next(r['seq'] for r in recs if r['kind'] == 'observe' and r.get('volume') == vol and (r['result'].get('head_version') or 0) >= 1)
            self.assertGreater(first, fin[0], vol)
            lvl1 = [r['seq'] for r in recs if r['kind'] == 'observe' and r.get('volume') == vol and fin[0] < r['seq'] < first
                    and pb.attach_level(r) == (1, False)]
            self.assertTrue(lvl1, vol)
        self.assertEqual(up(back().lines())['verdict'], 'PASS')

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

    def recorded_levels(self, level):
        # The level as the history records it: each observation's holder
        # format_level (its latest assignment), no reader patched.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0, assigned=level)
        h.install('blockvolume', NEW).install('sw-block', NEW).attach('v1', 'a-v1', NEW).obs('v1', 3, 1, assigned=level)
        return h

    def test_red_the_recorded_level_1_makes_the_start_a_note(self):
        v = up(self.recorded_levels(1).lines())
        self.assertTrue(any('a HEAD writer may write HEAD at its format version (0 -> 1, cluster format level 1' in f for f in v['findings']), v['findings'])

    def test_red_a_start_with_no_completion_never_earns_the_note(self):
        # Only a completed writer has both stamps: with the new start's
        # completion missing, the closing observation does not stand in.
        h = self.recorded_levels(1)
        inv = [r for r in h.recs if r['kind'] == 'invoke' and r.get('verb') == 'attach'][-1]['seq']
        keep = [r for r in h.recs if r.get('of') != inv]
        new = {r['seq']: n + 1 for n, r in enumerate(keep)}
        for r in keep:
            r['seq'] = new[r['seq']]
            if 'of' in r:
                r['of'] = new[r['of']]
        h.recs = keep
        v = up(h.lines())
        self.assertFalse(any('a HEAD writer may write HEAD at its format version (0 -> 1, cluster' in f for f in v['findings']), v['findings'])
        self.assertNotEqual(v.get('fail_kind'), 'violation', v)
        self.assertTrue(any('so not placed' in f for f in v['findings']), v['findings'])

    def test_red_the_recorded_level_0_fails_the_start(self):
        v = up(self.recorded_levels(0).lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('at cluster format level 0' in f for f in v['findings']), v['findings'])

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

    def test_old_start_exit_75_never_served(self):
        # The grant gate: v1.0.2 gets no line at level 1 and exits on its
        # assignment timeout (75). It never served and wrote nothing: the
        # design (docs/releases/v1.1.md: a retryable exit its unit restarts
        # until its start limit). Noted, not a violation.
        v = up(back(v2_exit=75).lines())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('v2' in f and 'exit status 75' in f and 'never served' in f for f in v['findings']), v['findings'])

    def test_old_start_exit_1_never_served(self):
        # The store marker: v1.0.2 refuses a v1.1 local store ("invalid
        # superblock") and exits 1. Never served: noted.
        v = up(back(v1_exits=(1, 1)).lines())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('v1' in f and 'exit status 1' in f and 'never served' in f for f in v['findings']), v['findings'])

    def test_red_an_old_start_that_changed_head_then_exited(self):
        # The old holder on v2 exited 78, but HEAD's gen moved across it
        # (the new CLI reads gen 7 where it read 6): it took effect.
        v = self.fails(back(seed=lambda h, step: step == 'new cli v2' and bool(h.obs('v2', 7, 1, state='detached'))), 'took effect before it exited')
        self.assertTrue(any('v2' in f and 'took effect' in f for f in v['findings']), v['findings'])

    def test_an_old_start_with_an_exit_and_no_bracketing_observation_is_unknown(self):
        # No new-CLI observation of v2 after the old attempts: only the
        # exit, not the effect, is known: UNKNOWN.
        v = up(back(seed=lambda h, step: step == 'new cli v2').lines())
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('v2' in f and 'start seq' in f and 'whether it took effect is not known' in f for f in v['findings']), v['findings'])

    def test_a_competing_new_start_not_proven_effect_free_is_unknown(self):
        # The old holder on v2 exited, then a new-build start of v2 answered
        # unknown (it may have claimed HEAD before timing out), then the
        # record's gen is higher: the change is not attributed to the old
        # start: UNKNOWN, no violation.
        def seed(h, step):
            if step == 'old attach v2':
                h.attach('v2', 'b-v2', OLD, 'unknown', detail='blockvolume exited before serving', exit_status=78, exit_ns=1)
                h.attach('v2', 'b-v2', NEW, 'unknown', detail='timeout')
                return True
            if step == 'new cli v2':
                h.obs('v2', 7, 1, state='detached')
                return True
            return False
        v = up(back(seed=seed).lines())
        self.assertFalse(any('took effect before it exited' in f for f in v['findings']), v['findings'])
        self.assertEqual([f for f in v['findings'] if hc.kind_of(f) == 'violation'], [], v['findings'])
        self.assertTrue(any('v2' in f and 'whether it took effect is not known' in f for f in v['findings']), v['findings'])

    def test_old_holder_serving(self):
        self.fails(back(seed=lambda h, step: step == 'old attach v2' and bool(h.attach('v2', 'b-v2', OLD))), 'the old holder served')

    def test_old_holder_on_a_v11_local_store_with_a_version_0_head(self):
        # The old build put back after the new build attached at level 1
        # (after the ok finalize), before its first commit: HEAD still
        # version 0, the local store already v1.1.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
        h.install('blockvolume', NEW).install('sw-block', NEW).finalize('ok').attach('v1', 'a-v1', NEW).obs('v1', 5, 0)
        h.op('kill', 'v1').install('blockvolume', OLD).install('sw-block', OLD).obs('v1', 5, 0)
        h.restart('v1', None, 'unknown', detail='blockvolume exited before serving', exit_status=1, exit_ns=1).obs('v1', 5, 0)
        v = up(h.lines())
        self.assertFalse(any(hc.kind_of(f) == 'violation' and 'start seq' in f for f in v['findings']), v['findings'])
        self.assertTrue(any('exit status 1' in f and 'never served' in f for f in v['findings']), v['findings'])
        h.restart('v1', None, 'ok')
        self.fails(h, 'the old holder served')


class RowTwoOnly(unittest.TestCase):
    """A run whose header declares no back cell (upgrade_back "", gate row
    2): items 2-4 are not applicable, not unexercised, so the row-2 cell can
    PASS; no declaration keeps them coverage."""

    def model(self, back):
        h = upgraded()
        h.recs[0]['result']['upgrade_back'] = back
        return h

    def test_a_declared_row_2_run_passes(self):
        v = up(self.model('').lines())
        self.assertEqual(v['verdict'], 'PASS', v)
        for item in ('item 2', 'item 3', 'item 4'):
            self.assertTrue(any(item in f and 'not applicable: the run declares no back cell' in f for f in v['findings']), (item, v['findings']))

    def test_no_declaration_stays_coverage(self):
        v = up(upgraded().lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertEqual(v['fail_kind'], 'coverage', v)

    def test_a_declared_back_cell_without_one_stays_coverage(self):
        v = up(self.model('after_cut').lines())
        self.assertEqual(v['fail_kind'], 'coverage', v)

    def test_a_declared_row_2_run_that_holds_a_back_cell_is_judged(self):
        # The declaration does not excuse a back cell the history holds: the
        # old holder serving still FAILS.
        h = back(seed=lambda h, step: step == 'old attach v2' and bool(h.attach('v2', 'b-v2', OLD)))
        h.recs[0]['result']['upgrade_back'] = ''
        v = up(h.lines())
        self.assertTrue(any('the old holder served' in f for f in v['findings']), v['findings'])


class StartWithExitRecord(unittest.TestCase):
    """C0 (and C6, one resolution): an exit record alone does not show a
    start had no effect (the launcher polls; a HEAD claim, a brief serve or
    a fence can lie between its polls). An unknown holder start with an
    exit record is resolved only when the observations bracketing it show
    HEAD's gen unchanged and no read or write served between them; else it
    is judged as before (unresolved)."""

    def c0(self, exit_status=1, after=None):
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0)
        h.op('kill', 'v1').install('blockvolume', OLD)
        res = {'detail': 'start: m0-own: blockvolume-a-v1 (pid 7, start 8) is not running as launched'}
        if exit_status is not None:
            res.update(exit_status=exit_status, exit_ns=1)
        h.restart('v1', None, 'unknown', **res)
        if after:
            after(h)
        return hc.check(h.lines())['C0']

    def unresolved(self, v):
        return any('outcome unknown: restart' in f for f in v['findings'])

    def test_an_exited_start_with_nothing_changed_is_resolved(self):
        for st in (1, 75):
            v = self.c0(st, after=lambda h: h.obs('v1', 2, 0))
            self.assertFalse(self.unresolved(v), (st, v['findings']))

    def test_an_exit_record_alone_is_not_resolved(self):
        self.assertTrue(self.unresolved(self.c0(1)))

    def test_red_a_claim_then_exit_is_not_resolved(self):
        self.assertTrue(self.unresolved(self.c0(1, after=lambda h: h.obs('v1', 3, 0))))

    def test_red_a_read_served_then_exit_is_not_resolved(self):
        def after(h):
            h.op('read', 'v1', {'lba': 0}, 'ok', {'sha256': ZERO}).obs('v1', 2, 0)
        self.assertTrue(self.unresolved(self.c0(1, after=after)))

    def test_no_exit_status_stays_unresolved(self):
        self.assertTrue(self.unresolved(self.c0(None, after=lambda h: h.obs('v1', 2, 0))))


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
        # history predates it): UNKNOWN each. Item 1b: the run's builds
        # predate the format gate, so no observation records the level a
        # holder attached at: each of the new build's three changed commits
        # (snapshots s3 and s4 of v1, v2's first cut) is UNKNOWN, named, and
        # none is judged (s3 left v1's HEAD version 0, which judged at level
        # 1 was this history's one violation before the gate). So UNKNOWN,
        # never PASS.
        v = up(self.lines())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        viol = [f for f in v['findings'] if hc.kind_of(f) == 'violation']
        self.assertEqual(viol, [])
        unknown = [f for f in v['findings'] if getattr(f, 'case', None) == 'unknown_unobserved']
        self.assertEqual(sum('records the format level it attached at: not judged' in f for f in unknown), 3, unknown)
        self.assertEqual(sum('no exit status recorded' in f for f in unknown), 3, unknown)
        self.assertEqual(sum('v2' in f and 'HEAD gen across the old build' in f for f in unknown), 1, unknown)
        self.assertFalse(any('v1' in f and 'HEAD gen across the old build' in f for f in unknown), unknown)

    def test_with_the_runs_exit_records(self):
        # The same history with the exit statuses the launcher recorded in
        # that run (attach of v2: 75; both restarts of v1: 1): none served,
        # each noted with its status, no violation (item 1b's unknowns keep
        # it UNKNOWN); the restarts' build is the installed old blockvolume
        # (they carry no build: the launcher failed before the runner read it).
        # v1's two restarts are bracketed by the new CLI's observations with
        # HEAD gen 15 unchanged: never served. v2's attach is not (that run
        # has no new-CLI observation of v2 before the new holder's attach):
        # its exit is known, its effect not: UNKNOWN.
        v = up(self.lines(exits=(75, 1, 1)))
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertEqual([f for f in v['findings'] if hc.kind_of(f) == 'violation'], [])
        self.assertEqual(sum('v2' in f and 'exit status 75' in f and 'whether it took effect is not known' in f for f in v['findings']), 1, v['findings'])
        self.assertEqual(sum('v1' in f and 'exit status 1' in f and 'never served' in f for f in v['findings']), 2, v['findings'])


def back_early(new_start_seed=None, old_outcome='ok', **old_res):
    """The old build put back on v1 after one ok start of the new build,
    HEAD still version 0: new_start_seed(h) adds the level evidence of that
    start (an observation, a finalize before it); the old start answers
    old_outcome."""
    h = H()
    h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
    h.install('blockmaster', NEW).install('blockvolume', NEW).install('sw-block', NEW)
    (new_start_seed or (lambda h: h.attach('v1', 'a-v1', NEW).obs('v1', 5, 0)))(h)
    h.op('kill', 'v1').install('blockvolume', OLD).install('sw-block', OLD).obs('v1', 5, 0)
    h.restart('v1', None, old_outcome, **old_res)
    return h


class Item4Level(unittest.TestCase):
    """Item 4 by the level the new build attached the local store at: v1.1
    only at level 1 (an observation of that start, else an ok finalize
    before it); at level 0 a v1.0 store and the old build's start a
    rollback; no evidence UNKNOWN."""

    def v(self, h):
        return up(h.lines())

    def test_back_early_at_level_0_an_ok_old_start_is_a_rollback(self):
        v = self.v(back_early(lambda h: h.attach('v1', 'a-v1', NEW).obs('v1', 5, 0, level=0)))
        self.assertEqual([f for f in v['findings'] if hc.kind_of(f) == 'violation'], [], v['findings'])
        self.assertFalse(any('start seq' in f and 'of the old build on' in f and 'a rollback' not in f for f in v['findings']), v['findings'])
        self.assertTrue(any('a rollback' in f for f in v['findings']), v['findings'])

    def test_red_finalize_then_new_attach_then_old_served(self):
        v = self.v(back_early(lambda h: h.finalize('ok').attach('v1', 'a-v1', NEW).obs('v1', 5, 0)))
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('the old holder served' in f and 'v1.1 local store' in f and 'the ok finalize seq' in f for f in v['findings']), v['findings'])

    def test_red_level_1_observed_then_old_served(self):
        v = self.v(back_early(lambda h: h.attach('v1', 'a-v1', NEW).obs('v1', 5, 0, level=1)))
        self.assertTrue(any('the old holder served' in f and 'observation of its attach level' in f for f in v['findings']), v['findings'])

    def test_assigned_level_0_is_a_rollback(self):
        v = self.v(back_early(lambda h: h.attach('v1', 'a-v1', NEW).obs('v1', 5, 0, assigned=0)))
        self.assertFalse(any('the old holder served' in f for f in v['findings']), v['findings'])

    def test_no_level_evidence_is_unknown_never_judged(self):
        for res in ({'outcome': 'ok'}, {'outcome': 'unknown', 'exit_status': 1, 'exit_ns': 1}):
            v = self.v(back_early(old_outcome=res.pop('outcome'), **res))
            self.assertFalse(any('the old holder served' in f or 'exit status 1' in f for f in v['findings']), v['findings'])
            self.assertTrue(any('whose format level the history does not tell' in f for f in v['findings']), v['findings'])
            self.assertNotEqual(v['verdict'], 'PASS', v)

    def test_a_finalize_after_the_new_start_tells_nothing(self):
        v = self.v(back_early(lambda h: h.attach('v1', 'a-v1', NEW).obs('v1', 5, 0).finalize('ok')))
        self.assertTrue(any('whose format level the history does not tell' in f for f in v['findings']), v['findings'])


class NoRiseWithoutTheGate(unittest.TestCase):
    """4b: on a volume the old build started first, the first version-1
    record follows an ok finalize."""

    def history(self, fin=None, level=1):
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
        h.install('blockmaster', NEW).install('blockvolume', NEW).install('sw-block', NEW)
        if fin == 'ok':
            h.finalize('ok')
        elif fin == 'unknown':
            h.finalize('unknown')
        h.attach('v1', 'a-v1', NEW).obs('v1', 6, 0, level=level).op('snapshot', 'v1', {'name': 's1'}).obs('v1', 8, 1)
        return h

    def test_red_a_rise_with_no_finalize(self):
        v = up(self.history().lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('with no ok finalize before it: the format moved without the gate' in f for f in v['findings']), v['findings'])

    def test_a_rise_after_the_ok_finalize(self):
        v = up(self.history('ok').lines())
        self.assertFalse(any('without the gate' in f for f in v['findings']), v['findings'])
        self.assertTrue(any('after the ok finalize seq' in f for f in v['findings']), v['findings'])

    def test_a_finalize_answered_unknown_is_unknown(self):
        v = up(self.history('unknown').lines())
        self.assertFalse(any('no ok finalize before it: the format moved' in f for f in v['findings']), v['findings'])
        self.assertTrue(any('whether the format moved without the gate is not known' in f for f in v['findings']), v['findings'])

    def test_a_build_before_the_gate_is_unknown(self):
        v = up(self.history(level=None).lines())
        self.assertFalse(any('no ok finalize before it: the format moved' in f for f in v['findings']), v['findings'])
        self.assertTrue(any('a build before the format gate' in f for f in v['findings']), v['findings'])

    def test_a_volume_the_new_build_started_first_is_not_judged(self):
        h = H()
        h.op('create', 'v0').attach('v0', 'a-v0', OLD).obs('v0', 2, 0)
        h.install('blockvolume', NEW).install('sw-block', NEW)
        h.op('create', 'v2').attach('v2', 'a-v2', NEW).obs('v2', 2, 0, level=1).op('cut', 'v2').obs('v2', 4, 1)
        v = up(h.lines())
        self.assertFalse(any('v2' in f and 'gate' in f for f in v['findings']), v['findings'])


A1, A2 = 'a' * 64, 'b' * 64


def rollback(old_outcome='ok', level=0, cli=('read',), read=A2, **old_res):
    """back=early as the scenario runs it, at level 0: v1 made and written
    by the old build (cut); the master and holder upgraded, the new build
    attached at level 0 (level: what an observation of that start records;
    None: no level evidence), a write by it; the holder stopped; the old
    holder and CLI installed again; the old CLI observes v1 (cli: 'read' a
    readable version-0 HEAD, 'newer' the newer-version refusal, 'error'
    another error); the old holder starts (old_outcome) and v1 is read
    (read: the content returned); the new build back, v1 read again."""
    h = H()
    h.op('create', 'v1').attach('v1', 'a-v1', OLD).op('write', 'v1', {'lba': 0, 'sha256': A1}).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
    h.install('blockmaster', NEW).install('blockvolume', NEW).attach('v1', 'a-v1', NEW).install('sw-block', NEW)
    h.obs('v1', 5, 0, level=level) if level is not None else h.obs('v1', 5, 0)
    h.op('write', 'v1', {'lba': 0, 'sha256': A2})
    h.op('kill', 'v1', {'signal': 'TERM'}).install('blockvolume', OLD).install('sw-block', OLD)
    for c in cli:
        if c == 'read':
            h.obs('v1', 5)
        elif c == 'newer':
            h.obs('v1', refusal=1)
        else:
            h.obs('v1', show_error={'exit': 1, 'code': 'internal', 'message': 'layout: malformed: HEAD: bad'})
    h.restart('v1', None, old_outcome, **old_res)
    if old_outcome == 'ok':
        h.op('read', 'v1', {'lba': 0}, 'ok', {'sha256': read})
    h.op('kill', 'v1').install('blockvolume', NEW).install('sw-block', NEW).restart('v1', NEW).obs('v1', 6, 0)
    h.op('read', 'v1', {'lba': 0}, 'ok', {'sha256': A2})
    return h


class RollbackLevel0(unittest.TestCase):
    """4r: the old build back on what the new build left at level 0 is a
    rollback, judged positively: it serves, the old CLI reads the version-0
    HEAD, the reads after it match; items 2-4 are then not applicable."""

    def test_a_level_0_rollback_passes_overall(self):
        v = up(rollback().lines())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('a rollback: served; the old CLI read the version-0 HEAD' in f for f in v['findings']), v['findings'])
        for item in ('item 2', 'item 3', 'item 4'):
            self.assertTrue(any(item in f and 'not applicable at level 0' in f for f in v['findings']), (item, v['findings']))

    def test_red_the_old_start_refused(self):
        v = up(rollback(old_outcome='refused', detail='refused').lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertEqual(v['fail_kind'], 'violation', v)
        self.assertTrue(any('a rollback: answered refused' in f for f in v['findings']), v['findings'])

    def test_no_level_evidence_is_unknown(self):
        v = up(rollback(level=None).lines())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('whose format level the history does not tell' in f for f in v['findings']), v['findings'])

    def test_red_the_old_cli_refuses_the_version_0_head(self):
        v = up(rollback(cli=('newer',)).lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('refused the version-0 HEAD as newer' in f for f in v['findings']), v['findings'])

    def test_red_the_old_cli_cannot_read_the_head(self):
        v = up(rollback(cli=('error',)).lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('it must read the version-0 HEAD' in f for f in v['findings']), v['findings'])

    def test_red_a_read_after_the_rollback_does_not_match(self):
        v = up(rollback(read='c' * 64).lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('not an acknowledged content' in f for f in v['findings']), v['findings'])

    def test_not_exercised_without_an_old_cli_read(self):
        v = up(rollback(cli=()).lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertEqual(v['fail_kind'], 'coverage', v)
        self.assertTrue(any('item 4r) not exercised' in f and 'no observation by the old CLI' in f for f in v['findings']), v['findings'])

    def test_the_back_early_clean_run_passes_end_to_end(self):
        # As the scenario runs back=early in cell clean: the rollback at
        # level 0, then the finalize, v1 sealed and attached at level 1 (the
        # seeded upgrade), a snapshot: HEAD version 1.
        h = H().header('clean')
        h.recs.extend(rollback().recs)
        for i, r in enumerate(h.recs):
            r['seq'], r['mono_ns'] = i + 1, (i + 1) * 1000000
        # The rollback's records were renumbered: re-point each complete at its invoke.
        invs = [r for r in h.recs if r['kind'] == 'invoke']
        comps = [r for r in h.recs if r['kind'] == 'complete']
        for inv, comp in zip(invs, comps):
            comp['of'] = inv['seq']
        h.finalize('ok').op('move', 'v1', {'from': 'a-v1', 'to': 'a-v1'}).attach('v1', 'a-v1', NEW)
        h.obs('v1', 7, 0, level=1, upass='seeded').op('snapshot', 'v1', {'name': 's4'}).obs('v1', 9, 1, level=1, upass='seeded')
        v = up(h.lines())
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_at_level_1_it_is_no_rollback(self):
        # The same history with the new build's start at level 1: a v1.1
        # local store, the old start must refuse (item 4).
        v = up(rollback(level=1).lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('the old holder served' in f for f in v['findings']), v['findings'])
        self.assertFalse(any('a rollback' in f for f in v['findings']), v['findings'])


HELD = 'in_progress: in_progress: upgrade_compare compared 1 of 4 chunks (cursor 1); kept: true'
# The executor's record of the held answer at the pin: the error body's typed
# code as result.code (declared.DecodeErrorBody), beside the detail text.
HELD_RESULT = {'detail': HELD, 'code': 'in_progress'}


def unclean_cell(seed=None):
    """The unclean cell's store upgrade, as the scenario runs it: v1 made by
    the old build with a write not cut, killed; the new build relaunched at
    level 0 (no pass); the finalize; round d2 written, the holder killed and
    relaunched at level 1: the compare pass runs; the cut at once is held
    (in_progress); the pass done; the next cut ok (version 1). seed(h, step)
    may replace a step."""
    seed = seed or (lambda h, step: False)
    h = H().header('unclean')
    h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
    h.op('kill', 'v1').install('blockmaster', NEW).install('blockvolume', NEW).restart('v1', NEW)
    h.install('sw-block', NEW).install('v3ctl', NEW)
    if not seed(h, 'level 0 obs'):
        h.obs('v1', 4, 0, level=0, upass='')
    h.finalize('ok')
    h.op('kill', 'v1').restart('v1', NEW)
    if not seed(h, 'held cut'):
        h.op('cut', 'v1', None, 'unknown', dict(HELD_RESULT))
    if not seed(h, 'running obs'):
        h.obs('v1', 4, 0, level=1, upass='running')
    if not seed(h, 'done obs'):
        h.obs('v1', 4, 0, level=1, upass='done')
    h.op('cut', 'v1')
    if not seed(h, 'cut obs'):
        h.obs('v1', 6, 1, level=1, upass='done')
    return h


class UpgradePass(unittest.TestCase):
    """1c: no compare pass at level 0; at level 1 after the finalize the
    seeded upgrade (clean) or the compare pass (unclean), which holds every
    commit until it ends, typed in_progress."""

    PASS_TEXTS = ('no pass runs', 'a commit while the pass runs', 'held by the upgrade compare pass (in_progress) after',
                  'compare pass failed', 'row 2 (clean)', 'row 2 (unclean)')

    def findings(self, h):
        return up(h.lines())['findings']

    def has(self, h, text):
        f = self.findings(h)
        self.assertTrue(any(text in x for x in f), (text, f))
        return f

    def test_the_unclean_cell_passes_1c(self):
        f = self.findings(unclean_cell())
        self.assertFalse(any(t in x for t in self.PASS_TEXTS for x in f), f)
        self.assertTrue(any('held by the upgrade compare pass (in_progress)' in x for x in f), f)
        self.assertTrue(any('1c: 0 observation(s) at level 1 with the seeded upgrade, 3 with the compare pass; 1 commit(s) held by it' in x
                            for x in f), f)

    def test_the_clean_cell_passes_1c(self):
        f = self.findings(back())
        self.assertFalse(any(t in x for t in self.PASS_TEXTS for x in f), f)

    def test_red_a_pass_at_level_0(self):
        v = up(unclean_cell(seed=lambda h, s: s == 'level 0 obs' and bool(h.obs('v1', 4, 0, level=0, upass='running'))).lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('attached at format level 0 with the upgrade compare pass running' in x for x in v['findings']), v['findings'])

    def test_red_an_ok_commit_while_the_pass_runs(self):
        self.has(unclean_cell(seed=lambda h, s: s == 'cut obs' and bool(h.obs('v1', 6, 1, level=1, upass='running'))),
                 'a commit while the pass runs')

    def test_red_held_after_the_pass_ended(self):
        def seed(h, s):
            if s == 'held cut':
                h.obs('v1', 4, 0, level=1, upass='done').op('cut', 'v1', None, 'unknown', dict(HELD_RESULT))
                return True
            return False
        self.has(unclean_cell(seed=seed), 'after observation seq')

    def test_red_held_at_level_0(self):
        def seed(h, s):
            if s == 'level 0 obs':
                h.obs('v1', 4, 0, level=0, upass='').op('cut', 'v1', None, 'unknown', dict(HELD_RESULT))
                return True
            return False
        self.has(unclean_cell(seed=seed), 'its holder attached at format level 0 (started seq')

    def test_red_a_failed_pass(self):
        self.has(unclean_cell(seed=lambda h, s: s == 'done obs' and bool(h.obs('v1', 4, 0, level=1, upass='failed'))),
                 'compare pass failed')

    def test_red_unclean_without_the_compare_pass(self):
        def seed(h, s):
            if s in ('running obs', 'done obs'):
                h.obs('v1', 4, 0, level=1, upass='seeded')
                return True
            if s == 'cut obs':
                h.obs('v1', 6, 1, level=1, upass='seeded')
                return True
            return False
        v = up(unclean_cell(seed=seed).lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any('row 2 (unclean) not exercised' in x for x in v['findings']), v['findings'])

    def test_red_clean_without_the_seeded_upgrade(self):
        h = upgraded()
        for r in h.recs:
            p = ((r.get('result') or {}).get('chunk_stats') or {}).get('UpgradePass')
            if p and p['State'] == 'seeded':
                p['State'] = 'none'
        self.has(h, 'row 2 (clean) not exercised')

    def test_a_held_commit_with_no_observation_of_the_pass_is_unknown(self):
        def seed(h, s):
            if s in ('running obs', 'done obs'):
                return True
            if s == 'cut obs':
                h.obs('v1', 6, 1)
                return True
            return False
        f = self.has(unclean_cell(seed=seed), 'shows the pass: not judged')
        self.assertFalse(any('after observation seq' in x for x in f), f)

    def test_the_reader(self):
        self.assertEqual(pb.upgrade_pass({'result': {'chunk_stats': {'UpgradePass': {'State': 'running'}}}}), 'running')
        self.assertEqual(pb.upgrade_pass({'result': {'chunk_stats': {'UpgradePass': {'State': ''}}}}), '')
        for st in (None, {}, {'UpgradePass': None}, {'UpgradePass': {'State': 1}}, {'UpgradePass': {}}):
            self.assertIsNone(pb.upgrade_pass({'result': {'chunk_stats': st}}), st)
        self.assertTrue(pb.upgrade_pass_held({'outcome': 'unknown', 'result': dict(HELD_RESULT)}))
        self.assertTrue(pb.upgrade_pass_held({'outcome': 'unknown', 'result': {'code': 'in_progress'}}))   # the code alone
        for c in (None, {'outcome': 'ok', 'result': dict(HELD_RESULT)}, {'outcome': 'unknown', 'result': {'detail': 'host_slot_busy: x', 'code': 'host_slot_busy'}},
                  {'outcome': 'unknown', 'result': {'detail': 'exit 1 without an error body in_progress: '}},
                  {'outcome': 'unknown', 'result': {}}, {'outcome': 'unknown', 'result': {'code': 'IN_PROGRESS'}}):
            self.assertFalse(pb.upgrade_pass_held(c), c)

    def test_red_the_detail_text_alone_is_not_the_hold(self):
        # A held answer recorded with only its "<code>: <message>" detail and
        # no typed code (an executor before result.code, or a text that says
        # in_progress) is not the hold: only result.code is read.
        self.assertFalse(pb.upgrade_pass_held({'outcome': 'unknown', 'result': {'detail': HELD}}))
        self.assertFalse(pb.upgrade_pass_held({'outcome': 'unknown', 'result': {'detail': HELD, 'code': 'remote_unavailable'}}))


TOO_OLD = ('move target node "%s" reads format level 0 (the lowest of its processes); '
           "the cluster's format level is 1 (binary_too_old)")
NO_REPORT = "move target node \"%s\" has not reported its format read level; the cluster's format level is 1"


def rolling(seed=None):
    """The rolling cell (gate row 5), as the scenario runs it: the master
    and the CLI on the new build; v1 made by the old build on a-v1, its
    holder upgraded in place (the seal and move to its own host, the new
    build at level 0), a version-0 commit, then a clean move to b-v1 on the
    old build; v2 made on a-v2 by the new build (level 0), a commit, then a
    failover to b-v2 where the old build starts it. The old build starts
    only on hosts the volume has not run on. No finalize. seed(h, step) may
    replace a step."""
    seed = seed or (lambda h, step: False)
    h = H().header('rolling')
    h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
    h.install('blockmaster', NEW).install('sw-block', NEW).install('v3ctl', NEW)
    h.op('move', 'v1', {'from': 'a-v1', 'to': 'a-v1'}).attach('v1', 'a-v1', NEW).obs('v1', 6, 0, level=0, assigned=0, epoch=2)
    if not seed(h, 'v1 new cut'):
        h.op('cut', 'v1').obs('v1', 8, 0, level=0, assigned=0, epoch=2)
    h.op('move', 'v1', {'from': 'a-v1', 'to': 'b-v1'})
    if not seed(h, 'v1 old start'):
        h.attach('v1', 'b-v1', OLD)
    h.obs('v1', 10, 0, epoch=3)
    h.op('create', 'v2').attach('v2', 'a-v2', NEW).obs('v2', 2, 0, level=0, assigned=0)
    h.op('cut', 'v2').obs('v2', 4, 0, level=0, assigned=0)
    h.op('kill', 'v2')
    if not seed(h, 'failover preview'):
        h.force_move('v2', 'b-v2', True, 'refused', detail='forced move not admitted')
    h.force_move('v2', 'b-v2', True, 'ok').force_move('v2', 'b-v2', False, 'ok')
    h.attach('v2', 'b-v2', OLD).obs('v2', 5, 0, epoch=2)
    return h


def finalize_cell(seed=None):
    """The finalize cell (gate row 6), as the scenario runs it on product
    #939 (typed answers) and #952 (the finalize counts hosts with work or a
    last reported level, kept durably): v1 made by the old build on a-v1 and
    moved to b-v1 on the old build; v2 made on a-v2 by the new build (level
    0); the finalize refused with the typed hosts refusal naming b-v1
    (serving v1 on the old build) and a-v1 (its old holder ended moments
    before); v1's holder upgraded in place on b-v1 (level 0, a version-0
    cut); a wait past the freshness window (no retire); the finalize ok,
    then already; v1 and v2 attached again at
    level 1 and cut (version 1); the master restarted, the finalize already;
    a typed dry run of a move of v1 to a-v1 (no old holder runs there),
    refused with no typed reason. seed(h, step) may replace a step."""
    seed = seed or (lambda h, step: False)
    h = H().header('finalize')
    h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
    h.install('blockmaster', NEW).install('sw-block', NEW).install('v3ctl', NEW)
    h.op('create', 'v2').attach('v2', 'a-v2', NEW).obs('v2', 2, 0, level=0, assigned=0).op('cut', 'v2').obs('v2', 4, 0, level=0, assigned=0)
    h.op('move', 'v1', {'from': 'a-v1', 'to': 'b-v1'}).attach('v1', 'b-v1', OLD).obs('v1', 6, 0, epoch=2)
    if not seed(h, 'first finalize'):
        h.finalize('refused', hosts=['a-v1', 'b-v1'])
    h.op('move', 'v1', {'from': 'b-v1', 'to': 'b-v1'}).attach('v1', 'b-v1', NEW).obs('v1', 8, 0, level=0, assigned=0, epoch=3)
    h.op('cut', 'v1').obs('v1', 10, 0, level=0, assigned=0, epoch=3)
    if not seed(h, 'wait'):
        h.wait(35)   # past the freshness window: the old holders' reports are stale
    if not seed(h, 'ok finalize'):
        h.finalize('ok')
    h.finalize('ok', already=True)
    h.op('move', 'v1', {'from': 'b-v1', 'to': 'b-v1'}).attach('v1', 'b-v1', NEW)
    if not seed(h, 'v1 level obs'):
        h.obs('v1', 12, 0, level=1, assigned=1, epoch=4)
    h.op('cut', 'v1')
    if not seed(h, 'v1 cut obs'):
        h.obs('v1', 14, 1, level=1, assigned=1, epoch=4)
    h.op('move', 'v2', {'from': 'a-v2', 'to': 'a-v2'}).attach('v2', 'a-v2', NEW).obs('v2', 6, 0, level=1, assigned=1, epoch=2)
    h.op('cut', 'v2').obs('v2', 8, 1, level=1, assigned=1, epoch=2)
    h.op('restart', 'blockmaster', {'process': 'blockmaster'}, result={'build': NEW})
    if not seed(h, 'after restart'):
        h.finalize('ok', already=True)
    h.obs('v1', 14, 1, level=1, assigned=1, epoch=4)
    if not seed(h, 'preview'):
        h.force_move('v1', 'a-v1', True, 'refused', detail='forced move not admitted')
    h.obs('v1', 14, 1, level=1, assigned=1, epoch=4).obs('v2', 8, 1, level=1, assigned=1, epoch=2)
    return h


def old_holder_move(outcome='refused', typed='BINARY_TOO_OLD', detail='refused by the master (nothing moved)', end_old=False, after_epoch=1):
    """A forced move after the ok finalize to a host where an old holder
    runs (a-v1, v1 started there by the old build, ok, not stopped), or,
    with end_old, to the same host after v1's holder was killed (emptied:
    its live report expires; the move is not judged). v2 is the volume
    moved; its HEAD's epoch after the move is after_epoch."""
    h = H().header('finalize')
    h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0)
    h.install('blockmaster', NEW).install('sw-block', NEW)
    h.op('create', 'v2').attach('v2', 'b-v2', NEW).obs('v2', 2, 0, level=0, assigned=0)
    if end_old:
        h.op('kill', 'v1')
    h.finalize('ok').obs('v2', 2, 0, level=0, assigned=1)
    h.force_move('v2', 'a-v1', False, outcome, detail=detail, typed=typed)
    h.obs('v2', 2, 0, epoch=after_epoch)
    return h


class FormatGateRefusal(unittest.TestCase):
    """The format gate's typed answers (product #939): the typed reason an
    answer carries, the hosts of the finalize's typed refusal; never a
    text. And the levels an observation records."""

    def test_typed_reason(self):
        self.assertEqual(pb.typed_reason({'result': {'typed_reason': 'BINARY_TOO_OLD'}}), 'BINARY_TOO_OLD')
        for c in (None, {}, {'result': {}}, {'result': {'typed_reason': ''}}, {'result': {'typed_reason': 1}},
                  {'result': {'detail': 'move target node "b-v1" reads format level 0 (the lowest of its processes); '
                                        "the cluster's format level is 1 (binary_too_old)"}}):
            self.assertIsNone(pb.typed_reason(c), c)

    def test_finalize_refused_hosts(self):
        ok = {'outcome': 'refused', 'result': {'typed_reason': 'FORMAT_HOSTS_TOO_OLD', 'hosts_too_old': ['b-v1']}}
        self.assertEqual(pb.finalize_refused_hosts(ok), ['b-v1'])
        for c in (None, dict(ok, outcome='unknown'), {'outcome': 'refused', 'result': {'hosts_too_old': ['b-v1'], 'reason': 'hosts_too_old',
                  'detail': 'format finalize refused: registered hosts do not read format level 1: b-v1 (no report)'}},
                  {'outcome': 'refused', 'result': {'typed_reason': 'Unavailable', 'hosts_too_old': ['b-v1']}},
                  {'outcome': 'refused', 'result': {'typed_reason': 'FORMAT_HOSTS_TOO_OLD', 'hosts_too_old': 'b-v1'}}):
            self.assertIsNone(pb.finalize_refused_hosts(c), c)

    def test_attach_level(self):
        # Both booleans, consistent: level 1 needs FormatV11 true and
        # FormatLevelBehindVolume false, since a level-0 attach behind a
        # version-1 HEAD also runs v1.1. A missing, null or non-boolean
        # field, or behind without v1.1, is no evidence.
        def o(st):
            return {'result': {'chunk_stats': st}}
        self.assertEqual(pb.attach_level(o({'FormatV11': True, 'FormatLevelBehindVolume': False})), (1, False))
        self.assertEqual(pb.attach_level(o({'FormatV11': True, 'FormatLevelBehindVolume': True})), (0, True))
        self.assertEqual(pb.attach_level(o({'FormatV11': False, 'FormatLevelBehindVolume': False})), (0, False))
        for st in ({}, {'FormatV11': 1}, {'FormatV11': None}, None, {'FormatV11': True}, {'FormatV11': False},
                   {'FormatV11': True, 'FormatLevelBehindVolume': None}, {'FormatV11': True, 'FormatLevelBehindVolume': 0},
                   {'FormatV11': False, 'FormatLevelBehindVolume': True}, {'FormatLevelBehindVolume': False}):
            self.assertIsNone(pb.attach_level(o(st)), st)

    def test_v11_alone_proves_no_level_1_through_up(self):
        # A new-build commit judged by an observation that records FormatV11
        # true and no FormatLevelBehindVolume: not judged at level 1
        # (UNKNOWN), never PASS on FormatV11 alone.
        h = H()
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0)
        h.install('blockmaster', NEW).install('blockvolume', NEW).finalize('ok').attach('v1', 'a-v1', NEW).install('sw-block', NEW)
        h.add({'kind': 'observe', 'client': 'c1', 'verb': 'observe', 'volume': 'v1',
               'result': {'chunk_stats': {'CutSeq': 1, 'FormatV11': True}, 'head': {'gen': 11, 'epoch': 1, 'holder': 'a-v1/r1', 'state': ''}, 'head_version': 0}})
        h.op('cut', 'v1').obs('v1', 13, 1)
        v = up(h.lines())
        self.assertTrue(any('records the format level it attached at: not judged' in f for f in v['findings']), v['findings'])
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertEqual(pb.assigned_level({'result': {'format_level': 1}}), 1)
        for v in (None, True, -1, '1'):
            self.assertIsNone(pb.assigned_level({'result': {'format_level': v}}), v)


class GateRow5(unittest.TestCase):
    """Row 5, the rolling upgrade before any finalize: no version-1 HEAD,
    no level above 0, no format gate refusal, no stranded volume."""

    def fails(self, h, text):
        v = up(h.lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(text in f for f in v['findings']), (text, v['findings']))
        return v

    def test_the_rolling_cell_passes(self):
        v = up(rolling().lines())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('row 5: ' in f and '2 old-build start(s)' in f for f in v['findings']), v['findings'])

    def test_red_a_version_1_head_at_level_0(self):
        v = self.fails(rolling(seed=lambda h, s: s == 'v1 new cut' and bool(h.op('cut', 'v1').obs('v1', 8, 1, level=0, assigned=0, epoch=2))),
                       'a version-1 HEAD at format level 0')
        self.assertTrue(any('not version 0' in f for f in v['findings']), v['findings'])

    def test_red_a_level_above_0_before_any_finalize(self):
        self.fails(rolling(seed=lambda h, s: s == 'v1 new cut' and bool(h.op('cut', 'v1').obs('v1', 8, 0, level=0, assigned=1, epoch=2))),
                   'assigned format level 1 before any finalize')

    def test_red_a_stranded_volume(self):
        self.fails(rolling(seed=lambda h, s: s == 'v1 old start' and bool(h.attach('v1', 'b-v1', OLD, 'refused', detail='refused'))),
                   'a stranded volume before the finalize')

    def test_an_old_start_answered_unknown_is_unknown(self):
        v = up(rolling(seed=lambda h, s: s == 'v1 old start' and bool(h.attach('v1', 'b-v1', OLD, 'unknown', detail='timeout'))).lines())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('its answer is unknown' in f for f in v['findings']), v['findings'])

    def test_red_a_format_gate_refusal_before_any_finalize(self):
        self.fails(rolling(seed=lambda h, s: s == 'failover preview' and bool(
            h.force_move('v2', 'b-v2', True, 'refused', detail='forced move not admitted', typed='BINARY_TOO_OLD'))),
            "answered the format gate's typed refusal BINARY_TOO_OLD before any finalize")

    def test_a_refusal_text_alone_is_not_the_gates_refusal(self):
        # Only the typed reason decides: the old text with no typed reason
        # is a barrier refusal like any other, row 5 passes.
        v = up(rolling(seed=lambda h, s: s == 'failover preview' and bool(
            h.force_move('v2', 'b-v2', True, 'refused', detail='forced move not admitted: ' + TOO_OLD % 'b-v2'))).lines())
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_not_exercised_without_an_old_start_after_a_new_commit(self):
        h = H().header('rolling')
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).op('cut', 'v1').obs('v1', 4, 0).install('blockmaster', NEW)
        v = up(h.lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertEqual(v['fail_kind'], 'coverage', v)
        self.assertTrue(any('row 5 (no stranded volume before the finalize) not exercised' in f for f in v['findings']), v['findings'])

    def test_the_back_cells_items_are_not_the_gate_cells(self):
        v = up(rolling().lines())
        self.assertFalse(any('no back cell' in f for f in v['findings']), v['findings'])


class GateRow6(unittest.TestCase):
    """Row 6, the finalize, on typed fields only: the typed hosts refusal
    names each old host (serving or idle, last reported level 0); an ok
    finalize with one FAILS; once ok, the level is 1 and never lower; a
    move to a host running an old holder is refused with the typed reason
    BINARY_TOO_OLD and the volume stays; a move to an emptied old host is
    not judged."""

    def fails(self, h, text):
        v = up(h.lines())
        self.assertEqual(v['verdict'], 'FAIL', v)
        self.assertTrue(any(text in f for f in v['findings']), (text, v['findings']))
        return v

    def has_not(self, h, text):
        v = up(h.lines())
        self.assertFalse(any(text in f for f in v['findings']), (text, v['findings']))
        return v

    def test_the_finalize_cell_passes(self):
        v = up(finalize_cell().lines())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('row 6: 1 refused finalize(s) naming an old host, 2 start(s) after the finalize, 0 move(s) to an old host' in f
                            for f in v['findings']), v['findings'])
        self.assertTrue(any('row 6 (c) not required' in f for f in v['findings']), v['findings'])
        self.assertTrue(any('no old holder running there by the history' in f for f in v['findings']), v['findings'])

    def test_red_finalize_ok_with_a_serving_old_host(self):
        # b-v1 serves v1 on the old build at the first finalize: answered ok
        # it FAILS (a-v1's holder ended moments before: maybe, not judged).
        self.fails(finalize_cell(seed=lambda h, s: s == 'first finalize' and bool(h.finalize('ok'))),
                   'answered ok with the host(s) b-v1, whose old holder serves a volume there')

    def test_an_ok_finalize_within_the_window_after_the_old_holder_ended_is_unknown(self):
        # No wait: b-v1's old holder ended at the in-place upgrade moments
        # before the ok finalize; its level-0 report may still be fresh.
        v = up(finalize_cell(seed=lambda h, s: s == 'wait').lines())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertFalse(any('answered ok with the host' in f for f in v['findings']), v['findings'])
        self.assertTrue(any('whether its level-0 report was still fresh is not known' in f for f in v['findings']), v['findings'])

    def test_a_master_restart_clears_an_ended_holders_report(self):
        def seed(h, s):
            if s == 'wait':
                return True
            if s == 'ok finalize':
                h.op('restart', 'blockmaster', {'process': 'blockmaster'}, result={'build': NEW}).finalize('ok')
                return True
            return False
        v = up(finalize_cell(seed=seed).lines())
        self.assertFalse(any('answered ok with the host' in f or 'still fresh is not known' in f for f in v['findings']), v['findings'])

    def host_with_one_old_start(self, outcome, exited=False, wait=0):
        # b-v9, a host with no earlier start: its only start, of v9 by the
        # old build, answered outcome just before the ok finalize (after
        # wait seconds); exited: the start failed (its process exited, the
        # exit status recorded; the history's outcome is unknown).
        def seed(h, s):
            if s == 'ok finalize':
                res = {'detail': 'blockvolume exited before serving', 'exit_status': 1, 'exit_ns': 1} if exited else {'detail': 'timeout'}
                h.attach('v9', 'b-v9', OLD, outcome, **res)
                h.wait(wait).finalize('ok')
                return True
            return False
        return finalize_cell(seed=seed)

    def test_an_ok_finalize_with_a_host_whose_latest_old_start_answered_unknown_is_unknown(self):
        v = up(self.host_with_one_old_start('unknown').lines())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertFalse(any('answered ok with the host' in f for f in v['findings']), v['findings'])
        self.assertTrue(any('still fresh is not known' in f and 'b-v9' in f for f in v['findings']), v['findings'])

    def test_an_ok_finalize_with_a_host_whose_latest_old_start_failed_is_unknown(self):
        v = up(self.host_with_one_old_start('unknown', exited=True).lines())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('still fresh is not known' in f and 'b-v9' in f for f in v['findings']), v['findings'])

    def test_a_failed_old_start_long_before_does_not_block(self):
        v = up(self.host_with_one_old_start('unknown', exited=True, wait=40).lines())
        self.assertFalse(any('b-v9' in f and ('answered ok with the host' in f or 'still fresh' in f) for f in v['findings']), v['findings'])

    def test_red_an_ok_finalize_with_a_host_whose_latest_old_start_answered_ok(self):
        self.fails(self.host_with_one_old_start('ok'), 'answered ok with the host(s) b-v9, whose old holder serves a volume there')

    def test_naming_a_host_whose_old_start_is_unknown_is_not_judged(self):
        # The first refusal: b-v9's only old start answered unknown, so
        # naming it or not is not judged; a-v1 and b-v1 (ok old starts) are.
        def seed(h, s):
            if s == 'first finalize':
                h.attach('v9', 'b-v9', OLD, 'unknown', detail='x')
                h.finalize('refused', hosts=['a-v1', 'b-v1'])
                return True
            return False
        v = up(finalize_cell(seed=seed).lines())
        self.assertFalse(any('refused without naming' in f for f in v['findings']), v['findings'])

    def test_a_host_that_never_ran_a_holder_is_not_counted(self):
        def seed(h, s):
            if s == 'ok finalize':
                h.attach('v9', 'b-v9', OLD, 'refused', detail='refused locally').finalize('ok')
                return True
            return False
        v = self.has_not(finalize_cell(seed=seed), 'answered ok with the host')
        self.assertEqual(v['verdict'], 'PASS', v)

    def test_red_a_refusal_that_does_not_name_an_old_host(self):
        self.fails(finalize_cell(seed=lambda h, s: s == 'first finalize' and bool(h.finalize('refused', hosts=['a-v1']))),
                   'refused without naming the host(s) b-v1')

    def test_a_hosts_refusal_without_its_typed_reason_is_not_judged(self):
        def seed(h, s):
            if s == 'first finalize':
                h.op('finalize_format', '', {}, 'refused', {'exit': 2, 'reason': 'hosts_too_old', 'hosts_too_old': ['a-v1'],
                                                            'detail': 'format finalize refused: registered hosts do not read format level 1: b-v1'})
                return True
            return False
        v = up(finalize_cell(seed=seed).lines())
        self.assertFalse(any('refused without naming' in f for f in v['findings']), v['findings'])
        self.assertTrue(any('no a finalize refused naming an old host' in f for f in v['findings']), v['findings'])

    def test_the_finalize_message_text_does_not_change_the_verdict(self):
        a = up(finalize_cell(seed=lambda h, s: s == 'first finalize' and bool(h.finalize('refused', hosts=['a-v1', 'b-v1'], detail='one text'))).lines())
        b = up(finalize_cell(seed=lambda h, s: s == 'first finalize' and bool(h.finalize('refused', hosts=['a-v1', 'b-v1'], detail='other words'))).lines())
        self.assertEqual((a['verdict'], a['findings']), (b['verdict'], b['findings']))

    def test_red_level_lowered_a_later_finalize_refused(self):
        self.fails(finalize_cell(seed=lambda h, s: s == 'after restart' and bool(h.finalize('refused', hosts=['a-v1']))),
                   'the format level dropped below 1')

    def test_red_level_lowered_then_raised_again(self):
        self.fails(finalize_cell(seed=lambda h, s: s == 'after restart' and bool(h.finalize('ok'))), 'raised the format level again')

    def test_red_level_lowered_a_holder_after_the_finalize_at_level_0(self):
        self.fails(finalize_cell(seed=lambda h, s: s == 'v1 level obs' and bool(h.obs('v1', 12, 0, level=0, assigned=0, epoch=4))),
                   'attached at format level 0')

    def test_a_start_after_the_finalize_with_no_assigned_level_is_unknown(self):
        # Row 6 needs every new-build start after the ok finalize attached AND
        # assigned at level 1: no observation of its assigned level is
        # UNKNOWN, not silently passed.
        h = finalize_cell()
        fin = next(r['seq'] for r in h.recs if r['kind'] == 'complete' and r.get('verb') == 'finalize_format' and r['outcome'] == 'ok')
        for r in h.recs:
            if r['kind'] == 'observe' and r.get('volume') == 'v1' and r['seq'] > fin:
                r['result'].pop('format_level', None)
        v = up(h.lines())
        self.assertEqual(v['verdict'], 'UNKNOWN', v)
        self.assertTrue(any('no observation records the level it was assigned' in f for f in v['findings']), v['findings'])

    def test_red_attached_at_level_0_after_the_finalize_with_no_assigned_level(self):
        # The attach evidence is judged on its own: a level-0 attach after the
        # ok finalize FAILS even with no assigned level recorded (that is
        # UNKNOWN beside it, not a reason to skip the attach judgement).
        h = finalize_cell(seed=lambda h, s: s == 'v1 level obs' and bool(h.obs('v1', 12, 0, level=0, epoch=4)))
        fin = next(r['seq'] for r in h.recs if r['kind'] == 'complete' and r.get('verb') == 'finalize_format' and r['outcome'] == 'ok')
        for r in h.recs:
            if r['kind'] == 'observe' and r.get('volume') == 'v1' and r['seq'] > fin:
                r['result'].pop('format_level', None)
        v = self.fails(h, 'attached at format level 0')
        self.assertTrue(any('no observation records the level it was assigned' in f for f in v['findings']), v['findings'])

    def test_red_assigned_level_0_with_no_attach_level(self):
        # And conversely: an assigned level 0 FAILS with no attach level recorded.
        h = finalize_cell(seed=lambda h, s: s == 'v1 level obs' and bool(h.obs('v1', 12, 0, assigned=0, epoch=4)))
        fin = next(r['seq'] for r in h.recs if r['kind'] == 'complete' and r.get('verb') == 'finalize_format' and r['outcome'] == 'ok')
        for r in h.recs:
            if r['kind'] == 'observe' and r.get('volume') == 'v1' and r['seq'] > fin:
                (r['result'].get('chunk_stats') or {}).pop('FormatV11', None)
        v = self.fails(h, 'was assigned format level 0')
        self.assertTrue(any('records the level its holder attached at' in f for f in v['findings']), v['findings'])

    def test_red_a_version_0_commit_at_level_1(self):
        self.fails(finalize_cell(seed=lambda h, s: s == 'v1 cut obs' and bool(h.obs('v1', 14, 0, level=1, assigned=1, epoch=4))),
                   'a HEAD committed at level 1 is not version 1')

    def test_an_unknown_finalize_is_never_pass(self):
        v = up(finalize_cell(seed=lambda h, s: s == 'ok finalize' and bool(h.finalize('unknown'))).lines())
        self.assertNotEqual(v['verdict'], 'PASS', v)
        self.assertTrue(any('answered unknown: the format level after it is not known' in f for f in v['findings']), v['findings'])

    # Moves (c): judged only while an old holder runs on the target.
    def test_a_move_while_the_old_holder_runs_refused_typed(self):
        v = self.has_not(old_holder_move(), 'was accepted')
        self.assertTrue(any('an old holder running there' in f and 'refused (BINARY_TOO_OLD)' in f for f in v['findings']), v['findings'])
        self.assertTrue(any('1 move(s) to an old host' in f for f in v['findings']), v['findings'])

    def test_red_a_move_while_the_old_holder_runs_accepted(self):
        self.fails(old_holder_move(outcome='ok', typed=None), 'was accepted: a host that does not read level 1 given work')

    def test_red_a_refusal_without_the_typed_reason(self):
        # The old text, even with "(binary_too_old)" in it, is no typed reason.
        self.fails(old_holder_move(typed=None, detail='forced move not admitted: ' + TOO_OLD % 'a-v1'), 'without the typed reason BINARY_TOO_OLD')

    def test_red_another_typed_reason(self):
        self.fails(old_holder_move(typed='COLOCATED_TARGET'), 'with the typed reason COLOCATED_TARGET, not BINARY_TOO_OLD')

    def test_the_move_message_text_does_not_change_the_verdict(self):
        a, b = up(old_holder_move(detail='refused: move target node "a-v1" reads format level 0').lines()), up(old_holder_move(detail='other words').lines())
        self.assertEqual((a['verdict'], a['findings']), (b['verdict'], b['findings']))

    def test_red_the_volume_did_not_stay(self):
        self.fails(old_holder_move(after_epoch=2), 'did not stay where it was')

    def test_a_move_to_an_emptied_old_host_is_not_judged(self):
        # v1's old holder killed before the move: its live report expires,
        # placement accepts by design and the grant refuses later.
        v = self.has_not(old_holder_move(outcome='ok', typed=None, end_old=True), 'was accepted')
        self.assertTrue(any('no old holder running there by the history' in f and 'not judged' in f for f in v['findings']), v['findings'])

    def test_no_move_to_an_old_host_is_not_required(self):
        v = up(finalize_cell(seed=lambda h, s: s == 'preview').lines())
        self.assertEqual(v['verdict'], 'PASS', v)
        self.assertFalse(any('no a move or failover to an old host' in f for f in v['findings']), v['findings'])
        self.assertTrue(any('row 6 (c) not required' in f for f in v['findings']), v['findings'])


def siblings(order, restart=False, after=None):
    """Two holders on one server, node-b: vA by the old build and vB by the
    new build, started in order ('AB' or 'BA'); restart: the master
    restarted after both; after(h): more steps (kills, moves, waits). Then
    an ok finalize."""
    h = H().header('finalize')
    h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0)   # the run's first start: the old build
    h.op('move', 'v1', {'from': 'a-v1', 'to': 'b-v1'}).retire('a-v1')
    h.install('blockmaster', NEW).install('sw-block', NEW)
    for x in order:
        if x == 'A':
            h.op('create', 'vA').attach('vA', 'node-b', OLD).obs('vA', 2, 0)
        else:
            h.op('create', 'vB').attach('vB', 'node-b', NEW)
    if restart:
        h.op('restart', 'blockmaster', {'process': 'blockmaster'}, result={'build': NEW})
    if after:
        after(h)
    h.finalize('ok')
    return h


class FinalizeBlockers(unittest.TestCase):
    """Row 6's finalize blockers as the merged product decides them
    (finalizeCheck): only a fresh report below 1 of a process holding a
    volume blocks. A running old holder blocks (whatever its siblings run,
    across a master restart); one that ended within the freshness window
    may (UNKNOWN); one that ended earlier, or before a master start, an
    idle host and a retired host do not."""

    BLOCKS = 'answered ok with the host(s) node-b, whose old holder serves a volume there'
    MAYBE = 'still fresh is not known'

    def v(self, h):
        return up(h.lines())

    def has(self, v, text):
        return any(text in f and 'node-b' in f for f in v['findings'])

    def test_red_a_running_old_holder_beside_a_new_one(self):
        for order in ('AB', 'BA'):
            v = self.v(siblings(order))
            self.assertTrue(self.has(v, self.BLOCKS), (order, v['findings']))

    def test_a_running_old_holder_across_a_master_restart_is_unknown(self):
        # The restarted master holds no report of the old holder until its
        # next heartbeat; finalizeCheck lists a held volume with no report,
        # not blocking: an ok finalize with no evidence that the new master
        # has the report is UNKNOWN, not FAIL.
        for order in ('AB', 'BA'):
            v = self.v(siblings(order, restart=True))
            self.assertFalse(self.has(v, self.BLOCKS), (order, v['findings']))
            self.assertTrue(self.has(v, self.MAYBE), (order, v['findings']))
            self.assertTrue(any('node-b' in f and 'the restarted master may not hold' in f for f in v['findings']), (order, v['findings']))
            self.assertEqual([f for f in v['findings'] if hc.kind_of(f) == 'violation'], [], (order, v['findings']))

    def test_red_a_running_old_holder_reported_to_the_restarted_master(self):
        # The old holder started again (ok) after the master's restart: it
        # got its assignment from the new master, which so holds its report:
        # it blocks again, the ok finalize FAILS.
        for order in ('AB', 'BA'):
            v = self.v(siblings(order, restart=True, after=lambda h: h.restart('vA', OLD)))
            self.assertTrue(self.has(v, self.BLOCKS), (order, v['findings']))

    def test_the_old_holder_killed_moments_before_is_unknown(self):
        v = self.v(siblings('AB', after=lambda h: h.op('kill', 'vA')))
        self.assertFalse(self.has(v, self.BLOCKS), v['findings'])
        self.assertTrue(self.has(v, self.MAYBE), v['findings'])

    def test_the_old_holder_killed_past_the_window_does_not_block(self):
        v = self.v(siblings('AB', after=lambda h: h.op('kill', 'vA').wait(31)))
        self.assertFalse(self.has(v, self.BLOCKS) or self.has(v, self.MAYBE), v['findings'])

    def test_the_old_holder_killed_then_a_master_restart_does_not_block(self):
        v = self.v(siblings('AB', after=lambda h: h.op('kill', 'vA').op('restart', 'blockmaster', {'process': 'blockmaster'}, result={'build': NEW})))
        self.assertFalse(self.has(v, self.BLOCKS) or self.has(v, self.MAYBE), v['findings'])

    def test_a_kill_answered_unknown_may_not_have_ended_it(self):
        v = self.v(siblings('AB', after=lambda h: h.op('kill', 'vA', None, 'unknown').wait(40)))
        self.assertFalse(self.has(v, self.BLOCKS), v['findings'])
        self.assertTrue(self.has(v, self.MAYBE), v['findings'])

    def test_red_a_kill_refused_ended_nothing(self):
        v = self.v(siblings('AB', after=lambda h: h.op('kill', 'vA', None, 'refused').wait(40)))
        self.assertTrue(self.has(v, self.BLOCKS), v['findings'])

    def test_an_ok_move_away_within_the_window_is_unknown_past_it_nothing(self):
        mv = lambda h: h.op('move', 'vA', {'from': 'node-b', 'to': 'node-c'})
        v = self.v(siblings('AB', after=mv))
        self.assertTrue(self.has(v, self.MAYBE), v['findings'])
        v = self.v(siblings('AB', after=lambda h: mv(h).wait(31)))
        self.assertFalse(self.has(v, self.BLOCKS) or self.has(v, self.MAYBE), v['findings'])

    def test_an_idle_host_does_not_block(self):
        # Both holders killed long ago: the host's last report was level 0,
        # but an idle host is listed, never blocking.
        def after(h):
            h.op('kill', 'vB').op('kill', 'vA').wait(60)
        v = self.v(siblings('AB', after=after))
        self.assertEqual([f for f in v['findings'] if hc.kind_of(f) == 'violation' and 'node-b' in f], [], v['findings'])
        self.assertFalse(self.has(v, self.MAYBE), v['findings'])

    def test_a_new_build_replacement_ends_the_old_holder(self):
        v = self.v(siblings('AB', after=lambda h: h.op('kill', 'vA').attach('vA', 'node-b', NEW).wait(31)))
        self.assertFalse(self.has(v, self.BLOCKS) or self.has(v, self.MAYBE), v['findings'])

    def test_a_retire_clears_the_host(self):
        v = self.v(siblings('AB', after=lambda h: h.op('kill', 'vA').retire('node-b')))
        self.assertFalse(self.has(v, self.BLOCKS) or self.has(v, self.MAYBE), v['findings'])

    def test_an_unknown_old_start_with_no_exit_stays_maybe(self):
        # No exit record: the process may still run and report. Only a
        # proven end starts the freshness clock: past 30 s it is still maybe.
        h = H().header('finalize')
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).install('blockmaster', NEW).install('sw-block', NEW)
        h.op('create', 'vA').attach('vA', 'node-b', OLD, 'unknown', detail='timeout').wait(40).finalize('ok')
        v = up(h.lines())
        self.assertTrue(self.has(v, self.MAYBE), v['findings'])

    def test_a_refused_or_unknown_master_restart_clears_no_report(self):
        # Only an ok master start (a proven new incarnation) clears the
        # reports: the old holder killed moments before, then a restart of
        # the master answered refused or unknown: still maybe.
        for outcome in ('refused', 'unknown'):
            def after(h, o=outcome):
                h.op('kill', 'vA').op('restart', 'blockmaster', {'process': 'blockmaster'}, o, {'detail': 'x'})
            v = self.v(siblings('AB', after=after))
            self.assertTrue(self.has(v, self.MAYBE), (outcome, v['findings']))

    def test_an_unknown_master_restart_makes_a_running_old_holder_maybe(self):
        # A restart answered unknown may have installed a new master with no
        # reports: an ok finalize after it, the old holder still running, may
        # be legal: UNKNOWN, not FAIL.
        v = self.v(siblings('AB', after=lambda h: h.op('restart', 'blockmaster', {'process': 'blockmaster'}, 'unknown', {'detail': 'x'})))
        self.assertFalse(self.has(v, self.BLOCKS), v['findings'])
        self.assertTrue(self.has(v, self.MAYBE), v['findings'])

    def test_red_an_unknown_master_restart_then_the_old_holder_started_again(self):
        # The old holder started again (ok) after the uncertain restart: it
        # got its assignment from whatever master runs: blocking again.
        def after(h):
            h.op('restart', 'blockmaster', {'process': 'blockmaster'}, 'unknown', {'detail': 'x'}).restart('vA', OLD)
        v = self.v(siblings('AB', after=after))
        self.assertTrue(self.has(v, self.BLOCKS), v['findings'])

    def test_red_a_refused_master_restart_leaves_a_running_old_holder_blocking(self):
        v = self.v(siblings('AB', after=lambda h: h.op('restart', 'blockmaster', {'process': 'blockmaster'}, 'refused', {'detail': 'x'})))
        self.assertTrue(self.has(v, self.BLOCKS), v['findings'])

    def test_the_lab_runs_shape_passes_row_6a(self):
        # The lab's finalize cell: v1 moved off a-v1 (ok), the finalize
        # refused within the window naming a-v1 (its ended holder's report
        # still fresh) and b-v1 (serving v1 on the old build); b-v1 upgraded
        # in place; the master restarted; the finalize ok: no row 6 (a)
        # finding.
        h = H().header('finalize')
        h.op('create', 'v1').attach('v1', 'a-v1', OLD).obs('v1', 2, 0).install('blockmaster', NEW).install('sw-block', NEW)
        h.op('move', 'v1', {'from': 'a-v1', 'to': 'b-v1'}).attach('v1', 'b-v1', OLD).obs('v1', 4, 0, epoch=2)
        h.wait(3).finalize('refused', hosts=['a-v1', 'b-v1'])
        h.op('move', 'v1', {'from': 'b-v1', 'to': 'b-v1'}).attach('v1', 'b-v1', NEW).obs('v1', 6, 0, level=0, assigned=0, epoch=3)
        h.wait(10).finalize('refused', hosts=['a-v1'])
        h.wait(25).op('restart', 'blockmaster', {'process': 'blockmaster'}, result={'build': NEW}).finalize('ok')
        v = up(h.lines())
        self.assertEqual([f for f in v['findings'] if hc.kind_of(f) == 'violation'], [], v['findings'])
        self.assertFalse(any('still fresh is not known' in f for f in v['findings']), v['findings'])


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
        code, out, err = self.run_main(back(seed=lambda h, step: step == 'old attach v2' and bool(h.attach('v2', 'b-v2', OLD))), '--checkers', 'C0')
        self.assertIn('UP FAIL (not named)', out)
        self.assertNotIn('UP', err)

    def test_named_it_gates(self):
        code, out, err = self.run_main(back(seed=lambda h, step: step == 'old attach v2' and bool(h.attach('v2', 'b-v2', OLD))), '--checkers', 'UP')
        self.assertEqual(code, 1)
        self.assertIn('UP FAIL', err)
        code, out, err = self.run_main(back(), '--checkers', 'UP')
        self.assertEqual(code, 0, (out, err))

    def test_not_a_non_gating_violation_under_only(self):
        code, out, err = self.run_main(back(seed=lambda h, step: step == 'old attach v2' and bool(h.attach('v2', 'b-v2', OLD))), '--checkers', 'C0', '--only')
        self.assertNotIn('UP FAIL (non-gating)', err)

    def test_the_v11_upgrade_scenario_names_it(self):
        text = (Path(__file__).resolve().parent.parent / 'scenarios' / 'v3block' / 'v11-upgrade.yaml').read_text(encoding='utf-8')
        self.assertTrue('C=C0,C1,UP ;;' in text and 'C=C0,C1,DUR,UP ;;' in text, 'v11-upgrade.yaml does not name UP in its checker sets')


if __name__ == '__main__':
    unittest.main()
