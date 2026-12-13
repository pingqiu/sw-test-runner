import os
import subprocess
import unittest

HERE = os.path.dirname(os.path.abspath(__file__)).replace(os.sep, '/')


def run(*args):
    # through the POSIX env, so the shell is the one on its PATH (on Windows,
    # never a bash.exe the process lookup finds first); relative paths and cwd
    return subprocess.run(['env', 'bash', 'pipeline.sh'] + list(args), cwd=HERE, capture_output=True, text=True, timeout=120)


class Args(unittest.TestCase):
    BASE = ['--hours', '1', '--seed', '1', '--product', 'p', '--runner-tree', '.', '--out', 'no-such-out',
            '--box', 'nobody@127.0.0.1']

    def test_red_a_tag_the_scenario_refuses_is_refused_before_staging(self):
        # A tag with a hyphen started a real run that the scenario refused at its first step.
        r = run(*self.BASE, '--tag', 'b1v0-if8')
        self.assertEqual(r.returncode, 2, r.stderr)
        self.assertIn('[a-z0-9]{1,32}', r.stderr)
        self.assertFalse(os.path.exists(os.path.join(HERE, 'no-such-out')))

    def test_the_default_tag_is_one_the_scenario_takes(self):
        with open(os.path.join(HERE, 'pipeline.sh'), encoding='utf-8') as f:
            line = next(l for l in f if l.startswith('TAG=${TAG:-'))
        self.assertNotIn('-$(date', line)


if __name__ == '__main__':
    unittest.main()
