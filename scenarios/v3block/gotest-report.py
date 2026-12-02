"""The nightly go test row's summary for an issue comment, from its history alone.

    gotest-report.py HISTORY [--date YYYY-MM-DD]

Prints markdown: the date (today, UTC, unless --date), the product commit,
the go version and the runner commit of each v3_go_test step, GT's verdict,
and per test "k/K failed (r%)" with each failing run's outcome, its time
and its first error line. Every value comes from the step's go_test record
(or, for a step that did not finish, its go_test_run records), read by the
same product reader GT judges with (checkers/product_block.py). Plain text:
a path inside an error line is cut to its last element, so no host's
directories reach the comment.
"""
import argparse
import datetime
import os
import re
import sys

CHECKERS = os.path.join(os.path.dirname(os.path.abspath(__file__)), os.pardir, os.pardir, 'checkers')
sys.path.insert(0, os.path.normpath(CHECKERS))

import history_check as hc  # noqa: E402

# An absolute path (Unix or Windows) inside a line: kept as its last element.
_UNIX_PATH = re.compile(r'(?<![\w.:/])/(?:[^\s/:\'"]+/)+([^\s/:\'"]+)')
_WIN_PATH = re.compile(r'\b[A-Za-z]:[\\/](?:[^\s\\/:\'"]+[\\/])*([^\s\\/:\'"]+)')


def scrub(text):
    """text with every absolute path cut to .../<its last element>."""
    return _WIN_PATH.sub(r'.../\1', _UNIX_PATH.sub(r'.../\1', text))


def _rate(k, n):
    return '%d/%d failed (%d%%)' % (k, n, int(100.0 * k / n + 0.5)) if n else 'never ran'


def steps(recs):
    """[(header lines, [(test, asked, runs)])] of every v3_go_test step."""
    pb = hc.PRODUCT
    obs = [r for r in recs if r['kind'] == 'observe']
    out, summarized = [], set()
    for r in obs:
        if r['verb'] != pb.GO_TEST_VERB:
            continue
        res = r.get('result') or {}
        summarized.add(res.get('group'))
        tests, why = pb.go_test_tests(r)
        head = ['Product %s%s, %s; runner %s.' % (
            str(res.get('product_sha', 'not reported'))[:12], ' (with uncommitted changes)' if res.get('product_dirty') else '',
            res.get('go_version', 'go version not reported'), str(res.get('runner_sha', 'not reported'))[:12]),
            'Package %s, %s runs per test, each in its own process, run timeout %s s.' % (
            res.get('pkg', '?'), res.get('count', '?'), res.get('run_timeout_seconds', '?'))]
        if res.get('build_error'):
            head.append('The test binary did not build: %s' % scrub(str(res['build_error'])))
        if res.get('interrupted'):
            head.append('The step was interrupted: %s' % scrub(str(res['interrupted'])))
        if why:
            head.append('The record cannot be read: %s' % why)
        out.append((head, [(t['test'], t['asked'], t['runs']) for t in tests]))
    orphans = {}
    for r in obs:
        got = pb.go_test_run_of(r) if r['verb'] == pb.GO_TEST_RUN_VERB else None
        if got is None or got[0] in summarized:
            continue
        group, test, asked, run = got
        t = orphans.setdefault(group, {}).setdefault(test, [asked, [], (r.get('result') or {}).get('product_sha')])
        t[1].append(run)
    for group, tests in orphans.items():
        sha = next((v[2] for v in tests.values() if v[2]), None)
        out.append((['Product %s. The step did not finish: only its per-run records.' % str(sha or 'not reported')[:12]],
                    [(name, a, runs) for name, (a, runs, _) in sorted(tests.items())]))
    return out


def report(lines, date):
    md = ['### Nightly process-level tests, %s' % date, '']
    try:
        recs = hc.read_history(lines)
    except hc.Malformed as e:
        return '\n'.join(md + ['The history cannot be read: %s' % e, '', 'GT: UNKNOWN']) + '\n'
    gt = hc.check(lines)['GT']
    found = steps(recs)
    if not found:
        md.append('No go test step recorded.')
    for head, tests in found:
        md += head + ['']
        for name, asked, runs in tests:
            failing = [x for x in runs if x['outcome'] != hc.PRODUCT.GO_TEST_PASS]
            line = '- %s: %s' % (name, _rate(len(failing), len(runs)))
            if len(runs) < asked:
                line += ', ran %d of %d asked' % (len(runs), asked)
            md.append(line)
            for x in failing:
                md.append('  - run %d (%s, %.1f s): %s' % (x['n'], x['outcome'], (x.get('elapsed_ms') or 0) / 1000.0,
                                                           scrub(hc.PRODUCT.go_test_error(x))))
        md.append('')
    md.append('GT: %s' % gt['verdict'])
    return '\n'.join(md) + '\n'


def main(argv):
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    p.add_argument('history')
    p.add_argument('--date', default=datetime.datetime.now(datetime.timezone.utc).strftime('%Y-%m-%d'))
    a = p.parse_args(argv)
    with open(a.history, encoding='utf-8') as fh:
        lines = fh.read().splitlines()
    sys.stdout.write(report(lines, a.date))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
