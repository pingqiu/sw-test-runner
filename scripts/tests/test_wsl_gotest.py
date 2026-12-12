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
V3BLOCK_SHORT_SCRIPT = SCRIPT.with_name('v3block-short-test.sh')

# The fake go answers 'go env GOFLAGS' from FAKE_GOENV_GOFLAGS (FAKE_GOENV_FAIL=1: the read fails)
# and records the arguments of any other call.
FAKE_GO = ('#!/bin/bash\n'
           'if [ "$1" = env ]; then [ -n "${FAKE_GOENV_FAIL:-}" ] && exit 1; printf "%s\\n" "${FAKE_GOENV_GOFLAGS:-}"; exit 0; fi\n'
           'printf "%s\\n" "$@" > "$GO_ARGS"\nexit 0\n')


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
            './heavy\tTestAwait|TestReady\t40\tmeasured: that exact scope of the fixture package\n'
            './light\t-\t30\tmeasured: a full run of the light fixture\n', newline='\n')

    def run_guard(self, *args, extra=None, script=SCRIPT):
        env = dict(os.environ)
        env.pop('GOFLAGS', None)
        env.pop('FAKE_GOENV_GOFLAGS', None)
        env.pop('FAKE_GOENV_FAIL', None)
        env.update(extra or {})
        env.update({
            'GOTEST_GO': self.posix(self.dir / 'bin' / 'go'),
            'GO_ARGS': self.posix(self.args),
            'WSL_OSRELEASE': self.posix(self.osrelease),
            'GOTEST_DURATIONS': self.posix(self.dir / 'durations.tsv'),
            'WSL_BOOKING_MARKER': self.posix(self.marker),
            'WSL_SEAT': 'seat-a',
        })
        return subprocess.run([BASH, self.posix(script), *args], capture_output=True, text=True, env=env, timeout=120)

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
        r = self.run_guard('-run=TestAwait|TestReady', './heavy')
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

    def test_v3block_short_passes_a_timeout_at_least_twice_the_measured_bound(self):
        durations = SCRIPT.with_name('gotest-durations.tsv').read_text()
        (self.dir / 'durations.tsv').write_text(durations, newline='\n')
        [measured] = [int(seconds) for package, scope, seconds, source in
                      (line.split('\t') for line in durations.splitlines()[1:] if line and not line.startswith('#'))
                      if package == './packs/v3block' and scope == '-' and source.startswith('measured:')]

        r = self.run_guard(script=V3BLOCK_SHORT_SCRIPT)
        self.assertEqual(r.returncode, 2, r.stderr)
        self.assertIn('over the 300 s WSL bound', r.stderr)
        self.assertFalse(self.ran())

        self.osrelease.write_text('6.8.0-1015-azure\n')
        r = self.run_guard(script=V3BLOCK_SHORT_SCRIPT)
        self.assertEqual(r.returncode, 0, r.stderr)
        args = self.args.read_text().splitlines()
        [timeout] = [arg.removeprefix('-timeout=') for arg in args if arg.startswith('-timeout=')]
        self.assertRegex(timeout, r'^\d+s$')
        self.assertGreaterEqual(int(timeout[:-1]), 2 * measured)
        self.assertEqual(args, ['test', '-short', f'-timeout={timeout}', '-count=1', './packs/v3block'])

    def test_the_checked_in_table_is_well_formed(self):
        table = Path(__file__).resolve().parents[1] / 'gotest-durations.tsv'
        rows = [l.split('\t') for l in table.read_text().splitlines()[1:] if l.strip() and not l.startswith('#')]
        self.assertTrue(rows)
        for r in rows:
            self.assertEqual(len(r), 4, r)
            self.assertTrue(r[2].isdigit(), r)
            self.assertTrue(r[3].startswith('measured:') or r[3].startswith('assumed:'), r)
            # a scope is the whole package (-) or an exact measured pattern:
            # never a wildcard, never an assumed discount
            self.assertNotEqual(r[1], '*', r)
            self.assertTrue(r[1] == '-' or r[3].startswith('measured:'), r)


    # Review round 1.

    def refused(self, *args):
        r = self.run_guard(*args)
        self.assertEqual(r.returncode, 2, (args, r.stdout, r.stderr))
        self.assertFalse(self.ran(), args)
        return r

    def runs(self, *args):
        if self.args.exists():
            self.args.unlink()
        r = self.run_guard(*args)
        self.assertEqual(r.returncode, 0, (args, r.stderr))
        self.assertEqual(self.args.read_text().split('\n')[:len(args) + 1], ['test', *args])
        return r

    def test_red_a_broad_pattern_is_the_whole_package(self):
        # Only an exact measured scope is light; any other pattern (one that
        # may select every test) takes the whole package's time.
        for pat in ('Test', '^', 'TestAwait', 'TestAwait|TestReady|TestOther'):
            with self.subTest(pat):
                self.refused('-run=' + pat, './heavy')
        self.runs('-run=TestAwait|TestReady', './heavy')

    def test_red_a_repeated_run_multiplies_the_estimate(self):
        self.refused('-count=100', './light')
        self.refused('-count', '11', './light')
        self.refused('-count=x', './light')
        self.runs('-count=10', './light')
        self.runs('-count', '1', './light')

    def test_red_bench_fuzz_race_and_unmodelled_flags_are_heavy(self):
        for args in (('-bench=.', './light'), ('-bench', 'BenchmarkX', './light'), ('-fuzz=FuzzX', './light'),
                     ('-race', './light'), ('-cpu=1,2,4', './light'), ('-cover', './light'),
                     ('-coverprofile=c.out', './light'), ('-p', '1', './light'), ('./light', '-args', '-x')):
            with self.subTest(args):
                self.refused(*args)
        self.runs('-v', '-count=1', '-timeout', '10m', './light')

    def test_red_a_failed_kernel_read_is_not_off_wsl(self):
        self.osrelease.unlink()
        r = self.refused('./heavy')
        self.assertIn('kernel', r.stderr)
        self.osrelease.mkdir()  # unreadable as a file
        self.refused('./heavy')
        self.osrelease.rmdir()
        self.osrelease.write_text('6.8.0-1015-azure\n')
        self.runs('./heavy')

    def test_red_the_booking_end_is_a_fixed_deadline(self):
        future = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() + 3600))
        past = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() - 60))
        for name, content in (('relative', 'seat=seat-a\nuntil=tomorrow\n'),
                              ('relative words', 'seat=seat-a\nuntil=next hour\n'),
                              ('local time', 'seat=seat-a\nuntil=%s\n' % future[:-1]),
                              ('expired timestamp', 'seat=seat-a\nuntil=%s\n' % past),
                              ('two seats', 'seat=seat-a\nseat=seat-b\nuntil=%d\n' % (time.time() + 3600)),
                              ('two ends', 'seat=seat-a\nuntil=%d\nuntil=%d\n' % (time.time() + 3600, time.time() + 7200)),
                              ('another key', 'seat=seat-a\nuntil=%d\nnote=x\n' % (time.time() + 3600))):
            with self.subTest(name):
                self.marker.write_text(content, newline='\n')
                self.refused('./heavy')
        self.marker.write_text('seat=seat-a\nuntil=%s\n' % future, newline='\n')
        self.runs('./heavy')
        self.marker.write_text('seat=seat-a\nuntil=%d\n' % (time.time() + 3600), newline='\n')
        self.runs('./heavy')

    def test_red_unknown_and_patterns_share_the_booking_path(self):
        self.book()
        self.runs('-run', 'TestX', './unknown/')
        self.runs('-count=1', './...')
        self.runs('-race', './light')


    def test_red_effective_goflags_are_not_modelled(self):
        # Review round 2: the run's effective flags include GOFLAGS from the
        # environment and from go env; any non-empty value is unmodelled, so
        # heavy, and needs a booking. A light run with GOFLAGS=-count=100 must
        # not pass as light; an unreadable go env is unknown too.
        for name, extra in (('environment', {'GOFLAGS': '-count=100'}),
                            ('go env', {'FAKE_GOENV_GOFLAGS': '-count=100'}),
                            ('go env unreadable', {'FAKE_GOENV_FAIL': '1'})):
            with self.subTest(name):
                if self.args.exists():
                    self.args.unlink()
                r = self.run_guard('./light', extra=extra)
                self.assertEqual(r.returncode, 2, r.stderr)
                self.assertFalse(self.ran())
                self.assertIn('GOFLAGS', r.stderr)

    def test_effective_goflags_under_a_booking_run_and_empty_goflags_stay_light(self):
        r = self.run_guard('./light', extra={'GOFLAGS': '', 'FAKE_GOENV_GOFLAGS': ''})
        self.assertEqual(r.returncode, 0, r.stderr)
        self.args.unlink()
        self.book()
        r = self.run_guard('./light', extra={'GOFLAGS': '-count=100'})
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(self.args.read_text().split(chr(10))[:2], ['test', './light'])

    def test_red_a_count_too_large_to_model_is_heavy(self):
        # Review round 2: count x seconds must not overflow into the light path.
        for count in ('9223372036854775807', '99999999999999999999', '4611686018427387904'):
            with self.subTest(count):
                r = self.run_guard('-count=' + count, './light')
                self.assertEqual(r.returncode, 2, r.stderr)
                self.assertFalse(self.ran())

if __name__ == '__main__':
    unittest.main()
