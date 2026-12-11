"""The drivers of rows FC-1 to FC-13 and FC-15 (FUSE-CONTRACT r0 section 6), each
built to meet its row's precondition in FUSE-JUDGE r0 section 3 with a
margin. Two mounts, A and B. Every row starts by (re)mounting both with
its flags; paths are /fcN/... under the mounted filer path; every write's
tag is unique in the run.

P holds the counts and lengths; tests shrink the waits, the rules'
minimums stay in the judge, not here.
"""
import time

SIZE = 4096

ROWS = ['FC1', 'FC2', 'FC3', 'FC4', 'FC5', 'FC6', 'FC7', 'FC8', 'FC9', 'FC10', 'FC11', 'FC12', 'FC13', 'FC15']

P = {
    'reps': {'FC1': 5, 'FC2': 5, 'FC3': 30, 'FC4': 3, 'FC5': 3, 'FC6': 5, 'FC7': 2, 'FC8': 2, 'FC9': 3, 'FC10': 2,
             'FC11': 3, 'FC12': 2, 'FC13': 5, 'FC15': 5},
    'fc15_same_second_reps': 10,  # FC-15 recreated_same_second cases (its limit shows "in some cases": FUSE-JUDGE r9)
    'fc15_later_wait_s': 1.2,     # FC-15 recreated_later: from the first create to B's create (rule: the seconds differ)
    'fc15_second_head_s': 0.05,   # FC-15 recreated_same_second: start this soon after a wall-clock second turns
    'fc12_records': 4,      # records per writer per case (a record: one write and its fsync, rule 5a)
    'fc12_fault_at': 2,     # the kill and cut arms: A's fsync of this record (0-based) is the one across the fault
    'fc12_cut_s': 20,       # the cut arm: the cut lasts this long, A's fsync invoked right after it starts
    'fc12_reply_wait_s': 180,  # cut_reply: how long A's fsync across the drop may take (it outlasts the mount's wait)
    'fc12_after_reply': 3,  # cut_reply: A's records right after the lift (FUSE-JUDGE r8 predicts the first refused)
    'ttl': 60,              # -cacheMetaTtlSec of every mount
    'fc3_poll_s': 0.05,     # B's reopen interval
    'fc3_limit_s': 75,      # give up on one repetition (ttl + margin)
    'fc7_cut_s': 20,        # rule: >= 15
    'fc8_cut_s': 42,        # rule: >= 40
    'fc8_lease_s': 6.5,     # the leased arm: the cut after A's lock (rule: >= 6 s)
    'fc8_fresh_idle_s': 32,  # the fresh arm: A holds no lock this long before its lock (rule: 30 s)
    'fc8_b_after_s': 5,     # B's blocking lock this long into the cut (rule: within 10 s)
    'fc8_after_s': 5,       # after A's release, B's lock is given this long before its agent is replaced
    'fc11_w': [13, 14, 15, 16],  # s from A's unlock to its next lock (rule)
    'fc11_hold_s': 6.5,     # A's first lock held this long (rule: >= 6 s)
    'fc11_try_s': 6,        # B's non-blocking attempts for this long (rule)
    'fc11_try_poll_s': 0.25,  # and this far apart (rule)
    'fc11_log_pattern': 'lost to another session',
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
        if params and 'reps' in params:
            self.p['reps'] = dict(P['reps'], **params['reps'])   # --params '{"reps": {"FC12": 5}}' keeps the other rows'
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
    """FUSE-JUDGE r3: two arms, reps each. fresh: A has held no lock for
    fc8_fresh_idle_s (> 30 s), locks and is cut at once; leased: A locks and
    is cut fc8_lease_s (> 6 s) later. The cut lasts fc8_cut_s (>= 40 s);
    B's blocking lock is invoked fc8_b_after_s into it (rule: within 10 s)
    and is not waited for: still pending at the uncut is the row's 8a FAIL.
    After the uncut A writes, syncs, unlocks and closes."""
    r.mounts(('dlm',))
    r.mkdir('/fc8')
    rec = r.rec
    rng = [0, SIZE]
    released = None                     # when A last released a lock
    for arm in ('fresh', 'leased'):
        for i in range(r.p['reps']['FC8']):
            path = '/fc8/%s%d' % (arm, i)
            r.create('A', path)
            oa = r.open('A', path)
            if not oa.ok:
                continue
            if arm == 'fresh' and released is not None:
                rest = r.p['fc8_fresh_idle_s'] - (rec.clock.now() - released) / 1e9
                if rest > 0:
                    rec.sleep(rest)
            if not rec.do('A', 'lock', handle=r.h(oa), range=rng).ok:
                continue
            if arm == 'leased':
                rec.sleep(r.p['fc8_lease_s'])
            t0 = rec.clock.now()
            if not rec.fault('A', 'cut').ok:
                continue
            rec.sleep(r.p['fc8_b_after_s'])
            ob = r.open('B', path, timeout_s=r.p['block_s'])
            lb = rec.start('B', 'lock', handle=r.h(ob), range=rng) if ob.ok else None
            rest = r.p['fc8_cut_s'] - (rec.clock.now() - t0) / 1e9
            if rest > 0:
                rec.sleep(rest)
            rec.fault('A', 'uncut')
            rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE)
            rec.do('A', 'fsync', handle=r.h(oa))
            rec.do('A', 'unlock', handle=r.h(oa), range=rng)
            rec.do('A', 'close', handle=r.h(oa))
            released = rec.clock.now()
            if lb is not None:
                rec.wait(lb, r.p['fc8_after_s'])
                if lb.done.is_set() and lb.ok:
                    rec.do('B', 'unlock', handle=r.h(ob), range=rng)
                    rec.do('B', 'close', handle=r.h(ob))
            rec.fresh_agents()             # a lock still waiting must not hold the next repetition


def fc11(r):
    """FUSE-JUDGE r3 FC-11, no fault: for each W of fc11_w, reps times: A
    locks, holds fc11_hold_s (> 6 s), unlocks; W s after the unlock A locks
    again; B, on a read-only handle, tries a non-blocking shared lock every
    fc11_try_poll_s for fc11_try_s
    (stopping at a grant); A unlocks; the filer's log is read for its
    "lost to another session" lines."""
    r.mounts(('dlm',))
    r.mkdir('/fc11')
    rec = r.rec
    rng = [0, SIZE]
    pat = r.p['fc11_log_pattern']
    rec.filer_log(pat)                  # the lines before this row are not FC-11's
    for w in r.p['fc11_w']:
        for i in range(r.p['reps']['FC11']):
            path = '/fc11/w%s-%d' % (w, i)
            r.create('A', path)
            # r4: B's handle read-only (with -dlm a write open holds a whole-file lock until close)
            oa, ob = r.open('A', path), r.open('B', path, ('rd',), timeout_s=r.p['block_s'])
            if not (oa.ok and ob.ok) or not rec.do('A', 'lock', handle=r.h(oa), range=rng).ok:
                continue
            rec.sleep(r.p['fc11_hold_s'])
            if not rec.do('A', 'unlock', handle=r.h(oa), range=rng).ok:
                continue
            rec.sleep(w)
            if rec.do('A', 'lock', handle=r.h(oa), range=rng).ok:
                end, got = rec.clock.now() + int(r.p['fc11_try_s'] * 1e9), False
                while rec.clock.now() < end and not got:
                    got = rec.do('B', 'trylock', handle=r.h(ob), range=rng, shared=True).ok
                    if not got:
                        rec.sleep(r.p['fc11_try_poll_s'])
                rec.do('A', 'unlock', handle=r.h(oa), range=rng)
                if got:
                    rec.do('B', 'unlock', handle=r.h(ob), range=rng)
            rec.do('A', 'close', handle=r.h(oa))
            rec.do('B', 'close', handle=r.h(ob))
            rec.filer_log(pat)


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


FC12_MODES = ((), ('concurrentWriteMerge',), ('dlm',))
FC12_ARMS = ('clean', 'kill', 'cut', 'cut_reply', 'handover')


def fc12_record(r, client, o):
    """One record: one write of a new tag, then its fsync (rule 5a: one tag,
    one length, never sent twice). The write's offset is A's view; the
    handle is O_APPEND, so the kernel places it."""
    r.rec.do(client, 'write', handle=r.h(o), tag=r.tag(client), off=0, len=SIZE, placed=True)
    return r.rec.do(client, 'fsync', handle=r.h(o))


def fc12_case(r, mode, arm, path):
    """FUSE-JUDGE r6 FC-12, one case: the file exists; A and B open it with
    O_APPEND, both opens completed before either writes; each writes
    fc12_records records, A then B in turn. kill: A's mount is killed after
    the fsync of record fc12_fault_at is invoked, and A writes no more.
    cut: A's link is cut, that fsync invoked, uncut after fc12_cut_s.
    cut_reply (r10): after A's write the drop is armed (the filer's replies
    to A dropped once the volume server has answered the upload), A's fsync
    invoked with nothing of A between and waited for (up to
    fc12_reply_wait_s), the drop lifted after it completed, then A writes
    fc12_after_reply records.
    handover: after A's first acknowledged record A's mount is handed over
    with the handle open; then A writes its next record without an fsync,
    B writes a record and fsyncs, A fsyncs. A filer_get after everything."""
    rec = r.rec
    r.create('A', path)
    oa = r.open('A', path, ('wr', 'append'))
    ob = r.open('B', path, ('wr', 'append'), timeout_s=r.p['block_s'])
    if not (oa.ok and ob.ok):
        # Under -dlm before appends took no handle lock, B's open waits for A's
        # close: no case. A's handle is closed so the next case is not held.
        if oa.ok:
            rec.do('A', 'close', handle=r.h(oa))
        rec.fresh_agents()
        return
    a_alive = True
    for k in range(r.p['fc12_records']):
        if a_alive and arm == 'handover' and k == 1:
            if not rec.handover('A').ok:
                break                      # not the arm: the case stops (the checker calls it no case)
            rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE, placed=True)
            fc12_record(r, 'B', ob)
            rec.do('A', 'fsync', handle=r.h(oa))
            continue
        if a_alive and arm == 'cut_reply' and k == r.p['fc12_fault_at']:
            rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE, placed=True)
            drop = rec.fault('A', 'cut_reply')
            f = rec.start('A', 'fsync', handle=r.h(oa))
            rec.wait(f, r.p['fc12_reply_wait_s'])
            if drop.ok:
                rec.fault('A', 'uncut_reply')  # after the fsync completed, or the checker calls it no case
            for _ in range(r.p['fc12_after_reply']):
                fc12_record(r, 'A', oa)
            fc12_record(r, 'B', ob)
            continue
        if a_alive and arm in ('kill', 'cut') and k == r.p['fc12_fault_at']:
            rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE, placed=True)
            if arm == 'kill':
                f = rec.start('A', 'fsync', handle=r.h(oa))
                rec.kill('A')
                rec.wait(f, r.p['block_s'])
                a_alive = False
            else:
                cut = rec.fault('A', 'cut')
                f = rec.start('A', 'fsync', handle=r.h(oa))
                rec.sleep(r.p['fc12_cut_s'])
                if cut.ok:
                    rec.fault('A', 'uncut')
                rec.wait(f, r.p['block_s'])
        elif a_alive:
            fc12_record(r, 'A', oa)
        fc12_record(r, 'B', ob)
    if a_alive:
        rec.do('A', 'close', handle=r.h(oa))
    rec.do('B', 'close', handle=r.h(ob))
    rec.filer_get(path)
    if not a_alive:
        rec.fresh_agents()                 # A's agent may still wait on the dead mount
        if not rec.mount('A', mode, r.p['ttl']).ok:
            raise RuntimeError('mount A did not come back after the kill: see recorder.log')


def fc12(r):
    """FUSE-JUDGE r6 FC-12, per mode (default, -concurrentWriteMerge, -dlm)
    and arm (clean, kill, cut, handover), reps cases each."""
    for mode in FC12_MODES:
        r.mounts(mode)
        r.mkdir('/fc12')
        for arm in FC12_ARMS:
            for i in range(r.p['reps']['FC12']):
                fc12_case(r, mode, arm, '/fc12/%s-%s-%d' % (mode[0] if mode else 'default', arm, i))


FC13_ARMS = ('overlap', 'after_fresh', 'after_delayed')


def fc13(r):
    """FUSE-JUDGE r5 FC-13 (overlap rebuilt in r16 section 20.2): A and B
    each write a private file whole and rename it onto one shared name with
    RENAME_NOREPLACE. overlap: A's path to the filer under a sub_delay of d,
    B's rename invoked 1.5 d after A's, so B commits after A's lookup was
    answered at the filer and before A's rename request arrives (recorded
    with the delay's d). after_fresh: B's once A's is
    answered, B never having listed the shared directory. after_delayed: B
    lists the shared directory before A's rename under a sub_delay of its
    path to the filer (FC-3's delayed arm), then renames once A's is
    answered. A filer_lookup shows the shared name absent before; filer_gets
    of the shared and both private names come after."""
    r.mounts()
    r.mkdir('/fc13')
    rec = r.rec
    for arm in FC13_ARMS:
        for i in range(r.p['reps']['FC13']):
            d = '/fc13/%s-%d' % (arm, i)
            for sub in ('', '/s', '/pa', '/pb'):
                r.mkdir(d + sub)
            shared, pa, pb = d + '/s/shared', d + '/pa/f', d + '/pb/f'
            rec.filer_lookup(shared)
            r.create('A', pa)
            r.create('B', pb)
            if arm == 'overlap':
                d = r.p['fc3_delay_ms']
                if not rec.fault('A', 'sub_delay', delay_ms=d).ok:
                    continue
                ra = rec.start('A', 'rename', path=pa, to=shared, noreplace=True)
                rec.sleep(1.5 * d / 1000)
                rec.do('B', 'rename', timeout_s=r.p['block_s'], path=pb, to=shared, noreplace=True)
                rec.wait(ra, r.p['block_s'])
                rec.fault('A', 'sub_restore')
            else:
                delayed = arm == 'after_delayed'
                if delayed:
                    if not rec.fault('B', 'sub_delay', delay_ms=r.p['fc3_delay_ms']).ok:
                        continue
                    b_lists(r, d + '/s', [])
                rec.do('A', 'rename', timeout_s=r.p['block_s'], path=pa, to=shared, noreplace=True)
                rec.do('B', 'rename', timeout_s=r.p['block_s'], path=pb, to=shared, noreplace=True)
                if delayed:
                    rec.fault('B', 'sub_restore')
            for path in (shared, pa, pb):
                rec.filer_get(path)


def fc15_case(r, path, arm, unseen=False):
    """One FC-15 case: A's create through its mount (stamped), A's O_APPEND
    handle with one acknowledged record, B's unlink (and, recreated, B's
    create through its mount, stamped, with its own whole tag), then A's
    second record; a filer_lookup and a filer_get after everything.
    unseen (r16 section 20.1): A's path to the filer under a sub_delay from
    before B's unlink until A's second fsync is answered, that fsync invoked
    right after B's last operation, so A's mount has not received the delete
    when its flush starts."""
    rec = r.rec
    if arm == 'same_second':
        # start just after a second turns, so both creates fall in one second
        frac = (time.time_ns() % 10 ** 9) / 1e9
        rec.sleep((1 - frac) + r.p['fc15_second_head_s'] / 2)
    r.create('A', path)
    oa = r.open('A', path, ('wr', 'append'))
    if not oa.ok:
        return
    rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE, placed=True)
    rec.do('A', 'fsync', handle=r.h(oa))
    if arm == 'later':
        rec.sleep(r.p['fc15_later_wait_s'])
    if unseen and not rec.fault('A', 'sub_delay', delay_ms=r.p['fc3_delay_ms']).ok:
        return
    rec.do('B', 'unlink', path=path)
    if arm == 'removed':
        rec.filer_lookup(path)
    else:
        r.create('B', path)
    # A's write stays in its handle; the fsync follows B's last operation within milliseconds
    rec.do('A', 'write', handle=r.h(oa), tag=r.tag('A'), off=0, len=SIZE, placed=True)
    rec.do('A', 'fsync', timeout_s=r.p['block_s'], handle=r.h(oa))
    if unseen:
        rec.fault('A', 'sub_restore')
    rec.do('A', 'close', timeout_s=r.p['block_s'], handle=r.h(oa))
    rec.filer_lookup(path)
    rec.filer_get(path)


FC15_VIEWS = ('seen', 'unseen')


def fc15(r):
    """FUSE-JUDGE r7 FC-15, split in r9: removed, recreated a second or more
    after the first create (later), recreated in its second (same_second);
    each seen and unseen by A's mount before A's second fsync (r16 20.1)."""
    r.mounts()
    r.mkdir('/fc15')
    for view in FC15_VIEWS:
        for arm, n in (('removed', r.p['reps']['FC15']), ('later', r.p['reps']['FC15']), ('same_second', r.p['fc15_same_second_reps'])):
            for i in range(n):
                fc15_case(r, '/fc15/%s-%s-%d' % (view, arm, i), arm, unseen=view == 'unseen')


DRIVERS = {'FC1': fc1, 'FC2': fc2, 'FC3': fc3, 'FC4': fc4, 'FC5': fc5, 'FC6': fc6, 'FC7': fc7, 'FC8': fc8, 'FC9': fc9,
           'FC10': fc10, 'FC11': fc11, 'FC12': fc12, 'FC13': fc13, 'FC15': fc15}


def cases_planned(row, p):
    """How many cases the row's driver builds: FC3 one per repetition in
    each of its two arms, FC9 one per repetition of each cut case (the
    control included), FC10 one per repetition of each arm in each mode,
    FC8 one per repetition of each arm, FC11 one per repetition of each W,
    FC12 one per repetition of each arm in each mode, the others one per
    repetition."""
    n = p['reps'][row]
    return {'FC3': n * 2, 'FC8': n * 2, 'FC9': n * len(p['fc9_cuts']), 'FC10': n * 4, 'FC11': n * len(p['fc11_w']),
            'FC12': n * len(FC12_MODES) * len(FC12_ARMS), 'FC13': n * len(FC13_ARMS),
            'FC15': len(FC15_VIEWS) * (2 * n + p['fc15_same_second_reps'])}.get(row, n)


def run(rec, rows, params=None):
    r = Run(rec, params)
    for row in rows:
        rec.note('row %s' % row)
        rec.hist.row(row, cases_planned(row, r.p))
        DRIVERS[row](r)
    for c in sorted(r.mounted):
        rec.kill(c)
    return r
