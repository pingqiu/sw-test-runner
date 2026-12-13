"""box/health.sh with its tools stubbed (python3 runs this Python; flock,
nice and systemctl are stubs; the runner tree's histcopy.py, gates.py and
soak_verdict.py are stubs): a verdict run that fails never leaves an
earlier peek v.json to be read as the current one; it prints an error
object, which hourly.sh does not take as a read."""
import json
import os
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
FWD = lambda p: p.replace(os.sep, '/')   # noqa: E731

STUBS = {
    'bin/python3': '#!/bin/bash\n'
                   '# the heredoc (-I -) gets a statvfs where the host has none, and its systemctl answered here\n'
                   'if [ "$1" = -I ] && [ "$2" = - ]; then shift 2\n'
                   '  { cat "$(dirname "$0")/prelude.py"; cat; } | "$REALPY" -I - "$@"\n'
                   'else exec "$REALPY" "$@"; fi\n',
    'bin/prelude.py': 'import os, subprocess\n'
                      'if not hasattr(os, "statvfs"):\n'
                      '    os.statvfs = lambda p: type("S", (), {"f_bavail": 1, "f_frsize": 1 << 30})()\n'
                      '_run = subprocess.run\n'
                      'subprocess.run = lambda a, **k: type("R", (), {"stdout": "active\\n"})() if a[0] == "systemctl" else _run(a, **k)\n',
    'bin/flock': '#!/bin/bash\nexit ${FLOCK_RC:-0}\n',
    'bin/nice': '#!/bin/bash\nshift 2\nexec "$@"\n',
    'bin/systemctl': '#!/bin/bash\necho active\n',
    'r/src/sw-test-runner/scripts/soak/histcopy.py':
        'import json, sys\nopen(sys.argv[2], "w").write(open(sys.argv[1]).read())\nprint(json.dumps({"records": 1, "last_seq": 1}))\n',
    'r/src/sw-test-runner/scripts/soak/gates.py': 'def peek_lines(v2, last_seq):\n    return [], []\n',
    'r/src/sw-test-runner/checkers/soak_verdict.py':
        'import json, os, sys\n'
        'if os.environ.get("VERDICT") == "fail":\n'
        '    sys.exit("Traceback (most recent call last): the verdict run failed")\n'
        'out = sys.argv[sys.argv.index("--json") + 1]\n'
        'json.dump({"conditions": {"V2": {"status": "met", "rows": "FRESH"}}}, open(out, "w"))\n'
        'print("soak verdict: PASS")\n',
    's/results/run1/history.jsonl': '{"seq": 1, "kind": "end", "mono_ns": 1}\n',
}


def box(prior=None, results=True):
    d = tempfile.mkdtemp()
    for rel, text in STUBS.items():
        if rel.startswith('s/results') and not results:
            continue
        p = os.path.join(d, *rel.split('/'))
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, 'w', encoding='utf-8', newline='\n') as f:
            f.write(text)
        if rel.startswith('bin/'):
            os.chmod(p, 0o755)   # a stub that is not executable is skipped on PATH, and the host's tool runs instead
    if prior is not None:
        os.makedirs(os.path.join(d, 's', 'peek'), exist_ok=True)
        with open(os.path.join(d, 's', 'peek', 'v.json'), 'w', encoding='utf-8') as f:
            json.dump(prior, f)
    return d


def health(d, **env):
    e = dict(os.environ, REALPY=FWD(sys.executable), PATH=os.path.join(d, 'bin') + os.pathsep + os.environ['PATH'], **env)
    r = subprocess.run(['env', 'bash', FWD(os.path.join(HERE, 'box', 'health.sh')), FWD(os.path.join(d, 'r')), FWD(os.path.join(d, 's')),
                        'u.service', 'ld', 'sv', '3600'], capture_output=True, text=True, timeout=120, env=e)
    lines = [l for l in r.stdout.splitlines() if l.strip()]
    return r, lines


STALE = {'conditions': {'V2': {'status': 'met', 'rows': 'STALE'}}}


class HealthSh(unittest.TestCase):
    def test_a_good_run_reads_its_own_verdict(self):
        r, lines = health(box(prior=STALE))
        last = json.loads(lines[-1])
        self.assertEqual((last.get('health'), last.get('rows')), ('ok', 'FRESH'), r.stderr)

    def test_red_a_failed_verdict_run_never_reads_the_earlier_v_json(self):
        r, lines = health(box(prior=STALE), VERDICT='fail')
        self.assertNotIn('STALE', r.stdout)
        self.assertTrue(lines, r.stderr)
        last = json.loads(lines[-1])
        self.assertIn('error', last)
        self.assertNotEqual(last.get('health'), 'ok')

    def test_the_lock_held_and_no_results_are_error_objects(self):
        r, lines = health(box(), FLOCK_RC='1')
        self.assertIn('held by another health.sh', json.loads(lines[-1])['error'])
        r, lines = health(box(results=False))
        self.assertEqual(json.loads(lines[-1]), {'error': 'no results dir yet'})


if __name__ == '__main__':
    unittest.main()
