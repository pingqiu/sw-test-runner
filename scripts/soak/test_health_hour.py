"""The pipeline's hourly health step (hourly.sh health_hour), with a stubbed
`on` (the ssh call to the box): one ssh reset must not lose the hour's line,
and an hour never read is recorded as unreadable, never skipped in silence.

The red: a soak's hour 1 line was lost to one "Connection reset by ... port
22"; the pipeline logged "h1 health line not read" and moved on, and the
summary counted the hour as missing. And a read is a successful health
payload only (health.sh's success line, "health": "ok" with its fields):
every error object health.sh prints (no results dir yet, the peek's lock
held, any other) is a failed attempt, retried, then recorded unreadable."""
import json
import os
import re
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__)).replace(os.sep, '/')
LINE = json.dumps({'health': 'ok', 'unit': 'active', 'fail_lines': 0, 'free_gib': 10, 'records': 5, 'v2': 'met', 'rows': {},
                   'declared_reruns': 0, 'load_volume_outcomes': {}, 'findings': [], 'recheck': []}, sort_keys=True)
RESET = 'Connection reset by the-box port 22'

# The stub: each call takes the next line of plan (ok, reset or junk) and
# records its timeout; say writes to the log as the pipeline's does.
DRIVER = r'''
set -u
O=$1; LOG=$O/pipeline.log; R=/r; S=/s; UNIT=u; LD=ld; SV=sv; HOURS=1
say() { echo "$*" >> "$LOG"; }
on() {
  local k; k=$(( $(cat "$O/calls" 2>/dev/null || echo 0) + 1 )); echo "$k" > "$O/calls"; echo "$1" >> "$O/timeouts"
  case "$(sed -n "${k}p" "$O/plan")" in
    ok) echo "health.sh: some progress"; echo '%s' ;;
    junk) echo "half a lin" ;;
    emit:*) l=$(sed -n "${k}p" "$O/plan"); echo "${l#emit:}" ;;
    *) echo "%s" >&2; return 255 ;;
  esac
}
. "$HERE/hourly.sh"
health_hour 1
''' % (LINE, RESET)


def run(plan, **env):
    d = tempfile.mkdtemp()
    with open(os.path.join(d, 'plan'), 'w', encoding='utf-8', newline='\n') as f:
        f.write('\n'.join(plan) + '\n')
    e = dict(os.environ, HERE=HERE, PY=sys.executable.replace(os.sep, '/'), HEALTH_BACKOFF='0', **env)
    r = subprocess.run(['env', 'bash', '-c', DRIVER, 'driver', d.replace(os.sep, '/')], capture_output=True, text=True, timeout=120, env=e)

    def read(name):
        try:
            with open(os.path.join(d, name), encoding='utf-8') as f:
                return f.read()
        except OSError:
            return ''
    health = [json.loads(l) for l in read('health.jsonl').splitlines() if l.strip()]
    return r, health, int(read('calls') or 0), read('pipeline.log'), [int(t) for t in read('timeouts').split()]


class HealthHour(unittest.TestCase):
    def test_a_first_read_is_one_attempt(self):
        r, health, calls, log, _ = run(['ok'])
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(calls, 1)
        self.assertEqual(health, [dict(json.loads(LINE), hour=1)])

    def test_red_one_ssh_reset_does_not_lose_the_hour(self):
        r, health, calls, log, _ = run(['reset', 'ok'])
        self.assertEqual(calls, 2, log)
        self.assertEqual(health, [dict(json.loads(LINE), hour=1)], log)
        self.assertIn(RESET, log)

    def test_red_an_hour_never_read_is_recorded_unreadable(self):
        r, health, calls, log, _ = run(['reset', 'reset', 'reset', 'ok'])
        self.assertEqual(calls, 3, log)
        self.assertEqual(health, [{'hour': 1, 'health': 'unreadable', 'attempts': 3, 'why': RESET}], log)
        self.assertIn('h1 health line UNREADABLE after 3 attempt(s): ' + RESET, log)

    def test_red_a_line_that_is_not_json_is_not_a_read(self):
        r, health, calls, log, _ = run(['junk', 'ok'])
        self.assertEqual(calls, 2, log)
        self.assertEqual(health, [dict(json.loads(LINE), hour=1)], log)

    def test_red_every_attempt_is_bounded_by_the_budget(self):
        r, health, calls, log, timeouts = run(['reset', 'reset', 'reset'], HEALTH_BUDGET='120')
        self.assertTrue(timeouts and all(t <= 120 for t in timeouts), timeouts)
        self.assertEqual(health[-1]['health'], 'unreadable')


def error_objects():
    """Every error object box/health.sh prints (its output contract)."""
    with open(os.path.join(HERE, 'box', 'health.sh'), encoding='utf-8') as f:
        return re.findall(r"""echo '(\{"error":[^']*\})'""", f.read())


class HealthPayload(unittest.TestCase):
    def test_health_sh_prints_these_error_objects(self):
        objs = error_objects()
        self.assertIn('{"error":"no results dir yet"}', objs)
        self.assertTrue(any('held by another health.sh' in o for o in objs), objs)

    def test_red_every_error_object_is_retried_then_unreadable(self):
        for obj in error_objects():
            r, health, calls, log, _ = run(['emit:' + obj] * 3 + ['ok'])
            self.assertEqual(calls, 3, (obj, log))
            self.assertEqual(len(health), 1, (obj, health))
            self.assertEqual((health[0]['hour'], health[0]['health'], health[0]['attempts']), (1, 'unreadable', 3), obj)
            self.assertIn(json.loads(obj)['error'], health[0]['why'])

    def test_red_an_error_object_then_a_payload_reads_the_payload(self):
        r, health, calls, log, _ = run(['emit:{"error":"no results dir yet"}', 'ok'])
        self.assertEqual(calls, 2, log)
        self.assertEqual(health, [dict(json.loads(LINE), hour=1)])

    def test_red_a_json_object_without_the_success_mark_is_not_a_read(self):
        r, health, calls, log, _ = run(['emit:{"unit": "active", "findings": []}'] * 3)
        self.assertEqual(calls, 3, log)
        self.assertEqual(health[-1]['health'], 'unreadable')


class HealthScript(unittest.TestCase):
    def test_a_retry_waits_for_an_orphaned_attempt(self):
        # An attempt whose ssh was reset may still run on the box: health.sh
        # takes the peek's lock before it writes the peek, so a retry never
        # reads a copy or a verdict another attempt is writing.
        with open(os.path.join(HERE, 'box', 'health.sh'), encoding='utf-8') as f:
            src = f.read()
        self.assertTrue('flock' in src, 'health.sh takes no lock on the peek')
        self.assertLess(src.index('flock'), src.index('histcopy.py'), 'health.sh copies the history before it takes the lock')


if __name__ == '__main__':
    unittest.main()
