"""Serving-master provenance controls using Go's real build metadata."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


HELPER = Path(__file__).resolve().parents[2] / 'scenarios/v3block/typed-busy-build.sh'


@unittest.skipUnless(os.name == 'posix' and all(shutil.which(x) for x in ('bash', 'git', 'go')),
                     'requires bash, git, and Go on a Unix host')
class TypedBusyMasterBuild(unittest.TestCase):
    def run_cmd(self, *args, check=True, timeout=30):
        return subprocess.run(args, cwd=self.repo, text=True, capture_output=True,
                              check=check, timeout=timeout)

    def write(self, name, contents):
        p = self.repo / name
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(contents, encoding='utf-8')

    def commit(self, message):
        self.run_cmd('git', 'add', '.')
        self.run_cmd('git', '-c', 'user.name=Test', '-c', 'user.email=test@example.com',
                     '-c', 'commit.gpgsign=false', 'commit', '-qm', message)
        return self.run_cmd('git', 'rev-parse', 'HEAD').stdout.strip()

    def build(self):
        self.run_cmd('go', 'build', '-buildvcs=true', '-o', str(self.binary), './cmd/blockmaster',
                     timeout=60)

    def probe(self, sha):
        return self.run_cmd('bash', str(HELPER), str(self.repo), sha, str(self.binary), check=False)

    def test_requires_the_clean_serving_build_and_checks_for_a_reverted_emitter(self):
        with tempfile.TemporaryDirectory() as tmp:
            self.repo = Path(tmp, 'source')
            self.repo.mkdir()
            self.binary = Path(tmp, 'blockmaster')
            self.run_cmd('git', 'init', '-q')
            self.write('go.mod', 'module example.com/busy-test\n\ngo 1.22\n')
            self.write('cmd/blockmaster/main.go', 'package main\nfunc main() {}\n')
            self.write('core/rpc/proto/workspace.proto', 'enum Kind { OTHER = 0; BUSY = 6; }\n')
            service = 'core/host/master/workspace_service.go'
            self.write(service, 'package master\nfunc old() {}\n')
            legacy = self.commit('schema only')
            self.build()
            self.assertEqual(self.probe(legacy).stdout.strip(), 'false')

            self.write(service, 'package master\nfunc renew() {\n'
                                '  return nil, leaseRefusal(err.Error(), control.WorkspaceLeaseRefusal_BUSY, 1)\n}\n')
            fixed = self.commit('add serving emitter')
            wrong_build = self.probe(fixed)
            self.assertNotEqual(wrong_build.returncode, 0)
            self.assertIn('revision', wrong_build.stderr)

            self.build()
            self.assertEqual(self.probe(fixed).stdout.strip(), 'true')
            self.write(service, 'package master\nfunc old() {}\n')
            self.build()
            dirty = self.probe(fixed)
            self.assertNotEqual(dirty.returncode, 0)
            self.assertIn('dirty', dirty.stderr)

            reverted = self.commit('revert serving emitter')
            self.build()
            self.assertEqual(self.probe(reverted).stdout.strip(), 'false')
