"""The soak verdict: one class for a run of the 24 h block soak, PASS, FAIL,
UNKNOWN or INVALID, with its reasons, from the run's history, the checkers'
JSON (history_check.py --json) and the exit statuses of the run's owned
start and teardown steps.

python3 -I soak_verdict.py HISTORY.jsonl[.gz] --checks CHECKS.json
    --checkers C0,C1,... --window SECONDS --gap-limit SECONDS
    --untyped-share FRACTION [--start-rc FILE]... [--teardown-rc FILE]...
    [--json OUT]

The exit code is 0 only for PASS. Nothing here re-judges a product rule:
the checkers judge the history; this module judges whether the run is a
valid, fully observed soak (the validity conditions V1-V5) and combines
that with the checkers' verdicts.

Validity conditions (the soak model's text, then how it is read here):

  V1  Window. The run covers the declared window (--window) with continuous
      observation: no observation gap longer than the declared limit
      (--gap-limit). The window starts at the soak's first start record
      (resource_sampling_start or gen_header; else the history's first
      record, said) and ends --window seconds later. On the history's clock
      (mono_ns, to the second), within the window: the largest gap between
      consecutive records of the history, and of each sampler series (the
      resource_sample records of one kind: holder, volume, store, master; a
      sample whose state is "unread" is no observation, and a ledger sample
      records a failed enumeration, so it is none either), the window's
      start and end counting as its bounds: a gap above the limit, or a
      last observation more than the limit before the window's end, is
      not met. Each of the soak's activities (ACTIVITIES: the generator,
      the session, the sampler) must write its end record no earlier than
      the limit before the window's end; an end record missing, or one
      earlier, is not met (its typed stop said). A history that does not
      parse whole, or has no end record, is not met (nothing is judged
      from a file that cannot be read whole).
  V2  Expectations derived from model rows. Every generated operation
      carries its expected outcome class from a product rule row. Read
      here: every product invoke (an op whose module is not the runner's,
      RUNNER_MODULES) carries args.expect_row (EXPECT_ROW_FIELD). The
      generator does not record one today, so V2 is "unverified" on every
      real run: the expectation table is not built.
  V3  The soak's own resources are budgeted; reaching one ends the run as
      INVALID with a typed stop. Read here: the capacity preflight's record
      (capacity_preflight; missing: not shown; refused: not met), and every
      typed stop an activity records that names a budget (BUDGET_STOPS: the
      generator's "store capacity", "pool exhausted" (the names) and "ops"
      (gen_ops, the basis of the store and names budgets), in gen_stop or
      gen_coverage.ended; the session's hard bound; the sampler's
      duration): not met. And the store full no longer than the filer
      tolerates (measured on the product: some 16 minutes after the store
      fills, the filer's metadata path stalls and every mutation times out,
      so answers after that are the environment's, not the product's): the
      first product answer remote_full in the history (FULL_CODE: a
      completion whose result.code is remote_full) starts FULL_TOLERANCE_S
      (600 s); the generator's store-capacity stop (STORE_STOP: gen_stop.why
      or gen_coverage.ended "store capacity", the earlier) must come by its
      end. A product operation invoked after it with no stop by then is not
      met, "store full longer than the filer can tolerate" (full_tolerance:
      met / not met / not exercised, with its seconds).
  V4  Owned teardown. The run clears what it owns; a teardown that fails
      leaves the next run INVALID until it is cleaned. Read here: the exit
      status each owned step wrote to its file (--teardown-rc: the busy
      mount's unmount and the ownership teardown; --start-rc: the start's
      preflight, which refuses on a leftover of an earlier run). A status
      not 0 is not met; a file missing or not a number, or no file declared,
      is not shown.
  V5  Typed observation. Every terminal state the run observes is typed;
      untyped terminal states above the declared share (--untyped-share)
      make the run UNKNOWN. The terminal states counted: every unit_restart
      (a holder that exited by itself, relaunched by the unit), typed only
      when it carries a non-empty reason (EXIT_REASON_FIELD: the product's
      last-exit record), and every product operation completed not ok
      (refused, refused_effect, unknown), typed when its result carries a
      code. An ok completion is typed by its outcome and is not counted.
      A completion not ok later than the first remote_full + FULL_TOLERANCE_S
      is the environment's (V3) and is not counted (excluded_after_full).
      The share is untyped / counted (0 when none). Until the last-exit
      records exist, lease-fence attribution is UNKNOWN by rule: reported
      (lease_fence_attribution) whenever a unit_restart carries no reason;
      it decides nothing by itself, the share does.

The checkers (--checkers, the scenario's deciding set, judged from --checks)
are of two classes. The safety set (SAFETY_CHECKERS: DUR, VF, C1) judges
what the product must never do whatever the run's resources: an
acknowledged write lost, a read that does not verify, a write not
linearizable. The others are answer-class (C0-style: an answer outside its
class), which a full store or a leftover holder can cause. Each checker:
a named checker missing from the file, blocked, or UNKNOWN is UNKNOWN; a
FAIL whose findings are coverage only (fail_kind "coverage": the history
lacks what is needed to judge) shows no rule violated, so it is UNKNOWN,
never FAIL; any other FAIL is a violation shown by a typed record: FAIL.
While V2 is unverified a violation cannot be told from a generator's
hand-written expectation, so each is reported "FAIL (expectation source
unverified)".

The class (the soak model: PASS when V1-V5 hold, no rule is violated and
every CAP trend is inside its budget (RG judges the trends: a checker);
FAIL when a rule row is violated, shown by a typed record; UNKNOWN when V1
or V5 is not met; INVALID when V2, V3 or V4 is not met). The spec gives
each class its own trigger, so more than one can hold; the precedence is
safety FAIL > INVALID > FAIL > UNKNOWN > PASS, for these reasons:

  - A safety FAIL before INVALID. A lost acknowledged write is not excused
    by a store-full stop or a leftover holder: whatever V1-V5 say, a
    violation of a SAFETY_CHECKERS checker is FAIL, and its reasons name
    the invalid conditions (the run is still to be rerun clean).
  - INVALID before an answer-class FAIL. INVALID says the run is not a valid experiment
    (its resources ran out, or what it owns was not cleared, before or
    after it): the model's own text puts a budget stop "never as a product
    FAIL", and V2 turns an outside-class answer whose expectation is not a
    rule row into an INVALID generator, not a FAIL. A FAIL is a claim about
    the product in a valid run; in an invalid run a violation may be the
    run's own (a full store, a leftover holder), so the run is rerun after
    the runner is fixed. Its violations are never dropped: every checker
    violation is listed in product_findings whatever the class, for triage
    as a possible product result.
  - FAIL before UNKNOWN. A typed record of a violated rule is evidence on
    its own; a gap elsewhere (V1) or untyped states (V5) limit what the run
    did not see, not what it saw.
  - UNKNOWN before PASS: a run that fails V1 or V5 is never PASS.
  - V2 unverified (the expectation table not built) is the one INVALID
    that does not outrank FAIL: V2's text classifies each outside-class
    answer (FAIL with a rule row, INVALID without), and with no row
    recorded neither can be shown, so a violation stays FAIL, qualified.
    With no violation, V2 unverified is INVALID: a run is never PASS
    without its expectations from rule rows.

Output (--json): verdict, reasons (each prefixed by its condition or
checker), conditions (V1-V5: status met / not met / not shown / unverified,
the class a failure gives, and the condition's numbers), checkers (each
named checker's verdict as read and as counted), product_findings, inputs.
"""
import argparse
import gzip
import json
import sys

S = 10 ** 9
H = 3600.0

# The start records of the soak's window (the sampler's and the generator's).
START_VERBS = ('resource_sampling_start', 'gen_header')
SAMPLE_VERB = 'resource_sample'
UNREAD_STATE = 'unread'
NOT_AN_OBSERVATION_KINDS = ('ledger',)
# (activity, its end record's verb, the field naming its stop, the planned
# stops, the stops that name a budget: stop -> the budget reached).
ACTIVITIES = (
    ('generator', 'gen_coverage', 'ended', ('planned duration',),
     {'store capacity': 'the store (its volume slots or its filesystem floor)',
      'pool exhausted': 'the names (the declared spare volumes)',
      'ops': 'the operations (gen_ops, the basis of the store and names budgets)'}),
    ('session', 'session_end', 'stopped_by', ('planned duration',),
     {'the session bound': 'the window (the session hard bound, session_seconds)'}),
    ('sampler', 'resource_sampling_end', 'stopped_by', ('until',),
     {'duration': 'the window (the sampler duration, sample_duration_seconds)'}),
)
GEN_STOP_VERB, GEN_STOP_FIELD = 'gen_stop', 'why'
PREFLIGHT_VERB = 'capacity_preflight'
UNIT_RESTART_VERB = 'unit_restart'
EXIT_REASON_FIELD = 'reason'
EXPECT_ROW_FIELD = 'expect_row'
RUNNER_MODULES = ('Env', 'Runner')
CLASS_OF = {'V1': 'UNKNOWN', 'V2': 'INVALID', 'V3': 'INVALID', 'V4': 'INVALID', 'V5': 'UNKNOWN'}
MAX_LISTED = 20
# The checkers whose violation is FAIL whatever V1-V5 say: a budget stop or
# a leftover never excuses a lost acknowledged write, a read that does not
# verify or a non-linearizable write. Every other checker is answer-class
# and yields to INVALID.
SAFETY_CHECKERS = ('DUR', 'VF', 'C1')
# The product's answer that the chunk store has no space (result.code), and
# how long after the first one the run may go on: the filer's metadata path
# stalls some 16 minutes after the store fills.
FULL_CODE = 'remote_full'
FULL_TOLERANCE_S = 600
STORE_STOP = 'store capacity'


def hours(sec):
    return '%.2f h' % (sec / H)


def open_history(path):
    if path.endswith('.gz'):
        return gzip.open(path, 'rt', encoding='utf-8')
    return open(path, encoding='utf-8')


class Reading:
    """What the verdict needs from one pass over the history."""

    def __init__(self):
        self.parse_error = None
        self.ended = False
        self.first = None
        self.start = None             # the window's start (seconds), from START_VERBS
        self.seconds = set()          # every record's second
        self.series = {}              # sample kind -> the seconds of its readable samples
        self.ends = {}                # end verb -> (second, record)
        self.gen_stops = []           # gen_stop records
        self.preflight = None
        self.invokes = 0
        self.invokes_without_row = 0
        self.without_row_example = None
        self.restarts = 0
        self.restarts_untyped = 0
        self.not_ok = []              # (mono_ns, typed, seq, verb, outcome) of product completions not ok
        self.first_full = None        # (mono_ns, seq) of the first remote_full answer
        self.store_stop = None        # (mono_ns, seq, verb) of the earliest store-capacity stop
        self.invoke_ns = []           # mono_ns of every product invoke
        self.exclude_after = None     # mono_ns past which a completion not ok is not counted (V5)

    def _stop(self, t, r):
        if isinstance(t, int) and (self.store_stop is None or t < self.store_stop[0]):
            self.store_stop = (t, r.get('seq'), r.get('verb'))

    @property
    def counted(self):
        return [x for x in self.not_ok if self.exclude_after is None or x[0] is None or x[0] <= self.exclude_after]

    @property
    def completions_not_ok(self):
        return len(self.counted)

    @property
    def completions_untyped(self):
        return [(s, v, o) for _, typed, s, v, o in self.counted if not typed]

    def feed(self, r):
        t = r.get('mono_ns')
        sec = t // S if isinstance(t, int) else None
        if sec is not None:
            self.seconds.add(sec)
            if self.first is None or sec < self.first:
                self.first = sec
        kind, verb = r.get('kind'), r.get('verb')
        res = r.get('result') if isinstance(r.get('result'), dict) else {}
        if kind == 'end':
            self.ended = True
        if kind == 'observe':
            if verb in START_VERBS and sec is not None and (self.start is None or sec < self.start):
                self.start = sec
            if verb == SAMPLE_VERB and sec is not None:
                k = res.get('kind')
                s = self.series.setdefault(k, set())
                if k not in NOT_AN_OBSERVATION_KINDS and res.get('state') != UNREAD_STATE:
                    s.add(sec)
            for _, end_verb, _, _, _ in ACTIVITIES:
                if verb == end_verb and end_verb not in self.ends:
                    self.ends[end_verb] = (sec, r)
            if verb == GEN_STOP_VERB:
                self.gen_stops.append(r)
                if res.get(GEN_STOP_FIELD) == STORE_STOP:
                    self._stop(t, r)
            if verb == 'gen_coverage' and res.get('ended') == STORE_STOP:
                self._stop(t, r)
            if verb == PREFLIGHT_VERB:
                self.preflight = r
            if verb == UNIT_RESTART_VERB:
                self.restarts += 1
                why = res.get(EXIT_REASON_FIELD)
                if not (isinstance(why, str) and why):
                    self.restarts_untyped += 1
        module = str(r.get('op') or '').split('.')[0]
        if kind == 'invoke' and r.get('op') and module not in RUNNER_MODULES:
            self.invokes += 1
            if isinstance(t, int):
                self.invoke_ns.append(t)
            args = r.get('args') if isinstance(r.get('args'), dict) else {}
            row = args.get(EXPECT_ROW_FIELD)
            if not (isinstance(row, str) and row):
                self.invokes_without_row += 1
                if self.without_row_example is None:
                    self.without_row_example = '%s %s seq %s' % (verb, r.get('volume', ''), r.get('seq'))
        if kind == 'complete' and r.get('op') and module not in RUNNER_MODULES:
            code = res.get('code')
            if code == FULL_CODE and isinstance(t, int) and (self.first_full is None or t < self.first_full[0]):
                self.first_full = (t, r.get('seq'))
            if r.get('outcome') != 'ok':
                self.not_ok.append((t if isinstance(t, int) else None, isinstance(code, str) and bool(code),
                                    r.get('seq'), verb, r.get('outcome')))


def read(path):
    rd = Reading()
    with open_history(path) as fh:
        for n, line in enumerate(fh, 1):
            if not line.strip():
                continue
            try:
                r = json.loads(line)
                if not isinstance(r, dict):
                    raise ValueError('not an object')
            except ValueError as e:
                rd.parse_error = 'line %d does not parse (%s)' % (n, e)
                return rd
            rd.feed(r)
    return rd


def gaps(points, lo, hi, limit):
    """The gaps above limit over the sorted seconds in [lo, hi], lo and hi
    bounding them: [(from, to)], and the largest gap (from, to)."""
    pts = [lo] + sorted(p for p in points if lo <= p <= hi) + [hi]
    big, over = (lo, lo), []
    for a, b in zip(pts, pts[1:]):
        if b - a > big[1] - big[0]:
            big = (a, b)
        if b - a > limit:
            over.append((a, b))
    return over, big


def cond(status, **kw):
    return dict(kw, status=status)


def judge_v1(rd, window, limit, reasons):
    f = []
    out = cond('met')
    if rd.parse_error:
        f.append('the history cannot be read whole: %s' % rd.parse_error)
    if rd.first is None:
        f.append('the history holds no record on its clock')
        out.update(findings=f, status='not met')
        return out
    start = rd.start
    if start is None:
        start = rd.first
        f.append('no start record (%s): the window starts at the history\'s first record' % ' or '.join(START_VERBS))
    end = start + window
    rel = lambda s: hours(s - start)  # noqa: E731
    over, big = gaps(rd.seconds, start, end, limit)
    out.update(window_seconds=window, gap_limit_seconds=limit, max_gap_seconds=big[1] - big[0],
               max_gap_at=[rel(big[0]), rel(big[1])])
    last = max(p for p in rd.seconds if p <= end) if any(p <= end for p in rd.seconds) else start
    for a, b in over:
        if b == end and a == last:
            f.append('window not covered: the history\'s last observation is at %s of the %s window (%d s before its end, above the %d s limit)'
                     % (rel(a), hours(window), b - a, limit))
        else:
            f.append('observation gap of %d s (above the %d s limit) in the history, from %s to %s' % (b - a, limit, rel(a), rel(b)))
    series = {}
    for k in sorted(x for x in rd.series if x is not None):
        if k in NOT_AN_OBSERVATION_KINDS:
            continue
        o, bg = gaps(rd.series[k], start, end, limit)
        series[k] = {'max_gap_seconds': bg[1] - bg[0], 'max_gap_at': [rel(bg[0]), rel(bg[1])], 'gaps_over_limit': len(o)}
        for a, b in o[:MAX_LISTED]:
            f.append('sampler series %s: observation gap of %d s (above the %d s limit) from %s to %s' % (k, b - a, limit, rel(a), rel(b)))
        if len(o) > MAX_LISTED:
            f.append('sampler series %s: %d more gaps above the limit' % (k, len(o) - MAX_LISTED))
    out['series'] = series
    acts = {}
    for name, verb, field, planned, _ in ACTIVITIES:
        got = rd.ends.get(verb)
        if got is None:
            f.append('%s: no end record (%s): the window\'s coverage by it is not shown' % (name, verb))
            acts[name] = None
            continue
        sec, r = got
        why = (r.get('result') or {}).get(field)
        acts[name] = {'end_at': rel(sec), field: why, 'seq': r.get('seq')}
        if sec < end - limit:
            f.append('window not covered by the %s: it ended at %s of the %s window (%s "%s", seq %s)'
                     % (name, rel(sec), hours(window), field, why, r.get('seq')))
    out['activities'] = acts
    if not rd.ended and not rd.parse_error:
        f.append('the history has no end record: not closed')
    out['findings'] = f
    if f and not (len(f) == 1 and f[0].startswith('no start record')):
        out['status'] = 'not met'
    elif f:
        out['notes'] = f
        out['findings'] = []
    for x in out['findings']:
        reasons.append('V1: ' + x)
    return out


def judge_v2(rd, reasons):
    out = cond('met', product_invokes=rd.invokes, without_expect_row=rd.invokes_without_row, field=EXPECT_ROW_FIELD)
    if rd.invokes_without_row:
        out['status'] = 'unverified'
        out['findings'] = ['%d of %d product operations carry no expectation row (args.%s; the first: %s): the expectation '
                           'table is not built, so an outside-class answer cannot be told a product FAIL or an INVALID generator'
                           % (rd.invokes_without_row, rd.invokes, EXPECT_ROW_FIELD, rd.without_row_example)]
        reasons.append('V2: ' + out['findings'][0])
    return out


def judge_v3(rd, reasons):
    f, shown = [], True
    p = rd.preflight
    if p is None:
        shown = False
        f.append('no %s record: the run\'s budgets are not shown declared and checked' % PREFLIGHT_VERB)
    elif (p.get('result') or {}).get('refused'):
        bad = [x.get('resource') for x in (p['result'].get('resources') or []) if isinstance(x, dict) and not x.get('ok')]
        f.append('the capacity preflight refused the run (seq %s): %s' % (p.get('seq'), ', '.join(map(str, bad)) or 'refused'))
    stops = []
    budgets = {verb: (name, field, b) for name, verb, field, _, b in ACTIVITIES}
    for r in rd.gen_stops:
        why = (r.get('result') or {}).get(GEN_STOP_FIELD)
        b = budgets['gen_coverage'][2]
        if why in b:
            stops.append('typed stop: the generator stopped "%s" after operation %s (gen_stop seq %s): the run reached its budget of %s'
                         % (why, (r.get('result') or {}).get('after_op'), r.get('seq'), b[why]))
    for verb, (name, field, b) in budgets.items():
        got = rd.ends.get(verb)
        if got is None:
            continue
        why = (got[1].get('result') or {}).get(field)
        if why in b and not (verb == 'gen_coverage' and stops):
            stops.append('typed stop: the %s ended with %s "%s" (%s seq %s): the run reached its budget of %s'
                         % (name, field, why, verb, got[1].get('seq'), b[why]))
    f += stops
    ft = judge_full(rd)
    late = ft['status'] == 'not met'
    if late:
        f.append(ft.pop('finding'))
    out = cond('met' if not f else ('not met' if (stops or late or p is not None) else 'not shown'), findings=f,
               full_tolerance=ft)
    for x in f:
        reasons.append('V3: ' + x)
    return out


def judge_full(rd):
    """The store full no longer than the filer tolerates: the first
    remote_full answer, then the store-capacity stop within
    FULL_TOLERANCE_S. Sets rd.exclude_after (V5) from the first one."""
    if rd.first_full is None:
        return {'status': 'not exercised', 'code': FULL_CODE, 'tolerance_seconds': FULL_TOLERANCE_S}
    t0, seq0 = rd.first_full
    deadline = t0 + FULL_TOLERANCE_S * S
    rd.exclude_after = deadline
    out = {'status': 'met', 'code': FULL_CODE, 'tolerance_seconds': FULL_TOLERANCE_S, 'first_full_seq': seq0}
    stop = rd.store_stop
    if stop is not None:
        out.update(stop_seq=stop[1], stop_verb=stop[2], stop_after_full_seconds=round((stop[0] - t0) / S, 3))
    after = [x for x in rd.invoke_ns if x > deadline]
    if (stop is None or stop[0] > deadline) and after:
        out['status'] = 'not met'
        out['invokes_after_tolerance'] = len(after)
        out['finding'] = ('store full longer than the filer can tolerate: the first %s answer (seq %s), then %s; %d product '
                          'operations invoked more than %d s after it (the filer\'s metadata path stalls once the store is '
                          'full: what it answers then is the environment, not the product)'
                          % (FULL_CODE, seq0,
                             'no store-capacity stop' if stop is None else 'the store-capacity stop %d s later (%s seq %s)'
                             % ((stop[0] - t0) // S, stop[2], stop[1]),
                             len(after), FULL_TOLERANCE_S))
    return out


def read_rc(path):
    try:
        with open(path, encoding='utf-8') as fh:
            txt = fh.read().strip()
    except OSError as e:
        return None, 'no exit status (%s)' % (e.strerror or e)
    try:
        return int(txt.split()[0]), ''
    except (ValueError, IndexError):
        return None, 'its content %r is not an exit status' % txt[:40]


def judge_v4(start_rcs, teardown_rcs, reasons):
    f, missing, failed = [], False, False
    steps = {}
    for role, files in (('start', start_rcs), ('teardown', teardown_rcs)):
        if not files:
            missing = True
            f.append('no %s step status declared: the run\'s %s is not shown clean' % (role, 'start' if role == 'start' else 'teardown'))
        for p in files:
            rc, why = read_rc(p)
            name = p.replace('\\', '/').rsplit('/', 1)[-1]
            steps[name] = rc
            if rc is None:
                missing = True
                f.append('%s step %s: %s' % (role, name, why))
            elif rc != 0:
                failed = True
                f.append('%s step %s exited %d: %s' % (role, name, rc,
                         'a leftover of an earlier run, or the start refused' if role == 'start'
                         else 'what the run owns was not cleared (the next run is INVALID until it is cleaned)'))
    status = 'not met' if failed else ('not shown' if missing else 'met')
    for x in f:
        reasons.append('V4: ' + x)
    return cond(status, findings=f, steps=steps)


def judge_v5(rd, share, reasons):
    terminal = rd.restarts + rd.completions_not_ok
    untyped = rd.restarts_untyped + len(rd.completions_untyped)
    got = untyped / terminal if terminal else 0.0
    if rd.restarts == 0:
        lfa = 'not exercised'
    elif rd.restarts_untyped:
        lfa = 'UNKNOWN'
    else:
        lfa = 'typed'
    out = cond('met', terminal=terminal, untyped=untyped, share=round(got, 6), declared_share=share,
               unit_restarts=rd.restarts, unit_restarts_untyped=rd.restarts_untyped,
               completions_not_ok=rd.completions_not_ok, completions_untyped=len(rd.completions_untyped),
               excluded_after_full=len(rd.not_ok) - len(rd.counted),
               lease_fence_attribution=lfa)
    f = []
    if got > share:
        out['status'] = 'not met'
        ex = ', '.join('%s %s seq %s' % (v, o, s) for s, v, o in rd.completions_untyped[:5])
        f.append('%d of %d terminal states untyped (share %.4f, above the declared %g): %d unit_restart records with no %s, '
                 '%d operations completed not ok with no code%s'
                 % (untyped, terminal, got, share, rd.restarts_untyped, EXIT_REASON_FIELD, len(rd.completions_untyped),
                    (' (the first: %s)' % ex) if ex else ''))
    if lfa == 'UNKNOWN':
        out['lease_fence_why'] = ('UNKNOWN by rule: %d of %d holder exits carry no last-exit reason (unit_restart.%s), '
                                  'so none is attributed to a lease fence' % (rd.restarts_untyped, rd.restarts, EXIT_REASON_FIELD))
    out['findings'] = f
    for x in f:
        reasons.append('V5: ' + x)
    return out


def judge_checkers(checks, names, reasons):
    try:
        with open(checks, encoding='utf-8') as fh:
            got = json.load(fh)
        if not isinstance(got, dict):
            raise ValueError('not an object')
    except (OSError, ValueError) as e:
        got, err = {}, str(e)
    else:
        err = ''
    table, fails, unknowns, findings = {}, [], [], []
    for n in names:
        v = got.get(n)
        if not isinstance(v, dict):
            table[n] = 'UNKNOWN'
            unknowns.append(n)
            reasons.append('%s UNKNOWN: no verdict in the checkers\' output%s' % (n, (' (%s)' % err) if err else ''))
            continue
        verdict = v.get('verdict')
        fl = [str(x) for x in (v.get('findings') or [])]
        kinds = v.get('kinds') or []
        if v.get('blocked'):
            table[n] = 'UNKNOWN'
            unknowns.append(n)
            reasons.append('%s UNKNOWN: blocked (%s), its own verdict %s' % (n, v['blocked'], verdict))
        elif verdict == 'PASS':
            table[n] = 'PASS'
        elif verdict == 'FAIL' and v.get('fail_kind') == 'coverage':
            table[n] = 'UNKNOWN'
            unknowns.append(n)
            reasons.append('%s UNKNOWN: FAIL on coverage only, no rule violation shown: %s' % (n, '; '.join(fl[:3])))
        elif verdict == 'FAIL':
            table[n] = 'FAIL'
            fails.append(n)
            viol = [x for i, x in enumerate(fl) if i >= len(kinds) or kinds[i] == 'violation']
            for x in viol[:MAX_LISTED]:
                findings.append('%s: %s' % (n, x))
            if len(viol) > MAX_LISTED:
                findings.append('%s: %d more violations' % (n, len(viol) - MAX_LISTED))
            reasons.append('%s FAIL: %d violation(s): %s' % (n, len(viol), '; '.join(viol[:3])))
        else:
            table[n] = 'UNKNOWN'
            unknowns.append(n)
            reasons.append('%s UNKNOWN: %s' % (n, '; '.join(fl[:3]) or 'verdict %r' % verdict))
    return table, fails, unknowns, findings


def judge(history, checks, checkers, window_s, gap_limit_s, untyped_share, start_rcs=(), teardown_rcs=()):
    reasons = []
    rd = read(history)
    conds = {'V1': judge_v1(rd, int(window_s), int(gap_limit_s), reasons)}
    if rd.parse_error:
        for c in ('V2', 'V3', 'V5'):
            conds[c] = cond('not judged', findings=['the history cannot be read whole'])
    else:
        conds['V2'] = judge_v2(rd, reasons)
        conds['V3'] = judge_v3(rd, reasons)
        conds['V5'] = judge_v5(rd, float(untyped_share), reasons)
    conds['V4'] = judge_v4(list(start_rcs), list(teardown_rcs), reasons)
    for c, v in conds.items():
        v['class_if_not_met'] = CLASS_OF[c]
    table, fails, unknowns, findings = judge_checkers(checks, [c for c in checkers if c], reasons)
    bad = lambda c: conds[c]['status'] in ('not met', 'not shown')  # noqa: E731
    v2_unverified = conds['V2']['status'] == 'unverified'
    safety = [c for c in fails if c in SAFETY_CHECKERS]
    invalid = ['%s %s' % (c, conds[c]['status']) for c in ('V3', 'V4') if bad(c)]
    if safety:
        verdict = 'FAIL'
        if invalid:
            reasons.insert(0, 'FAIL: safety checker %s violated, not excused by the run\'s invalid conditions (%s; their reasons '
                              'below): rerun clean, and triage the violation as a product result'
                              % (', '.join(safety), ', '.join(invalid)))
        if v2_unverified:
            reasons.insert(0, 'FAIL (expectation source unverified): %s violated, and V2 is unverified: no expectation row is '
                              'recorded, so a violation that rests on a generated expectation cannot be told a product FAIL from '
                              'an INVALID generator' % ', '.join(fails))
    elif invalid:
        verdict = 'INVALID'
    elif fails:
        verdict = 'FAIL'
        if v2_unverified:
            reasons.insert(0, 'FAIL (expectation source unverified): %s violated, and V2 is unverified: no expectation row is '
                              'recorded, so a violation that rests on a generated expectation cannot be told a product FAIL from '
                              'an INVALID generator' % ', '.join(fails))
    elif v2_unverified:
        verdict = 'INVALID'
        reasons.insert(0, 'INVALID: V2 not met: a run is never PASS without its expectations from rule rows')
    elif bad('V1') or bad('V5') or conds['V2']['status'] == 'not judged' or unknowns:
        verdict = 'UNKNOWN'
    else:
        verdict = 'PASS'
    return {'verdict': verdict, 'reasons': reasons, 'conditions': conds, 'checkers': table,
            'product_findings': findings,
            'inputs': {'history': history, 'checks': checks, 'checkers': list(checkers), 'window_seconds': window_s,
                       'gap_limit_seconds': gap_limit_s, 'untyped_share': untyped_share,
                       'start_rcs': list(start_rcs), 'teardown_rcs': list(teardown_rcs)}}


def main(argv):
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    p.add_argument('history')
    p.add_argument('--checks', required=True, help="history_check.py's --json output")
    p.add_argument('--checkers', required=True, help='the scenario\'s deciding checkers, comma-separated')
    p.add_argument('--window', type=float, required=True, help='the declared window, seconds')
    p.add_argument('--gap-limit', type=float, required=True, help='the largest observation gap allowed, seconds')
    p.add_argument('--untyped-share', type=float, required=True, help='the largest share of untyped terminal states')
    p.add_argument('--start-rc', action='append', default=[], help='an owned start step\'s exit status file (repeatable)')
    p.add_argument('--teardown-rc', action='append', default=[], help='an owned teardown step\'s exit status file (repeatable)')
    p.add_argument('--json')
    a = p.parse_args(argv)
    v = judge(a.history, a.checks, [c.strip() for c in a.checkers.split(',')], a.window, a.gap_limit, a.untyped_share,
              a.start_rc, a.teardown_rc)
    text = json.dumps(v, indent=1, sort_keys=True)
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as fh:
            fh.write(text + '\n')
    print('soak verdict: %s' % v['verdict'])
    for r in v['reasons']:
        print('  ' + r)
    if v['verdict'] != 'PASS':
        print('soak verdict %s: %s' % (v['verdict'], '; '.join(v['reasons'][:3])), file=sys.stderr)
    return 0 if v['verdict'] == 'PASS' else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
