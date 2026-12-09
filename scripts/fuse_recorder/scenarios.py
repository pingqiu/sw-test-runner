"""The drivers of rows FC-1 to FC-10 (FUSE-CONTRACT r0 section 6), each
built to meet its row's precondition in FUSE-JUDGE r0 section 3 with a
margin. Two mounts, A and B. Every row starts by (re)mounting both with
its flags; paths are /fcN/... under the mounted filer path; every write's
tag is unique in the run.

P holds the counts and lengths; tests shrink the waits, the rules'
minimums stay in the judge, not here.
"""
SIZE = 4096

ROWS = ['FC1', 'FC2', 'FC3', 'FC4', 'FC5', 'FC6', 'FC7', 'FC8', 'FC9', 'FC10']

P = {
    'reps': {'FC1': 5, 'FC2': 5, 'FC3': 30, 'FC4': 3, 'FC5': 3, 'FC6': 5, 'FC7': 2, 'FC8': 2, 'FC9': 3, 'FC10': 2},
    'ttl': 60,              # -cacheMetaTtlSec of every mount
    'fc3_poll_s': 0.05,     # B's reopen interval
    'fc3_limit_s': 75,      # give up on one repetition (ttl + margin)
    'fc7_cut_s': 20,        # rule: >= 15
    'fc8_cut_s': 36,        # rule: >= 30
    'fc3_delay_ms': 200,    # the delayed arm: added on B's path to the filer's gRPC port
    'fc9_cuts': [['none', 10], ['reset', 10], ['reset', 3], ['drop', 10]],   # [mechanism, length s], each reps times; none = control
    'fc9_after_s': 2.5,     # rule: >= 2
    'fc9_poll_s': 0.25,     # B's listing interval after the restore (or, in the control, after A's changes)
    'fc9_poll_max_s': 20,   # B stops listing a directory after this long
    'b_list_poll_s': 0.25,  # FC3/FC9: B's listing interval until it shows the directory before the case
    'b_list_max_s': 30,     # FC3/FC9: B stops waiting for that listing (FC9: for the live-stream probes) after this long
    'fc9_probe_poll_s': 0.1,  # FC9: B's listing interval while it waits for a probe (shown within 1 s: rule)
    'block_s': 30,          # longest wait for an operation expected to block (B's open/lock under -dlm)
}


class Run:
    def __init__(self, rec, params=None):
        self.rec, self.p = rec, dict(P, **(params or {}))
        self.n = {}
        self.mounted = set()

    def tag(self, client):
        self.n[client] = self.n.get(client, 0) + 1
        return '%s:%d' % (client, self.n[client])

    def mounts(self, flags_a=(), flags_b=None):
        rec = self.rec
        for c in sorted(self.mounted):
            rec.kill(c)
        rec.fresh_agents()
        self.mounted = set()
        for c, fl in (('A', flags_a), ('B', flags_a if flags_b is None else flags_b)):
            if not rec.mount(c, fl, self.p['ttl']).ok:
                raise RuntimeError('mount %s did not come up: see recorder.log' % c)
            self.mounted.add(c)

    def mkdir(self, path):
        op = self.rec.do('A', 'mkdir', path=path, mode=0o755)
        if not op.ok and op.result.get('err') != 'EEXIST':
            raise RuntimeError('mkdir %s: %s' % (path, op.result))

    def create(self, client, path, size=SIZE):
        """open creat + one whole write + close; the tag written."""
        rec, t = self.rec, self.tag(client)
        o = rec.do(client, 'open', path=path, flags=['wr', 'creat'])
        if o.ok:
            rec.do(client, 'write', handle=o.result['handle'], tag=t, off=0, len=size)
            rec.do(client, 'close', handle=o.result['handle'])
        return t

    def open(self, client, path, flags=('wr',), timeout_s=None):
        return self.rec.do(client, 'open', timeout_s=timeout_s, path=path, flags=list(flags))

    def h(self, op):
        return op.result['handle'] if op.ok else None


def fc1(r):
    r.mounts()
    r.mkdir('/fc1')
    for i in range(r.p['reps']['FC1']):
        r.create('A', '/fc1/f%d' % i)
        r.rec.filer_get('/fc1/f%d' % i)


def fc2(r):
    r.mounts()
    r.mkdir('/fc2')
    rec = r.rec
    for i in range(r.p['reps']['FC2']):
        path = '/fc2/f%d' % i
        r.create('A', path)
        rec.filer_lookup(path)
        oa, ob = r.open('A', path), r.open('B', path)
        if not (oa.ok and ob.ok):
            continue
        rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE)
        rec.do('B', 'write', handle=r.h(ob), tag=r.tag('B'), off=0, len=SIZE)
        rec.do('A', 'close', handle=r.h(oa))
        rec.do('B', 'close', handle=r.h(ob))
        rec.filer_get(path)


def b_lists(r, d, names):
    """B lists d every b_list_poll_s until the listing is ok and shows
    exactly names, for up to b_list_max_s. A new directory, or a change
    made right after a cut, reaches B's mount over its metadata
    subscription: listing at once can answer ENOENT or the earlier names,
    and then no case meets its precondition."""
    rec = r.rec
    limit = rec.clock.now() + int(r.p['b_list_max_s'] * 1e9)
    while True:
        ls = rec.do('B', 'listdir', path=d)
        if ls.ok and sorted(ls.result.get('names') or []) == sorted(names):
            return
        if rec.clock.now() >= limit:
            return
        rec.sleep(r.p['b_list_poll_s'])


def fc3(r):
    """Two arms: plain, then delayed, every repetition of which runs under
    one sub_delay window of B opened before its first listdir."""
    r.mounts()
    r.mkdir('/fc3')
    rec = r.rec
    for arm in ('plain', 'delayed'):
        if arm == 'delayed' and not rec.fault('B', 'sub_delay', delay_ms=r.p['fc3_delay_ms']).ok:
            continue
        for i in range(r.p['reps']['FC3']):
            d = '/fc3/%s%d' % (arm, i)
            r.mkdir(d)
            b_lists(r, d, [])
            path = d + '/n'
            r.create('A', path)
            limit = rec.clock.now() + int(r.p['fc3_limit_s'] * 1e9)
            good = 0
            while good < 2 and rec.clock.now() < limit:
                ob = r.open('B', path, ('rd',))
                if ob.ok:
                    rd = rec.do('B', 'read', handle=r.h(ob), off=0, len=SIZE)
                    rec.do('B', 'close', handle=r.h(ob))
                    if rd.ok and rd.result['segments'] and rd.result['len'] == SIZE and len(rd.result['segments']) == 1:
                        good += 1
                        continue
                rec.sleep(r.p['fc3_poll_s'])
        if arm == 'delayed':
            rec.fault('B', 'sub_restore')


def fc4(r):
    r.mounts()
    r.mkdir('/fc4')
    rec = r.rec
    for i in range(r.p['reps']['FC4']):
        path = '/fc4/f%d' % i
        r.create('A', path)
        ob = r.open('B', path, ('rd',))
        oa = r.open('A', path)
        if not (ob.ok and oa.ok):
            continue
        rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE)
        rec.do('A', 'close', handle=r.h(oa))
        for _ in range(3):
            rec.do('B', 'read', handle=r.h(ob), off=0, len=SIZE)
            rec.sleep(1)
        rec.do('B', 'close', handle=r.h(ob))


def fc5(r):
    r.mounts()
    r.mkdir('/fc5')
    rec = r.rec
    for i in range(r.p['reps']['FC5']):
        path = '/fc5/f%d' % i
        r.create('A', path)            # the file exists on the filer, so B can remove it
        oa = r.open('A', path)
        if not oa.ok:
            continue
        rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE)
        rec.do('B', 'unlink', path=path)
        rec.do('A', 'read', handle=r.h(oa), off=0, len=SIZE)     # the open handle still reads A's own data
        rec.do('A', 'close', handle=r.h(oa))
        rec.filer_lookup(path)                                   # the name must stay gone


def fc6(r):
    rec = r.rec
    for i in range(r.p['reps']['FC6']):
        r.mounts(('writebackCache',), ())
        r.mkdir('/fc6')
        path = '/fc6/f%d' % i
        r.create('A', path)
        rec.kill('A')
        r.mounted.discard('A')
        rec.filer_get(path)


def fc7(r):
    r.mounts(('dlm',))
    r.mkdir('/fc7')
    rec = r.rec
    for i in range(r.p['reps']['FC7']):
        path = '/fc7/f%d' % i
        r.create('A', path)
        rec.filer_lookup(path)
        oa = r.open('A', path)
        if not oa.ok:
            continue
        t0 = rec.clock.now()
        if not rec.fault('A', 'cut').ok:
            continue
        rec.sleep(r.p['fc7_cut_s'] / 4)
        ob = r.open('B', path, timeout_s=r.p['block_s'])
        rest = r.p['fc7_cut_s'] - (rec.clock.now() - t0) / 1e9
        if rest > 0:
            rec.sleep(rest)
        rec.fault('A', 'uncut')
        rec.wait(ob, r.p['block_s'])
        rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE)
        if ob.ok:
            rec.do('B', 'write', handle=r.h(ob), tag=r.tag('B'), off=0, len=SIZE)
        rec.do('A', 'close', handle=r.h(oa))
        if ob.ok:
            rec.do('B', 'close', handle=r.h(ob))
        rec.filer_get(path)


def fc8(r):
    r.mounts(('dlm',))
    r.mkdir('/fc8')
    rec = r.rec
    rng = [0, SIZE]
    for i in range(r.p['reps']['FC8']):
        path = '/fc8/f%d' % i
        r.create('A', path)
        oa = r.open('A', path)
        if not oa.ok or not rec.do('A', 'lock', handle=r.h(oa), range=rng).ok:
            continue
        t0 = rec.clock.now()
        if not rec.fault('A', 'cut').ok:
            continue
        rec.sleep(r.p['fc8_cut_s'] / 6)
        ob = r.open('B', path, timeout_s=r.p['block_s'])
        lb = rec.start('B', 'lock', handle=r.h(ob), range=rng) if ob.ok else None
        if lb is not None:
            rec.wait(lb, r.p['block_s'])
        rest = r.p['fc8_cut_s'] - (rec.clock.now() - t0) / 1e9
        if rest > 0:
            rec.sleep(rest)
        rec.fault('A', 'uncut')
        rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE)
        rec.do('A', 'fsync', handle=r.h(oa))
        rec.do('A', 'unlock', handle=r.h(oa), range=rng)
        rec.do('A', 'close', handle=r.h(oa))
        if lb is not None and lb.done.is_set():
            rec.do('B', 'unlock', handle=r.h(ob), range=rng)
            rec.do('B', 'close', handle=r.h(ob))
        rec.fresh_agents()             # a lock still waiting must not hold the next repetition


def fc9_poll(r, d, at_least_s):
    """B lists d every fc9_poll_s until a listing shows A's changes and
    at_least_s has passed, or for fc9_poll_max_s."""
    rec = r.rec
    t0 = rec.clock.now()
    while True:
        ls = rec.do('B', 'listdir', path=d)
        age = (rec.clock.now() - t0) / 1e9
        names = set(ls.result.get('names') or []) if ls.ok else set()
        if ls.ok and 'new1' in names and 'old1' not in names and age >= at_least_s:
            return
        if age + r.p['fc9_poll_s'] > r.p['fc9_poll_max_s']:
            return
        rec.sleep(r.p['fc9_poll_s'])


def fc9_live(r, d):
    """FUSE-JUDGE r2: show B's stream live before the cut. A makes a probe
    directory in d and B lists d every fc9_probe_poll_s until it shows it;
    then the next, three in all, each after the one before was shown. All
    three shown within 1 s of A's mkdir, inside 10 s, is the proof (a
    distrust lists from the filer, and at most one falls among them);
    otherwise a new triple, for up to b_list_max_s. Returns whether a
    triple was shown."""
    rec = r.rec
    limit = rec.clock.now() + int(r.p['b_list_max_s'] * 1e9)
    k = 0
    while rec.clock.now() < limit:
        fast, t_first = 0, rec.clock.now()
        for _ in range(3):
            k += 1
            name = 'probe%d' % k
            r.mkdir(d + '/' + name)
            t = rec.clock.now()
            while True:
                ls = rec.do('B', 'listdir', path=d)
                if ls.ok and name in (ls.result.get('names') or []):
                    fast += rec.clock.now() - t <= 1e9
                    break
                if rec.clock.now() >= limit:
                    return False
                rec.sleep(r.p['fc9_probe_poll_s'])
        if fast == 3 and rec.clock.now() - t_first <= 10e9:
            return True
    return False


def fc9(r):
    """Each cut case of fc9_cuts (mechanism, length): B lists the
    directory, three probes show B's stream live (fc9_live), B's subscription is cut while B runs nothing, A creates one
    name and removes another, the subscription is restored, B polls its
    listing until it is right and at least fc9_after_s has passed. The
    first case, mechanism none, is the control: the same steps, the cut
    applies nothing (the plain event lag)."""
    r.mounts()
    r.mkdir('/fc9')
    rec = r.rec
    for mech, length in r.p['fc9_cuts']:
        for i in range(r.p['reps']['FC9']):
            d = '/fc9/%s%s-%d' % (mech, length, i)
            r.mkdir(d)
            r.create('A', d + '/old1')
            r.create('A', d + '/old2')
            b_lists(r, d, ['old1', 'old2'])
            fc9_live(r, d)
            t0 = rec.clock.now()
            if not rec.fault('B', 'sub_cut', mechanism=mech, length_s=length).ok:
                continue
            r.create('A', d + '/new1')
            rec.do('A', 'unlink', path=d + '/old1')
            rest = length - (rec.clock.now() - t0) / 1e9
            if rest > 0:
                rec.sleep(rest)
            if rec.fault('B', 'sub_restore').ok:
                fc9_poll(r, d, r.p['fc9_after_s'])


def fc10_chmod(r, path):
    """B's chmod to 0600; EAGAIN is tried three times (a failed chmod is not a case)."""
    for _ in range(3):
        op = r.rec.do('B', 'chmod', path=path, mode=0o600)
        if op.ok or op.result.get('err') != 'EAGAIN':
            return


def fc10(r):
    """FUSE-JUDGE r1 FC-10: in each mode (default, -concurrentWriteMerge) and
    arm (B's chmod before A's close, or right after it): A creates the file
    (0644 under the default umask), the filer's mode is read, A opens it for
    append and writes one tag after the old content; B chmods to 0600 after
    that write; A closes; then filer_get and filer_lookup."""
    rec = r.rec
    for mode in ((), ('concurrentWriteMerge',)):
        r.mounts(mode)
        r.mkdir('/fc10')
        for arm in ('before', 'after'):
            for i in range(r.p['reps']['FC10']):
                path = '/fc10/%s-%s-%d' % ('merge' if mode else 'default', arm, i)
                r.create('A', path)
                rec.filer_lookup(path)      # the mode before the chmod: a chmod that changes nothing proves nothing
                oa = r.open('A', path, ('wr', 'append'))
                if not oa.ok:
                    continue
                rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=SIZE, len=SIZE)
                if arm == 'before':
                    fc10_chmod(r, path)
                rec.do('A', 'close', handle=r.h(oa))
                if arm == 'after':
                    fc10_chmod(r, path)
                rec.filer_get(path)
                rec.filer_lookup(path)


DRIVERS = {'FC1': fc1, 'FC2': fc2, 'FC3': fc3, 'FC4': fc4, 'FC5': fc5, 'FC6': fc6, 'FC7': fc7, 'FC8': fc8, 'FC9': fc9,
           'FC10': fc10}


def cases_planned(row, p):
    """How many cases the row's driver builds: FC3 one per repetition in
    each of its two arms, FC9 one per repetition of each cut case (the
    control included), FC10 one per repetition of each arm in each mode,
    the others one per repetition."""
    n = p['reps'][row]
    return n * 2 if row == 'FC3' else n * len(p['fc9_cuts']) if row == 'FC9' else n * 4 if row == 'FC10' else n


def run(rec, rows, params=None):
    r = Run(rec, params)
    for row in rows:
        rec.note('row %s' % row)
        rec.hist.row(row, cases_planned(row, r.p))
        DRIVERS[row](r)
    for c in sorted(r.mounted):
        rec.kill(c)
    return r
