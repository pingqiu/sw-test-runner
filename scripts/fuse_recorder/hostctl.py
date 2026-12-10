"""The recorder's helper on a mount's own host, for a mount the recorder
drives over ssh (config "remote").

python3 -I hostctl.py

Started once, before the mount, and kept running: a kill is sent to it as
one line, not as a new ssh session, and lands on the mount's host at once.
It is not the agent: the agent never forks (it holds the FUSE descriptors)
and blocks inside the very fsync a kill is meant to cross. It reads one
JSON command per line, {"id", "cmd", ...}, and answers one line
{"id", "outcome": "ok"|"fail", "result"}. Every answer carries now_ns, this
host's wall clock when the command ran, so the recorder can read the two
hosts' clock offset; a kill's result carries kill_ns, the instant SIGKILL
was sent, on the same clock as the agent's fsync done_ns.

  clock                    now_ns only
  mounted  dir             whether a FUSE file system is mounted on dir
  pids     dir             the weed mount processes serving dir
  kill     dir [pids]      SIGKILL to those pids (default: every one serving dir)
  umount   dir fusermount  fusermount -uz dir
"""
import json
import os
import signal
import subprocess
import sys
import time


def serving(d):
    """pids of `weed mount ... -dir=d` processes. Read from /proc, never by
    pattern: a pkill -f on the directory would also match this helper's
    own ssh shell."""
    want = '-dir=' + d
    out = []
    for p in os.listdir('/proc'):
        if not p.isdigit():
            continue
        try:
            with open('/proc/%s/cmdline' % p, 'rb') as f:
                args = f.read().split(b'\0')
        except OSError:
            continue
        args = [a.decode('utf-8', 'replace') for a in args if a]
        if len(args) > 1 and os.path.basename(args[0]) == 'weed' and 'mount' in args[1:] and want in args:
            out.append(int(p))
    return sorted(out)


def mounted(d):
    d = os.path.realpath(d)
    with open('/proc/mounts') as f:
        return any(ln.split()[1] == d and ln.split()[2].startswith('fuse') for ln in f if len(ln.split()) > 2)


def run(msg):
    cmd = msg['cmd']
    if cmd == 'clock':
        return {}
    if cmd == 'mounted':
        return {'mounted': mounted(msg['dir'])}
    if cmd == 'pids':
        return {'pids': serving(msg['dir'])}
    if cmd == 'kill':
        pids = msg.get('pids')
        if pids is None:
            pids = serving(msg['dir'])
        if not pids:
            raise OSError('no weed mount serving %s' % msg['dir'])
        kill_ns = time.time_ns()
        for p in pids:
            try:
                os.kill(p, signal.SIGKILL)
            except ProcessLookupError:
                pass
        return {'pids': pids, 'kill_ns': kill_ns}
    if cmd == 'umount':
        try:
            r = subprocess.run([msg['fusermount'], '-uz', msg['dir']], capture_output=True, text=True, timeout=30)
        except FileNotFoundError:
            if mounted(msg['dir']):
                raise
            return {}
        if r.returncode != 0 and mounted(msg['dir']):
            raise OSError('%s -uz %s: rc=%d %s' % (msg['fusermount'], msg['dir'], r.returncode, r.stderr[-200:]))
        return {}
    raise ValueError('unknown command %r' % cmd)


def main():
    for line in sys.stdin:
        if not line.strip():
            continue
        msg = json.loads(line)
        try:
            res, outcome = run(msg), 'ok'
        except (OSError, subprocess.SubprocessError) as e:
            res, outcome = {'detail': str(e)[-300:]}, 'fail'
        except (ValueError, KeyError) as e:
            res, outcome = {'detail': '%s: %s' % (type(e).__name__, e)}, 'bad'
        res['now_ns'] = time.time_ns()
        sys.stdout.write(json.dumps({'id': msg.get('id'), 'outcome': outcome, 'result': res}) + '\n')
        sys.stdout.flush()
    return 0


if __name__ == '__main__':
    sys.exit(main())
