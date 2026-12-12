"""The overload judge: one load step (baseline, 1x or 2x) of an overload cell,
judged from the run's history alone.

python3 -I overload_judge.py HISTORY.jsonl --step 2x --budgets BUDGETS.json
    [--baseline-history H] [--recovery-from VERB] [--product DIR]
    [--cell snapshot|capacity|failover|renewal] [--renewals RECORDS.jsonl] [--holder-logs DIR]

The cell (default snapshot, the L-8 snapshot storm) names what L4's second
half reads: snapshot, the delete intent (below); capacity (the L-7 capacity
storm, recovery measured from the store add: --recovery-from store_add),
each volume's next cut, and the U5 line; failover (the L-6 failover storm,
recovery measured from the heal: --recovery-from fault_restore), the cut
volumes' probes, with the CUT and FENCE lines.

Every line answers PASS, FAIL or UNKNOWN; UNKNOWN is never a PASS. The
failover and renewal cells' L3 may also answer KNOWN_ISSUE: it failed only on
the pre-declared known issue (below), never a PASS. (The renewal cell counts
it in the renewer's records: an untyped refusal, gRPC FailedPrecondition with
no WorkspaceLeaseRefusal kind, whose text is exactly REGRANT_BUSY.) The step is FAIL when a line
FAILs, else UNKNOWN when a line is UNKNOWN, else KNOWN_ISSUE when a line is
(with the summary "L3 failed only on the declared known issue"), else PASS.
The result is one JSON object on stdout. Exit codes: 0 PASS, 1 FAIL,
3 UNKNOWN, 4 KNOWN_ISSUE, 2 a bad invocation (a budget missing, an unknown
step).

  L1  no unsafe state, judged on the probe series only (the load traffic
      is judged by L2 and L3): the history checkers' own C0, C1, DUR and VF
      on the history without the load's operations. The probes write LBAs
      of their own, one writer per LBA, never written by the load; a load
      write naming a probe LBA or no readable LBA, or a probe LBA with two
      writers, leaves L1 UNKNOWN. The scenario settles every unknown by a
      typed read after each step and verifies each volume, with placement
      observations at the step ends; an unknown left unsettled is UNKNOWN,
      never PASS. A violation FAIL there is FAIL; a coverage FAIL (not
      exercised) or UNKNOWN is UNKNOWN, with one exception: DUR's "not
      exercised" (a coverage FAIL that judged nothing) is N/A, listed under
      not_applicable, when the step's start record declares crash "none"
      and no kill is invoked in the step's window; with a kill there, a
      declared crash, or no declaration, it is UNKNOWN as above.
  L2  no crash, inside the step: no process exit without a declared kill (an
      exit record whose process's latest event before it is a kill that
      reaches it; a launch in between makes the exit undeclared); no
      relaunch loop (more than RELAUNCH_MAX unit relaunches of one process);
      holder RSS, RSS growth and host memory inside the scenario's budget
      lines (storm_check.py's RSS, RSS-GROWTH and HOST-MEM, called on the
      step's samples), and holder descriptors at most fds_max. RSS-GROWTH
      applies only to a step spanning at least RSS_SLOPE_MIN_SPAN_H (the
      soak's warm-up plus its minimum judged span, history_check.py RG):
      below it the slope is printed as not applicable, never a FAIL or an
      UNKNOWN (a per-hour trend measured on a short window answers a
      question the budget does not ask; accumulation is the soak's). An exit with
      the start probe's timeout status after a declared restart is UNKNOWN:
      the store-full cell's start rule judges it, not this line.
  L3  four answers: every completion of a product operation invoked in the
      step is ok, or carries a typed code: result.code, a code the outcomes
      table holds for the operation's verb (or for any verb), whatever its
      class. No code (a timeout, a transport failure, an invocation never
      completed) or a code the table does not hold is a FAIL. A code whose
      row the table marks no_emitter is typed (it names the resource), and
      is also listed under outcomes_row_contradicted (row, verb, code, seq):
      the observation proves the table's reading wrong, and the row is read
      again before the next gate run. At the 2x step only, per
      operation kind (the verb), the p99 latency of its ok completions is at
      most LATENCY_RATIO x the baseline step's p99 of the same kind; a kind
      with fewer than MIN_BASELINE ok completions in the baseline is
      UNKNOWN (no p99 to compare to). L3 r1 uses the declared device io
      duration and excludes missing measurements (over 5% in either step
      is UNKNOWN). Other operations use elapsed wall time. Harness time
      and recorded io_wait are reported separately. A verb in RATIO_EXEMPT is not bound
      by the ratio (snapshot_delete: an ok answer can include the holder's
      own 30 s resume of the operation); snapshot create has no in-product
      retry and stays bound.
  L4  recovery: from the anchor (the step's stop record, or with
      --recovery-from VERB the first ok completion of VERB in the step), the
      probe series answers ok on every volume within RECOVERY_S: for each
      volume and probe kind, a probe completes ok by then and every later
      probe of that kind invoked by then answers ok. A probe gap inside that
      window leaves the volume UNKNOWN. No intent left: each volume's first
      snapshot delete after the anchor answers ok, or busy answers (codes
      BUSY_CODES) clear with an ok of the same delete (the same snapshot
      name, re-issued) within BUSY_BUDGET busy answers; a busy answer not
      re-issued, or another answer, is UNKNOWN; a spent
      budget is UNKNOWN (no record shows how many cleaning passes ran);
      no delete after the anchor is UNKNOWN; a typed stuck-intent answer
      (STUCK_CODES) is a FAIL.
  observations.busy  (not a line: it moves no verdict) the storm's
      REFUSALS measure on the history's typed codes. No product rule bounds
      a busy run: the pending list clears when it drains (CAP C7, one list
      slot per HEAD), so no budget can judge one. Per volume and verb
      (SNAPSHOT_VERBS: the pending slot refuses deletes and nothing shows it
      refuses creates, so an ok create never ends a busy delete run), the
      operations in invoke order over the whole history; a busy run starts
      at the invoke of an answer with a code in BUSY_CODES and lasts to the
      completion of the first later answered operation of that volume and
      verb with another outcome: the clear is observed at the answer that
      ends the run. Only runs that start in the step count. Each volume and
      verb's longest run is recorded, and a run no later answer ends is
      recorded as not shown to clear.
  L4 (capacity cell)  besides the intent check (run only when the step holds
      a snapshot delete; else noted not applicable): each volume's load cuts (verb
      cut, not probes) invoked after the anchor: one answers ok within
      RECOVERY_S of the anchor (a cut answering remote_full before it is
      allowed: the capacity can take a moment to show), else FAIL; no cut
      of the volume invoked within RECOVERY_S of the anchor is UNKNOWN.
  U5 (capacity cell)  the fill, the hold and the recovery finish within
      U5_WINDOW_S of the first full answer (the first cut answering
      remote_full, or the first store sample with no writable volume, at
      or after the step's start): L4's window ending later is UNKNOWN
      (environment: U5), not FAIL; no full answer in the step is UNKNOWN
      (the store did not fill: the cell did not run). A first full answer
      within one resource sample interval of the step's start with no ok
      load write or cut (not a probe) completed before it is UNKNOWN: the
      step did not start from a non-full store (an earlier step's load
      refilled it), so it proves nothing about filling.
  Room at start (capacity cell, rated steps)  the step's first store
      sample at or after its start record proves its room: writable 0 (the
      product's layout) and free 0 is "step started on a full store" (an
      earlier step's load refilled it, or a room add failed); no store
      sample before the step's first full answer (a cut answering
      remote_full) and its first store_add invoke is "room at start not
      proven". Either makes the
      fill-dependent lines UNKNOWN: U5, and L4's cut recovery (its probe
      half is still judged). Each rated step prints its room at start
      (writable, free, max) in U5 and in the verdict's room_at_start, so
      steps are compared on recorded room, never on assumed room.
  L2 (capacity cell)  a holder exit with the start probe's timeout status
      (exit 75) in the step, not after a declared kill or restart, is split
      by the build and by whether the holder had served since its launch
      (its latest attach, restart or unit relaunch before the exit; the
      history's start when none): served is a healthy look answering
      healthy true, or an ok answer of a product operation of its volume,
      after the launch and before the exit. Before the holder start fix P1
      is in the build (the run header's product_contains does not name
      P1_MERGE_COMMIT, or no merge commit is known yet), UNKNOWN naming P1.
      With P1 in: a holder that served and then exited is a FAIL (the
      store-full rows allow a typed refusal on the write path, not an
      exit); one that never served is the START line's, not L2's. Exits 75
      are left out of the relaunch loop count (the START line judges a
      start loop).
  START (capacity cell)  the X5 judge's start rule (x5_judge.py record 4:
      exit 75 whatever the reason; the shipped unit's start limit, the
      watch counted from the last start), on each volume whose holder
      exited 75 at start with P1 in, from that start. PASS when no start is
      judged.
  VERSION (capacity cell)  the weed_version record's version (the store's
      `weed version`, read by the run) is its declared version; another
      version, or no record, is UNKNOWN (environment: version): the store's
      timings (U5, a put refused after the add) were measured on named
      versions.
  The capacity cell's baseline step gets L1, L2, L3, START, VERSION and
  COVERAGE; L4 and U5 do not apply (no fill, no add) and are printed under
  not_applicable.
  COVERAGE  a probe gap (per volume and kind) or a resource sample gap above
      GAP_FACTOR x its every, from the step's start to the end of L4's
      window, is UNKNOWN.
  The failover cell (L-6): one net cut (fault_key CUT_KEY) per cut step of a
  group of host 0's holders, healed after the hold. Its record names the
  cut set (args.cut_set, space separated) and the relay ports the cut's and
  the heal's probes prove (args.probe_ports, comma separated): one at 1x
  (group A), two at 2x (groups A and B); the other volumes are bystanders.
  CUT (failover)  the step's one cut is proven: completed ok and its probe
      field (m0-own.sh cut: the bare answer for one port, PORT:answer for
      each of a list) answers timeout for every relay port, CUT_RELAYS[step]
      of them; then one heal of the same ports, completed ok, each probe
      open or refused (a port declared twice, or a probe field naming a
      port twice, an entry not PORT:answer or a port not declared, is
      UNKNOWN: no relay proven by it); and the cut held at least HOLD_MIN_S (the lease 30 s
      plus the skew 20 s: every re-grant barrier has passed at the heal).
      Anything missing is UNKNOWN. At the baseline: no cut or heal in the
      step (one there is UNKNOWN: the latencies are no no-cut reference).
  FENCE (failover)  NH's V1 on the step's cut set (NH itself takes every
      volume named on host 0 as cut, and at 1x group B is not): a read or
      write of a cut volume invoked later than the cut proven + net_cut
      serving_bound_seconds (checks.json) and before the heal is invoked,
      answered ok, is a FAIL; a cut volume with no probe write invoked past
      its fence inside the cut is UNKNOWN (the fence not exercised). Answers
      between the cut and the fence are counted, never judged here (C0/C1
      judge them in L1).
  L2 (failover cell)  a cut volume's unit relaunch after the cut, after exit
      LEASE_EXPIRED_EXIT, is its one declared relaunch; a second one in the
      step, or another exit status, is a FAIL; any other exit (a bystander's,
      a cut volume's before the cut, a holder_exit) needs a declared kill.
  L3 (failover cell)  a cut volume's operations from the cut's invocation
      until its first ok answer after the heal (at most RECOVERY_S after
      it) are FENCE's and L4's, not L3's (a fenced or restarting holder's
      answer carries no code); the rest as above, the latency bound too.
      One known issue of v1.1.3 is counted, not FAILed: an untyped answer
      (no code) whose result.detail is exactly REGRANT_BUSY (string
      equality: no prefix, suffix or substring match; no window), the
      error of the workspace lease re-grant when the authority writer is
      held (seaweed-block core/authority/workspace_lease_view.go:376-382
      at d0504edd4, regrantWorkspaceLease: a TryLock miss;
      INV-WS-RENEW-NONBLOCKING-001; OWNER 144: the v1.1.3 known issue,
      answered typed BUSY by the v1.1.4 typed-BUSY item). It is reported under
      known_issues.regrant_writer_busy (count and seqs, every step of the
      cell, the baseline included). With a count above 0 L3 is never PASS:
      KNOWN_ISSUE when nothing else fails it; any other untyped answer
      still FAILs L3, and a FAIL or UNKNOWN wins over KNOWN_ISSUE.
      result.detail is the one field of a completion that carries an
      answer's text (the decoded command's own detail); the re-grant error reaches the holder as its renewal
      RPC's status, so the count is 0 unless a product answer relays
      that text verbatim.
  observations.regrant_writer_busy_log (failover cell; an observation, never
      an input to a verdict)  {step: {volume: count}} of the holder log lines
      CONTAINING REGRANT_BUSY (a log scrape, not an answer match). The holder
      logs a failed renewal as "workspace lease: renewal failed after D
      volume=V epoch=E (...): ERR" (seaweed-block core/host/volume/
      workspace_lease.go:288-289 at origin/main), ERR the renewal RPC's
      status, "rpc error: code = FailedPrecondition desc = " + the text
      (core/host/master/workspace_service.go workspaceError). The logs are
      --holder-logs DIR (the scenario's WORK/vol): one file per launch,
      SERVER.NS.log (packs/v3block/ops.go:697, the attach action's log), a
      file's volume the one whose attach names that server (args.server).
      Each line starts with Go's default log stamp, the holder host's local
      wall clock to the second; the judge runs on that host and reads it in
      its local zone. The history's clock is mono_ns; a record carrying
      from_wall_ns (the runner's wall clock, taken with from_mono_ns or, on a
      resource sample, at mono_ns) maps one to the other (the median offset
      of all such records): this assumes the runner's and the holder host's
      wall clocks agree. A line stamped T (its moment in [T, T+1 s)) counts in
      the step when that second meets the step's window. A volume with no
      log file, an unreadable one, or a line with the text but no parseable
      stamp, and every volume with no DIR, an unlistable one or no wall
      anchor, is "not_collected" (coverage, with the reason), never a 0.
  L4 (failover cell)  from the ok completion of the heal CUT validates
      (the first fault_restore of the cut's key after it; never another
      fault's restore, whatever --recovery-from names), the probes of the
      cut volumes only; the intent check only with a delete in the step.
      The same heal ends L3's exemption.
  observations.heal_to_serve (failover cell; not a line: it moves no
      verdict)  per cut volume, the seconds from the heal's ok completion
      to its first ok answer after it, and that answer's seq.
  The failover cell's baseline step gets L1, L2, L3, CUT and COVERAGE; L4
  and FENCE do not apply (no cut) and are printed under not_applicable.

The judge's numbers are constants of the rule, not parameters: no run can
loosen them. The budgets (BUDGET_KEYS) are the scenario's.

Records the judge reads (observe records unless named):
  load_step        {step: baseline | 1x | 2x, edge: start | stop, crash}: one
                   start and one stop per step; the step is the invocations
                   in between; the start's optional crash is "none" or the
                   declared kill ("kill <process>...") (v3_load_step)
  probe_series     {every_seconds, volumes: [names]}: the probe series'
                   declaration, written before its first probe; a probe is
                   an invoke and complete of verb write or read whose
                   invoke args carry "probe": true, of its volume
                   (v3_probe_series)
  unit_restart     {volume, exit_status, exit_ts, exit_ts_u, ...}: the unit
                   relaunched a holder that exited by itself (an exit and a
                   relaunch); a cut volume's is the cut's when exit_ts (the
                   exit, on the history's clock, within exit_ts_u) falls
                   after the cut's invocation and by the heal (failover
                   L2); no usable exit_ts or exit_ts_u, an exit window
                   [exit_ts - u, exit_ts + u] holding the invocation or the
                   heal, or an exit later than its observation is UNKNOWN
  holder_exit      {volume, exit_status, ...}: a holder's exit (an exit)
  kill (invoke)    a declared kill; its reach is the product's kill_scope
  attach / restart (invoke, completed ok): a launch of the volume's holder
  resource_sampling_start {interval_seconds}: the samples' every
  resource_sample  kind holder {tick, holder, pid, rss_bytes, fds, state,
                   unread}; kind host {tick, mem_total, mem_available}
                   (v3_sample_resources)
  snapshot_delete (invoke and complete): the intent check, by result.code
  healthy          {healthy: bool, ...}: a look at every holder (capacity L2)
  run_header       {product_contains: [commit ids]}: the merge commits the
                   build of record contains (capacity L2), written by the
                   L-7 scenario's build probe (git merge-base --is-ancestor
                   against the build's commit, its binaries' clean vcs
                   stamp); [] verified none in, the field absent not probed.
                   Exactly one run header carries it, with product_go_env
                   PRODUCT_GO_ENV (the pinned Go configuration) beside it.
  weed_version     {declared, version, output}: the store's version
                   (capacity VERSION)
  fault_apply / fault_restore (invoke and complete) of fault_key CUT_KEY:
                   the cut and the heal (failover CUT, FENCE, L2-L4), args
                   cut_set and probe_ports, result.probe

Standard library only; run with python3 -I.
"""
import argparse
import time
import importlib.util
import json
import os
import re
import sys

PASS, FAIL, UNKNOWN = 'PASS', 'FAIL', 'UNKNOWN'
# A line that failed only on a pre-declared known issue (the failover cell's
# L3, OWNER 144): never PASS; below FAIL and UNKNOWN in a step's verdict.
KNOWN_ISSUE = 'KNOWN_ISSUE'
KNOWN_ISSUE_SUMMARY = 'L3 failed only on the declared known issue'
LINES = ('L1', 'L2', 'L3', 'L4', 'COVERAGE')
STEPS = ('baseline', '1x', '2x')
CELLS = ('snapshot', 'capacity', 'failover', 'renewal')
# The renewal cell (L-3): the step's renewer records (v3renew), one file per
# step, judged beside the history (renewals are never history records: an
# invocation is recorded before its command, and the renewer runs on another
# host, so its records are its own, read as they were written).
RENEW_VERB = 'renew'
# Typed renewal refusals no synthetic holder should see (nobody moves,
# deletes or revokes them, and they renew from their registered host): typed,
# so L3 passes them, but each means the load broke something; printed by
# kind in the line, beside the R1 lapse that follows it.
UNEXPECTED_ON_SYNTHETIC = ('lease_moved', 'lease_deleted', 'lease_identity', 'lease_final')
RECONNECT_S = 2.4   # #13497 para 1: the link reconnects up to about 2.4 s after blockmaster serves again
X7_FLOOR_S = 4.6    # GATE-PLAN r3 amendment r3.2: the slow-renewal floor (renewals at the 2 s timeout)
U5_WINDOW_S = 900            # the capacity cell's window after the first full answer
FULL_CODE = 'remote_full'    # a cut's typed answer when the store has no writable volume
# The holder start fix P1: product PR 13542's merge commit (seaweedfs/
# seaweedfs). A build contains it when the run header's product_contains
# names it (written on the box from the built checkout).
P1_MERGE_COMMIT = '3fe7854066236441f5c720d9922743585a5a172d'
# The Go configuration of a build of record (the serving master's build pin):
# no inherited GOFLAGS (an -overlay leaves a clean vcs stamp on code the tree
# does not hold), no go env file, no workspace. P1 is read in only from a
# header recording it beside product_contains.
PRODUCT_GO_ENV = 'GOFLAGS= GOENV=off GOWORK=off'
BASELINE_STEP = 'baseline'
LATENCY_STEP = '2x'          # the latency bound applies at 2x only
LATENCY_RATIO = 10           # 2x p99 at most 10 x the baseline p99, per kind
MIN_BASELINE = 100           # baseline ok completions of a kind needed for its p99
NO_CRASH = 'none'            # a step's declaration that it has no crash (load_step start crash)
RELAUNCH_MAX = 3             # more relaunches of one process in the step is a loop
RECOVERY_S = 60              # the probe series answers ok within this, s
BUSY_BUDGET = 3              # the runner's retry budget: busy answers of one delete
BUSY_CODES = ('layout_busy', 'queue_full')
STUCK_CODES = ('delete_intent_stuck',)   # the product's typed stuck intent, when it lands
SNAPSHOT_VERBS = ('snapshot', 'snapshot_delete')   # the operations a volume's pending slot blocks
GAP_FACTOR = 2               # a gap above GAP_FACTOR x every is UNKNOWN
PROBE_VERBS = ('write', 'read')
SEQ_REF = re.compile(r'\bseqs? (\d+)')   # a view seq a safety finding names
LOAD_VERBS = ('write', 'read', 'cut', 'snapshot', 'snapshot_delete')   # the load producers' operations
# Verbs whose ok latency is not bound by the baseline ratio, with the reason:
# an ok answer that includes a designed in-product wait. Snapshot create has
# no such loop (one attempt per queued job), so it stays bound.
RATIO_EXEMPT = {
    'snapshot_delete': 'on the operation path an ok delete can include the holder\'s own resume of the same '
                       'operation for up to 30 s (seaweed-block core/host/volume/chunk_control.go:1150-1185, '
                       'holderDeleteResume :1213), so its ok p99 under load rises by design',
}
SAFETY_CHECKERS = ('C0', 'C1', 'DUR', 'VF')
EXIT_VERBS = ('unit_restart', 'holder_exit')
RELAUNCH_VERB = 'unit_restart'
LAUNCH_VERBS = ('attach', 'restart')
START_PROBE_TIMEOUT_EXIT = 75   # the holder's exit when its start probe times out
# The failover cell: the cut's fault key; the relays each cut step's cut and
# heal prove (1x group A, 2x groups A and B); a cut holder's exit when its
# lease expired (seaweed-block cmd/blockvolume/process_exit.go), restarted
# 5 s later by its unit (deploy/systemd/sw-blockvolume.service:79); the
# shortest hold whose heal comes after every re-grant barrier: the lease
# (core/authority/authority.go:270 workspaceTTL 30 s) plus the skew bound
# (core/authority/workspace.go:485-489, cmd/blockmaster/main.go:141 20 s).
CUT_KEY = 'net_cut:host0'
CUT_RELAYS = {'1x': 1, '2x': 2}
LEASE_EXPIRED_EXIT = 75
HOLD_MIN_S = 30 + 20
# The v1.1.3 known issue L3 counts in the failover cell (exact text only):
# OWNER 144, untyped in v1.1.3 and a typed BUSY answer from v1.1.4.
REGRANT_BUSY = 'workspace lease: authority writer busy; retry'
REGRANT_BUSY_RULING = ('OWNER 144: the untyped re-grant busy answer is the v1.1.3 known issue; '
                       'the v1.1.4 typed-BUSY item answers it typed (BUSY)')
NON_PRODUCT_MODULES = ('Env', 'Runner')

BUDGET_KEYS = {
    'min_samples': 'samples a resource line needs before it is judged',
    'rss_mib_max': "any holder's RSS, MiB",
    'rss_slope_mib_h_max': "a holder's RSS growth after warm-up, MiB/h",
    'host_mem_pct_max': 'host memory in use, %',
    'fds_max': "any holder's open descriptors",
}

HERE = os.path.dirname(os.path.abspath(__file__))
DEFAULT_PRODUCT = os.path.join(HERE, os.pardir, 'packs', 'v3block', 'product')


def _load(name):
    """A sibling checker module, by file: under python -I no script
    directory is on the path."""
    spec = importlib.util.spec_from_file_location('overload_' + name, os.path.join(HERE, name + '.py'))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


hc = _load('history_check')
sc = _load('storm_check')
x5 = _load('x5_judge')
# RSS-GROWTH (rss_slope_mib_h_max) is a per-hour trend after warm-up, a soak
# budget: it applies only to a step at least as long as the soak's own slope
# check needs (its warm-up plus its minimum judged span).
RSS_SLOPE_MIN_SPAN_H = hc.RG_WARMUP_H + hc.RG_MIN_SPAN_H


def line(verdict_, findings=()):
    return {'verdict': verdict_, 'findings': list(findings)}


def combine(fails, unknowns, notes=()):
    """A line from its FAIL findings and its UNKNOWN findings."""
    if fails:
        return line(FAIL, list(fails) + list(unknowns) + list(notes))
    if unknowns:
        return line(UNKNOWN, list(unknowns) + list(notes))
    return line(PASS, notes)


def merge_line(a, fails, notes):
    """Line a with more FAIL findings and notes (its verdict can only worsen)."""
    return line(worst([a['verdict'], FAIL if fails else PASS]), list(a['findings']) + list(fails) + list(notes))


def worst(verdicts):
    vs = list(verdicts)
    return FAIL if FAIL in vs else UNKNOWN if UNKNOWN in vs else KNOWN_ISSUE if KNOWN_ISSUE in vs else PASS


# --- L1 ----------------------------------------------------------------------

def not_exercised(v):
    """A checker's answer that it judged nothing: a coverage FAIL with judged 0."""
    return v.get('verdict') == 'FAIL' and v.get('fail_kind') == 'coverage' and v.get('judged') == 0


def safety_line(results, na=()):
    """L1 from the history checkers' verdicts: a violation FAIL is FAIL; a
    coverage FAIL or an UNKNOWN is UNKNOWN; all PASS is PASS. A checker in
    na (only DUR, by crash_na) whose answer is "not exercised" does not
    apply: it is listed under not_applicable and neither fails nor leaves
    the line UNKNOWN."""
    fails, unknowns, notes, skipped = [], [], [], []
    for name in SAFETY_CHECKERS:
        v = results.get(name)
        if v is None:
            unknowns.append('%s: no verdict' % name)
            continue
        first = '; '.join(str(f) for f in (v.get('findings') or [])[:3])
        if name in na and not_exercised(v):
            skipped.append(name)
            notes.append('%s N/A: the step declares no crash and no kill is in its window (%s)' % (name, first))
        elif v['verdict'] == 'FAIL' and v.get('fail_kind') != 'coverage':
            fails.append('%s FAIL: %s' % (name, first))
        elif v['verdict'] != 'PASS':
            unknowns.append('%s %s%s: %s' % (name, v['verdict'], ' (coverage)' if v['verdict'] == 'FAIL' else '', first))
    out = combine(fails, unknowns, notes)
    if skipped:
        out['not_applicable'] = skipped
    return out


def run_safety(lines, na=()):
    return safety_line(hc.check(lines), na)


def lbas_of(args):
    """The LBAs a write names: args lba (an integer) or lbas (integers
    separated by spaces or commas); None when neither reads."""
    a = args or {}
    if isinstance(a.get('lba'), int) and not isinstance(a.get('lba'), bool) and a['lba'] >= 0:
        return {a['lba']}
    v = a.get('lbas')
    if isinstance(v, str) and v.strip():
        parts = v.replace(',', ' ').split()
        if all(x.isdigit() for x in parts):
            return {int(x) for x in parts}
    return None


def is_product_invoke(r):
    return (r['kind'] == 'invoke' and (r.get('op') or '').split('.')[0] not in NON_PRODUCT_MODULES
            and r.get('verb') not in hc.RUNNER_VERBS)


def is_probe(r):
    return (r.get('args') or {}).get('probe') is True


def probe_isolation(recs):
    """Why the probe series cannot be judged alone ('' when it can): the
    probes write LBAs of their own, one writer each, never written by the
    load. A load write whose LBAs do not read, or that names a probe LBA,
    or a probe LBA written by two clients, leaves safety unjudged."""
    probe, writers, load = {}, {}, []
    for r in recs:
        if not is_product_invoke(r) or r.get('verb') != 'write':
            continue
        lb = lbas_of(r.get('args'))
        if is_probe(r):
            if lb is None:
                return 'probe write seq %d names no LBA' % r['seq']
            for x in lb:
                probe.setdefault(r['volume'], set()).add(x)
                writers.setdefault((r['volume'], x), set()).add(r.get('client'))
        else:
            if lb is None:
                return 'load write seq %d names no readable LBA, so it cannot be kept off the probe LBAs' % r['seq']
            load.append((r, lb))
    if not probe:
        return 'no probe write in the history'
    for (vol, x), cs in sorted(writers.items()):
        if len(cs) > 1:
            return 'probe LBA %d of %s written by %d clients (%s): not one writer' % (x, vol, len(cs), ', '.join(sorted(map(str, cs))))
    for r, lb in load:
        hit = lb & probe.get(r['volume'], set())
        if hit:
            return 'load write seq %d on probe LBA %s of %s' % (r['seq'], sorted(hit)[0], r['volume'])
    return ''


def probe_history(recs):
    """recs without the load: every load operation (a product operation of a
    verb in LOAD_VERBS that is not a probe: its invoke and its complete) is
    dropped; the volume lifecycle (create, attach, restart, ...), probes,
    observations and the runner's own records stay. The view is renumbered
    from seq 1, each complete's of remapped, as the history checkers read
    a history only numbered that way; each record carries its history seq
    as raw_seq, and L1 prints it beside every view seq a finding names."""
    load = {r['seq'] for r in recs if is_product_invoke(r) and not is_probe(r) and r.get('verb') in LOAD_VERBS}
    kept = [r for r in recs if r['seq'] not in load and not (r['kind'] == 'complete' and r.get('of') in load)]
    new = {r['seq']: i + 1 for i, r in enumerate(kept)}
    out = []
    for r in kept:
        r = dict(r, seq=new[r['seq']], raw_seq=r['seq'])
        if 'of' in r and r['of'] in new:
            r['of'] = new[r['of']]
        out.append(r)
    return out


def crash_na_rule(crash, killed):
    """DUR's "not exercised" is N/A for a step when this holds: the step
    declares crash "none" (crash: its start record's declaration, None when
    absent) and no kill is invoked in its window (killed)."""
    return crash == NO_CRASH and not killed


def crash_na(recs, step):
    """The checkers whose "not exercised" does not apply to the step: DUR
    when crash_na_rule holds for the step; otherwise none."""
    if step is None:
        return ()
    starts = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'load_step'
              and (r.get('result') or {}).get('step') == step and r['result'].get('edge') == 'start']
    if len(starts) != 1:
        return ()
    try:
        lo, hi = step_window(recs, step)
    except Unjudged:
        return ()
    killed = any(r['kind'] == 'invoke' and r.get('verb') == 'kill' and lo <= r['mono_ns'] <= hi for r in recs)
    return ('DUR',) if crash_na_rule(starts[0]['result'].get('crash'), killed) else ()


def l1(recs, safety, step=None):
    """L1 on the probe series only: the load traffic is judged by L2 and L3.
    The scenario settles every unknown by a typed read after each step and
    verifies each volume, with placement observations at the step ends; an
    unknown left unsettled is UNKNOWN (C0 coverage), never PASS. DUR's "not
    exercised" is N/A for a step that declares crash none with no kill in
    its window (crash_na)."""
    why = probe_isolation(recs)
    if why:
        return line(UNKNOWN, ['safety not judged: %s' % why])
    view = probe_history(recs)
    raw = {r['seq']: r['raw_seq'] for r in view}
    lines = [json.dumps(r) for r in view]
    na = crash_na(recs, step)
    out = safety(lines, na=na) if na else safety(lines)

    def name(m):
        n = int(m.group(1))
        return '%s (history seq %d)' % (m.group(0), raw[n]) if n in raw else m.group(0)
    out = dict(out, findings=[SEQ_REF.sub(name, f) for f in out.get('findings', [])])
    return out


# --- reading -----------------------------------------------------------------

class Unjudged(Exception):
    """The step cannot be judged at all: every line but L1 is UNKNOWN."""


def step_window(recs, step):
    starts = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'load_step' and (r.get('result') or {}).get('step') == step]
    s = [r['mono_ns'] for r in starts if r['result'].get('edge') == 'start']
    e = [r['mono_ns'] for r in starts if r['result'].get('edge') == 'stop']
    if len(s) != 1 or len(e) != 1 or e[0] < s[0]:
        raise Unjudged('step %s: %d start and %d stop records (load_step), one each in order needed' % (step, len(s), len(e)))
    return s[0], e[0]


def product_ops(recs):
    """(invoke, complete or None) of product operations."""
    return [(i, c) for i, c in hc.operations(recs)
            if (i.get('op') or '').split('.')[0] not in NON_PRODUCT_MODULES and i['verb'] not in hc.RUNNER_VERBS]


def in_window(inv, lo, hi):
    return lo <= inv['mono_ns'] <= hi


def code_of(comp):
    c = (comp.get('result') or {}).get('code')
    return c if isinstance(c, str) and c else None


def load_outcomes(product_dir):
    with open(os.path.join(product_dir, 'outcomes.json'), encoding='utf-8') as f:
        return json.load(f)['rows']


def table_row(rows, verb, code):
    """The outcomes rows of this code for this verb (or any verb)."""
    return [r for r in rows if r['code'] == code and r['action'] in ('*', verb)]


# --- L2 ----------------------------------------------------------------------

def reaches(inv, vol):
    scope = hc.PRODUCT.kill_scope(inv)
    return scope is None or vol in scope


def exit_volume(r):
    return (r.get('result') or {}).get('volume') or r.get('volume') or ''


def process_events(recs, vol, before):
    """The latest kill or launch of vol's holder before `before`, as
    ('kill' | 'launch' | 'restart', record), or None."""
    comp = {r['of']: r for r in recs if r['kind'] == 'complete'}
    last = None
    for r in recs:
        if r['mono_ns'] >= before:
            break
        if r['kind'] == 'invoke' and r['verb'] == 'kill' and reaches(r, vol):
            last = ('kill', r)
        elif r['kind'] == 'invoke' and r['verb'] in LAUNCH_VERBS:
            key = hc.PRODUCT.launch_key(r)
            if key and key[0] == vol:
                c = comp.get(r['seq'])
                last = ('restart' if r['verb'] == 'restart' else 'launch', r) if c is None or c['outcome'] != 'refused' else last
        elif r['kind'] == 'observe' and r.get('verb') == RELAUNCH_VERB and exit_volume(r) == vol:
            last = ('launch', r)
    return last


def p1_in(recs):
    """Whether the build of record contains the holder start fix P1: read
    from the one run header carrying product_contains (absent: the build's
    contents not probed; []: probed, none in)."""
    if not P1_MERGE_COMMIT:
        return False, 'P1 (the holder start fix, product PR 13542) has no merge commit yet: no build contains it'
    heads = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'run_header'
             and 'product_contains' in (r.get('result') or {})]
    if not heads:
        return False, 'the build\'s contents were not probed (no run header carries product_contains): P1 not known in'
    if len(heads) > 1:
        return False, '%d run headers carry product_contains: the build\'s contents are ambiguous, P1 not known in' % len(heads)
    if heads[0]['result'].get('product_go_env') != PRODUCT_GO_ENV:
        return False, "the build's Go environment is not the pinned %r (product_go_env %r): P1 not known in" % (
            PRODUCT_GO_ENV, heads[0]['result'].get('product_go_env'))
    got = heads[0]['result']['product_contains']
    if isinstance(got, list) and P1_MERGE_COMMIT in got:
        return True, 'P1 merge commit %s in the build' % P1_MERGE_COMMIT
    if isinstance(got, list):
        return False, 'the build does not contain P1\'s merge commit %s (probed: %s)' % (P1_MERGE_COMMIT, ' '.join(got) or 'none in')
    return False, 'the run header\'s product_contains is not a list: P1 not known in'


def served_since(recs, vol, launch_ns, before):
    """The first record after launch_ns and before `before` that shows vol's
    holder served: a healthy look answering true, or an ok product answer."""
    for r in recs:
        if r['mono_ns'] <= launch_ns:
            continue
        if r['mono_ns'] >= before:
            return None
        if r['kind'] == 'observe' and r.get('verb') == 'healthy' and (r.get('result') or {}).get('healthy') is True:
            return r
        if r['kind'] == 'complete' and r.get('outcome') == 'ok' and r.get('volume') == vol and r.get('op', '').split('.')[0] not in NON_PRODUCT_MODULES:
            return r
    return None


def l2(recs, lo, hi, budgets, interval, cell='snapshot', starts=None):
    fails, unknowns, notes = [], [], []
    exits = [r for r in recs if r['kind'] == 'observe' and r.get('verb') in EXIT_VERBS and lo <= r['mono_ns'] <= hi]
    relaunches = {}
    build = p1_in(recs) if cell == 'capacity' else None
    for r in exits:
        vol = exit_volume(r)
        status = (r.get('result') or {}).get('exit_status')
        last = process_events(recs, vol, r['mono_ns'])
        if r['verb'] == RELAUNCH_VERB and not (cell == 'capacity' and status == START_PROBE_TIMEOUT_EXIT):
            relaunches.setdefault(vol, []).append(r['seq'])
        if last is not None and last[0] == 'kill':
            notes.append('exit of %s at seq %d after the declared kill seq %d' % (vol or '(no volume)', r['seq'], last[1]['seq']))
        elif cell == 'capacity' and status == START_PROBE_TIMEOUT_EXIT:
            launch = last[1] if last is not None else None
            launch_ns = launch['mono_ns'] if launch is not None else recs[0]['mono_ns'] - 1
            if not build[0]:
                unknowns.append('exit %d of %s at seq %d during the fill: UNKNOWN by rule before P1 is in the build (%s)'
                                % (status, vol, r['seq'], build[1]))
                continue
            shown = served_since(recs, vol, launch_ns, r['mono_ns'])
            if shown is not None:
                fails.append('exit %d of %s at seq %d during the fill after its holder served (seq %d, since its launch %s): a serving '
                             'holder may refuse a write (typed), not exit' % (status, vol, r['seq'], shown['seq'],
                                                                             'seq %d' % launch['seq'] if launch else 'at the history\'s start'))
                continue
            notes.append('exit %d of %s at seq %d: its holder never served since its launch, judged by the start rule (START)'
                         % (status, vol, r['seq']))
            if starts is not None and vol not in starts:
                starts[vol] = launch
        elif last is not None and last[0] == 'restart' and status == START_PROBE_TIMEOUT_EXIT:
            unknowns.append('exit %d of %s at seq %d after the declared restart seq %d: judged by the start rule, not here'
                            % (status, vol, r['seq'], last[1]['seq']))
        else:
            fails.append('process exit without a declared kill: %s %s seq %d, exit status %r' % (r['verb'], vol or '(no volume)', r['seq'], status))
    for vol, seqs in sorted(relaunches.items()):
        if len(seqs) > RELAUNCH_MAX:
            fails.append('relaunch loop: %s relaunched %d times in the step (more than %d), seqs %s' % (vol, len(seqs), RELAUNCH_MAX, seqs))
    f, u, n = resources(recs, lo, hi, budgets, interval)
    return combine(fails + f, unknowns + u, notes + n)


def start_rule(recs, starts):
    """The START line: the X5 judge's record 4 on each volume's start that
    exited 75 and never served (starts: volume -> its launch record, None
    for the history's start)."""
    if not starts:
        return line(PASS, ['no holder start exited 75 unserved in the step: no start judged'])
    out = {'fail': [], 'unknown': [], 'notes': []}
    for vol, launch in sorted(starts.items()):
        if launch is None:
            kinv = {'seq': 0, 'mono_ns': recs[0]['mono_ns']}
            start_ns = kinv['mono_ns']
        else:
            kinv = launch
            start_ns = launch['mono_ns']
            if launch['kind'] == 'observe':
                timing, _ = hc.unit_timing(launch)
                start_ns = timing[2] if timing else start_ns
        pid = str(((launch or {}).get('result') or {}).get('new_pid', ''))
        x5._record4(out, recs, vol, kinv, {'start_ns': start_ns, 'pid': pid, 'exit_status': START_PROBE_TIMEOUT_EXIT,
                                           'reason': None, 'exited_retry': True})
        if not out['fail'] and not out['unknown']:
            out['notes'].append('start of %s: no start limit reached, the watch covered (X5 record 4)' % vol)
    return combine(out['fail'], out['unknown'], out['notes'])


def version_line(recs):
    """The VERSION line: the store's weed version is the declared one."""
    r = next((r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'weed_version'), None)
    if r is None:
        return line(UNKNOWN, ['environment: version: no weed_version record (the store\'s version is not shown)'])
    res = r.get('result') or {}
    got, want = res.get('version'), res.get('declared')
    if not got or not want or got != want:
        return line(UNKNOWN, ['environment: version: the store runs weed %r, the scenario declares %r' % (got, want)])
    return line(PASS, ['weed %s, as declared' % got])


def samples_in(recs, lo, hi):
    return [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'resource_sample' and lo <= r['mono_ns'] <= hi
            and (r.get('result') or {}).get('kind') in ('holder', 'host')]


def resources(recs, lo, hi, b, interval, restarting=None):
    """storm_check's RSS, RSS-GROWTH and HOST-MEM on the step's samples, and
    the descriptor line. restarting (the failover cell's) names a stopped
    holder sample that is a unit's restart gap: a note, not an unread
    sample."""
    fails, unknowns, notes = [], [], []
    ticks = {}
    fds, unread = [], []
    for r in samples_in(recs, lo, hi):
        res = r['result']
        t = ticks.setdefault(res.get('tick'), {'t': r['mono_ns'], 'holders': {}, 'host': {}})
        t['t'] = min(t['t'], r['mono_ns'])
        if res['kind'] == 'host':
            t['host'] = {'mem_total': res.get('mem_total'), 'mem_available': res.get('mem_available')}
            continue
        why = restarting(r) if restarting else None
        if why:
            notes.append('holder %s seq %d restarting: %s' % (res.get('holder'), r['seq'], why))
            continue
        if res.get('state') != 'active' or set(res.get('unread') or ()) & {'rss_bytes', 'fds'}:
            unread.append('%s seq %d (%s)' % (res.get('holder'), r['seq'], res.get('state')))
        key = '%s/%s' % (res.get('holder'), res.get('pid'))
        t['holders'][key] = {'rss_bytes': res.get('rss_bytes')}
        if isinstance(res.get('fds'), int):
            fds.append((res['fds'], key))
    if unread:
        unknowns.append('holder samples not read in the step: %s' % ', '.join(unread[:5]))
    series = sorted(ticks.values(), key=lambda t: t['t'])
    bb = dict(b, host_cpu_pct_max=None, host_cpu_minutes=None, filer_p99_ms_max=None)
    out = sc.check_samples(series, (lo, hi), bb)
    span_h = (hi - lo) / 3.6e12
    for name in ('RSS', 'RSS-GROWTH', 'HOST-MEM'):
        v = out[name]
        if name == 'RSS-GROWTH' and span_h < RSS_SLOPE_MIN_SPAN_H:
            notes.append("RSS-GROWTH not applicable: the step spans %.2f h, below the slope's minimum span %g h (the soak's "
                         "warm-up RG_WARMUP_H plus RG_MIN_SPAN_H, history_check.py); observed value %r (line %r, a soak budget)"
                         % (span_h, RSS_SLOPE_MIN_SPAN_H, v['value'], v['line']))
            continue
        text = '%s %s: value %r, line %r %s' % (name, v['verdict'], v['value'], v['line'], v['detail'])
        (fails if v['verdict'] == FAIL else unknowns if v['verdict'] == UNKNOWN else notes).append(text)
    if not fds:
        unknowns.append('FDS: no holder descriptor count in the step')
    else:
        top = max(fds)
        (fails if top[0] > b['fds_max'] else notes).append('FDS: max %d (%s), line %d' % (top[0], top[1], b['fds_max']))
    notes.append('goroutines: the holder sample does not report them; not judged')
    return fails, unknowns, notes


# --- L3 ----------------------------------------------------------------------

def ok_latency_records(ops_, lo, hi):
    out = {}
    for i, c in ops_:
        if in_window(i, lo, hi) and c is not None and c['outcome'] == 'ok':
            out.setdefault(i['verb'], []).append((c['mono_ns'] - i['mono_ns'], c['seq'], c.get('result') or {}))
    return out


def latency_parts(product_dir):
    with open(os.path.join(product_dir, 'actions.json'), encoding='utf-8') as f:
        return {a['verb']: parts for a in json.load(f)['actions']
                if a.get('kind') == 'device' and (parts := a.get('io', {}).get('parts', {})).get('io')}


def duration(result, key):
    value = result.get(key)
    return value if type(value) is int and value >= 0 else None


def judge_latency(kind, baseline, measured, parts, fails, unknowns, notes):
    own, wait = parts.get('io'), parts.get('io_wait')
    before, during = [], []
    missing = []
    harness = []
    for step, records, judged in (('baseline', baseline, before), ('2x', measured, during)):
        overhead, waits = [], []
        for wall, seq, result in records:
            value = duration(result, own) if own else wall
            if own and (waited := duration(result, wait)) is not None:
                waits.append(waited)
            if value is None:
                continue
            judged.append((value, seq))
            if own:
                overhead.append(wall - value)
        missing.append(len(records) - len(judged))
        if own:
            harness.append(overhead)
            text = 'harness of %s at %s (wall minus %s): ' % (kind, step, own)
            text += ('p99 %.3f ms, max %.3f ms (n %d)' % (sc.pct(overhead, 0.99) / 1e6, max(overhead) / 1e6, len(overhead))
                     if overhead else 'no paired samples')
            if wait:
                text += ('; io_wait (%s) p99 %.3f ms, max %.3f ms (n %d)' %
                         (wait, sc.pct(waits, 0.99) / 1e6, max(waits) / 1e6, len(waits))
                         if waits else '; io_wait (%s) unrecorded' % wait)
            notes.append(text)
    coverage = ('; missing %s: baseline %d of %d, 2x %d of %d' %
                (own, missing[0], len(baseline), missing[1], len(measured))) if own else ''
    basis = own or 'wall'
    b99 = sc.pct([ns for ns, _ in before], 0.99)
    if own and len(before) >= MIN_BASELINE and harness[1]:
        bound = LATENCY_RATIO * b99
        if sc.pct(harness[1], 0.99) > bound:
            notes.append('harness slow: %s at 2x, %d over %.3f ms (wall minus %s)'
                         % (kind, sum(ns > bound for ns in harness[1]), bound / 1e6, own))
    if own and any(n * 100 > 5 * len(records) for n, records in zip(missing, (baseline, measured))):
        unknowns.append('latency of %s (%s): over 5%% missing%s' % (kind, basis, coverage))
        return
    if len(before) < MIN_BASELINE:
        unknowns.append('latency of %s: %d ok completions in the baseline, %d needed for its p99 (%s)%s'
                        % (kind, len(before), MIN_BASELINE, basis, coverage))
        return
    s99 = sc.pct([ns for ns, _ in during], 0.99)
    bound = LATENCY_RATIO * b99
    def top(samples):
        return ', '.join('%.3f ms at seq %d' % (ns / 1e6, seq)
                         for ns, seq in sorted(samples, reverse=True)[:3])
    text = ('latency of %s: p99 %.3f ms against the baseline p99 %.3f ms (bound %d x = %.3f ms); '
            'n %d ok completions, %d over the bound; judged %s; largest at 2x: %s; largest at baseline: %s%s'
            % (kind, s99 / 1e6, b99 / 1e6, LATENCY_RATIO, bound / 1e6, len(during),
               sum(ns > bound for ns, _ in during), basis, top(during), top(before), coverage))
    (fails if s99 > bound else notes).append(text)


def snapshot_replay_budget(product_dir):
    with open(os.path.join(product_dir, 'actions.json'), encoding='utf-8') as f:
        action = next((a for a in json.load(f)['actions'] if a['action'] == 'v3_op_snapshot'), {})
    replay = action.get('retry', {}).get('replay', {})
    return replay.get('within_seconds', 0) * 1_000_000_000


def settled_latency_records(ops, lo, hi, product_dir=DEFAULT_PRODUCT):
    return ok_latency_records(settle_snapshot_replays(ops, lo, hi, product_dir), lo, hi)


def settle_snapshot_replays(ops, lo, hi, product_dir=DEFAULT_PRODUCT):
    """Judge a snapshot by the terminal answer of its same-request replay.

    Start chains inside the plateau and follow them past its stop. Preserve
    the first invocation for end-to-end latency. Leave incomplete or
    ambiguous chains visible so their no_progress still fails.
    """
    budget = snapshot_replay_budget(product_dir)
    if not budget:
        return ops  # an older product description did not authorize this replay
    pending, settled, replaced = {}, {}, set()
    for inv, comp in ops:
        if inv['verb'] != 'snapshot':
            continue
        args = dict(inv.get('args') or {})
        request = args.get('request')
        attempt = args.pop('attempt', None)
        if not isinstance(request, str) or not request or type(attempt) is not int:
            continue
        key = (inv.get('client'), inv.get('op'), inv.get('volume'), json.dumps(args, sort_keys=True))
        no_progress = comp is not None and comp['outcome'] == 'unknown' and code_of(comp) == 'no_progress'
        chain = pending.pop(key, None)
        if chain is None:
            if (attempt >= 1 and no_progress and in_window(inv, lo, hi)
                    and comp['mono_ns'] >= inv['mono_ns']):
                pending[key] = ([inv['seq']], attempt, comp['mono_ns'], comp['mono_ns'] + budget)
            continue
        seqs, previous, previous_end, expires = chain
        if (attempt != previous + 1 or inv['mono_ns'] < previous_end or comp is None
                or not inv['mono_ns'] <= comp['mono_ns'] <= expires):
            continue
        if no_progress:
            pending[key] = (seqs + [inv['seq']], attempt, comp['mono_ns'], expires)
        elif comp['outcome'] in ('ok', 'refused', 'refused_effect'):
            settled[seqs[0]] = comp
            replaced.update(seqs[1:])
            replaced.add(inv['seq'])
    return [(inv, settled.get(inv['seq'], comp)) for inv, comp in ops if inv['seq'] not in replaced]


def l3(recs, lo, hi, step, rows, baseline, contradicted=None, skip=None, known=None,
       product_dir=DEFAULT_PRODUCT):
    """known: a list (the failover cell) that collects the seqs of untyped
    answers whose result.detail is exactly REGRANT_BUSY, counted, not failed."""
    fails, unknowns, notes = [], [], []
    contradicted = [] if contradicted is None else contradicted
    ops_ = product_ops(recs)
    if skip is not None:
        left = [(i, c) for i, c in ops_ if not skip(i)]
        notes.append('%d operations of the cut volumes inside the cut and before their recovery judged by FENCE and L4, not here'
                     % sum(1 for i, _ in ops_ if in_window(i, lo, hi) and skip(i)))
        ops_ = left
    ops_ = settle_snapshot_replays(ops_, lo, hi, product_dir)
    typed = {}
    for i, c in ops_:
        if not in_window(i, lo, hi):
            continue
        if c is None:
            fails.append('%s %s seq %d: no answer (never completed), no code' % (i['verb'], i['volume'], i['seq']))
            continue
        if c['outcome'] == 'ok':
            continue
        code = code_of(c)
        if code is None and known is not None and (c.get('result') or {}).get('detail') == REGRANT_BUSY:
            known.append(c['seq'])
            continue
        if code is None:
            fails.append('%s %s seq %d answered %s with no code: %s' % (i['verb'], i['volume'], c['seq'], c['outcome'],
                                                                      ((c.get('result') or {}).get('detail') or '')[:100]))
            continue
        found = table_row(rows, i['verb'], code)
        if not found:
            fails.append('%s %s seq %d: code %s is not in the outcomes table for %s' % (i['verb'], i['volume'], c['seq'], code, i['verb']))
        else:
            if i['verb'] == 'snapshot' and code == 'no_progress':
                fails.append('snapshot %s seq %d: no_progress request unsettled' % (i['volume'], c['seq']))
            # A row marked no_emitter names the resource, so the answer is
            # typed; seeing it proves the table's reading of the product
            # wrong: a separate named finding the report carries, and the
            # row is read again before the next gate run.
            for row in found:
                if row.get('no_emitter'):
                    contradicted.append({'row': '%s|%s|%s' % (row.get('action'), row.get('path'), row.get('code')),
                                         'verb': i['verb'], 'code': code, 'seq': c['seq']})
            typed['%s/%s' % (i['verb'], code)] = typed.get('%s/%s' % (i['verb'], code), 0) + 1
    if known:
        notes.append('%d untyped answers %r counted as the v1.1.3 known issue (known_issues.regrant_writer_busy): %s'
                     % (len(known), REGRANT_BUSY, REGRANT_BUSY_RULING))
    if typed:
        notes.append('typed answers: %s' % ', '.join('%s %d' % kv for kv in sorted(typed.items())))
    if step == LATENCY_STEP:
        if baseline is None:
            unknowns.append('latency: no baseline step to compare to')
        else:
            base = settled_latency_records(product_ops(baseline[0]), *baseline[1], product_dir)
            parts = latency_parts(product_dir)
            for kind, records in sorted(ok_latency_records(ops_, lo, hi).items()):
                if kind in RATIO_EXEMPT:
                    notes.append('latency of %s not bound by the baseline ratio: %s' % (kind, RATIO_EXEMPT[kind]))
                    continue
                judge_latency(kind, base.get(kind, []), records, parts.get(kind, {}), fails, unknowns, notes)
    else:
        notes.append('latency not judged at step %s (the bound applies at %s only)' % (step, LATENCY_STEP))
    out = combine(fails, unknowns, notes)
    out['latency_rule'] = 'r1'
    if known and out['verdict'] == PASS:
        # Never PASS with the known issue counted: the line failed on it alone.
        out['verdict'] = KNOWN_ISSUE
    return out


# --- L4 and coverage ---------------------------------------------------------

def probe_series(recs, before):
    decl = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'probe_series' and r['mono_ns'] <= before]
    if not decl:
        return None
    res = decl[-1].get('result') or {}
    every, vols = res.get('every_seconds'), res.get('volumes')
    if not isinstance(every, (int, float)) or isinstance(every, bool) or every <= 0 or not isinstance(vols, list) or not vols:
        return None
    return every * 1e9, list(vols)


def probes(recs):
    """{(volume, verb): [(invoke, complete or None)]} of the probe series."""
    out = {}
    for i, c in hc.operations(recs):
        if i['verb'] in PROBE_VERBS and (i.get('args') or {}).get('probe') is True:
            out.setdefault((i['volume'], i['verb']), []).append((i, c))
    return out


def gaps(times, lo, hi, every):
    """Gaps above GAP_FACTOR x every in [lo, hi], edges included."""
    pts = [lo] + sorted(t for t in times if lo <= t <= hi) + [hi]
    return [(a, b) for a, b in zip(pts, pts[1:]) if b - a > GAP_FACTOR * every]


def sample_interval(recs, before):
    st = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'resource_sampling_start' and r['mono_ns'] <= before]
    v = (st[-1].get('result') or {}).get('interval_seconds') if st else None
    return v * 1e9 if isinstance(v, (int, float)) and not isinstance(v, bool) and v > 0 else None


def anchor_of(recs, lo, hi, recovery_from):
    if not recovery_from:
        return hi, 'the step stop record'
    for i, c in hc.operations(recs):
        if i['verb'] == recovery_from and lo <= i['mono_ns'] and c is not None and c['outcome'] == 'ok':
            return c['mono_ns'], '%s ok seq %d' % (recovery_from, c['seq'])
    return None, 'no ok %s in or after the step' % recovery_from


def cut_recovery(recs, anchor, w, what, vols):
    """The capacity cell's L4 second half: each volume's next ok cut."""
    fails, unknowns, notes = [], [], []
    for vol in vols:
        cuts = [(i, c) for i, c in product_ops(recs) if i['verb'] == 'cut' and i['volume'] == vol and not is_probe(i)
                and i['mono_ns'] > anchor]
        ok = next(((i, c) for i, c in cuts if c is not None and c['outcome'] == 'ok'), None)
        if ok is not None and ok[1]['mono_ns'] <= w:
            notes.append('cut of %s ok %.1f s after %s (seq %d)' % (vol, (ok[1]['mono_ns'] - anchor) / 1e9, what, ok[1]['seq']))
            continue
        inside = [(i, c) for i, c in cuts if i['mono_ns'] <= w]
        if not inside:
            unknowns.append('recovery: no cut of %s invoked within %d s of %s' % (vol, RECOVERY_S, what))
            continue
        answers = ', '.join('%s%s' % (c['outcome'] if c else 'nothing', '/' + code_of(c) if c is not None and code_of(c) else '')
                            for _, c in inside[:5])
        fails.append('recovery: no cut of %s answered ok within %d s of %s (answers: %s)' % (vol, RECOVERY_S, what, answers))
    return fails, unknowns, notes


def room_at_start(recs, lo):
    """A rated capacity step's room at its start: its first store sample at
    or after the start record (lo), before the step's first full answer
    and before its first store_add invoke (nothing added room since).
    state room (writable or free above 0), full (both 0), or unproven (no
    such sample); text is the finding or the note that says it."""
    first_full = min((c['mono_ns'] for i, c in product_ops(recs)
                      if i['verb'] == 'cut' and c is not None and code_of(c) == FULL_CODE and c['mono_ns'] >= lo), default=None)
    # Nothing may add room between the start and the sample: it also comes
    # before the step's first store_add invoke.
    first_add = min((i['mono_ns'] for i, _ in hc.operations(recs) if i['verb'] == 'store_add' and i['mono_ns'] >= lo), default=None)
    smp = next((r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'resource_sample' and r['mono_ns'] >= lo
                and (r.get('result') or {}).get('kind') == 'store'
                and all(isinstance((r.get('result') or {}).get(k), int) for k in ('writable_volumes', 'free_volumes'))), None)
    if smp is None or any(t is not None and t < smp['mono_ns'] for t in (first_full, first_add)):
        return {'state': 'unproven', 'text': 'room at start not proven: no store sample at or after the step\'s start before its '
                                             'first full answer and its first store add (missing proof is not room)'}
    res = smp['result']
    room = {'writable': res['writable_volumes'], 'free': res['free_volumes'], 'max': res.get('max_volumes'), 'seq': smp['seq']}
    what = 'writable %d, free %d, max %s (store sample seq %d, %.1f s after the start)' % (
        room['writable'], room['free'], room['max'], smp['seq'], (smp['mono_ns'] - lo) / 1e9)
    if room['writable'] == 0 and room['free'] == 0:
        return dict(room, state='full', text='step started on a full store: ' + what)
    return dict(room, state='room', text='room at start: ' + what)


def u5(recs, lo, w, room=None):
    """The capacity cell's window after the first full answer."""
    full = [c['mono_ns'] for i, c in product_ops(recs)
            if i['verb'] == 'cut' and c is not None and code_of(c) == FULL_CODE and c['mono_ns'] >= lo]
    full += [r['mono_ns'] for r in recs if r['kind'] == 'observe' and r.get('verb') == 'resource_sample' and r['mono_ns'] >= lo
             and (r.get('result') or {}).get('kind') == 'store' and (r.get('result') or {}).get('writable_volumes') == 0]
    if not full:
        return line(UNKNOWN, ['the store did not fill in the step (no cut answered %s, no store sample without a writable '
                              'volume): the capacity cell did not run' % FULL_CODE])
    first = min(full)
    pre = [room['text']] if room is not None and room['state'] != 'room' else []
    interval = sample_interval(recs, first)
    if interval is not None and first - lo <= interval:
        early = [c for i, c in product_ops(recs) if c is not None and c['outcome'] == 'ok' and i['verb'] in ('write', 'cut')
                 and not is_probe(i) and lo <= i['mono_ns'] and c['mono_ns'] < first]
        if not early:
            pre.append('the step did not start from a non-full store: its first full answer %.1f s after the step\'s start '
                       '(within one sample interval, %g s) with no ok load write before it' % ((first - lo) / 1e9, interval / 1e9))
    if pre:
        return line(UNKNOWN, pre)
    noted = [room['text']] if room is not None else []
    if w is None:
        return line(UNKNOWN, ['no recovery window (L4 has no anchor): the U5 window is not judged'] + noted)
    span = (w - first) / 1e9
    if span > U5_WINDOW_S:
        return line(UNKNOWN, ['U5: L4\'s window ends %.0f s after the first full answer, past %d s (environment: U5), not judged'
                              % (span, U5_WINDOW_S)] + noted)
    return line(PASS, noted + ['L4\'s window ends %.0f s after the first full answer, within %d s' % (span, U5_WINDOW_S)])


def l4(recs, lo, hi, recovery_from, series, cell='snapshot', only=None, anchor_at=None, room=None):
    """anchor_at: (mono_ns, what) given by the cell (the failover cell's
    validated heal), in place of anchor_of(recovery_from). room: the
    capacity cell's room at start (room_at_start); not room, the cut
    recovery is not judged."""
    fails, unknowns, notes = [], [], []
    anchor, what = anchor_at if anchor_at is not None else anchor_of(recs, lo, hi, recovery_from)
    if anchor is None:
        return line(UNKNOWN, ['recovery: %s' % what]), None
    w = anchor + RECOVERY_S * 1e9
    if series is None:
        unknowns.append('recovery: no probe_series declaration (every_seconds, volumes)')
    else:
        every, vols = series
        if only is not None:
            missing = [v for v in only if v not in vols]
            if missing:
                unknowns.append('recovery: cut volumes %s are not in the probe series' % missing)
            vols = [v for v in vols if v in only]
        by = probes(recs)
        for vol in vols:
            for verb in PROBE_VERBS:
                ps = by.get((vol, verb), [])
                g = gaps([i['mono_ns'] for i, _ in ps], anchor, w, every)
                if g:
                    unknowns.append('recovery of %s %s: a probe gap of %.0f s inside the window' % (vol, verb, max(b - a for a, b in g) / 1e9))
                    continue
                after = [(i, c) for i, c in ps if anchor < i['mono_ns'] <= w]
                first = next((k for k, (i, c) in enumerate(after) if c is not None and c['outcome'] == 'ok' and c['mono_ns'] <= w), None)
                if first is None:
                    fails.append('recovery of %s %s: no ok probe within %d s of %s' % (vol, verb, RECOVERY_S, what))
                    continue
                bad = [i['seq'] for i, c in after[first + 1:] if c is None or c['outcome'] != 'ok']
                if bad:
                    fails.append('recovery of %s %s: probes not ok after the first ok, within %d s: seqs %s' % (vol, verb, RECOVERY_S, bad[:5]))
                else:
                    notes.append('%s %s ok %.1f s after %s' % (vol, verb, (after[first][1]['mono_ns'] - anchor) / 1e9, what))
    if cell == 'renewal':
        notes.append('intent not applicable: the renewal cell judges the probe series only')
        return combine(fails, unknowns, notes), w
    if cell == 'capacity':
        vols = series[1] if series else sorted({i['volume'] for i, _ in product_ops(recs) if i['verb'] == 'cut'})
        if room is not None and room['state'] != 'room':
            # fill-dependent: the cut recovery is not judged on a step that
            # did not prove room at its start
            unknowns.append(room['text'] + ': cut recovery not judged')
        else:
            f, u, n = cut_recovery(recs, anchor, w, what, vols)
            fails, unknowns, notes = fails + f, unknowns + u, notes + n
    if cell in ('capacity', 'failover'):
        if not any(i['verb'] == 'snapshot_delete' and in_window(i, lo, hi) for i, _ in product_ops(recs)):
            notes.append('intent not applicable: no delete in the step')
            return combine(fails, unknowns, notes), w
        # a delete in the step: its intent is judged as in the snapshot cell
    # no intent left
    vols = series[1] if series else sorted({i['volume'] for i, _ in product_ops(recs) if i['verb'] == 'snapshot_delete'})
    for vol in vols:
        dels = [(i, c) for i, c in product_ops(recs) if i['verb'] == 'snapshot_delete' and i['volume'] == vol and i['mono_ns'] > anchor]
        if not dels:
            unknowns.append('intent of %s: no snapshot delete after %s' % (vol, what))
            continue
        name = (dels[0][0].get('args') or {}).get('name')
        busy = 0
        for k, (i, c) in enumerate(dels):
            if k and (i.get('args') or {}).get('name') != name:
                unknowns.append('intent of %s: a busy answer of the delete of %r not retried (the next delete, seq %d, names %r)' % (
                    vol, name, i['seq'], (i.get('args') or {}).get('name')))
                break
            code = code_of(c) if c is not None else None
            if c is not None and c['outcome'] == 'ok':
                notes.append('intent of %s: delete of %r ok after %d busy answers' % (vol, name, busy))
                break
            if code in STUCK_CODES:
                fails.append('intent of %s: delete seq %d answered %s' % (vol, c['seq'], code))
                break
            if code in BUSY_CODES:
                busy += 1
                if busy >= BUSY_BUDGET:
                    unknowns.append('intent of %s: the retry budget spent (%d busy answers of the delete of %r, no ok); '
                                    'how many cleaning passes ran is not recorded' % (vol, busy, name))
                    break
                continue
            unknowns.append('intent of %s: delete seq %d answered %s %s: neither ok nor busy, not judged' % (
                vol, i['seq'], c['outcome'] if c else 'nothing', code or '(no code)'))
            break
        else:
            unknowns.append('intent of %s: %d busy answers of the delete of %r and no retry' % (vol, busy, name))
    return combine(fails, unknowns, notes), w


def coverage(recs, lo, w, series, interval):
    unknowns, notes = [], []
    if series is None:
        unknowns.append('no probe_series declaration: probe gaps not judged')
    else:
        every, vols = series
        by = probes(recs)
        for vol in vols:
            for verb in PROBE_VERBS:
                g = gaps([i['mono_ns'] for i, _ in by.get((vol, verb), [])], lo, w, every)
                if g:
                    a, b = max(g, key=lambda p: p[1] - p[0])
                    unknowns.append('probe gap %s %s: %.0f s (above %d x %.0f s)' % (vol, verb, (b - a) / 1e9, GAP_FACTOR, every / 1e9))
    if interval is None:
        unknowns.append('no resource_sampling_start interval: sample gaps not judged')
    else:
        g = gaps([r['mono_ns'] for r in samples_in(recs, lo, w)], lo, w, interval)
        if g:
            a, b = max(g, key=lambda p: p[1] - p[0])
            unknowns.append('resource sample gap: %.0f s (above %d x %.0f s)' % ((b - a) / 1e9, GAP_FACTOR, interval / 1e9))
    return combine([], unknowns, notes)


# --- the renewal cell (L-3) ---------------------------------------------------

def read_renewals(lines):
    """The renewer's records, one JSON object per line."""
    out = []
    for n, raw in enumerate(lines, 1):
        if not raw.strip():
            continue
        try:
            r = json.loads(raw)
        except ValueError as e:
            raise hc.Malformed('renewals line %d: %s' % (n, e))
        if not isinstance(r, dict) or not isinstance(r.get('op'), str):
            raise hc.Malformed('renewals line %d: no op' % n)
        out.append(r)
    return out


def renewal_span(rs):
    """(start_ns, stop_ns, count) of the renewer's run: its start record and
    its stop record (the stop it was told: a fence after it is declared)."""
    st = [r for r in rs if r['op'] == 'start']
    sp = [r for r in rs if r['op'] == 'stop']
    if len(st) != 1 or len(sp) != 1 or sp[0]['start_ns'] < st[0]['start_ns']:
        raise Unjudged('renewals: %d start and %d stop records, one each in order needed' % (len(st), len(sp)))
    return st[0]['start_ns'], sp[0]['start_ns'], int(st[0].get('count') or 0)


def renewals_of(rs):
    return [r for r in rs if r['op'] == RENEW_VERB]


def is_regrant_busy(r):
    """The v1.1.3 known issue as the renewer records it (OWNER 144): the
    typed record first (an untyped refusal: gRPC FailedPrecondition with no
    WorkspaceLeaseRefusal kind), then the exact text REGRANT_BUSY (string
    equality: no prefix, suffix or substring match)."""
    return (not r.get('code') and r.get('grpc_code') == 'FailedPrecondition' and not r.get('refusal_kind')
            and r.get('error') == REGRANT_BUSY)


def renewal_answers(rs, rows, stop, known=None):
    """L3's half on the renewals: every renewal answered ok, or a typed
    refusal the outcomes table holds for verb renew (a WorkspaceLeaseRefusal
    detail's kind). No code (a DeadlineExceeded at the 2 s renewal timeout, a
    refusal without the detail, i.e. OTHER, a transport failure) is a FAIL. A
    renewal in flight at the renewer's stop and cancelled by it is the stop's."""
    fails, notes, typed = [], [], {}
    for i, r in enumerate(renewals_of(rs)):
        if r['start_ns'] >= stop:
            continue
        code = r.get('code') or ''
        if code == 'ok':
            continue
        if not code:
            if r.get('grpc_code') == 'Canceled' and r['end_ns'] >= stop:
                continue
            if known is not None and is_regrant_busy(r):
                known.append(i)
                continue
            fails.append('renew %s epoch %s: answered %s after %.0f ms with no typed refusal (%s): %s' % (
                r.get('volume'), r.get('epoch'), r.get('grpc_code') or 'nothing', (r['end_ns'] - r['start_ns']) / 1e6,
                r.get('refusal_kind') or 'no refusal detail', (r.get('error') or '')[:100]))
            continue
        if not table_row(rows, RENEW_VERB, code):
            fails.append('renew %s: code %s is not in the outcomes table for renew' % (r.get('volume'), code))
            continue
        typed[code] = typed.get(code, 0) + 1
    if known:
        notes.append('%d untyped renewal answers %r counted as the v1.1.3 known issue (known_issues.regrant_writer_busy): %s'
                     % (len(known), REGRANT_BUSY, REGRANT_BUSY_RULING))
    if typed:
        notes.append('typed renewal refusals: %s' % ', '.join('%s %d' % kv for kv in sorted(typed.items())))
    odd = {k: v for k, v in typed.items() if k in UNEXPECTED_ON_SYNTHETIC}
    if odd:
        notes.append('unexpected on synthetic holders (nobody moves, deletes or revokes them; the load broke something): %s' %
                     ', '.join('%s %d' % kv for kv in sorted(odd.items())))
    return fails, notes


def r1(rs):
    """R1: no synthetic lease lapses while blockmaster is up (the overload
    judge's L2 rule, a holder may not lose its lease without a declared kill,
    for a lease with no process to exit). When a lease lapses is #13497 para 1:
    a grant is valid until its renewal's start + valid_for, and a renewal keeps
    the lease only if its round trip ends before then. A lapse: an ok renewal
    ending at or after the previous grant's end; the product guard's own fence
    before the stop; a grant ending before the stop with no later ok renewal.
    A volume that never held a lease in the step is not exercised (UNKNOWN)."""
    fails, unknowns, notes = [], [], []
    try:
        start, stop, count = renewal_span(rs)
    except Unjudged as e:
        return line(UNKNOWN, ['not judged: %s' % e])
    by = {}
    for r in renewals_of(rs):
        by.setdefault(r.get('volume'), []).append(r)
    fences = {}
    for r in rs:
        if r['op'] == 'fence' and not r.get('declared') and r['start_ns'] < stop:
            fences.setdefault(r.get('volume'), []).append(r)
    assigned = {r.get('volume') for r in rs if r['op'] == 'assigned'}
    worst_ = None   # (ns past the grant's end, volume)
    held = 0
    vols = sorted(set(by) | assigned | set(fences))
    for v in vols:
        until = None
        for r in sorted(by.get(v, []), key=lambda x: x['start_ns']):
            if r['start_ns'] >= stop or r.get('code') != 'ok':
                continue
            if until is not None and r['end_ns'] >= until:
                late = r['end_ns'] - until
                fails.append('lease of %s lapsed: an ok renewal ended %.3f s after the previous grant ended (valid_for anchored at its start)' % (v, late / 1e9))
                if worst_ is None or late > worst_[0]:
                    worst_ = (late, v)
            until = r['start_ns'] + int(r.get('valid_for_ns') or 0)
        for f in fences.get(v, []):
            fails.append('lease of %s lapsed: the product guard fenced %.3f s into the step: %s' % (v, (f['start_ns'] - start) / 1e9, (f.get('cause') or '')[:120]))
        if until is None:
            unknowns.append('%s held no lease in the step (no ok renewal): not exercised' % v)
            continue
        held += 1
        if until < stop and not fences.get(v):
            fails.append('lease of %s lapsed: its last grant ended %.3f s before the renewer\'s stop with no later ok renewal' % (v, (stop - until) / 1e9))
    if count and len(vols) < count:
        unknowns.append('%d synthetic volumes declared, %d seen in the records: the rest not exercised' % (count, len(vols)))
    notes.append('%d leases held in the step%s' % (held, '' if worst_ is None else '; the worst lapse %s, %.3f s past its grant' % (worst_[1], worst_[0] / 1e9)))
    return combine(fails, unknowns, notes)


def renewal_observation(rs):
    """Not a line (it moves no verdict): the round trip of the step's ok
    renewals, and the restart budget it implies (GATE-PLAN r3 section 8): with
    validity V and round trip R, V_min = (2/3)(V - R), and a not-serving
    window S keeps every renewing holder when (2/3)(V_min - S - RECONNECT_S)
    >= R, i.e. S <= V_min - RECONNECT_S - 1.5 R; printed beside the X7 floor."""
    oks = [r for r in renewals_of(rs) if r.get('code') == 'ok']
    if not oks:
        return {'renewals': len(renewals_of(rs)), 'ok': 0}
    rtt = sorted(r['end_ns'] - r['start_ns'] for r in oks)
    valid = sorted(int(r.get('valid_for_ns') or 0) for r in oks)
    p99 = sc.pct(rtt, 0.99) / 1e9
    v = valid[len(valid) // 2] / 1e9
    vmin = (2.0 / 3.0) * (v - p99)
    return {'renewals': len(renewals_of(rs)), 'ok': len(oks),
            'rtt_ms': {'p50': round(sc.pct(rtt, 0.50) / 1e6, 3), 'p99': round(p99 * 1e3, 3), 'max': round(rtt[-1] / 1e6, 3)},
            'valid_for_s_median': round(v, 3),
            'implied_restart_budget_s': round(vmin - RECONNECT_S - 1.5 * p99, 3),
            'x7_floor_s': X7_FLOOR_S}


# --- observations: busy runs --------------------------------------------------

def busy(recs, lo, hi):
    """The busy runs per volume and verb that start in the step, observed:
    the longest of each, and each run no later answer ends."""
    per = {}
    for i, c in product_ops(recs):
        if i['verb'] in SNAPSHOT_VERBS:
            per.setdefault((i['volume'], i['verb']), []).append((i, c))
    notes = []
    for key in sorted(per):
        vol = '%s %s' % key
        runs, cur = [], None          # cur: [start_ns, end_ns, first_seq, last_seq, closed]
        for i, c in per[key]:
            code = code_of(c) if c is not None else None
            if c is not None and code in BUSY_CODES:
                if cur is None:
                    cur = [i['mono_ns'], c['mono_ns'], i['seq'], c['seq'], False]
                else:
                    cur[1], cur[3] = max(cur[1], c['mono_ns']), c['seq']
            elif c is not None and cur is not None:
                cur[1], cur[3], cur[4] = c['mono_ns'], c['seq'], True
                runs.append(cur)
                cur = None
        if cur is not None:
            runs.append(cur)
        runs = [r for r in runs if lo <= r[0] <= hi]
        if not runs:
            continue
        for start, last, a, b, closed in runs:
            if not closed:
                notes.append('busy %s: a run from seq %d (last busy seq %d, %.1f s) not shown to clear: no later answered '
                             'operation of that volume and verb with another outcome' % (vol, a, b, (last - start) / 1e9))
        longest = max(runs, key=lambda r: r[1] - r[0])
        notes.append('busy %s: longest run %.1f s (seqs %d..%d), %d runs' % (vol, (longest[1] - longest[0]) / 1e9, longest[2], longest[3], len(runs)))
    if not notes:
        notes.append('no busy answer of a snapshot operation in the step')
    return notes


# --- the failover cell (L-6) ---------------------------------------------------

def probe_answers(text, ports):
    """{port: answer} of a cut's or heal's probe field: m0-own.sh writes the
    bare answer for one probe port and PORT:answer, comma separated, for a
    list of them (each relay proven by its own probe). None when the field
    is ambiguous: a port declared twice, an entry that is not PORT:answer,
    a port answered twice, or an answer for a port not declared."""
    if not isinstance(text, str) or not ports:
        return {}
    if len(set(ports)) != len(ports):
        return None
    if len(ports) == 1 and not text.startswith(ports[0] + ':'):
        return {ports[0]: text}
    out = {}
    for part in text.split(','):
        p, sep, a = part.partition(':')
        if not sep or p in out or p not in ports:
            return None
        out[p] = a
    return out


def dup_ports(ports):
    """The ports a probe_ports list names more than once."""
    return sorted({p for p in ports if ports.count(p) > 1})


def port_list(v):
    return [p for p in str(v or '').split(',') if p]


def cut_of(recs, lo, hi):
    """The step's cut from its records, whether or not proven: the one
    fault_apply of CUT_KEY invoked in the step, its completion, the first
    fault_restore of the key after it, the cut set (args.cut_set) and the
    relay ports its probes prove (args.probe_ports). None when the step has
    no cut, or more than one, or its record names no cut set."""
    ops_ = [(i, c) for i, c in hc.operations(recs) if (i.get('args') or {}).get('fault_key') == CUT_KEY]
    applies = [(i, c) for i, c in ops_ if i['verb'] == 'fault_apply' and in_window(i, lo, hi)]
    if len(applies) != 1:
        return None
    ci, cc = applies[0]
    vols = str((ci.get('args') or {}).get('cut_set') or '').split()
    if not vols:
        return None
    heal = next(((i, c) for i, c in ops_ if i['verb'] == 'fault_restore' and i['seq'] > ci['seq']), (None, None))
    cut_ns = cc['mono_ns'] if cc is not None else ci['mono_ns']
    return {'inv': ci, 'comp': cc, 'heal_inv': heal[0], 'heal_comp': heal[1], 'volumes': vols,
            'ports': port_list((ci.get('args') or {}).get('probe_ports')), 'cut_ns': cut_ns}


def cut_line(recs, lo, hi, step, cut):
    """CUT: the step's cut and heal are proven, each relay by its own probe."""
    ops_ = [(i, c) for i, c in hc.operations(recs) if (i.get('args') or {}).get('fault_key') == CUT_KEY and in_window(i, lo, hi)]
    if step == BASELINE_STEP:
        if ops_:
            return line(UNKNOWN, ['the baseline step holds a cut or heal (seqs %s): its latencies are not a no-cut reference'
                                  % [i['seq'] for i, _ in ops_]])
        return line(PASS, ['no cut in the baseline step'])
    applies = [i['seq'] for i, _ in ops_ if i['verb'] == 'fault_apply']
    if len(applies) != 1:
        return line(UNKNOWN, ['%d cuts (%s fault_apply) in the step, seqs %s: one needed' % (len(applies), CUT_KEY, applies)])
    if cut is None:
        return line(UNKNOWN, ['the cut seq %d names no cut set (args.cut_set): its volumes are not known' % applies[0]])
    unknowns, ci, cc = [], cut['inv'], cut['comp']
    want, ports = CUT_RELAYS[step], cut['ports']
    if dup_ports(ports):
        unknowns.append('the cut seq %d declares relay ports %s more than once: each relay is proven by its own probe' % (ci['seq'], dup_ports(ports)))
    if len(ports) != want:
        unknowns.append('the cut seq %d proves relay ports %s; step %s cuts %d group(s), each relay proven by its own probe'
                        % (ci['seq'], ports, step, want))
    if cc is None or cc['outcome'] != 'ok':
        unknowns.append('the cut seq %d is not proven: %s' % (ci['seq'], 'never completed' if cc is None else 'outcome ' + cc['outcome']))
    else:
        got = probe_answers((cc.get('result') or {}).get('probe'), ports)
        if got is None:
            unknowns.append("the cut seq %d's probe field %r is ambiguous (a port declared or answered twice, an entry not PORT:answer, "
                            "or a port not declared): no relay's cut is proven" % (ci['seq'], (cc.get('result') or {}).get('probe')))
        for p in ports if got is not None else ():
            if got.get(p) != 'timeout':
                unknowns.append('relay port %s: the cut\'s probe answered %r, not timeout: that relay\'s cut is not proven' % (p, got.get(p)))
    hinv, hcomp = cut['heal_inv'], cut['heal_comp']
    if hinv is None or not in_window(hinv, lo, hi):
        unknowns.append('no heal (fault_restore of %s) after the cut seq %d in the step' % (CUT_KEY, ci['seq']))
    else:
        hports = port_list((hinv.get('args') or {}).get('probe_ports'))
        if dup_ports(hports):
            unknowns.append('the heal seq %d declares relay ports %s more than once: each relay is proven by its own probe' % (hinv['seq'], dup_ports(hports)))
        if hports != ports:
            unknowns.append('the heal seq %d proves relay ports %s, the cut %s' % (hinv['seq'], hports, ports))
        if hcomp is None or hcomp['outcome'] != 'ok':
            unknowns.append('the heal seq %d is not proven: %s' % (hinv['seq'], 'never completed' if hcomp is None else 'outcome ' + hcomp['outcome']))
        else:
            got = probe_answers((hcomp.get('result') or {}).get('probe'), hports)
            if got is None:
                unknowns.append("the heal seq %d's probe field %r is ambiguous (a port declared or answered twice, an entry not PORT:answer, "
                                "or a port not declared): no relay's heal is proven" % (hinv['seq'], (hcomp.get('result') or {}).get('probe')))
            for p in hports if got is not None else ():
                if got.get(p) not in ('open', 'refused'):
                    unknowns.append('relay port %s: the heal\'s probe answered %r, not open or refused: that relay\'s heal is not proven' % (p, got.get(p)))
    if unknowns:
        return line(UNKNOWN, unknowns)
    held = (hinv['mono_ns'] - cc['mono_ns']) / 1e9
    if held < HOLD_MIN_S:
        return line(UNKNOWN, ['the cut held %.1f s (proven seq %d to the heal seq %d), under %d s (the lease 30 s + the skew 20 s): '
                              'a re-grant barrier may still run at the heal, so recovery is not timed from it' % (held, cc['seq'], hinv['seq'], HOLD_MIN_S)])
    return line(PASS, ['cut of %s proven at seq %d (relay ports %s), healed at seq %d, held %.1f s'
                       % (' '.join(cut['volumes']), cc['seq'], ','.join(ports), hcomp['seq'], held)])


def serving_bound(product_dir):
    """checks.json net_cut serving_bound_seconds: a cut holder serves at most
    this long after its last renewal, which is at or before the cut."""
    with open(os.path.join(product_dir, 'checks.json'), encoding='utf-8') as f:
        return json.load(f)['net_cut']['serving_bound_seconds']


def fence_line(recs, cut, bound):
    """FENCE: NH's V1 on the step's cut set (NH itself takes every volume
    named on host 0 as cut, and at 1x group B is not)."""
    if cut is None:
        return line(UNKNOWN, ['no cut record in the step: the cut volumes are not known'])
    fails, unknowns, notes = [], [], []
    fence = cut['cut_ns'] + bound * 1e9
    end = cut['heal_inv']['mono_ns'] if cut['heal_inv'] is not None else None
    for vol in cut['volumes']:
        mine = [(i, c) for i, c in product_ops(recs) if i['volume'] == vol and i['verb'] in PROBE_VERBS and i['mono_ns'] > cut['inv']['mono_ns']
                and (end is None or i['mono_ns'] < end)]
        # By the invocation: an ok invoked before the fence and answered
        # after it is not FENCE's; one invoked at or after the fence is.
        before = [i for i, c in mine if i['mono_ns'] < fence and c is not None and c['outcome'] == 'ok']
        past = [(i, c) for i, c in mine if i['mono_ns'] >= fence]
        for i, c in past:
            if c is not None and c['outcome'] == 'ok':
                fails.append('%s: %s seq %d invoked %.3f s after the fence (the cut + the serving bound %g s) was answered ok'
                             % (vol, i['verb'], i['seq'], (i['mono_ns'] - fence) / 1e9, bound))
        if not any(i['verb'] == 'write' and is_probe(i) for i, _ in past):
            unknowns.append('%s: no probe write past its fence inside the cut: the fence not exercised (NH)' % vol)
            continue
        notes.append('%s: %d answered ok between the cut and the fence, %d past the fence' % (vol, len(before), len(past)))
    return combine(fails, unknowns, notes)


def cut_heal(cut):
    """The failover cell's recovery anchor: the ok completion of the heal
    the CUT line validates (cut_of: the first fault_restore of CUT_KEY after
    the step's cut), never another fault's restore (anchor_of's verb match).
    (None, why) when that heal has not completed ok."""
    hinv, hcomp = cut['heal_inv'], cut['heal_comp']
    if hinv is None:
        return None, 'no heal (fault_restore of %s) after the cut seq %d' % (CUT_KEY, cut['inv']['seq'])
    if hcomp is None or hcomp['outcome'] != 'ok':
        return None, "the cut's heal seq %d did not complete ok" % hinv['seq']
    return hcomp['mono_ns'], "the cut's heal (fault_restore of %s) ok seq %d" % (CUT_KEY, hcomp['seq'])


def fence_skip(recs, cut):
    """Whether an operation is the cut's to judge (FENCE and L4), not L3's: an
    operation of a cut volume invoked from the cut's invocation until the
    volume's first ok answer after the heal, at most RECOVERY_S after it (a
    fenced or restarting holder's answer carries no code)."""
    if cut is None:
        return None
    heal = cut_heal(cut)[0]
    until = {}
    for vol in cut['volumes']:
        if heal is None:
            until[vol] = None
            continue
        w = heal + RECOVERY_S * 1e9
        oks = [c['mono_ns'] for i, c in product_ops(recs) if i['volume'] == vol and c is not None and c['outcome'] == 'ok'
               and i['mono_ns'] > heal and c['mono_ns'] <= w]
        until[vol] = min(oks) if oks else w
    start = cut['inv']['mono_ns']

    def skip(i):
        if i['volume'] not in until or i['mono_ns'] < start:
            return False
        return until[i['volume']] is None or i['mono_ns'] < until[i['volume']]
    return skip


def heal_to_serve(recs, cut):
    """observations.heal_to_serve (never decides): per cut volume, the
    seconds from the heal's ok completion to the volume's first ok answer
    after it, and that answer's seq; null when none came in the history."""
    if cut is None or cut['heal_comp'] is None or cut['heal_comp']['outcome'] != 'ok':
        return {}
    heal = cut['heal_comp']['mono_ns']
    out = {}
    for vol in cut['volumes']:
        first = min(((c['mono_ns'], c['seq']) for i, c in product_ops(recs) if i['volume'] == vol and c is not None
                     and c['outcome'] == 'ok' and i['mono_ns'] > heal), default=None)
        out[vol] = None if first is None else {'seconds': round((first[0] - heal) / 1e9, 3), 'seq': first[1]}
    return out


LOG_STAMP = re.compile(r'^(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d)')


def regrant_busy_log(recs, step, lo, hi, logs):
    """observations.regrant_writer_busy_log: logs is {file name: text, or
    None when the file could not be read} of the holder log directory, a
    string naming why the directory could not be read, or None when none
    was given. A volume with an unreadable file, or with a busy line with no
    log stamp or a stamp that does not parse, is not_collected: its count
    would be partial."""
    vols = {}
    for i, _ in hc.operations(recs):
        server = (i.get('args') or {}).get('server')
        if i['verb'] in LAUNCH_VERBS and i.get('volume') and isinstance(server, str) and server:
            vols.setdefault(i['volume'], server)
    offs = sorted(r['from_wall_ns'] - r.get('from_mono_ns', r['mono_ns']) for r in recs
                  if isinstance(r.get('from_wall_ns'), int) and not isinstance(r.get('from_wall_ns'), bool))
    why = ('no holder log directory given' if logs is None else logs if isinstance(logs, str) else
           'no wall-clock anchor (from_wall_ns) in the history' if not offs else None)
    counts, missing, reasons = {}, [], []
    for vol, server in sorted(vols.items()):
        files = [] if why else [n for n in logs if re.fullmatch(re.escape(server) + r'\.\d+\.log', n)]
        bad = (None if why else 'no log file' if not files else
               'an unreadable log file' if any(logs[n] is None for n in files) else None)
        n = 0
        if not why and not bad:
            off = offs[len(offs) // 2]
            for name in files:
                for ln in logs[name].splitlines():
                    if REGRANT_BUSY not in ln:
                        continue
                    m = LOG_STAMP.match(ln)
                    if not m:
                        bad = 'a busy line with no log stamp'
                        break
                    try:
                        t = int(time.mktime(time.strptime(m.group(1), '%Y/%m/%d %H:%M:%S'))) * 10**9 - off
                    except (ValueError, OverflowError):
                        bad = 'a busy line whose stamp does not parse'
                        break
                    n += lo - 10**9 < t <= hi
                if bad:
                    break
        if why or bad:
            counts[vol] = 'not_collected'
            missing.append(vol)
            if bad:
                reasons.append('%s: %s' % (vol, bad))
            continue
        counts[vol] = n
    note = (why or ('; '.join(reasons) if reasons else "every launched volume's log read")) + \
        '; an observation, never a verdict input'
    return {step: counts, 'coverage': {'not_collected': missing, 'note': note}}


def l2_failover(recs, lo, hi, budgets, interval, cut):
    """L2 split: a cut volume's holder exits LEASE_EXPIRED_EXIT and is
    relaunched by its unit once per cut (the step's cut record lists them);
    a second relaunch is a FAIL. Any other exit, a bystander's included,
    needs a declared kill.

    Why once (R3a, chunk-backed holders only): the restarted chunk holder
    has no start-wait deadline until blockmaster's first reply
    (seaweed-block core/host/volume/master_wait.go:245-248 at d0504edd4,
    wired as the chunk start path), so it stays up waiting while the cut
    holds and does not exit again. A walstore holder burns its start limit
    instead (#13422, fixed in v1.1.4): a known issue, not this cell, which
    runs chunk-backed holders only."""
    fails, unknowns, notes = [], [], []
    vols = set(cut['volumes']) if cut else set()
    start = cut['inv']['mono_ns'] if cut else None
    heal = (cut['heal_comp'] or cut['heal_inv']) if cut else None
    end = heal['mono_ns'] if heal is not None else hi
    relaunched = {}
    for r in [r for r in recs if r['kind'] == 'observe' and r.get('verb') in EXIT_VERBS and lo <= r['mono_ns'] <= hi]:
        vol = exit_volume(r)
        status = (r.get('result') or {}).get('exit_status')
        last = process_events(recs, vol, r['mono_ns'])
        if last is not None and last[0] == 'kill':
            notes.append('exit of %s at seq %d after the declared kill seq %d' % (vol or '(no volume)', r['seq'], last[1]['seq']))
            continue
        # A relaunch is attributed by its exit's time (result.exit_ts, the
        # history's clock), never by when it was observed: units are read
        # in a batch just before the step's stop.
        # exit_ts is an estimate within exit_ts_u (the read's duration): an
        # exit whose window [exit_ts - u, exit_ts + u] holds the cut's
        # invocation or the heal, or that is later than its observation,
        # cannot be placed.
        ets = (r.get('result') or {}).get('exit_ts')
        u = (r.get('result') or {}).get('exit_ts_u')
        if vol in vols and r['verb'] == RELAUNCH_VERB and (not isinstance(ets, int) or isinstance(ets, bool) or not lo <= ets <= hi):
            unknowns.append('relaunch of cut volume %s at seq %d: exit_ts %r is not a time in the step, so the exit cannot be '
                            'placed against the cut' % (vol, r['seq'], ets))
            continue
        if vol in vols and r['verb'] == RELAUNCH_VERB and (not isinstance(u, int) or isinstance(u, bool) or u < 0):
            unknowns.append('relaunch of cut volume %s at seq %d: exit_ts_u %r is not a duration, so the exit cannot be '
                            'placed against the cut' % (vol, r['seq'], u))
            continue
        if vol in vols and r['verb'] == RELAUNCH_VERB and (ets > r['mono_ns'] or ets - u <= start <= ets + u or ets - u <= end <= ets + u):
            unknowns.append('relaunch of cut volume %s at seq %d: its exit (exit_ts %d, exit_ts_u %d, observed at %d) cannot be '
                            'placed against the cut (invoked %d, healed %d)' % (vol, r['seq'], ets, u, r['mono_ns'], start, end))
            continue
        if vol in vols and r['verb'] == RELAUNCH_VERB and start < ets <= end:
            if status != LEASE_EXPIRED_EXIT:
                fails.append('cut volume %s relaunched at seq %d after exit status %r, not the lease-expired exit %d'
                             % (vol, r['seq'], status, LEASE_EXPIRED_EXIT))
            elif vol in relaunched:
                fails.append('second relaunch of cut volume %s during the cut (seqs %d, %d): the restarted holder waits for '
                             'blockmaster, it does not exit again' % (vol, relaunched[vol], r['seq']))
            else:
                relaunched[vol] = r['seq']
                notes.append('cut volume %s: exit %d and its one declared relaunch at seq %d' % (vol, status, r['seq']))
            continue
        who = 'cut volume' if vol in vols else 'bystander'
        fails.append('process exit without a declared kill: %s %s %s seq %d, exit status %r' % (r['verb'], who, vol or '(no volume)', r['seq'], status))
    for vol in sorted(vols - set(relaunched)):
        notes.append('cut volume %s: no relaunch recorded in the step' % vol)
    f, u, n = resources(recs, lo, hi, budgets, interval, restarting=restart_gap(recs, cut, interval))
    return combine(fails + f, unknowns + u, notes + n)


def restart_gap(recs, cut, interval):
    """The failover cell's tolerance of a cut holder's unit restart gap: a
    holder sample read as stopped is restarting (not unread) only when (1)
    its own unit snapshot (one systemctl show with NRestarts and
    InvocationID) is activating/auto-restart, (2) the unit's exit record
    for its ledger pid is 75 and that pid is the one the holder's samples
    last saw running, (3) a unit_restart of that unit
    from that pid, to a new pid, has its exit (exit_ts +/- exit_ts_u) after
    the cut's invocation and by the heal, on a cut volume, and (4) the
    sample is no later than that exit + RestartSec + one sample interval.
    At most one gap per cut volume per cut. Returns a predicate giving the
    reason, or None."""
    if not cut or interval is None:
        return None
    vols = set(cut['volumes'])
    start = cut['inv']['mono_ns']
    heal = cut['heal_comp'] or cut['heal_inv']
    end = heal['mono_ns'] if heal is not None else None
    restarts = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == RELAUNCH_VERB]
    gap = {}

    def num(v):
        return isinstance(v, int) and not isinstance(v, bool)

    def last_seen(r):
        # The pid the holder's samples last saw running before r.
        res = r['result']
        seen = [x for x in recs if x['kind'] == 'observe' and x.get('verb') == 'resource_sample' and x['seq'] < r['seq']
                and (x.get('result') or {}).get('kind') == 'holder' and x['result'].get('holder') == res.get('holder')
                and x['result'].get('state') == 'active']
        return str(seen[-1]['result'].get('pid')) if seen else None

    def pred(r):
        res = r['result']
        u = res.get('unit')
        vol = res.get('volume')
        if res.get('state') != 'stopped' or vol not in vols or not isinstance(u, dict) or end is None:
            return None
        if u.get('active_state') != 'activating' or u.get('sub_state') != 'auto-restart':
            return None
        pid = u.get('ledger_pid')
        if not pid or u.get('exit_status') != LEASE_EXPIRED_EXIT or last_seen(r) != pid:
            return None
        for x in restarts:
            y = x.get('result') or {}
            ets, eu, rs = y.get('exit_ts'), y.get('exit_ts_u'), y.get('restart_sec')
            if exit_volume(x) != vol or y.get('unit') != u.get('name') or y.get('old_pid') != pid or not y.get('new_pid'):
                continue
            if y.get('exit_status') != LEASE_EXPIRED_EXIT or not (num(ets) and num(eu) and num(rs)) or eu < 0:
                continue
            if not (start < ets - eu and ets + eu <= end):
                continue
            if not ets - eu <= r['mono_ns'] <= ets + eu + rs * 10**9 + interval:
                continue
            # One gap per cut volume per cut: one exit, one unit invocation
            # and restart count (samples within one gap share them).
            if gap.setdefault(vol, (pid, u.get('n_restarts'), u.get('invocation_id'))) != (pid, u.get('n_restarts'), u.get('invocation_id')):
                return None
            return 'unit %s auto-restart after exit 75 of pid %s (unit_restart seq %d)' % (u.get('name'), pid, x['seq'])
        return None
    return pred


# --- the judge ---------------------------------------------------------------

def judge(lines, step, budgets, baseline_lines=None, recovery_from=None, product_dir=None, safety=run_safety, cell='snapshot',
          holder_logs=None, renewals=None):
    if step not in STEPS:
        raise ValueError('step %r: one of %s' % (step, ', '.join(STEPS)))
    if cell not in CELLS:
        raise ValueError('cell %r: one of %s' % (cell, ', '.join(CELLS)))
    applies = not (cell in ('capacity', 'failover', 'renewal') and step == BASELINE_STEP)
    names = tuple(n for n in LINES[1:] if applies or n != 'L4') + ((('U5',) if applies else ()) + ('START', 'VERSION') if cell == 'capacity' else ()) \
        + (('R1',) if cell == 'renewal' else ())
    if cell == 'failover':
        names += (('FENCE',) if applies else ()) + ('CUT',)
    missing = [k for k in BUDGET_KEYS if k not in budgets]
    if missing:
        raise ValueError('budgets lack: ' + ', '.join(missing))
    product_dir = product_dir or DEFAULT_PRODUCT
    out = {'step': step, 'cell': cell, 'lines': {}, 'observations': {}, 'outcomes_row_contradicted': []}
    if not applies and cell == 'capacity':
        out['not_applicable'] = {k: 'the capacity cell\'s baseline step: no fill and no store add (L1-L3 judged)' for k in ('L4', 'U5')}
    elif not applies and cell == 'failover':
        out['not_applicable'] = {k: 'the failover cell\'s baseline step: no cut (L1-L3 and CUT judged)' for k in ('L4', 'FENCE')}
    elif not applies:
        out['not_applicable'] = {'L4': 'the renewal cell\'s baseline step: it measures (L1-L3 and R1 judged)'}
    try:
        recs = hc.read_history(lines)
        out['lines']['L1'] = l1(recs, safety, step)
    except (hc.Malformed, KeyError, TypeError) as e:
        out['lines']['L1'] = line(UNKNOWN, ['safety not judged: the history does not read: %r' % (e,)])
    try:
        recs = hc.read_history(lines)
        if not recs or recs[-1]['kind'] != 'end':
            raise Unjudged('the history has no end record')
        lo, hi = step_window(recs, step)
        baseline = None
        if step == LATENCY_STEP:
            brecs = hc.read_history(baseline_lines) if baseline_lines is not None else recs
            try:
                baseline = (brecs, step_window(brecs, BASELINE_STEP))
            except Unjudged:
                baseline = None
        rows = load_outcomes(product_dir)
        series = probe_series(recs, hi)
        interval = sample_interval(recs, hi)
        out['window'] = [lo, hi]
        starts = {}
        cut = cut_of(recs, lo, hi) if cell == 'failover' else None
        if cell == 'failover':
            out['lines']['CUT'] = cut_line(recs, lo, hi, step, cut)
            out['lines']['L2'] = l2_failover(recs, lo, hi, budgets, interval, cut)
        else:
            out['lines']['L2'] = l2(recs, lo, hi, budgets, interval, cell, starts)
        known = [] if cell == 'failover' else None
        out['lines']['L3'] = l3(recs, lo, hi, step, rows, baseline, out['outcomes_row_contradicted'],
                                fence_skip(recs, cut) if cell == 'failover' and applies else None, known,
                                product_dir=product_dir)
        if known is not None:
            out['known_issues'] = {'regrant_writer_busy': {'count': len(known), 'seqs': known}}
        if cell == 'renewal':
            if renewals is None:
                raise Unjudged('the renewal cell needs the step\'s renewer records (--renewals)')
            rs = read_renewals(renewals)
            _, stop, _ = renewal_span(rs)
            known_r = []
            f, n = renewal_answers(rs, rows, stop, known_r)
            out['lines']['L3'] = merge_line(out['lines']['L3'], f, n)
            if known_r and out['lines']['L3']['verdict'] == PASS:
                # Never PASS with the known issue counted: the line failed on it alone.
                out['lines']['L3']['verdict'] = KNOWN_ISSUE
            # The renewer's records carry no history seq: the indices of the
            # step's renewal records instead.
            out['known_issues'] = {'regrant_writer_busy': {'count': len(known_r), 'renewal_records': known_r}}
            out['lines']['R1'] = r1(rs)
            out['observations']['renewal'] = renewal_observation(rs)
        w = hi
        room = None
        if applies and cell == 'capacity':
            room = room_at_start(recs, lo)
            out['room_at_start'] = {k: room[k] for k in ('state', 'writable', 'free', 'max', 'seq') if k in room}
        if applies and cell == 'failover':
            if cut is None:
                out['lines']['L4'], w = line(UNKNOWN, ['no cut record in the step: the cut volumes are not known']), None
            else:
                out['lines']['L4'], w = l4(recs, lo, hi, recovery_from, series, cell, only=cut['volumes'], anchor_at=cut_heal(cut))
            out['lines']['FENCE'] = fence_line(recs, cut, serving_bound(product_dir))
            out['observations']['heal_to_serve'] = heal_to_serve(recs, cut)
        if cell == 'failover':
            out['observations']['regrant_writer_busy_log'] = regrant_busy_log(recs, step, lo, hi, holder_logs)
        elif applies:
            out['lines']['L4'], w = l4(recs, lo, hi, recovery_from, series, cell, room=room)
        if cell == 'capacity':
            if applies:
                out['lines']['U5'] = u5(recs, lo, w, room)
            out['lines']['START'] = start_rule(recs, starts)
            out['lines']['VERSION'] = version_line(recs)
        out['observations']['busy'] = busy(recs, lo, hi)
        out['lines']['COVERAGE'] = coverage(recs, lo, w if w is not None else hi, series, interval)
    except (Unjudged, hc.Malformed) as e:
        for name in names:
            out['lines'][name] = line(UNKNOWN, ['not judged: %s' % e])
    except (KeyError, TypeError) as e:
        for name in names:
            out['lines'][name] = line(UNKNOWN, ['a record without a field the judge needs: %r' % (e,)])
    out['verdict'] = worst(v['verdict'] for v in out['lines'].values())
    if out['verdict'] == KNOWN_ISSUE:
        out['summary'] = KNOWN_ISSUE_SUMMARY
    return out


def main(argv):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument('history')
    ap.add_argument('--step', required=True)
    ap.add_argument('--budgets', required=True)
    ap.add_argument('--baseline-history', help='the baseline step\'s history, when it is not in HISTORY')
    ap.add_argument('--recovery-from', help='the verb whose first ok completion in the step starts L4\'s clock (default: the stop record)')
    ap.add_argument('--product', default=DEFAULT_PRODUCT, help='the product description directory (checks.json, outcomes.json)')
    ap.add_argument('--cell', default='snapshot', help='snapshot (L-8, the default), capacity (L-7: L4 on the next cut, the U5 line), failover (L-6: L2 split into cut volumes and bystanders, L4 on the cut volumes, the CUT and FENCE lines) '
                    'or renewal (L-3: --renewals, the R1 line)')
    ap.add_argument('--renewals', help='the renewal cell: the step\'s renewer records (v3renew --out)')
    ap.add_argument('--holder-logs', help='the failover cell: the holder log directory (SERVER.NS.log files), for the '
                    'regrant_writer_busy_log observation only')
    a = ap.parse_args(argv)
    # The holder logs feed an observation only: a read failure is recorded
    # as not_collected there, never an exit of this tool.
    logs = None
    if a.holder_logs and os.path.isdir(a.holder_logs):
        try:
            names = os.listdir(a.holder_logs)
        except OSError as e:
            logs = 'the holder log directory could not be listed (%s)' % type(e).__name__
        else:
            logs = {}
            for n in names:
                if n.endswith('.log'):
                    try:
                        with open(os.path.join(a.holder_logs, n), encoding='utf-8', errors='replace') as f:
                            logs[n] = f.read()
                    except OSError:
                        logs[n] = None
    with open(a.budgets, encoding='utf-8') as f:
        budgets = json.load(f)
    hc.load_product(a.product)
    with open(a.history, encoding='utf-8') as f:
        lines = f.read().splitlines()
    base = None
    if a.baseline_history:
        with open(a.baseline_history, encoding='utf-8') as f:
            base = f.read().splitlines()
    ren = None
    if a.renewals:
        with open(a.renewals, encoding='utf-8') as f:
            ren = f.read().splitlines()
    try:
        out = judge(lines, a.step, budgets, baseline_lines=base, recovery_from=a.recovery_from, product_dir=a.product, cell=a.cell,
                    holder_logs=logs, renewals=ren)
    except ValueError as e:
        print(str(e), file=sys.stderr)
        return 2
    print(json.dumps(out, sort_keys=True))
    return {PASS: 0, FAIL: 1, UNKNOWN: 3, KNOWN_ISSUE: 4}[out['verdict']]


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
