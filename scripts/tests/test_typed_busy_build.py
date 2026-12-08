"""Serving-master provenance controls using Go's real build metadata."""
import json
import os
from pathlib import Path
import shutil
import signal
import subprocess
import tempfile
import time
import unittest
from unittest import mock


SCENARIOS = Path(__file__).resolve().parents[2] / 'scenarios/v3block'
HELPER = SCENARIOS / 'typed-busy-build.sh'
BUILD = SCENARIOS / 'build-blockmaster-clean.sh'


def process_stat(pid):
    try:
        raw = Path('/proc', str(pid), 'stat').read_bytes()
    except (FileNotFoundError, ProcessLookupError):
        return None
    fields = raw.rsplit(b')', 1)[1].split()
    return fields[0], int(fields[2])


def group_live(pgid):
    for p in Path('/proc').iterdir():
        if not p.name.isdecimal():
            continue
        stat = process_stat(p.name)
        if stat and stat[1] == pgid and stat[0] not in (b'Z', b'X', b'x'):
            return True
    return False


@unittest.skipUnless(Path('/proc/self/stat').exists() and hasattr(os, 'waitid')
                     and all(shutil.which(x) for x in ('bash', 'git', 'go')),
                     'requires Linux procfs, bash, git, and Go')
class TypedBusyMasterBuild(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix='typed-busy-build-'))
        self.repo = self.root / 'source'
        self.repo.mkdir()
        self.binary = self.root / 'blockmaster'
        self.keep_fixture = False
        self.addCleanup(self.clean_fixture)

    def clean_fixture(self):
        if not self.keep_fixture:
            shutil.rmtree(self.root)

    def settle(self, process):
        end = time.monotonic() + 3
        try:
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            # Check descendants before reaping the leader, while its PID
            # still reserves the process group ID.
            while group_live(process.pid):
                left = end - time.monotonic()
                if left <= 0:
                    raise TimeoutError('live processes remain in the group')
                time.sleep(min(left, .01))
            return process.wait(timeout=max(0, end - time.monotonic()))
        except Exception as err:
            self.keep_fixture = True
            self.fail(f'could not settle process group {process.pid}, preserving {self.root}: {err}')

    def run_cmd(self, *args, check=True, timeout=30, env=None):
        with tempfile.TemporaryFile(dir=self.root) as stdout, tempfile.TemporaryFile(dir=self.root) as stderr:
            process = subprocess.Popen(args, cwd=self.repo, env=env, start_new_session=True,
                                       stdout=stdout, stderr=stderr)
            try:
                end = time.monotonic() + timeout
                while os.waitid(os.P_PID, process.pid, os.WEXITED | os.WNOWAIT | os.WNOHANG) is None:
                    left = end - time.monotonic()
                    if left <= 0:
                        raise subprocess.TimeoutExpired(args, timeout)
                    time.sleep(min(left, .01))
            finally:
                code = self.settle(process)
            stdout.seek(0)
            stderr.seek(0)
            result = subprocess.CompletedProcess(args, code, stdout.read().decode(errors='replace'),
                                                 stderr.read().decode(errors='replace'))
            if check:
                result.check_returncode()
            return result

    def write(self, name, contents):
        p = self.repo / name
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(contents, encoding='utf-8')

    def commit(self, message):
        self.run_cmd('git', 'add', '.')
        self.run_cmd('git', '-c', 'user.name=Test', '-c', 'user.email=test@example.com',
                     '-c', 'commit.gpgsign=false', 'commit', '-qm', message)
        return self.run_cmd('git', 'rev-parse', 'HEAD').stdout.strip()

    def build(self, env=None):
        return self.run_cmd('bash', str(BUILD), str(self.repo), str(self.binary), timeout=60, env=env)

    def probe(self, sha):
        return self.run_cmd('bash', str(HELPER), str(self.repo), sha, str(self.binary), check=False)

    def test_requires_the_clean_serving_build_and_checks_for_a_reverted_emitter(self):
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

    def test_serving_build_ignores_inherited_go_overlay(self):
        self.run_cmd('git', 'init', '-q')
        self.write('go.mod', 'module example.com/busy-test\n\ngo 1.22\n')
        self.write('cmd/blockmaster/main.go', 'package main\nfunc main() { println("committed") }\n')
        sha = self.commit('base')
        replacement = self.root / 'replacement.go'
        replacement.write_text('package main\nfunc main() { println("overlay") }\n')
        overlay = self.root / 'overlay.json'
        original = self.repo / 'cmd/blockmaster/main.go'
        overlay.write_text(json.dumps({'Replace': {str(original): str(replacement)}}))
        env_file = self.root / 'go-env'
        env_file.write_text('GOFLAGS=-overlay=' + str(overlay) + '\n')
        for source in (
            dict(os.environ, GOFLAGS='-overlay=' + str(overlay)),
            {**{k: v for k, v in os.environ.items() if k != 'GOFLAGS'}, 'GOENV': str(env_file)},
            dict(os.environ, GOWORK=str(self.root / 'missing.go.work')),
        ):
            with self.subTest(source=next(k for k in ('GOWORK', 'GOENV', 'GOFLAGS')
                                         if source.get(k) != os.environ.get(k))):
                proof = self.build(env=source).stdout.strip()
                self.assertEqual(proof, 'GOFLAGS= GOENV=off GOWORK=off')
                self.assertEqual(self.run_cmd(str(self.binary)).stderr.strip(), 'committed')

        stamp = self.run_cmd('go', 'version', '-m', str(self.binary)).stdout
        self.assertIn('vcs.revision=' + sha, stamp)
        self.assertIn('vcs.modified=false', stamp)
        self.assertEqual(self.run_cmd(str(self.binary)).stderr.strip(), 'committed')


    def test_timeout_settles_the_descendant_process_group(self):
        with self.assertRaises(subprocess.TimeoutExpired):
            self.run_cmd('bash', '-c', 'sleep 60 & echo "$!" > child.pid; wait', timeout=.5)
        pid = int((self.repo / 'child.pid').read_text())
        stat = process_stat(pid)
        self.assertTrue(stat is None or stat[0] in (b'Z', b'X', b'x'), stat)
        self.assertFalse(self.keep_fixture)

    def test_failed_settlement_preserves_fixture(self):
        process = subprocess.Popen(['sleep', '60'], cwd=self.repo, start_new_session=True)
        try:
            with mock.patch(__name__ + '.group_live', side_effect=OSError('cannot inspect group')):
                with self.assertRaisesRegex(AssertionError, 'preserving'):
                    self.settle(process)
            self.clean_fixture()
            self.assertTrue(self.repo.is_dir())
        finally:
            # The injected probe failure is over, so the test can settle its
            # own child before allowing its fixture to be removed.
            self.settle(process)
            self.keep_fixture = False
