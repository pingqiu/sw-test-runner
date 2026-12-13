import os
import subprocess
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))


def rel(p):
    # an absolute path the shell takes (Git Bash: /d/...; Linux: as is)
    p = os.path.abspath(p).replace(os.sep, '/')
    return '/' + p[0].lower() + p[2:] if len(p) > 1 and p[1] == ':' else p


class BoxRun(unittest.TestCase):
    def test_red_a_unit_without_home_still_gives_the_run_a_home(self):
        # systemd-run starts the unit with no HOME; go then has no GOPATH or
        # module cache and the scenario's build failed in 26 s on the box.
        d = tempfile.mkdtemp(dir=HERE, prefix='tmp-boxrun-')
        root, soak = os.path.join(d, 'r'), os.path.join(d, 's')
        os.makedirs(os.path.join(root, 'bin'))
        os.makedirs(os.path.join(root, 'src', 'sw-test-runner'))
        fake = os.path.join(root, 'bin', 'swblock')
        with open(fake, 'w', newline='\n') as f:
            f.write('#!/bin/bash\nenv > "$(dirname "$0")/../env.out"\nexit 0\n')
        os.chmod(fake, 0o755)
        r = subprocess.run(['env', '-i', 'PATH=/usr/bin:/bin', 'bash', 'box/run.sh', rel(root), rel(soak), 'tag', '1', 'p', 'r', '24'],
                           cwd=HERE, capture_output=True, text=True, timeout=120)
        with open(os.path.join(root, 'env.out')) as f:
            env = dict(l.rstrip('\n').split('=', 1) for l in f if '=' in l)
        self.assertTrue(env.get('HOME', '').startswith('/'), (env.get('HOME'), r.stderr[-500:]))
        self.assertNotIn('INVOCATION_ID', env)


if __name__ == '__main__':
    unittest.main()
