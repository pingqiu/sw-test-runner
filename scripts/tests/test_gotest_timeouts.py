"""The declared go test bounds: every documented or scripted `go test` of the
whole packs/v3block package (./... or the package path, no -run) carries an
explicit -timeout. Full and short use one bound, twice the largest
measurement in scripts/gotest-timeouts.tsv. Go's default 10 m timeout is
below both measurements.

Scanned: README.md, Makefile, docs/**/*.md, .github/workflows/*.yml,
scripts/*.sh; the records (docs/milestone-*.md, docs/*-evidence.md) report
past runs and are not scanned."""
import re
from pathlib import Path
import unittest

ROOT = Path(__file__).resolve().parents[2]
TABLE = ROOT / 'scripts' / 'gotest-timeouts.tsv'
DURATIONS = ROOT / 'scripts' / 'gotest-durations.tsv'
PKG = './packs/v3block'


def measured(table_text):
    """{mode: seconds} for PKG from the timeouts table."""
    out = {}
    for line in table_text.splitlines()[1:]:
        if not line.strip():
            continue
        mode, pkg, secs, _src = line.split('\t', 3)
        if pkg == PKG:
            out[mode] = int(secs)
    return out


def duration_s(text):
    """A Go duration (1h10m, 70m, 3900s) in seconds, or None."""
    if not re.fullmatch(r'(\d+(\.\d+)?(ms|h|m|s))+', text):
        return None
    mult = {'h': 3600, 'm': 60, 's': 1, 'ms': 0.001}
    return sum(float(n) * mult[u] for n, _, u in re.findall(r'(\d+(\.\d+)?)(ms|h|m|s)', text))


def commands(text):
    """Find literal go test commands and calls to the guarded test wrapper."""
    entry = r"""(?:\bgo\s+test\b|\bwsl-gotest\.sh["']?)(?=\s)"""
    for n, line in enumerate(text.splitlines(), 1):
        for match in re.finditer(entry + r'([^`#"\n]*)', line):
            yield n, match.group(1).strip()



def findings(path, text, bounds):
    out = []
    need = 2 * max(bounds.values())
    for n, args in commands(text):
        toks = args.split()
        if '-c' in toks or any(t == '-run' or t.startswith('-run=') for t in toks):
            continue
        whole = any(t == './...' or t.rstrip('/').endswith('packs/v3block') for t in toks)
        if not whole:
            continue
        mode = 'short' if any(t in ('-short', '--short', '-short=true') for t in toks) else 'full'
        tv = None
        for i, t in enumerate(toks):
            if t.startswith(('-timeout=', '--timeout=')):
                tv = t.split('=', 1)[1]
            elif t in ('-timeout', '--timeout') and i + 1 < len(toks):
                tv = toks[i + 1]
        if tv is None:
            out.append('%s:%d: go test %s: no -timeout (go\'s default 10m is below the %s run, %d s measured)' % (path, n, args, mode, bounds[mode]))
        elif duration_s(tv) != need:
            out.append(f'{path}:{n}: go test {args}: -timeout {tv} differs from the shared {need} s bound')
    return out


def scanned():
    files = [ROOT / 'README.md', ROOT / 'Makefile']
    files += sorted((ROOT / 'docs').rglob('*.md'))
    files += sorted((ROOT / '.github' / 'workflows').glob('*.yml'))
    files += sorted((ROOT / 'scripts').glob('*.sh'))
    return [f for f in files if f.exists() and not re.match(r'milestone-.*\.md$|.*-evidence\.md$', f.name)]


class Bounds(unittest.TestCase):
    def test_the_table_measures_both_modes_of_the_package(self):
        b = measured(TABLE.read_text(encoding='utf-8'))
        self.assertEqual(sorted(b), ['full', 'short'], b)

    def test_the_full_measurement_is_the_guards_own(self):
        # the WSL guard's whole-package row and this table's full row are one measurement
        row = [l.split('\t') for l in DURATIONS.read_text(encoding='utf-8').splitlines() if l.startswith(PKG + '\t-\t')]
        self.assertEqual(int(row[0][2]), measured(TABLE.read_text(encoding='utf-8'))['full'])

    def test_every_whole_package_go_test_declares_a_bound_of_twice_the_measured_run(self):
        b = measured(TABLE.read_text(encoding='utf-8'))
        bad = []
        for f in scanned():
            bad += findings(f.relative_to(ROOT).as_posix(), f.read_text(encoding='utf-8', errors='replace'), b)
        self.assertEqual(bad, [])


class Controls(unittest.TestCase):
    B = {'full': 1950, 'short': 1550}

    def test_red_no_timeout(self):
        self.assertEqual(len(findings('x', 'run: go test ./... -count=1\n', self.B)), 1)

    def test_red_the_default_is_not_enough_for_short(self):
        self.assertEqual(len(findings('x', '`go test -short ./packs/v3block -timeout 10m`\n', self.B)), 1)

    def test_red_a_short_bound_does_not_cover_the_full_run(self):
        self.assertEqual(len(findings('x', 'go test ./... -count=1 -timeout=60m\n', self.B)), 1)

    def test_twice_the_measurement_passes(self):
        self.assertEqual(findings('x', 'go test -short ./packs/v3block/ -count=1 -timeout 65m\ngo test ./... -timeout=1h5m\n', self.B), [])

    def test_a_scoped_run_or_another_package_is_not_judged(self):
        self.assertEqual(findings('x', 'go test ./packs/v3block/ -run TestX -count=1\ngo test ./cli -count=1\ngo test -c -o b ./packs/v3block\n', self.B), [])

    def test_guarded_short_invocation_uses_the_shared_bound(self):
        command = 'exec bash "$here/wsl-gotest.sh" -short -count=1 ./packs/v3block'
        self.assertEqual(len(findings('x', command, self.B)), 1)
        self.assertEqual(len(findings('x', command + ' -timeout=60m', self.B)), 1)
        self.assertEqual(findings('x', command + ' -timeout=3900s', self.B), [])

    def test_millisecond_units_cannot_pass_for_minutes(self):
        self.assertEqual(len(findings('x', 'go test ./... -timeout=65ms', self.B)), 1)

    def test_a_duration_that_does_not_parse_is_a_finding(self):
        self.assertEqual(len(findings('x', 'go test ./... -timeout forever\n', self.B)), 1)


if __name__ == '__main__':
    unittest.main()
