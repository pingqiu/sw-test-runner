"""Controls of scripts/wsl-gotest.sh, the WSL guard of go test runs: on a WSL
kernel a run whose expected duration (scripts/gotest-durations.tsv) is over
300 s is refused (exit 2, naming the estimate and its source) unless a
valid booking marker exists; a package the table does not know is heavy
(fail closed); off WSL, and for a run within the bound, the arguments go to
go test unchanged. A fake go (GOTEST_GO: it records its arguments) and a
fake osrelease file (WSL_OSRELEASE) stand in for the toolchain and the
kernel; the table is a fixture (GOTEST_DURATIONS)."""
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import time
import unittest

SCRIPT = Path(__file__).resolve().parents[1] / 'wsl-gotest.sh'

FAKE_GO = '#!/bin/bash\nprintf "%s\\n" "$@" > "$GO_ARGS"\nexit 0\n'


def find_bash():
    """A POSIX bash: on Windows the Git one (never the WSL launcher)."""
    if os.name == 'nt':
        for c in (r'C:\Program Files\Git\bin\bash.exe', r'C:\Program Files\Git\usr\bin\bash.exe'):
            if os.path.exists(c):
                return c
        return None
    return shutil.which('bash')


BASH = find_bash()


@unittest.skipIf(BASH is None, 'no bash')
class WslGotest(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.dir, True)
        (self.dir / 'bin').mkdir()
        go = self.dir / 'bin' / 'go'
        go.write_text(FAKE_GO, newline='\n')
        go.chmod(0o755)
        self.osrelease = self.dir / 'osrelease'
        self.osrelease.write_text('5.15.167.4-microsoft-standard-WSL2\n')
        self.marker = self.dir / 'wsl-booking'
        self.args = self.dir / 'go-args'
        (self.dir / 'durations.tsv').write_text(
            'package\trun\tseconds\tsource\n'
            './heavy\t-\t1200\tmeasured: a full run of the fixture package\n'
            './heavy\t*\t40\tassumed: a targeted run of the fixture package\n'
            './light\t-\t30\tmeasured: a full run of the light fixture\n', newline='\n')

    def run_guard(self, *args):
        env = dict(os.environ)
        env.update({
            'GOTEST_GO': self.posix(self.dir / 'bin' / 'go'),
            'GO_ARGS': self.posix(self.args),
            'WSL_OSRELEASE': self.posix(self.osrelease),
            'GOTEST_DURATIONS': self.posix(self.dir / 'durations.tsv'),
            'WSL_BOOKING_MARKER': self.posix(self.marker),
            'WSL_SEAT': 'seat-a',
        })
        return subprocess.run([BASH, self.posix(SCRIPT), *args], capture_output=True, text=True, env=env, timeout=30)

    @staticmethod
    def posix(p):
        p = str(p)
        if os.name == 'nt':  # Git bash reads C:\x as /c/x
            p = p.replace('\\', '/')
            if len(p) > 1 and p[1] == ':':
                p = '/' + p[0].lower() + p[2:]
        return p

    def ran(self):
        return self.args.exists()

    def book(self, seat='seat-a', until=None):
        until = int(time.time()) + 3600 if until is None else until
        self.marker.write_text('seat=%s\nuntil=%s\n' % (seat, until), newline='\n')

    def test_red_a_heavy_package_without_a_booking_is_refused_and_go_never_runs(self):
        r = self.run_guard('-count=1', './heavy/')
        self.assertEqual(r.returncode, 2, r.stderr)
        self.assertFalse(self.ran())
        self.assertIn('1200', r.stderr)
        self.assertIn('measured: a full run of the fixture package', r.stderr)

    def test_a_heavy_package_with_a_valid_booking_runs(self):
        self.book()
        r = self.run_guard('-count=1', './heavy/')
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self.args.read_text().split('\n')[:3], ['test', '-count=1', './heavy/'])

    def test_red_an_expired_or_malformed_or_foreign_booking_is_refused(self):
        for name, content in (('expired', 'seat=seat-a\nuntil=%d\n' % (int(time.time()) - 60)),
                              ('no end', 'seat=seat-a\n'),
                              ('bad end', 'seat=seat-a\nuntil=soon\n'),
                              ('another seat', 'seat=seat-b\nuntil=%d\n' % (int(time.time()) + 3600))):
            with self.subTest(name):
                self.marker.write_text(content, newline='\n')
                r = self.run_guard('./heavy')
                self.assertEqual(r.returncode, 2, r.stderr)
                self.assertFalse(self.ran())

    def test_red_an_unknown_package_is_heavy(self):
        r = self.run_guard('-run', 'TestX', './unknown/')
        self.assertEqual(r.returncode, 2, r.stderr)
        self.assertFalse(self.ran())
        self.assertIn('./unknown', r.stderr)
        r = self.run_guard('./...')
        self.assertEqual(r.returncode, 2, r.stderr)

    def test_a_light_run_scope_runs(self):
        r = self.run_guard('-count=1', '-run', 'TestAwait|TestReady', './heavy/', './light')
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self.args.read_text().split('\n')[:6], ['test', '-count=1', '-run', 'TestAwait|TestReady', './heavy/', './light'])
        # -run=X counts as a scope too; -run . is the whole package.
        self.args.unlink()
        r = self.run_guard('-run=TestAwait', './heavy')
        self.assertEqual(r.returncode, 0, r.stderr)
        self.args.unlink()
        r = self.run_guard('-run', '.', './heavy')
        self.assertEqual(r.returncode, 2, r.stderr)
        self.assertFalse(self.ran())

    def test_off_wsl_passes_through(self):
        self.osrelease.write_text('6.8.0-1015-azure\n')
        r = self.run_guard('./unknown/', './heavy')
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self.args.read_text().split('\n')[:3], ['test', './unknown/', './heavy'])

    def test_the_checked_in_table_is_well_formed(self):
        table = Path(__file__).resolve().parents[1] / 'gotest-durations.tsv'
        rows = [l.split('\t') for l in table.read_text().splitlines()[1:] if l.strip() and not l.startswith('#')]
        self.assertTrue(rows)
        for r in rows:
            self.assertEqual(len(r), 4, r)
            self.assertTrue(r[2].isdigit(), r)
            self.assertTrue(r[3].startswith('measured:') or r[3].startswith('assumed:'), r)


if __name__ == '__main__':
    unittest.main()
