"""Checkers of a many-mount FUSE history, judged by FUSE-JUDGE r0 (rows FC-1
to FC-10 of FUSE-CONTRACT r0).

python3 -I fuse_mounts.py HISTORY.jsonl [--json OUT] [--checkers FC1,FC2]

The record (FUSE-JUDGE r0 section 1). One recorder drives every mount and
writes one history: invoke and complete records (seq from 1, kind, mono_ns
the recorder's own clock), an end record last. A completion has outcome ok
or fail; a failure carries result.err, the errno name ("not found" is fail
with ENOENT). An invocation with no completion is pending.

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
- Fault operations of a mount: cut, uncut, kill, sub_cut, sub_restore;
  below them the runner's own fault_apply / fault_restore (by fault_key).
  A fault window runs from the fault's invoke to the completion of what
  ends it: the uncut, the sub_restore, the mount that starts the killed
  mount again, the runner's restore; the end of the history if nothing
  does. A window that overlaps a judged step makes the row UNKNOWN unless
  the row's precondition names that fault (rule 4): FC6 its kill, FC7 and
  FC8 their cut, FC9 its sub_cut.

Rules for every row (section 2): X is before Y only when X completed
before Y was invoked; an overlap orders nothing. A row that depends on a
pending operation, a missing record or a precondition that does not hold
is UNKNOWN: the history did not exercise the case. UNKNOWN never counts
as PASS. "The whole of tag T" is one segment from offset 0, of the length
T's write was acknowledged for, all of T. A row marked recorded (FC4,
FC10) gives numbers and the verdict RECORDED.
"""
import argparse
import json
import sys

KINDS = {'invoke', 'complete', 'end'}
MOUNT_VERBS = {'mount', 'open', 'read', 'write', 'fsync', 'close', 'stat', 'lookup', 'listdir', 'unlink', 'rename',
               'chmod', 'lock', 'unlock', 'cut', 'uncut', 'kill', 'sub_cut', 'sub_restore'}
FILER_VERBS = {'filer_get', 'filer_lookup'}
RUNNER_FAULTS = {'fault_apply', 'fault_restore'}
HANDLE_VERBS = {'read', 'write', 'fsync', 'close', 'lock', 'unlock'}
SPECIAL = {'zeros', 'undecodable'}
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
        if r['kind'] == 'invoke':
            v = r.get('verb')
            if v not in MOUNT_VERBS | FILER_VERBS | RUNNER_FAULTS:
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
    handles, mounted = {}, set()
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
        ends = {'cut': 'uncut', 'sub_cut': 'sub_restore', 'kill': 'mount', 'fault_apply': 'fault_restore'}
        open_ = {}   # (client or fault_key, ending verb) -> index in self.faults
        for o in ops:
            who = o.args.get('fault_key') if o.verb.startswith('fault_') else o.client
            i = open_.pop((who, o.verb), None)
            if i is not None:
                self.faults[i][2] = o.t1 if o.t1 is not None else end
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

    def unknown(self, msg):
        self.unk.append(msg)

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
        out = {'verdict': v, 'findings': self.f + self.unk + self.notes}
        if self.numbers:
            out['numbers'] = self.numbers
        return out


def closes(h):
    return [o for o in h.ops if o.verb == 'close']


def _not_built(name):
    def row(h):
        return {'verdict': 'UNKNOWN', 'findings': ['%s: not built yet' % name]}
    return row


fc1, fc2, fc3, fc4, fc5, fc6, fc7, fc8, fc9, fc10 = (_not_built('FC%d' % i) for i in range(1, 11))


CHECKERS = {'FC1': fc1, 'FC2': fc2, 'FC3': fc3, 'FC4': fc4, 'FC5': fc5, 'FC6': fc6, 'FC7': fc7, 'FC8': fc8, 'FC9': fc9,
            'FC10': fc10}


def check(lines, names=None):
    names = names or list(CHECKERS)
    try:
        hist = History(*read_history(lines))
    except Malformed as e:
        return {n: {'verdict': 'UNKNOWN', 'findings': ['history unreadable: %s' % e]} for n in names}
    return {n: CHECKERS[n](hist) for n in names}


def main(argv):
    ap = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    ap.add_argument('history')
    ap.add_argument('--json')
    ap.add_argument('--checkers', help='comma-separated: ' + ','.join(CHECKERS))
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
