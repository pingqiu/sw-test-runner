"""One mount's file-operation agent for the FUSE recorder.

python3 -I agent.py MOUNT_DIR

Started before its mount and never forks, so no other process ever holds
its FUSE descriptors. It reads one JSON command per line on stdin,
{"id", "verb", "args"}, runs it under MOUNT_DIR, and answers one line
{"id", "outcome": "ok"|"fail", "result"}; a failure's result.err is the
errno name. Paths in args are relative to the mount ("/d/f"). Handle ids
are the recorder's: an open names the id it is to answer, and later
commands name it. A command that blocks in the file system blocks this
agent: the recorder sees no answer, and the operation stays pending.
"""
import errno
import fcntl
import json
import os
import sys
import time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import cells  # noqa: E402

AT_FDCWD, RENAME_NOREPLACE = -100, 1
RENAMEAT2_NR = {'x86_64': 316, 'aarch64': 276}   # the syscall, for a libc without the renameat2 wrapper


def renameat2_noreplace(old, new):
    """rename(2) with RENAME_NOREPLACE: EEXIST when new exists. A kernel or
    file system without the flag answers EINVAL or ENOSYS, raised as is:
    never a plain rename in its place."""
    import ctypes
    import platform
    libc = ctypes.CDLL(None, use_errno=True)
    o, n = os.fsencode(old), os.fsencode(new)
    if hasattr(libc, 'renameat2'):
        rc = libc.renameat2(AT_FDCWD, o, AT_FDCWD, n, RENAME_NOREPLACE)
    else:
        nr = RENAMEAT2_NR.get(platform.machine())
        if nr is None:
            raise OSError(errno.ENOSYS, 'renameat2 on %s' % platform.machine())
        rc = libc.syscall(nr, AT_FDCWD, o, AT_FDCWD, n, RENAME_NOREPLACE)
    if rc != 0:
        e = ctypes.get_errno()
        raise OSError(e, os.strerror(e))


OPEN_FLAGS = {'rd': os.O_RDONLY, 'wr': os.O_RDWR, 'creat': os.O_CREAT, 'excl': os.O_EXCL, 'trunc': os.O_TRUNC, 'append': os.O_APPEND}


class Agent:
    def __init__(self, root):
        self.root = root
        self.fds = {}

    def p(self, path):
        if not isinstance(path, str) or not path.startswith('/') or '/../' in path + '/':
            raise ValueError('path %r' % path)
        return os.path.join(self.root, path.lstrip('/'))

    def fd(self, a):
        if a.get('handle') not in self.fds:
            raise ValueError('no handle %r' % a.get('handle'))
        return self.fds[a['handle']]

    def run(self, verb, a):
        if verb == 'open':
            flags = 0
            for f in a['flags']:
                flags |= OPEN_FLAGS[f]
            if a['handle'] in self.fds:
                raise ValueError('handle %r in use' % a['handle'])
            before = time.time_ns()
            self.fds[a['handle']] = os.open(self.p(a['path']), flags, 0o644)
            res = {'handle': a['handle']}
            if 'creat' in a['flags']:
                # this host's clock around the call: the mount gives a file it creates an inode from the second
                res.update({'create_ns_before': before, 'create_ns_after': time.time_ns()})
            return res
        if verb == 'write':
            data, fd, done = cells.encode(a['tag'], a['off'], a['len'], a.get('placed', False)), self.fd(a), 0
            while done < len(data):
                done += os.pwrite(fd, data[done:], a['off'] + done)
            return {}
        if verb == 'read':
            data = os.pread(self.fd(a), a['len'], a['off'])
            return {'len': len(data), 'segments': cells.decode(data, a['off'])}
        if verb == 'fsync':
            # done_ns: this host's clock as the fsync returned, beside hostctl.py's kill_ns
            try:
                os.fsync(self.fd(a))
            except OSError as e:
                e.done_ns = time.time_ns()
                raise
            return {'done_ns': time.time_ns()}
        if verb == 'close':
            fd = self.fds.pop(a['handle'], None)
            if fd is None:
                raise ValueError('no handle %r' % a.get('handle'))
            os.close(fd)
            return {}
        if verb in ('lock', 'trylock', 'unlock'):
            start, ln = a['range']
            how = {'lock': fcntl.LOCK_EX, 'trylock': fcntl.LOCK_EX | fcntl.LOCK_NB, 'unlock': fcntl.LOCK_UN}[verb]
            if verb == 'trylock' and a.get('shared'):
                how = fcntl.LOCK_SH | fcntl.LOCK_NB   # a read lock: needs only a read-only handle
            fcntl.lockf(self.fd(a), how, ln, start)   # trylock: EAGAIN or EACCES while another holds it
            return {}
        if verb == 'listdir':
            return {'names': sorted(os.listdir(self.p(a['path'])))}
        if verb in ('stat', 'lookup'):
            st = os.lstat(self.p(a['path']))
            return {'size': st.st_size, 'mode': st.st_mode}
        if verb == 'unlink':
            os.unlink(self.p(a['path']))
            return {}
        if verb == 'rename':
            if a.get('noreplace'):
                renameat2_noreplace(self.p(a['path']), self.p(a['to']))
            else:
                os.rename(self.p(a['path']), self.p(a['to']))
            return {}
        if verb == 'rmdir':
            os.rmdir(self.p(a['path']))
            return {}
        if verb == 'chmod':
            os.chmod(self.p(a['path']), a['mode'])
            return {}
        if verb == 'mkdir':
            os.mkdir(self.p(a['path']), a.get('mode', 0o755))
            return {}
        raise ValueError('verb %r' % verb)

    def answer(self, line):
        msg = json.loads(line)
        try:
            res = self.run(msg['verb'], msg.get('args') or {})
            return {'id': msg['id'], 'outcome': 'ok', 'result': res}
        except OSError as e:
            res = {'err': errno.errorcode.get(e.errno, 'E%d' % (e.errno or 0))}
            if getattr(e, 'done_ns', None):
                res['done_ns'] = e.done_ns
            return {'id': msg['id'], 'outcome': 'fail', 'result': res}
        except (ValueError, KeyError, TypeError) as e:
            # a command the agent cannot run is the recorder's bug, not the file system's answer
            return {'id': msg['id'], 'outcome': 'bad', 'result': {'detail': '%s: %s' % (type(e).__name__, e)}}


def main(argv):
    if len(argv) != 1 or not os.path.isdir(argv[0]):
        print('usage: agent.py MOUNT_DIR', file=sys.stderr)
        return 2
    ag = Agent(argv[0])
    for line in sys.stdin:
        if line.strip():
            sys.stdout.write(json.dumps(ag.answer(line)) + '\n')
            sys.stdout.flush()
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
