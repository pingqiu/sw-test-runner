"""Checkers of a many-mount FUSE history, judged by FUSE-JUDGE r1 (rows FC-1
to FC-10 of FUSE-CONTRACT r0.2).

python3 -I fuse_mounts.py HISTORY.jsonl [--json OUT] [--checkers FC1,FC2]

The record (FUSE-JUDGE r0 section 1). One recorder drives every mount and
writes one history: invoke and complete records (seq from 1, kind, mono_ns
the recorder's own clock), an end record last. A completion has outcome ok
or fail; a failure carries result.err, the errno name ("not found" is fail
with ENOENT). An invocation with no completion is pending.

- A `row` record (row, cases_planned) opens each row's part of the
  history: how many cases its driver built (rule 3a). A judged row with
  no cases_planned, or with fewer cases than planned, is UNKNOWN; a
  precondition miss is not a case and is not counted.
- `client` names the mount (A, B, ...). Each mount has a `mount` operation
  before its first other operation: args.flags (a list: dlm,
  writebackCache, concurrentWriteMerge), args.weed_commit,
  args.cache_meta_ttl_sec, args.host. A kill and a new start are
  operations too (`kill`, then a new `mount`).
- `open` (args.path, args.flags: a list, "creat" among them for a create)
  completes with result.handle; read, write, fsync, close, lock and unlock
  name it in args.handle.
- `write`: args.tag "writer:seq", args.off, args.len. Its bytes are cells
  of 64 bytes holding the tag and the cell's index.
- `read` and `filer_get` complete with result.segments: a list of
  [offset, length, tag], where tag is a write's tag, or "zeros", or
  "undecodable".
- `stat`, `lookup`, `listdir`, `filer_lookup` complete with result.size and
  result.mode, or result.names. `filer_get` and `filer_lookup` ask the
  filer directly (no client).
- Name operations, each through a mount: `unlink` and `rmdir` (args.path),
  `mkdir` (args.path, args.mode), `rename` (args.path, args.to), `chmod`
  (args.path, args.mode). In FC9 a mkdir creates a name and an rmdir
  removes one.
- Fault operations of a mount: cut, uncut, kill, sub_cut, sub_restore,
  sub_delay (args.delay_ms each way on the mount's path to the filer's
  gRPC port; sub_restore ends it too);
  below them the runner's own fault_apply / fault_restore (by fault_key).
  A fault window runs from the fault's invoke to the ok completion of
  what ends it: the uncut, the sub_restore, the mount that starts the
  killed mount again, the runner's restore; the end of the history if
  nothing does (an ending operation that failed or is pending leaves the
  window open). A sub_cut carries args.mechanism, "reset" or "drop", and
  args.length_s, the cut's planned length; "none" is FC9's control,
  which applies nothing and is judged as a third mechanism. A window that overlaps a judged step makes the row UNKNOWN unless
  the row's precondition names that fault (rule 4): FC6 its kill, FC7 and
  FC8 their cut, FC9 its sub_cut, FC3's delayed arm its sub_delay.
- A mount record's weed_commit must be a commit hash (7 to 40 hex); a
  version string names no commit and is a missing record: UNKNOWN.

Rules for every row (section 2): X is before Y only when X completed
before Y was invoked; an overlap orders nothing. A row that depends on a
pending operation, a missing record or a precondition that does not hold
is UNKNOWN: the history did not exercise the case. UNKNOWN never counts
as PASS. "The whole of tag T" is one segment from offset 0, of the length
T's write was acknowledged for, all of T. A row marked recorded (FC4)
gives numbers and the verdict RECORDED.
"""
import argparse
import json
import re
import sys

KINDS = {'invoke', 'complete', 'end', 'row'}
COMMIT = re.compile(r'^[0-9a-f]{7,40}$')
MOUNT_VERBS = {'mount', 'open', 'read', 'write', 'fsync', 'close', 'stat', 'lookup', 'listdir', 'unlink', 'rename',
               'chmod', 'mkdir', 'rmdir', 'lock', 'trylock', 'unlock', 'cut', 'uncut', 'cut_reply', 'uncut_reply', 'kill', 'sub_cut', 'sub_restore',
               'sub_delay', 'handover'}
FILER_VERBS = {'filer_get', 'filer_lookup'}
RUNNER_FAULTS = {'fault_apply', 'fault_restore'}
RUNNER_READS = {'filer_log'}   # the filer's own log, read by the runner (FC-11's "lost to another session" lines)
HANDLE_VERBS = {'read', 'write', 'fsync', 'close', 'lock', 'trylock', 'unlock'}
SPECIAL = {'zeros', 'undecodable'}
NAME_OPS = {'unlink': ('path',), 'rmdir': ('path',), 'mkdir': ('path', 'mode'), 'rename': ('path', 'to'),
            'chmod': ('path', 'mode')}
S = 1000000000


class Malformed(ValueError):
    pass


class Op:
    def __init__(self, inv):
        self.inv, self.comp = inv, None

    seq = property(lambda s: s.inv['seq'])
    verb = property(lambda s: s.inv['verb'])
    client = property(lambda s: s.inv.get('client'))
    args = property(lambda s: s.inv.get('args') or {})
    t0 = property(lambda s: s.inv['mono_ns'])
    t1 = property(lambda s: s.comp['mono_ns'] if s.comp else None)
    res = property(lambda s: (s.comp or {}).get('result') or {})
    ok = property(lambda s: s.comp is not None and s.comp['outcome'] == 'ok')
    failed = property(lambda s: s.comp is not None and s.comp['outcome'] == 'fail')
    pending = property(lambda s: s.comp is None)
    err = property(lambda s: s.res.get('err'))
    path = property(lambda s: s.args.get('path'))

    def __repr__(self):
        return '%s %s seq %d' % (self.client or 'filer', self.verb, self.seq)


def before(x, y):
    """X completed before Y was invoked."""
    return x.comp is not None and x.t1 < y.t0


def overlaps(x, lo, hi):
    """X's interval [invoke, completion or end] meets [lo, hi]."""
    return x.t0 <= hi and (x.t1 is None or x.t1 >= lo)


def check_segments(segs, where):
    if not isinstance(segs, list):
        raise Malformed('%s: segments %r' % (where, segs))
    for s in segs:
        if not (isinstance(s, list) and len(s) == 3 and isinstance(s[0], int) and isinstance(s[1], int)
                and isinstance(s[2], str) and (s[2] in SPECIAL or ':' in s[2])):
            raise Malformed('%s: segment %r' % (where, s))


def read_history(lines):
    """The operations in invocation order, and the history's end clock."""
    ops, by_seq, n, last, end = [], {}, 0, -1, None
    for raw in lines:
        raw = raw.strip()
        if not raw:
            continue
        n += 1
        try:
            r = json.loads(raw)
        except ValueError as e:
            raise Malformed('record %d: %s' % (n, e))
        if not isinstance(r, dict) or r.get('kind') not in KINDS:
            raise Malformed('record %d: no kind' % n)
        if r.get('seq') != n:
            raise Malformed('record %d: seq %r' % (n, r.get('seq')))
        if end is not None:
            raise Malformed('record %d: after the end record' % n)
        if not isinstance(r.get('mono_ns'), int) or r['mono_ns'] < last:
            raise Malformed('record %d: clock %r after %d' % (n, r.get('mono_ns'), last))
        last = r['mono_ns']
        if r['kind'] == 'end':
            end = last
            continue
        if r['kind'] == 'row':
            if not isinstance(r.get('row'), str) or not isinstance(r.get('cases_planned'), int)                     or isinstance(r['cases_planned'], bool) or r['cases_planned'] < 0:
                raise Malformed('record %d: a row record needs row and cases_planned (a count)' % n)
            continue
        if r['kind'] == 'invoke':
            v = r.get('verb')
            if v not in MOUNT_VERBS | FILER_VERBS | RUNNER_FAULTS | RUNNER_READS:
                raise Malformed('seq %d: verb %r' % (n, v))
            if v in MOUNT_VERBS and not r.get('client'):
                raise Malformed('seq %d: %s without its mount (client)' % (n, v))
            o = Op(r)
            by_seq[n] = o
            ops.append(o)
            continue
        o = by_seq.get(r.get('of'))
        if o is None or o.comp is not None:
            raise Malformed('seq %d: completion of %r, not an open invocation' % (n, r.get('of')))
        if r.get('outcome') not in ('ok', 'fail'):
            raise Malformed('seq %d: outcome %r' % (n, r.get('outcome')))
        if r['outcome'] == 'fail' and not isinstance((r.get('result') or {}).get('err'), str):
            raise Malformed('seq %d: a failure without its errno name' % n)
        o.comp = r
    if end is None:
        raise Malformed('no end record')
    validate(ops)
    return ops, end


def validate(ops):
    handles, mounted, tags = {}, set(), set()
    for o in ops:
        a, where = o.args, 'seq %d (%s)' % (o.seq, o.verb)
        if o.verb == 'mount':
            if not isinstance(a.get('flags'), list) or not isinstance(a.get('cache_meta_ttl_sec'), (int, float)) \
                    or not a.get('weed_commit') or not a.get('host'):
                raise Malformed('%s: a mount record needs flags, weed_commit, cache_meta_ttl_sec and host' % where)
            mounted.add(o.client)
        elif o.verb in MOUNT_VERBS and o.client not in mounted:
            raise Malformed('%s: mount %s has no mount record before it' % (where, o.client))
        if o.verb == 'write' and not (isinstance(a.get('tag'), str) and ':' in a['tag'] and isinstance(a.get('off'), int)
                                      and isinstance(a.get('len'), int)):
            raise Malformed('%s: a write needs tag, off and len' % where)
        need = NAME_OPS.get(o.verb, ())
        if any(not isinstance(a.get(k), str if k != 'mode' else int) for k in need):
            raise Malformed('%s: a %s needs %s' % (where, o.verb, ' and '.join(need)))
        if o.verb == 'sub_cut' and not (a.get('mechanism') in ('reset', 'drop', 'none') and isinstance(a.get('length_s'), (int, float))):
            raise Malformed('%s: a sub_cut needs mechanism (reset, drop or none) and length_s' % where)
        # rule 3b: an ok completion carries its verb's fields; a write tag is used once
        if o.ok and o.verb == 'listdir' and not (isinstance(o.res.get('names'), list)
                                                and all(isinstance(n, str) for n in o.res['names'])):
            raise Malformed('%s: an ok listdir without a names list' % where)
        if o.ok and o.verb in ('stat', 'lookup', 'filer_lookup') and not all(
                isinstance(o.res.get(k), int) and not isinstance(o.res.get(k), bool) for k in ('size', 'mode')):
            raise Malformed('%s: an ok %s without size and mode' % (where, o.verb))
        if o.ok and o.verb == 'filer_log' and not (isinstance(o.res.get('lines'), list)
                                                  and all(isinstance(n, str) for n in o.res['lines'])):
            raise Malformed('%s: an ok filer_log without a lines list' % where)
        if o.verb == 'write':
            if a['tag'] in tags:
                raise Malformed('%s: write tag %s used twice' % (where, a['tag']))
            tags.add(a['tag'])
        if o.verb == 'sub_delay' and not (isinstance(a.get('delay_ms'), int) and a['delay_ms'] > 0):
            raise Malformed('%s: a sub_delay needs delay_ms' % where)
        if o.verb in HANDLE_VERBS:
            h = handles.get(a.get('handle'))
            if h is None or h.client != o.client:
                raise Malformed('%s: handle %r was not answered by an open of %s' % (where, a.get('handle'), o.client))
        if o.verb == 'open' and o.ok:
            if o.res.get('handle') in (None, *handles):
                raise Malformed('%s: an open answered ok without a new handle id' % where)
            handles[o.res['handle']] = o
        if o.verb in ('read', 'filer_get') and o.ok:
            check_segments(o.res.get('segments'), where)


class History:
    def __init__(self, ops, end):
        self.ops, self.end = ops, end
        self.acked_len = {o.args['tag']: o.args['len'] for o in ops if o.verb == 'write' and o.ok}
        self.handles = {}
        for o in ops:
            if o.verb == 'open' and o.ok:
                self.handles[o.res['handle']] = {'open': o, 'ops': []}
            elif o.verb in HANDLE_VERBS:
                self.handles[o.args['handle']]['ops'].append(o)
        # fault windows: [first op's seq, lo, hi]
        self.faults = []
        ends = {'cut': 'uncut', 'cut_reply': 'uncut_reply', 'sub_cut': 'sub_restore', 'sub_delay': 'sub_restore', 'kill': 'mount',
                'fault_apply': 'fault_restore'}
        self.by_seq = {o.seq: o for o in ops}
        open_ = {}   # (client or fault_key, ending verb) -> index in self.faults
        for o in ops:
            who = o.args.get('fault_key') if o.verb.startswith('fault_') else o.client
            if o.ok and (who, o.verb) in open_:
                self.faults[open_.pop((who, o.verb))][2] = o.t1
            if o.verb in ends:
                open_[(who, ends[o.verb])] = len(self.faults)
                self.faults.append([o.seq, o.t0, end])

    def mount_at(self, client, op):
        """The mount record in force for op: the last mount of that client
        completed before op was invoked."""
        m = None
        for o in self.ops:
            if o.verb == 'mount' and o.client == client and before(o, op):
                m = o
        return m

    def flags(self, client, op):
        m = self.mount_at(client, op)
        return None if m is None or not m.ok else set(m.args['flags'])

    def handle_of(self, op):
        return self.handles[op.args['handle']]

    def last_write_before(self, h, op):
        """The tag of the handle's last acknowledged write before op, or
        None; 'unsure' when a write of the handle is pending, failed, or
        overlaps op."""
        tag = None
        for w in h['ops']:
            if w.verb != 'write' or w.t0 > op.t0:
                continue
            if not before(w, op) or not w.ok:
                return 'unsure'
            tag = w.args['tag']
        return tag

    def first_after(self, verb, path, op):
        for o in self.ops:
            if o.verb == verb and o.path == path and before(op, o):
                return o
        return None

    def whole(self, o, tag):
        return o.ok and o.res.get('segments') == [[0, self.acked_len.get(tag), tag]]

    @staticmethod
    def filer_unanswered(g):
        """A filer read that is missing, pending, or failed with anything
        but ENOENT: what the filer holds is not known."""
        return g is None or g.pending or (g.failed and g.err != 'ENOENT')

    def undeclared(self, lo, hi, named=()):
        """A fault window not named by the row (by its first op's seq)
        overlaps [lo, hi]."""
        return any(s not in named and a <= hi and b >= lo for s, a, b in self.faults)


def content(h, o):
    """What a read or filer_get found, in words."""
    if o.failed:
        return 'not found' if o.err == 'ENOENT' else 'error %s' % o.err
    segs = o.res['segments']
    if len(segs) == 1 and segs[0][0] == 0 and segs[0][2] not in SPECIAL:
        full = h.acked_len.get(segs[0][2])
        return '%s %s' % ('whole' if segs[0][1] == full else 'short', segs[0][2])
    return 'segments %s' % json.dumps(segs)


class Row:
    def __init__(self, hist):
        self.h, self.f, self.unk, self.notes, self.judged, self.numbers = hist, [], [], [], 0, {}
        self.cases = set()

    def unknown(self, msg):
        self.unk.append(msg)

    def judge(self, key):
        """One judged step of the case named by key (rule 3a counts cases,
        not steps)."""
        self.judged += 1
        self.cases.add(key)

    def result(self, name, recorded=False):
        if recorded:
            return {'verdict': 'RECORDED', 'findings': self.notes + self.unk, 'numbers': self.numbers}
        if self.f:
            v = 'FAIL'
        elif self.unk or not self.judged:
            v = 'UNKNOWN'
        else:
            v = 'PASS'
        if not self.judged and not self.f and not self.unk:
            self.unk.append('%s not exercised: no case meets its precondition' % name)
        out = {'verdict': v, 'findings': self.f + self.unk + self.notes, 'cases': len(self.cases)}
        if self.numbers:
            out['numbers'] = self.numbers
        return out


def closes(h):
    return [o for o in h.ops if o.verb == 'close']


def fc1(h):
    r = Row(h)
    for c in closes(h):
        if not c.ok:
            continue
        hd = h.handle_of(c)
        path, fl = hd['open'].path, h.flags(c.client, c)
        if fl is None or 'writebackCache' in fl:
            continue
        tag = h.last_write_before(hd, c)
        if tag is None:
            continue
        # (a) a create or truncate, and the handle's writes are one tag from offset 0: an append or a partial
        # overwrite is not an FC1 case
        ws = [o for o in hd['ops'] if o.verb == 'write' and o.t0 < c.t0]
        if not set(hd['open'].args.get('flags') or ()) & {'creat', 'trunc'} or \
                len({w.args['tag'] for w in ws}) != 1 or min(w.args['off'] for w in ws) != 0:
            continue
        g = h.first_after('filer_get', path, c)
        if tag == 'unsure' or h.filer_unanswered(g):
            r.unknown('%r: %s' % (c, 'a write of the handle not acknowledged before the close' if tag == 'unsure'
                                  else 'no answered filer_get of %s after the close' % path))
            continue
        hi = g.t1
        # (b) no other client's unlink or rename of the path from A's open to G
        if any(o.client != c.client and o.verb in ('unlink', 'rename') and path in (o.path, o.args.get('to'))
               and overlaps(o, hd['open'].t0, hi) for o in h.ops):
            r.unknown('%r: another client removed or renamed %s between the open and the filer read' % (c, path))
            continue
        # (c) no close or fsync of the path through any other handle, A's own included, from C to G
        if any(o.verb in ('close', 'fsync') and o.args['handle'] != c.args['handle']
               and h.handle_of(o)['open'].path == path and overlaps(o, c.t0, hi) for o in h.ops):
            r.unknown('%r: another handle closed or synced %s between the close and the filer read' % (c, path))
            continue
        if h.undeclared(c.t0, hi):
            r.unknown('%r: an undeclared fault overlaps the close and the filer read' % c)
            continue
        r.judge(c.seq)
        if not h.whole(g, tag):
            r.f.append('FC1: %s closed %s ok (close seq %d, last write %s); the filer then answered %s (filer_get seq %d)'
                       % (c.client, path, c.seq, tag, content(h, g), g.seq))
    return r.result('FC1')


def writer_pairs(h, need_flags=None, forbid=()):
    """Pairs of handles of two mounts on one path, each with a close."""
    by_path = {}
    for hd in h.handles.values():
        cl = [o for o in hd['ops'] if o.verb == 'close']
        if cl:
            by_path.setdefault(hd['open'].path, []).append((hd, cl[0]))
    for path, hs in sorted(by_path.items()):
        for i in range(len(hs)):
            for j in range(i + 1, len(hs)):
                if hs[i][0]['open'].client != hs[j][0]['open'].client:
                    yield path, hs[i], hs[j]


def whole_writer(h, hd, close):
    """The handle wrote the whole file with its own tag: its last
    acknowledged write before the close is at offset 0."""
    tag = h.last_write_before(hd, close)
    if tag in (None, 'unsure'):
        return tag
    w = [o for o in hd['ops'] if o.verb == 'write' and o.args['tag'] == tag][0]
    return tag if w.args['off'] == 0 else None


def judge_one_winner(r, h, name, path, a, b, get):
    (ha, ca), (hb, cb) = a, b
    ta, tb = whole_writer(h, ha, ca), whole_writer(h, hb, cb)
    oks = [x for x in ((ca, ta), (cb, tb)) if x[0].ok]
    failed = [x[0] for x in ((ca, ta), (cb, tb)) if x[0].failed]
    for c in failed:
        r.notes.append('%s: %s %s close failed with %s' % (name, path, c.client, c.err))
    r.judge((name, ca.seq, cb.seq))
    if len(oks) != 1:
        r.f.append('%s: %s: %d of the two closes ok (%s ok=%s, %s ok=%s), want exactly one'
                   % (name, path, len(oks), ca.client, ca.ok, cb.client, cb.ok))
        return
    if not h.whole(get, oks[0][1]):
        r.f.append('%s: %s: %s\'s close kept; the filer then answered %s, want the whole of %s (filer_get seq %d)'
                   % (name, path, oks[0][0].client, content(h, get), oks[0][1], get.seq))


def fc2(h):
    r = Row(h)
    for path, a, b in writer_pairs(h):
        (ha, ca), (hb, cb) = a, b
        fa, fb = h.flags(ca.client, ha['open']), h.flags(cb.client, hb['open'])
        if fa is None or fb is None or (fa | fb) & {'dlm', 'concurrentWriteMerge'}:
            continue
        oa, ob = ha['open'], hb['open']
        if before(ca, ob) or before(cb, oa):  # one handle closed before the other opened: not concurrent, not a case
            continue
        exists = any(o.verb in FILER_VERBS and o.path == path and o.ok and before(o, oa) and before(o, ob) for o in h.ops)
        if not exists or not (before(oa, ca) and before(oa, cb) and before(ob, ca) and before(ob, cb)):
            r.unknown('FC2 %s: the file not shown to exist before the opens, or an open not before both closes' % path)
            continue
        if ca.pending or cb.pending or whole_writer(h, ha, ca) in (None, 'unsure') or whole_writer(h, hb, cb) in (None, 'unsure'):
            r.unknown('FC2 %s: a close pending, or a writer did not write the whole file with an acknowledged write' % path)
            continue
        get = next((o for o in h.ops if o.verb == 'filer_get' and o.path == path and before(ca, o) and before(cb, o)), None)
        if h.filer_unanswered(get):
            r.unknown('FC2 %s: no answered filer_get after both closes' % path)
            continue
        if h.undeclared(min(oa.t0, ob.t0), get.t1):
            r.unknown('FC2 %s: an undeclared fault overlaps the case' % path)
            continue
        judge_one_winner(r, h, 'FC2', path, a, b, get)
    return r.result('FC2')


def pct(xs, p):
    xs = sorted(xs)
    return xs[min(len(xs) - 1, int(round(p / 100.0 * (len(xs) - 1))))]


def delay_window(h, b, lo, hi):
    """The seq of B's sub_delay window that covers [lo, hi]; None when no
    such window overlaps it; False when one overlaps it but does not cover it."""
    ws = [(s, a, z) for s, a, z in h.faults if h.by_seq[s].verb == 'sub_delay' and h.by_seq[s].client == b
          and a <= hi and z >= lo]
    if not ws:
        return None
    s, a, z = ws[0]
    return s if len(ws) == 1 and a < lo and z >= hi else False


def fc3(h):
    """Two arms judged apart (FUSE-JUDGE r1): plain, and delayed (B's path
    to the filer's gRPC port delayed by a declared sub_delay window from
    before B's listdir to the end of the case). The row's verdict is the
    worse of the two; an arm with no case is UNKNOWN."""
    by = {a: fc3_arm(h, a) for a in ('plain', 'delayed')}
    vs = [v['verdict'] for v in by.values()]
    verdict = 'FAIL' if 'FAIL' in vs else 'UNKNOWN' if 'UNKNOWN' in vs else 'PASS'
    return {'verdict': verdict, 'findings': [f for v in by.values() for f in v['findings']], 'by_arm': by}


def mkdir_to_listed(h, b, d, ls):
    """(ms from A's ok mkdir of d to B's first ok listdir of d, the ENOENT
    answers of B's listdir of d between them), or None with no such
    mkdir before ls."""
    mk = [o for o in h.ops if o.verb == 'mkdir' and o.client != b and o.path == d and o.ok and before(o, ls)]
    if not mk:
        return None
    b_ls = [o for o in h.ops if o.verb == 'listdir' and o.client == b and o.path == d and before(mk[-1], o) and not o.pending]
    first = next((o for o in b_ls if o.ok), None)
    if first is None:
        return None
    return (first.t1 - mk[-1].t1) / 1e6, len([o for o in b_ls if before(o, first) and o.failed and o.err == 'ENOENT'])


def fc3_arm(h, arm):
    r = Row(h)
    delays, enoent, old, listed, listed_enoent = [], 0, 0, [], 0
    for c in closes(h):
        hd = h.handle_of(c)
        cr = hd['open']
        if 'creat' not in (cr.args.get('flags') or []) or not c.ok:
            continue
        path = cr.path
        parent = path.rsplit('/', 1)[0] or '/'
        tag = h.last_write_before(hd, c)
        for b in sorted({o.client for o in h.ops if o.verb == 'listdir' and o.client != c.client}):
            fl = h.mount_at(b, cr)
            ls = [o for o in h.ops if o.verb == 'listdir' and o.client == b and o.path == parent and o.ok and before(o, cr)]
            if fl is None or not ls or (cr.t0 - ls[-1].t1) >= fl.args['cache_meta_ttl_sec'] * S:
                continue
            opens = [o for o in h.ops if o.verb == 'open' and o.client == b and o.path == path and before(c, o)]
            hi = max([o.t1 if o.t1 is not None else h.end for o in opens] + [c.t1])
            win = delay_window(h, b, ls[-1].t0, hi)
            if (arm == 'delayed') != bool(win):
                continue
            named = {win} if win else set()
            ml = mkdir_to_listed(h, b, parent, ls[-1])
            if ml is not None:
                listed.append(ml[0])
                listed_enoent += ml[1]
            if tag in (None, 'unsure'):
                r.unknown('FC3 %s %s: A\'s write not acknowledged before its close' % (arm, path))
                continue
            first_good = None
            for o in opens:
                if o.pending:
                    r.unknown('FC3 %s %s: %r pending' % (arm, path, o))
                    continue
                if h.undeclared(ls[-1].t0, o.t1, named):
                    r.unknown('FC3 %s %s: an undeclared fault overlaps %r' % (arm, path, o))
                    continue
                rd = [x for x in h.handles[o.res['handle']]['ops'] if x.verb == 'read'] if o.ok else []
                if o.ok and (not rd or rd[0].pending):
                    r.unknown('FC3 %s %s: %r has no answered read' % (arm, path, o))
                    continue
                r.judge((c.seq, b))
                if o.ok and h.whole(rd[0], tag):
                    if first_good is None:
                        first_good = o
                    continue
                if o.failed and o.err == 'ENOENT':
                    enoent += 1
                else:
                    old += 1
                r.f.append('FC3 %s %s: %r after A\'s close (seq %d): %s' % (arm, path, o, c.seq, 'not found' if o.failed and o.err == 'ENOENT'
                                                                         else (o.err if o.failed else content(h, rd[0]))))
            if first_good is not None:
                delays.append((first_good.t0 - c.t1) / 1e6)
    r.numbers = {'repetitions': len(delays), 'not_found': enoent, 'other_content': old}
    if listed:   # FUSE-JUDGE r2: the new directory reaches B's listing over its stream (contract M2)
        r.numbers.update({'mkdir_to_listed_ms': listed, 'listdir_not_found': listed_enoent})
    if len(delays) >= 30:
        r.numbers.update({'delay_ms_p50': pct(delays, 50), 'delay_ms_p99': pct(delays, 99), 'delay_ms_max': max(delays)})
    elif delays:
        r.notes.append('FC3 %s: %d repetitions; the delay distribution needs at least 30' % (arm, len(delays)))
    return r.result('FC3 %s' % arm)


def fc4(h):
    r = Row(h)
    counts = {'old whole': 0, 'new whole': 0, 'mixed': 0, 'error': 0}
    for c in closes(h):
        hd = h.handle_of(c)
        if not c.ok:
            continue
        new = h.last_write_before(hd, c)
        ws = [o for o in hd['ops'] if o.verb == 'write']
        if new in (None, 'unsure') or not ws:
            continue
        for bh in h.handles.values():
            bo = bh['open']
            if bo.client == c.client or bo.path != hd['open'].path or not before(bo, ws[0]):
                continue
            for rd in bh['ops']:
                if rd.verb != 'read' or not before(c, rd) or rd.pending:
                    continue
                segs = rd.res.get('segments') if rd.ok else None
                if rd.failed:
                    k = 'error'
                elif h.whole(rd, new):
                    k = 'new whole'
                elif len(segs) == 1 and segs[0][2] not in SPECIAL and h.whole(rd, segs[0][2]):
                    k = 'old whole'
                else:
                    k = 'mixed'
                counts[k] += 1
                r.notes.append('FC4 %s: %r through the handle opened before the rewrite: %s' % (bo.path, rd, k))
    r.numbers = counts
    return r.result('FC4', recorded=True)


def fc5(h):
    r = Row(h)
    for c in closes(h):
        hd = h.handle_of(c)
        path = hd['open'].path
        ws = [o for o in hd['ops'] if o.verb == 'write']
        if not ws:
            continue
        un = [o for o in h.ops if o.verb == 'unlink' and o.path == path and o.client != c.client and o.ok
              and before(ws[-1], o) and before(o, c)]
        if not un:
            continue
        tag = h.last_write_before(hd, c)
        lk = h.first_after('filer_lookup', path, c)
        if c.pending or tag in (None, 'unsure') or h.filer_unanswered(lk):
            r.unknown('FC5 %s: the close pending, a write not acknowledged, or no answered filer_lookup after the close' % path)
            continue
        # A's reads through the handle between the unlink and the close
        rds = [o for o in hd['ops'] if o.verb == 'read' and before(un[0], o) and o.t0 < c.t0]
        if any(not before(o, c) for o in rds):
            r.unknown('FC5 %s: a read through the handle pending or not ordered before the close' % path)
            continue
        if h.undeclared(ws[-1].t0, lk.t1):
            r.unknown('FC5 %s: an undeclared fault overlaps the case' % path)
            continue
        r.judge(c.seq)
        if lk.ok:
            r.f.append('FC5 %s: %s unlinked it (seq %d) while %s had it open; after %s\'s close (seq %d, %s) the name '
                       'exists again (filer_lookup seq %d): a flush recreated it'
                       % (path, un[0].client, un[0].seq, c.client, c.client, c.seq, 'ok' if c.ok else 'failed', lk.seq))
        for rd in rds:
            if not h.whole(rd, tag):
                r.f.append('FC5 %s: %s read through its open handle after the unlink (seq %d): %s, want the whole of %s'
                           % (path, c.client, rd.seq, content(h, rd), tag))
    return r.result('FC5')


def fc6(h):
    r = Row(h)
    lost = n = 0
    gaps = []   # per case: the close's completion to the kill's invoke, ms (FUSE-JUDGE r1)
    for c in closes(h):
        fl = h.flags(c.client, c)
        if not c.ok or fl is None or 'writebackCache' not in fl:
            continue
        hd = h.handle_of(c)
        path = hd['open'].path
        k = next((o for o in h.ops if o.verb == 'kill' and o.client == c.client and before(c, o)), None)
        if k is None:
            continue
        tag = h.last_write_before(hd, c)
        g = h.first_after('filer_get', path, k)
        if tag in (None, 'unsure') or h.filer_unanswered(g):
            # a pending kill has no completion, so no filer_get is after it
            r.unknown('FC6 %s: a write not acknowledged, or the kill pending or no answered filer_get after it' % path)
            continue
        if h.undeclared(c.t0, g.t1, {k.seq}):
            r.unknown('FC6 %s: an undeclared fault overlaps the case' % path)
            continue
        r.judge(c.seq)
        n += 1
        gaps.append([path, (k.t0 - c.t1) / 1e6])
        if not h.whole(g, tag):
            lost += 1
            r.f.append('FC6 %s: %s closed ok (seq %d) and was killed (seq %d); the filer then answered %s'
                       % (path, c.client, c.seq, k.seq, content(h, g)))
    if n:
        r.numbers = {'repetitions': n, 'lost': lost, 'close_to_kill_ms': gaps}
    return r.result('FC6')


def cut_window(h, client, kind, at_least_s):
    """(cut, uncut) pairs of the mount whose guaranteed span, from the
    cut's completion to the uncut's invoke, is at least at_least_s."""
    down, up = (('cut', 'uncut') if kind == 'link' else ('sub_cut', 'sub_restore'))
    out = []
    for o in h.ops:
        if o.verb == down and o.client == client and o.ok:
            u = next((x for x in h.ops if x.verb == up and x.client == client and x.ok and before(o, x)), None)
            if u is not None and u.t0 - o.t1 >= at_least_s * S:
                out.append((o, u))
    return out


def fc7(h):
    r = Row(h)
    for path, a, b in writer_pairs(h):
        for (ha, ca), (hb, cb) in ((a, b), (b, a)):
            oa, ob = ha['open'], hb['open']
            fa, fb = h.flags(oa.client, oa), h.flags(ob.client, ob)
            if fa is None or fb is None or 'dlm' not in fa or 'dlm' not in fb or not oa.ok:
                continue
            for cut, uncut in cut_window(h, oa.client, 'link', 15):
                if not (before(oa, cut) and before(cut, ob) and before(ob, uncut) and before(ob, ca)):
                    continue
                if ca.pending or cb.pending or uncut.pending or not before(uncut, ca) or not before(uncut, cb) \
                        or whole_writer(h, ha, ca) in (None, 'unsure') or whole_writer(h, hb, cb) in (None, 'unsure'):
                    r.unknown('FC7 %s: a close pending or not after the uncut, or a writer without a whole acknowledged write' % path)
                    continue
                get = next((o for o in h.ops if o.verb == 'filer_get' and o.path == path and before(ca, o) and before(cb, o)), None)
                if h.filer_unanswered(get):
                    r.unknown('FC7 %s: no answered filer_get after both closes' % path)
                    continue
                if h.undeclared(oa.t0, get.t1, {cut.seq}):
                    r.unknown('FC7 %s: an undeclared fault overlaps the case' % path)
                    continue
                judge_one_winner(r, h, 'FC7', path, (ha, ca), (hb, cb), get)
    return r.result('FC7')


def fc8_arm_of(h, la, cut):
    """FUSE-JUDGE r3: 'leased' if the cut was invoked at least 6 s after A's
    lock completed; 'fresh' if it was invoked within 1 s of it and A held no
    lock on any file in the 30 s before this lock; else None."""
    gap = cut.t0 - la.t1
    if gap >= 6 * S:
        return 'leased'
    if gap > S:
        return None
    for o in h.ops:
        if o.verb not in ('lock', 'trylock') or o.client != la.client or o is la or not before(o, la) or not o.ok:
            continue
        hd = h.handle_of(o)
        end = next((x for x in hd['ops'] if x.verb in ('unlock', 'close') and before(o, x)), None)
        if end is None or end.t0 > la.t0 - 30 * S:
            return None
    return 'fresh'


def fc8_arm(h, arm):
    """One arm of FC-8 (FUSE-JUDGE r3). 8a, released: B's blocking lock,
    invoked within 10 s of the cut's completion, completes ok within 25 s of
    it; a lock still pending, or granted later, is a FAIL (rule 2's
    exception), not a missing case. 8b, told, judged only when 8a holds:
    some operation of A on its handle invoked after the uncut's completion
    fails. Preconditions as r2: A idle on that handle from the cut to the
    uncut's completion; after the uncut A writes, syncs, then unlocks."""
    r = Row(h)
    grants = []
    for la in h.ops:
        if la.verb != 'lock' or not la.ok:
            continue
        fa = h.flags(la.client, la)
        if fa is None or 'dlm' not in fa:
            continue
        hd = h.handle_of(la)
        for cut, uncut in cut_window(h, la.client, 'link', 40):
            if not before(la, cut) or fc8_arm_of(h, la, cut) != arm:
                continue
            lb = [o for o in h.ops if o.verb == 'lock' and o.client != la.client and before(cut, o) and o.t0 - cut.t1 <= 10 * S
                  and h.handle_of(o)['open'].path == hd['open'].path and o.args.get('range') == la.args.get('range')
                  and 'dlm' in (h.flags(o.client, o) or ())]
            if not lb:
                continue
            lb = lb[0]
            during = [o for o in hd['ops'] if overlaps(o, cut.t0, uncut.t1)]
            if during:
                r.unknown('FC8 %s: %r on the locked handle was invoked or in flight between the cut and the uncut completion'
                          % (arm, during[0]))
                continue
            if h.undeclared(la.t0, uncut.t1, {cut.seq}):   # the cut lasts >= 40 s: 8a's 25 s lie inside it
                r.unknown('FC8 %s: an undeclared fault overlaps the case' % arm)
                continue
            r.judge((la.seq, cut.seq))
            granted = lb.ok and lb.t1 - cut.t1 <= 25 * S
            grants.append(round((lb.t1 - cut.t1) / 1e9, 3) if lb.ok else None)
            if not granted:
                r.f.append('FC8 %s: %s held the lock (seq %d) and was cut (seq %d); %s\'s lock (seq %d) %s: not released within 25 s'
                           % (arm, la.client, la.seq, cut.seq, lb.client, lb.seq,
                              'is still pending' if lb.pending else 'failed with %s' % lb.err if lb.failed
                              else 'was granted %.1f s after the cut' % ((lb.t1 - cut.t1) / 1e9)))
                continue
            # 8b, judged only when 8a holds; its own precondition (FUSE-JUDGE r3 at 6aac8fdb): after the uncut A
            # writes and syncs under its lock, then unlocks
            after = [o for o in hd['ops'] if before(uncut, o)]
            verbs = [o.verb for o in after]
            w = verbs.index('write') if 'write' in verbs else None
            f = verbs.index('fsync', w) if w is not None and 'fsync' in verbs[w:] else None
            if f is None or 'unlock' not in verbs[f:]:
                r.unknown('FC8 %s: after the uncut %s did not write, sync and then unlock on its handle: 8b not judged'
                          % (arm, la.client))
                continue
            if any(o.pending for o in after):
                r.unknown('FC8 %s: an operation of %s after the uncut pending: 8b not judged' % (arm, la.client))
                continue
            if h.undeclared(la.t0, max(o.t1 for o in after), {cut.seq}):
                r.unknown('FC8 %s: an undeclared fault overlaps the case: 8b not judged' % arm)
                continue
            if not [o for o in after if o.failed]:
                r.f.append('FC8 %s: %s held the lock (seq %d), was cut %.1f s, %s took it (seq %d); every later operation of %s '
                           'answered ok, the unlock included: %s was never told'
                           % (arm, la.client, la.seq, (uncut.t0 - cut.t1) / 1e9, lb.client, lb.seq, la.client, la.client))
    if grants:
        r.numbers['cut_to_grant_s'] = grants
    return r


def fc8(h):
    """FC-8 judged per arm (leased, fresh); the row is the worst."""
    by = {arm: fc8_arm(h, arm).result('FC8 %s' % arm) for arm in ('leased', 'fresh')}
    vs = [v['verdict'] for v in by.values()]
    verdict = 'FAIL' if 'FAIL' in vs else 'UNKNOWN' if 'UNKNOWN' in vs else 'PASS'
    return {'verdict': verdict, 'findings': [f for v in by.values() for f in v['findings']], 'by_arm': by}


def fc11(h):
    """FUSE-JUDGE r3 FC-11, mutual exclusion with both mounts connected. A
    case: A's dlm lock (the first) held at least 6 s and unlocked ok; its
    next lock on the same handle and range (the second) completed ok W s
    after that unlock completed, 12.5 <= W < 16.5; B's non-blocking lock
    attempts (FUSE-JUDGE r4: shared locks from a read-only handle, since
    with -dlm a write open holds a whole-file lock until close), from a
    mount with -dlm, on the same path and range after the
    second lock completed; unless one is ok, the first invoked within 0.5 s
    of that lock, at most 0.5 s apart, the last at least 5 s after it, and
    each failure EAGAIN or EACCES (anything else: UNKNOWN);
    A's unlock invoked after B's last attempt completed, nothing else of A
    on that handle in between; no fault window. FAIL: an attempt of B,
    invoked after A's second lock completed and completed before A's unlock
    was invoked, is ok. Recorded per case: W, the time from A's second lock
    to B's grant, and the filer's "lost to another session" lines read
    after the case."""
    r = Row(h)
    rec = []
    for l2 in h.ops:
        if l2.verb != 'lock' or not l2.ok or 'dlm' not in (h.flags(l2.client, l2) or ()):
            continue
        hd = h.handle_of(l2)
        mine = hd['ops']
        prev = [o for o in mine if before(o, l2) and o.verb in ('lock', 'unlock')]
        if len(prev) < 2 or prev[-1].verb != 'unlock' or prev[-2].verb != 'lock':
            continue
        l1, u1 = prev[-2], prev[-1]
        if not (l1.ok and u1.ok and l1.args.get('range') == l2.args.get('range') == u1.args.get('range')):
            continue
        if u1.t0 - l1.t1 < 6 * S:
            continue
        w = (l2.t1 - u1.t1) / 1e9
        if not 12.5 <= w < 16.5:
            continue
        u2 = next((o for o in mine if before(l2, o)), None)
        if u2 is None or u2.verb != 'unlock':
            continue
        path, rng = hd['open'].path, l2.args.get('range')
        tries = [o for o in h.ops if o.verb == 'trylock' and o.client != l2.client and before(l2, o)
                 and 'dlm' in (h.flags(o.client, o) or ())           # a lock without -dlm is local: says nothing
                 and o.args.get('shared') is True                    # r4: shared attempts from a read-only handle
                 and 'wr' not in (h.handle_of(o)['open'].args.get('flags') or ['wr'])
                 and h.handle_of(o)['open'].path == path and o.args.get('range') == rng and o.t0 < u2.t0]
        if not tries:
            continue
        if not before(tries[-1], u2):
            r.unknown('FC11 %s: B\'s attempt %r not completed before A\'s unlock was invoked' % (path, tries[-1]))
            continue
        if h.undeclared(l1.t0, u2.t1, set()):
            r.unknown('FC11 %s: a fault window overlaps the case' % path)
            continue
        ok = [o for o in tries if o.ok]   # a grant is the finding whatever the other attempts did
        odd = [o for o in tries if o.failed and o.err not in ('EAGAIN', 'EACCES')]
        if odd and not ok:   # only EAGAIN or EACCES says "held by another"
            r.unknown('FC11 %s: B\'s attempt %r failed with %s' % (path, odd[0], odd[0].err))
            continue
        gaps = [b.t0 - a.t0 for a, b in zip(tries, tries[1:])]
        if not ok and (tries[0].t0 - l2.t1 > S // 2 or any(g > S // 2 for g in gaps) or tries[-1].t0 - l2.t1 < 5 * S):
            r.unknown('FC11 %s: B\'s attempts do not cover the sweep (the first within 0.5 s of A\'s second lock, '
                      'at most 0.5 s apart, the last at least 5 s after it)' % path)
            continue
        r.judge(l2.seq)
        log = next((o for o in h.ops if o.verb == 'filer_log' and before(u2, o)), None)
        lost = len(log.res.get('lines') or []) if log is not None and log.ok else None
        rec.append([path, round(w, 3), round((ok[0].t1 - l2.t1) / 1e9, 3) if ok else None, lost])
        if ok:
            r.f.append('FC11 %s: A held the lock (second lock seq %d, %.1f s after its unlock) and B\'s attempt (seq %d) was granted '
                       '%.2f s later, both mounts connected: two holders' % (path, l2.seq, w, ok[0].seq, (ok[0].t1 - l2.t1) / 1e9))
    if rec:   # [path, W, A's second lock to B's grant (None: never), the filer's "lost" lines after the case]
        r.numbers['cases'] = rec
    return r.result('FC11')


def dir_changes(h, b, d, cut, rest):
    """Each name of directory d whose last acknowledged change by another
    client inside (cut, rest) created or removed it: (created, removed).
    A rename removes its source and creates its destination."""
    last = []
    for o in h.ops:
        if o.client == b or not o.ok or not (before(cut, o) and before(o, rest)):
            continue
        ch = []
        if o.verb in ('unlink', 'rmdir'):
            ch = [(o.path, 'removed')]
        elif o.verb == 'mkdir' or (o.verb == 'open' and 'creat' in (o.args.get('flags') or [])):
            ch = [(o.path, 'created')]
        elif o.verb == 'rename':
            ch = [(o.path, 'removed'), (o.args['to'], 'created')]
        for p, k in ch:
            if p.rsplit('/', 1)[0] == d:
                last.append((o.t1, p.rsplit('/', 1)[1], k))
    final = {}
    for _, n, k in sorted(last):
        final[n] = k
    return {n for n, k in final.items() if k == 'created'}, {n for n, k in final.items() if k == 'removed'}


def touches(o, d):
    return any((p or '').rsplit('/', 1)[0] == d for p in (o.path, o.args.get('to')))


def live_stream(h, b, d, cut):
    """FUSE-JUDGE r2 (exact at 83e90360): B's stream was live when the cut
    began. Before the cut, and with no other cut of B after them, A made
    three changes in d (a mkdir each), each invoked after B's listdir
    showed the one before, B's listdir showed each within 1 s of A's
    completion, and all three lie inside 10 s (from the first mkdir's
    invoke to the third listing's completion): at most one distrust falls
    among them, so one pair reached B by an event."""
    shown = []
    for p in h.ops:
        if p.verb != 'mkdir' or p.client == b or not p.ok or p.path.rsplit('/', 1)[0] != d or not before(p, cut):
            continue
        if any(x.verb == 'sub_cut' and x.client == b and x is not cut and before(p, x) and before(x, cut) for x in h.ops):
            continue
        name = p.path.rsplit('/', 1)[1]
        ls = next((o for o in h.ops if o.verb == 'listdir' and o.client == b and o.path == d and o.ok and before(p, o)
                   and name in (o.res.get('names') or [])), None)
        if ls is not None and before(ls, cut) and ls.t1 - p.t1 <= S:
            shown.append((p, ls))
    return any(before(l1, p2) and before(l2, p3) and l3.t1 - p1.t0 <= 10 * S
               for p1, l1 in shown for p2, l2 in shown for p3, l3 in shown)


def fc9_mechanism(h, mech):
    r = Row(h)
    stale, ages = [], []
    for b in sorted({o.client for o in h.ops if o.verb == 'sub_cut'}):
        for cut, rest in cut_window(h, b, 'sub', 0):
            if cut.args['mechanism'] != mech:
                continue
            busy = [o for o in h.ops if o.client == b and o.verb not in ('sub_cut', 'sub_restore') and overlaps(o, cut.t0, rest.t1)]
            if busy:
                r.unknown('FC9 %s: %r ran between the cut and the restore' % (mech, busy[0]))
                continue
            for d in sorted({o.path for o in h.ops if o.verb == 'listdir' and o.client == b and o.ok and before(o, cut)}):
                edge = [o for o in h.ops if o.client != b and o.verb in ('open', 'unlink', 'rmdir', 'rename', 'mkdir') and touches(o, d)
                        and overlaps(o, cut.t1, rest.t0) and not (before(cut, o) and before(o, rest))]
                if edge:
                    r.unknown('FC9 %s %s: %r overlaps the cut\'s edges' % (mech, d, edge[0]))
                    continue
                created, removed = dir_changes(h, b, d, cut, rest)
                if not created and not removed:
                    continue
                if not live_stream(h, b, d, cut):
                    r.notes.append("FC9 %s %s: B's stream not shown live before the cut (seq %d): not a case" % (mech, d, cut.seq))
                    continue
                seen, failed = [], False
                for ls in h.ops:
                    if ls.verb != 'listdir' or ls.client != b or ls.path != d or not before(rest, ls):
                        continue
                    if ls.pending or not ls.ok:
                        r.unknown('FC9 %s %s: %r %s' % (mech, d, ls, 'pending' if ls.pending else 'failed: %s' % ls.err))
                        continue
                    names = set(ls.res.get('names') or [])
                    bad = sorted((removed & names) | (created - names))
                    age = (ls.t0 - rest.t1) / 1e9
                    for n in bad:
                        stale.append([d + '/' + n, age])
                    seen.append((age, bool(bad)))
                    if ls.t0 - rest.t1 < 2 * S:
                        continue
                    if h.undeclared(cut.t0, ls.t1, {cut.seq}):
                        r.unknown('FC9 %s %s: an undeclared fault overlaps the case' % (mech, d))
                        continue
                    r.judge((cut.seq, d))
                    if bad and not failed:
                        failed = True
                        r.f.append('FC9 %s %s: %r, %.1f s after the restore, shows removed %s and misses created %s'
                                   % (mech, d, ls, age, sorted(removed & names), sorted(created - names)))
                if seen:   # [dir, cut length, last stale and first right from the restore's completion, first right from the cut's]
                    last, fresh = stale_ages(seen)
                    ages.append([d, cut.args['length_s'], last, fresh,
                                 None if fresh is None else fresh + (rest.t1 - cut.t1) / 1e9])
    if stale:
        r.numbers['stale_seen'] = stale
    if ages:
        r.numbers['ages'] = ages
    return r.result('FC9 %s' % mech)


def stale_ages(seen):
    """[the age of the last stale listing, the age of the first right one
    after it]; None where there is none."""
    last = max((a for a, bad in seen if bad), default=None)
    fresh = min((a for a, bad in seen if not bad and (last is None or a > last)), default=None)
    return [last, fresh]


def fc9(h):
    """Judged once per mechanism: reset, drop, and none (the control: a
    sub_cut that applies nothing, FUSE-JUDGE r1). The row's verdict is the
    worst: FAIL, else UNKNOWN (a mechanism not run is UNKNOWN), else PASS.
    With drop no result is expected: its FAIL is a finding about a stalled
    subscription, and its ages are the result."""
    by = {m: fc9_mechanism(h, m) for m in ('reset', 'drop', 'none')}
    vs = [v['verdict'] for v in by.values()]
    verdict = 'FAIL' if 'FAIL' in vs else 'UNKNOWN' if 'UNKNOWN' in vs else 'PASS'
    return {'verdict': verdict, 'findings': [f for v in by.values() for f in v['findings']], 'by_mechanism': by}


FC10_ARMS = [(arm, mode) for mode in ('default', 'concurrentWriteMerge') for arm in ('before', 'after')]


def fc10_cases(h):
    """Each FC-10 case: (arm, mode, A's append handle, its close, B's chmod,
    the old tag), for A's handles opened for append with one write. Not a
    case: a chmod that failed, overlaps A's close, or was invoked before
    A's write completed; mounts that do not both carry exactly the arm's
    flags (none, or concurrentWriteMerge alone); no ok filer_lookup before
    A's open showing a mode other than the chmod's (a chmod that changes
    nothing proves nothing)."""
    out = []
    for c in closes(h):
        hd = h.handle_of(c)
        op = hd['open']
        ws = [o for o in hd['ops'] if o.verb == 'write']
        if 'append' not in (op.args.get('flags') or ()) or len(ws) != 1:
            continue
        path = op.path
        prev = [x for x in closes(h) if x.ok and x is not c and h.handle_of(x)['open'].path == path and before(x, op)]
        old = whole_writer(h, h.handle_of(prev[-1]), prev[-1]) if prev else None
        fl = h.flags(c.client, c)
        pre = [o for o in h.ops if o.verb == 'filer_lookup' and o.path == path and before(o, op)]
        for ch in h.ops:
            if ch.verb != 'chmod' or ch.client == c.client or ch.path != path or not before(ws[0], ch) or not ch.ok:
                continue
            arm = 'before' if before(ch, c) else 'after' if before(c, ch) else None
            fb = h.flags(ch.client, ch)
            if arm is None or fl is None or old in (None, 'unsure') or fl != fb or fl not in (set(), {'concurrentWriteMerge'}):
                continue
            if not pre or not pre[-1].ok or (pre[-1].res['mode'] & 0o7777) == ch.args['mode']:
                continue
            out.append((arm, 'concurrentWriteMerge' if fl else 'default', hd, c, ch, old))
    return out


def fc10(h):
    """FUSE-JUDGE r1 (frozen 12-09 09:45Z): A appended one tag T and has not
    closed; B's chmod to m completed before A's close (arm before) or after
    it (arm after). PASS: A's close ok, the file is the old content followed
    by the whole of T, the mode is m. Judged per arm and per mode (default,
    -concurrentWriteMerge); the row is the worst."""
    rows = {'%s %s' % k: Row(h) for k in FC10_ARMS}
    for arm, mode, hd, c, ch, old in fc10_cases(h):
        r = rows['%s %s' % (arm, mode)]
        path, w = hd['open'].path, [o for o in hd['ops'] if o.verb == 'write'][0]
        end = max(c, ch, key=lambda o: o.t1 if o.t1 is not None else h.end)
        g = next((o for o in h.ops if o.verb == 'filer_get' and o.path == path and before(end, o)), None)
        lk = next((o for o in h.ops if o.verb == 'filer_lookup' and o.path == path and before(end, o)), None)
        if c.pending or h.filer_unanswered(g) or lk is None or lk.pending or not w.ok or not before(w, c):
            r.unknown('FC10 %s %s %s: the close pending, the append not acknowledged before it, or no answered filer_get and filer_lookup after both' % (arm, mode, path))
            continue
        hi = max(g.t1, lk.t1)
        others = [o for o in h.ops if o.path == path and o not in (hd['open'], ch, g, lk) and o.verb not in FILER_VERBS
                  and (o.verb not in HANDLE_VERBS or o.args['handle'] != hd['open'].res['handle']) and overlaps(o, hd['open'].t0, hi)]
        if others:
            r.unknown('FC10 %s %s: another operation on %s: %r' % (arm, mode, path, others[0]))
            continue
        if h.undeclared(hd['open'].t0, hi):
            r.unknown('FC10 %s %s %s: an undeclared fault overlaps the case' % (arm, mode, path))
            continue
        r.judge(c.seq)
        m, tag = ch.args['mode'], w.args['tag']
        want = [[0, h.acked_len.get(old), old], [w.args['off'], h.acked_len.get(tag), tag]]
        if c.failed:
            r.f.append('FC10 %s %s %s: A\'s close failed with %s' % (arm, mode, path, c.err))
        elif g.failed or g.res['segments'] != want or w.args['off'] != h.acked_len.get(old):
            r.f.append('FC10 %s %s %s: the filer answered %s; want the old content and the whole of %s'
                       % (arm, mode, path, content(h, g), tag))
        elif lk.failed or (lk.res['mode'] & 0o7777) != m:
            r.f.append('FC10 %s %s %s: mode %s, want %04o' % (arm, mode, path, 'not found' if lk.failed else
                                                            '%04o' % (lk.res['mode'] & 0o7777), m))
    by = {k: r.result('FC10 %s' % k) for k, r in rows.items()}
    vs = [v['verdict'] for v in by.values()]
    verdict = 'FAIL' if 'FAIL' in vs else 'UNKNOWN' if 'UNKNOWN' in vs else 'PASS'
    return {'verdict': verdict, 'findings': [f for v in by.values() for f in v['findings']], 'by_arm': by}


FC12_MODES = {frozenset(): 'default', frozenset({'concurrentWriteMerge'}): 'concurrentWriteMerge',
              frozenset({'dlm'}): 'dlm'}
FC12_ARMS = [(arm, mode) for mode in FC12_MODES.values() for arm in ('clean', 'kill', 'cut', 'cut_reply', 'handover')]


def fc12_records(hd):
    """A handle's records in write order: (write, the fsync that publishes
    it or None). The fsync is the handle's next one after the write, with
    no other write of the handle before it."""
    ops, out = hd['ops'], []
    for i, w in enumerate(ops):
        if w.verb != 'write':
            continue
        f = None
        for o in ops[i + 1:]:
            if o.verb == 'write':
                break
            if o.verb == 'fsync' and before(w, o):
                f = o
                break
        out.append((w, f))
    return out


def fc12_cases(h):
    """Each FC-12 case: (arm, mode, path, the two handles, the old tag, the
    filer_get, the faults it names). A case: two mounts' handles on one path,
    both opened with append, both opens completed before either handle's
    first write; both mounts carry the same flags, none, concurrentWriteMerge
    or dlm alone; a whole old content written and closed before the opens;
    an answered filer_get after every operation of both handles. The arm is
    the kill, cut or handover of one of the two mounts inside the case, or
    clean when there is none."""
    out = []
    by_path = {}
    for hd in h.handles.values():
        if 'append' in (hd['open'].args.get('flags') or ()):
            by_path.setdefault(hd['open'].path, []).append(hd)
    for path, hs in sorted(by_path.items()):
        for i in range(len(hs)):
            for j in range(i + 1, len(hs)):
                a, b = sorted((hs[i], hs[j]), key=lambda x: x['open'].client)
                if a['open'].client == b['open'].client:
                    continue
                ws = [o for hd in (a, b) for o in hd['ops'] if o.verb == 'write']
                if not ws or not all(before(hd['open'], w) for hd in (a, b) for w in ws):
                    continue
                fa, fb = h.flags(a['open'].client, a['open']), h.flags(b['open'].client, b['open'])
                if fa is None or fa != fb or frozenset(fa) not in FC12_MODES:
                    continue
                prev = [x for x in closes(h) if x.ok and h.handle_of(x)['open'].path == path
                        and h.handle_of(x) not in (a, b) and before(x, a['open']) and before(x, b['open'])]
                old = whole_writer(h, h.handle_of(prev[-1]), prev[-1]) if prev else None
                if old in (None, 'unsure'):
                    continue
                last = [o for hd in (a, b) for o in hd['ops']]
                g = None
                if all(not o.pending for o in last):
                    g = next((o for o in h.ops if o.verb == 'filer_get' and o.path == path
                              and all(before(x, o) for x in last)), None)
                lo, hi = min(a['open'].t0, b['open'].t0), (g.t1 if g is not None and g.t1 is not None else h.end)
                clients = {a['open'].client, b['open'].client}
                acts = [o for o in h.ops if o.verb in ('kill', 'cut', 'cut_reply', 'handover') and o.client in clients and overlaps(o, lo, hi)]
                kinds = {o.verb for o in acts}
                if len(kinds) > 1:
                    continue
                arm = kinds.pop() if kinds else 'clean'
                miss = fc12_arm_miss(h, arm, acts, a, b)
                out.append((arm, FC12_MODES[frozenset(fa)], path, a, b, old, g, {o.seq for o in acts if o.verb != 'handover'}, miss))
    return out


def fc12_arm_miss(h, arm, acts, a, b):
    """Why the case is not its arm as FUSE-JUDGE r6 writes it, or None. A
    record of a kill, cut or handover is not enough; the arm's own order must
    hold. handover: ok; after it the handed-over mount has a completed write,
    and the other mount a write whose fsync is ok, wholly between that write's
    completion and the invocation of the first mount's next fsync. kill:
    invoked after an fsync of the killed mount was invoked and before it
    completed. cut: an fsync of the cut mount invoked between the cut's ok and
    the uncut's invocation. cut_reply (r10): the arming ok; the mount's first
    operation after it is an fsync, completed before the lift is invoked; and
    a completed fsync of the mount before the arming (it reached the filer)."""
    if arm == 'clean':
        return None
    act = acts[0]
    mine, other = (a, b) if a['open'].client == act.client else (b, a)
    fsyncs = [o for o in mine['ops'] if o.verb == 'fsync']
    if arm == 'handover':
        if not act.ok:
            return 'the handover did not complete ok'
        w = next((o for o in mine['ops'] if o.verb == 'write' and before(act, o)), None)
        if w is None or not w.ok:
            return 'no completed write of %s after the handover' % act.client
        f = next((o for o in fsyncs if w.t0 < o.t0), None)
        if f is None:
            return 'no fsync of %s after its write after the handover' % act.client
        recs = fc12_records(other)
        if not any(wb.t0 > w.t1 and fb is not None and fb.ok and fb.t1 < f.t0 for wb, fb in recs):
            return 'no record of the other mount acknowledged between the write of %s and its fsync' % act.client
        return None
    if arm == 'kill':
        if any(f.t0 < act.t0 and (f.t1 is None or act.t0 < f.t1) for f in fsyncs):
            return None
        return 'the kill is not across an fsync of %s' % act.client
    if arm == 'cut_reply':
        if fc12_reply_fsync(h, act, fsyncs) is None:
            return 'the first operation of %s after the arming is not an fsync completed before the lift' % act.client
        if not any(f.ok and f.t1 < act.t0 for f in fsyncs):
            return 'no fsync of %s completed ok before the arming: no operation at the filer shown' % act.client
        return None
    uncut = next((o for o in h.ops if o.verb == 'uncut' and o.client == act.client and o.t0 > act.t0), None)
    if not act.ok or uncut is None:
        return 'the cut did not complete ok or has no uncut'
    if any(act.t1 < f.t0 < uncut.t0 for f in fsyncs):
        return None
    return 'no fsync of %s invoked inside the cut' % act.client


def named_drop(h, named):
    return next(h.by_seq[s] for s in sorted(named) if h.by_seq[s].verb == 'cut_reply')


def fc12_reply_fsync(h, drop, fsyncs):
    """The fsync across a cut_reply drop: the mount's first operation after
    the arming completed ok, when it is one of fsyncs and completed before the
    lift was invoked; else None."""
    lift = next((o for o in h.ops if o.verb == 'uncut_reply' and o.client == drop.client and o.t0 > drop.t0), None)
    if not drop.ok or lift is None:
        return None
    first = next((o for o in h.ops if o.client == drop.client and o is not drop and o.t0 > drop.t1), None)
    if first is None or first not in fsyncs or first.pending or first.t1 is None or not first.t1 < lift.t0:
        return None
    return first


def fc12(h):
    """FUSE-JUDGE r6 FC-12 (append): A and B append records to one file
    through O_APPEND handles; a record is one write and the fsync that
    publishes it. PASS: in clean and handover every fsync is ok; in every arm
    each acknowledged record is in the file whole and once, each writer's
    acknowledged records in its order, a record not acknowledged whole once
    or absent, and the file is the old content followed by records and
    nothing else. Judged per arm and per mode; the row is the worst."""
    rows = {'%s %s' % k: Row(h) for k in FC12_ARMS}
    for arm, mode, path, a, b, old, g, named, miss in fc12_cases(h):
        r, name = rows['%s %s' % (arm, mode)], 'FC12 %s %s %s' % (arm, mode, path)
        if miss:
            r.unknown('%s: not a case of the arm: %s' % (name, miss))
            continue
        if h.filer_unanswered(g):
            r.unknown('%s: an operation of a handle pending, or no answered filer_get after both handles' % name)
            continue
        own = {a['open'], b['open'], g}
        others = [o for o in h.ops if o.path == path and o not in own and o.verb not in FILER_VERBS
                  and overlaps(o, min(a['open'].t0, b['open'].t0), g.t1)]
        if others:
            r.unknown('%s: another operation on the path: %r' % (name, others[0]))
            continue
        if h.undeclared(min(a['open'].t0, b['open'].t0), g.t1, named):
            r.unknown('%s: an undeclared fault overlaps the case' % name)
            continue
        r.judge((path, a['open'].seq, b['open'].seq))
        recs = {hd['open'].client: fc12_records(hd) for hd in (a, b)}
        length = {w.args['tag']: w.args['len'] for rs in recs.values() for w, _ in rs}
        acked = {w.args['tag'] for rs in recs.values() for w, f in rs if w.ok and f is not None and f.ok}
        if arm in ('clean', 'handover'):
            bad = [f for rs in recs.values() for _, f in rs if f is None or not f.ok]
            if bad:
                r.f.append('%s: an fsync %s, want every fsync ok in this arm'
                           % (name, 'missing or pending' if bad[0] is None or bad[0].pending else 'failed with %s (seq %d)' % (bad[0].err, bad[0].seq)))
        if g.failed:
            r.f.append('%s: the filer answered %s; want the old content followed by the records' % (name, content(h, g)))
            continue
        segs = g.res['segments']
        if not segs or segs[0] != [0, h.acked_len.get(old), old]:
            r.f.append('%s: the old content %s is not whole at offset 0: %s' % (name, old, json.dumps(segs[:3])))
            continue
        pos, seen, at = segs[0][1], {}, {}
        for off, ln, tag in segs[1:]:
            if off != pos:
                r.f.append('%s: a %s at offset %d, want the next record at %d (segments %s)'
                           % (name, 'gap' if off > pos else 'overlap', off, pos, json.dumps(segs)))
                break
            if tag not in length or ln != length[tag]:
                r.f.append('%s: at offset %d %s, want a whole record (segments %s)'
                           % (name, off, '%d bytes of %s' % (ln, tag), json.dumps(segs)))
                break
            seen[tag] = seen.get(tag, 0) + 1
            at.setdefault(tag, off)
            pos += ln
        else:
            if arm == 'kill':
                # r13 section 17: did the kill land inside the fsync (it failed or never completed)
                act = h.by_seq[min(named)]
                mine = a if a['open'].client == act.client else b
                f = next(o for o in mine['ops'] if o.verb == 'fsync' and o.t0 < act.t0 and (o.t1 is None or act.t0 < o.t1))
                key = 'fsync across the kill ok' if f.ok else 'fsync across the kill failed or never completed'
                r.numbers[key] = r.numbers.get(key, 0) + 1
                done, killed = (f.res or {}).get('done_ns'), (act.res or {}).get('kill_ns')
                if done is not None and killed is not None:
                    # both stamps from the killed mount's machine: one clock
                    k = 'kill stamped before the fsync completed (mount host clock)' if killed < done else 'kill stamped after the fsync completed (mount host clock)'
                    r.numbers[k] = r.numbers.get(k, 0) + 1
            if arm == 'cut_reply':
                # a recorded number (r8): did the record across the drop reach the file
                hd = a if a['open'].client == named_drop(h, named).client else b
                f = fc12_reply_fsync(h, named_drop(h, named), [o for o in hd['ops'] if o.verb == 'fsync'])
                w = next((w for w, wf in fc12_records(hd) if wf is f), None)
                key = 'record across the drop in the file' if w is not None and w.args['tag'] in seen else 'record across the drop absent'
                r.numbers[key] = r.numbers.get(key, 0) + 1
            twice = sorted(t for t, n in seen.items() if n > 1)
            missing = sorted(acked - set(seen))
            if twice:
                r.f.append('%s: record %s is in the file %d times' % (name, twice[0], seen[twice[0]]))
            if missing:
                r.f.append('%s: acknowledged record %s is not in the file' % (name, missing[0]))
            for c, rs in sorted(recs.items()):
                order = [at[w.args['tag']] for w, _ in rs if w.args['tag'] in acked and w.args['tag'] in at]
                if order != sorted(order):
                    r.f.append('%s: %s\'s acknowledged records are out of its order' % (name, c))
    for (arm, mode) in FC12_ARMS:
        r = rows['%s %s' % (arm, mode)]
        if arm == 'cut_reply' and r.judged and not r.numbers.get('record across the drop in the file'):
            # r10: the arm is for a reply lost after the filer applied the request
            r.unknown('FC12 cut_reply %s: the request did not reach the filer in any case (no record across the drop in the file)' % mode)
        if arm == 'kill' and r.judged and not r.numbers.get('fsync across the kill failed or never completed'):
            # r13 section 17: an fsync that completed ok in every case may have finished before the kill landed
            r.unknown('FC12 kill %s: the kill did not land inside an fsync in any case' % mode)
    by = {k: r.result('FC12 %s' % k) for k, r in rows.items()}
    vs = [v['verdict'] for v in by.values()]
    verdict = 'FAIL' if 'FAIL' in vs else 'UNKNOWN' if 'UNKNOWN' in vs else 'PASS'
    return {'verdict': verdict, 'findings': [f for v in by.values() for f in v['findings']], 'by_arm': by}


# ---- FC-13 (FUSE-JUDGE r5, r15 section 19): publish with RENAME_NOREPLACE ----

FC13_ARMS = ('overlap', 'after_fresh', 'after_delayed')
FC13_NOT_SENT = ('EINVAL', 'ENOSYS')   # r15 MUST 1: the condition never reached the filer


def private_writer(h, path, client, op):
    """The tag client wrote whole to path through a handle closed ok before
    op, or None."""
    tag = None
    for hd in h.handles.values():
        if hd['open'].path != path or hd['open'].client != client:
            continue
        cl = [o for o in hd['ops'] if o.verb == 'close']
        if not cl or not cl[0].ok or not before(cl[0], op):
            continue
        tag = whole_writer(h, hd, cl[0])
    return tag if tag not in (None, 'unsure') else None


def combine(by, stray=()):
    """A row's verdict from its arms' (RECORDED arms left out) and its cases
    that fit no arm: FAIL if an arm fails; UNKNOWN if an arm is unknown or a
    case fits no arm (stray); else PASS."""
    vs = [v['verdict'] for v in by.values() if v['verdict'] != 'RECORDED']
    return 'FAIL' if 'FAIL' in vs else 'UNKNOWN' if 'UNKNOWN' in vs or stray or not vs else 'PASS'


def fc13_arm(h, first, second):
    """The arm of a pair of no-replace renames onto one name, with the
    overlap's delay in ns, or (None, None).
    overlap (r16 section 20.2): a sub_delay of the first's client covers the
    first rename, none of the second's client overlaps the second, and the
    second was invoked at least d after the first and completed within 3 d
    of the first's start: after the first's lookup was answered at the
    filer, before the first's rename request arrived. after: the second
    invoked after the first completed ok; delayed when the second's client
    listed the shared directory before the first rename and a sub_delay of
    its own covers that listing and its rename; fresh when that client never
    listed the shared directory before its rename and no sub_delay of its
    covers it."""
    if not before(first, second) and not before(second, first):
        w = delay_window(h, first.client, first.t0, first.t1 if first.t1 is not None else h.end)
        if not w or second.t1 is None or delay_window(h, second.client, second.t0, second.t1) is not None:
            return None, None
        d = int(h.by_seq[w].args['delay_ms'] * 1e6)
        if second.t0 - first.t0 >= d and second.t1 - first.t0 <= 3 * d:
            return 'overlap', d
        return None, None
    if not (before(first, second) and first.ok):
        return None, None
    dr = second.args['to'].rsplit('/', 1)[0]
    lists = [o for o in h.ops if o.verb == 'listdir' and o.client == second.client and o.path == dr and before(o, second)]
    w = delay_window(h, second.client, lists[0].t0 if lists else second.t0, second.t1 if second.t1 is not None else h.end)
    if lists and w and before(lists[-1], first):
        return 'after_delayed', None
    if not lists and w is None:
        return 'after_fresh', None
    return None, None


FC13_RECORDED = ('after_fresh', 'after_delayed')   # r16 20.2: the kernel's lookup refuses them on any binary


def recorded(row, name):
    """A recorded arm: its cases and findings kept, no verdict of its own."""
    res = row.result(name)
    return {'verdict': 'RECORDED', 'findings': res['findings'], 'cases': res['cases'], 'numbers': row.numbers}


def fc13(h):
    """FUSE-JUDGE r5 FC-13, with r15 section 19 and r16 section 20.2. PASS:
    exactly one rename ok and the other failed with EEXIST; the shared name
    holds the whole of the winner's tag; the loser's private file is still
    there, whole. A rename answered EINVAL or ENOSYS is no case (the
    condition was not sent); EIO is a FAIL (the rename ran unchecked). In
    overlap a refusal counts only when the refused rename lasted at least
    3.5 d (a lookup's round trip and a request's): a quicker one is the
    kernel's own lookup and no case. after_fresh and after_delayed are
    recorded, not judged."""
    rows = {a: Row(h) for a in FC13_ARMS}
    by_to = {}
    for o in h.ops:
        if o.verb == 'rename' and o.args.get('noreplace') is True:
            by_to.setdefault(o.args['to'], []).append(o)
    for to, rs in sorted(by_to.items()):
        if len(rs) != 2 or rs[0].client == rs[1].client:
            continue
        first, second = sorted(rs, key=lambda o: o.t0)
        arm, d = fc13_arm(h, first, second)
        if arm is None:
            continue
        r, name = rows[arm], 'FC13 %s %s' % (arm, to)
        if any('writebackCache' in (h.flags(o.client, o) or {'?'}) or h.flags(o.client, o) is None for o in rs):
            continue
        lk = [o for o in h.ops if o.verb == 'filer_lookup' and o.path == to and before(o, first)]
        if not lk or not (lk[-1].failed and lk[-1].err == 'ENOENT'):
            r.unknown('%s: no filer_lookup before the renames showing the shared name absent' % name)
            continue
        tags = {o.seq: private_writer(h, o.path, o.client, o) for o in rs}
        if not all(tags.values()):
            r.unknown('%s: a private file not written whole and closed ok before its rename' % name)
            continue
        if any(o.pending for o in rs):
            r.unknown('%s: a rename pending' % name)
            continue
        if any(o.failed and o.err in FC13_NOT_SENT for o in rs):
            r.unknown('%s: a rename answered %s: the no-replace condition was not sent (no case)'
                      % (name, next(o.err for o in rs if o.failed and o.err in FC13_NOT_SENT)))
            continue
        refused = [o for o in rs if o.failed and o.err == 'EEXIST']
        if d is not None and refused and all(o.t1 - o.t0 < 3.5 * d for o in refused):
            r.unknown('%s: refused after %s ms, under 3.5 d (%.0f ms): the kernel\'s lookup, no case'
                      % (name, ', '.join('%.1f' % ((o.t1 - o.t0) / 1e6) for o in refused), 3.5 * d / 1e6))
            continue
        last = max(rs, key=lambda o: o.t1)
        gets = {p: next((o for o in h.ops if o.verb == 'filer_get' and o.path == p and before(last, o)), None)
                for p in (to, rs[0].path, rs[1].path)}
        if any(h.filer_unanswered(g) for g in gets.values()):
            r.unknown('%s: no answered filer_get of the shared and both private names after the renames' % name)
            continue
        if h.undeclared(min(o.t0 for o in rs), max(g.t1 for g in gets.values()),
                        {s for s, _, _ in h.faults if h.by_seq[s].verb == 'sub_delay'} if arm != 'after_fresh' else ()):
            r.unknown('%s: an undeclared fault overlaps the case' % name)
            continue
        r.judge((to, first.seq, second.seq))
        oks = [o for o in rs if o.ok]
        if len(oks) == 2:
            r.numbers['both ok'] = r.numbers.get('both ok', 0) + 1
        bad = [o for o in rs if o.failed and o.err != 'EEXIST']
        if len(oks) != 1 or bad:
            r.f.append('%s: %s; want exactly one ok and the other EEXIST'
                       % (name, ', '.join('%s %s' % (o.client, 'ok' if o.ok else 'failed with %s' % o.err) for o in rs)))
            continue
        win, lose = oks[0], next(o for o in rs if o is not oks[0])
        if not h.whole(gets[to], tags[win.seq]):
            r.f.append('%s: %s won; the shared name holds %s, want the whole of %s (filer_get seq %d)'
                       % (name, win.client, content(h, gets[to]), tags[win.seq], gets[to].seq))
        if not h.whole(gets[lose.path], tags[lose.seq]):
            r.f.append('%s: %s lost; its private file %s holds %s, want it still there with the whole of %s'
                       % (name, lose.client, lose.path, content(h, gets[lose.path]), tags[lose.seq]))
    by = {a: recorded(rows[a], 'FC13 %s' % a) if a in FC13_RECORDED else rows[a].result('FC13 %s' % a) for a in FC13_ARMS}
    return {'verdict': by['overlap']['verdict'], 'findings': [f for v in by.values() for f in v['findings']], 'by_arm': by}


# ---- FC-15 (FUSE-JUDGE r7, split in r9; r15 section 19; r16 section 20.1): an append to a removed or recreated file ----

FC15_KINDS = ('removed', 'recreated_later', 'recreated_same_second')
FC15_ARMS = tuple('%s %s' % (k, v) for v in ('seen', 'unseen') for k in FC15_KINDS)


def create_seconds(o):
    """(before, after) whole seconds of an open-with-creat answered ok, from
    the creating host's stamps; None without them."""
    b, a = o.res.get('create_ns_before'), o.res.get('create_ns_after')
    if not isinstance(b, int) or not isinstance(a, int):
        return None
    return b // 10 ** 9, a // 10 ** 9


def fc15(h):
    """FUSE-JUDGE r7 FC-15 (r9, r15 section 19, r16 section 20.1). A holds an
    O_APPEND handle with one acknowledged record; B unlinks the file
    (removed) or unlinks and creates it again with its own whole tag
    (recreated); A writes and fsyncs a second record.
    seen: no sub_delay of A's over the case, so A's mount has the delete
    before its flush; FC-5 governs: an ok says only that the handle took the
    record. unseen: one sub_delay of A's covers B's unlink to A's second
    fsync's answer, and that fsync was invoked within d of the end of B's
    last operation; r7 and r9: the record is not acknowledged. Both: removed,
    the name absent at the end; recreated, the file exactly B's content.
    recreated is split by the creating mounts' stamps: same_second when all
    four fall in one second, later when the first create's are before B's;
    a pair that straddles a second is no case. unseen same_second with no
    finding is UNKNOWN (the limit not shown, r15)."""
    rows = {a: Row(h) for a in FC15_ARMS}
    stray = []
    for hd in h.handles.values():
        oa = hd['open']
        if 'append' not in (oa.args.get('flags') or ()) or 'creat' in (oa.args.get('flags') or ()):
            continue
        path, a = oa.path, oa.client
        recs = fc12_records(hd)
        if len(recs) != 2 or recs[0][1] is None or not recs[0][1].ok or not recs[0][0].ok:
            continue
        (w1, f1), (w2, f2) = recs
        mk = [o for o in h.ops if o.verb == 'open' and o.ok and o.path == path and 'creat' in o.args['flags'] and before(o, oa)]
        un = [o for o in h.ops if o.verb == 'unlink' and o.ok and o.path == path and o.client != a and before(f1, o) and before(o, w2)]
        if not mk or not un:
            continue
        b = un[0].client
        if any('writebackCache' in (h.flags(c, oa) or {'?'}) or h.flags(c, oa) is None for c in (a, b)):
            continue
        if w2.pending or f2 is None or f2.pending:
            stray.append('FC15 %s: A\'s second write or its fsync missing or pending' % path)
            continue
        made = [o for o in h.ops if o.verb == 'open' and o.ok and o.client == b and o.path == path
                and 'creat' in o.args['flags'] and before(un[0], o) and before(o, w2)]
        b_last, btag = un[0], None
        if made:
            hb = h.handles[made[0].res['handle']]
            cl = [o for o in hb['ops'] if o.verb == 'close']
            btag = whole_writer(h, hb, cl[0]) if cl and cl[0].ok and before(cl[0], w2) else None
            s1, s2 = create_seconds(mk[-1]), create_seconds(made[0])
            if btag in (None, 'unsure') or s1 is None or s2 is None:
                stray.append('FC15 recreated %s: B\'s content not written whole and closed before A\'s write, '
                             'or a create without its host stamps' % path)
                continue
            b_last = cl[0]
            if len({s1[0], s1[1], s2[0], s2[1]}) == 1:
                kind = 'recreated_same_second'
            elif s1[1] < s2[0]:
                kind = 'recreated_later'
            else:
                stray.append('FC15 recreated %s: the create seconds are not decided (stamps %s and %s straddle a second)'
                             % (path, s1, s2))
                continue
        else:
            kind = 'removed'
            lk0 = [o for o in h.ops if o.verb == 'filer_lookup' and o.path == path and before(un[0], o) and before(o, w2)]
            if not lk0 or not (lk0[0].failed and lk0[0].err == 'ENOENT'):
                stray.append('FC15 removed %s: no filer_lookup after the unlink showing the name absent' % path)
                continue
        w = delay_window(h, a, un[0].t0, f2.t1)
        if w is None:
            view, named = 'seen', ()
        elif w and f2.t0 - b_last.t1 <= int(h.by_seq[w].args['delay_ms'] * 1e6):
            view, named = 'unseen', (w,)
        else:
            stray.append('FC15 %s: a sub_delay of A\'s overlaps the case without covering B\'s unlink to A\'s fsync, '
                         'or A\'s fsync came more than d after B\'s last operation' % path)
            continue
        arm = '%s %s' % (kind, view)
        r, name = rows[arm], 'FC15 %s %s' % (arm, path)
        last = [o for o in hd['ops']] + [un[0]] + (made or [])
        lk = next((o for o in h.ops if o.verb == 'filer_lookup' and o.path == path and all(before(x, o) for x in last)), None)
        g = next((o for o in h.ops if o.verb == 'filer_get' and o.path == path and all(before(x, o) for x in last)), None)
        if lk is None or lk.pending or (lk.failed and lk.err != 'ENOENT') or (lk.ok and h.filer_unanswered(g)):
            r.unknown('%s: no answered filer_lookup (and filer_get, the name present) after everything' % name)
            continue
        if h.undeclared(mk[-1].t0, (g or lk).t1, named):
            r.unknown('%s: an undeclared fault overlaps the case' % name)
            continue
        r.judge(oa.seq)
        a_tag = w2.args['tag']
        if w2.ok and f2.ok:
            r.numbers['acknowledged'] = r.numbers.get('acknowledged', 0) + 1
            if view == 'unseen':
                r.f.append('%s: A\'s record %s after %s\'s unlink was acknowledged (fsync seq %d ok) before A\'s mount had '
                           'the delete; want it refused' % (name, a_tag, b, f2.seq))
        if kind == 'removed':
            if lk.ok:
                r.f.append('%s: the name is present at the end (filer_lookup seq %d, %s), want it absent'
                           % (name, lk.seq, content(h, g)))
            continue
        segs = g.res.get('segments', []) if g is not None and g.ok else []
        if any(seg[2] == a_tag for seg in segs):
            r.numbers["A's record in B's file"] = r.numbers.get("A's record in B's file", 0) + 1
        if lk.failed or not h.whole(g, btag):
            r.f.append('%s: the file holds %s, want exactly the whole of B\'s %s' % (name, content(h, g) if g is not None else 'nothing', btag))
    ss = rows['recreated_same_second unseen']
    if ss.judged and not ss.f:
        # r15 MUST 3: the arm is for #2006's same-second limit; a run that never shows it says nothing of it
        ss.unknown("FC15 recreated_same_second unseen: 0 of %d cases show A's record after B's content: "
                   'the limit is not shown' % ss.judged)
    by = {a: rows[a].result('FC15 %s' % a) for a in FC15_ARMS}
    return {'verdict': combine(by, stray), 'findings': stray + [f for v in by.values() for f in v['findings']], 'by_arm': by}


# ---- the control as the detector (r16 sections 20.1, 20.2) ----

def against_control(out, ctrl):
    """A product arm that is shown only when the control fails it in the same
    run: FC15's unseen arms (the control's FAIL says the append reached the
    filer before the delete reached A) and FC13 overlap (the control's both
    ok says two renames reached the filer for a name both believed absent).
    Without that, the product's PASS there is UNKNOWN; a FAIL stays a FAIL.
    ctrl None: no control history was given, and each such PASS is UNKNOWN."""
    if ctrl is None:
        why = ': no control history given (--control), so the path is not shown reached'
        for n, arms in (('FC15', [a for a in FC15_ARMS if a.endswith(' unseen')]), ('FC13', ['overlap'])):
            v = out.get(n)
            if not v or 'by_arm' not in v:
                continue
            for arm in arms:
                a = v['by_arm'][arm]
                if a['verdict'] == 'PASS':
                    a['verdict'] = 'UNKNOWN'
                    a['findings'].insert(0, '%s %s%s' % (n, arm, why))
                    v['findings'].insert(0, '%s %s%s' % (n, arm, why))
            if v['verdict'] == 'PASS':
                v['verdict'] = combine(v['by_arm'])
        return out
    def demote(v, arm, why):
        a = v['by_arm'][arm]
        if a['verdict'] == 'PASS':
            a['verdict'] = 'UNKNOWN'
            a['findings'].insert(0, why)
            v['findings'].insert(0, why)
    if 'FC15' in out and 'FC15' in ctrl and 'by_arm' in out['FC15']:
        for arm in FC15_ARMS:
            if arm.endswith(' unseen'):
                cv = ctrl['FC15'].get('by_arm', {}).get(arm, {}).get('verdict')
                if cv != 'FAIL':
                    demote(out['FC15'], arm, 'FC15 %s: the control did not fail this arm in the same run (%s): '
                                             'the append path is not shown reached' % (arm, cv))
    if 'FC13' in out and 'FC13' in ctrl and 'by_arm' in out['FC13']:
        n = ctrl['FC13'].get('by_arm', {}).get('overlap', {}).get('numbers', {}).get('both ok', 0)
        if not n:
            demote(out['FC13'], 'overlap', 'FC13 overlap: the control shows both renames ok in no case of the same run: '
                                           'two renames are not shown reaching the filer')
    for n, v in out.items():
        if 'by_arm' in v and v['verdict'] == 'PASS':
            judged = [a for a in v['by_arm'].values() if a['verdict'] != 'RECORDED']
            if any(a['verdict'] == 'UNKNOWN' for a in judged):
                v['verdict'] = 'UNKNOWN'
        if 'by_arm' in v:
            v['control'] = {a: x['verdict'] for a, x in ctrl.get(n, {}).get('by_arm', {}).items()}
    return out


CHECKERS = {'FC1': fc1, 'FC2': fc2, 'FC3': fc3, 'FC4': fc4, 'FC5': fc5, 'FC6': fc6, 'FC7': fc7, 'FC8': fc8, 'FC9': fc9,
            'FC10': fc10, 'FC11': fc11, 'FC12': fc12, 'FC13': fc13, 'FC15': fc15}

def planned(lines):
    """Each row record's cases_planned, by row (read_history has checked them)."""
    out = {}
    for raw in lines:
        r = json.loads(raw) if raw.strip() else None
        if r and r.get('kind') == 'row':
            out.setdefault(r['row'], r['cases_planned'])
    return out


def counted(name, v, plan, bad_mounts):
    """Rule 3a: a judged row with no cases_planned, or fewer cases than
    planned, cannot PASS (UNKNOWN); a FAIL stays a FAIL. A mount record
    without a commit hash is a missing record: UNKNOWN. Findings stay."""
    if v['verdict'] == 'RECORDED':
        return v
    bad = ['%s: mount record seq %d: weed_commit %r is not a commit hash' % (name, o.seq, o.args['weed_commit'])
           for o in bad_mounts]
    cases = v.get('cases', sum(x.get('cases', 0) for x in v.get('by_mechanism', v.get('by_arm', {})).values()))
    v['cases'] = cases
    short = []
    if plan is None:
        short.append('%s: no cases_planned: the recorder did not say how many cases it built' % name)
    elif cases < plan:
        short.append('%s: %d of %d planned cases' % (name, cases, plan))
    if bad or (short and v['verdict'] == 'PASS'):
        v['verdict'] = 'UNKNOWN'
    v['findings'] = bad + short + v['findings']
    return v


def check(lines, names=None):
    names = names or list(CHECKERS)
    lines = list(lines)
    try:
        hist = History(*read_history(lines))
    except Malformed as e:
        return {n: {'verdict': 'UNKNOWN', 'findings': ['history unreadable: %s' % e]} for n in names}
    plan = planned(lines)
    bad = [o for o in hist.ops if o.verb == 'mount' and not COMMIT.match(str(o.args['weed_commit']))]
    return {n: counted(n, CHECKERS[n](hist), plan.get(n), bad) for n in names}


def main(argv):
    ap = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    ap.add_argument('history')
    ap.add_argument('--json')
    ap.add_argument('--checkers', help='comma-separated: ' + ','.join(CHECKERS))
    ap.add_argument('--control', help="the control binary's history of the same run: arms the control must fail "
                                      'before the product counts (FC13 overlap, FC15 unseen)')
    a = ap.parse_args(argv)
    names = None
    if a.checkers is not None:
        names = [n.strip() for n in a.checkers.split(',') if n.strip()]
        bad = [n for n in names if n not in CHECKERS]
        if not names or bad:
            print('fuse_mounts: unknown or empty --checkers: %s' % (bad or a.checkers), file=sys.stderr)
            return 2
    with open(a.history, encoding='utf-8') as fh:
        out = check(fh, names)
    if a.control:
        with open(a.control, encoding='utf-8') as fh:
            out = against_control(out, check(fh, names))
    else:
        out = against_control(out, None)
    for n, v in out.items():
        print('%s %s' % (n, v['verdict']))
        for x in v['findings']:
            print('  ' + x)
    if a.json:
        with open(a.json, 'w', encoding='utf-8', newline='\n') as fh:
            json.dump(out, fh, indent=1)
    return 0 if all(v['verdict'] in ('PASS', 'RECORDED') for v in out.values()) else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
