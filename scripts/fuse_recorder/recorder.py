"""The FUSE many-mount recorder: drives several `weed mount` processes on one
filer path and writes the one history checkers/fuse_mounts.py judges
(FUSE-JUDGE r0 section 1).

python3 -I recorder.py CONFIG.json OUT_DIR [--rows FC1,FC2,...] [--deadline-s N]

- One clock: every record's mono_ns is this process's monotonic clock. An
  invocation is stamped before its command is sent; a completion when its
  answer is read. Overlap is honest: the recorder never orders what it did
  not wait for.
- One agent per mount (agent.py), started before any mount: the recorder
  itself never opens a file under a mount.
- Mount, kill and faults are operations too. Each command it runs is
  status-checked: a command that fails is a failed operation (errno name
  EIO, the command's tail in result.detail), never a silent success.
- One shared deadline for the whole run. When it passes, or anything
  raises, the history still ends with its end record; what had no answer
  stays pending.

CONFIG (JSON):
  weed            path of the weed binary (absent with "fake")
  filer           host:port of the filer's HTTP (filer_get, filer_lookup)
  filer_path      the path every mount mounts
  mounts          {"A": {"dir": ..., "host": ..., "wrap": [argv prefix]}, ...}
                  wrap runs the mount in its host's network namespace only
                  (nsenter --net=/run/netns/nsA --): `ip netns exec` also
                  makes a private mount namespace, and a FUSE mount made
                  there is not seen by the agents
                  A mount on another machine adds "remote": an argv prefix
                  that runs one shell command there (ssh ... root@host2);
                  its agent, hostctl.py helper, weed mount and fault
                  commands all run through it, given as one shlex-quoted
                  string. "python" and "scripts" name python3 and the
                  directory holding agent.py and hostctl.py on that machine.
                  "filer" (host:port) overrides the filer address the mount
                  uses, and {filer_host} in its faults. The kill of a remote
                  mount is sent to its running hostctl.py, so it lands on
                  that machine without a new ssh session; its result carries
                  kill_ns, on the same clock as the agent's fsync done_ns.
                  Each remote mount's clock is probed against this one at
                  the start and end of every row: OUT_DIR/<row>/host-clock.jsonl.
  Each row gets its own history, OUT_DIR/<row>/history.jsonl, to be
  judged by that row's checker (fuse_mounts.py --checkers <row>).

  faults          {"cut": argv, "uncut": argv, "sub_cut_reset": argv, "sub_cut_drop": argv,
                   "sub_restore_reset": argv, "sub_restore_drop": argv}, with {mount}, {host}, {filer_host} and
                  {filer_grpc_port} substituted. sub_cut cuts the mount's path
                  to the filer's gRPC port only (the volume servers stay
                  reachable): reset = connections reset (e.g. REJECT with
                  tcp-reset), drop = packets dropped in silence. sub_restore
                  runs the command of the mechanism its cut used; a sub_cut
                  with mechanism none (FC9's control) runs nothing.
                  "sub_delay" / "sub_restore_delay" ({delay_ms} substituted
                  too) add and remove a fixed delay, both ways, on the
                  mount's path to the filer's gRPC port (FC3's delayed arm;
                  sub_restore ends it). See config.example.json.
                  Fault completions carry wall_ns (the host clock) so the
                  mounts' log lines between two faults can be found.
  filer_grpc_port the filer's gRPC port (default: HTTP port + 10000)
  mount_timeout_s how long a mount may take to appear in /proc/mounts (60)
  fusermount      the unmount helper (default fusermount3, else fusermount)
  fake            a directory: no weed at all. Every mount is that
                  directory, the filer reads it too, faults run their
                  argv as given (tests use `true`).
"""
import argparse
import json
import os
import re
import shlex
import shutil
import signal
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import cells  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
FAULTS = ('cut', 'uncut', 'cut_reply', 'uncut_reply', 'sub_cut', 'sub_restore', 'sub_delay')
COMMIT = re.compile(r'\b[0-9a-f]{7,40}\b')
HANDLE_VERBS = ('read', 'write', 'fsync', 'close', 'lock', 'unlock')


class Deadline(Exception):
    pass


class RecorderBug(Exception):
    """A command the agent refused as malformed: the recorder's fault."""


class Clock:
    def now(self):
        return time.monotonic_ns()

    def sleep(self, s):
        time.sleep(s)


class SkewClock(Clock):
    """Tests: sleep() moves the clock on without waiting."""

    def __init__(self):
        self.skew = 0

    def now(self):
        return time.monotonic_ns() + self.skew

    def sleep(self, s):
        self.skew += int(s * 1e9)


class History:
    """The history file. Thread-safe: agents' answers are stamped by their
    reader threads as they arrive."""

    def __init__(self, path, clock, on_record=None):
        self.fh = open(path, 'w', encoding='utf-8', newline='\n')
        self.clock, self.lock, self.seq, self.ended = clock, threading.Lock(), 0, False
        self.on_record = on_record

    def _write(self, r):
        with self.lock:
            if self.ended:
                return None
            self.seq += 1
            r['seq'] = self.seq
            r['mono_ns'] = self.clock.now()
            self.fh.write(json.dumps(r, sort_keys=True) + '\n')
            self.fh.flush()
            seq = self.seq
        if self.on_record:
            self.on_record(seq)
        return seq

    def invoke(self, verb, client, args):
        r = {'kind': 'invoke', 'op': '%s-%s' % (client or 'filer', verb), 'verb': verb, 'args': args}
        if client:
            r['client'] = client
        return self._write(r)

    def complete(self, of, outcome, result):
        return self._write({'kind': 'complete', 'of': of, 'outcome': outcome, 'result': result})

    def row(self, row, cases_planned):
        """The row's first record: how many cases its driver builds (FUSE-JUDGE r1 rule 3a)."""
        return self._write({'kind': 'row', 'row': row, 'cases_planned': cases_planned})

    def end(self):
        with self.lock:
            if not self.ended:
                self.seq += 1
                self.fh.write(json.dumps({'kind': 'end', 'seq': self.seq, 'mono_ns': self.clock.now()}) + '\n')
                self.ended = True
                self.fh.close()


class Op:
    def __init__(self, seq, verb=None):
        self.seq, self.verb, self.done, self.outcome, self.result = seq, verb, threading.Event(), None, None

    ok = property(lambda s: s.outcome == 'ok')

    def finish(self, outcome, result):
        self.outcome, self.result = outcome, result
        self.done.set()


class Agent:
    def __init__(self, name, root, hist, log, argv=None):
        self.name, self.hist, self.pending, self.lock = name, hist, {}, threading.Lock()
        self.proc = subprocess.Popen(argv or [sys.executable, '-I', os.path.join(HERE, 'agent.py'), root],
                                     stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=log, text=True, bufsize=1)
        self.bug = None
        self.opened = set()      # handle ids an open of this mount answered
        threading.Thread(target=self._read, daemon=True).start()

    def _read(self):
        for line in self.proc.stdout:
            msg = json.loads(line)
            with self.lock:
                op = self.pending.pop(msg['id'])
            if msg['outcome'] == 'bad':
                self.bug = '%s: %s' % (self.name, msg['result']['detail'])
                op.finish('bad', msg['result'])
                continue
            if op.verb == 'open' and msg['outcome'] == 'ok':
                with self.lock:
                    self.opened.add(msg['result']['handle'])
            self.hist.complete(msg['id'], msg['outcome'], msg['result'])
            op.finish(msg['outcome'], msg['result'])

    def send(self, verb, args, hidden=None):
        if verb in HANDLE_VERBS:
            with self.lock:
                known = args.get('handle') in self.opened
            if not known:
                # refused before it is recorded: the history names only handles its opens answered
                raise RecorderBug('%s %s: handle %r was not answered by an open of %s' % (self.name, verb, args.get('handle'), self.name))
        seq = self.hist.invoke(verb, self.name, args)
        if seq is None:
            raise Deadline('the history has ended')
        op = Op(seq, verb)
        with self.lock:
            self.pending[seq] = op
        self.proc.stdin.write(json.dumps({'id': seq, 'verb': verb, 'args': dict(args, **(hidden or {}))}) + '\n')
        self.proc.stdin.flush()
        return op

    def busy(self):
        with self.lock:
            return bool(self.pending)

    def stop(self):
        try:
            self.proc.kill()
        except OSError:
            pass


class Host:
    """A remote mount's hostctl.py: one command at a time, answered within
    timeout_s or the helper is taken for dead (the call raises OSError)."""

    def __init__(self, name, argv, log):
        self.name, self.lock, self.n, self.answers = name, threading.Lock(), 0, {}
        self.cond = threading.Condition(self.lock)
        self.proc = subprocess.Popen(argv, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=log, text=True, bufsize=1)
        threading.Thread(target=self._read, daemon=True).start()

    def _read(self):
        for line in self.proc.stdout:
            msg = json.loads(line)
            with self.cond:
                self.answers[msg['id']] = msg
                self.cond.notify_all()
        with self.cond:
            self.answers[None] = 'closed'
            self.cond.notify_all()

    def call(self, cmd, timeout_s=30, **args):
        with self.cond:
            self.n += 1
            n = self.n
            try:
                self.proc.stdin.write(json.dumps(dict(args, id=n, cmd=cmd)) + '\n')
                self.proc.stdin.flush()
            except OSError as e:
                raise OSError('hostctl %s: %s' % (self.name, e))
            limit = time.monotonic() + timeout_s
            while n not in self.answers:
                if None in self.answers:
                    raise OSError('hostctl %s exited' % self.name)
                left = limit - time.monotonic()
                if left <= 0:
                    raise OSError('hostctl %s: no answer to %s in %s s' % (self.name, cmd, timeout_s))
                self.cond.wait(left)
            msg = self.answers.pop(n)
        if msg['outcome'] == 'bad':
            raise RecorderBug('hostctl %s %s: %s' % (self.name, cmd, msg['result'].get('detail')))
        if msg['outcome'] != 'ok':
            raise OSError('hostctl %s %s: %s' % (self.name, cmd, msg['result'].get('detail')))
        return msg['result']

    def stop(self):
        try:
            self.proc.stdin.close()
        except OSError:
            pass
        try:
            self.proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            self.proc.kill()


class Recorder:
    def __init__(self, cfg, out_dir, clock=None, deadline_s=3600, on_record=None, deadline_ns=None):
        self.cfg, self.out = cfg, out_dir
        os.makedirs(out_dir, exist_ok=True)
        self.clock = clock or Clock()
        self.deadline = deadline_ns if deadline_ns is not None else self.clock.now() + int(deadline_s * 1e9)
        self.hist = History(os.path.join(out_dir, 'history.jsonl'), self.clock, on_record)
        self.log = open(os.path.join(out_dir, 'recorder.log'), 'a', encoding='utf-8')
        self.fake = cfg.get('fake')
        self.handles, self.procs, self.agents, self.sub_mech, self.hosts = 0, {}, {}, {}, {}
        self.argv = {}   # each mount's command, for its handover
        self.log_off = 0                # filer_log: where the previous read of the server's log ended
        self.commit = '0000000' if self.fake else self._weed_commit()
        for name, m in sorted(cfg['mounts'].items()):
            if m.get('remote'):
                self.hosts[name] = Host(name, self._remote(m, [m.get('python', 'python3'), '-I', self._script(m, 'hostctl.py')]), self.log)
            self.agents[name] = self._agent(name)
        self.probe_clocks('start')

    # --- lifecycle ---
    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.close()
        return False

    def close(self):
        for name in list(self.procs):
            self._kill_proc(name)
        try:
            self.probe_clocks('end')
        except (OSError, RecorderBug) as e:
            self.note('clock probe at the end: %s' % e)
        self.hist.end()
        for a in self.agents.values():
            a.stop()
        for h in self.hosts.values():
            h.stop()
        self.log.close()

    # --- mounts on other machines ---
    @staticmethod
    def _remote(m, argv):
        """argv as the command to run for mount m: through its remote
        prefix, as one shell string, when it has one."""
        return list(m['remote']) + [shlex.join(argv)] if m.get('remote') else list(argv)

    @staticmethod
    def _script(m, name):
        return (m.get('scripts', HERE).rstrip('/') + '/' + name) if m.get('remote') else os.path.join(HERE, name)

    def _agent(self, name):
        m = self.cfg['mounts'][name]
        root = self.fake or m['dir']
        if not m.get('remote'):
            return Agent(name, root, self.hist, self.log)
        return Agent(name, root, self.hist, self.log, self._remote(m, [m.get('python', 'python3'), '-I', self._script(m, 'agent.py'), root]))

    def _mounted(self, client):
        h = self.hosts.get(client)
        if h is None:
            return mounted(self.cfg['mounts'][client]['dir'])
        return h.call('mounted', dir=self.cfg['mounts'][client]['dir'])['mounted']

    def probe_clocks(self, when, n=20):
        """Each remote mount's clock against this one: n hostctl round trips;
        the offset is read at the shortest one's midpoint."""
        if not self.hosts:
            return
        with open(os.path.join(self.out, 'host-clock.jsonl'), 'a') as f:
            for name, h in sorted(self.hosts.items()):
                probes = []
                for _ in range(n):
                    t0 = time.time_ns()
                    now = h.call('clock')['now_ns']
                    t1 = time.time_ns()
                    probes.append((t1 - t0, now - (t0 + t1) // 2))
                rtts = sorted(p[0] for p in probes)
                best = min(probes)
                rec = {'when': when, 'mount': name, 'probes': n, 'rtt_ns_min': rtts[0], 'rtt_ns_median': rtts[n // 2],
                       'rtt_ns_max': rtts[-1], 'offset_ns': best[1], 'wall_ns': time.time_ns()}
                f.write(json.dumps(rec) + '\n')
                self.note('clock %s %s: %s' % (when, name, rec))

    def note(self, msg):
        self.log.write('%d %s\n' % (self.clock.now(), msg))
        self.log.flush()

    def remaining(self):
        left = (self.deadline - self.clock.now()) / 1e9
        if left <= 0:
            raise Deadline('the run deadline passed')
        return left

    def sleep(self, s):
        if s > self.remaining():
            raise Deadline('a %.1f s wait passes the run deadline' % s)
        self.clock.sleep(s)

    def wait(self, op, timeout_s=None):
        """Wait for op's answer, by the shared deadline; with timeout_s,
        give up after that long and leave it pending (op.done not set)."""
        limit = None if timeout_s is None else self.clock.now() + int(timeout_s * 1e9)
        while not op.done.is_set():
            self.remaining()
            if limit is not None and self.clock.now() >= limit:
                return op
            op.done.wait(0.05)
        if op.outcome == 'bad':
            raise RecorderBug(op.result.get('detail'))
        return op

    def fresh_agents(self):
        """Replace an agent that still waits on an answer: a blocked call
        would hold every later command. Its pending operations stay
        pending in the history."""
        for name, a in sorted(self.agents.items()):
            if a.busy():
                self.note('agent %s replaced with operations pending' % name)
                a.stop()
                self.agents[name] = self._agent(name)

    # --- mount operations ---
    def start(self, client, verb, **args):
        """Send a file operation; returns at once."""
        hidden = None
        if verb == 'open':
            self.handles += 1
            hidden = {'handle': self.handles}
        return self.agents[client].send(verb, args, hidden)

    def do(self, client, verb, timeout_s=None, **args):
        return self.wait(self.start(client, verb, **args), timeout_s)

    def _cmd(self, seq, argv, timeout_s, wall=False):
        try:
            r = subprocess.run(argv, capture_output=True, text=True, timeout=min(timeout_s, self.remaining()))
        except subprocess.TimeoutExpired:
            return self._done(seq, 'fail', {'err': 'ETIMEDOUT', 'detail': ' '.join(argv)})
        except OSError as e:
            return self._done(seq, 'fail', {'err': 'EIO', 'detail': '%s: %s' % (argv[0], e)})
        self.note('cmd %s rc=%d %s' % (argv, r.returncode, (r.stdout + r.stderr)[-400:]))
        if r.returncode != 0:
            return self._done(seq, 'fail', {'err': 'EIO', 'detail': 'rc=%d %s' % (r.returncode, (r.stderr or r.stdout)[-200:])})
        return self._done(seq, 'ok', {'wall_ns': time.time_ns()} if wall else {})

    def _done(self, seq, outcome, result):
        self.hist.complete(seq, outcome, result)
        op = Op(seq)
        op.finish(outcome, result)
        return op

    def mount(self, client, flags=(), ttl=60):
        m = self.cfg['mounts'][client]
        seq = self.hist.invoke('mount', client, {'flags': list(flags), 'weed_commit': self.commit,
                                                 'cache_meta_ttl_sec': ttl, 'host': m.get('host', client)})
        if self.fake:
            return self._done(seq, 'ok', {})
        argv = list(m.get('wrap', [])) + [m.get('weed', self.cfg['weed']), 'mount', '-filer=' + m.get('filer', self.cfg['filer']), '-dir=' + m['dir'],
                                          '-filer.path=' + self.cfg['filer_path'], '-cacheMetaTtlSec=%d' % ttl]
        argv += ['-' + f for f in flags]
        argv = self._remote(m, argv)
        self.argv[client] = argv
        logf = open(os.path.join(self.out, 'mount-%s.log' % client), 'a')
        self.note('mount %s: %s' % (client, argv))
        self.procs[client] = subprocess.Popen(argv, stdout=logf, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL,
                                              start_new_session=True)
        wait_s = self.cfg.get('mount_timeout_s', 60)
        limit = self.clock.now() + int(min(wait_s, self.remaining()) * 1e9)
        while self.clock.now() < limit:
            if self.procs[client].poll() is not None:
                return self._done(seq, 'fail', {'err': 'EIO', 'detail': 'weed mount exited %d' % self.procs[client].returncode})
            if self._mounted(client):
                return self._done(seq, 'ok', {})
            time.sleep(0.2)
        self._kill_proc(client)
        return self._done(seq, 'fail', {'err': 'ETIMEDOUT', 'detail': 'not mounted in %s s' % wait_s})

    def handover(self, client):
        """Replace the client's mount process by the mount's own handover:
        a second `weed mount` of the same command on the same directory,
        which takes the live mount over through the old process's handover
        socket, open handles included. Ok once the old process has exited,
        the new one runs and the directory is still mounted; a new process
        that exits first, or no takeover within mount_timeout_s, fails it
        (the new process is stopped, the old one keeps serving)."""
        m = self.cfg['mounts'][client]
        seq = self.hist.invoke('handover', client, {'weed_commit': self.commit})
        if self.fake:
            return self._done(seq, 'ok', {})
        old = self.procs.get(client)
        if old is None or old.poll() is not None or client not in self.argv:
            return self._done(seq, 'fail', {'err': 'EIO', 'detail': 'no running mount to hand over'})
        logf = open(os.path.join(self.out, 'mount-%s.log' % client), 'a')
        host = self.hosts.get(client)
        before_pids = set(host.call('pids', dir=m['dir'])['pids']) if host else None
        self.note('handover %s: %s' % (client, self.argv[client]))
        new = subprocess.Popen(self.argv[client], stdout=logf, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL,
                               start_new_session=True)
        wait_s = self.cfg.get('mount_timeout_s', 60)
        limit = self.clock.now() + int(min(wait_s, self.remaining()) * 1e9)
        while self.clock.now() < limit:
            if new.poll() is not None:
                return self._done(seq, 'fail', {'err': 'EIO', 'detail': 'the new weed mount exited %d' % new.returncode})
            if old.poll() is not None and self._mounted(client):
                self.procs[client] = new
                return self._done(seq, 'ok', {})
            time.sleep(0.2)
        if host:
            # the new process is on the other machine: stopping its local ssh would leave it running
            extra = [p for p in host.call('pids', dir=m['dir'])['pids'] if p not in before_pids]
            if extra:
                host.call('kill', dir=m['dir'], pids=extra)
        try:
            os.killpg(new.pid, signal.SIGKILL)
        except OSError:
            pass
        new.wait(timeout=30)
        return self._done(seq, 'fail', {'err': 'ETIMEDOUT', 'detail': 'no takeover in %s s' % wait_s})

    def _kill_proc(self, client, res=None):
        p = self.procs.pop(client, None)
        if p is None:
            return 'not running'
        d = self.cfg['mounts'][client]['dir']
        host = self.hosts.get(client)
        if host:
            # sent to the helper already running there: it lands at once, stamped on that machine's clock
            try:
                k = host.call('kill', dir=d)
            except OSError as e:
                return str(e)
            if res is not None:
                res.update({'kill_ns': k['kill_ns'], 'pids': k['pids']})
            try:
                p.wait(timeout=30)
            except subprocess.TimeoutExpired:
                p.kill()
            try:
                host.call('umount', dir=d, fusermount=self.cfg['mounts'][client].get('fusermount', 'fusermount3'))
            except OSError as e:
                return str(e)
            return None
        try:
            os.killpg(p.pid, signal.SIGKILL)
        except OSError:
            pass
        p.wait(timeout=30)
        fm = self.cfg.get('fusermount') or shutil.which('fusermount3') or 'fusermount'
        r = subprocess.run([fm, '-uz', d], capture_output=True, text=True)
        if r.returncode != 0 and mounted(d):
            return '%s -uz %s: rc=%d %s' % (fm, d, r.returncode, r.stderr[-200:])
        return None

    def kill(self, client):
        seq = self.hist.invoke('kill', client, {})
        if self.fake:
            return self._done(seq, 'ok', {})
        res = {}
        err = self._kill_proc(client, res)
        return self._done(seq, 'fail', {'err': 'EIO', 'detail': err}) if err else self._done(seq, 'ok', res)

    def fault(self, client, verb, mechanism=None, length_s=None, delay_ms=None):
        """cut, uncut; cut_reply, uncut_reply (the filer's replies dropped
        once the volume server has answered); sub_cut with its mechanism (reset, drop, or none: the
        control, which applies nothing) and planned length; sub_delay with
        its delay; sub_restore ends either, running the command of what it
        ends."""
        assert verb in FAULTS
        m = self.cfg['mounts'][client]
        args, key = {}, verb
        if verb == 'sub_delay':
            assert isinstance(delay_ms, int) and delay_ms > 0
            args = {'delay_ms': delay_ms}
            self.sub_mech[client] = 'delay'
        elif verb == 'sub_cut':
            assert mechanism in ('reset', 'drop', 'none') and length_s is not None
            args, key = {'mechanism': mechanism, 'length_s': length_s}, 'sub_cut_' + mechanism
            self.sub_mech[client] = mechanism
        elif verb == 'sub_restore':
            if client not in self.sub_mech:
                raise RecorderBug('sub_restore of %s with no sub_cut before it' % client)
            key = 'sub_restore_' + self.sub_mech.pop(client)
        seq = self.hist.invoke(verb, client, args)
        if key in ('sub_cut_none', 'sub_restore_none'):
            return self._done(seq, 'ok', {'wall_ns': time.time_ns()})
        host, _, port = m.get('filer', self.cfg.get('filer', ':8888')).partition(':')
        sub = {'mount': client, 'host': m.get('host', client), 'filer_host': host,
               'filer_grpc_port': str(self.cfg.get('filer_grpc_port', int(port or 8888) + 10000)),
               'delay_ms': str(delay_ms or 0), 'volume_port': str(self.cfg.get('volume_port', 8080))}
        argv = self._remote(m, [a.format(**sub) for a in self.cfg['faults'][key]])
        return self._cmd(seq, argv, 60, wall=True)

    # --- the filer, asked directly ---
    def filer_get(self, path):
        seq = self.hist.invoke('filer_get', None, {'path': path})
        try:
            data = self._filer_read(path)
        except FileNotFoundError:
            return self._done(seq, 'fail', {'err': 'ENOENT'})
        except OSError as e:
            return self._done(seq, 'fail', {'err': 'EIO', 'detail': str(e)[-200:]})
        return self._done(seq, 'ok', {'len': len(data), 'segments': cells.decode(data)})

    def filer_lookup(self, path):
        seq = self.hist.invoke('filer_lookup', None, {'path': path})
        try:
            meta = self._filer_meta(path)
        except FileNotFoundError:
            return self._done(seq, 'fail', {'err': 'ENOENT'})
        except (OSError, ValueError) as e:
            return self._done(seq, 'fail', {'err': 'EIO', 'detail': str(e)[-200:]})
        return self._done(seq, 'ok', meta)

    def filer_log(self, pattern):
        """The lines of the filer's own log (config server_log) containing
        pattern, written since the previous filer_log: FC-11 records the
        filer's "lock(s) lost to another session" lines after each case."""
        seq = self.hist.invoke('filer_log', None, {'pattern': pattern})
        path = self.cfg.get('server_log')
        if not path:
            return self._done(seq, 'fail', {'err': 'ENOENT', 'detail': 'no server_log in the config'})
        try:
            with open(path, 'rb') as f:
                f.seek(self.log_off)
                data = f.read()
        except OSError as e:
            return self._done(seq, 'fail', {'err': 'EIO', 'detail': str(e)[-200:]})
        self.log_off += len(data)
        lines = [ln[:300] for ln in data.decode('utf-8', 'replace').splitlines() if pattern in ln]
        return self._done(seq, 'ok', {'lines': lines[-50:]})

    def _url(self, path, query=''):
        full = self.cfg['filer_path'].rstrip('/') + path
        return 'http://%s%s%s' % (self.cfg['filer'], urllib.parse.quote(full), query)

    def _filer_read(self, path):
        if self.fake:
            with open(os.path.join(self.fake, path.lstrip('/')), 'rb') as f:
                return f.read()
        try:
            with urllib.request.urlopen(self._url(path), timeout=min(30, self.remaining())) as r:
                return r.read()
        except urllib.error.HTTPError as e:
            if e.code == 404:
                raise FileNotFoundError(path)
            raise OSError('HTTP %d' % e.code)

    def _filer_meta(self, path):
        if self.fake:
            st = os.lstat(os.path.join(self.fake, path.lstrip('/')))
            return {'size': st.st_size, 'mode': st.st_mode}
        try:
            with urllib.request.urlopen(self._url(path, '?metadata=true'), timeout=min(30, self.remaining())) as r:
                e = json.loads(r.read())
        except urllib.error.HTTPError as e:
            if e.code == 404:
                raise FileNotFoundError(path)
            raise OSError('HTTP %d' % e.code)
        return {'size': e.get('FileSize', 0), 'mode': e.get('Mode', 0)}

    def _weed_commit(self):
        r = subprocess.run([self.cfg['weed'], 'version'], capture_output=True, text=True, timeout=30)
        if r.returncode != 0 or not r.stdout.strip():
            raise RuntimeError('weed version: rc=%d %s' % (r.returncode, r.stderr[-200:]))
        m = COMMIT.search(r.stdout)
        if not m:
            raise RuntimeError('weed version names no commit hash (%r): build weed with -ldflags '
                               '"-X github.com/seaweedfs/seaweedfs/weed/util/version.COMMIT=<sha>"' % r.stdout.strip()[:80])
        return m.group(0)


def mounted(d):
    d = os.path.realpath(d)
    with open('/proc/mounts') as f:
        return any(ln.split()[1] == d and ln.split()[2].startswith('fuse') for ln in f if len(ln.split()) > 2)


def main(argv):
    import scenarios
    ap = argparse.ArgumentParser(description=__doc__.split('\n\n')[0])
    ap.add_argument('config')
    ap.add_argument('out_dir')
    ap.add_argument('--rows', default=','.join(scenarios.ROWS))
    ap.add_argument('--deadline-s', type=float, default=3600)
    ap.add_argument('--params', default='{}', help='JSON over scenarios.P, e.g. {"reps": {"FC12": 5}}')
    a = ap.parse_args(argv)
    try:
        params = json.loads(a.params)
    except ValueError as e:
        print('recorder: --params is not JSON: %s' % e, file=sys.stderr)
        return 2
    if not isinstance(params, dict) or set(params) - set(scenarios.P):
        print('recorder: --params names no parameter of scenarios.P: %s' % a.params, file=sys.stderr)
        return 2
    with open(a.config, encoding='utf-8') as f:
        cfg = json.load(f)
    rows = [r.strip() for r in a.rows.split(',') if r.strip()]
    bad = [r for r in rows if r not in scenarios.ROWS]
    if not rows or bad:
        print('recorder: unknown or empty --rows: %s' % (bad or a.rows), file=sys.stderr)
        return 2
    # one history per row (OUT_DIR/FCn/history.jsonl), judged by that row's checker: a case built for one row is
    # not judged by another (FC5's unlink before A's close, FC10's append, would be judged by FC1)
    clock = Clock()
    deadline = clock.now() + int(a.deadline_s * 1e9)
    for row in rows:
        out = os.path.join(a.out_dir, row)
        with Recorder(cfg, out, clock=clock, deadline_ns=deadline) as rec:
            try:
                scenarios.run(rec, [row], params)
            except (Deadline, RecorderBug) as e:
                rec.note('stopped: %s: %s' % (type(e).__name__, e))
                print('recorder: %s stopped: %s' % (row, e), file=sys.stderr)
                return 1
        print(os.path.join(out, 'history.jsonl'))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
