"""The soak verdict: one class for a run of the 24 h block soak, PASS, FAIL,
UNKNOWN or INVALID, with its reasons, from the run's history, the checkers'
JSON (history_check.py --json) and the exit statuses of the run's owned
start and teardown steps.

python3 -I soak_verdict.py HISTORY.jsonl[.gz] --checks CHECKS.json
    --checkers C0,C1,... --window SECONDS --gap-limit SECONDS
    --untyped-share FRACTION --expectations TABLE.json --sampler-streams "STREAMS"
    --session-volume NAME [--load-volume NAME]
    [--start-rc FILE]... [--teardown-rc FILE]... [--rg-short] [--json OUT]

--rg-short is the 1 h smoke row's (RG_SHORT_LINE below): RG reported, not deciding.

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
      consecutive observations of the history (observe records only, not
      the generator's own gen_* records and not a sample that read nothing:
      operations alone never cover a gap in what was observed), and of each
      sampler series (the
      resource_sample records of one kind: holder, volume, store, master; a
      sample whose state is "unread" is no observation, and a ledger sample
      records a failed enumeration, so it is none either), the window's
      start and end counting as its bounds: a gap above the limit, or a
      last observation more than the limit before the window's end, is
      not met. The scenario declares its sampler streams
      (--sampler-streams, required): "kind" (every sample of that kind),
      "kind@N" (slots 0..N-1, each its own stream by the sample's slot) or
      "kind:field" (one stream per value of the sample's field, IDENT_FIELDS:
      holder:holder is one stream per holder, owed from its first sample
      to its last, readable or not, since the sampler names every holder it
      expects each sweep and records it unread when it cannot read it: one
      read holder never covers another); a declared stream with no readable
      sample in the window is not met, named ("volume slot 1", "holder
      blockvolume-h2"), and so is a slot's or an identity's gap above the
      limit. Each of the soak's activities (ACTIVITIES: the generator,
      the session, the sampler) must write its end record no earlier than
      the limit before the window's end; an end record missing, or one
      earlier, is not met (its typed stop said). A history that does not
      parse whole, or has no end record, is not met (nothing is judged
      from a file that cannot be read whole).
  V2  Expectations derived from model rows. Every generated operation
      carries its expected outcome class from a product rule row. Read
      here against the expectation table (--expectations, the runner's
      packs/v3block/product/expectations.json: rows {id, expect, codes,
      env, facts, proposed, ...}). The table absent or unreadable: not met
      ("no expectation table"; the expectation source is unverified). A
      product invoke (an op whose module is not the runner's,
      RUNNER_MODULES) is exempt from a row only positively: on the session's
      declared volume (--session-volume; its setup and checkpoints, counted
      not_generated), or on the steady load's declared volume (--load-volume,
      the scenario's v3_capacity_load: its setup, writes and cuts, counted
      not_generated). A load volume that is the session's is refused; one any
      invoke with a row names is the generator's, not met (a scenario
      defect). The load volume's answers are judged by V2 alone: tallied by
      verb and outcome (load_volume_outcomes; load_volume_ran: its ok cuts,
      the last of them and the history's end), and
      an answer other than ok, or a refusal with a code a row of its verb
      declares env, or a call never answered, is UNKNOWN, named. Every other
      product invoke, anywhere in the history,
      is the generator's and must carry args.expect_row
      (EXPECT_ROW_FIELD), and every invoke that carries one must name a row
      of the table, not marked proposed false, whose action lists the
      invoke's verb: a row missing, unknown, not proposed or for another
      action (a write tagged observe.volume) is not met (a generator
      defect), counted and the first few named. Then each op with a valid
      row is judged against it:
        - inside when its outcome is one of the row's expect (ok, refused,
          refused_effect; not_ok admits every answer not ok, unknown an
          unknown, observe every answer) and, for a refusal, its
          result.code is one of the row's codes;
        - or when its code is one of the row's env classes (env, and any
          code named in expect) within its bound (ENV bounds):
          a snapshot delete answered layout_busy by a holder in its startup
          wait (busy_startup_wait: the same holder process before and after,
          no cut attempt, dirty chunks before, no pass and no list-advance
          across it, placed "did not") is inside with no time bound and no
          answer cap: a restarted holder with dirty data holds every pass
          until its first cut attempt or one maintenance interval.
          Otherwise layout_busy / queue_full only once the same operation settles
          them (BUSY_CODES: a busy answer is inside only when a later ok
          answers the same operation, the same volume, verb and target
          (args.name, the snapshot) and request id when one is given, the
          sequence at most BUSY_MAX_ANSWERS answers and the ok within
          BUSY_MAX_S of its first busy answer; an unknown or a refusal for
          it, an ok for another target or request, a late ok, more answers,
          or no answer at all (the runner re-issues a busy answer at most
          three times: an exhausted sequence is never credited for want of
          a fourth) is not env: an L2 stuck-intent finding, FAIL if the row
          says so (stuck_fail), else UNKNOWN); remote_full until the first remote_full +
          FULL_TOLERANCE_S; remote_unavailable while the op overlaps a
          master-fault window (a runner kill or restart of the master,
          MASTER_PROCESS: from the fault's invoke to its restart's
          completion; open to the history's end with no restart);
          cut_stalled only when settled by its request id (STALL_CODE: a
          later completion of the same action on the same volume with the
          same request id, REQUEST_ARGS, answers ok or one of the row's
          codes; never settled: UNKNOWN, "cut_stalled not settled by its
          request id"). An env class with no bound here (BOUNDED_ENV) is
          refused by the table check: V2 not met, "env class X has no
          bound" (INVALID);
        - an unknown with no code is never inside a row and never a V2
          FAIL: it counts in V5;
        - anything else is outside: a product FAIL (the expectation came
          from a rule row), naming the op seq, row, expected and observed.
      A row whose facts name a run fact the history does not record
      (lease: run_header workspace_ttl_ns and workspace_max_clock_skew_ns;
      guard: a chunk usage observation's chunk.metadata_guard; retention:
      run_header retention, for the run or per volume) is UNKNOWN for that
      op, and the missing facts are named, per fact with a count. The
      outage write row (OUTAGE_ROW): an ok completing after its master
      outage's start (the fault's invoke) + H + OUTAGE_SLACK_S, H =
      min(TTL, TTL - skew/2), is FAIL (served past its lease).
  V3  The soak's own resources are budgeted; reaching one ends the run as
      INVALID with a typed stop. Read here: the capacity preflight's record
      (capacity_preflight; refused true: not met; missing, refused not
      exactly false, or resources not a non-empty list whose every entry
      is ok true: not shown), and every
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
  CK  The session's checkpoint coverage (mode every only; a per_step
      session is judged by its own records, "not judged" here). An ok
      checkpoint is a checkpoint_cycle record whose outcome is ok. G, the
      allowed gap, is the session's own cycle bound plus one interval: its
      recorded cycle_bound_seconds (session_end, else its first record,
      session_isolation) plus interval_seconds. A history recorded before
      the session wrote the bound is judged only on an explicit supplied
      bound (--session-cycle-bound SECONDS with
      --session-cycle-bound-commit, the runner commit it was derived at),
      printed as supplied with that commit; a recorded bound wins. Without
      either, the spans are UNKNOWN, never judged against a number written
      here. The two failures that need no G (the cap run, the stop) are
      judged first: a FAIL there is FAIL with or without the bound or
      session_end. FAIL when, from the
      session's first step (its first session_step) to the end of its plan
      (plus plan_seconds), some span longer than G holds no ok checkpoint
      (start to the first, between two, the last to the plan's end); when
      checkpoint_skipped with reason "snapshot cap" is recorded on more
      than two consecutive ticks; when session_end's stopped_by is not
      "planned duration". A FAIL here is a finding (with the checkers'
      FAILs); an UNKNOWN with their UNKNOWNs. Reported always: ok
      checkpoints per hour of the plan (least, median), skips by reason,
      the first and last ok checkpoint (hours from the first step), and the
      covered share of the plan (the plan less every span longer than G,
      over the plan).
  V4  Owned teardown. The run clears what it owns; a teardown that fails
      leaves the next run INVALID until it is cleaned. Read here: the exit
      status each owned step wrote to its file (--teardown-rc: the busy
      mount's unmount and the ownership teardown; --start-rc: the start's
      preflight, which refuses on a leftover of an earlier run). A status
      not 0 is not met; a file missing or not a number, or no file declared,
      is not shown. And the owned cgroup proof (cgroup_end): none is not
      shown; one whose outcome is not ok, with a live leaf, or with the
      run's subtree not read (subtree_unknown) is not met, whatever the
      exit statuses say. And the daemon leaf's end (cgroup_daemons_end),
      once the cgroup start names a daemon leaf or an end is recorded:
      none is not shown; one not ok, with members left, or of a leaf
      other than the one named is not met. A history whose start names
      none and that records no end (a runner before the daemon leaf) says
      so in V4's daemon_leaf field, unless --require-daemon-leaf (the live
      soak's) makes the proof required: then exactly one leaf is named, and
      its end is ok, settled, empty, of that leaf and recorded after the
      start that named it. And the operation leaves (each typed
      operation's command in a leaf of its own), under the same flag or
      once the cgroup end carries their account or an end is recorded: the
      last cgroup_end carries op_leaves, op_leaf_ends and op_leaves_left,
      and one op_leaf_end per end (else not shown); none left, every leaf
      ended, every end ok and, at rc, with nothing killed (else not met).
  V5  Typed observation. Every terminal state the run observes is typed;
      untyped terminal states above the declared share (--untyped-share)
      make the run UNKNOWN. The terminal states counted: every unit_restart
      (a holder that exited by itself, relaunched by the unit), typed by
      the restart table below, and every product operation completed not ok
      (refused, refused_effect, unknown), typed when its result carries a
      code. An ok completion is typed by its outcome and is not counted.
      A completion not ok later than the first remote_full + FULL_TOLERANCE_S
      is the environment's (V3) and is not counted (excluded_after_full).
      The share is untyped / counted (0 when none). A unit_restart is
      typed by the restart table (attribute_restarts): its reason is the
      holder's last-exit record (the unit reads it, unit_restart.reason);
      a master-fault window is one ok kill of the blockmaster and the ok
      restart of that same kill (master_windows); no stamp is read from a
      refused, failed or unanswered invoke. When the run header declares
      master_answering_version >= 1 or either probe record is present,
      it needs master_answering and realized_outage joined on the
      kill_seq and the same restart_seq, the realized_outage 'observed',
      and runs from its kill_mono_ns to the answering_mono_ns +
      MASTER_ANSWERING_SLACK_S (1 s, provisional); without such a pair it
      opens none. A legacy history with neither declaration nor probe record
      pairs the ok kill with the first ok restart after it, no other kill between, and runs
      to that restart's completion + MASTER_EXIT_SLACK_S (8 s,
      unmeasured). Many to one; the
      slack each window used is printed. A reason outside the 75 class: typed by it. A
      master-explained reason (MASTER_REASONS) with exit 75 inside a
      window: typed. The same outside every window: UNKNOWN, named (the
      renewal signal). Another 75-class reason: UNKNOWN. No reason, exit
      75, inside a window: typed, "window, no record", counted and named.
      No reason otherwise: UNKNOWN. Every attributed exit names its fault's
      seq in the reasons. An untyped unit_restart has no tolerance of its
      own: not met, whatever the share. Lease-fence attribution is
      reported (lease_fence_attribution): UNKNOWN by rule whenever a
      unit_restart is untyped by the table.

The checkers (--checkers, the scenario's deciding set, judged from --checks)
must hold every REQUIRED_CHECKERS checker (the soak's set, SOAK_CHECKERS,
and the safety set but for NOT_REQUIRED, each with its reason: VF, the
generator issuing no store verify): a list that lacks one is INVALID (an
-env could shrink the set to a PASS). A longer list is judged whole. They
are of two classes. The safety set (SAFETY_CHECKERS: DUR, VF, C1) judges
what the product must never do whatever the run's resources: an
acknowledged write lost, a read that does not verify, a write not
linearizable. The others are answer-class (C0-style: an answer outside its
class), which a full store or a leftover holder can cause. Each checker:
a named checker missing from the file, blocked, UNKNOWN or any other verdict
(KNOWN_ISSUE among them) is UNKNOWN; a
FAIL whose findings are coverage only (fail_kind "coverage": the history
lacks what is needed to judge) shows no rule violated, so it is UNKNOWN,
never FAIL; any other FAIL is a violation shown by a typed record: FAIL.
With no expectation table (V2's source unverified) a violation cannot be
told from a generator's hand-written expectation, so each is reported
"FAIL (expectation source unverified)".

The class (the soak model: PASS when V1-V5 hold, no rule is violated and
every CAP trend is inside its budget (RG judges the trends: a checker);
FAIL when a rule row is violated, shown by a typed record; UNKNOWN when V1
or V5 is not met; INVALID when V2, V3 or V4 is not met). A V2 row FAIL (an
answer outside its row) is an answer-class finding, with the checkers'
answer-class FAILs; a V2 row UNKNOWN (a fact not recorded, a stuck intent)
is with the checkers' UNKNOWNs. The spec gives each class its own trigger,
so more than one can hold; the precedence is safety FAIL > INVALID > FAIL >
UNKNOWN > PASS, for these reasons:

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
  - V2 not met for want of a table (the expectation source unverified) is
    the one INVALID that does not outrank FAIL: V2's text classifies each
    outside-class answer (FAIL with a rule row, INVALID without), and with
    no table neither can be shown, so a violation stays FAIL, qualified.
    With no violation it is INVALID: a run is never PASS without its
    expectations from rule rows. V2 not met by a generator defect (a row
    missing, unknown or not proposed) is INVALID like V3 and V4.

Output (--json): verdict, reasons (each prefixed by its condition or
checker), conditions (V1-V5: status met / not met / not shown / not judged,
the class a failure gives, and the condition's numbers; V2 also its
source when not met, its rows judged inside / fail / unknown, the facts
missing with their counts), checkers (each
named checker's verdict as read and as counted), product_findings, inputs.
"""
import argparse
import datetime
import gzip
import hashlib
import json
import os
import re
import sys

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import history_check as hc  # noqa: E402  (unit_timing)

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
# CK, the session's checkpoint coverage: the records it reads, the mode it
# judges, the planned stop, the cap's skip reason and how many consecutive
# ticks of it are inside.
CK_VERBS = ('session_isolation', 'session_step', 'checkpoint_cycle', 'checkpoint_skipped', 'session_end')
CK_MODE = 'every'
CK_PLANNED = 'planned duration'
CK_CAP_REASON = 'snapshot cap'
CK_CAP_MAX_RUN = 2
PREFLIGHT_VERB = 'capacity_preflight'
UNIT_RESTART_VERB = 'unit_restart'
# A holder's exit after a runner restart of the blockmaster: status 75 (the
# holder's exit when its master connection is lost), within the master-fault
# window or this many seconds after the master restart completed, used only
# for legacy histories without probe support. Unmeasured: soak 3 (24 h,
# 323 master restarts) had 968 of 1002 relaunched exits within 5 s of a
# restart completion and its latest at 7.141 s; 8 s covers that maximum, with
# no margin derived from it. A wider slack types more exits: it is never
# widened for margin.
MASTER_EXIT_SLACK_S = 8
MASTER_EXIT_STATUS = 75
# With the master's answering probe in the history (an observe
# master_answering after the master restart's invoke: the master answered an
# RPC at its mono_ns), a window ends at it + this slack instead of the
# restart's completion + MASTER_EXIT_SLACK_S.
# Provisional, to be measured on the first run with the probe.
MASTER_ANSWERING_SLACK_S = 1
MASTER_ANSWERING_VERB = 'master_answering'
# The probe's outage record: status 'observed', or 'unknown' (the restart
# did not show an answering master), which opens no window.
REALIZED_OUTAGE_VERB = 'realized_outage'
# The holder's 75-class last-exit reasons a master fault explains (the
# product's registry, cmd/blockvolume/last_exit.go): inside a master-fault
# window they are typed by it; outside every window (lease_expired with the
# master up, say) they are UNKNOWN, named: the renewal signal a soak must
# surface. The other 75-class reasons (the store's) are not explained by a
# master fault and are UNKNOWN.
MASTER_REASONS = ('lease_expired', 'revoke_ack_unconfirmed', 'assignment_timeout', 'volume_record_unavailable')
# 75-class reasons the product also gives for causes other than the master
# (a store HEAD timeout, an unavailable filer, a version check): UNKNOWN
# inside a master window too, unless a declared fault of their kind explains
# them (none is declared yet).
AMBIGUOUS_REASONS = ('startup_probe_timeout', 'remote_unavailable', 'master_too_old')
# The product's exit-reason registry, whole, with the status class of each
# reason: holderExitReasons in seaweed-block/cmd/blockvolume/last_exit.go of
# seaweedfs/seaweedfs at REASON_REGISTRY_SHA, copied verbatim (a test pins
# the copy). A proven reason types an exit only with its own class; an
# unlisted reason, or one with another code, is UNKNOWN. MASTER_REASONS and
# AMBIGUOUS_REASONS are the window subsets of its 75 class.
REASON_REGISTRY_SHA = '9ff48ab883f9ab49299c85b0a0a65080038abe9b'
REASON_CODES = {
    # exit 0
    'completed': 0, 'signal': 0, 'released': 0,
    # exit 1
    'profile_start_failed': 1, 'master_tls_failed': 1, 'host_open_failed': 1, 'status_start_failed': 1,
    'provider_open_failed': 1, 'replica_floor_failed': 1, 'storage_open_failed': 1, 'replication_store_missing': 1,
    'replication_profile_failed': 1, 'peer_hook_failed': 1, 'probe_config_failed': 1, 'probe_start_failed': 1,
    'replica_listener_failed': 1, 'frontend_geometry_failed': 1, 'iscsi_start_failed': 1,
    'rdma_preflight_failed': 1, 'nvme_start_failed': 1, 'ublk_start_failed': 1, 'rdma_port_conflict': 1,
    'rdma_subsystem_conflict': 1, 'rdma_bind_address_unassigned': 1, 'rdma_target_permission_denied': 1,
    'rdma_target_start_failed': 1, 'nvmet_rdma_module_missing': 1, 'nbd_module_missing': 1,
    'rdma_device_missing': 1, 'rdma_bind_address_invalid': 1, 'configfs_missing': 1,
    'nvme_rdma_transport_unsupported': 1, 'nvme_rdma_listener_disabled': 1, 'host_close_failed': 1,
    'process_failed': 1,
    # exit 2
    'invalid_arguments': 2, 'invalid_logging': 2,
    # exit 74
    'durability_unknown': 74,
    # exit 75
    'master_too_old': 75, 'store_record_unreadable': 75, 'volume_not_listed': 75, 'revoke_ack_unconfirmed': 75,
    'lease_expired': 75, 'assignment_timeout': 75, 'volume_record_unavailable': 75, 'remote_full': 75,
    'startup_probe_timeout': 75, 'remote_unavailable': 75,
    # exit 78
    'store_format_newer': 78, 'store_lost': 78, 'superseded': 78, 'head_fenced': 78, 'layout_identity_mismatch': 78,
    'head_newer_version': 78, 'moved': 78, 'deleted': 78, 'geometry_refused': 78, 'missing_local_root': 78,
    # exit 79
    'revoked': 79,
}
# The answer outcomes a completion may carry.
OUTCOMES = ('ok', 'refused', 'refused_effect', 'unknown')
EXIT_REASON_FIELD = 'reason'
EXPECT_ROW_FIELD = 'expect_row'
RUNNER_MODULES = ('Env', 'Runner')
# V2: the answer classes an expect names (the rest of its words are codes,
# env classes), the env bounds and the run facts a row may depend on.
OUTCOME_WORDS = ('ok', 'refused', 'refused_effect', 'unknown', 'not_ok', 'observe')
NOT_OK = ('refused', 'refused_effect', 'unknown')
BUSY_CODES = ('layout_busy', 'queue_full')
BUSY_MAX_ANSWERS = 3
BUSY_MAX_S = 600
UNAVAILABLE_CODE = 'remote_unavailable'
CREATE_OUTAGE_CODES = ('Unavailable', 'DeadlineExceeded')
STALL_CODE = 'cut_stalled'
REQUEST_ARGS = ('request', 'request_id')
BOUNDED_ENV = BUSY_CODES + CREATE_OUTAGE_CODES + ('remote_full', UNAVAILABLE_CODE, STALL_CODE)
# A row's rerun_codes: refusals the product's own procedure answers with a
# rerun of the same request id (a delete refused "live until T" by the lease
# barrier, core/authority/workspace.go:485-498). Such a refusal is inside
# only when an ok on the same request id follows and its "live until T" is
# after the invoke (the harness sent it early: a harness gap, counted); one
# refused past its own T is a product finding (FAIL).
LIVE_UNTIL = re.compile(r'live until (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z')
DELETE_REPLAY_AFTER = re.compile(r'not_admitted: retry the same --request-id after (\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?Z')
DELETE_REPLAY_PERIOD_S = 3  # packs/v3block/product/actions.json, v3_op_delete replay
# A busy snapshot delete answered by a holder in its startup wait stays
# exempt across a runner kill and restart of that holder when the new holder
# is in its own startup wait, at most this many times per snapshot delete
# (volume, snapshot name): each restart starts one more wait; the next
# answer that spans a restart is judged by the ordinary rule.
STARTUP_RESTARTS_MAX = 2
HOLDER_PROCESS = 'blockvolume'
MASTER_PROCESS = 'blockmaster'
MASTER_FAULT_VERBS = ('kill', 'restart')
OUTAGE_ROW = 'fault.outage_write'
OUTAGE_SLACK_S = 2
HEADER_VERB = 'run_header'
LEASE_FIELDS = ('workspace_ttl_ns', 'workspace_max_clock_skew_ns')
RETENTION_FIELD = 'retention'
GUARD_VERBS = ('v3_op_chunk_usage', 'chunk_usage')
FACT_RECORD = {'lease': 'run_header %s and %s' % LEASE_FIELDS,
               'guard': 'a chunk usage observation (%s) with chunk.metadata_guard' % GUARD_VERBS[0],
               'retention': 'run_header %s (for the run or per volume)' % RETENTION_FIELD}
MAX_NAMED = 5
CLASS_OF = {'V1': 'UNKNOWN', 'V2': 'INVALID', 'V3': 'INVALID', 'V4': 'INVALID', 'V5': 'UNKNOWN'}
MAX_LISTED = 20
# The checkers whose violation is FAIL whatever V1-V5 say: a budget stop or
# a leftover never excuses a lost acknowledged write, a read that does not
# verify or a non-linearizable write. Every other checker is answer-class
# and yields to INVALID.
SAFETY_CHECKERS = ('DUR', 'VF', 'C1')
# The soak's deciding set (soak-24h.yaml env checkers). The verdict refuses
# (INVALID) a --checkers list that lacks any of REQUIRED_CHECKERS: a list
# shrunk by -env would judge less than the soak claims.
SOAK_CHECKERS = ('C0', 'C1', 'C2', 'C3', 'C5', 'C6', 'C7', 'DUR', 'MO', 'RG')
# A safety checker the soak does not require, with the reason.
NOT_REQUIRED = {'VF': 'the soak generator issues no store verify (its weights draw none), so VF would read not exercised; '
                      'what a read returns is judged by DUR (acknowledged writes read back) and C1'}
REQUIRED_CHECKERS = tuple(sorted(set(SOAK_CHECKERS) | (set(SAFETY_CHECKERS) - set(NOT_REQUIRED))))
# The 1 h smoke row (--rg-short, soak-24h.yaml env rg_short): RG judges a
# series only with RG_MIN_POINTS points over RG_MIN_SPAN_H hours after its
# RG_WARMUP_H warm-up (history_check.py), so a run shorter than both can never
# PASS RG. In that row RG leaves the deciding set but still runs, and its
# answer is checked: UNKNOWN only because every series' span after the
# warm-up is below RG_MIN_SPAN_H. Any other RG answer (absent, capped, a series
# name with no series, a series short on points with the span long enough,
# an unread value, an uncovered owner, no sample, FAIL, PASS) fails the row:
# soak 4 would meet the same 24 h later. The row reports RG_SHORT_LINE, never
# PASS for RG and never growth evidence. Refused on a window RG can judge.
RG_SHORT_LINE = 'RG: not judgeable at 1 h (by design; judged in soak 4)'
RG_SHORT_MAX_WINDOW_S = (hc.RG_WARMUP_H + hc.RG_MIN_SPAN_H) * 3600
RG_SHORT_COVERAGE = re.compile(r'^no (\S+) series with enough samples to judge: RG never PASSes on too few samples$')
RG_SHORT_NOTE = re.compile(r'^(\S+) (.+): (\d+) sample\(s\) over ([0-9.]+) h after its [0-9.]+ h warm-up: '
                           r'fewer than RG judges \(\d+ over [0-9.]+ h\): not judged$')
RG_SHORT_COVERAGE_KEYS = ('not_covered', 'reported', 'load', 'store_cap', 'capped', 'uncovered', 'unread')
GEN_CLIENT = 'gen'
# The sample fields a "kind:field" sampler stream keys its identities by.
IDENT_FIELDS = ('holder', 'server', 'volume', 'name')
CGROUP_END_VERB = 'cgroup_end'
# The run's cgroup start (it names the run's daemon leaf, result.daemon_leaf)
# and that leaf's end after the ownership teardown.
CGROUP_START_VERB = 'cgroup_start'
CGROUP_DAEMONS_END_VERB = 'cgroup_daemons_end'
# One typed operation's leaf ended (at its rc, its deadline or a failed
# launch): the runner places each operation's command in a leaf of its own.
OP_LEAF_END_VERB = 'op_leaf_end'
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
        self.seconds = set()          # every observation's second (OBSERVATION: no invoke, completion or proposal)
        self.series = {}              # sample kind -> the seconds of its readable samples
        self.slot_series = {}         # (sample kind, slot) -> the seconds of its readable samples
        self.cgroup_ends = []         # cgroup_end records (the owned cgroup proof)
        self.cgroup_starts = []       # cgroup_start records (the daemon leaf they name)
        self.daemons_ends = []        # cgroup_daemons_end records (the daemon leaf's end)
        self.op_leaf_ends = []        # op_leaf_end records (each operation leaf's end)
        self.ident_all = {}           # (sample kind, field, value) -> the seconds of every sample naming it (IDENT_FIELDS)
        self.ident_read = {}          # (sample kind, field, value) -> the seconds of its readable samples
        self.v2_volume_records = {}   # volume -> observations and operations for typed busy placement
        self.v2_targets = {}          # seq -> the target a product invoke names (args.name: the snapshot, for a delete)
        self.ends = {}                # end verb -> (second, record)
        self.gen_stops = []           # gen_stop records
        self.preflight = None
        self.invokes = 0
        self.restarts = 0
        self.restarts_untyped = 0
        self.not_ok = []              # (mono_ns, typed, seq, verb, outcome) of product completions not ok
        self.first_full = None        # (mono_ns, seq) of the first remote_full answer
        self.store_stop = None        # (mono_ns, seq, verb) of the earliest store-capacity stop
        self.invoke_ns = []           # mono_ns of every product invoke
        self.exclude_after = None     # mono_ns past which a completion not ok is not counted (V5)
        self.v2_invokes = {}          # seq -> (mono_ns, verb, volume, expect_row) of every product invoke
        self.v2_requests = {}         # seq -> the request id of a product invoke (REQUEST_ARGS)
        self.v2_completions = []      # (mono_ns, of, seq, outcome, code) of every product completion
        self.v2_live_until = {}       # invoke seq -> the wall ns of "live until T" in its refusal's detail
        self.wall_anchors = []        # (mono_ns, wall_ns) pairs the records carry (from_mono_ns, from_wall_ns)
        self.holder_kills = {}        # volume -> [(kill invoke seq, restart invoke seq or None)] of its holder
        self.master_faults = []       # [start ns, end ns or None, the first invoke's seq] of each master-fault span
        self.first_ns = self.last_ns = None   # the history's first and last record times
        # The restart table's evidence, kept raw and parsed once, strictly, at
        # judgement (ingest_evidence): blockmaster kill/restart invokes, every
        # completion that names a seq, the probe's records, the unit_restarts.
        self.ev_invokes = []          # (index, record) of each blockmaster kill/restart invoke
        self.ev_completes = []        # (index, of, seq, op, verb, outcome, mono_ns) of each completion
        self.ev_probes = []           # (index, record) of each master_answering / realized_outage
        self.ev_units = []            # (index, record) of each unit_restart
        self.require_probe_pair = False  # declared capability or a probe record in the history
        self._seqs, self.dup_seqs = set(), set()
        self._n = 0                   # records read
        self.unit_restarts = []       # (exit mono_ns, exit_status, seq, volume, reason) of each unit_restart
        self._master_restarts = set() # seqs of master restart invokes (their completion ends the window)
        self.header = {}              # the run_header fields (the later record wins)
        self.guard_seen = False       # a chunk usage observation recorded chunk.metadata_guard
        self.ck = []                  # (mono_ns, verb, result) of the session's records CK reads (CK_VERBS)
        self.load_sheds = []          # (mono_ns, volume, reason) of each load_shed record
        self.load_resolves = []       # each load_resolve record
        self.fault_invokes = {}       # seq -> (verb, fault_key) of each fault_apply / fault_restore invoke
        self.fault_comps = {}         # invoke seq -> (complete seq, outcome) of those
        self.fault_args = {}          # seq -> the args of each fault_apply / fault_restore invoke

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
        if isinstance(t, int):
            self.first_ns = t if self.first_ns is None else min(self.first_ns, t)
            self.last_ns = t if self.last_ns is None else max(self.last_ns, t)
        sec = t // S if isinstance(t, int) else None
        kind, verb = r.get('kind'), r.get('verb')
        res = r.get('result') if isinstance(r.get('result'), dict) else {}
        volume = r.get('volume')
        if isinstance(volume, str) and volume and type(r.get('seq')) is int:
            # Keep the fields the placement and intent rules read. In a 24 h
            # history the file listings and chunk diagnostics dominate each observation.
            if kind == 'observe' and verb == 'observe':
                record = dict(r, result={k: res[k] for k in ('snapshots', 'holder_pre', 'holder') if k in res})
                # The startup-wait rule (busy_startup_wait) reads the cut and
                # dirty counters only.
                cs = res.get('chunk_stats')
                if isinstance(cs, dict):
                    record['result']['chunk_stats'] = {k: cs[k] for k in ('CutsOK', 'CutsNoop', 'CutsFailed', 'DirtyChunks') if k in cs}
                # The placement of a load cut resolved after a fault window
                # (place_load_resolutions) reads the HEAD's generation and position.
                if isinstance(res.get('head'), dict):
                    record['result']['head'] = {'gen': res['head'].get('gen')}
                if isinstance(res.get('head_diag'), dict):
                    record['result']['head_diag'] = {'position': res['head_diag'].get('position')}
            elif kind == 'invoke':
                record = r
            elif kind == 'complete':
                record = dict(r, result=dict({'code': res.get('code')}, **{k: res[k] for k in LOAD_PLACE_FIELDS if k in res}))
            else:
                record = None
            if record is not None:
                self.v2_volume_records.setdefault(volume, []).append(record)
        if kind == 'observe' and verb in CK_VERBS and isinstance(t, int) and not isinstance(t, bool):
            self.ck.append((t, verb, res))
        if sec is not None:
            if self.first is None or sec < self.first:
                self.first = sec
            # An observation: an observe record of the system, not the
            # generator's own proposal, nor a sample that read nothing.
            # Operations alone never cover a gap in what was observed.
            readable = not (verb == SAMPLE_VERB and (res.get('kind') in NOT_AN_OBSERVATION_KINDS
                                                       or res.get('state') == UNREAD_STATE))
            if kind == 'observe' and r.get('client') != GEN_CLIENT and readable and verb not in LOAD_BOOK_VERBS:
                self.seconds.add(sec)
        if kind == 'end':
            self.ended = True
        if kind == 'observe':
            if verb == LOAD_SHED_VERB:
                self.load_sheds.append((t if isinstance(t, int) else None, volume, res.get('reason')))
            if verb == LOAD_RESOLVE_VERB:
                self.load_resolves.append(r)
            if verb in START_VERBS and sec is not None and (self.start is None or sec < self.start):
                self.start = sec
            if verb == CGROUP_END_VERB:
                self.cgroup_ends.append(r)
            if verb == CGROUP_START_VERB:
                self.cgroup_starts.append(r)
            if verb == CGROUP_DAEMONS_END_VERB:
                self.daemons_ends.append(r)
            if verb == OP_LEAF_END_VERB:
                self.op_leaf_ends.append(r)
            if verb == SAMPLE_VERB and sec is not None:
                k = res.get('kind')
                s = self.series.setdefault(k, set())
                ok_read = k not in NOT_AN_OBSERVATION_KINDS and res.get('state') != UNREAD_STATE
                for fld in IDENT_FIELDS:
                    val = res.get(fld)
                    if isinstance(val, str) and val:
                        self.ident_all.setdefault((k, fld, val), set()).add(sec)
                        if ok_read:
                            self.ident_read.setdefault((k, fld, val), set()).add(sec)
                if ok_read:
                    s.add(sec)
                    slot = res.get('slot')
                    if isinstance(slot, int) and not isinstance(slot, bool):
                        self.slot_series.setdefault((k, slot), set()).add(sec)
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
            if verb == HEADER_VERB:
                self.header.update(res)
                version = res.get('master_answering_version')
                if _int(version) and version >= 1:
                    self.require_probe_pair = True
            if verb in GUARD_VERBS and isinstance(res.get('chunk'), dict) and res['chunk'].get('metadata_guard'):
                self.guard_seen = True
        if kind in ('invoke', 'complete') and verb in GUARD_VERBS and isinstance(res.get('chunk'), dict) \
                and res['chunk'].get('metadata_guard'):
            self.guard_seen = True
        if kind == 'invoke' and verb in ('fault_apply', 'fault_restore') and _int(r.get('seq')):
            fargs = r.get('args') if isinstance(r.get('args'), dict) else {}
            self.fault_invokes[r['seq']] = (verb, fargs.get('fault_key'))
            self.fault_args[r['seq']] = fargs
        if kind == 'complete' and r.get('of') in self.fault_invokes and _int(r.get('seq')):
            self.fault_comps[r['of']] = (r['seq'], r.get('outcome'))
        self._n += 1
        seq = r.get('seq')
        if _int(seq):
            (self.dup_seqs if seq in self._seqs else self._seqs).add(seq)
        module = str(r.get('op') or '').split('.')[0]
        args = r.get('args') if isinstance(r.get('args'), dict) else {}
        is_master = module in RUNNER_MODULES and verb in MASTER_FAULT_VERBS \
            and str(args.get('process') or '').split(':')[0] == MASTER_PROCESS
        if kind == 'invoke' and is_master:
            self.ev_invokes.append((self._n, r))
        if kind == 'complete' and isinstance(r.get('of'), (int, float)) and not isinstance(r.get('of'), bool):
            self.ev_completes.append((self._n, r.get('of'), seq, r.get('op'), verb,
                                      r.get('outcome') if 'outcome' in r else _ABSENT, t))
        if kind == 'observe' and verb in (MASTER_ANSWERING_VERB, REALIZED_OUTAGE_VERB):
            self.require_probe_pair = True
            self.ev_probes.append((self._n, r))
        if kind == 'observe' and verb == UNIT_RESTART_VERB:
            self.restarts += 1
            self.ev_units.append((self._n, r))
        if kind == 'invoke' and is_master and isinstance(t, int):
            if not self.master_faults or self.master_faults[-1][1] is not None:
                self.master_faults.append([t, None, r.get('seq')])
            if verb == 'restart':
                self._master_restarts.add(r.get('seq'))
        if kind == 'complete' and r.get('of') in self._master_restarts and isinstance(t, int):
            self._master_restarts.discard(r.get('of'))
            if self.master_faults and self.master_faults[-1][1] is None:
                self.master_faults[-1][1] = t
        if kind == 'invoke' and r.get('op') and module not in RUNNER_MODULES:
            self.invokes += 1
            if isinstance(t, int):
                self.invoke_ns.append(t)
            row = args.get(EXPECT_ROW_FIELD)
            req = next((args[k] for k in REQUEST_ARGS if isinstance(args.get(k), str) and args.get(k)), None)
            if req is not None:
                self.v2_requests[r.get('seq')] = req
            if isinstance(args.get('name'), str) and args['name']:
                self.v2_targets[r.get('seq')] = args['name']
            self.v2_invokes[r.get('seq')] = (t if isinstance(t, int) else None, verb, r.get('volume', ''),
                                             row if isinstance(row, str) and row else None, None)
        fm, fw = r.get('from_mono_ns'), r.get('from_wall_ns')
        if type(fm) is int and type(fw) is int:
            self.wall_anchors.append((fm, fw))
        if kind == 'invoke' and verb in ('kill', 'restart') and isinstance(args.get('volume'), str) \
                and str(args.get('process', '')).startswith(HOLDER_PROCESS + ':') and type(r.get('seq')) is int:
            kills = self.holder_kills.setdefault(args['volume'], [])
            if verb == 'kill':
                kills.append([r['seq'], None])
            elif kills and kills[-1][1] is None:
                kills[-1][1] = r['seq']
        if kind == 'complete' and r.get('op') and module not in RUNNER_MODULES:
            code = res.get('code')
            detail = str(res.get('detail', ''))
            m = None
            if r.get('outcome') == 'refused':
                m = LIVE_UNTIL.search(detail)
            elif (r.get('outcome') == 'unknown' and verb == 'delete' and code == 'not_admitted'
                  and res.get('exit') == 75 and res.get('retryable') is True):
                m = DELETE_REPLAY_AFTER.fullmatch(detail)
            if m:
                base = datetime.datetime.strptime(m.group(1), '%Y-%m-%dT%H:%M:%S').replace(tzinfo=datetime.timezone.utc)
                self.v2_live_until[r.get('of')] = int(base.timestamp()) * S + int((m.group(2) or '0').ljust(9, '0'))
            if code == FULL_CODE and isinstance(t, int) and (self.first_full is None or t < self.first_full[0]):
                self.first_full = (t, r.get('seq'))
            self.v2_completions.append((t if isinstance(t, int) else None, r.get('of'), r.get('seq'), r.get('outcome'),
                                        code if isinstance(code, str) and code else None))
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


def judge_v1(rd, window, limit, reasons, sampler_streams=None):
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
    # The declared sampler streams (--sampler-streams): "kind" (every sample
    # of that kind) or "kind@N" (each slot 0..N-1 its own stream, by the
    # sample's slot). A declared stream that never wrote is a gap of the
    # whole window, never coverage by the streams that did.
    streams = {}
    if sampler_streams is None:
        f.append('the sampler streams are not declared (--sampler-streams): a stream that never wrote cannot be told')
    for decl in (sampler_streams or ()):
        if ':' in decl:
            # One stream per identity (the sample's field value), owed from
            # its first sample to its last, readable or not: the sampler
            # names every holder it expects each sweep (unread when it
            # cannot read it), so one read holder never covers another.
            k, _, fld = decl.partition(':')
            if not k or fld not in IDENT_FIELDS:
                f.append('sampler stream %r is not "kind:field" with a field of %s' % (decl, ', '.join(IDENT_FIELDS)))
                continue
            vals = sorted(v for (kk, ff, v) in rd.ident_all if kk == k and ff == fld)
            named = 0
            for val in vals:
                every = [p for p in rd.ident_all[(k, fld, val)] if start <= p <= end]
                if not every:
                    continue
                named += 1
                name = '%s %s' % (k, val)
                pts = rd.ident_read.get((k, fld, val), set())
                lo, hi = min(every), max(every)
                o, bg = gaps(pts, lo, hi, limit)
                streams[name] = {'from': rel(lo), 'to': rel(hi), 'max_gap_seconds': bg[1] - bg[0]}
                if not any(lo <= p <= hi for p in pts):
                    f.append('sampler stream %s: sampled from %s to %s, never read' % (name, rel(lo), rel(hi)))
                    continue
                for a, b in o[:MAX_NAMED]:
                    f.append('sampler stream %s: observation gap of %d s (above the %d s limit) from %s to %s'
                             % (name, b - a, limit, rel(a), rel(b)))
            if not named:
                f.append('declared sampler stream %s: no %s sample in the window names a %s' % (decl, k, fld))
            continue
        k, _, n = decl.partition('@')
        if not k or (n and not (n.isdigit() and int(n) > 0)):
            f.append('sampler stream %r is not "kind", "kind@N" or "kind:field"' % decl)
            continue
        keys = [(k, None)] if not n else [(k, i) for i in range(int(n))]
        for kk, slot in keys:
            name = k if slot is None else '%s slot %d' % (k, slot)
            pts = rd.series.get(k, set()) if slot is None else rd.slot_series.get((k, slot), set())
            o, bg = gaps(pts, start, end, limit)
            streams[name] = {'samples_seconds': len([p for p in pts if start <= p <= end]), 'max_gap_seconds': bg[1] - bg[0]}
            if not any(start <= p <= end for p in pts):
                f.append('declared sampler stream %s wrote no readable sample in the window' % name)
            elif slot is not None:
                for a, b in o[:MAX_NAMED]:
                    f.append('sampler stream %s: observation gap of %d s (above the %d s limit) from %s to %s'
                             % (name, b - a, limit, rel(a), rel(b)))
    out['streams'] = streams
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


def load_table(path):
    """The expectation table's rows by id, or (None, why)."""
    if not path:
        return None, 'none given (--expectations)'
    try:
        with open(path, encoding='utf-8') as fh:
            got = json.load(fh)
    except (OSError, ValueError) as e:
        return None, '%s: %s' % (path, e)
    rows = got.get('rows') if isinstance(got, dict) else got
    if not isinstance(rows, list):
        return None, '%s: no rows' % path
    out = {}
    for x in rows:
        if isinstance(x, dict) and isinstance(x.get('id'), str):
            out[x['id']] = x
    if not out:
        return None, '%s: no row with an id' % path
    return out, ''


def expect_words(row):
    """The row's expect split into its answer classes and the codes it
    names (env classes): "layout_busy|queue_full then ok" -> ({ok},
    {layout_busy, queue_full})."""
    words = str(row.get('expect') or '').replace(' then ', '|').replace(',', '|').split('|')
    words = [w.strip() for w in words if w.strip()]
    return {w for w in words if w in OUTCOME_WORDS}, {w for w in words if w not in OUTCOME_WORDS}


def fact_recorded(rd, fact, volume):
    if fact == 'lease':
        return all(isinstance(rd.header.get(k), int) and not isinstance(rd.header.get(k), bool) for k in LEASE_FIELDS)
    if fact == 'guard':
        return rd.guard_seen
    if fact == 'retention':
        v = rd.header.get(RETENTION_FIELD)
        if isinstance(v, dict):
            return volume in v or '*' in v
        return v is not None and v != ''
    return False


def window_of(rd, t):
    """The master-fault window holding mono_ns t, or None."""
    for a, b, *_ in rd.master_faults:
        if t is not None and a <= t and (b is None or t <= b):
            return a, b
    return None


def overlaps_fault(rd, lo, hi):
    for a, b, *_ in rd.master_faults:
        if lo is None or hi is None:
            continue
        if lo <= (b if b is not None else hi) and a <= hi:
            return True
    return False


def settled(rd, settles, row, of, t):
    """Whether a later completion of the same action on the same volume
    with the same request id answers ok or one of the row's codes."""
    req = rd.v2_requests.get(of)
    if req is None or t is None:
        return False
    _, verb, vol, _, _ = rd.v2_invokes[of]
    codes = row.get('codes') or []
    return any(t2 is not None and t2 > t and (o == 'ok' or (o in ('refused', 'refused_effect') and c in codes))
               for t2, o, c, _ in settles.get((verb, vol, req), ()))


def judge_answer(rd, row, outcome, code, t, it, busy_state, of=None, settles=None, create_windows=()):
    """('inside' | 'fail' | 'unknown' | 'v5', why) for one completion
    against its row."""
    classes, named = expect_words(row)
    codes = [c for c in (row.get('codes') or []) if isinstance(c, str)]
    if 'observe' in classes:
        return 'inside', ''
    if outcome == 'ok':
        hit = 'ok' in classes
    elif outcome in ('refused', 'refused_effect'):
        hit = 'not_ok' in classes or (outcome in classes and code in codes)
    elif outcome == 'unknown':
        hit = 'not_ok' in classes or ('unknown' in classes and (not codes or code in codes))
    else:
        hit = False
    if hit:
        if row.get('id') == OUTAGE_ROW and outcome == 'ok':
            w = window_of(rd, it)
            if w is not None and t is not None:
                ttl, skew = (rd.header[k] for k in LEASE_FIELDS)
                h = min(ttl, ttl - skew / 2.0)
                deadline = w[0] + h + OUTAGE_SLACK_S * S
                if t > deadline:
                    return 'fail', ('ok completed %.3f s after the master outage\'s start, past its lease H + slack = '
                                    '%.3f s + %d s (H = min(TTL, TTL - skew/2), TTL %.3f s, skew %.3f s): served past its lease'
                                    % ((t - w[0]) / S, h / S, OUTAGE_SLACK_S, ttl / S, skew / S))
        return 'inside', ''
    env = set(c for c in (row.get('env') or []) if isinstance(c, str)) | named
    if code is not None and code in env:
        if code in BUSY_CODES:
            n, first = busy_state
            if n > BUSY_MAX_ANSWERS or (t is not None and t - first > BUSY_MAX_S * S):
                why = ('L2 stuck intent: %s the %d-th consecutive busy answer on the volume, %.0f s after its first '
                       '(env only while it clears: at most %d answers or %d s)'
                       % (code, n, (t - first) / S if t is not None else 0, BUSY_MAX_ANSWERS, BUSY_MAX_S))
                return ('fail' if row.get('stuck_fail') else 'unknown'), why
            return 'inside', ''
        if code == FULL_CODE:
            if rd.first_full is not None and t is not None and t <= rd.first_full[0] + FULL_TOLERANCE_S * S:
                return 'inside', ''
            return 'fail', '%s more than %d s after the first one (seq %s): past the store-full tolerance' % (
                code, FULL_TOLERANCE_S, rd.first_full[1] if rd.first_full else '?')
        if code in CREATE_OUTAGE_CODES:
            if (row.get('id') == 'create.fresh' and outcome == 'unknown' and it is not None and t is not None
                    and it <= t
                    and any(it <= end and start <= t and (code == 'DeadlineExceeded' or t <= end)
                            for start, end in create_windows)):
                return 'inside', ''
            return 'fail', '%s without a create overlapping a confirmed master-fault window under its completion bound' % code
        if code == UNAVAILABLE_CODE:
            if overlaps_fault(rd, it, t):
                return 'inside', ''
            return 'fail', '%s outside any master-fault window (a runner kill or restart of the master)' % code
        if code == STALL_CODE:
            if settled(rd, settles or {}, row, of, t):
                return 'inside', ''
            return 'unknown', '%s not settled by its request id (request %s)' % (STALL_CODE, rd.v2_requests.get(of))
        return 'fail', 'env class %s has no bound' % code
    if outcome == 'unknown' and code is None:
        return 'v5', ''
    return 'fail', ''


def busy_startup_wait(records, invoke_seq, complete_seq, kills=(), restarts_left=0):
    """Whether a snapshot delete answered layout_busy was answered by a holder
    in its startup wait (the architect's form, sec. 6): the readable
    observation of the volume just before its invoke and the first readable
    one after its completion name the same holder process; in both that
    process made no cut attempt (chunk_stats CutsOK + CutsNoop + CutsFailed =
    0) and the one before shows DirtyChunks > 0; passes_ok did not rise and no
    list-advance was counted across it; and it is placed "did not" by the
    first readable observation after it (runner #376's row). The product: a
    holder that starts with dirty chunks holds every maintenance pass until
    its first cut attempt or one maintenance interval from its own start
    (core/frontend/durable/provider_chunk.go:1196-1198, :1422-1437 at
    faf420c1); a delete asks for a pass for 30 s, then answers busy
    (core/host/volume/chunk_control.go:1183-1209); the slot stays taken until
    a pass retires the intent (catalog_snapshot_delete_intent.go:38-40). Such
    an answer is inside with no time bound and no answer cap.

    Across a holder restart: when the observation after names another
    process, the answer is still in the startup wait if a runner kill of the
    volume's holder and its restart (kills, the volume's (kill seq, restart
    seq) pairs) lie between the invoke and that observation, the new holder
    is in its own startup wait (no cut attempt, dirty chunks, no pass and no
    list-advance yet), and restarts_left > 0 (STARTUP_RESTARTS_MAX per
    snapshot delete). Returns 'restart' for such an answer, True for one in
    a single holder's wait, False otherwise."""
    ops = list(hc.operations(records))
    inv, comp = next(((i, c) for i, c in ops if i['seq'] == invoke_seq), (None, None))
    if inv is None or comp is None or inv['verb'] != 'snapshot_delete' or (comp.get('result') or {}).get('code') != 'layout_busy':
        return False
    readable = getattr(hc.PRODUCT, 'first_observation_readable', None)
    if readable is None or hc.overlaps(records):
        return False
    vol = inv['volume']
    before = None
    for r in records:
        if r['seq'] >= invoke_seq:
            break
        if r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume') == vol and readable(r):
            before = r
    after = hc._observation(records, vol, complete_seq, readable)
    if before is None or after is None:
        return False

    def facts(r):
        res = r.get('result') or {}
        h, cs = res.get('holder'), res.get('chunk_stats')
        if not isinstance(h, dict) or not isinstance(cs, dict):
            return None
        pid, passes, writes = h.get('process_id'), h.get('passes_ok'), h.get('head_writes')
        adv = writes.get('list-advance', 0) if isinstance(writes, dict) else None
        cuts = [cs.get(k) for k in ('CutsOK', 'CutsNoop', 'CutsFailed')]
        dirty = cs.get('DirtyChunks')
        vals = [passes, adv, dirty] + cuts
        if not isinstance(pid, str) or not pid or any(type(x) is not int or x < 0 for x in vals):
            return None
        return pid, passes, adv, sum(cuts), dirty
    b, a = facts(before), facts(after)
    if b is None or a is None:
        return False
    if b[3] != 0 or a[3] != 0 or b[4] <= 0:
        return False
    if b[0] == a[0]:
        if a[1] > b[1] or a[2] > b[2]:
            return False
        got = True
    else:
        restarted = any(k > invoke_seq and rs is not None and rs < after['seq'] for k, rs in kills)
        if not restarted or restarts_left <= 0 or a[4] <= 0 or a[1] != 0 or a[2] != 0:
            return False
        got = 'restart'
    return got if hc.resolve_unknown(records, ops, inv, comp, (), set())[-1] == 'did not' else False


def wall_at(rd, t):
    """The wall ns of mono t from the nearest (mono, wall) anchor at or before
    it (else the first after it), or None with no anchor."""
    if t is None or not rd.wall_anchors:
        return None
    before = [a for a in rd.wall_anchors if a[0] <= t]
    m, w = max(before) if before else min(rd.wall_anchors)
    return w + (t - m)


def judge_rerun(rd, of, verb, vol, req, t, it, outcome, settles, reruns, why):
    """A declared rerun must settle by the same request ID. An admitted
    delete also promises a horizon, with room for skew and one replay poll."""
    successes = [] if req is None or t is None else [
        (at, invoke) for at, answer, _, invoke in settles.get((verb, vol, req), ())
        if answer == 'ok' and at is not None and at > t]
    if not successes:
        return 'fail', (why + '; ' if why else '') + 'no ok on the same request id after it'
    until, sent = rd.v2_live_until.get(of), wall_at(rd, it)
    if until is None or sent is None:
        return 'fail', (why + '; ' if why else '') + 'its "live until" or the invoke\'s wall time is not recorded'
    note = '%s %s invoke seq %s: live until %+.1f s after the invoke' % (verb, vol, of, (until - sent) / S)
    if until > sent:
        # Unknown answers contribute a horizon only for a typed admitted delete.
        if outcome == 'unknown':
            skew = rd.header.get('workspace_max_clock_skew_ns')
            if not _int(skew) or skew < 0:
                return 'unknown', 'cannot judge the admitted delete horizon without recorded workspace clock skew'
            replay = min((start for end, start in successes if start is not None and t <= start <= end), default=None)
            if replay is None:
                return 'unknown', 'cannot judge the admitted delete horizon without a successful replay invoke after the barrier answer'
            # Measure elapsed time against the same wall anchor as the original
            # invoke, so a later wall-clock adjustment cannot move the deadline.
            late = sent + (replay - it) - (until + skew + DELETE_REPLAY_PERIOD_S * S)
            if late > 0:
                reruns['product'].append(note)
                return 'fail', ('admitted delete successful replay was invoked after its printed horizon plus skew and one replay period '
                                '(%.9f s late): a product finding' % (late / S))
        reruns['harness'].append(note)
        return 'inside', ''
    reruns['product'].append(note)
    return 'fail', 'refused past its own "live until" (%s): a product finding' % note


LOAD_FLOOR = 0.9          # an hour of the load below 90% of its nominal operations is reported slow
LOAD_HOUR_MIN_S = 600     # a last partial hour shorter than this is reported, never flagged


LOAD_VERBS = ('write', 'cut')   # the load's own operations (v3_capacity_load); setup and the final read are not
LOAD_SHED_VERB = 'load_shed'    # a slot the load shed and why (v3_capacity_load, packs/v3block/load_window.go)
LOAD_RESOLVE_VERB = 'load_resolve'   # the load's resolution of an unknown answer after a fault window
LOAD_SHED_FAULT_WINDOW = 'fault_window'   # the reason of a slot shed while a declared fault window held the load
LOAD_BOOK_VERBS = (LOAD_SHED_VERB, LOAD_RESOLVE_VERB)   # the load's own bookkeeping: never an observation of the system
# A completion's typed fields the placement of a resolved load operation
# reads: a write's durable LSN after it (lsn_after, else lsn: checks.json
# net_cut write_lsn_after / write_lsn), a cut's cut_lsn, noop and head_gen,
# a read's sha256.
LOAD_PLACE_FIELDS = ('lsn_after', 'lsn', 'cut_lsn', 'noop', 'head_gen', 'sha256')
# The cut's HEAD-write cause (checks.json net_cut write_causes: commit, the
# holder's commit of a cut, HolderInterface.Commit).
CUT_HEAD_CAUSE = 'commit'
ZERO_BLOCK_SHA = hashlib.sha256(b'\0' * 4096).hexdigest()   # a never-written block reads zeros (4096-byte blocks)


def _nonneg(v):
    """A typed LSN, generation or position: a nonnegative int (never a bool,
    float or string), as the load's reader takes them."""
    return _int(v) and v >= 0


def _write_lsn(res):
    v = res.get('lsn_after', res.get('lsn'))
    return v if _nonneg(v) else None


def _typed_holder(h):
    """(process_id, the cut cause's HEAD writes) of a typed counter read, or None."""
    if not isinstance(h, dict) or not isinstance(h.get('process_id'), str) or not h['process_id']:
        return None
    hw = h.get('head_writes')
    if not isinstance(hw, dict):
        return None
    n = hw.get(CUT_HEAD_CAUSE, 0)
    return (h['process_id'], n) if _int(n) and n >= 0 else None


def product_window_rows(product=None):
    """The product checks' unknown_windows rows (checks.json in product, by
    default the runner tree's own product: history_check DEFAULT_PRODUCT),
    checked by the checkers' own reader (unknown_window_rows), and which
    they are: {checks: the file's path, sha256: of its bytes, prefixes: the
    rows' fault_key_prefix}. ValueError (the verdict refuses) when they
    cannot be read."""
    path = os.path.abspath(os.path.join(product or hc.DEFAULT_PRODUCT, 'checks.json'))
    try:
        with open(path, 'rb') as fh:
            raw = fh.read()
        checks = json.loads(raw.decode('utf-8'))
    except (OSError, ValueError) as e:
        raise ValueError('the product checks %s cannot be read: %s' % (path, e))
    rows = hc.unknown_window_rows(checks.get('unknown_windows', []))
    return rows, {'checks': path, 'sha256': hashlib.sha256(raw).hexdigest(), 'prefixes': [r['fault_key_prefix'] for r in rows]}


def load_declared_windows(rd, rows):
    """The declared fault windows of the history, by C0's own reader
    (history_check declared_windows) over rows."""
    ops_ = []
    for seq in sorted(rd.fault_invokes):
        verb, _ = rd.fault_invokes[seq]
        c = rd.fault_comps.get(seq)
        ops_.append(({'seq': seq, 'verb': verb, 'args': rd.fault_args.get(seq, {})},
                     None if c is None else {'seq': c[0], 'outcome': c[1]}))
    return hc.declared_windows(ops_, rows=rows)


def load_window_why(rd, res, inv_seq, comp_seq, vol, windows):
    """Why a load_resolve record's window does not stand, or None: its
    window (the fault_apply it names, window, of its fault_key) is one
    declared_windows returns (a declared row's key, proven by the apply's ok
    completion); it covers vol (the volumes its apply names; naming none,
    every volume for a shared_backend row, none for a per_volume one); it
    closed (declared_windows' end: the first restore invoked after the proof
    answered ok); the operation overlaps it (answered after the proof,
    invoked before the end); and the observation it rests on (by) comes
    after that end."""
    key, ap, by = res.get('fault_key'), res.get('window'), res.get('by')
    proof = rd.fault_comps.get(ap) if _int(ap) else None
    w = next((w for w in windows if proof is not None and w['key'] == key and w['proof_seq'] == proof[0]), None)
    if w is None:
        return 'its window (fault_apply seq %r, %r) is no declared window (checks.json unknown_windows)' % (ap, key)
    covers = vol in w['volumes'] if w['volumes'] else w['scope'] == 'shared_backend'
    if not covers:
        return 'its window %s (proven at seq %s) does not cover %s' % (key, w['proof_seq'], vol)
    if w['end_seq'] is None:
        return 'its window %s (proven at seq %s) never closed (no restore after its proof answered ok)' % (key, w['proof_seq'])
    if not (comp_seq > w['proof_seq'] and inv_seq < w['end_seq']):
        return 'the operation does not overlap the window (proof seq %s, restore seq %s)' % (w['proof_seq'], w['end_seq'])
    if not _int(by) or by <= w['end_seq']:
        return 'its observation seq %r is not after the window\'s restore completion seq %s' % (by, w['end_seq'])
    return None


def place_load_resolutions(rd, vol, windows=()):
    """The placement of each load operation of vol that answered unknown and
    that a load_resolve record says resolved, from the history's own typed
    records (the record names the operation, of, and the observation it
    rests on, by). {invoke seq: {of, verb, placed, why}}; placed None: not
    placed (why says why), the operation stays unresolved. The record's
    window must stand first (load_window_why: a declared window of vol by
    C0's reader, closed, the observation after its end).
      write: the read-back (by: a read of the write's lba invoked after its
        unknown answer, answered ok) shows the write's own pattern (applied)
        or the lba's last known one before it (not_applied: the last ok
        write's, or a write placed applied before; a never-written block's
        zeros); anything else is not placed.
      cut: committed when, between the last observation of vol before the
        cut's invoke (typed HEAD generation and holder counters) and the
        resolution's observation (by, after the unknown answer; the same
        holder process), the HEAD generation rose and the cut cause's HEAD
        writes (CUT_HEAD_CAUSE) rose by more than the cuts answered ok (not
        noop) or placed committed in between, with the observed position at
        or past the last acknowledged write's LSN before the cut's invoke;
        otherwise subsumed when the next cut answered ok after the
        observation has a cut_lsn at or past that LSN, else not_committed.
        That LSN is the last acknowledged write's typed lsn_after (else
        lsn); with no acknowledged write before the cut it is 0 (nothing to
        cover); an acknowledged write with no typed LSN leaves it unproven
        and the cut not placed (neither committed, subsumed nor
        not_committed), so it never counts as coverage."""
    recs = rd.v2_volume_records.get(vol, [])
    invs, comps, obs = {}, {}, {}
    for i, r in enumerate(recs):
        if r.get('kind') == 'invoke':
            invs[r.get('seq')] = (i, r)
        elif r.get('kind') == 'complete':
            comps[r.get('of')] = (i, r)
        elif r.get('kind') == 'observe' and r.get('verb') == 'observe':
            obs[r.get('seq')] = (i, r)
    out = {}
    committed = set()

    def ok_comp(seq):
        c = comps.get(seq)
        return c if c is not None and c[1].get('outcome') == 'ok' else None

    def place_write(i, inv, ci, res):
        args = inv.get('args') or {}
        lba, new = args.get('lba'), args.get('sha256')
        by = invs.get(res.get('by'))
        if by is None or by[1].get('verb') != 'read' or (by[1].get('args') or {}).get('lba') != lba or by[0] < ci:
            return None, 'no read-back of lba %r invoked after the unknown answer (by %r)' % (lba, res.get('by'))
        rc = ok_comp(by[1].get('seq'))
        if rc is None or not isinstance((rc[1].get('result') or {}).get('sha256'), str):
            return None, 'the read-back seq %r did not answer ok with a sha256' % res.get('by')
        old = ZERO_BLOCK_SHA
        for j in range(i):
            w = recs[j]
            if w.get('kind') != 'invoke' or w.get('verb') != 'write' or (w.get('args') or {}).get('lba') != lba:
                continue
            if ok_comp(w.get('seq')) is not None or (out.get(w.get('seq')) or {}).get('placed') == 'applied':
                old = (w.get('args') or {}).get('sha256')
        got = rc[1]['result']['sha256']
        if got == new:
            return 'applied', None
        if got == old:
            return 'not_applied', None
        return None, 'the read-back shows neither the write\'s pattern nor the lba\'s last known one'

    def place_cut(i, inv, ci, res):
        ob = obs.get(res.get('by'))
        if ob is None or ob[0] < ci:
            return None, 'no observation of %s after the unknown answer (by %r)' % (vol, res.get('by'))
        ores = ob[1].get('result') or {}
        gen, pos = (ores.get('head') or {}).get('gen'), (ores.get('head_diag') or {}).get('position')
        if not _nonneg(gen):
            return None, 'the observation seq %r read no HEAD generation' % res.get('by')
        # The frontier the cut must cover: the last acknowledged (ok) write
        # before its invoke, by its typed LSN. No acknowledged write at all:
        # an empty frontier (0). That write with no typed LSN: unproven, the
        # cut is not placed (never taken as 0).
        last, lsn = None, None
        for j in range(i):
            w = recs[j]
            if w.get('kind') == 'invoke' and w.get('verb') == 'write':
                c = ok_comp(w.get('seq'))
                if c is not None and c[0] < i:
                    last, lsn = w.get('seq'), _write_lsn(c[1].get('result') or {})
        if last is None:
            lsn = 0
        elif lsn is None:
            return None, ('the last acknowledged write before the cut (invoke seq %s) has no typed LSN: write LSN unproven, '
                          'the cut is not placed' % last)
        ref = None
        for j in range(i - 1, -1, -1):
            o = recs[j]
            if o.get('kind') == 'observe' and o.get('verb') == 'observe':
                ores0 = o.get('result') or {}
                if _nonneg((ores0.get('head') or {}).get('gen')) and _typed_holder(ores0.get('holder')):
                    ref = (j, ores0['head']['gen'], _typed_holder(ores0['holder']))
                    break
        after = _typed_holder(ores.get('holder'))
        if ref is not None and after is not None and after[0] == ref[2][0] and _nonneg(pos) and pos >= lsn and gen > ref[1]:
            between = 0
            for j in range(ref[0] + 1, i):
                c = recs[j]
                if c.get('kind') != 'invoke' or c.get('verb') != 'cut':
                    continue
                cc = ok_comp(c.get('seq'))
                if (cc is not None and cc[0] < i and (cc[1].get('result') or {}).get('noop') is not True) or c.get('seq') in committed:
                    between += 1
            if after[1] - ref[2][1] > between:
                return 'committed', None
        for j in range(ob[0] + 1, len(recs)):
            c = recs[j]
            if c.get('kind') == 'invoke' and c.get('verb') == 'cut':
                cc = ok_comp(c.get('seq'))
                if cc is not None:
                    cl = (cc[1].get('result') or {}).get('cut_lsn')
                    return ('subsumed' if _nonneg(cl) and cl >= lsn else 'not_committed'), None
        return 'not_committed', None

    for z in sorted((x for x in rd.load_resolves if x.get('volume') == vol and _int(x.get('seq'))), key=lambda x: x['seq']):
        res = z.get('result') if isinstance(z.get('result'), dict) else {}
        of = res.get('of')
        if not _int(of) or of not in invs or of in out:
            continue
        i, inv = invs[of]
        c = comps.get(of)
        if c is None or c[1].get('outcome') != 'unknown':
            continue
        wwhy = load_window_why(rd, res, of, c[1].get('seq'), vol, windows) if res.get('resolved') is True else None
        if res.get('resolved') is not True:
            placed, why = None, 'the load did not resolve it: %s' % (res.get('why') or res.get('placed'))
        elif wwhy is not None:
            placed, why = None, wwhy
        elif inv.get('verb') == 'write':
            placed, why = place_write(i, inv, c[0], res)
        elif inv.get('verb') == 'cut':
            placed, why = place_cut(i, inv, c[0], res)
        else:
            continue
        out[of] = {'of': of, 'verb': inv.get('verb'), 'placed': placed, 'why': why}
        if placed == 'committed':
            committed.add(of)
    return out


def load_hours(out, rd, mine, load_rate, load_volume=None, covering=()):
    """The load volume hour by hour, reported and never deciding V2: one at
    a time, a slow answer holds the next operation, so a slow hour sheds
    operations instead of overlapping them. Only the load's own operations
    count (LOAD_VERBS: its writes and cuts; the volume's setup calls and the
    final read are not the load's), over the load's measured window
    (load_volume_window): from its first invoke to its last answer, or to
    the history's end while one of them is never answered. Each hour (from
    the window's start) carries its started operations and its longest
    single wait (invoke to answer; a call never answered waits to the
    history's end), and with the load's nominal rate (operations a second)
    its nominal count over the part of the hour inside the window, its shed
    (nominal less started) and, below LOAD_FLOOR of nominal, its index in
    load_volume_slow_hours. A load that stopped early (an unknown answer:
    load_summary stopped) ends its window there: the time after it is not
    counted as shed. A slot the load shed while a declared fault window
    held it (a typed load_shed record of the load volume, reason
    fault_window) is the window's, not the load's: each hour carries them
    as shed_fault_window, apart from its shed (nominal less started less
    shed_fault_window), and the floor applies to the nominal less them.
    Each hour's cuts_covering counts the cuts invoked in it that answered ok
    or that were placed committed (covering): an unknown cut never by itself."""
    S_ = 1e9
    ops = {seq: x for seq, x in mine.items() if x[1] in LOAD_VERBS}
    done = {of: t for t, of, _, _, _ in rd.v2_completions if of in ops and t is not None}
    starts = sorted((x[0], seq) for seq, x in ops.items() if x[0] is not None)
    if not starts or rd.last_ns is None:
        out['load_volume_hours'] = []
        return
    t0 = starts[0][0]
    t1 = rd.last_ns if any(seq not in done for _, seq in starts) else max(max(done.values()), starts[-1][0])
    rel = lambda t: None if rd.first_ns is None else round((t - rd.first_ns) / S_, 3)
    out['load_volume_window'] = {'start_s': rel(t0), 'end_s': rel(t1), 'operations': len(starts)}
    n = int((t1 - t0) // (3600 * S_)) + 1
    hours = [{'hour': k, 'started': 0, 'longest_wait_s': 0.0, 'shed_fault_window': 0, 'cuts_covering': 0} for k in range(n)]
    fw = 0
    for t, vol, reason in rd.load_sheds:
        if vol == load_volume and reason == LOAD_SHED_FAULT_WINDOW and t is not None and t0 <= t <= t1:
            hours[min(n - 1, int((t - t0) // (3600 * S_)))]['shed_fault_window'] += 1
            fw += 1
    out['load_volume_shed_fault_window'] = fw
    for t, seq in starts:
        h = hours[min(n - 1, int((t - t0) // (3600 * S_)))]
        h['started'] += 1
        if seq in covering:
            h['cuts_covering'] += 1
        wait = ((done[seq] if seq in done else rd.last_ns) - t) / S_
        if wait > h['longest_wait_s']:
            h['longest_wait_s'] = round(wait, 3)
            h['longest_wait_answered'] = seq in done
    if load_rate:
        slow = []
        for h in hours:
            span = min(3600.0, (t1 - t0) / S_ - 3600.0 * h['hour'])
            h['nominal'] = int(round(float(load_rate) * span))
            h['shed'] = max(0, h['nominal'] - h['started'] - h['shed_fault_window'])
            if span >= LOAD_HOUR_MIN_S and h['started'] < LOAD_FLOOR * (h['nominal'] - h['shed_fault_window']):
                slow.append(h['hour'])
        out['load_volume_slow_hours'] = slow
        out['load_volume_floor'] = LOAD_FLOOR
    out['load_volume_hours'] = hours


def judge_v2(rd, expectations, reasons, session_volume=None, load_volume=None, load_rate=None, product=None):
    # Exempt positively: only the session's declared volume (its setup and
    # checkpoints) and the steady load's (its setup, writes and cuts) run
    # without rows. Every other product invoke is the generator's and must
    # name a valid row.
    exempt = {v for v in (session_volume, load_volume) if v}
    for seq, x in list(rd.v2_invokes.items()):
        rd.v2_invokes[seq] = x[:4] + (x[2] not in exempt,)
    not_generated = sum(1 for x in rd.v2_invokes.values() if not x[4])
    without = sum(1 for x in rd.v2_invokes.values() if x[4] and x[3] is None)
    out = cond('met', product_invokes=rd.invokes, without_expect_row=without, field=EXPECT_ROW_FIELD,
               table=expectations, not_generated=not_generated, session_volume=session_volume, load_volume=load_volume)
    rows, err = load_table(expectations)
    if rows is None:
        out.update(status='not met', source='no table')
        out['findings'] = ['no expectation table (%s): the expectation source is unverified, so an outside-class answer '
                           'cannot be told a product FAIL or an INVALID generator' % err]
        reasons.append('V2: ' + out['findings'][0])
        return out
    # Every invoke but the session volume's must name a row; every invoke
    # that names one must name a row of the table, proposed, whose action
    # lists the invoke's verb. The session volume's calls carry no row of
    # their own and are counted (not_generated), not judged against one.
    defects = {'missing': [], 'unknown': [], 'not proposed': [], 'another action': []}
    bad_row = set()
    load_named = []
    for seq, (_, verb, vol, rid, generated) in rd.v2_invokes.items():
        name = '%s %s seq %s' % (verb, vol, seq)
        if load_volume and vol == load_volume and rid is not None:
            load_named.append('%s (row %s)' % (name, rid))
        if rid is None:
            if generated:
                defects['missing'].append(name)
        elif rid not in rows:
            defects['unknown'].append('%s (row %s)' % (name, rid))
        elif rows[rid].get('proposed', True) is False:
            defects['not proposed'].append('%s (row %s)' % (name, rid))
        elif not (isinstance(rows[rid].get('action'), list) and verb in rows[rid]['action']):
            defects['another action'].append('%s (row %s, for %s)' % (name, rid, rows[rid].get('action')))
            bad_row.add(seq)
    f = []
    texts = {'missing': 'carry no expectation row (args.%s)' % EXPECT_ROW_FIELD,
             'unknown': 'name a row not in the table',
             'not proposed': 'name a row marked not proposed',
             'another action': 'name a row for another action (its action does not list the verb)'}
    for k in ('missing', 'unknown', 'not proposed', 'another action'):
        got = defects[k]
        if got:
            f.append('%d of %d product operations %s (the first: %s): a generator defect'
                     % (len(got), rd.invokes, texts[k], ', '.join(got[:MAX_NAMED])))
    if load_named:
        f.append('the load volume %s is the generator\'s: %d operation(s) on it carry a row (the first: %s): a scenario defect'
                 % (load_volume, len(load_named), ', '.join(load_named[:MAX_NAMED])))
    unbounded = []
    for rid in sorted(rows):
        row = rows[rid]
        if row.get('proposed', True) is False:
            continue
        env = set(c for c in (row.get('env') or []) if isinstance(c, str)) | expect_words(row)[1]
        for c in sorted(env - set(BOUNDED_ENV)):
            unbounded.append('row %s: env class %s has no bound' % (rid, c))
    if unbounded:
        f.append('the expectation table names %d env class(es) with no bound (%s): an env class is never accepted '
                 'without a limit' % (len(unbounded), '; '.join(unbounded[:MAX_NAMED])))
    out['defects'] = dict({k: len(v) for k, v in defects.items()}, unbounded_env=len(unbounded))
    if f:
        out.update(status='not met', source='generator' if not unbounded or len(f) > 1 else 'table')
    counts = {'judged': 0, 'inside': 0, 'fail': 0, 'unknown': 0, 'untyped_unknown': 0}
    fails, stuck, missing = [], [], {}
    busy = {}
    startup_wait = 0
    startup_restarts = {}  # (volume, name) -> startup-wait answers that spanned a holder restart
    startup_names = {}   # (volume, name) -> a later ok delete of it was seen
    reruns = {'harness': [], 'product': []}  # rerun_codes refusals followed by an ok on the same request id
    pending = {}  # (volume, verb, target) -> [(line, request)] busy answers inside their bound, credited only when settled
    settles = {}
    for t, of, cseq, outcome, code in rd.v2_completions:
        req = rd.v2_requests.get(of)
        if req is not None and of in rd.v2_invokes:
            invoked_at, verb, vol, _, _ = rd.v2_invokes[of]
            settles.setdefault((verb, vol, req), []).append((t, outcome, code, invoked_at))
    done = sorted((x for x in rd.v2_completions if x[1] in rd.v2_invokes),
                  key=lambda x: (x[0] is None, x[0] or 0, x[2] or 0))
    create_windows = ()
    if any(code in CREATE_OUTAGE_CODES and rd.v2_invokes[of][3] == 'create.fresh'
           for _, of, _, _, code in done):
        create_windows = [(start, end) for _, start, end, _, why in master_windows(rd, include_exit_slack=False)
                          if why is None]
    for t, of, cseq, outcome, code in done:
        it, verb, vol, rid, _ = rd.v2_invokes[of]
        # Busy state per (volume, operation kind): only snapshot and
        # snapshot_delete answers reflect the list slot, and only a non-busy
        # answer of the same kind clears it (I/O between busy answers on the
        # same volume does not restart the bound).
        key = (vol, verb, rd.v2_targets.get(of))
        req = rd.v2_requests.get(of)
        # A busy snapshot delete from a holder in its startup wait (sec. 6) is
        # inside with no time bound and no answer cap: it neither starts nor
        # extends a busy sequence.
        name = (vol, rd.v2_targets.get(of))
        waiting = (verb == 'snapshot_delete' and code == 'layout_busy'
                   and busy_startup_wait(rd.v2_volume_records.get(vol, ()), of, cseq, rd.holder_kills.get(vol, ()),
                                         STARTUP_RESTARTS_MAX - startup_restarts.get(name, 0)))
        if waiting == 'restart':
            startup_restarts[name] = startup_restarts.get(name, 0) + 1
        if verb == 'snapshot_delete' and outcome == 'ok' and (vol, rd.v2_targets.get(of)) in startup_names:
            startup_names[(vol, rd.v2_targets.get(of))] = True
        if waiting:
            state = (0, 0)
        elif code in BUSY_CODES:
            st = busy.get(key)
            if st is None:
                st = busy[key] = [0, t if t is not None else 0]
            st[0] += 1
            state = tuple(st)
        else:
            st = busy.pop(key, None)
            state = (0, 0)
            # A busy sequence is env only when the same operation settles
            # it: an ok for the same volume, verb and target (and request
            # id, when given), within BUSY_MAX_ANSWERS answers and BUSY_MAX_S
            # of its first busy answer. Any other answer to it (an unknown,
            # a refusal), or a late ok, leaves a stuck intent.
            for line, breq in pending.pop(key, ()):
                late = st is None or st[0] > BUSY_MAX_ANSWERS or t is None or t - st[1] > BUSY_MAX_S * S
                if outcome == 'ok' and breq == req and not late:
                    counts['inside'] += 1
                    continue
                counts['unknown'] += 1
                if outcome != 'ok':
                    why = 'answered %s%s after it, not an ok for the same operation' % (outcome, (' code %s' % code) if code else '')
                elif breq != req:
                    why = 'the ok after it is for request %s, not %s' % (req, breq)
                else:
                    why = 'settled %.0f s after the first busy answer' % (((t - st[1]) / S) if st and t is not None else 0)
                stuck.append(line + ': L2 stuck intent: %s (env only until the same operation answers ok: at most %d '
                             'answers and %d s)' % (why, BUSY_MAX_ANSWERS, BUSY_MAX_S))
        row = rows.get(rid) if rid else None
        if row is None or row.get('proposed', True) is False or of in bad_row:
            continue
        counts['judged'] += 1
        lacking = [x for x in (row.get('facts') or []) if not fact_recorded(rd, x, vol)]
        if lacking:
            counts['unknown'] += 1
            for x in lacking:
                missing.setdefault(x, {}).setdefault(rid, 0)
                missing[x][rid] += 1
            continue
        if waiting:
            counts['inside'] += 1
            startup_wait += 1
            startup_names.setdefault((vol, rd.v2_targets.get(of)), False)
            continue
        got, why = judge_answer(rd, row, outcome, code, t, it, state, of, settles, create_windows)
        if got == 'fail' and outcome != 'ok' and code in (row.get('rerun_codes') or ()):
            got, why = judge_rerun(rd, of, verb, vol, req, t, it, outcome, settles, reruns, why)
        if got == 'v5':
            counts['untyped_unknown'] += 1
            continue
        codes = row.get('codes') or []
        line = ('op seq %s (%s %s, invoke seq %s): row %s expects %s%s%s, observed %s%s%s'
                % (cseq, verb, vol, of, rid, row.get('expect'), (' with code %s' % '|'.join(codes)) if codes else '',
                   (' (env %s)' % '|'.join(row.get('env') or [])) if row.get('env') else '',
                   outcome, (' code %s' % code) if code else '', (': ' + why) if why else ''))
        if got == 'inside' and code in BUSY_CODES:
            pending.setdefault(key, []).append((line, req))
            continue
        counts[got] += 1
        if got == 'inside':
            continue
        (fails if got == 'fail' else stuck).append(line)
    for key in sorted(pending, key=str):
        for line, _ in pending[key]:
            counts['unknown'] += 1
            stuck.append(line + ': L2 stuck intent: never cleared (the runner re-issues a busy answer at most %d times; '
                         'an exhausted sequence with no clearing answer is not credited as inside)' % BUSY_MAX_ANSWERS)
    out['rows'] = counts
    out['declared_reruns'] = {k: len(v) for k, v in reruns.items()}
    if reruns['harness']:
        reasons.append('V2 declared reruns: %d refusal(s) sent before the product\'s own "live until" and answered ok on '
                       'their rerun (a harness gap: the generator\'s rule does not know the product\'s): %s'
                       % (len(reruns['harness']), '; '.join(reruns['harness'][:MAX_NAMED])))
    out['busy_startup_wait'] = startup_wait
    out['busy_startup_wait_restarts'] = sum(startup_restarts.values())
    if startup_wait:
        reasons.append('V2 busy, holder in its startup wait: %d; names never deleted by the end of the run: %d'
                       % (startup_wait, sum(1 for v in startup_names.values() if not v)))
    out['facts_missing'] = {x: sum(v.values()) for x, v in missing.items()}
    out['row_fails'] = fails[:MAX_LISTED]
    out['row_unknowns'] = []
    for x in sorted(missing):
        per = missing[x]
        rids = sorted(per)
        out['row_unknowns'].append('%s %s: fact %s not recorded (%d operation(s) judged UNKNOWN%s); record %s next time'
                                   % ('row' if len(rids) == 1 else 'rows', ', '.join(rids), x, sum(per.values()),
                                      '' if len(rids) == 1 else ': ' + ', '.join('%s %d' % (k, per[k]) for k in rids),
                                      FACT_RECORD.get(x, 'it')))
    if load_volume:
        # The load volume's calls carry no row, so its answers are judged
        # here: tallied by verb and outcome (with code), and every answer
        # other than ok, or a refusal whose code a table row of its verb
        # declares environmental (env), or a call never answered, is a named
        # reason that makes V2 UNKNOWN.
        env = {}
        for row in rows.values():
            for a in row.get('action') or []:
                env.setdefault(a, set()).update(row.get('env') or [])
        mine = {seq: x for seq, x in rd.v2_invokes.items() if x[2] == load_volume}
        # A load operation that answered unknown inside a fault window and
        # was resolved after it counts with its placement
        # (place_load_resolutions); an unresolved one stays a named reason.
        # The declared windows by the product checks' rows; which rows (the
        # file, its sha256, the prefixes) is in the output.
        rows, out['load_window_rows'] = product_window_rows(product)
        placed = place_load_resolutions(rd, load_volume, load_declared_windows(rd, rows))
        out['load_volume_resolutions'] = [placed[k] for k in sorted(placed)]
        tally, odd, answered, cut_ts, covering = {}, [], set(), [], set()
        for t, of, cseq, outcome, code in rd.v2_completions:
            if of not in mine:
                continue
            answered.add(of)
            verb = mine[of][1]
            pl = placed.get(of) if outcome == 'unknown' else None
            if pl is not None and pl['placed']:
                key = 'unknown resolved %s' % pl['placed']
                tally.setdefault(verb, {})
                tally[verb][key] = tally[verb].get(key, 0) + 1
                if verb == 'cut' and pl['placed'] == 'committed':
                    covering.add(of)
                continue
            if outcome == 'ok' and verb == 'cut':
                covering.add(of)
            key = outcome if outcome == 'ok' else '%s %s' % (outcome, code or 'uncoded')
            tally.setdefault(verb, {})
            tally[verb][key] = tally[verb].get(key, 0) + 1
            if outcome == 'ok':
                if verb == 'cut' and t is not None:
                    cut_ts.append(t)
            elif not (outcome == 'refused' and code in env.get(verb, ())):
                odd.append('op seq %s (%s %s, invoke seq %s): %s%s%s' % (cseq, verb, load_volume, of, outcome,
                                                                       (' code %s' % code) if code else ' with no code',
                                                                       ' (not resolved: %s)' % pl['why'] if pl is not None else ''))
        for of in sorted(set(mine) - answered, key=str):
            odd.append('invoke seq %s (%s %s): never answered' % (of, mine[of][1], load_volume))
        out['load_volume_outcomes'] = tally
        # That the load ran to the end: its ok cuts, the last of them and the
        # history's end, in seconds from the history's first record (a rate
        # over the cuts' own span reads the same for a load that died early).
        rel = lambda t: None if t is None or rd.first_ns is None else round((t - rd.first_ns) / float(S), 3)
        out['load_volume_ran'] = {'ok_cuts': len(cut_ts), 'last_ok_cut_s': rel(max(cut_ts) if cut_ts else None),
                                  'history_end_s': rel(rd.last_ns),
                                  'committed_cuts': sum(1 for x in placed.values() if x['placed'] == 'committed')}
        load_hours(out, rd, mine, load_rate, load_volume, covering)
        if odd:
            out['row_unknowns'].append('the load volume %s: %d answer(s) other than ok or a declared environmental code, UNKNOWN '
                                       '(the first: %s)' % (load_volume, len(odd), '; '.join(odd[:MAX_NAMED])))
    if stuck:
        out['row_unknowns'].append('%d answer(s) in an env class but not within its bound (a stuck intent, or a stall not settled), UNKNOWN (the first: %s)'
                                   % (len(stuck), '; '.join(stuck[:MAX_NAMED])))
    out['findings'] = f
    for x in f:
        reasons.append('V2: ' + x)
    if fails:
        reasons.append('V2 FAIL: %d answer(s) outside their rule row: %s' % (len(fails), '; '.join(fails[:3])))
    for x in out['row_unknowns']:
        reasons.append('V2 UNKNOWN: ' + x)
    out['row_fail_count'] = len(fails)
    return out


def judge_v3(rd, reasons):
    f, shown = [], True
    p = rd.preflight
    res = (p.get('result') if isinstance(p.get('result'), dict) else {}) if p is not None else {}
    resources = res.get('resources')
    if p is None:
        shown = False
        f.append('no %s record: the run\'s budgets are not shown declared and checked' % PREFLIGHT_VERB)
    elif res.get('refused') is True:
        bad = [x.get('resource') for x in (resources or []) if isinstance(x, dict) and x.get('ok') is not True]
        f.append('the capacity preflight refused the run (seq %s): %s' % (p.get('seq'), ', '.join(map(str, bad)) or 'refused'))
    elif res.get('refused') is not False:
        shown = False
        f.append('the capacity preflight (seq %s) records refused %r, not false: the run\'s budgets are not shown checked'
                 % (p.get('seq'), res.get('refused')))
    elif not (isinstance(resources, list) and resources
              and all(isinstance(x, dict) and x.get('ok') is True for x in resources)):
        shown = False
        f.append('the capacity preflight (seq %s) does not show every resource ok true (resources %r): the run\'s budgets '
                 'are not shown checked' % (p.get('seq'), resources))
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
    refused = p is not None and res.get('refused') is True
    out = cond('met' if not f else ('not met' if (stops or late or refused) else 'not shown'), findings=f,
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


def judge_v4(start_rcs, teardown_rcs, reasons, rd=None, require_daemon_leaf=False):
    f, missing, failed = [], False, False
    steps = {}
    # The owned cgroup proof (cgroup_end: every receipt ended, no guest leaf
    # live, the run's subtree read): absent is not shown; not ok, a live
    # leaf or a subtree not read is not met, whatever the exit statuses say.
    if rd is not None and not rd.parse_error:
        if not rd.cgroup_ends:
            missing = True
            f.append('no %s record: the run\'s owned cgroups are not shown cleared' % CGROUP_END_VERB)
        for r in rd.cgroup_ends:
            res = r.get('result') if isinstance(r.get('result'), dict) else {}
            why = []
            if res.get('outcome') != 'ok':
                why.append('outcome %r%s' % (res.get('outcome'), (' (%s)' % res['reason']) if res.get('reason') else ''))
            # live_leaves: none is null on the wire (a nil list), or empty.
            if res.get('live_leaves') not in (None, []):
                why.append('live leaves %r' % (res.get('live_leaves'),))
            if res.get('subtree_unknown') or not res.get('subtree'):
                why.append('the run\'s subtree not read (%s)' % (res.get('subtree_unknown') or 'no subtree'))
            if why:
                failed = True
                f.append('%s seq %s: %s: what the run owns is not shown cleared (the next run is INVALID until it is cleaned)'
                         % (CGROUP_END_VERB, r.get('seq'), '; '.join(why)))
    # The daemon leaf (the processes the ownership script starts to outlive
    # their step). Required (--require-daemon-leaf, the live soak's: its
    # runner makes one), or once a cgroup start names one or an end is
    # recorded: exactly one leaf is named (two are ambiguous, none is not
    # shown) and its end is shown: no cgroup_daemons_end is not shown; an
    # end not ok, not settled, with members left, of another leaf, or
    # recorded before the start that named the leaf is not met. Not
    # required, and neither record present: a history from a runner
    # before the daemon leaf (a re-judge), said so in V4's daemon_leaf.
    daemon_leaf = None
    if rd is not None and not rd.parse_error:
        starts = []
        for r in rd.cgroup_starts:
            res = r.get('result') if isinstance(r.get('result'), dict) else {}
            if res.get('daemon_leaf'):
                starts.append((r.get('seq'), r.get('mono_ns'), res.get('daemon_leaf')))
        named = sorted(set(leaf for _, _, leaf in starts))
        if not require_daemon_leaf and not starts and not rd.daemons_ends:
            daemon_leaf = ('legacy: the cgroup start names no daemon leaf and no %s is recorded (a runner before the '
                           'daemon leaf); its end is not part of this history' % CGROUP_DAEMONS_END_VERB)
        else:
            daemon_leaf = 'named %s' % (', '.join(named) or 'none')
            leaf, start_seq, start_ns = None, None, None
            if not named:
                missing = True
                f.append("no %s names a daemon leaf: the run's daemons are not shown cleared" % CGROUP_START_VERB)
            elif len(named) > 1:
                failed = True
                f.append('%s names %d daemon leaves (%s): one per run, which one ended is ambiguous'
                         % (CGROUP_START_VERB, len(named), ', '.join(named)))
            else:
                leaf = named[0]
                first = min((st for st in starts if _int(st[0]) and _int(st[1])), default=None)
                if first is not None:
                    start_seq, start_ns = first[0], first[1]
            if not rd.daemons_ends:
                missing = True
                f.append("no %s record: the run's daemon leaf %s is not shown ended" % (CGROUP_DAEMONS_END_VERB, ', '.join(named) or '(none named)'))
            for r in rd.daemons_ends:
                res = r.get('result') if isinstance(r.get('result'), dict) else {}
                why = []
                if res.get('outcome') != 'ok':
                    why.append('outcome %r%s' % (res.get('outcome'), (' (%s)' % res['reason']) if res.get('reason') else ''))
                if res.get('state') != 'settled':
                    why.append('state %r, not settled' % (res.get('state'),))
                if res.get('left') not in (None, []):
                    why.append('left %r' % (res.get('left'),))
                if leaf is None or res.get('leaf') != leaf:
                    why.append('leaf %r is not the one leaf the cgroup start named (%s)' % (res.get('leaf'), ', '.join(named) or 'none'))
                if (start_seq is None or not _int(r.get('seq')) or not _int(r.get('mono_ns'))
                        or r.get('seq') <= start_seq or r.get('mono_ns') <= start_ns):
                    why.append('not recorded after the cgroup start that named the leaf (seq %r at %r ns, the start seq %r at %r ns)'
                               % (r.get('seq'), r.get('mono_ns'), start_seq, start_ns))
                if why:
                    failed = True
                    f.append("%s seq %s: %s: the run's daemons are not shown cleared (the next run is INVALID until it is cleaned)"
                             % (CGROUP_DAEMONS_END_VERB, r.get('seq'), '; '.join(why)))
    # The operation leaves (each typed operation's command in a leaf of its
    # own, ended at its rc or its deadline). Required under the live soak's
    # flag, or once the cgroup end carries the account or an end is
    # recorded: the last cgroup_end carries the account (op_leaves,
    # op_leaf_ends, op_leaves_left) and one op_leaf_end per end it counts
    # (else not shown); no leaf is left, every leaf made is ended, and
    # every end is ok and, at rc, killed nothing (a straggler that outlived
    # its command), else not met. A kill at the deadline is the
    # operation's own unknown: not V4's.
    if rd is not None and not rd.parse_error:
        last = rd.cgroup_ends[-1] if rd.cgroup_ends else None
        lres = last.get('result') if last is not None and isinstance(last.get('result'), dict) else {}
        if require_daemon_leaf or 'op_leaves_left' in lres or rd.op_leaf_ends:
            made, ended_n, left = lres.get('op_leaves'), lres.get('op_leaf_ends'), lres.get('op_leaves_left', _ABSENT)
            if last is None or not isinstance(left, list) or not _int(made) or not _int(ended_n):
                missing = True
                f.append("no %s carries the operation leaves' account (op_leaves, op_leaf_ends, op_leaves_left a list): "
                         "the typed operations' leaves are not shown ended" % CGROUP_END_VERB)
            else:
                if left:
                    failed = True
                    f.append("%s seq %s: operation leaves still held at the run's end %r" % (CGROUP_END_VERB, last.get('seq'), left))
                if ended_n != made:
                    failed = True
                    f.append('%s seq %s: %d ends of %d operation leaves made' % (CGROUP_END_VERB, last.get('seq'), ended_n, made))
                if len(rd.op_leaf_ends) < ended_n:
                    missing = True
                    f.append('%d %s record(s) for the %d ends %s counts: an end is not shown'
                             % (len(rd.op_leaf_ends), OP_LEAF_END_VERB, ended_n, CGROUP_END_VERB))
            for r in rd.op_leaf_ends:
                res = r.get('result') if isinstance(r.get('result'), dict) else {}
                why = []
                if res.get('outcome') != 'ok':
                    why.append('outcome %r%s' % (res.get('outcome'), (' (%s)' % res['reason']) if res.get('reason') else ''))
                if res.get('at') == 'rc' and res.get('killed') != 0:
                    why.append('killed %s at rc %r: a process outlived its command (launch %s)'
                               % (res.get('killed'), res.get('killed_procs'), res.get('launch')))
                if why:
                    failed = True
                    f.append('%s seq %s (%s): %s' % (OP_LEAF_END_VERB, r.get('seq'), res.get('leaf'), '; '.join(why)))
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
    return cond(status, findings=f, steps=steps, daemon_leaf=daemon_leaf)


_ABSENT = object()


def _int(v):
    """An integer: type int exactly (not bool, float or None)."""
    return type(v) is int


def _ns(v):
    return v if _int(v) else None


_RFC3339 = re.compile(r'^(\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2})(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$')


def _parse_time(v):
    """An RFC 3339 time (the product's decided_at), or None."""
    m = _RFC3339.match(v) if isinstance(v, str) else None
    if not m:
        return None
    try:
        return datetime.datetime.fromisoformat(m.group(1) + (m.group(2) or '')[:7] +
                                               ('+00:00' if m.group(3) == 'Z' else m.group(3)))
    except ValueError:
        return None


def ingest_evidence(rd):
    """Parses, once and strictly, every record the restart table reads; the
    window logic reads only what this returns. A record that fails is never
    read as valid: it marks what it names not canonical (UNKNOWN), and one
    that names nothing usable closes every window.
      - a blockmaster kill/restart invoke: a positive integer seq, unique in
        the history, and an integer stamp;
      - a completion naming it (`of` equal to its seq, whatever the type):
        exactly one, with an integer `of` and a positive unique integer
        seq, the invoke's own op and verb, an outcome in OUTCOMES, an
        integer stamp at or after the invoke, read after it;
      - a probe record (master_answering, realized_outage): a positive unique
        integer seq, client runner, an integer stamp, result.process
        blockmaster, integer kill_seq and restart_seq; master_answering an
        integer answering_mono_ns at or before its stamp; realized_outage a
        status observed or unknown, kill_mono_ns integer where given, and
        observed with an integer answering_mono_ns at or before its stamp;
      - a unit_restart (unit_restart_inputs).
    Returns (invokes {seq: {verb, t, outcome, done}}, bad {seq: why},
    closed_all [why], answering [(kill, restart, ns, stamp)], outages
    [(kill, restart, status, reason, kill_mono_ns, answering ns, stamp)],
    units [(exit bound or None, status, seq, volume, reason, why not
    canonical or None)])."""
    inv, bad, closed_all = {}, {}, []
    for i, r in rd.ev_invokes:
        seq, t, verb = r.get('seq'), r.get('mono_ns'), r.get('verb')
        if not _int(seq) or seq <= 0 or not _int(t):
            closed_all.append('a blockmaster %s invoke with seq %r, mono_ns %r' % (verb, seq, t))
            continue
        if seq in rd.dup_seqs:
            bad[seq] = 'seq %s is not unique in the history' % seq
        inv[seq] = {'verb': verb, 'op': r.get('op'), 't': t, 'i': i, 'outcome': None, 'done': None, 'n': 0}
    for i, of, cseq, op, verb, outcome, t in rd.ev_completes:
        e = inv.get(of)
        if e is None:
            continue
        e['n'] += 1
        k = int(of)
        why = None
        if not _int(of):
            why = 'a completion with of %r, not an integer' % (of,)
        elif not _int(cseq) or cseq <= 0 or cseq in rd.dup_seqs:
            why = 'a completion with seq %r, not a unique positive integer' % (cseq,)
        elif op != e['op'] or verb != e['verb']:
            why = 'a completion of %s %s for the %s %s invoke' % (op, verb, e['op'], e['verb'])
        elif outcome is _ABSENT or outcome not in OUTCOMES:
            why = 'a completion with outcome %r' % (None if outcome is _ABSENT else outcome,)
        elif not _int(t) or t < e['t'] or i < e['i']:
            why = 'a completion at %r, before its invoke' % (t,)
        if why:
            bad.setdefault(k, why)
        e['outcome'], e['done'] = (outcome if outcome is not _ABSENT else None), (t if _int(t) else None)
    for k, e in inv.items():
        if e['n'] > 1:
            bad[k] = '%d completions of the blockmaster %s seq %s' % (e['n'], e['verb'], k)
    answering, outages = [], []
    for i, r in rd.ev_probes:
        res = r.get('result') if isinstance(r.get('result'), dict) else {}
        verb, seq, t = r.get('verb'), r.get('seq'), r.get('mono_ns')
        ks, rs, at = res.get('kill_seq'), res.get('restart_seq'), res.get('answering_mono_ns')
        why = None
        if not _int(seq) or seq <= 0 or seq in rd.dup_seqs:
            why = 'seq %r not a unique positive integer' % (seq,)
        elif r.get('client') != 'runner' or res.get('process') != MASTER_PROCESS:
            why = 'client %r, process %r' % (r.get('client'), res.get('process'))
        elif not _int(t) or not _int(ks) or not _int(rs):
            why = 'mono_ns %r, kill_seq %r, restart_seq %r not integers' % (t, ks, rs)
        elif verb == MASTER_ANSWERING_VERB and (not _int(at) or at > t):
            why = 'answering_mono_ns %r not an integer at or before its record %r' % (at, t)
        elif verb == REALIZED_OUTAGE_VERB and res.get('status') not in ('observed', 'unknown'):
            why = 'status %r' % (res.get('status'),)
        elif verb == REALIZED_OUTAGE_VERB and 'kill_mono_ns' in res and not _int(res.get('kill_mono_ns')):
            why = 'kill_mono_ns %r' % (res.get('kill_mono_ns'),)
        elif verb == REALIZED_OUTAGE_VERB and res.get('status') == 'observed' and (not _int(at) or at > t):
            why = 'observed with answering_mono_ns %r not at or before its record %r' % (at, t)
        if why:
            why = '%s seq %r: %s' % (verb, seq, why)
            if _int(ks) and ks in inv:
                bad.setdefault(ks, why)
            else:
                closed_all.append(why)
            continue
        if verb == MASTER_ANSWERING_VERB:
            answering.append((ks, rs, at, t))
        else:
            outages.append((ks, rs, res.get('status'), res.get('reason'), res.get('kill_mono_ns'), at, t))
    units = []
    for i, r in rd.ev_units:
        res = r.get('result') if isinstance(r.get('result'), dict) else {}
        ex, status, why, defect = unit_restart_inputs(r, rd.dup_seqs)
        units.append((ex, status, r.get('seq'), res.get('volume'), why, defect))
    return inv, bad, closed_all, answering, outages, units


def unit_restart_inputs(r, dup_seqs=()):
    """A unit_restart's (exit bound (lower, upper) or None, exit status,
    reason or None, why it is not canonical or None), by the producer's
    contract, fail-closed:
      - a positive integer seq unique in the history, client runner, an
        integer stamp, a volume name, old_pid digits and old_start set;
      - exit_status an integer, exited_ms_before a non-negative integer,
        the launch-timing bundle present, whole and consistent
        (history_check.unit_timing);
      - the exit bounded: exit_time_bounded true, exit_ts_lower_ns <=
        exit_ts_upper_ns <= launch_ts, integers (the last live and the first
        gone observation of the same pid/start, before the relaunch);
      - reason_state 'missing': no reason, last_exit or reason_source field
        (only the no-record row applies); 'proven': a reason in
        REASON_CODES with this exit's code, reason_source last_exit_record
        and a last_exit agreeing with the event (reason, an integer code =
        exit status, an integer pid = old_pid, pid_start = old_start, an
        RFC 3339 decided_at); any other state, or none, is a defect."""
    res = r.get('result') if isinstance(r.get('result'), dict) else {}
    t, seq, status = r.get('mono_ns'), r.get('seq'), res.get('exit_status')

    def no(why):
        return None, status, None, why

    if not _int(seq) or seq <= 0 or seq in dup_seqs:
        return no('seq %r is not a unique positive integer' % (seq,))
    if r.get('client') != 'runner' or not _int(t):
        return no('client %r, mono_ns %r' % (r.get('client'), t))
    vol, pid, start = res.get('volume'), res.get('old_pid'), res.get('old_start')
    if not (isinstance(vol, str) and vol) or not (isinstance(pid, str) and pid.isdigit() and int(pid) > 0) \
            or not (isinstance(start, str) and start):
        return no('volume %r, old_pid %r, old_start %r' % (vol, pid, start))
    if not _int(status):
        return no('exit_status %r is not an integer' % (status,))
    if not _int(res.get('exited_ms_before')) or res['exited_ms_before'] < 0:
        return no('exited_ms_before %r is not a non-negative integer' % (res.get('exited_ms_before'),))
    timing, bad = hc.unit_timing(r)
    if bad or not timing:
        return no('launch timing: %s' % (bad or 'none'))
    lo, hi = res.get('exit_ts_lower_ns'), res.get('exit_ts_upper_ns')
    if res.get('exit_time_bounded') is not True or not _int(lo) or not _int(hi) or not lo <= hi <= timing[2]:
        return no('the exit time is not bounded before the relaunch (exit_time_bounded %r, %r to %r, launch_ts %r)' % (
            res.get('exit_time_bounded'), lo, hi, timing[2]))
    ex = (lo, hi)
    state = res.get('reason_state')
    if state == 'missing':
        present = [k for k in (EXIT_REASON_FIELD, 'last_exit', 'reason_source') if k in res]
        if present:
            return no('reason_state missing with %s' % ', '.join(present))
        return ex, status, None, None
    if state != 'proven':
        return no('reason_state %r: the last-exit reason is not proven' % (state,))
    why, le = res.get(EXIT_REASON_FIELD), res.get('last_exit')
    if REASON_CODES.get(why) != status:
        return no('reason %r with exit %s: not in the product registry with that code' % (why, status))
    if res.get('reason_source') != 'last_exit_record' or not isinstance(le, dict):
        return no('reason %s without its last-exit record' % why)
    if le.get('reason') != why or not _int(le.get('code')) or le['code'] != status or not _int(le.get('pid')) \
            or str(le['pid']) != pid or le.get('pid_start') != start or _parse_time(le.get('decided_at')) is None:
        return no('reason %s: its last-exit record does not agree with the event (%r; exit %s, old_pid %s, old_start %s)'
                  % (why, le, status, pid, start))
    return ex, status, why, None


def master_windows(rd, ev=None, *, include_exit_slack=True):
    """The restart table's master-fault windows, from ingest_evidence's
    parsed records only: one per ok kill of the blockmaster, paired with
    the ok restart of that same kill; anything else opens none (its exits
    are UNKNOWN). The kill completed before its restart was invoked; a
    stamp is never read from a refused, failed or unanswered invoke; the
    window starts at the ok kill's own invoke stamp.
      - With the probe's records in the history (#329): the restart is the
        one that a realized_outage 'observed' and a master_answering name
        with this kill_seq and its restart_seq; every record of that pair
        must agree (no other status, one answering_mono_ns, at or before
        every record of the pair, kill_mono_ns = the kill's invoke stamp
        where given), and the answer lies inside the restart (invoke to
        completion). The window ends at answering_mono_ns +
        MASTER_ANSWERING_SLACK_S. A record of another restart of the same
        kill neither opens nor vetoes it. The eligible kill <-> restart
        relation is built whole first: a window only for a one-to-one
        component; a kill with two eligible restarts, or a restart two kills
        claim, opens none.
      - Without them: the first ok restart after the ok kill in history
        order, no other kill read between them (a tied stamp included); the
        window ends at that restart's completion + MASTER_EXIT_SLACK_S.
    include_exit_slack=False uses the answer itself (or the legacy restart
    completion), without padding intended for process-exit attribution.
    A parse failure that names no kill closes every window. Returns
    [(kill seq, start, end, slack used, None)] for open windows and
    [(kill seq, start, end or None, None, why none)] otherwise."""
    probe_slack = MASTER_ANSWERING_SLACK_S if include_exit_slack else 0
    legacy_slack = MASTER_EXIT_SLACK_S if include_exit_slack else 0
    inv, bad, closed_all, answering, outages, _ = ev or ingest_evidence(rd)
    if closed_all:
        return [(None, min([e['t'] for e in inv.values()] or [0]), None, None,
                 'blockmaster evidence not canonical: %s' % closed_all[0])]
    kills = sorted((e['i'], e['t'], k) for k, e in inv.items() if e['verb'] == 'kill')  # history order
    restarts = sorted((e['i'], e['t'], k) for k, e in inv.items() if e['verb'] == 'restart')

    def usable(kseq, rseq):
        kent, rent = inv[kseq], inv.get(rseq)
        return rent is not None and rent['verb'] == 'restart' and rseq not in bad and rent['outcome'] == 'ok' \
            and rent['i'] > kent['i'] and rent['t'] > kent['t'] and kent['done'] is not None \
            and kent['done'] <= rent['t'] and rent['done'] is not None

    def probe_pair(kseq, rseq):
        """(answering ns, None) when the probe's records make (kseq, rseq) an
        eligible pair, else (None, why)."""
        kt = inv[kseq]['t']
        outs = [o for o in outages if o[0] == kseq and o[1] == rseq]
        ans = [a for a in answering if a[0] == kseq and a[1] == rseq]
        if not usable(kseq, rseq):
            return None, 'restart seq %s is not an ok restart after the settled kill' % rseq
        rent = inv[rseq]
        stamps = {a[2] for a in ans} | {o[5] for o in outs if o[5] is not None}
        at = next(iter(stamps)) if len(stamps) == 1 else None
        if not outs or not ans:
            return None, 'restart seq %s has no %s' % (rseq, 'realized_outage' if not outs else 'master_answering')
        if any(o[2] != 'observed' for o in outs):
            return None, 'realized_outage %s for restart seq %s' % ('/'.join(sorted({str(o[2]) for o in outs})), rseq)
        if at is None:
            return None, 'answering_mono_ns %s for restart seq %s: not one' % (sorted(stamps), rseq)
        if any(o[4] is not None and o[4] != kt for o in outs):
            return None, 'kill_mono_ns %s is not the kill invoke stamp %s' % ([o[4] for o in outs], kt)
        if not rent['t'] <= at <= rent['done'] or any(at > x[-1] for x in outs + ans):
            return None, 'answering_mono_ns %s outside restart seq %s (%s to %s) or after a record of the pair' % (
                at, rseq, rent['t'], rent['done'])
        return at, None

    # The whole eligible kill <-> restart relation first: a window only for
    # a one-to-one component; a kill or a restart in more than one eligible
    # pair is ambiguous, and every kill it touches opens none.
    elig, kwhy, claims = {}, {}, {}
    if rd.require_probe_pair:
        for _, _, kseq in kills:
            if kseq in bad or inv[kseq]['outcome'] != 'ok':
                continue
            elig[kseq] = []
            for rseq in sorted({o[1] for o in outages if o[0] == kseq} | {a[1] for a in answering if a[0] == kseq}):
                at, why = probe_pair(kseq, rseq)
                if at is None:
                    kwhy.setdefault(kseq, why)
                else:
                    elig[kseq].append((rseq, at))
                    claims.setdefault(rseq, []).append(kseq)
    out = []
    for ki, kt, kseq in kills:
        kent = inv[kseq]
        if kseq in bad:
            out.append((kseq, kt, None, None, bad[kseq]))
            continue
        if kent['outcome'] != 'ok':
            continue  # a refused, failed or unanswered kill opens nothing and lends no stamp
        if rd.require_probe_pair:
            e = elig.get(kseq, [])
            if len(e) > 1:
                out.append((kseq, kt, None, None, 'kill seq %s has %d eligible ok restarts (seq %s): ambiguous'
                            % (kseq, len(e), ', '.join(str(x[0]) for x in e))))
            elif e and len(claims[e[0][0]]) > 1:
                out.append((kseq, kt, None, None, 'restart seq %s is claimed by kills seq %s: ambiguous'
                            % (e[0][0], ', '.join(map(str, claims[e[0][0]])))))
            elif e:
                out.append((kseq, kt, e[0][1] + probe_slack * S,
                            '%s + %d s' % (MASTER_ANSWERING_VERB, probe_slack), None))
            else:
                out.append((kseq, kt, None, None, kwhy.get(kseq) or
                            'no realized_outage observed and master_answering for kill seq %s' % kseq))
            continue
        # without the probe's records: the first ok restart after the kill in
        # history order, no other kill read between them (a tied stamp too)
        nxt = [(ri, rseq) for ri, _, rseq in restarts if ri > ki and inv[rseq]['outcome'] == 'ok']
        if not nxt:
            out.append((kseq, kt, None, None, 'no ok restart after it'))
            continue
        ri, rseq = nxt[0]
        if any(ki < k2i < ri for k2i, _, k2 in kills if k2 != kseq):
            out.append((kseq, kt, None, None, 'another kill read before its restart seq %s' % rseq))
        elif not usable(kseq, rseq):
            out.append((kseq, kt, None, None, bad.get(rseq) or 'restart seq %s is not an ok restart after the settled kill'
                        % rseq))
        else:
            out.append((kseq, kt, inv[rseq]['done'] + legacy_slack * S,
                        'restart completion + %d s' % legacy_slack, None))
    return out


def attribute_restarts(rd):
    """Types each unit_restart by the restart table over master_windows
    (one ok kill and the ok restart of that kill each), many to one, from
    canonical inputs only (unit_restart_inputs; a defect is UNKNOWN). An
    exit is inside a window when its whole bound is. Records
    the slack used per window, and names an ok kill that opened none.
    AMBIGUOUS_REASONS are UNKNOWN in a window too.
      - a reason (the holder's last-exit record) outside the 75 class:
        typed by it;
      - a MASTER_REASONS reason, exit status 75, inside a window: typed
        (by record);
      - a MASTER_REASONS reason outside every window: UNKNOWN, named (the
        renewal signal);
      - another 75-class reason: UNKNOWN;
      - no reason, exit status 75, inside a window: typed, "window, no
        record", counted and named;
      - no reason otherwise: UNKNOWN.
    Sets rd.restarts_untyped (its list, and the renewal signals); returns
    {fault seq: [(restart seq, 'record' | 'window, no record')]}."""
    by_fault, untyped, renewal, slack = {}, [], [], {}
    ev = ingest_evidence(rd)
    windows = master_windows(rd, ev)
    rd.unit_restarts = [u[:5] for u in ev[5]]
    for ex, status, seq, vol, why, defect in ev[5]:
        if defect:
            untyped.append((seq, vol, status, 'inputs not canonical: %s' % defect))
            continue
        hit, closed = None, None
        if status == MASTER_EXIT_STATUS and ex is not None:
            lo, hi = ex
            for kseq, a, end, used, shut in windows:
                if shut:
                    if a <= hi and (end is None or lo <= end):  # the latest such kill names it
                        closed = 'master kill seq %s opened none: %s' % (kseq, shut)
                    continue
                if a <= lo and hi <= end:  # the whole exit bound inside the window
                    hit = kseq
                    slack[kseq] = used
                    break
                if a <= hi and lo <= end:
                    closed = 'exit bound %d to %d ns not inside master kill seq %s window' % (lo, hi, kseq)
        if why and status != MASTER_EXIT_STATUS:
            continue
        if why and why in AMBIGUOUS_REASONS:
            untyped.append((seq, vol, status, '%s is not master-specific: no declared fault of its kind explains it' % why))
        elif why and why not in MASTER_REASONS:
            untyped.append((seq, vol, status, '%s, a 75-class reason no master fault explains' % why))
        elif why and hit is None:
            untyped.append((seq, vol, status, '%s outside every master-fault window' % why + (' (%s)' % closed if closed else '')))
            renewal.append('%s seq %s (%s)' % (vol, seq, why))
        elif hit is None:
            untyped.append((seq, vol, status, ('no last-exit reason, outside every master-fault window' if status == MASTER_EXIT_STATUS
                                               else 'no last-exit reason') + (' (%s)' % closed if closed else '')))
        else:
            by_fault.setdefault(hit, []).append((seq, 'record' if why else 'window, no record'))
    rd.restarts_untyped = len(untyped)
    rd.restarts_untyped_list = untyped
    rd.renewal_signals = renewal
    rd.fault_slack = slack
    # each bounded exit's bracket width, an input to the window bounds
    rd.exit_brackets = {str(seq): ex[1] - ex[0] for ex, _, seq, _, _ in rd.unit_restarts if ex is not None}
    return by_fault


def judge_v5(rd, share, reasons):
    by_fault = attribute_restarts(rd)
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
               lease_fence_attribution=lfa,
               unit_restarts_attributed=sum(len(v) for v in by_fault.values()),
               unit_restarts_by_record=sum(1 for v in by_fault.values() for _, how in v if how == 'record'),
               unit_restarts_window_no_record=sum(1 for v in by_fault.values() for _, how in v if how != 'record'),
               renewal_signals=len(rd.renewal_signals),
               master_exit_slack_seconds=MASTER_EXIT_SLACK_S,
               master_answering_slack_seconds=MASTER_ANSWERING_SLACK_S,
               window_slack_used={str(k): v for k, v in rd.fault_slack.items()},
               exit_bracket_width_ns=rd.exit_brackets,
               exit_bracket_width_max_ns=max(rd.exit_brackets.values()) if rd.exit_brackets else None)
    if by_fault:
        # Attributed, not acceptable in itself: the fault's seq is named so
        # the exits stay traceable to it, and how each was typed.
        reasons.append('V5 note: %d unit_restart(s) with exit %d attributed to master faults (inside the kill-to-restart '
                       'window; %d by record, %d window, no record): %s'
                       % (out['unit_restarts_attributed'], MASTER_EXIT_STATUS,
                          out['unit_restarts_by_record'], out['unit_restarts_window_no_record'],
                          '; '.join('master fault seq %s (to %s): %d (unit_restart seq %s)'
                                    % (k, rd.fault_slack[k], len(v), ', '.join('%s %s' % x for x in v[:MAX_NAMED]) + (', ...' if len(v) > MAX_NAMED else ''))
                                    for k, v in sorted(by_fault.items(), key=lambda kv: str(kv[0]))[:MAX_LISTED])))
    f = []
    if rd.restarts_untyped:
        # An untyped holder exit has no tolerance of its own: the share is
        # for answers, not for a relaunch nobody can attribute.
        out['status'] = 'not met'
        f.append('%d of %d unit_restart records are not typed by the restart table (the first: %s): an untyped relaunch '
                 'is never inside the share' % (rd.restarts_untyped, rd.restarts,
                                                '; '.join('seq %s %s exit %s: %s' % x for x in rd.restarts_untyped_list[:MAX_NAMED])))
        if rd.renewal_signals:
            f.append('%d holder exit(s) with a master-explained reason while no master fault was open (the renewal signal): %s'
                     % (len(rd.renewal_signals), ', '.join(rd.renewal_signals[:MAX_NAMED])))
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


def _unread_counts(node):
    """Every 'unread' count in RG's unread report (nested dicts)."""
    if isinstance(node, dict):
        for k, v in node.items():
            if k == 'unread' and isinstance(v, (int, float)) and not isinstance(v, bool):
                yield v
            else:
                yield from _unread_counts(v)


def rg_run_series(history, product=None):
    """The series RG owes for this run, from the same source RG reads: the
    product reader's RESOURCE_SAMPLE_VERB records and RESOURCE_SERIES, each
    series one (name, owner) with history_check's _rg_owner, a numeric value
    making a point. Returns (series names in the reader's order, the set of
    (name, owner) the run's samples hold, the run's recorded extent in
    seconds: the largest of the history's first to last record, each sampler
    window (the reader's RESOURCE_START_VERB to RESOURCE_END_VERB, or to the
    history's last record when it never ended) and the first to last
    sample, on the history's clock)."""
    if hc.PRODUCT is None:
        hc.load_product(product or hc.DEFAULT_PRODUCT)
    prod = hc.PRODUCT
    names = tuple(sp[2] for sp in prod.RESOURCE_SERIES)
    sverb, everb = getattr(prod, 'RESOURCE_START_VERB', None), getattr(prod, 'RESOURCE_END_VERB', None)
    series, lo, hi, first, last, starts, ends = set(), None, None, None, None, [], []
    with open_history(history) as fh:
        for line in fh:
            if not line.strip():
                continue
            try:
                r = json.loads(line)
            except ValueError:
                continue
            if not isinstance(r, dict):
                continue
            t = r.get('mono_ns')
            if not isinstance(t, int) or isinstance(t, bool):
                t = None
            if t is not None:
                first = t if first is None else min(first, t)
                last = t if last is None else max(last, t)
            if r.get('kind') != 'observe':
                continue
            if t is not None and sverb and r.get('verb') == sverb:
                starts.append(t)
            if t is not None and everb and r.get('verb') == everb:
                ends.append(t)
            if r.get('verb') != prod.RESOURCE_SAMPLE_VERB:
                continue
            if t is not None:
                lo = t if lo is None else min(lo, t)
                hi = t if hi is None else max(hi, t)
            res = r.get('result') or {}
            for kind, owner_f, name, field, _, _, _ in prod.RESOURCE_SERIES:
                v = res.get(field)
                if res.get('kind') == kind and isinstance(v, (int, float)) and not isinstance(v, bool):
                    series.add((name, str(hc._rg_owner(res, owner_f))))
    spans = [0.0]
    if lo is not None:
        spans.append((hi - lo) / 1e9)
    if first is not None:
        spans.append((last - first) / 1e9)
    for st in starts:
        after = [e for e in ends if e >= st]
        spans.append(((min(after) if after else last) - st) / 1e9)
    return names, series, max(spans)


def judge_rg_short(checks, names, series):
    """The 1 h row's RG check: (accepted, [why not]). Accepted only when RG
    answered UNKNOWN, not blocked, every coverage finding is a series name's
    'no ... series with enough samples' and each name has at least one
    series, every not-judged series' note gives a span below RG_MIN_SPAN_H,
    nothing is capped or uncovered and no value went unread."""
    try:
        with open(checks, encoding='utf-8') as fh:
            got = json.load(fh)
    except (OSError, ValueError) as e:
        return False, ['the checkers\' output cannot be read (%s)' % e]
    v = got.get('RG') if isinstance(got, dict) else None
    if not isinstance(v, dict):
        return False, ['RG did not run: no RG verdict in the checkers\' output']
    why = []
    if v.get('blocked'):
        why.append('RG blocked (%s)' % v['blocked'])
    if v.get('verdict') != 'UNKNOWN':
        why.append('RG answered %s, not UNKNOWN' % v.get('verdict'))
    findings = [str(x) for x in (v.get('findings') or [])]
    kinds = v.get('kinds') or []
    cov = v.get('coverage') if isinstance(v.get('coverage'), dict) else {}
    if not series:
        why.append('the run holds no RG series: its samples carry no value RG reads')
    named = set()
    for i, x in enumerate(findings):
        kind = kinds[i] if i < len(kinds) else 'coverage'
        if kind == 'note':
            continue
        m = RG_SHORT_COVERAGE.match(x)
        if m and kind == 'coverage':
            named.add(m.group(1))
        else:
            why.append('RG %s finding other than the span: %s' % (kind, x[:160]))
    owed = {}
    for n, o in series:
        owed[n] = owed.get(n, 0) + 1
    for n in names:
        c = cov.get(n)
        if not isinstance(c, dict):
            why.append('RG reports no %s coverage: the run owes %d %s series' % (n, owed.get(n, 0), n))
            continue
        if c.get('judged'):
            why.append('RG judged %d %s series' % (c['judged'], n))
        if not owed.get(n):
            why.append('the run holds no %s series: missing coverage, not a short span' % n)
        if c.get('not_judged') != owed.get(n, 0):
            why.append('RG counts %s %s series not judged, the run holds %d' % (c.get('not_judged'), n, owed.get(n, 0)))
        if n not in named:
            why.append('RG gives no span finding for %s' % n)
    noted = []
    for x in findings:
        m = RG_SHORT_NOTE.match(x)
        if not m:
            continue
        noted.append((m.group(1), m.group(2)))
        if float(m.group(4)) >= hc.RG_MIN_SPAN_H:
            why.append('RG series %s %s not judged with a span of %s h, not below %g h: short on points, not on span'
                       % (m.group(1), m.group(2), m.group(4), hc.RG_MIN_SPAN_H))
    dup = sorted({k for k in noted if noted.count(k) > 1})
    if dup:
        why.append('RG notes a series more than once: %s' % ', '.join('%s %s' % k for k in dup[:5]))
    missing = sorted(set(series) - set(noted))
    if missing:
        why.append('RG gives no span note for the run\'s series %s' % ', '.join('%s %s' % k for k in missing[:5]))
    extra = sorted(set(noted) - set(series))
    if extra:
        why.append('RG notes series the run does not hold: %s' % ', '.join('%s %s' % k for k in extra[:5]))
    for key in ('capped', 'uncovered'):
        if cov.get(key):
            why.append('RG %s: %s' % (key, '; '.join(str(x) for x in cov[key])[:200]))
    unread = sum(_unread_counts(cov.get('unread')))
    if unread:
        why.append('RG reports %d unread value(s)' % unread)
    return not why, why


def judge_ck(rd, supplied=None):
    """CK, the session's checkpoint coverage (the module text): a dict with
    status PASS, FAIL, UNKNOWN or not judged, its findings and what it
    reports. supplied: (seconds, commit), the session's cycle bound for a
    history that does not record it."""
    recs = rd.ck
    first = next((res for _, v, res in recs if v == 'session_isolation'), None)
    end = next((res for _, v, res in reversed(recs) if v == 'session_end'), None)
    mode = (end if end is not None else first or {}).get('checkpoint')
    out = lambda status, findings, reported=None: {'status': status, 'findings': findings, 'reported': reported or {}}  # noqa: E731
    if mode != CK_MODE:
        return out('not judged', ['the session is not in mode %s (checkpoint %s): its checkpoints are judged by its own '
                                  'records' % (CK_MODE, mode)])
    # The failures that need no G come first: FAIL beats UNKNOWN.
    definite = []
    ticks = sorted(((res.get('every'), v, res.get('reason')) for _, v, res in recs
                    if v in ('checkpoint_cycle', 'checkpoint_skipped') and isinstance(res.get('every'), int)),
                   key=lambda x: x[0])
    run, worst, prev = 0, (0, None), None
    for k, v, reason in ticks:
        if v == 'checkpoint_skipped' and reason == CK_CAP_REASON:
            run = run + 1 if prev is not None and k == prev + 1 and run else 1
            if run > worst[0]:
                worst = (run, k - run + 1)
        else:
            run = 0
        prev = k
    if worst[0] > CK_CAP_MAX_RUN:
        definite.append('checkpoint_skipped "%s" on %d consecutive ticks from tick %d (more than %d)'
                        % (CK_CAP_REASON, worst[0], worst[1], CK_CAP_MAX_RUN))
    if end is not None and end.get('stopped_by') != CK_PLANNED:
        definite.append('session_end stopped_by %r, not %r' % (end.get('stopped_by'), CK_PLANNED))
    unjudged = lambda why: out('FAIL', definite + ['the spans are not judged: %s' % why]) if definite \
        else out('UNKNOWN', [why])  # noqa: E731
    if end is None:
        return unjudged('the session declares checkpoints (mode %s) and the history has no session_end' % CK_MODE)

    def field(k):
        for src in (end, first or {}):
            v = src.get(k)
            if isinstance(v, int) and not isinstance(v, bool) and v > 0:
                return v
        return None
    bound, interval, plan = field('cycle_bound_seconds'), field('interval_seconds'), field('plan_seconds')
    source = {'seconds': bound, 'source': 'recorded'}
    if bound is None and supplied is not None:
        bound = supplied[0]
        source = {'seconds': bound, 'source': 'supplied', 'commit': supplied[1]}
    missing = [k for k, v in (('cycle_bound_seconds', bound), ('interval_seconds', interval), ('plan_seconds', plan)) if v is None]
    if missing:
        return unjudged('the session does not record %s (session_end or its first record), and no bound is supplied '
                        '(--session-cycle-bound with its runner commit): G, the allowed gap, is the session\'s own bound '
                        'and is never a number written into the checker' % ', '.join(missing))
    start = next((t for t, v, _ in recs if v == 'session_step'), None)
    if start is None:
        return unjudged('the session records no step: no start to judge its coverage from')
    plan_end = start + plan * S
    g = (bound + interval) * S
    oks = sorted(t for t, v, res in recs if v == 'checkpoint_cycle' and res.get('outcome') == 'ok' and start <= t <= plan_end)
    hrs = lambda ns: (ns - start) / S / H  # noqa: E731
    findings, spans = list(definite), []
    pts = [start] + oks + [plan_end]
    for a, b in zip(pts, pts[1:]):
        if b - a > g:
            spans.append((a, b))
    for a, b in spans[:MAX_LISTED]:
        findings.append('no ok checkpoint for %d s, from %.2f h to %.2f h of the plan, longer than G %d s (the cycle bound %d s '
                        'plus one interval %d s)' % ((b - a) // S, hrs(a), hrs(b), bound + interval, bound, interval))
    if len(spans) > MAX_LISTED:
        findings.append('and %d more span(s) longer than G' % (len(spans) - MAX_LISTED))
    hours = max(1, -(-plan // int(H)))
    per = [0] * hours
    for t in oks:
        per[min(int((t - start) // (S * int(H))), hours - 1)] += 1
    skips = {}
    for _, v, res in recs:
        if v == 'checkpoint_skipped':
            skips[str(res.get('reason'))] = skips.get(str(res.get('reason')), 0) + 1
    srt = sorted(per)
    median = srt[hours // 2] if hours % 2 else (srt[hours // 2 - 1] + srt[hours // 2]) / 2
    uncovered = sum(b - a for a, b in spans)
    reported = {'ok_per_hour': {'least': srt[0], 'median': median}, 'skips_by_reason': skips,
                'first_ok_h': round(hrs(oks[0]), 3) if oks else None, 'last_ok_h': round(hrs(oks[-1]), 3) if oks else None,
                'covered_share': max(0.0, min(1.0, (plan * S - uncovered) / (plan * S))), 'plan_h': plan / H,
                'g_seconds': bound + interval, 'cycle_bound': source}
    return out('FAIL' if findings else 'PASS', findings, reported)


def judge(history, checks, checkers, window_s, gap_limit_s, untyped_share, start_rcs=(), teardown_rcs=(),
          expectations=None, sampler_streams=None, session_volume=None, rg_short=False, product=None,
          require_daemon_leaf=False, ck_cycle_bound=None, load_volume=None, load_rate=None):
    if load_volume and load_volume == session_volume:
        raise ValueError('the load volume %s is the session\'s volume' % load_volume)
    reasons = []
    rd = read(history)
    conds = {'V1': judge_v1(rd, int(window_s), int(gap_limit_s), reasons,
                            None if sampler_streams is None else list(sampler_streams))}
    if rd.parse_error:
        for c in ('V2', 'V3', 'V5'):
            conds[c] = cond('not judged', findings=['the history cannot be read whole'])
    else:
        conds['V2'] = judge_v2(rd, expectations, reasons, session_volume, load_volume, load_rate, product)
        conds['V3'] = judge_v3(rd, reasons)
        conds['V5'] = judge_v5(rd, float(untyped_share), reasons)
    conds['V4'] = judge_v4(list(start_rcs), list(teardown_rcs), reasons, rd, require_daemon_leaf=require_daemon_leaf)
    for c, v in conds.items():
        v['class_if_not_met'] = CLASS_OF[c]
    names = [c for c in checkers if c]
    required = REQUIRED_CHECKERS
    if rg_short:
        if window_s >= RG_SHORT_MAX_WINDOW_S:
            raise ValueError('rg_short: the window (%g s) is long enough for RG to judge (%g s): RG stays deciding'
                             % (window_s, RG_SHORT_MAX_WINDOW_S))
        rg_names, rg_series, rg_span = rg_run_series(history, product)
        if rg_span >= RG_SHORT_MAX_WINDOW_S:
            raise ValueError('rg_short: the run\'s samples span %g s, long enough for RG to judge (%g s), whatever the '
                             'window given (%g s): RG stays deciding' % (rg_span, RG_SHORT_MAX_WINDOW_S, window_s))
        names = [c for c in names if c != 'RG']
        required = tuple(c for c in REQUIRED_CHECKERS if c != 'RG')
    short = [c for c in required if c not in names]
    checker_set = {'required': list(required), 'given': names, 'missing': short,
                   'not_required': dict(NOT_REQUIRED)}
    if rg_short:
        checker_set['reported_not_deciding'] = {'RG': RG_SHORT_LINE}
    if short:
        reasons.append('checkers: the list (%s) is not the soak\'s deciding set: it lacks %s, so the run would judge less '
                       'than the soak claims' % (','.join(names) or 'none', ', '.join(short)))
    table, fails, unknowns, findings = judge_checkers(checks, names, reasons)
    rg_row = None
    if rg_short:
        ok, why = judge_rg_short(checks, rg_names, rg_series)
        rg_row = {'line': RG_SHORT_LINE, 'accepted': ok, 'why': why, 'growth_evidence': False,
                  'max_window_seconds': RG_SHORT_MAX_WINDOW_S, 'recorded_extent_seconds': rg_span,
                  'series': sorted('%s %s' % k for k in rg_series)}
        if ok:
            table['RG'] = 'NOT_JUDGEABLE_1H'
            reasons.append(RG_SHORT_LINE)
        else:
            table['RG'] = 'FAIL'
            fails.append('RG')
            reasons.append('RG (the 1 h row): not the answer a 1 h run gives (UNKNOWN for the span alone): %s; the rehearsal '
                           'fails, soak 4 would meet the same' % '; '.join(why[:3]))
    if ck_cycle_bound is not None:
        secs, commit = ck_cycle_bound
        if not (isinstance(secs, int) and not isinstance(secs, bool) and secs > 0) or not re.fullmatch(r'[0-9a-f]{40}', str(commit)):
            raise ValueError('the supplied session cycle bound needs whole seconds above 0 and the full 40-hex runner commit it '
                             'was derived at (got %r, %r)' % (secs, commit))
    ck = cond('not judged', findings=['the history cannot be read whole'], reported={}) if rd.parse_error \
        else judge_ck(rd, ck_cycle_bound)
    if ck['status'] in ('PASS', 'FAIL') and 'covered_share' in ck['reported']:
        rep = ck['reported']
        cb = rep['cycle_bound']
        reasons.append('CK cycle bound %d s %s' % (cb['seconds'], 'recorded by the session' if cb['source'] == 'recorded'
                                                   else 'supplied, derived at runner commit %s' % cb['commit']))
        reasons.append('CK %s: session checkpoints covered %.0f%% of the %g h plan (ok per hour least %d, median %g; first ok '
                       '%s h, last %s h; skips %s)' % (ck['status'], 100 * rep['covered_share'], rep['plan_h'],
                                                       rep['ok_per_hour']['least'], rep['ok_per_hour']['median'],
                                                       rep['first_ok_h'], rep['last_ok_h'], rep['skips_by_reason'] or 'none'))
    if ck['status'] == 'FAIL':
        fails.append('CK')
        findings.extend('CK: %s' % x for x in ck['findings'])
    if ck['status'] == 'FAIL' and 'covered_share' not in ck['reported']:
        reasons.append('CK FAIL: %s' % '; '.join(ck['findings']))
    elif ck['status'] == 'UNKNOWN':
        unknowns.append('CK')
        reasons.append('CK UNKNOWN: %s' % '; '.join(ck['findings']))
    bad = lambda c: conds[c]['status'] in ('not met', 'not shown')  # noqa: E731
    v2 = conds['V2']
    v2_unverified = v2['status'] == 'not met' and v2.get('source') == 'no table'
    # A V2 row FAIL is an answer-class finding: with the checkers' FAILs
    # (below INVALID, above UNKNOWN); a V2 row UNKNOWN with their UNKNOWNs.
    if v2.get('row_fail_count'):
        fails.append('V2')
        findings.extend('V2: %s' % x for x in v2['row_fails'])
    if v2.get('row_unknowns'):
        unknowns.append('V2')
    safety = [c for c in fails if c in SAFETY_CHECKERS]
    invalid = ['%s %s' % (c, conds[c]['status']) for c in ('V3', 'V4') if bad(c)]
    if short:
        invalid.insert(0, 'the checker list not the deciding set')
    if v2['status'] == 'not met' and v2.get('source') in ('generator', 'table'):
        invalid.insert(0, 'V2 not met (%s)' % ('a generator defect' if v2['source'] == 'generator'
                                              else 'an env class in the table with no bound'))
    if safety:
        verdict = 'FAIL'
        if invalid:
            reasons.insert(0, 'FAIL: safety checker %s violated, not excused by the run\'s invalid conditions (%s; their reasons '
                              'below): rerun clean, and triage the violation as a product result'
                              % (', '.join(safety), ', '.join(invalid)))
        if v2_unverified:
            reasons.insert(0, 'FAIL (expectation source unverified): %s violated, and V2 is unverified: no expectation table is '
                              'read, so a violation that rests on a generated expectation cannot be told a product FAIL from '
                              'an INVALID generator' % ', '.join(fails))
    elif invalid:
        verdict = 'INVALID'
    elif fails:
        verdict = 'FAIL'
        if v2_unverified:
            reasons.insert(0, 'FAIL (expectation source unverified): %s violated, and V2 is unverified: no expectation table is '
                              'read, so a violation that rests on a generated expectation cannot be told a product FAIL from '
                              'an INVALID generator' % ', '.join(fails))
    elif v2_unverified:
        verdict = 'INVALID'
        reasons.insert(0, 'INVALID: V2 not met: a run is never PASS without its expectations from rule rows')
    elif bad('V1') or bad('V5') or conds['V2']['status'] == 'not judged' or unknowns:
        verdict = 'UNKNOWN'
    else:
        verdict = 'PASS'
    out = {'verdict': verdict, 'reasons': reasons, 'conditions': conds, 'checkers': table, 'checker_set': checker_set,
            'product_findings': findings,
            'inputs': {'history': history, 'checks': checks, 'checkers': list(checkers), 'window_seconds': window_s,
                       'gap_limit_seconds': gap_limit_s, 'untyped_share': untyped_share,
                       'start_rcs': list(start_rcs), 'teardown_rcs': list(teardown_rcs), 'expectations': expectations,
                       'sampler_streams': None if sampler_streams is None else list(sampler_streams),
                       'session_volume': session_volume, 'load_volume': load_volume, 'rg_short': bool(rg_short)}}
    out['checkpoint_coverage'] = ck
    if rg_row is not None:
        out['rg_short'] = rg_row
    return out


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
    p.add_argument('--expectations', help='the expectation table (packs/v3block/product/expectations.json); absent: V2 not met')
    p.add_argument('--sampler-streams', required=True,
                   help='the sampler streams the scenario declares, space separated: kind, or kind@N for slots 0..N-1')
    p.add_argument('--session-volume', required=True,
                   help='the session\'s declared volume: its product calls carry no expectation row')
    p.add_argument('--load-volume',
                   help='the steady load\'s declared volume (v3_capacity_load): its product calls carry no expectation row')
    p.add_argument('--load-rate', type=float,
                   help='the steady load\'s nominal operations a second (load_rate): V2 reports each hour\'s shed '
                        'operations and flags an hour below %d%% of nominal (reported, never deciding)' % int(LOAD_FLOOR * 100))
    p.add_argument('--product', help='the product directory RG and V2\'s declared fault windows read (history_check.py --product; '
                                     'its checks.json unknown_windows); default the runner\'s')
    p.add_argument('--rg-short', action='store_true',
                   help='the 1 h smoke row: RG reported, not deciding, and required to be UNKNOWN for the span alone '
                        '(refused on a window RG can judge)')
    p.add_argument('--require-daemon-leaf', action='store_true',
                   help="the run's runner makes a daemon leaf (the live soak): V4 requires its proof; without it a "
                        "history with neither record is judged as a runner's before the daemon leaf")
    p.add_argument('--session-cycle-bound', type=int,
                   help='for a history recorded before the session wrote cycle_bound_seconds: the session\'s cycle bound '
                        'in seconds, as derived at the run\'s own runner commit (needs --session-cycle-bound-commit)')
    p.add_argument('--session-cycle-bound-commit', help='the full runner commit the supplied cycle bound was derived at')
    p.add_argument('--json')
    a = p.parse_args(argv)
    if (a.session_cycle_bound is None) != (a.session_cycle_bound_commit is None):
        p.error('--session-cycle-bound and --session-cycle-bound-commit go together')
    try:
        v = judge(a.history, a.checks, [c.strip() for c in a.checkers.split(',')], a.window, a.gap_limit, a.untyped_share,
                  a.start_rc, a.teardown_rc, a.expectations, a.sampler_streams.split(), a.session_volume, rg_short=a.rg_short,
                  product=a.product, require_daemon_leaf=a.require_daemon_leaf, load_volume=a.load_volume, load_rate=a.load_rate,
                  ck_cycle_bound=None if a.session_cycle_bound is None else (a.session_cycle_bound, a.session_cycle_bound_commit))
    except ValueError as e:
        print('soak verdict: refused: %s' % e, file=sys.stderr)
        return 2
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
