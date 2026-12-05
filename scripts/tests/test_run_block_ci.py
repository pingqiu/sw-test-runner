"""run-block-ci.sh names its scenario explicitly: TESTOPS_BLOCK_SCENARIO is
required and must be a readable file. There is no default path (the block
gate's scenario moved out of the product tree, and a default pointing at a
removed path would fail late, after the harness sync). The refusal comes
before any remote command: a fake ssh first on PATH records whether it ran."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / 'run-block-ci.sh'
BASH = shutil.which('bash')


@unittest.skipUnless(BASH, 'bash not found')
class RunBlockCIScenario(unittest.TestCase):
    def run_script(self, scenario):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            marker = d / 'ssh-ran'
            fake = d / 'ssh'
            fake.write_text('#!/bin/sh\ntouch "%s"\nexit 9\n' % marker.as_posix())
            fake.chmod(0o755)
            env = {k: v for k, v in os.environ.items() if not k.startswith('TESTOPS_')}
            env['PATH'] = '%s%s%s' % (d, os.pathsep, env.get('PATH', ''))
            env['TESTOPS_RESULTS_DIR'] = str(d / 'results')
            if scenario is not None:
                env['TESTOPS_BLOCK_SCENARIO'] = scenario
            p = subprocess.run([BASH, str(SCRIPT)], env=env, capture_output=True, text=True, timeout=60)
            return p, marker.exists()

    def test_red_an_unset_scenario_is_refused_before_any_remote_command(self):
        p, ssh_ran = self.run_script(None)
        self.assertEqual(p.returncode, 2, p.stdout + p.stderr)
        self.assertIn('TESTOPS_BLOCK_SCENARIO', p.stderr)
        self.assertFalse(ssh_ran, 'ssh ran before the scenario was checked')

    def test_a_readable_scenario_passes_the_check_and_reaches_the_remote_step(self):
        # The guard is not an unconditional refusal: with a readable scenario
        # file the script goes on to its first remote command, the harness
        # sync over ssh. The fake ssh records that it ran and exits 9 (no real
        # remote), and the script stops there with that exit (set -e).
        with tempfile.TemporaryDirectory() as d:
            scenario = Path(d) / 'gate.yaml'
            scenario.write_text('name: gate\n')
            p, ssh_ran = self.run_script(str(scenario))
        self.assertTrue(ssh_ran, 'the script never reached its remote step: ' + p.stdout + p.stderr)
        self.assertEqual(p.returncode, 9, p.stdout + p.stderr)
        self.assertNotIn('TESTOPS_BLOCK_SCENARIO', p.stderr)
        self.assertIn('scenario:    %s' % scenario, p.stdout)

    def test_red_a_scenario_that_is_not_a_file_is_refused(self):
        p, ssh_ran = self.run_script('/nonexistent/block-gate.yaml')
        self.assertEqual(p.returncode, 2, p.stdout + p.stderr)
        self.assertIn('not a readable file', p.stderr)
        self.assertFalse(ssh_ran)


if __name__ == '__main__':
    unittest.main()
