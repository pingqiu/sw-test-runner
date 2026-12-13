"""box/release.sh: releases only the stopped run's own mounts and nvme
subsystems, refuses any SOAKDIR or TAG that would widen its patterns, and
fails while anything of the run is left. The mounts table and the nvme,
umount and pgrep commands are stand-ins: RELEASE_MOUNTS names the table, the
stand-ins come first on PATH and log every call."""
import os
import subprocess
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))


def rel(p):
    p = os.path.abspath(p).replace(os.sep, '/')
    return '/' + p[0].lower() + p[2:] if len(p) > 1 and p[1] == ':' else p


MOUNTS = ['/dev/sda1 / ext4 rw 0 0', '/dev/nvme0n1 /data ext4 rw 0 0',
          '/dev/nvme1n1 /data/soak/t1/w/v01 ext4 rw 0 0', '/dev/nvme2n1 /data/soak/t10/w/v01 ext4 rw 0 0']
SUBSYS = ['nqn.2026-11.io.seaweedfs:op-t1-ld', 'nqn.2026-11.io.seaweedfs:op-t10-ld', 'nqn.2026-11.io.seaweedfs:op--x']


class Release(unittest.TestCase):
    def run_release(self, soak, tag, umount_removes=True):
        d = tempfile.mkdtemp(prefix='tmp-release-')
        b, log, mounts, subsys = (os.path.join(d, n) for n in ('bin', 'calls.log', 'mounts', 'subsys'))
        os.makedirs(b)
        with open(mounts, 'w', newline='\n') as f:
            f.write('\n'.join(MOUNTS) + '\n')
        with open(subsys, 'w', newline='\n') as f:
            f.write('\n'.join(SUBSYS) + '\n')
        stubs = {
            'umount': 'echo "umount $*" >> "%s"\n%s' % (rel(log), ('grep -v " $2 " "%s" > "%s.n"; mv "%s.n" "%s"\n' % ((rel(mounts),) * 4)) if umount_removes else ''),
            'nvme': 'echo "nvme $*" >> "%s"\nif [ "$1" = list-subsys ]; then cat "%s"; fi\n'
                    'if [ "$1" = disconnect ]; then grep -v -x -- "$3" "%s" > "%s.n"; mv "%s.n" "%s"; fi\n' % ((rel(log), rel(subsys)) + (rel(subsys),) * 4),
            'pgrep': 'echo 0\n',
        }
        for n, body in stubs.items():
            with open(os.path.join(b, n), 'w', newline='\n') as f:
                f.write('#!/bin/bash\n' + body)
            os.chmod(os.path.join(b, n), 0o755)
        # env (the POSIX one) sets PATH in the shell's own form, so bash and the
        # stand-ins resolve inside it (never a bash.exe found by Windows).
        r = subprocess.run(['env', 'PATH=%s:/usr/bin:/bin' % rel(b), 'RELEASE_MOUNTS=' + rel(mounts), 'bash', 'box/release.sh', soak, tag],
                           cwd=HERE, capture_output=True, text=True, timeout=60)
        self.assertNotIn('WSL', r.stderr)
        calls = open(log).read().splitlines() if os.path.exists(log) else []
        return r, [c for c in calls if not c.startswith('nvme list-subsys')]

    def test_red_an_empty_soakdir_is_refused_and_touches_nothing(self):
        r, calls = self.run_release('', 't1')
        self.assertNotEqual(r.returncode, 0, r.stdout)
        self.assertEqual(calls, [])

    def test_red_the_root_as_soakdir_is_refused_and_touches_nothing(self):
        r, calls = self.run_release('/', 't1')
        self.assertNotEqual(r.returncode, 0, r.stdout)
        self.assertEqual(calls, [])

    def test_red_an_empty_tag_is_refused_and_touches_nothing(self):
        r, calls = self.run_release('/data/soak/t1', '')
        self.assertNotEqual(r.returncode, 0, r.stdout)
        self.assertEqual(calls, [])

    def test_red_a_soakdir_not_named_for_the_tag_is_refused(self):
        r, calls = self.run_release('/data', 't1')
        self.assertNotEqual(r.returncode, 0, r.stdout)
        self.assertEqual(calls, [])

    def test_the_runs_own_mount_and_subsystem_only(self):
        r, calls = self.run_release('/data/soak/t1', 't1')
        self.assertEqual(r.returncode, 0, (r.stdout, r.stderr))
        self.assertEqual(sorted(calls), ['nvme disconnect -n nqn.2026-11.io.seaweedfs:op-t1-ld', 'umount -l /data/soak/t1/w/v01'])
        self.assertIn('left: mounts 0 subsystems 0', r.stdout)

    def test_red_anything_left_is_a_failure(self):
        r, calls = self.run_release('/data/soak/t1', 't1', umount_removes=False)
        self.assertNotEqual(r.returncode, 0, r.stdout)
        self.assertIn('left: mounts 1 subsystems 0', r.stdout)


if __name__ == '__main__':
    unittest.main()
