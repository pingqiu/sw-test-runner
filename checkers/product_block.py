"""The block product's reading code for the history checkers.

history_check.py is generic: it loads this module by file, named in the
product directory's checks.json (reader.module), and calls only the names
below. Everything here reads what the block product shows: HEAD, its
snapshot names, the control plane's workspace answer, the volume's
directories and files, the tombstone a delete leaves, and the process names
of a kill. Numbers and names a page states live in checks.json, not here.

  bind(checks)                  receives checks.json once, at load
  observed_state(obs, parts, wall_fit=None, level=None)
                                an observation's comparable parts (level: the
                                cluster's format level then, format_levels)
  master_format_level(obs)      the cluster's format level the master answered
                                (sw-block cluster format-level), or None
  format_levels(recs)           seq -> (the cluster's format level at that record
                                or None, why) (checks.json format_level)
  wall_fit(observations)        a history's wall clock minus its own clock,
                                fitted from the leases' printed facts, for
                                observations without from_wall_ns (or None)
  holder_builds(recs)           {observation seq: the build its volume's holder
                                ran, or None} from the launch records
  cleaning_pass(before, after, sa, sb, diff, builds)
                                a baseline pair's change explained as a holder's
                                cleaning pass on a build with no maintenance
                                status (checks.json observation.cleaning_pass):
                                (line, None) or (None, why not)
  cleaning_note(vol, lines)     C5's note of one volume's pairs so explained
  releases(recs)                [(invoke seq, complete seq, source, target)] of
                                each delete that releases a restore target
                                from its source (checks.json release_on_delete)
  same_part(part, before, after, restart_wall_ns=None, released=0)
                                whether a later value shows the same state
                                (across a master restart at that wall time:
                                checks.json observation.across_master_restart);
                                None when it cannot be decided (undecided_why)
  undecided_why(part, before, after, restart_wall_ns=None)
                                why same_part could not decide a pair
  expiry_rule(part, before, after, restart_wall_ns=None)
                                which across_master_restart rule compared a
                                pair's expiry, or None
  compared_note(counts)         C5's note of the pairs each rule compared
  bind_product_dir(dir)         reads the description's actions.json (the verbs and record args)
  followup_calls(followup)      the invocations a store pause's follow-up makes: [(verb, volume, {arg: value})]
  VERIFY_VERBS                  the observations that hold a store verify's answer
  verify_result(obs)            (clean | findings | unknown, why) of one, decoded as its typed result
  WRITE_PAUSE_BUDGET_NS, WRITE_PAUSE_RULE
                                W, the write-pause budget of one cut's barrier less its in-pause sync, and the rule it cites
  WRITE_PAUSE_VERBS             the operations whose ok answer carries the barrier's pause
  GUEST_LOAD_VERBS              the guest I/O operations (a cut under one is under load)
  WRITE_PAUSE_FIELDS            a cut's measurements read: pause, sync (in the pause), ops (per-candidate, in the pause)
  answer_pause(comp)            {pause, sync, ops} (each with its why) of such an ok answer's stats
  observed_cut(obs)             (process, cut_seq, {pause, sync, ops}) of the last cut an observation shows (cut_seq 0: none yet), or None
  GO_TEST_VERB, GO_TEST_RUN_VERB
                                the observations of named product tests run K times
                                (packs/v3block gotest.go): the step's summary, one run
  GO_TEST_OUTCOMES, GO_TEST_PASS
                                a run's outcomes, and the one that is a pass
  go_test_tests(obs)            ([{test, asked, runs, listed, problems}], why) of a summary
  go_test_run_of(obs)           (group, test, asked, run) of a run record, or None
  go_test_error(run)            a run's first error line, or why it has none
  observation_findings(obs)     what one observation contradicts in itself
                                (a lease printed expired while still valid)
  show_part(state, part)        one part, short, for a finding
  PLACED_BY_STATUS              verbs of an unknown placed by an observation
  NEEDS_BASELINE                of those, the verbs placed against the one before too
  NOTED                         of those, the verbs whose placement C6 names in a note
  PLACED_RIGHT_AFTER            of those, the verbs placed by the observations right around them
  effect_state(part, to, after)   whether a part shows a refused_effect's state: (mismatches, cannot)
  place_by_status(inv, obs, base)   C6's per-verb placement rules
  placement_duplicates(inv, obs)    why an observation lists an operation's own name twice, or ''
  after_delete_findings(vol, obs)   C7: the tombstone shape after an ok delete
  recreate_finding(vol, comp)       C7: a create of a deleted name must be refused
  process_of(inv)               the process a kill or restart names
  kill_scope(inv)               the volumes a kill reaches on the data path
  holder_identity(healthy_obs)  {volume: (pid, start)} of each holder, from a healthy record
  observed_gen, observed_position, observed_epoch, observed_holder, observed_root(obs)
                                HEAD's generation, Position, epoch, holder and Current an observation shows
  attach_writes(obs, attach, census)
                                the HEAD writes an observed holder counted under its attach causes
  not_serving(healthy_obs)      the volumes a healthy record shows not serving, or None
  LIFECYCLE                     verb -> the intended state (held, not_held) its ok answer sets
  NEEDS_SETTLED                 of those, the verbs whose unknown a settled record resolves
  intended_states(recs, seq)    {volume: held | not_held | unsettled} before a record
  third_state(healthy_obs)      [(volume, why)] of volumes in neither consistent state
  settled(obs)                  (volume, state, evidence) of a settled record, else None
  UPGRADE_CLI, UPGRADE_HOLDER   UP: the binaries whose build answers an observation, and a holder start
  UPGRADE_COMMIT_VERBS          UP: the operations that write HEAD (a rise of its version lies at one)
  record_version(obs)           UP: HEAD's format version an observation read, or None
  UPGRADE_RECORD, UPGRADE_VERSION_FIELD
                                UP: the versioned record's name and its version's result field, for findings
  newer_version_refusal(obs)    UP: N when the show answered the typed newer-version refusal, else None
  FINAL_START_STATUSES          UP: the holder's exit statuses its unit never restarts
  attach_level(obs)             UP: (level, behind) the observed holder's layer attached at, or None
  assigned_level(obs)           UP: the format level of the observed holder's latest assignment, or None
  FINALIZE_VERB, RETIRE_VERB    UP: the format gate's operator operations
  GATE_CELLS                    UP: the upgrade cells of the format gate's rows (run_header upgrade_cell)
  typed_reason(comp)            UP: the product's typed reason an answer carried (result typed_reason), or None
  finalize_refused_hosts(comp)  UP: the hosts a finalize's typed hosts refusal names, or None
  BINARY_TOO_OLD, FORMAT_HOSTS_TOO_OLD
  FRESHNESS_WINDOW_NS           UP: how long a read-level report stays fresh after its last heartbeat
                                UP: the format gate's typed reasons (a move or placement; the finalize)
  upgrade_pass(obs)             UP: the state of the observed holder's upgrade compare pass, or None
  upgrade_pass_held(comp)       UP: whether a commit's answer is the pass's typed hold (in_progress)
  UPGRADE_PASS_RUNNING, UPGRADE_PASS_NONE, UPGRADE_PASS_SEEDED, UPGRADE_PASS_COMPARED,
  UPGRADE_PASS_ENDED, UPGRADE_PASS_FAILED
                                UP: the pass's states (none at level 0; seeded or compared at level 1)
"""
import json
import os
import re
import statistics

TOMBSTONE = {'HEAD', 'VOLUME'}   # a deleted volume's directory keeps exactly these
LIVE = {'HEAD', 'VOLUME'}        # a live volume's directory holds at least these
# `ops chunk show` answers the typed code volume_not_found (exit 1) both for
# a name the master has no record of (the resolve's NotFound,
# cmd/sw-block/chunk_b.go:143-146) and for an absent HEAD of a name it knows
# (chunk_b.go:361, layout.ErrHeadAbsent). Only the code is read, never a
# message: where the two cases would place an operation differently and
# nothing else recorded tells them apart, it is not placed.
NOT_FOUND = 'volume_not_found'


_restore_refusal_code = None
# The (verb, code) pairs whose unknown answer the product description places
# by the first observation of the volume after it (outcomes.json rows with
# "placement": "first_observation"): each row's cite shows the operation can
# take no effect after it answered.
_first_observation = set()
# (verb, code, phrase) of the rows that declare an answer not sent
# (placement "not_sent", narrowed by message_contains): resolved "did not".
_not_sent = []


def replay_refusals(recs):
    """Completions the runner recorded refused that the checkers read as
    unknown (the architect's ruling on #201): a restore refused with the
    foreign-source code (outcomes.json, restore_source_not_own: the product's
    typed answer, recorded as the result's code) whose target an EARLIER restore
    attempt in the history left possibly recorded, that attempt answered
    unknown (Unavailable among them) or never completed. Product #710
    removes the target's record before it answers that code, so on a replay
    the refusal removes the earlier attempt's record: it changed something,
    and "a refusal changes nothing" does not hold. Both are then placed by
    the observation (place_by_status: no record at the master and no
    directory is did not take effect). A first such refusal of a target, with
    no earlier attempt of it, stays refused. Returns {complete seq: why}."""
    if not _restore_refusal_code:
        return {}
    out, pending = {}, {}   # pending: target -> seq of an earlier restore attempt answered unknown or never completed
    comp = {r['of']: r for r in recs if r['kind'] == 'complete'}
    for r in recs:
        if r['kind'] != 'invoke' or r.get('verb') != 'restore':
            continue
        vol, c = r.get('volume'), comp.get(r['seq'])
        code = (c.get('result') or {}).get('code') if c else None
        if c is not None and c['outcome'] == 'refused' and code == _restore_refusal_code and vol in pending:
            out[c['seq']] = ('a replay of restore %s: the earlier attempt seq %d answered unknown or never completed, and the '
                             'refusal removes its target record (product #710): not a refusal that changed nothing' % (vol, pending[vol]))
        if c is None or c['outcome'] == 'unknown':
            pending[vol] = r['seq']
    return out


# The HEAD writes a holder makes in the background, by its own decision and
# never at a master's or an operator's request: its cleaning session's begin
# and end, and the retirement of a snapshot its retention schedule expired.
# Census causes (product #713/#732), read at product main 77bc0fd2:
# core/frontend/chunkstore/layout/head_cause.go:33-37 (CauseCleanBegin
# "clean-begin", CauseCleanEnd "clean-end": the holder's cleaning session;
# CauseSnapshotRetire "snapshot-retire": retention retires an expired
# snapshot), the rows of core/frontend/chunkstore/layout/head-write-census.json;
# written at clean.go:55, layout_remote.go:832, snapshots.go:136.
# "snapshot-delete" (head_cause.go:38-39) is an operator's and is not one.
BACKGROUND_HEAD_CAUSES = ('clean-begin', 'clean-end', 'snapshot-retire')
RETIRE_CAUSE = 'snapshot-retire'
# The retention class retention retires (core/frontend/chunkstore/layout/head.go:54-58
# ClassScheduled "scheduled"; SnapshotMeta.Class at :84; retain/retain.go:107-124
# plans the scheduled class by its own schedule). The observation records it as
# head_diag.snapshots[name].Meta.Class (ops chunk show prints layout.Head with
# its Go field names; the declared observe keeps head.Snapshots whole).
SCHEDULED_CLASS = 'scheduled'


def head_gen_step(hb, ha):
    """d > 0 when two head values (_head's ('head', gen, epoch, holder,
    state)) differ in the generation alone and it grew; else None."""
    if not (isinstance(hb, (list, tuple)) and isinstance(ha, (list, tuple)) and len(hb) == 5 == len(ha)
            and hb[0] == 'head' == ha[0] and tuple(hb[2:]) == tuple(ha[2:])):
        return None
    d = ha[1] - hb[1]
    return d if d > 0 else None


# A snapshot operation's receipt, at the v1.1.1 release candidate
# (seaweed-block 98849ed7). A snapshot create with a request id
# (core/host/volume/chunk_control.go:937) and a snapshot delete (the holder's
# route, chunk_control.go:1150, under a fresh id per request,
# newHolderDeleteID :1196-1203; the store's, cmd/sw-block/
# catalog_snapshot_operation.go:101, under an id made once per invocation,
# cmd/sw-block/chunk_b.go:263) are admitted before their work. Admission of a
# NEW operation id allocates one index slot and writes one receipt op-<16 hex>
# of the sequence the index's next names (core/frontend/chunkstore/
# snapshot_operation.go:245-261; the name, snapshot_operation_index.go:68),
# under the volume's operations/<volume id>-0000000000000001/ (:64-66,
# relative to the volume's directory, where HEAD is). A volume that never had
# one has no INDEX: the first admission starts at sequence 1 (:99-120) and
# creates the INDEX with its slot (:166-212). "refused" is a terminal state
# the receipt keeps (snapshot_operation.go:111-114), so a retry with the same
# id finds its slot and replays the answer without a new entry (:177-197).
# Refusals before admission write nothing: an invalid intent (:161-168), an
# invalid name or a resolver error (snapshot_delete_operation.go:31-33, :52-55), a
# deleting or deleted volume (snapshot_operation_index.go:95-97),
# operation_capacity (snapshot_operation.go:239). At 4096 slots
# (snapshot_operation_index.go:19) an admission retires the oldest terminal
# slot in the same index update and deletes its receipt (snapshot_operation.go:
# 211-219, :255-258). A kill inside an admission can leave a slot without its
# receipt (a same-id retry then creates it) or one orphan receipt a later repair
# sweeps (snapshot_operation_index.go:271-304).
SNAPSHOT_OPERATION_VERBS = ('snapshot', 'snapshot_delete')
# the directory is the volume id in full, 32 lowercase hex (layout.VolumeID is 16 bytes, String is hex,
# layout/volume.go:24, :35), then -0000000000000001 (snapshot_operation_index.go:64-66); anything else is no
# receipt of the volume (its change is judged by the old rule)
OPERATION_RECORD = re.compile(r'operations/([0-9a-f]{32})-0000000000000001/(op-([0-9a-f]{16})|INDEX)')
OPERATION_SLOTS = 4096
# The refused answers (outcomes.json refused rows of the two verbs) by where
# they come: ADMITTED after the admission wrote the receipt, BEFORE it (none).
# layout_refused is both (chunk_control.go:422-423: ErrHasDependents after
# admission; ErrVolumeDeleting before it, read from HEAD's state, and
# ErrIdentity before it): it counts as admitted only with HEAD live before it.
# A refused code in neither is not known: an added receipt beside it is
# UNKNOWN, never a pass. layout_refused is four product errors
# (chunk_control.go:422-423: ErrHasDependents, ErrVolumeDeleting, ErrDetached,
# ErrIdentity): only the dependents one ("layout: a snapshot has dependents",
# core/frontend/chunkstore/layout/delete.go:25) comes after admission, so it
# counts as admitted only when the answer's message names it. not_found on a
# live HEAD is admitted: a name absent at admission is admitted with target
# generation 0 and refused not_found after it (snapshot_delete_operation.go:
# 33-41, :46-60; snapshot_operation.go:85-91); with no HEAD (ErrHeadAbsent,
# layout/head.go:573) it comes before admission.
ADMITTED_REFUSALS = {'snapshot': ('snapshot_limit',),   # chunk_control.go:984-990, after CreateSnapshotOperation (:937)
                     'snapshot_delete': ('layout_refused', 'snapshot_has_dependents', 'not_found')}   # after AdmitSnapshotDeleteOperation
DEPENDENTS_MESSAGE = 'a snapshot has dependents'
# before admission: a bad request, an invalid name, label or class (chunk_control.go:902-910, before :937;
# snapshot_delete_operation.go:31-33), a deleting volume (snapshot_operation_index.go:95-97), no capacity
# (snapshot_operation.go:239). A resolver error (snapshot_delete_operation.go:52-55) is a read error, no refusal.
BEFORE_ADMISSION = ('bad_request', 'volume_deleting', 'operation_capacity', 'invalid_name', 'invalid_label', 'invalid_class')
NOT_LIVE = ('deleting', 'deleted', 'purging')


def _operation_id(recs, inv):
    """The operation id an invocation is admitted under, as far as the history
    shows it: its record's request (args.request). A snapshot always carries
    one (v3_op_snapshot's --request-id <volume>-<name>). The runner's
    snapshot_delete (v3_op_snapshot_delete) carries none: through the holder
    (curl POST /chunk/snapshot/delete) the holder makes a fresh id per request
    (chunk_control.go:1150, :1196-1203); through the store (sw-block ops chunk
    snapshot-delete without --request-id) the CLI makes one per invocation
    (cmd/sw-block/chunk_b.go:263). A record that names a request (a delete
    sent with --request-id, which reuses it) is read as that id."""
    return (inv.get('args') or {}).get('request')


def _admission(recs, inv, comp, head_before):
    """How a refused snapshot operation stands to its admission: ('new',
    why) it admitted a new id; ('none', why) it wrote nothing (a retry of an
    id an earlier invocation was admitted under, or a refusal before
    admission); ('unknown', why)."""
    verb, code = inv.get('verb'), (comp.get('result') or {}).get('code')
    detail = str((comp.get('result') or {}).get('detail') or '')
    oid = _operation_id(recs, inv)
    if oid is not None:
        comps = {r.get('of'): r for r in recs if r['kind'] == 'complete'}
        earlier = [r for r in recs if r['kind'] == 'invoke' and r['seq'] < inv['seq'] and r.get('verb') == verb
                   and r.get('volume') == inv.get('volume') and (r.get('args') or {}).get('request') == oid]
        for e in earlier:
            c = comps.get(e['seq'])
            # admitted under the id: it answered ok, or it was refused after admission (or itself a retry of an admitted one)
            if c is not None and (c.get('outcome') == 'ok' or (c.get('outcome') == 'refused' and _admission(recs, e, c, head_before)[0] in ('new', 'retry'))):
                return 'retry', 'a retry of operation id %r admitted at seq %d: its slot exists, nothing is added' % (oid, e['seq'])
        if earlier:
            return 'unknown', 'operation id %r invoked before (seq %s) but not shown admitted: this may be its first admission' % (
                oid, ', '.join(str(e['seq']) for e in earlier))
    if code in BEFORE_ADMISSION:
        return 'none', 'refused %s before admission' % code
    live = isinstance(head_before, dict)
    state = head_before.get('state') if live else None
    if verb == 'snapshot_delete' and code == 'layout_refused':
        if state in NOT_LIVE:
            return 'none', 'refused layout_refused with HEAD %s: before admission' % state
        if not live:
            return 'unknown', 'refused layout_refused with no HEAD read before it'
        if DEPENDENTS_MESSAGE not in detail:
            return 'unknown', 'refused layout_refused (%r) not naming dependents: whether it was admitted is not known' % detail[:80]
    if verb == 'snapshot_delete' and code == 'not_found' and not live:
        return 'none', 'refused not_found with no HEAD read before it: before admission'
    if code in ADMITTED_REFUSALS.get(verb, ()):
        return 'new', 'refused %s after admitting a new operation id' % code
    return 'unknown', 'refused %r: whether it was admitted is not known' % code


def explain_refusal_records(recs, inv, comp, before, after, sa, sb, diff):
    """C5's hook for a refused snapshot or snapshot_delete whose only changed
    part is the file listing, every change under an operations/ directory
    (else the diff is returned as it was and judged as before).

    Ownership first: every credited INDEX or receipt path must lie in ONE
    full directory id, the volume's: the id of the directory already holding
    the volume's receipts or INDEX in the earlier listing (its prefix the
    volume directory's 8 hex, layout.VolumeDir, layout/volume.go:59-61), or,
    when the volume has none yet, the single new directory, and only if no
    other directory with that prefix is listed. A changed path under another
    full id is a violation; two directories with the volume's prefix before,
    or no directory listing, leave the owner not established (UNKNOWN).

    Then the refused snapshot operations of the volume between the two
    observations (_admission) say what the listing may show: each that
    admitted a new id adds exactly one receipt, the sequences following the
    highest receipt the owner held before (the INDEX only with the first,
    sequence 1, of a volume that had none); none other is added; nothing is
    removed. A count that fits is no proof of whose receipts they are, so
    before a fit is credited, any admission that could own an added or
    removed receipt makes the listing NOT explained (UNKNOWN): a refusal
    whose admission is not known; a snapshot operation of the volume whose
    answer is neither refused nor ok (its admission may still write); a
    refusal invoked before the earlier observation. Then: receipts added
    where no refusal between them admitted a new id (a torn admission a
    retry completed), a volume at OPERATION_SLOTS receipts (the oldest
    terminal slot retires, the listing cannot show which), or a mismatch
    after a kill of a process (a torn admission) are UNKNOWN; a fit is
    explained; any other mismatch is a violation. Returns (diff, explained,
    not explained, violations); the listing leaves the diff when judged."""
    if comp.get('outcome') != 'refused' or inv.get('verb') not in SNAPSHOT_OPERATION_VERBS or list(diff) != ['files']:
        return diff, [], [], []
    fb, fa, dirs = sa.get('files'), sb.get('files'), sa.get('dirs')
    if not isinstance(fb, (list, tuple)) or not isinstance(fa, (list, tuple)):
        return diff, [], [], []
    added, removed = sorted(set(fa) - set(fb)), sorted(set(fb) - set(fa))
    if not all(OPERATION_RECORD.fullmatch(x) for x in added + removed):
        return diff, [], [], []   # a change outside the operation records: judged as before
    vol = inv.get('volume') or ''
    span = 'observations seq %d, %d' % (before['seq'], after['seq'])
    changed = 'operation records +%s -%s (%s)' % (', '.join(added) or 'none', ', '.join(removed) or 'none', span)

    def dir_id(path):
        m = OPERATION_RECORD.fullmatch(path)
        return m.group(1) if m else None

    # ownership: one full directory id
    if not isinstance(dirs, (list, tuple)):
        return [], [], ['NOT explained: %s: no directory listing, the volume\'s operation directory cannot be established' % changed], []
    own = [d[len(vol) + 1:] for d in dirs if isinstance(d, str) and d.startswith(vol + '-')]
    if not own:
        return [], [], ['NOT explained: %s: no directory of %s listed (%s), the volume\'s operation directory cannot be established'
                        % (changed, vol, ', '.join(map(str, dirs)) or 'none')], []
    ours = lambda i: i is not None and any(i.startswith(p) for p in own)
    before_ids = sorted({dir_id(x) for x in fb if ours(dir_id(x))})
    changed_ids = sorted({dir_id(x) for x in added + removed})
    if len(before_ids) > 1:
        return [], [], ['NOT explained: %s: %d operation directories with the volume\'s prefix listed before (%s): ownership not established'
                        % (changed, len(before_ids), ', '.join(before_ids))], []
    if before_ids:
        owner = before_ids[0]
    elif len(changed_ids) == 1 and ours(changed_ids[0]):
        owner = changed_ids[0]
    else:
        owner = None
    stray = [i for i in changed_ids if i != owner]
    if owner is None or stray:
        return [], [], [], ['a VIOLATION: %s: a changed path under another full id (%s) than the volume\'s operation directory (%s)'
                            % (changed, ', '.join(stray or changed_ids), owner or 'none established')]

    def receipts(files):
        return sorted(int(m.group(3), 16) for m in map(OPERATION_RECORD.fullmatch, files) if m and m.group(3) and m.group(1) == owner)

    def has_index(files):
        return any(m and m.group(2) == 'INDEX' and m.group(1) == owner for m in map(OPERATION_RECORD.fullmatch, files))

    inv_of = {r['seq']: r for r in recs if r['kind'] == 'invoke'}
    comps = {r.get('of'): r for r in recs if r['kind'] == 'complete'}
    head_before = ((before.get('result') or {}).get('head'))
    between = [(inv_of[r['of']], r) for r in recs if r['kind'] == 'complete' and r.get('outcome') == 'refused' and r.get('volume') == vol
               and r.get('verb') in SNAPSHOT_OPERATION_VERBS and before['seq'] < r['seq'] < after['seq'] and r.get('of') in inv_of]
    kinds = [(i, _admission(recs, i, c, head_before)) for i, c in between]
    new = [i for i, (k, _) in kinds if k == 'new']
    rb, add_r, rem_r = receipts(fb), receipts(added), receipts(removed)
    k = len(new)
    hi = rb[-1] if rb else 0
    want_added = list(range(hi + 1, hi + k + 1))
    retire = max(0, len(rb) + k - OPERATION_SLOTS)
    index_ok = has_index(added) == (k > 0 and not rb and not has_index(fb))
    fits = add_r == want_added and not rem_r and not has_index(removed) and index_ok
    line = '%s; %d refused snapshot operation(s) between: %s' % (
        changed, len(kinds), '; '.join('seq %d %s' % (i['seq'], why) for i, (_, why) in kinds) or 'none')
    want = 'want +%s%s' % (', '.join('op-%016x' % n for n in want_added) or 'none', ' and the INDEX' if k > 0 and not rb and not has_index(fb) else '')
    moved = bool(add_r or rem_r)

    # admissions that could own a changed receipt, before any fit is credited
    owners = ['seq %d %s %s' % (i['seq'], i['verb'], why) for i, (kd, why) in kinds if kd == 'unknown']
    lost = [r['seq'] for r in recs if r['kind'] == 'invoke' and r.get('verb') in SNAPSHOT_OPERATION_VERBS and r.get('volume') == vol
            and r['seq'] < after['seq'] and r['seq'] != inv['seq'] and (comps.get(r['seq']) or {}).get('outcome') not in ('refused', 'ok')]
    early = [i['seq'] for i, _ in between if i['seq'] < before['seq']]
    if moved and (owners or lost or early):
        why = []
        if owners:
            why.append('admission not known: %s' % '; '.join(owners))
        if lost:
            why.append('the snapshot operation(s) at seq %s answered neither refused nor ok and may write a receipt after their admission'
                       % ', '.join(map(str, lost)))
        if early:
            why.append('the refusal(s) at seq %s were invoked before the earlier observation, so a receipt of theirs may be listed there'
                       % ', '.join(map(str, early)))
        return [], [], ['NOT explained: %s, %s: %s; nothing binds a changed receipt to this refusal' % (line, want, '; '.join(why))], []
    if k == 0 and add_r and not rem_r and not has_index(removed):
        # Receipts added where no refused request between the observations
        # admitted a new id (a same-id retry, a refusal before admission): a
        # kill inside an earlier admission can leave a slot without its
        # receipt, which a same-id retry creates (snapshot_operation.go:177-197;
        # an orphan a later repair sweeps, snapshot_operation_index.go:271-304).
        # Never a pass; a removal beside it stays a violation.
        return [], [], ['NOT explained: %s: no refused request between them admitted a new operation id; a kill inside an earlier admission '
                         'can leave a slot without its receipt, which a retry of the same id creates' % line], []
    if retire:
        # at capacity the product retires the oldest TERMINAL slot (a stalled one never retires,
        # snapshot_operation.go:211-219), which the listing cannot show
        return [], [], ['NOT explained: %s: %d receipts before and %d admission(s): at %d slots the product retires the oldest terminal slot, '
                        'which the file listing cannot tell from a pending one' % (line, len(rb), k, OPERATION_SLOTS)], []
    if fits:
        return [], ['explained: ' + line + ': exactly the receipt(s) of the new operation id(s), the product keeps a refused operation\'s receipt for replay'], [], []
    # a kill of a process before the later observation: an admission it tore leaves a slot without its
    # receipt (the next sequence skips it) or an orphan receipt, anywhere earlier in the volume's history
    kills = [r['seq'] for r in recs if r['kind'] == 'invoke' and r.get('verb') == 'kill' and r['seq'] < after['seq']]
    if kills and moved:
        return [], [], ['NOT explained: %s, %s: a kill of a process at seq %s may have torn an admission (a slot without its receipt, or an orphan receipt a later repair sweeps)'
                        % (line, want, ', '.join(map(str, kills)))], []
    return [], [], [], ['a VIOLATION: %s, %s' % (line, want)]


def explain_background(before, after, sa, sb, diff, effect_part, alone):
    """C5's hook, rule (b) (the architect's rulings on #201): a HEAD that
    changed in its generation alone (epoch, holder and state equal), with
    or without snapshots removed, is judged by the holder's HEAD-write
    counters (account_head_writes). alone: no other operation on the volume
    between the two observations. Returns (diff without the judged parts,
    explained, not explained, violations), one line each."""
    d = head_gen_step(sa.get('head'), sb.get('head')) if 'head' in diff and effect_part != 'head' else None
    if d is None:
        return diff, [], [], []   # no generation-only change: the parts are compared as before
    removed = ()
    if 'snapshots' in diff:
        nb, na = sa.get('snapshots'), sb.get('snapshots')
        if effect_part == 'snapshots' or not (isinstance(nb, (list, tuple)) and isinstance(na, (list, tuple))) or set(na) - set(nb):
            return diff, [], [], []   # a snapshot added (or no names to compare): compared as before
        removed = sorted(set(nb) - set(na))
    rest = [p for p in diff if p not in ('head', 'snapshots')]
    line = 'HEAD generation +%d%s ' % (d, (', snapshot(s) %s removed,' % ', '.join(removed)) if removed else '')
    if removed:
        classes = snapshot_classes(before)
        if classes is None:
            return rest, [], [line + 'NOT explained: the observation seq %d records no snapshot classes' % before['seq']], []
        # A removed name with no class recorded (absent from head_diag, or no
        # string Class) is missing evidence: not judged. Class "" is a known
        # class (the product allows it), not scheduled.
        unrecorded = [n for n in removed if not isinstance(classes.get(n), str)]
        if unrecorded:
            return rest, [], [line + 'NOT explained: the observation seq %d records no class of %s' % (before['seq'], ', '.join(unrecorded))], []
        operator = [n for n in removed if classes.get(n) != SCHEDULED_CLASS]
        if operator:
            which = ', '.join('%s class %r' % (n, classes.get(n)) for n in operator)
            policy = retention_policy(before, after)
            if policy == 'set':
                return rest, [], [line + 'NOT explained: retention policy set: removal of a %s snapshot not judged (%s; a RETENTION entry in the volume\'s files)'
                                  % ('/'.join(sorted({repr(classes.get(n)) for n in operator})), which)], []
            if policy is None:
                return rest, [], [line + 'NOT explained: whether a retention policy is set is not observable (no file listing in both observations): removal of %s not judged' % which], []
            return rest, [], [], [line + 'a VIOLATION: removed snapshot(s) not of the scheduled class (%s); with no RETENTION entry the default policy keeps the newest %d unpinned snapshots of a HEAD that holds at most %d, so retention removes only scheduled ones'
                                  % (which, DEFAULT_KEEP_NEWEST, MAX_SNAPSHOTS)]
    kind, why = account_head_writes(before, after, d, len(removed), alone)
    out = {'explained': ([], [], []), 'unknown': ([], [], []), 'violation': ([], [], [])}
    out[kind][('explained', 'unknown', 'violation').index(kind)].append(
        line + {'explained': 'explained', 'unknown': 'NOT explained', 'violation': 'a VIOLATION'}[kind] + ': ' + why)
    return (rest,) + out[kind]


# Retention's policy is the volume's RETENTION entry beside VOLUME
# (core/frontend/chunkstore/retain_b.go:16-19 at product main 77bc0fd2; read
# at :23-26, absent is the default policy), written only by the operator's
# `ops chunk retain --set-policy` (cmd/sw-block/chunk_b.go:389-393; SetRetention,
# retain_b.go:71-87, the only caller of WriteRetention). The holder's
# maintenance runs retention every pass with whatever policy is there
# (cmd/blockvolume/chunk_maintenance.go:37). The default (retain/retain.go:
# DefaultKeepNewest 10, DefaultPolicy) keeps the newest 10 unpinned
# non-scheduled snapshots, and a HEAD holds at most 10 (layout/head.go:25
# MaxSnapshots): so with no RETENTION entry, retention never removes a snapshot
# of another class; with one, it may. The observation's file listing records
# the entry (result.files).
RETENTION_ENTRY = 'RETENTION'
DEFAULT_KEEP_NEWEST, MAX_SNAPSHOTS = 10, 10


def retention_policy(before, after):
    """'set' when either observation's file listing holds the volume's
    RETENTION entry, 'unset' when both listings are recorded without it, None
    when a listing is missing (not observable)."""
    lists = [(o.get('result') or {}).get('files') for o in (before, after)]
    if any(isinstance(f, list) and RETENTION_ENTRY in f for f in lists):
        return 'set'
    if all(isinstance(f, list) for f in lists):
        return 'unset'
    return None


def snapshot_classes(obs):
    """{name: class} of the snapshots HEAD held at an observation (its
    head_diag.snapshots, Meta.Class), or None when it records none."""
    snaps = ((obs.get('result') or {}).get('head_diag') or {}).get('snapshots')
    if not isinstance(snaps, dict):
        return None
    return {n: (((s if isinstance(s, dict) else {}).get('Meta') or {}).get('Class')) for n, s in snaps.items()}


def account_head_writes(before, after, d, retired, alone):
    """Rule (b)'s accounting of a HEAD generation change of d (retired: the
    scheduled snapshots it removed) by the holder's counters, the
    observation's holder field (/status/durable HeadWrites and
    UnknownOutcome, ProcessID). Returns (kind, why). Since review round 4 it
    never returns 'explained': the counters are a necessary condition only
    (the holder applies a HEAD write before it counts it), so where the
    same process's acknowledged counters moved by at least d, only in
    BACKGROUND_HEAD_CAUSES, snapshot-retire by at least `retired`,
    unknown_outcome unmoved, it answers 'unknown' with
    consistent_not_bound's line (the NOT_BOUND phrase), never a credit:
      'violation'  counters present and valid (non-negative integers), the
                   same process, unknown_outcome unmoved, only background
                   causes moved (checked before the total), no other
                   operation on the volume between the observations (alone),
                   and fewer counted writes than d (or
                   fewer retirements than removals): another writer wrote
                   HEAD, and the refused operation is the only candidate;
      'unknown'    counters absent or not non-negative integers (a fraction,
                   a string, a bool, null, a negative), another or no process
                   identity, an
                   unknown-outcome count moved, a counter that went down,
                   another cause, a total greater than d, or fewer counted
                   with another operation between. A total greater than d
                   can come from the read order (the counters are read after
                   HEAD in the observation, so a background write between the
                   two reads is counted and not seen): it errs toward saying
                   less, never toward a pass or a violation.
    An 'explained' needs the observation after to carry a typed, stable
    bracket too (after_raced): its read before HEAD present, typed and equal
    to its read after it, and no maintenance pass in its reading; otherwise
    'unknown'. A history recorded before runner d308ec8 has no such read and
    reads 'unknown' where it read 'explained': the conservative direction,
    by design (no waiver for older histories, none rewritten).
    A violation also needs the observation before not to have raced its own
    HEAD read (before_raced): its counters read before HEAD (holder_pre)
    equal to those read after it, so the count from either read is the
    same, and no maintenance pass in its reading; otherwise 'unknown'. (The
    count runs from its read after HEAD, so a write between its HEAD read and
    that read is never counted as one HEAD shows: 'explained' never says more
    than happened.)"""
    span = 'observations seq %d, %d' % (before['seq'], after['seq'])
    hb, ha = (before.get('result') or {}).get('holder'), (after.get('result') or {}).get('holder')
    if not isinstance(hb, dict) or not isinstance(ha, dict):
        return 'unknown', 'the holder\'s HEAD-write counters are not recorded in both %s' % span
    pb, pa = hb.get('process_id'), ha.get('process_id')
    if not pb or not pa:
        return 'unknown', 'the holder\'s process identity is not recorded in both %s' % span
    if pb != pa:
        return 'unknown', 'another holder process (%s, then %s) in %s: its counters restarted' % (pb, pa, span)
    moved = {}
    for key in ('head_writes', 'unknown_outcome'):
        cb, ca = hb.get(key), ha.get(key)
        if not isinstance(cb, dict) or not isinstance(ca, dict):
            return 'unknown', 'the holder\'s %s counters are missing in %s' % (key, span)
        for side, cs in (('before', cb), ('after', ca)):
            bad = sorted(c for c, n in cs.items() if isinstance(n, bool) or not isinstance(n, int) or n < 0)
            if bad:
                return 'unknown', 'the holder\'s %s counters %s are not non-negative integers in the observation %s (seq %d) in %s' % (
                    key, ', '.join('%s=%r' % (c, cs[c]) for c in bad), side, before['seq'] if side == 'before' else after['seq'], span)
        for c in sorted(set(cb) | set(ca)):
            n = ca.get(c, 0) - cb.get(c, 0)
            if n:
                moved[(key, c)] = n
    if any(n < 0 for n in moved.values()):
        return 'unknown', 'a counter went down in %s: %s' % (span, moved)
    unknown = sorted(c for k, c in moved if k == 'unknown_outcome')
    if unknown:
        return 'unknown', 'unknown-outcome HEAD writes moved (%s) in %s: whether they persisted is not known' % (', '.join(unknown), span)
    writes = {c: n for (k, c), n in moved.items() if k == 'head_writes'}
    total = sum(writes.values())
    counted = ', '.join('%s +%d' % (c, n) for c, n in sorted(writes.items())) or 'nothing'
    # Admissible causes first: a cause other than the holder's background
    # makes the accounting unknown, whatever the total.
    other = sorted(c for c in writes if c not in BACKGROUND_HEAD_CAUSES)
    if other:
        return 'unknown', 'causes other than the holder\'s background moved (%s) in %s' % (', '.join('%s +%d' % (c, writes[c]) for c in other), span)
    raced = before_raced(before)
    if total > d:
        if writes.get(RETIRE_CAUSE, 0) < retired:
            return 'unknown', '%d scheduled snapshot(s) removed and snapshot-retire moved %d (%s) in %s' % (retired, writes.get(RETIRE_CAUSE, 0), counted, span)
        # The later observation's race first, as for an equal count (review round 5 P2-1): a
        # missing, malformed or moving read before its HEAD keeps its own cause.
        raced_after = after_raced(after)
        if raced_after:
            return 'unknown', 'holder process %s counted %d HEAD write(s) (%s) for a generation change of %d in %s, but the observation seq %d raced its own HEAD read (%s)' % (
                pa, total, counted, d, span, after['seq'], raced_after)
        return 'unknown', consistent_not_bound(pa, total, counted, d, span)
    if total < d:
        why = 'the holder process %s counted %d HEAD write(s) (%s) for a generation change of %d in %s' % (pa, total, counted, d, span)
        if alone and raced:
            return 'unknown', why + ', but the observation seq %d raced its own HEAD read (%s)' % (before['seq'], raced)
        if alone:
            return 'violation', why + ': another writer wrote HEAD, and the refused operation is the only operation on the volume between them'
        return 'unknown', why + ', and another operation on the volume ran between them'
    if writes.get(RETIRE_CAUSE, 0) < retired:
        why = '%d scheduled snapshot(s) removed and snapshot-retire moved %d (%s) in %s' % (retired, writes.get(RETIRE_CAUSE, 0), counted, span)
        if alone and raced:
            return 'unknown', why + ', but the observation seq %d raced its own HEAD read (%s)' % (before['seq'], raced)
        return ('violation', why + ': another writer removed them') if alone else ('unknown', why + ', with another operation between')
    raced_after = after_raced(after)
    if raced_after:
        # A write counted after the after observation's HEAD read could make
        # up for a foreign write the count misses: another cause, named.
        return 'unknown', 'holder process %s counted %d HEAD write(s) (%s) for a generation change of %d in %s, but the observation seq %d raced its own HEAD read (%s)' % (
            pa, total, counted, d, span, after['seq'], raced_after)
    # Counted >= the rise: consistent with the holder, never a credit (review round 4).
    return 'unknown', consistent_not_bound(pa, total, counted, d, span)


# The one cause phrase of an UNKNOWN whose only reason is that nothing binds a
# HEAD generation to its writer (C5's rule (b) and its baseline attribution).
NOT_BOUND = 'not bound: the product does not bind a HEAD generation to its writer'


def consistent_not_bound(pa, total, counted, d, span):
    """Rule (b)'s line for counted >= the rise: consistent with the holder, not
    bound. The holder applies a HEAD write before it counts its
    acknowledgement (seaweed-block core/frontend/chunkstore/
    layout_store.go:117-130: the filer update, then headWrites.record;
    counters snapshotted on their own lock, layout_head_counts.go:44-60),
    so a write applied before the earlier HEAD read can be counted later and
    stand in for another writer's: the count is a necessary condition only."""
    return ('consistent with the holder (%d counted HEAD writes: %s); %s: the holder process %s counts a HEAD write after it applies it, '
            'so %d counted for a generation change of %d in %s names no writer of a generation' % (total, counted, NOT_BOUND, pa, total, d, span))


def after_raced(after):
    """Why the observation after does not prove it did not race its own HEAD
    read (a write counted by its counters that its HEAD does not show), or
    None: its read before HEAD (holder_pre) absent, null, failed or not
    typed, its counters moved across its HEAD read (holder_pre against
    holder), or its maintenance lastPass ended inside its reading."""
    return _raced(after, head_gen=False, require_pre=True)


def before_raced(before):
    """Why the observation before may have raced its own HEAD read (a
    background HEAD write between its HEAD read and its counters' read, so
    its counters count a write its HEAD does not show), or None: its
    counters moved across the HEAD read (holder_pre against holder), its
    maintenance lastPass ended (atNs, wall clock) inside its reading's span
    (from_wall_ns to its end), or that pass saw a later HEAD generation
    (lastPass.headGen above head.gen)."""
    return _raced(before, head_gen=True, require_pre=True)


def _untyped_counters(h):
    """Why the holder counter read h is not typed evidence, or None: an
    object with a process identity (a non-empty string) and its head_writes
    and unknown_outcome maps of non-negative integers (never a bool or a
    float)."""
    if not isinstance(h, dict):
        return 'not recorded' if h is None else 'not an object'
    if not isinstance(h.get('process_id'), str) or not h.get('process_id'):
        return 'no process identity'
    for key in ('head_writes', 'unknown_outcome'):
        cs = h.get(key)
        if not isinstance(cs, dict):
            return 'no %s map' % key
        bad = sorted(c for c, n in cs.items() if isinstance(n, bool) or not isinstance(n, int) or n < 0)
        if bad:
            return '%s %s not non-negative integers' % (key, ', '.join('%s=%r' % (c, cs[c]) for c in bad))
    return None


def _raced(obs, head_gen, require_pre):
    """Why the observation obs may have raced its own HEAD read, or None
    (before_raced, after_raced)."""
    before = obs
    res = before.get('result') or {}
    pre, post = res.get('holder_pre'), res.get('holder')
    # The bracket: the counters read before HEAD must be recorded and typed
    # on the observation before (an absent, failed or malformed read cannot
    # show that nothing moved); on the observation after, a recorded one
    # must be typed. Equality is of typed values only (a bool or a float is
    # not a typed counter, though Python compares True == 1 and 1.0 == 1).
    if require_pre or pre is not None or 'holder_pre_error' in res:
        bad = _untyped_counters(pre) or ('its read before HEAD failed: %s' % res['holder_pre_error'] if 'holder_pre_error' in res else None)
        if bad:
            return 'its counters before HEAD are not typed evidence (%s)' % bad
        bad = _untyped_counters(post)
        if bad:
            return 'its counters after HEAD are not typed evidence (%s)' % bad
        if (pre.get('process_id') != post.get('process_id') or pre.get('head_writes') != post.get('head_writes')
                or pre.get('unknown_outcome') != post.get('unknown_outcome')):
            return 'its counters moved across its HEAD read'
    last = post.get('last_pass') if isinstance(post, dict) else None
    if not isinstance(last, dict):
        return None
    at, frm, fm, mono = last.get('atNs'), before.get('from_wall_ns'), before.get('from_mono_ns'), before.get('mono_ns')
    if all(isinstance(x, int) and not isinstance(x, bool) for x in (at, frm, fm, mono)) and frm <= at <= frm + (mono - fm):
        return 'its last maintenance pass ended inside its reading'
    if not head_gen:
        return None
    hg, head = last.get('headGen'), res.get('head')
    g = head.get('gen') if isinstance(head, dict) else None
    if all(isinstance(x, int) and not isinstance(x, bool) for x in (hg, g)) and hg > g:
        return 'its last maintenance pass saw HEAD generation %d, above the %d it read' % (hg, g)
    return None


# --- the old build's cleaning pass (checks.json observation.cleaning_pass) ---

# The verbs that run against a serving holder and never start, stop or
# replace its process: they leave the build holder_builds knows in place.
# cpu_profile is a CPU profile of the holder (SIGUSR1 to its recorded
# identity, toggled by the holder itself): it neither relaunches nor changes
# the process. heap_profile is a GET of the holder's lab heap profile route
# on its status listener: a read of the process, which it does not replace.
# retain and retain_policy are the operator surface's retention pass and
# policy write (filer and master, sw-block ops chunk retain): like release,
# they never reach the holder's process.
# Any other operation on the volume (a stop, a move, a delete, a
# fault, a kill or restart reaching it) leaves the build unknown until the
# next launch completes ok.
HOLDER_KEPT = ('write', 'read', 'flush', 'cut', 'snapshot', 'snapshot_delete', 'restore', 'release', 'create',
               'verify', 'verify_orphans', 'maintenance', 'observe', 'cpu_profile', 'heap_profile', 'retain', 'retain_policy')
_cleaning = None
# C5's maintenance form (r0, 2026-12-10; checks.json observation.maintenance_pass):
# a difference between two observations is maintenance-shaped when only HEAD
# and the listing changed, HEAD's generation rose with every field of
# MAINTENANCE_EQUAL equal, no name was added and names were removed only
# under the row's prefixes, one holder process ran with maintenance proven,
# and the count covers the rise with every counted write in the row's
# causes. Such a difference is no change of the judged state.
MAINTENANCE_KEYS = {'product', 'equal_fields', 'fields_cite', 'causes', 'causes_cite', 'removes_prefixes', 'removes_cite',
                    'count_cite', 'limit', 'why'}
MAINTENANCE_EQUAL = ('epoch', 'holder', 'state', 'claim_id', 'position', 'current', 'snapshots')   # head_diag's keys but activity
_maintenance = None


_DECIMAL = re.compile(r'[1-9][0-9]*|0')


def _ident(pid, start):
    """A holder process's identity (pid, start) as the records carry it, or
    None when either is missing or malformed: the pid a positive int (the
    healthy record's holders) or the same number as a decimal string (a
    launch's result.pid, a unit_restart's new_pid); the start a decimal
    string (/proc/PID/stat's starttime, as result.pid_start, new_start and
    the healthy record's start carry it). Returned as (pid, start) strings."""
    if isinstance(pid, int) and not isinstance(pid, bool) and pid > 0:
        pid = str(pid)
    elif not (isinstance(pid, str) and _DECIMAL.fullmatch(pid) and pid != '0'):
        return None
    if not (isinstance(start, str) and _DECIMAL.fullmatch(start)):
        return None
    return pid, start


def holder_builds(recs):
    """{observation seq: build} for each observe record of a volume: the
    build its holder runs, or None, FAIL-CLOSED. A build is established only
    by
      a launch of the volume's holder (launch_key: an attach of it, or a
      restart naming it) answered ok with its result.build and the
      process's identity (result.pid, result.pid_start), when that launch
      is the LATEST launch invoked for the volume, no other launch of it is
      still open, and nothing that can end or replace the holder reached
      the volume after that launch was invoked; or
      a unit_restart record naming the volume (result.volume) whose launch
      answered ok and that records the build and the new identity
      (result.build, new_pid, new_start).
    It is cleared (None) by: a launch invoked (until it completes as
    above), the completion of any launch that is not the latest one, an
    operation on the volume outside HOLDER_KEPT (a kill or restart by
    kill_scope; one naming no volume, a fault, a unit_restart naming no
    volume: every volume), a unit_restart naming the volume without the
    build and identity, and a healthy record showing the volume's holder
    with another identity than the launch recorded. While any launch of the
    volume is open its observations get None."""
    build, out, inv_of = {}, {}, {}
    latest, pending, dirty = {}, {}, {}
    everyone = 0   # the seq of the last operation that reached every volume

    def clear(vol, seq):
        dirty[vol] = seq
        build[vol] = None

    def clear_all(seq):
        nonlocal everyone
        everyone = seq
        for vol in list(build):
            clear(vol, seq)
    for r in recs:
        res = r.get('result') or {}
        if r['kind'] == 'invoke':
            inv_of[r['seq']] = r
            key = launch_key(r)
            if key is not None and key[1] == 'blockvolume':
                vol = key[0]
                latest[vol] = r['seq']
                pending.setdefault(vol, set()).add(r['seq'])
                build[vol] = None
                continue
            if r.get('verb') in HOLDER_KEPT:
                continue
            if r.get('verb') in ('kill', 'restart'):
                scope = kill_scope(r)
            else:
                scope = {r['volume']} if r.get('volume') else None
            if scope is None:
                clear_all(r['seq'])
            else:
                for vol in scope:
                    clear(vol, r['seq'])
        elif r['kind'] == 'complete':
            inv = inv_of.get(r.get('of'))
            key = launch_key(inv) if inv is not None else None
            if key is None or key[1] != 'blockvolume':
                continue
            vol, s = key[0], inv['seq']
            pending.get(vol, set()).discard(s)
            b, ident = res.get('build'), _ident(res.get('pid'), res.get('pid_start'))
            ok = (s == latest.get(vol) and not pending.get(vol) and max(dirty.get(vol, 0), everyone) < s
                  and r.get('outcome') == 'ok' and isinstance(b, str) and b and ident is not None)
            if ok:
                build[vol] = (b, ident)
            else:
                clear(vol, r['seq'])
        elif r['kind'] == 'observe' and r.get('verb') == 'unit_restart':
            vol = res.get('volume')
            if not isinstance(vol, str) or not vol:
                clear_all(r['seq'])
                continue
            b, ident = res.get('build'), _ident(res.get('new_pid'), res.get('new_start'))
            if res.get('launch') == 'ok' and isinstance(b, str) and b and ident is not None and not pending.get(vol):
                build[vol] = (b, ident)
            else:
                clear(vol, r['seq'])
        elif r['kind'] == 'observe' and r.get('verb') == 'healthy':
            holders = res.get('holders')
            for vol, h in (holders.items() if isinstance(holders, dict) else ()):
                cur = build.get(vol)
                if cur is not None and (not isinstance(h, dict) or _ident(h.get('pid'), h.get('start')) != cur[1]):
                    clear(vol, r['seq'])
        elif r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume'):
            cur = build.get(r['volume'])
            out[r['seq']] = cur[0] if cur is not None and not pending.get(r['volume']) else None
    return out


def _typed_holder(obs):
    """Whether an observation's holder field carries the holder's typed
    record (/status/durable ProcessID, HeadWrites, UnknownOutcome, or
    Maintenance's lastPass)."""
    h = (obs.get('result') or {}).get('holder')
    return isinstance(h, dict) and (bool(h.get('process_id')) or isinstance(h.get('head_writes'), dict)
                                    or isinstance(h.get('unknown_outcome'), dict) or isinstance(h.get('last_pass'), dict))


HEAD_DIAG_KEYS = ('claim_id', 'activity', 'position', 'current', 'snapshots')


def _bytes(v, n):
    """A Go byte array as encoding/json prints it: a list of n ints 0..255."""
    return isinstance(v, list) and len(v) == n and all(_int(x) is not None and 0 <= x < 256 for x in v)


def _root(v):
    """A RootName as the observation records it: {"Hash": 32 bytes}
    (core/frontend/chunkstore/layout/layout.go:364, :43 at v1.0.0)."""
    return isinstance(v, dict) and set(v) == {'Hash'} and _bytes(v['Hash'], 32)


def _keys(d, want, later):
    """d's keys are exactly `want` (v1.0.0), or include them (later=True: a
    later product adds fields, e.g. Gen, ManifestBytes, Meta.Operation at
    the maintenance row's product; the added ones are compared by value)."""
    return set(d) >= want if later else set(d) == want


def _meta(m, later=False):
    """A SnapshotMeta as decoded (layout/head.go:82-87 at v1.0.0, no
    omitempty): CreatedNs and ExpiresNs ints, Class a string (empty is a
    class), Labels an object of strings or null."""
    return (isinstance(m, dict) and _keys(m, {'CreatedNs', 'Class', 'ExpiresNs', 'Labels'}, later)
            and _int(m['CreatedNs']) is not None and _int(m['ExpiresNs']) is not None and isinstance(m['Class'], str)
            and (m['Labels'] is None or (isinstance(m['Labels'], dict) and all(isinstance(k, str) and isinstance(x, str) for k, x in m['Labels'].items()))))


def _dependent(d, later=False):
    """A Dependent as decoded (layout/head.go:38-42 at v1.0.0, no
    omitempty): Target a non-empty string, TargetID a VolumeID (16 bytes,
    layout/volume.go:24), Root a root."""
    return (isinstance(d, dict) and _keys(d, {'Target', 'TargetID', 'Root'}, later) and isinstance(d['Target'], str) and d['Target'] != ''
            and _bytes(d['TargetID'], 16) and _root(d['Root']))


def _snapshot(sn, later=False):
    """A Snapshot as decoded (layout/head.go:47-52 at v1.0.0): Root, Position
    (an int), Meta, Dependents (a list of dependents, or null)."""
    return (isinstance(sn, dict) and _keys(sn, {'Root', 'Position', 'Meta', 'Dependents'}, later) and _root(sn['Root'])
            and _int(sn['Position']) is not None and _meta(sn['Meta'], later)
            and (sn['Dependents'] is None or (isinstance(sn['Dependents'], list) and all(_dependent(d, later) for d in sn['Dependents']))))


def _head_recorded(res, later=False):
    """Why the raw HEAD an observation records is not complete enough for
    the cleaning signature, or None. Every compared field must be PRESENT
    and of its type: head gen, epoch (ints), holder (a non-empty string),
    state (a string); head_diag claim_id (a string), activity (an object
    with its kind, a string, and its session a string when present: the
    session is omitempty, layout/head.go:29-31), position (an int), current
    (a root, or null: no image yet, layout/head.go:150), snapshots (an
    object, or null: none), each snapshot whole with its nested fields
    (_snapshot: Root; Position; Meta with CreatedNs, Class, ExpiresNs and
    Labels, null allowed; Dependents null, [] or each with Target, TargetID
    and Root: none of them omitempty at v1.0.0); and the snapshot names the
    observation records equal to head_diag's. A missing field is missing
    evidence, never equal to another missing one. later=True (the
    maintenance form, its row's product is past v1.0.0): a snapshot may
    carry fields beyond v1.0.0's, every v1.0.0 field still required."""
    head, diag = res.get('head'), res.get('head_diag')
    if not isinstance(head, dict):
        return 'no HEAD'
    for k, ok in (('gen', lambda v: _int(v) is not None), ('epoch', lambda v: _int(v) is not None),
                  ('holder', lambda v: isinstance(v, str) and v != ''), ('state', lambda v: isinstance(v, str))):
        if k not in head or not ok(head[k]):
            return 'HEAD %s %s' % (k, 'not recorded' if k not in head else 'is %r' % (head[k],))
    if not isinstance(diag, dict):
        return 'no head_diag'
    missing = [k for k in HEAD_DIAG_KEYS if k not in diag]
    if missing:
        return 'head_diag %s not recorded' % ', '.join(missing)
    act = diag['activity']
    if not isinstance(diag['claim_id'], str) or _int(diag['position']) is None or not (diag['current'] is None or _root(diag['current'])) \
            or not isinstance(act, dict) or not isinstance(act.get('kind'), str) or not isinstance(act.get('session', ''), str):
        return 'head_diag claim_id, position, current or activity not of its type: %r' % ({k: diag[k] for k in HEAD_DIAG_KEYS if k != 'snapshots'},)
    snaps = diag['snapshots']
    if snaps is not None and not isinstance(snaps, dict):
        return 'head_diag snapshots is %r' % (snaps,)
    for name, sn in (snaps or {}).items():
        if not _snapshot(sn, later):
            return 'head_diag snapshot %s not recorded whole (Root, Position, Meta: CreatedNs, Class, ExpiresNs, Labels; Dependents: Target, TargetID, Root): %r' % (name, sn)
    if not isinstance(res.get('snapshots'), list) or sorted(res['snapshots']) != sorted(snaps or {}):
        return 'the snapshot names %r are not head_diag\'s %r' % (res.get('snapshots'), sorted(snaps or {}))
    return None


def stable_head_read(obs):
    """Whether the observation's HEAD read was stable: its head_read records
    the attempts of its stable read (declared stable_read: the holder's
    counters read right before HEAD and right after it agreed on process
    identity and HEAD-write counts), a positive int, and not unstable."""
    hr = (obs.get('result') or {}).get('head_read')
    return isinstance(hr, dict) and _int(hr.get('attempts')) is not None and hr['attempts'] >= 1 and hr.get('unstable') is not True


def release_shaped(before, after, released):
    """Whether head_diag's snapshots differ between two observations of a
    source only by the dependents `released` names (release_on_delete):
    released is [(target, layout_id)] of the ok deletes of its restore
    targets between them. The same snapshot names, every field but
    Dependents equal, each side's Dependents null or a list of whole
    dependents (_dependent; anything else: no credit), and the later list
    the earlier one with exactly the dependents whose Target and TargetID
    (as hex) a release names removed, each once, the survivors in their
    order; nothing added."""
    if not released:
        return False
    want = [(t, lid.lower()) for t, lid in released if isinstance(t, str) and isinstance(lid, str)]
    if len(want) != len(released):
        return False
    db, da = (before.get('result') or {}).get('head_diag'), (after.get('result') or {}).get('head_diag')
    if not isinstance(db, dict) or not isinstance(da, dict):
        return False
    sb, sa = db.get('snapshots') or {}, da.get('snapshots') or {}
    if not isinstance(sb, dict) or not isinstance(sa, dict) or set(sb) != set(sa):
        return False
    for name in sb:
        b, a = sb[name], sa[name]
        if not isinstance(b, dict) or not isinstance(a, dict):
            return False
        if {k: v for k, v in b.items() if k != 'Dependents'} != {k: v for k, v in a.items() if k != 'Dependents'}:
            return False
        bd, ad = b.get('Dependents'), a.get('Dependents')
        bd, ad = ([] if bd is None else bd), ([] if ad is None else ad)
        if not (isinstance(bd, list) and isinstance(ad, list) and all(_dependent(d, True) for d in bd + ad)):
            return False
        kept = []
        for d in bd:
            key = (d['Target'], bytes(d['TargetID']).hex())
            if key in want:
                want.remove(key)
            else:
                kept.append(d)
        if kept != ad:
            return False
    return not want


def maintenance_unshaped(before, after, sa, sb, diff, maintenance, counted_causes, released=False):
    """Why the difference between two observations is not maintenance-shaped
    (checks.json observation.maintenance_pass), or None when it is, past the
    checks background_attribution makes first (one holder process, the
    generation risen with epoch, holder and state equal, unknown_outcome
    unmoved, the count covered). maintenance: a pass proven between them;
    counted_causes: every cause a counter moved in, inner and outer.
    released: head_diag's snapshots differ only by the dependents the ok
    deletes of restore targets between them released (release_shaped)."""
    if _maintenance is None:
        return 'no maintenance_pass row'
    if 'head' not in diff or set(diff) - {'head', 'files'}:
        return 'changed parts %s, not HEAD and the listing alone' % ', '.join(diff)
    if not maintenance:
        return 'no maintenance pass proven'
    other = sorted(set(counted_causes) - set(_maintenance['causes']))
    if other:
        return 'HEAD writes counted in %s, not a maintenance cause (%s)' % (', '.join(other), ', '.join(_maintenance['causes']))
    for side, obs in (('earlier', before), ('later', after)):
        why = _head_recorded(obs.get('result') or {}, later=True)
        if why is not None:
            return 'the %s observation (seq %d): %s' % (side, obs['seq'], why)
    db, da = (before.get('result') or {}).get('head_diag'), (after.get('result') or {}).get('head_diag')
    changed = sorted(k for k in HEAD_DIAG_KEYS if k != 'activity' and db.get(k) != da.get(k) and not (k == 'snapshots' and released))
    if changed:
        return 'HEAD %s changed' % ', '.join(changed)
    if 'files' in diff:
        fb, fa = sa.get('files'), sb.get('files')
        if not (isinstance(fb, tuple) and isinstance(fa, tuple)):
            return 'the listing not recorded in both'
        added = sorted(set(fa) - set(fb))
        if added:
            return 'the listing gained %s' % ', '.join(added)
        outside = sorted(n for n in set(fb) - set(fa) if not n.startswith(tuple(_maintenance['removes_prefixes'])))
        if outside:
            return 'the listing lost %s, outside %s' % (', '.join(outside), ', '.join(_maintenance['removes_prefixes']))
    return None


# The C5 background form's rule 3 (r0.3): a show that failed resolving its
# volume at the master never reached the volume (seaweed-block
# cmd/sw-block/chunk_b.go:333 through :149-161, the phrase from :114; the
# class runner #378 declares "not sent"). Such an observation recorded no
# state of HEAD or the snapshot names. Any other show error (another code,
# or remote_unavailable without the phrase) is an answer and compared.
UNREAD_CODE = 'remote_unavailable'
UNREAD_PHRASE = 'at the master: '
UNREAD_WHY = 'master unreachable'
UNREAD_LIMIT = ('while a show fails at the master a change of the volume is not seen then: it is seen at the next readable '
                'observation when no operation lies between, and not at all when one does')


def unread(obs):
    """Whether an observation recorded no state (rule 3): its show_error is
    code UNREAD_CODE with UNREAD_PHRASE in its message."""
    se = (obs.get('result') or {}).get('show_error')
    return isinstance(se, dict) and se.get('code') == UNREAD_CODE and UNREAD_PHRASE in str(se.get('message') or '')


def maintenance_limit():
    """The limit printed whenever C5 lays a difference to maintenance."""
    return _maintenance['limit'] if _maintenance else ''


def background_attribution(before, after, sa, sb, diff, released=()):
    """C5's baseline: whether the change between two observations of a volume
    with no runner operation on it between them (before, after; compared
    parts sa, sb; changed parts diff) is the holder's own background work,
    proven by the observations. Returns (line, None) when attributed, else
    (None, why). TODAY IT NEVER ATTRIBUTES: the conditions below are
    necessary, not sufficient. The holder counts a HEAD write after it
    applies it, so no counter read places a write on either side of a HEAD
    read (a stable read included), and nothing the observation records ties
    a generation to its writer: without such publication-bound evidence a
    covered rise is named ("no publication-bound evidence credits it"),
    never credited. The product's fields, at seaweed-block 98849ed7: the
    holder's GET /status/durable (core/host/volume/status_server.go:857,
    ProcessID; core/frontend/durable/provider.go:440-441, HeadWrites and
    UnknownOutcome by cause since the holder's catalog start), its chunk
    layer's CutSeq (core/storage/chunk_seam.go:573, successful cuts, in
    process) and its maintenance status (core/frontend/durable/
    maintenance_status.go:13-17: passesOk, inProgress, currentStartNs,
    lastPass.atNs set when a pass ends, :64, :77, :82), recorded by the
    observation as holder (read after HEAD), holder_pre (read before HEAD)
    and chunk_stats. All of:
      the parts: only HEAD, the file listing and the snapshot names
        changed, HEAD's epoch, holder and state equal (a background actor
        moves neither);
      the counters: one holder process (process_id) from the earlier
        observation's read before its HEAD (holder_pre; its read after HEAD
        when that is absent) to the later one's read after its HEAD
        (holder), its head_writes and unknown_outcome maps of non-negative
        integers, unknown_outcome unmoved;
      an actor proven between them: maintenance (passes_ok rose, lastPass
        ended again, or a pass in progress at either observation), a
        holder cut (chunk_stats.CutSeq rose), or a scheduled snapshot (a
        name added whose class, head_diag.snapshots.<name>.Meta.Class, is
        scheduled, layout/head.go:68);
      coverage, on the INNER bracket: the HEAD writes counted from the
        earlier observation's read after its HEAD (holder; its read before
        HEAD, holder_pre, when its HEAD read was stable: stable_head_read)
        to the later one's read before its HEAD (holder_pre); the rise must
        be that count or one more (a write in flight at a boundary), and
        even then it is not credited (above). The outer bracket (the actors' one above) can count
        writes the earlier HEAD already showed, a whole pass of slack in
        which another writer's write could hide: with an inner read missing
        it only says "covered at least", UNKNOWN, never credit. Every added
        snapshot name scheduled; every removed one counted by
        snapshot-retire (retention) with maintenance proven.
    released: [(target, layout_id)] of the ok deletes of this volume's
    restore targets between the two (release_on_delete): when head_diag's
    snapshots differ by exactly those dependents (release_shaped), each
    accounts for one generation (per_release) of the rise and the
    dependents' change is not a maintenance-shape difference."""
    if set(diff) - {'head', 'files', 'snapshots'}:
        return None, 'changed parts %s: not only HEAD, the listing and the snapshot names' % ', '.join(diff)
    hb, ha = sa.get('head'), sb.get('head')
    d = 0
    if 'head' in diff:
        if not (isinstance(hb, tuple) and isinstance(ha, tuple) and len(hb) == len(ha) == 5 and hb[0] == ha[0] == 'head'):
            return None, 'HEAD not recorded in both'
        if hb[2:] != ha[2:]:
            return None, 'HEAD epoch, holder or state changed (%r -> %r)' % (hb[2:], ha[2:])
        if _int(hb[1]) is None or _int(ha[1]) is None or ha[1] < hb[1]:
            return None, 'HEAD generation %r -> %r' % (hb[1], ha[1])
        d = ha[1] - hb[1]
    rb, ra = before.get('result') or {}, after.get('result') or {}
    early = rb.get('holder_pre') if _untyped_counters(rb.get('holder_pre')) is None else rb.get('holder')
    late = ra.get('holder')
    for side, h in (('earlier', early), ('later', late)):
        why = _untyped_counters(h)
        if why is not None:
            return None, "the holder's counters are not recorded in the %s observation (%s)" % (side, why)
    if early['process_id'] != late['process_id']:
        return None, 'another holder process (%s, then %s): its counters restarted' % (early['process_id'], late['process_id'])
    moved = {}
    for key in ('head_writes', 'unknown_outcome'):
        cb, ca = early[key], late[key]
        for c in sorted(set(cb) | set(ca)):
            n = ca.get(c, 0) - cb.get(c, 0)
            if n:
                moved[(key, c)] = n
    if any(n < 0 for n in moved.values()):
        return None, 'a holder counter went down: %s' % moved
    unknown = sorted(c for k, c in moved if k == 'unknown_outcome')
    if unknown:
        return None, 'unknown-outcome HEAD writes moved (%s): whether they persisted is not known' % ', '.join(unknown)
    writes = {c: n for (k, c), n in moved.items() if k == 'head_writes'}
    total = sum(writes.values())
    counted = ', '.join('%s +%d' % (c, n) for c, n in sorted(writes.items())) or 'nothing'

    actors = []
    pb, pa = _int(early.get('passes_ok')), _int(late.get('passes_ok'))
    atb = _int((early.get('last_pass') or {}).get('atNs')) if isinstance(early.get('last_pass'), dict) else None
    ata = _int((late.get('last_pass') or {}).get('atNs')) if isinstance(late.get('last_pass'), dict) else None
    running = [h for h in (rb.get('holder'), ra.get('holder_pre'), late) if isinstance(h, dict) and isinstance(h.get('running'), dict)
               and h['running'].get('inProgress') is True]
    maintenance = (pb is not None and pa is not None and pa > pb) or (ata is not None and ata != atb) or bool(running)
    if maintenance:
        actors.append('maintenance (passes_ok %s -> %s%s)' % (pb, pa, ', a pass in progress' if running else ''))
    cb_, ca_ = _int((rb.get('chunk_stats') or {}).get('CutSeq')), _int((ra.get('chunk_stats') or {}).get('CutSeq'))
    if cb_ is not None and ca_ is not None and ca_ > cb_:
        actors.append('a holder cut (CutSeq %d -> %d)' % (cb_, ca_))
    nb, na = sa.get('snapshots'), sb.get('snapshots')
    added = sorted(set(na) - set(nb)) if isinstance(nb, tuple) and isinstance(na, tuple) else []
    removed = sorted(set(nb) - set(na)) if isinstance(nb, tuple) and isinstance(na, tuple) else []
    if 'snapshots' in diff and not (isinstance(nb, tuple) and isinstance(na, tuple)):
        return None, 'snapshot names not recorded in both'
    classes = snapshot_classes(after) or {}
    unscheduled = [n for n in added if classes.get(n) != SCHEDULED_CLASS]
    if added and not unscheduled:
        actors.append('a scheduled snapshot (%s)' % ', '.join(added))
    if not actors:
        return None, 'no background actor proven between them (passes_ok %s -> %s, CutSeq %s -> %s, no pass in progress, no scheduled snapshot added; the holder counted %s)' % (
            pb, pa, cb_, ca_, counted)
    if unscheduled:
        return None, 'snapshot(s) %s added, not of class scheduled' % ', '.join(unscheduled)
    if removed and (not maintenance or writes.get(RETIRE_CAUSE, 0) < len(removed)):
        return None, 'snapshot(s) %s removed, with snapshot-retire +%d%s' % (', '.join(removed), writes.get(RETIRE_CAUSE, 0), '' if maintenance else ' and no maintenance pass proven')
    # Coverage on the INNER bracket: from the earlier observation's counters read after its HEAD (holder)
    # to the later one's read before its HEAD (holder_pre). A HEAD write is counted after it applies, so
    # every write the inner bracket counts applied after the earlier HEAD read and before the later one:
    # the inner count is at most the holder's writes inside the rise, short by at most an in-flight write
    # at a boundary. The rise is credited when it is the inner count or one more; the outer count (the
    # actors' bracket above) can include writes the earlier HEAD already showed, a whole pass of slack in
    # which another writer's write could hide, so it never credits a rise on its own.
    # A stable earlier observation (head_read: its counters read before HEAD agreed with a read right
    # after it, so no write was counted across its HEAD read) starts the inner bracket at its read before
    # HEAD, the count at its HEAD read; otherwise at its read after HEAD (the listings run in between).
    stable = stable_head_read(before)
    ie, il = (rb.get('holder_pre') if stable else rb.get('holder')), ra.get('holder_pre')
    start = 'seq %d at its HEAD (a stable read)' % before['seq'] if stable else 'seq %d after its HEAD' % before['seq']
    outer = 'the outer bracket (seq %d before its HEAD to seq %d after it) counts %d HEAD write(s) (%s)' % (before['seq'], after['seq'], total, counted)
    missing = [w for w, h in ((start, ie), ('seq %d before its HEAD' % after['seq'], il)) if _untyped_counters(h) is not None]
    if missing or ie['process_id'] != il['process_id']:
        why = ('the inner read %s is not recorded' % ' and '.join(missing)) if missing else 'the inner reads are of two holder processes'
        return None, '%s: %s proven; %s, so for a generation rise of %d it is covered at least%s, not credited' % (
            why, '; '.join(actors), outer, d, '' if total >= d else ' (not even that: fewer counted)')
    inner_w = {}
    for c in sorted(set(ie['head_writes']) | set(il['head_writes'])):
        n = il['head_writes'].get(c, 0) - ie['head_writes'].get(c, 0)
        if n:
            inner_w[c] = n
    if any(n < 0 for n in inner_w.values()):
        return None, 'a holder counter went down inside the inner bracket: %s' % inner_w
    inner = sum(inner_w.values())
    inner_txt = 'the inner bracket (%s to seq %d before its HEAD) counts %d HEAD write(s) (%s)' % (
        start, after['seq'], inner, ', '.join('%s +%d' % kv for kv in sorted(inner_w.items())) or 'nothing')
    if d == 0:
        # The listing changed with HEAD's generation unchanged (review round 5 P2-2): no HEAD write to
        # bind, so the binding is not the cause; the listing change is unexplained.
        return None, 'unexplained listing change: HEAD generation unchanged (%d), the listing changed; %s proven; %s and %s' % (
            ha[1] if isinstance(ha, tuple) else (hb[1] if isinstance(hb, tuple) else -1), '; '.join(actors), inner_txt, outer)
    rel_n = len(released) * _release['per_release'] if _release is not None and release_shaped(before, after, released) else 0
    if rel_n:
        inner_txt += '; %d generation(s) the release of %s from its snapshot (an ok delete of the restore target)' % (
            rel_n, ', '.join(t for t, _ in released))
    if not inner <= d - rel_n <= inner + 1:
        return None, ('not covered: %s proven; %s and %s, for a generation rise of %d (and no publication-bound evidence credits it either)'
                      % ('; '.join(actors), inner_txt, outer, d))
    # Even a count that covers the rise credits nothing: the holder applies a HEAD write before it counts
    # its acknowledgement (seaweed-block 7ed8bc38 core/frontend/chunkstore/layout_store.go:117-130: the
    # filer update, then headWrites.record; the counters snapshotted on their own lock,
    # layout_head_counts.go:44-60), so a write applied before the earlier HEAD read can be counted after
    # it, a stable read included, and stand in for a foreign write; and neither HEAD (layout/head.go:
    # 181-214, no writer of a generation) nor the observation records which writer made a generation.
    # The maintenance form (r0): a covered rise whose whole difference is
    # maintenance-shaped is no change of the judged state; which writer made
    # each generation stays unrecorded (the row's limit, printed).
    unshaped = maintenance_unshaped(before, after, sa, sb, diff, maintenance, set(writes) | set(inner_w), bool(rel_n))
    if unshaped is None:
        removed = len(set(sa.get('files') or ()) - set(sb.get('files') or ())) if 'files' in diff else 0
        return ('observations seq %d, %d: HEAD generation +%d, %d name(s) removed; %s; %s' % (
            before['seq'], after['seq'], d, removed, '; '.join(actors), inner_txt)), None
    return None, ('%s (no publication-bound evidence credits it): %s proven; %s and %s, for a generation rise of %d; the holder counts a HEAD '
                  'write after it applies, and nothing records which writer made a generation; not maintenance-shaped: %s'
                  % (NOT_BOUND, '; '.join(actors), inner_txt, outer, d, unshaped))


def cleaning_pass(before, after, sa, sb, diff, builds):
    """Whether the change of a baseline pair (two observations of a volume
    with no operation on it between: before, after; their compared parts
    sa, sb; the changed parts diff) is the holder's own cleaning pass on a
    build that reports no maintenance (checks.json observation.cleaning_pass,
    the architect's ruling). Returns (line, None) when every changed part is
    explained, else (None, why not). All of:
      the build: the holder ran the same build at both observations
        (builds: holder_builds, fail-closed), one the row lists as having
        no maintenance status, and neither observation's holder field
        carries a typed record; where the build reports maintenance, only
        that record may explain a change, never this signature;
      the record: every compared HEAD field present and of its type on both
        sides (_head_recorded): a missing field is never equal to another;
      the signature: HEAD's generation rose, and every other HEAD field the
        observation records is equal: epoch, holder, state (deleting or
        not) and head_diag's claim id, position, current root and
        snapshots (each snapshot's root, position, meta and dependents);
        activity idle at the earlier observation; an EVEN rise with
        activity idle at the later one (whole passes: the begin and the end
        are one HEAD write each), an ODD rise only with activity clean and
        a session at the later one (a pass caught mid-way);
      the listing: unchanged, or names under removes_prefix removed and
        nothing else (no name added, none removed elsewhere);
      no other part changed (snapshot names, workspace, directories).
    Not checked: whether the removed names were unreachable from the
    current root and every snapshot (the observation does not record the
    roots' contents); that rests on the read checkers (the row's
    not_judged)."""
    if _cleaning is None:
        return None, 'no cleaning_pass row'
    bb, ba = builds.get(before['seq']), builds.get(after['seq'])
    if bb is None or bb != ba:
        return None, "the holder's build is not known at both observations"
    if bb not in _cleaning['builds']:
        return None, 'the holder ran build %s, which reports maintenance: only its typed record explains a change' % bb
    if _typed_holder(before) or _typed_holder(after):
        return None, "an observation carries the holder's typed record: only that record explains a change"
    if 'head' not in diff or set(diff) - {'head', 'files'}:
        return None, 'changed parts %s, not HEAD and the listing alone' % ', '.join(diff)
    for side, obs in (('earlier', before), ('later', after)):
        why = _head_recorded(obs.get('result') or {})
        if why is not None:
            return None, 'the %s observation (seq %d): %s' % (side, obs['seq'], why)
    hb, ha = sa.get('head'), sb.get('head')
    if not (isinstance(hb, tuple) and isinstance(ha, tuple) and len(hb) == len(ha) == 5 and hb[0] == ha[0] == 'head'):
        return None, 'HEAD not recorded in both'
    if hb[2:] != ha[2:]:
        return None, 'HEAD epoch, holder or state changed'
    if not (_int(hb[1]) is not None and _int(ha[1]) is not None) or ha[1] <= hb[1]:
        return None, 'HEAD generation did not rise'
    d = ha[1] - hb[1]
    db, da = (before.get('result') or {}).get('head_diag'), (after.get('result') or {}).get('head_diag')
    if not (isinstance(db, dict) and isinstance(da, dict) and all(k in db and k in da for k in HEAD_DIAG_KEYS)):
        return None, 'head_diag (%s) not recorded in both' % ', '.join(HEAD_DIAG_KEYS)
    other = sorted(k for k in set(db) | set(da) if k != 'activity' and db.get(k) != da.get(k))
    if other:
        return None, 'HEAD %s changed' % ', '.join(other)
    ab, aa = db['activity'], da['activity']

    def idle(a):
        return isinstance(a, dict) and a.get('kind') == 'idle' and not a.get('session')
    if not idle(ab):
        return None, 'activity %r at the earlier observation, not idle' % (ab,)
    if d % 2 == 0 and not idle(aa):
        return None, 'an even generation rise of %d with activity %r at the later observation, not idle' % (d, aa)
    if d % 2 == 1 and not (isinstance(aa, dict) and aa.get('kind') == 'clean' and isinstance(aa.get('session'), str) and aa['session']):
        return None, 'an odd generation rise of %d with activity %r at the later observation, not a cleaning session' % (d, aa)
    removed = []
    if 'files' in diff:
        fb, fa = sa.get('files'), sb.get('files')
        if not (isinstance(fb, tuple) and isinstance(fa, tuple)):
            return None, 'the listing not recorded in both'
        rest = list(fb)
        for name in fa:
            if name not in rest:
                return None, 'the listing gained %s' % name
            rest.remove(name)
        removed = rest
        outside = [n for n in removed if not n.startswith(_cleaning['removes_prefix'])]
        if outside:
            return None, 'the listing lost %s, outside %s' % (', '.join(outside), _cleaning['removes_prefix'])
    return ('observations seq %d, %d: HEAD generation +%d (activity %s at the later observation), %d name(s) under %s removed, holder build %s (%s, no maintenance status)'
            % (before['seq'], after['seq'], d, aa.get('kind'), len(removed), _cleaning['removes_prefix'], bb, _cleaning['builds'][bb])), None


def background_note(vol, lines):
    """C5's note for one volume's baseline pairs laid to the holder's
    maintenance (background_attribution, the maintenance form): the count,
    each pair, and the row's limit."""
    return 'baseline: %s: maintenance between observations: %d (%s); %s' % (vol, len(lines), '; '.join(lines), maintenance_limit())


def cleaning_note(vol, lines):
    """C5's note for one volume's baseline pairs explained as cleaning passes:
    the count, each pair, and what C5 did not check."""
    return "baseline: %s explained by cleaning pass (old build): %d (%s); the removed names' reachability is not checked by C5: %s" % (
        vol, len(lines), '; '.join(lines), _cleaning['not_judged'] if _cleaning else '')


# The master's answer to a create of a deleted name (v1: the name's deletion
# reservation). C7 requires this reason, not any FailedPrecondition.
RESERVED_NAME = 'is being deleted or was deleted'

_PLACED_BY_STATUS = ('snapshot', 'delete', 'move', 'restore', 'snapshot_delete')
_NEEDS_BASELINE = ('snapshot', 'snapshot_delete')
_NOTED = ('snapshot', 'snapshot_delete')   # the note names which rule (names or roots) judged it
# bind() adds each verb of a head_commit placement row (a cut) to the three,
# and sets PLACED_RIGHT_AFTER to them: placed against the observation right
# before it, from the next observations after it (history_check).
PLACED_BY_STATUS, NEEDS_BASELINE, NOTED, PLACED_RIGHT_AFTER = _PLACED_BY_STATUS, _NEEDS_BASELINE, _NOTED, ()

_master = None
# checks.json placement: {verb: row}, how an unknown of the verb is placed by
# a list of names (the one definition the driver's rerun reads too).
_placement = {}
# The ways to place and each way's cases (declared/placement.go holds the
# same vocabulary for the driver).
PLACEMENT_CASES_BY = {
    'list_member': ('present_before', 'others_lost', 'present', 'absent'),
    'head_commit': ('holder_moved', 'holder_changed_unasked', 'moved_back', 'current_lost', 'state_changed', 'superseded',
                    'self_commit', 'committed', 'session_open', 'unchanged_idle'),
}
PLACEMENT_BY = tuple(PLACEMENT_CASES_BY)
PLACEMENT_CASES = PLACEMENT_CASES_BY['list_member']
PLACEMENT_OUTCOMES = {'took_effect': 'took effect', 'did_not': 'did not', 'third': 'third', 'not_placed': None,
                      'superseded': 'superseded'}
PLACEMENT_KEYS = {'verb', 'by', 'field', 'arg', 'outcomes', 'cite', 'what', 'superseded_by', 'allowed_between'}
# checks.json observation.across_master_restart: {fact: row}, a lease fact
# compared while the lease does not renew: it may move later, never earlier,
# within a ceiling (the row's ttl, slack, factor and skew, in ns).
_restart_allow = {}
RESTART_ALLOW_KEYS = {'fact', 'state_field', 'states', 'ttl_seconds', 'slack_seconds', 'cite', 'why', 'restart_steps',
                      'no_restart_by_format_level', 'validity', 'expired_state', 'skew_seconds', 'skew_cite'}
RESTART_LEVEL_KEYS = {'ttl_factor', 'cite'}
# The cluster's format levels a pin-build master runs (a v1.0.x master runs
# level 0's rules); a row keyed on the level names each.
FORMAT_LEVELS = (0, 1)
# checks.json format_level: how a history shows the cluster's format level.
_format_level = None
FORMAT_LEVEL_KEYS = {'verb', 'part', 'v11_field', 'behind_field', 'master_verb', 'master_part', 'finalize_verbs', 'cite', 'why'}
RESTART_STATE_KEYS = {'state', 'renews', 'cite'}
# a lease-state step a master restart makes (across_master_restart restart_steps)
RESTART_STEP_KEYS = {'from', 'to', 'cite', 'why'}
# checks.json observation.release_on_delete: the row, or None. A delete of
# a restore target releases it from its source's dependents, which moves the
# source's HEAD generation and nothing it observes.
_release = None
RELEASE_KEYS = {'verb', 'outcomes', 'restored_by', 'restored_outcomes', 'source_arg', 'part', 'moves', 'per_release', 'cite', 'why'}
# checks.json observation.time_derived: {field: (fact, validity, steps)}, a
# workspace fact derived from another fact and the clock, and the (earlier,
# later) values time alone may step it through.
_time_derived = {}
# Of those, the fields whose row allows a step across a recorded master
# outage by arithmetic (the row's across_master_outage, the architect's
# C5 ruling on #200): {field: (lease ns, serving bound ns)}.
_outage_derived = {}
OUTAGE_KEYS = {'why', 'cite', 'lease_seconds', 'serving_bound_seconds', 'bound_cite'}
CLEANING_KEYS = {'builds', 'pass_cite', 'activity_cite', 'removes_prefix', 'removes_cite', 'not_judged', 'why'}
CLEANING_BUILD_KEYS = {'build', 'release', 'cite'}


def placement_rows(checks):
    """{verb: row} of checks.json placement, refusing a row outside the
    closed vocabulary: another key, another by, a case missing or added, an
    outcome outside the enumeration, a second row of a verb."""
    out = {}
    for row in checks.get('placement', []):
        extra = set(row) - PLACEMENT_KEYS
        if extra:
            raise ValueError('placement row %r: keys %s outside the vocabulary' % (row.get('verb'), ', '.join(sorted(extra))))
        if row.get('by') not in PLACEMENT_BY:
            raise ValueError('placement row %r: by %r; the ways to place are %s' % (row.get('verb'), row.get('by'), ', '.join(PLACEMENT_BY)))
        cases = PLACEMENT_CASES_BY[row['by']]
        outcomes = row.get('outcomes') or {}
        if set(outcomes) != set(cases):
            raise ValueError('placement row %r: cases %s, want %s' % (row.get('verb'), sorted(outcomes), list(cases)))
        bad = [o for o in outcomes.values() if o not in PLACEMENT_OUTCOMES]
        if bad:
            raise ValueError('placement row %r: outcomes %s outside %s' % (row.get('verb'), bad, sorted(PLACEMENT_OUTCOMES)))
        if not row.get('field') or (row['by'] == 'list_member') != bool(row.get('arg')) or row.get('verb') in out:
            raise ValueError('placement row %r: its field, an arg for list_member (none for head_commit), one row per verb' % row.get('verb'))
        lists = [row.get(k) for k in ('superseded_by', 'allowed_between')]
        if row['by'] == 'head_commit':
            if not all(isinstance(x, list) and x and all(isinstance(v, str) for v in x) for x in lists):
                raise ValueError('placement row %r: a head_commit row names superseded_by and allowed_between, lists of verbs' % row.get('verb'))
        elif any(x is not None for x in lists):
            raise ValueError('placement row %r: superseded_by and allowed_between belong to a head_commit row' % row.get('verb'))
        out[row['verb']] = row
    return out


def bind(checks):
    """Take the product facts this module reads from checks.json."""
    global _master, _time_derived, _outage_derived, _placement, _restart_allow, _release, _cleaning, _maintenance, _format_level, PLACED_BY_STATUS, NEEDS_BASELINE, NOTED, PLACED_RIGHT_AFTER
    masters = [t['name'] for t in checks.get('fault_targets', []) if t.get('role') == 'master']
    _master = masters[0] if masters else None
    _placement = placement_rows(checks)
    # A verb with a head_commit row is placed by status, against the
    # observation right before it, from the next observations after it.
    heads = tuple(v for v, r in _placement.items() if r['by'] == 'head_commit')
    PLACED_RIGHT_AFTER = heads
    PLACED_BY_STATUS = _PLACED_BY_STATUS + heads
    NEEDS_BASELINE = _NEEDS_BASELINE + heads
    NOTED = _NOTED + heads
    rows = (checks.get('observation') or {}).get('time_derived') or []
    _time_derived = {r['field']: (r['fact'], r['validity'], frozenset(tuple(x) for x in r['steps'])) for r in rows}
    _outage_derived = {}
    for r in rows:
        o = r.get('across_master_outage')
        if o is None:
            continue
        ok = isinstance(o, dict) and set(o) == OUTAGE_KEYS and all(o[k] for k in ('why', 'cite', 'bound_cite'))
        ints = ok and all(isinstance(o[k], int) and not isinstance(o[k], bool) and o[k] > 0 for k in ('lease_seconds', 'serving_bound_seconds'))
        if not ints or o['serving_bound_seconds'] > o['lease_seconds']:
            raise ValueError('time_derived row %r: across_master_outage is {%s}, the lease and the serving bound positive ints, the bound within the lease'
                             % (r.get('field'), ', '.join(sorted(OUTAGE_KEYS))))
        _outage_derived[r['field']] = (o['lease_seconds'] * 10**9, o['serving_bound_seconds'] * 10**9)
    _release = None
    rel = (checks.get('observation') or {}).get('release_on_delete')
    if rel is not None:
        if (set(rel) != RELEASE_KEYS or rel['part'] != 'head' or rel['moves'] != 'gen' or not isinstance(rel['per_release'], int)
                or isinstance(rel['per_release'], bool) or rel['per_release'] <= 0 or not rel['cite']
                or not set(rel['outcomes']) <= {'ok', 'unknown'} or not rel['outcomes'] or rel['restored_outcomes'] != ['ok']):
            raise ValueError('release_on_delete: keys %s, part head, moves gen, per_release a positive int, outcomes within ok and unknown, '
                             'restored_outcomes ["ok"], a cite' % sorted(RELEASE_KEYS))
        _release = rel
    _cleaning = None
    cl = (checks.get('observation') or {}).get('cleaning_pass')
    if cl is not None:
        builds = cl.get('builds') if isinstance(cl, dict) else None
        if (not isinstance(cl, dict) or set(cl) != CLEANING_KEYS or not isinstance(builds, list) or not builds
                or any(not isinstance(b, dict) or set(b) != CLEANING_BUILD_KEYS or not re.fullmatch(r'[0-9a-f]{40}', str(b['build']))
                       or not b['release'] or not b['cite'] for b in builds)
                or len({b['build'] for b in builds}) != len(builds)
                or not isinstance(cl['removes_prefix'], str) or len(cl['removes_prefix']) < 2 or not cl['removes_prefix'].endswith('/')
                or not all(isinstance(cl[k], str) and cl[k] for k in ('pass_cite', 'activity_cite', 'removes_cite', 'not_judged', 'why'))):
            raise ValueError('cleaning_pass: keys %s; builds a non-empty list of {%s} (a 40-hex commit, once each); removes_prefix a directory ("<name>/"); '
                             'the cites, not_judged and why non-empty' % (sorted(CLEANING_KEYS), ', '.join(sorted(CLEANING_BUILD_KEYS))))
        _cleaning = dict(cl, builds={b['build']: b['release'] for b in builds})
    _maintenance = None
    mp = (checks.get('observation') or {}).get('maintenance_pass')
    if mp is not None:
        if (not isinstance(mp, dict) or set(mp) != MAINTENANCE_KEYS or not re.fullmatch(r'[0-9a-f]{8,40}', str(mp['product']))
                or mp['equal_fields'] != list(MAINTENANCE_EQUAL)
                or not isinstance(mp['causes'], list) or not mp['causes'] or not set(mp['causes']) <= set(BACKGROUND_HEAD_CAUSES) - {RETIRE_CAUSE}
                or not isinstance(mp['removes_prefixes'], list) or not mp['removes_prefixes']
                or not all(isinstance(x, str) and len(x) >= 2 and x.endswith('/') for x in mp['removes_prefixes'])
                or not all(isinstance(mp[k], str) and mp[k] for k in ('fields_cite', 'causes_cite', 'removes_cite', 'count_cite', 'limit', 'why'))):
            raise ValueError('maintenance_pass: keys %s; product a hex commit; equal_fields exactly %s; causes a non-empty subset of %s; '
                             'removes_prefixes directories ("<name>/"); the cites, limit and why non-empty'
                             % (sorted(MAINTENANCE_KEYS), list(MAINTENANCE_EQUAL), sorted(set(BACKGROUND_HEAD_CAUSES) - {RETIRE_CAUSE})))
        _maintenance = dict(mp)
    _format_level = None
    fl = checks.get('format_level')
    if fl is not None:
        fins = fl.get('finalize_verbs') if isinstance(fl, dict) else None
        if (not isinstance(fl, dict) or set(fl) != FORMAT_LEVEL_KEYS
                or not all(isinstance(fl[k], str) and fl[k] for k in ('verb', 'part', 'v11_field', 'behind_field', 'master_verb', 'master_part', 'cite', 'why'))
                or not isinstance(fins, list) or not fins or not all(isinstance(v, str) and v for v in fins)):
            raise ValueError('format_level: keys %s; verb, part, the two fields, master_verb, master_part, cite and why non-empty strings; finalize_verbs a non-empty list of verbs'
                             % sorted(FORMAT_LEVEL_KEYS))
        _format_level = dict(fl, finalize_verbs=frozenset(fins))
    _restart_allow = {}
    for r in (checks.get('observation') or {}).get('across_master_restart') or []:
        extra = set(r) - RESTART_ALLOW_KEYS
        if extra or not isinstance(r.get('ttl_seconds'), int) or not isinstance(r.get('slack_seconds'), int) or r['ttl_seconds'] <= 0 or r['slack_seconds'] < 0:
            raise ValueError('across_master_restart row %r: keys %s outside %s, or a ttl/slack that is not a non-negative int' % (r.get('fact'), sorted(extra), sorted(RESTART_ALLOW_KEYS)))
        by, skew = r.get('no_restart_by_format_level'), r.get('skew_seconds')
        factors = {}
        if isinstance(by, dict) and set(by) == {str(lv) for lv in FORMAT_LEVELS}:
            for lv in FORMAT_LEVELS:
                e = by[str(lv)]
                f = e.get('ttl_factor') if isinstance(e, dict) else None
                if isinstance(e, dict) and set(e) == RESTART_LEVEL_KEYS and isinstance(f, (int, float)) and not isinstance(f, bool) and f > 0 and e['cite']:
                    factors[lv] = f
        if (len(factors) != len(FORMAT_LEVELS)
                or not isinstance(skew, int) or isinstance(skew, bool) or skew <= 0 or not r.get('skew_cite')
                or not r.get('validity') or not r.get('expired_state')):
            raise ValueError('across_master_restart row %r: its no_restart_by_format_level (each of the levels %s: {ttl_factor: a positive number, cite}), '
                             'its validity field, its expired_state, its skew_seconds (a positive int) and skew_cite' % (r.get('fact'), ', '.join(map(str, FORMAT_LEVELS))))
        states = r.get('states')
        if not r.get('state_field') or not isinstance(states, list) or not states:
            raise ValueError('across_master_restart row %r: its state_field and its states' % r.get('fact'))
        renews = {}
        for st in states:
            if set(st) - RESTART_STATE_KEYS or not isinstance(st.get('renews'), bool) or not st.get('state') or not st.get('cite') or st['state'] in renews:
                raise ValueError('across_master_restart row %r: state %r: {state, renews (true or false), cite}, once each' % (r.get('fact'), st))
            renews[st['state']] = st['renews']
        if r['expired_state'] not in renews or renews[r['expired_state']]:
            raise ValueError('across_master_restart row %r: expired_state %r is not one of its states that does not renew' % (r.get('fact'), r['expired_state']))
        rsteps = set()
        for st in r.get('restart_steps') or []:
            if (not isinstance(st, dict) or set(st) != RESTART_STEP_KEYS or not st['cite'] or not st['why'] or st['from'] not in renews
                    or st['to'] not in renews or renews[st['from']] or (renews[st['to']] and st['from'] != r['expired_state']) or st['from'] == st['to']):
                raise ValueError('across_master_restart row %r: restart step %r: {from, to, cite, why}, two different states, the first one that does '
                                 'not renew, the second one too unless the first is the expired state (a run-out lease the restart re-arms)' % (r.get('fact'), st))
            rsteps.add((st['from'], st['to']))
        _restart_allow[r['fact']] = {
            'ttl': r['ttl_seconds'] * 10**9, 'slack': r['slack_seconds'] * 10**9, 'field': r['state_field'], 'renews': renews,
            'extend': {lv: int(round(f * r['ttl_seconds'] * 10**9)) for lv, f in factors.items()}, 'validity': r['validity'],
            'expired': r['expired_state'], 'skew': skew * 10**9, 'skew_cite': r['skew_cite'], 'restart_steps': rsteps}


# The description's actions (product/actions.json): {action: (verb, each,
# {record arg: the param its template names, or ITEM, or SUBJECT}, the param
# naming the recorded volume or SUBJECT)}. An action with "each" records one
# invocation per item of that param ({{item}}); {{volume.name}} is the
# follow-up's subject (SUBJECT).
_actions = {}
ITEM = object()
SUBJECT = object()


def _template_source(t):
    """The param a record template names, ITEM, SUBJECT, or None."""
    if not isinstance(t, str):
        return None
    if t == '{{volume.name}}':
        return SUBJECT
    m = re.fullmatch(r'\{\{(\w+)\}\}', t)
    if not m:
        return None
    return ITEM if m.group(1) == 'item' else m.group(1)


def bind_product_dir(product_dir):
    """Read the actions of the description next to checks.json. The block
    reader needs them (followup_calls): a missing actions.json is an error,
    never an empty set. Also the code of restore's refused foreign-source
    row (outcomes.json, restore_source_not_own: one definition), which
    replay_refusals reads."""
    global _actions, _restore_refusal_code
    _actions = {}
    _restore_refusal_code = None
    _first_observation.clear()
    del _not_sent[:]
    po = os.path.join(product_dir, 'outcomes.json')
    if os.path.exists(po):
        with open(po, encoding='utf-8') as fh:
            for r in json.load(fh).get('rows', []):
                if r.get('action') == 'restore' and r.get('code') == 'restore_source_not_own' and r.get('outcome') == 'refused':
                    _restore_refusal_code = r['code']
                if r.get('placement') == 'first_observation' and r.get('outcome') == 'unknown':
                    _first_observation.add((r['action'], r['code']))
                if r.get('placement') == 'not_sent' and r.get('outcome') == 'unknown' and r.get('message_contains'):
                    _not_sent.append((r['action'], r['code'], r['message_contains'], r.get('path', '')))
    p = os.path.join(product_dir, 'actions.json')
    if not os.path.exists(p):
        raise ValueError('%s: no actions.json: the block reader cannot resolve the follow-ups of a store fault' % product_dir)
    with open(p, encoding='utf-8') as fh:
        doc = json.load(fh)
    for a in doc.get('actions', []):
        args = {}
        rec = a.get('record') or {}
        for k, v in (rec.get('args') or {}).items():
            src = _template_source(v.get('template') if isinstance(v, dict) else v)
            if src is not None:
                args[k] = src
        vol = rec.get('volume')
        vol = _template_source(vol.get('template') if isinstance(vol, dict) else vol) if vol is not None else SUBJECT
        _actions[a['action']] = (a.get('verb'), a.get('each'), args, SUBJECT if vol in (None, ITEM) else vol)


def followup_calls(fu):
    """The invocations a store pause's follow-up {action, volume, params}
    makes, as the description records them: one per item of its "each"
    param (a read or a write: one per lba), else one; each (verb, the
    volume the invocation is recorded on (a restore: its target), {record
    arg: the value the follow-up's param, or its subject, gives it}). None
    when the
    action is not in the description (or no description was read): the
    follow-up cannot be resolved, and the checker FAILS that evidence."""
    a = _actions.get(fu.get('action'))
    if a is None or not a[0]:
        return None
    verb, each, args, volsrc = a
    params = fu.get('params') or {}
    subject = fu.get('volume') or ''
    items = str(params.get(each, '')).split() if each else [None]
    if volsrc is SUBJECT:
        vol = subject
    elif volsrc in params:
        vol = str(params[volsrc])
    else:
        return None   # the recorded volume is a param the follow-up does not give: unresolved
    out = []
    for item in items:
        want = {}
        for k, src in args.items():
            if src is ITEM:
                want[k] = item
            elif src is SUBJECT:
                want[k] = subject
            elif src in params:
                want[k] = str(params[src])
        out.append((verb, vol, want))
    return out


# The store verify (`sw-block ops chunk verify`, actions.json v3_op_verify
# and v3_op_verify_orphans): its answer is one JSON object on stdout
# (cmd/sw-block/chunk_verify.go verifyJSON; core/frontend/chunkstore/layout/
# verify.go VerifyResult: Complete, Incomplete, Roots, Segments, Chunks,
# ChunksZero, OrphansChecked, MasterIdentityChecked, Findings [{Class, Path,
# Detail}]); exit 0 clean, 3 findings, 1 incomplete, 2 usage.
VERIFY_VERBS = ('verify', 'verify_orphans')
VERIFY_FIELDS = {'Complete': bool, 'Incomplete': str, 'Roots': int, 'Segments': int, 'Chunks': int, 'ChunksZero': int,
                 'OrphansChecked': bool, 'Findings': list}
VERIFY_FINDING = ('Class', 'Path', 'Detail')


def verify_result(obs):
    """(state, why) of a recorded verify: 'clean', 'findings' (each named) or
    'unknown' (not evidence: incomplete, undecodable, or exit and result
    disagreeing). The text is decoded as the command's typed result."""
    v = (obs.get('result') or {}).get('verify')
    if not isinstance(v, dict) or not isinstance(v.get('exit'), int) or isinstance(v.get('exit'), bool):
        return 'unknown', 'no verify answer recorded'
    text = v.get('text')
    if isinstance(text, list):
        text = '\n'.join(str(x) for x in text)
    try:
        res = json.loads(text or '')
    except ValueError as e:
        return 'unknown', 'the answer does not decode (exit %d): %s' % (v['exit'], e)
    if not isinstance(res, dict):
        return 'unknown', 'the answer is not an object'
    for k, t in VERIFY_FIELDS.items():
        if k not in res or not isinstance(res[k], t) or (t is int and isinstance(res[k], bool)):
            return 'unknown', 'the answer has no %s of its type' % k
    for f in res['Findings']:
        if not isinstance(f, dict) or not all(isinstance(f.get(k), str) for k in VERIFY_FINDING):
            return 'unknown', 'a finding is not {Class, Path, Detail}'
    code, findings = v['exit'], res['Findings']
    if code == 1 or not res['Complete']:
        return 'unknown', 'the pass did not complete (exit %d): %s' % (code, res['Incomplete'] or v.get('stderr'))
    if obs.get('verb') == 'verify_orphans' and not res['OrphansChecked']:
        return 'unknown', 'orphans were asked but not checked'
    if code == 0 and not findings:
        return 'clean', ''
    if code == 3 and findings:
        return 'findings', '%d finding(s): %s' % (len(findings), '; '.join('%s %s %s' % (f['Class'], f['Path'], f['Detail']) for f in findings[:10]))
    return 'unknown', 'exit %d disagrees with %d finding(s)' % (code, len(findings))


# --- write pause (WP) -------------------------------------------------------

# W, the write-pause budget: 4 ms plus one device flush of the dirty tail
# since the pre-barrier sync. Per cut, the guest write pause of its barrier
# (stats.barrierPauseNs) less the device sync inside that pause
# (stats.syncNs) must be at most WRITE_PAUSE_BUDGET_NS, for an idle cut and
# for a cut under load (the v1.1 cost table's write-pause budget, ruled
# before the release-gate run). A constant of the reviewed reader, never a
# checks.json row or a scenario parameter: no run can loosen it.
WRITE_PAUSE_BUDGET_NS = 4000000
WRITE_PAUSE_RULE = 'v1.1 cost table: the write-pause budget, 4 ms plus the in-pause device sync'

# The operations whose ok answer carries the barrier's pause: the cut
# (actions.json v3_op_cut: result_ok stats, the holder's ChunkCutStatsBody
# with barrierPauseNs, syncNs and, in later product builds,
# pauseCandidateOps). A snapshot's or a detach's answer records no stats.
WRITE_PAUSE_VERBS = ('cut',)

# The guest I/O operations: a cut with one of these in flight on its volume
# is a cut under load (actions.json: the kind device actions, the guest's
# writes, reads and flushes through the attached device).
GUEST_LOAD_VERBS = ('write', 'fill', 'read', 'flush')

# The fields of one cut's measurements: (the cut answer's stats key, the
# holder status LastCut field). The status struct (core/storage
# chunk_seam.go chunkCutStats) has no JSON tags; the answer's body
# (core/host/volume chunk_control.go ChunkCutStatsBody) mirrors it.
#   pause: the guest pause, from the capture barrier's Lock request to its
#          release
#   sync:  the device sync inside the pause, from the barrier lock to after
#          the sync (never the pre-barrier sync, preSyncNs, outside it)
#   ops:   per-candidate operations done while the guest was paused (0 when
#          the pause does O(1) work); absent in builds before it was added
WRITE_PAUSE_FIELDS = {'pause': ('barrierPauseNs', 'BarrierPauseNs'),
                      'sync': ('syncNs', 'SyncNs'),
                      'ops': ('pauseCandidateOps', 'PauseCandidateOps')}


def _pause(v, where):
    if _int(v) is None or v < 0:
        return None, '%s %r is not a count of nanoseconds' % (where, v)
    return v, ''


def _cut_reading(src, form, where):
    """{pause, pause_why, sync, sync_why, ops, ops_why} of one cut's
    measurements src (form 0: the answer's stats keys, 1: the status
    LastCut fields): each value as the product sent it, None with its why
    when src lacks the field or it is not a count."""
    out = {}
    for k, names in WRITE_PAUSE_FIELDS.items():
        name = names[form]
        if name not in src:
            out[k], out[k + '_why'] = None, '%s lacks %s' % (where, name)
            continue
        v, why = _pause(src[name], '%s.%s' % (where, name))
        if why and k == 'ops':
            why = why.replace('nanoseconds', 'operations')
        out[k], out[k + '_why'] = v, why
    return out


def _no_reading(why):
    return {'pause': None, 'pause_why': why, 'sync': None, 'sync_why': why, 'ops': None, 'ops_why': why}


def answer_pause(comp):
    """The barrier measurements of an ok WRITE_PAUSE_VERBS answer, as the
    product sent them (a noop cut's 0 too): {pause: stats.barrierPauseNs,
    sync: stats.syncNs, ops: stats.pauseCandidateOps}, each with its why
    (<name>_why, 'noop' for a noop cut's pause); a value is None, with why,
    when the answer lacks stats or the field, or the field is not a
    count."""
    res = comp.get('result') or {}
    stats = res.get('stats')
    if not isinstance(stats, dict):
        return _no_reading('the ok answer carries no stats')
    r = _cut_reading(stats, 0, 'stats')
    if r['pause'] is None and 'lacks' in r['pause_why']:
        r['pause_why'] = 'the ok answer\'s stats lack barrierPauseNs'
    elif r['pause'] is not None and res.get('noop') is True:
        r['pause_why'] = 'noop'
    return r


def observed_cut(obs):
    """The last cut an observation shows: (process, cut_seq, reading) from
    the holder's Chunk.Stats (chunk_stats: CutSeq, and LastCut's
    BarrierPauseNs, SyncNs and PauseCandidateOps as answer_pause reads the
    answer's) and the holder's process_id (None when the holder part is
    missing). A reading's value is None with its why when a cut was counted
    (CutSeq > 0) but LastCut or the field is missing or not a count; cut_seq
    0 (and no values) when the holder counted no cut yet. None when the
    observation holds no Chunk.Stats or no CutSeq."""
    res = obs.get('result') or {}
    st = res.get('chunk_stats')
    if not isinstance(st, dict):
        return None
    seq = _int(st.get('CutSeq'))
    if seq is None or seq < 0:
        return None
    h = res.get('holder')
    proc = h.get('process_id') if isinstance(h, dict) else None
    proc = proc if isinstance(proc, str) and proc else None
    if seq == 0:
        return proc, 0, _no_reading('no cut yet')
    last = st.get('LastCut')
    if not isinstance(last, dict):
        return proc, seq, _no_reading('CutSeq %d with no LastCut' % seq)
    return proc, seq, _cut_reading(last, 1, 'LastCut')
# --- resource growth (RG) ---------------------------------------------------

# The v3_sample_resources step (packs/v3block/sample_resources.go) records,
# every interval of a soak, one observe resource_sample per holder (kind
# holder: rss_bytes, heap_inuse_bytes, heap_sys_bytes from its status; fds
# and threads from /proc of its recorded pid; wal_retained_lsns, HeadLSN + 1 -
# RetainedLSN from its durable status (0 for an empty window): the WAL's occupancy, which the product
# exposes as LSNs, its ring a fixed region of the store file; and its store
# file's store_apparent_bytes and store_allocated_bytes) and one per volume
# (kind volume: objects under its store directory). A value not read is null,
# its why in the record's absent map: never a sample.
RESOURCE_SAMPLE_VERB = 'resource_sample'
_MiB = 1 << 20
# RG's series: (record kind, the field naming the series' owner, the series'
# name, the record field, the rule, its bound, the unit). Rule slope: the
# least-squares slope after the warm-up, per hour, above the bound together
# with a last 4 h window above every earlier one is UNBOUNDED. Rule drain: in
# every 4 h window the series comes back within the bound (a fraction of its
# range above its floor) at least once. The bounds are the soak's predicted
# slopes, twice over: RSS and heap in use 2 MiB/h, open FDs 2/h, OS threads
# 1/h, objects per volume 20/h (a slope rule FAILs only while the last 8 h
# still grow at half the bound); the WAL's span drains to within 10% of its
# range above its floor in every 4 h window.
RESOURCE_SERIES = (
    ('holder', 'holder', 'rss', 'rss_bytes', 'slope', 2 * _MiB, 'bytes'),
    ('holder', 'holder', 'heap_inuse', 'heap_inuse_bytes', 'slope', 2 * _MiB, 'bytes'),
    ('holder', 'holder', 'fds', 'fds', 'slope', 2, 'FDs'),
    ('holder', 'holder', 'threads', 'threads', 'slope', 1, 'threads'),
    ('holder', 'holder', 'wal', 'wal_retained_lsns', 'drain', 0.10, 'LSNs'),
    ('volume', 'volume', 'objects', 'objects', 'slope', 20, 'objects'),
)
# RG's conservation rule for a volume whose maintenance pass is off (derived
# from the code, 2026-12-09). The attach records the pass's interval
# (actions.json v3_op_attach record args chunk_maintenance_interval); "0" runs
# no pass, so no cleaning (seaweed-block provider_chunk.go:467-469) and the
# object store keeps every object it ever wrote: its objects grow by design
# and the objects slope does not judge it. Its listing is judged per sample
# window instead:
#   - LEAK: growth above what the holder logged as written (its cut-phase
#     lines' uploaded + root_writes + segment_writes, chunk_layer.go:1664;
#     upper bounds: EnsureObject counts a reused content-named entry too,
#     layout/objects.go:51-56), plus one operation receipt per snapshot or
#     snapshot_delete request invoked (snapshot_operation_index.go:60-68; a
#     retain is a HEAD transition and writes none, retain_b.go:163), plus the
#     fixed records' constant over the run;
#   - REMOVAL: the count below the window's start (nothing removes an object
#     with the pass off);
#   - SHORTFALL: growth below one per snapshot request answered ok inside the
#     window (its receipt is never a reused name; a delete on the older name
#     route writes none, chunk_control.go:1155-1158).
# The product deletes an old receipt once it holds receipt_trim of them
# (core/host/volume/snapshot_operation.go:17 snapshotOperationQueueLimit):
# from the volume's receipt_trim-th receipt request on, a fall or a
# shortfall is no evidence, and REMOVAL and SHORTFALL are not judged.
# A window holding a completed delete is not judged on the leak side: its
# intent pages are logged nowhere.
RESOURCE_CONSERVED = {
    'series': 'objects',
    'attach_verb': 'attach', 'attach_arg': 'chunk_maintenance_interval', 'attach_off': '0',
    'receipt_verbs': ('snapshot', 'snapshot_delete'),
    'floor_verbs': ('snapshot',),
    'receipt_trim': 4096,
    # A snapshot delete writes its receipt only on a version-1 HEAD; on a
    # version-0 HEAD it is v1.0's name-only delete and writes none
    # (core/host/volume/chunk_control.go:1155-1158, core/frontend/chunkstore/
    # snapshot_delete_target.go:10-17). The pass-on objects rule subtracts a
    # delete only when the volume's latest observation before its invoke shows
    # that head version; a snapshot writes one changed image or not.
    'receipt_min_version': {'snapshot_delete': 1},
    'version_field': 'head_version',
    'intent_verbs': ('snapshot_delete',),
    'log_line': r'^(\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2})(?:\.\d+)? .*storage: cut phases .*\bvolume="([^"]*)"',
    'log_counts': ('uploaded', 'root_writes', 'segment_writes'),
    # The fixed records written after the sampler's first sample, over the
    # whole run: VOLUME and HEAD precede it (the create), RETENTION is
    # rewritten in place; 2 is the stated slack for a first RETENTION and a
    # first delete list page.
    'fixed': 2,
}
# A holder's store file is never allocated beyond its apparent size and one
# filesystem block (a size not block-aligned allocates its last block whole):
# (record kind, the owner field, the allocated field, the apparent field, the
# field of the filesystem's block size, the block size assumed when the sample
# records none).
RESOURCE_CAP = ('holder', 'holder', 'store_allocated_bytes', 'store_apparent_bytes', 'store_block_bytes', 4096)
# A holder's series is ONE process lifetime: its name and the identity the
# sampler verified (pid and start time). A restart starts a new series, with
# its own warm-up: a growth one restart resets is judged per lifetime.
RESOURCE_LIFETIME = {'holder': ('pid', 'start'), 'master': ('pid', 'start')}
# The owners' evidence: a sample's state says what the sampler saw (a holder
# active, stopped or unread; a volume active, absent or unread), and unread
# lists an active sample's values null because a read failed. Every active
# lifetime owes each of its kind's series and cap values; a positively
# stopped or absent owner owes nothing. A sample without a state (an older
# record) is active when it names its lifetime (holder) or holds its value
# (volume), and its nulls are unread.
RESOURCE_STATE_FIELD, RESOURCE_UNREAD_FIELD = 'state', 'unread'
# The samples read from the shared backend store, by record kind: a volume's
# listing goes through the filer's HTTP listing (sample_resources.go volume:
# listDirs and listFiles, ops.go:1027-1070), the process a store fault with
# scope shared_backend pauses, so such a declared window fails it by design
# and RG owes no listing unread inside it. A holder's identity is not among
# them: proc_peak.py reads it from the ownership ledger and the holder's
# status address (sample_resources.go:916-937), not from the store.
RESOURCE_STORE_READS = ('volume',)
# The sampler's end record: how it stopped (until: every activity it waited
# for wrote its end record; duration or context: a cap ended it first) and
# the verbs it waited for. A cap that ends the soak leaves RG unable to vouch
# for the window: RG says capped and never PASSes. An activity's end record
# whose stopped_by is one of RESOURCE_CAPPED_STOPS was ended by its own hard
# bound (v3_op_session: "the session bound"). Every such record from the
# sampler's start record (RESOURCE_START_VERB) on is one it waited for, and
# any one of them stopped by a hard bound caps the soak, whatever record of
# the same verb follows; a history without a start record is judged whole.
RESOURCE_END_VERB = 'resource_sampling_end'
RESOURCE_START_VERB = 'resource_sampling_start'
# The sampler's enumeration of the holders (the run's ownership ledger): a
# sample of this kind records a sweep whose enumeration failed. A run whose
# enumeration went unread in more than RG's tolerated fraction of its sweeps
# is not covered (the holders it could not name are owed too).
RESOURCE_ENUMERATION_KIND = 'ledger'
RESOURCE_CAPPED_STOPS = ('the session bound',)
# What the sampler does not sample, each with why: a growth there goes
# unseen, and RG names it "not covered by this run".
# The run's load, read beside RG's series (a flat series is evidence of a
# plateau only under load comparable to its early hours): per hour, by
# kind, (kind, record kind, verb): the generator's operations (every
# product operation invoked, but on a session's volume: the session's own
# checkpoints are its cycles), the session's steps and its checkpoint
# cycles. A record names its volume; one without counts run-wide only.
RESOURCE_LOAD_KINDS = (
    ('gen_ops', 'invoke', None),
    ('session_steps', 'observe', 'session_step'),
    ('checkpoint_cycles', 'observe', 'checkpoint_cycle'),
)
# RG-IDLE: a volume's objects series whose volume had no operation across
# its whole late window is judged by net zero growth (history_check
# _rg_idle). An operation is any record naming the volume except these
# reads, which never change its store: the sampler's own sample, the
# generator's step record (the action it draws writes its own records,
# which count) and a store observation (v3_op_observe lists the store's
# directories and files, read only). A record names a volume in any role
# (history_check _rg_idle_spans): its volume field, an argument that is the
# volume's name, or one naming a snapshot the volume's snapshot invoke took
# (snapshot_verbs, args name), as a restore names its source. A volume's
# objects series with a delete (delete_verb, any answer) in its late window
# is excluded from RG and counted (history_check rg: excluded: late delete).
RESOURCE_IDLE = {'series': 'objects', 'reads': ('resource_sample', 'gen_step', 'observe'), 'snapshot_verbs': ('snapshot',), 'delete_verb': 'delete'}
# A session on a volume: the observe verbs of its records there (their
# span, first to last, is its activity on that volume). Its invokes there
# are told by what the records carry, never by the volume alone: a
# RESOURCE_SESSION_NAMED_OPS invoke is the session's when its args name a
# checkpoint one of its checkpoint_cycle records names; a retain invoke is
# the session's when a later retention record of its claims it
# (RESOURCE_SESSION_RETAIN: the retain verb, the record's verb, field and
# value). Every other invoke is the generator's (gen_ops), but a named op
# without a name, or an unclaimed retain, during the session's span: whose
# it is cannot be told, and that load is ambiguous (a series held to it is
# UNKNOWN).
RESOURCE_SESSION_VERBS = ('session_isolation', 'session_inputs', 'session_step', 'checkpoint_cycle', 'checkpoint_skipped',
                          'checkpoint_retire', 'session_tree', 'session_end')
RESOURCE_SESSION_NAMED_OPS = ('snapshot', 'snapshot_delete')
RESOURCE_SESSION_RETAIN = ('retain', 'checkpoint_retire', 'retirement_path', 'retention')
# A session's checkpoint cycle binds its own invokes: it runs from its
# guest sync (RESOURCE_SESSION_SYNC: the session_step whose field names
# the checkpoint) to its checkpoint_cycle record naming it
# (RESOURCE_SESSION_CYCLE: the verb, the name field, the outcome field and
# the outcome of a cycle that invoked no snapshot). Within it, on its
# volume, the cycle claims its snapshot (the first snapshot invoke named
# for its checkpoint), each retention record of its claims the latest
# retain invoke before it, and each delete-fallback record of its
# (RESOURCE_SESSION_DELETE: the delete verb, the retirement path, the field
# naming the deleted checkpoint) the latest snapshot_delete of that name.
RESOURCE_SESSION_SYNC = ('session_step', 'checkpoint')
RESOURCE_SESSION_CYCLE = ('checkpoint_cycle', 'name', 'outcome', 'incomplete')
RESOURCE_SESSION_DELETE = ('snapshot_delete', 'delete-fallback', 'name')
RESOURCE_NOT_SAMPLED = (
    ('blockmaster', 'its RSS and its authority store\'s bytes are sampled and reported with their slopes, never judged: in a run '
                    'with master outages it restarts every few minutes, so no incarnation could be judged'),
)
# Reported, never judged: series RG records with their slope (the whole
# span after the warm-up, and the last RG_LATE_H) in coverage.reported, and
# never turns into a verdict. (record kind, the owner field, [(series
# name, record field, unit, per process lifetime)]): the blockmaster's RSS
# (one series per lifetime: pid and start) and its durable stores' bytes on
# disk, apparent and allocated (one series across its restarts: the stores
# outlive the process).
RESOURCE_REPORTED = (
    ('master', 'name', (('rss', 'rss_bytes', 'bytes', True),
                        ('authority_apparent', 'authority_apparent_bytes', 'bytes', False),
                        ('authority_allocated', 'authority_allocated_bytes', 'bytes', False))),
)


# --- named product tests (GT) ----------------------------------------------

# The v3_go_test step (packs/v3block/gotest.go) runs each named test of a
# product package count times, each run its own process of the package's
# test binary, and reads each run from go tool test2json's events: one
# observe go_test_run per run as it ends, then one observe go_test, the
# step's summary (the product commit, the go version and, per test, every
# run). A run's outcome is the step's reading of the test's own terminal
# event, its exit status and its wall time: pass only with the test's pass
# event and exit 0.
GO_TEST_VERB = 'go_test'
GO_TEST_RUN_VERB = 'go_test_run'
GO_TEST_OUTCOMES = ('pass', 'fail', 'skip', 'timeout', 'unknown')
GO_TEST_PASS = 'pass'


def _go_run_problem(run):
    """Why a recorded run cannot be read ('' when it can)."""
    if not isinstance(run, dict):
        return 'a run that is not a record: %r' % (run,)
    if _int(run.get('n')) is None:
        return 'a run without its number n'
    if run.get('outcome') not in GO_TEST_OUTCOMES:
        return 'run %d outcome %r is not one of %s' % (run['n'], run.get('outcome'), ', '.join(GO_TEST_OUTCOMES))
    return ''


def go_test_tests(obs):
    """([{test, asked, runs, listed, problems}], why) of a go_test summary:
    per named test the count asked (the test's own asked, else the step's
    count), its readable runs, the run count the record states (listed) and
    what the record contradicts in itself (a stated count that is not the
    runs listed, a run that cannot be read, a run number twice). why is
    non-empty, and the list empty, when the record lists no tests."""
    res = obs.get('result') or {}
    tests = res.get('tests')
    if not isinstance(tests, list) or not tests:
        return [], 'the record lists no tests'
    out = []
    for t in tests:
        if not isinstance(t, dict) or not isinstance(t.get('test'), str) or not t['test']:
            return [], 'a test entry without its name: %r' % (t,)
        asked = _int(t.get('asked'))
        if asked is None:
            asked = _int(res.get('count'))
        per = t.get('per_run')
        problems = []
        if asked is None or asked < 1:
            problems.append('no count asked')
            asked = 0
        if not isinstance(per, list):
            problems.append('no list of runs')
            per = []
        runs, seen = [], set()
        for r in per:
            why = _go_run_problem(r)
            if why:
                problems.append(why)
                continue
            if r['n'] in seen:
                problems.append('run %d listed twice' % r['n'])
            seen.add(r['n'])
            runs.append(r)
        listed = _int(t.get('runs'))
        if listed != len(per):
            problems.append('the record records %s runs and lists %d' % (t.get('runs'), len(per)))
        out.append({'test': t['test'], 'asked': asked, 'runs': runs, 'listed': listed, 'problems': problems})
    return out, ''


def go_test_run_of(obs):
    """(group, test, asked, run) of a go_test_run record; None when it is
    not one or cannot be read."""
    res = obs.get('result') or {}
    run = res.get('run')
    if obs.get('verb') != GO_TEST_RUN_VERB or not isinstance(res.get('test'), str) or _go_run_problem(run):
        return None
    return res.get('group'), res['test'], _int(res.get('asked')) or 0, run


def go_test_error(run):
    """A run's first error line as the step recorded it (the test's first
    located testing line of a fail, its first panic line of a timeout or an
    unknown); else the step's reason; else the last output line kept."""
    for k in ('error_line', 'reason'):
        v = run.get(k)
        if isinstance(v, str) and v.strip():
            return v.strip()
    tail = run.get('tail')
    if isinstance(tail, list) and tail and isinstance(tail[-1], str):
        return tail[-1].strip()
    return 'no output recorded'


# --- observation -----------------------------------------------------------

def _head(res):
    head = res.get('head')
    if isinstance(head, dict) and isinstance(head.get('gen'), int) and not isinstance(head.get('gen'), bool):
        return 'ok', ('head', head.get('gen'), head.get('epoch'), head.get('holder'), head.get('state'))
    if isinstance(res.get('show_error'), dict):
        return 'ok', ('show_error', res['show_error'].get('code'))
    if head is not None:
        return 'bad', 'HEAD %r' % (head,)
    return None


def _snapshots(res):
    # HEAD's snapshot names; a volume whose show answered an error code has no
    # HEAD and so no snapshots, a state like any other.
    if isinstance(res.get('snapshots'), list):
        return 'ok', tuple(sorted(res['snapshots']))
    if isinstance(res.get('show_error'), dict) and 'snapshots_error' in res:
        return 'ok', ('no HEAD',)
    if 'snapshots_error' in res:
        return 'bad', res['snapshots_error']
    return None


# `ops workspace show` (cmd/sw-block/workspace_show.go at read_at) prints one
# "key: value" fact per line. These keys it always prints, in this order of
# lines; then zero or more "move:" and "binding:" lines.
WORKSPACE_KEYS = ('volume', 'replica', 'epoch', 'lease state', 'holder', 'recorded ACK', 'host')
# Dropped: the line keyed "lease expiry_ns" also carries "host validity_ns at
# query"; the expiry moves at every renewal and the validity counts down at
# every query, so two queries with nothing between them differ there. Not a
# state a refusal can change (listed in checks.json observation.ignored). The
# line must have exactly this shape, or the text is not comparable.
WORKSPACE_DROPPED = {'lease expiry_ns': re.compile(r'lease expiry_ns: -?\d+; host validity_ns at query: -?\d+')}
WORKSPACE_DROPPED_FIELDS = ('lease expiry_ns', 'host validity_ns at query')


class Workspace(tuple):
    """A workspace answer's compared value, (exit, facts): equal as that tuple.
    `clock` carries what is kept but not compared: the dropped fields, by
    name, the observation's reading window (from_ns, at_ns) and the
    reading's end in wall time (end_wall_ns, None when neither the record
    nor a fit gives it); a time_derived step and the lease rule read them
    (same_part)."""
    clock = None


def workspace_clock(text):
    """The dropped line's fields {name: int}, or {} when it is absent."""
    lines = text.splitlines() if isinstance(text, str) else text
    for line in lines or ():
        if isinstance(line, str) and WORKSPACE_DROPPED['lease expiry_ns'].fullmatch(line):
            nums = re.findall(r'-?\d+', line)
            return dict(zip(WORKSPACE_DROPPED_FIELDS, map(int, nums)))
    return {}


def workspace_facts(text):
    """The stable facts of a workspace answer printed with exit 0: a tuple of
    (key, value) per line, in order, without the dropped line; or None when
    the text is not in that shape (a line with no "key: value", a dropped
    line of another shape, or a fact the product always prints missing)."""
    lines = text.splitlines() if isinstance(text, str) else text
    if not isinstance(lines, list) or not all(isinstance(x, str) for x in lines):
        return None
    facts = []
    for line in lines:
        if not line.strip():
            continue
        key, sep, value = line.partition(': ')
        if not sep or not key.strip():
            return None
        if key in WORKSPACE_DROPPED:
            if not WORKSPACE_DROPPED[key].fullmatch(line):
                return None
            continue
        facts.append((key, value))
    if not set(WORKSPACE_KEYS) <= {k for k, _ in facts}:
        return None
    return tuple(facts)


def _workspace(res):
    ws = res.get('workspace')
    if not isinstance(ws, dict):
        return None
    if ws.get('exit') != 0:
        # A failed show prints its error on stderr; what was recorded (stdout)
        # is compared as it stands, with the exit status.
        return 'ok', (ws.get('exit'), ws.get('text') if not isinstance(ws.get('text'), list) else tuple(ws['text']))
    facts = workspace_facts(ws.get('text'))
    if facts is None:
        return 'bad', 'workspace text not in its "key: value" shape: %r' % (ws.get('text'),)
    v = Workspace((0, facts))
    v.clock = workspace_clock(ws.get('text'))
    return 'ok', v


def _listing(part, err):
    def read(res):
        if isinstance(res.get(part), list):
            return 'ok', tuple(sorted(res[part]))
        if err in res:
            return 'bad', res.get(err)
        return None
    return read


READERS = {'head': _head, 'snapshots': _snapshots, 'workspace': _workspace,
           'dirs': _listing('dirs', 'dirs_error'), 'files': _listing('files', 'listing_error')}


def _int(v):
    return v if isinstance(v, int) and not isinstance(v, bool) else None


def reading_end_wall(obs, wall_fit=None):
    """The reading's end in wall time (ns): from_wall_ns + (mono_ns -
    from_mono_ns) when the record carries both starts; else mono_ns + the
    history's fitted offset (wall_fit) when there is one; else None."""
    fw, frm, at = _int(obs.get('from_wall_ns')), _int(obs.get('from_mono_ns')), _int(obs.get('mono_ns'))
    if fw is not None and frm is not None and at is not None:
        return fw + (at - frm)
    if wall_fit is not None and at is not None:
        return at + wall_fit
    return None


def barrier_floor_mono(obs):
    """The earliest a forced move of the observed volume can be admitted, on
    the history's clock (ns), from this observation's printed lease: its
    expiry (wall) + the full skew (a forced move waits the whole bound:
    core/authority/workspace.go:477-490 at 0dda54c, cmd/blockmaster/
    main.go:138), put on the history's clock by the observation's own wall
    and monotonic times. A renewal after this observation only moves the
    expiry later, so this is a floor. None when the lease, the skew row or
    the clock relation is missing."""
    ws = (obs.get('result') or {}).get('workspace')
    if not isinstance(ws, dict) or ws.get('exit') != 0 or not _restart_allow:
        return None
    end, at = reading_end_wall(obs), _int(obs.get('mono_ns'))
    if end is None or at is None:
        return None
    fact, row = next(iter(_restart_allow.items()))
    expiry = workspace_clock(ws.get('text')).get(fact)
    if expiry is None:
        return None
    return expiry + row['skew'] - (end - at)


def observed_position(obs):
    """HEAD's Position (the published LSN) an observation shows
    (head_diag.position), or None."""
    hd = (obs.get('result') or {}).get('head_diag')
    return hd.get('position') if isinstance(hd, dict) and _int(hd.get('position')) is not None else None


def observed_epoch(obs):
    """The HEAD epoch an observation shows, or None."""
    head = (obs.get('result') or {}).get('head')
    return head.get('epoch') if isinstance(head, dict) and _int(head.get('epoch')) is not None else None


def observed_holder(obs):
    """The HEAD holder an observation shows (<server id>/<replica id>), or None."""
    head = (obs.get('result') or {}).get('head')
    return head.get('holder') if isinstance(head, dict) and isinstance(head.get('holder'), str) and head.get('holder') else None


def observed_root(obs):
    """(recorded, root): HEAD's Current (the image's root) an observation
    shows in head_diag.current, None for an empty image; (False, None) when
    it records none."""
    hd = (obs.get('result') or {}).get('head_diag')
    if isinstance(hd, dict) and 'current' in hd:
        return True, hd['current']
    return False, None


def attach_writes(obs, attach, census):
    """The HEAD writes an observed holder counted under its attach causes,
    from the observation's holder field (/status/durable HeadWrites and
    UnknownOutcome, since its catalog started; product #732). attach: the
    causes of the holder's claim at attach; census: every cause the product
    names (checks.json net_cut attach_causes, write_causes). Returns
    ('counted', total, text) when the counters are recorded as non-negative
    integers, every moved cause is a census cause and an attach cause, and
    no unknown-outcome count moved; else ('unknown', why)."""
    h = (obs.get('result') or {}).get('holder')
    if not isinstance(h, dict):
        return 'unknown', 'its HEAD-write counters are not recorded (observation seq %d)' % obs['seq']
    for key in ('head_writes', 'unknown_outcome'):
        cs = h.get(key)
        if not isinstance(cs, dict):
            return 'unknown', 'its %s counters are not recorded (observation seq %d)' % (key, obs['seq'])
        bad = sorted(c for c, n in cs.items() if _int(n) is None or n < 0)
        if bad:
            return 'unknown', 'its %s counters %s are not non-negative integers (observation seq %d)' % (key, ', '.join('%s=%r' % (c, cs[c]) for c in bad), obs['seq'])
        strange = sorted(c for c, n in cs.items() if n and c not in census)
        if strange:
            return 'unknown', 'its %s counters name a cause the census does not (%s; observation seq %d): not counted' % (key, ', '.join(strange), obs['seq'])
    unknown = sorted(c for c, n in h['unknown_outcome'].items() if n)
    if unknown:
        return 'unknown', 'unknown-outcome HEAD writes counted (%s; observation seq %d): whether they persisted is not known' % (', '.join(unknown), obs['seq'])
    writes = {c: n for c, n in h['head_writes'].items() if n}
    other = sorted(c for c in writes if c not in attach)
    if other:
        return 'unknown', 'causes other than its attach moved (%s; observation seq %d)' % (', '.join('%s %d' % (c, writes[c]) for c in other), obs['seq'])
    return 'counted', sum(writes.values()), ', '.join('%s %d' % (c, n) for c, n in sorted(writes.items())) or 'nothing'


MASTER_LEVEL_LINE = re.compile(r'format level ([01])')


def master_format_level(obs):
    """The cluster's format level the master answered (0 or 1), or None: an
    observation of checks.json format_level's master_verb whose master_part
    is {exit 0, text: exactly one line "format level N"}, the whole answer
    of `sw-block cluster format-level` (cmd/sw-block/cluster_format.go:64-84:
    that line and exit 0, else exit 1 or 2 with nothing on stdout). Any other
    shape, exit or line is no evidence."""
    fl = _format_level
    if fl is None or obs.get('kind') not in (None, 'observe') or obs.get('verb') != fl['master_verb']:
        return None
    a = (obs.get('result') or {}).get(fl['master_part'])
    if not isinstance(a, dict) or a.get('exit') != 0 or isinstance(a.get('exit'), bool):
        return None
    text = a.get('text')
    if not isinstance(text, list) or len([x for x in text if x != '']) != 1 or not isinstance(text[0], str):
        return None
    m = MASTER_LEVEL_LINE.fullmatch(text[0])
    return int(m.group(1)) if m else None


def format_levels(recs):
    """seq -> (the cluster's format level at that record, or None, why).

    The level only rises, and only by a finalize (checks.json format_level
    cite); a finalize's span is its invocation to its completion (to the
    end when it never completed), and a refused one changes nothing. The
    evidence: the master's own answer (master_format_level), the level at
    some moment of its reading, which began after the last record stamped
    before its from_mono_ns (its record comes when the read ends; with no
    from_mono_ns it counts as a holder's); a holder's attach level (attach_level, on an
    observation of format_level's verb) and
    its latest assignment's level (assigned_level), each the master's level
    at some moment at or before its record. Then:
      - level 1 shown at record S holds at every T >= S, and at T < S when
        no finalize's span reaches into (T, S];
      - the master's level 0 read after record B (the last record before
        its reading began) holds at every T <= B, and at T > B when no
        finalize's span reaches into (B, T]: a finalize overlapping the
        reading may have raised the level before the answer was recorded;
      - a holder's level 0 at S holds at T when no finalize began at or
        before T (its moment is unknown, at or before S);
    both levels holding at T is no level (they contradict), neither is no
    level.

    The rows keyed on the level read it here, and with no level they keep a
    verdict only where both levels give the same one (restart_expiry; the
    checker's level_terms for master_barrier): within the bound at both
    levels holds, past it at both is a violation, between the two is never
    a PASS (not compared, UNKNOWN or not judged)."""
    fl = _format_level
    if fl is None:
        return lambda seq: (None, 'the description states no format_level')
    ev = []   # (seq, level, began, why): began, the last record before a master read began (None: not known)
    for r in recs:
        if r.get('kind') != 'observe':
            continue
        lv = master_format_level(r)
        if lv is not None:
            # The answer is recorded after the read ends: the level held at a
            # moment of the reading (from_mono_ns to mono_ns), so it is
            # placed after the last record stamped before the reading began.
            start = _int(r.get('from_mono_ns'))
            began = None
            if start is not None:
                began = max((x['seq'] for x in recs if x['seq'] < r['seq'] and _int(x.get('mono_ns')) is not None and x['mono_ns'] < start), default=0)
            ev.append((r['seq'], lv, began, 'the master answered level %d in its reading recorded at seq %d' % (lv, r['seq'])))
            continue
        got = attach_level(r) if r.get('verb') == fl['verb'] else None
        if got is not None:
            a = got[0]
            ev.append((r['seq'], a, None, 'a holder attached at level %d by seq %d' % (a, r['seq'])))
        g = assigned_level(r) if r.get('verb') == fl['verb'] else None
        if g is not None and g in (0, 1):
            ev.append((r['seq'], g, None, "a holder's latest assignment carried level %d by seq %d" % (g, r['seq'])))
    comp = {r['of']: r for r in recs if r.get('kind') == 'complete'}
    spans = []
    for r in recs:
        if r.get('kind') == 'invoke' and r.get('verb') in fl['finalize_verbs']:
            c = comp.get(r['seq'])
            if c is not None and c.get('outcome') == 'refused':
                continue
            spans.append((r['seq'], c['seq'] if c is not None else float('inf')))
    if not ev:
        return lambda seq: (None, "no record shows the format level (no master answer, no holder's %s and %s, no assignment level)"
                            % (fl['v11_field'], fl['behind_field']))

    def changed(a, b):
        """A finalize's span reaches into (a, b]."""
        return any(i <= b and c > a for i, c in spans)

    def at(t):
        says = {}
        for s, lv, began, why in ev:
            if lv == 1:
                ok = s <= t or not changed(t, s)
            elif began is not None:
                ok = t <= began or not changed(began, t)
            else:
                ok = not any(i <= t for i, _ in spans)
            if ok:
                says.setdefault(lv, why)
        if len(says) == 2:
            return None, 'both levels are shown for seq %d: %s; %s' % (t, says[0], says[1])
        if says:
            lv, why = next(iter(says.items()))
            return lv, 'level %d: %s' % (lv, why)
        return None, 'no evidence holds at seq %d across the finalize(s) at seq %s' % (t, ', '.join(str(i) for i, _ in spans))
    return at


def observed_gen(obs):
    """The HEAD generation an observation shows, or None."""
    head = (obs.get('result') or {}).get('head')
    return head.get('gen') if isinstance(head, dict) and _int(head.get('gen')) is not None else None


def wall_fit(observations):
    """For a history before from_wall_ns: its wall clock minus its own clock
    (ns), fitted from what the leases print. While a lease's validity at
    query lies strictly between 0 and the TTL it is not clamped, and the
    product computes it as expiry - skew/2 - now (checks.json
    across_master_restart validity, skew_cite): now = expiry - skew/2 -
    validity. The median over those observations of now - mono_ns (the
    record's stamp, just after the reading); None with no row, a history that
    records from_wall_ns (it needs no fit), or no such observation."""
    if not _restart_allow:
        return None
    row = next(iter(_restart_allow.values()))
    fact = next(iter(_restart_allow))
    offs = []
    for obs in observations:
        if _int(obs.get('from_wall_ns')) is not None:
            return None
        ws = (obs.get('result') or {}).get('workspace')
        if not isinstance(ws, dict) or ws.get('exit') != 0:
            continue
        c = workspace_clock(ws.get('text'))
        e, v, at = c.get(fact), c.get(row['validity']), _int(obs.get('mono_ns'))
        if e is None or v is None or at is None or not 0 < v < row['ttl']:
            continue
        offs.append(e - row['skew'] // 2 - v - at)
    return statistics.median_low(offs) if offs else None


def observed_state(obs, parts, wall_fit=None, level=None):
    """The comparable state of an observation: {part: value} for each part it
    records, and {part: why} for each part it records but cannot compare.
    `parts` is checks.json's observation.compared; a part this module cannot
    read is a KeyError (caught at load). wall_fit: the history's fitted wall
    offset (wall_fit()), used only when the record has no from_wall_ns.
    level: (the cluster's format level at this record or None, why), from
    format_levels; None: not known."""
    res = obs.get('result') or {}
    state, bad = {}, {}
    for part in parts:
        got = READERS[part](res)
        if got is None:
            continue
        if isinstance(got[1], Workspace):
            lv, lwhy = level if level is not None else (None, 'no format level read')
            got[1].clock = dict(got[1].clock, from_ns=_int(obs.get('from_mono_ns')), at_ns=_int(obs.get('mono_ns')),
                                end_wall_ns=reading_end_wall(obs, wall_fit), level=lv, level_why=lwhy)
        (state if got[0] == 'ok' else bad)[part] = got[1]
    return state, bad


def observation_findings(obs):
    """What one observation contradicts in itself: a lease printed in its
    expired state (the row's expired_state) whose printed expiry is after
    the reading's END in wall time + skew/2. Expired means no validity is
    left, validity = expiry - skew/2 - now (the row's skew_cite), so at the
    query expiry <= now + skew/2 <= the reading's end + skew/2. Needs the
    record's from_wall_ns: an observation without it is not checked (the
    fit is derived from the same printed validity, so it cannot judge it)."""
    end = reading_end_wall(obs)
    if end is None or not _restart_allow:
        return []
    ws = (obs.get('result') or {}).get('workspace')
    if not isinstance(ws, dict) or ws.get('exit') != 0:
        return []
    facts = workspace_facts(ws.get('text'))
    if facts is None:
        return []
    out = []
    for fact, row in _restart_allow.items():
        e = workspace_clock(ws.get('text')).get(fact)
        if dict(facts).get(row['field']) != row['expired'] or e is None:
            continue
        if e > end + row['skew'] // 2:
            out.append('observation seq %s of %s: lease state %s, but its printed expiry %d is %.3f s after the reading\'s end in wall time %d + skew/2 (%d s): '
                       'the lease was still valid at the query (%s)' % (obs.get('seq'), obs.get('volume') or '(no volume)', row['expired'], e,
                                                                       (e - end - row['skew'] // 2) / 1e9, end, row['skew'] // 2 // 10**9, row['skew_cite']))
    return out


def restart_expiry(before, after, restart_wall_ns):
    """The expiry of a lease in a state that does not renew (the row's
    states, renews false) in both observations (checks.json
    across_master_restart), keyed on the lease STATE, step or no step: True
    when it holds, False when it does not. It is MONOTONE: equal or later,
    never earlier. Across a master restart at restart_wall_ns it is at most
    the restart's wall time + ttl + slack (a lease the restart left never
    expiring is one that never takes its step). Across no restart (or a
    restart that records no wall time in a history that has the field) it
    is at most the later reading's end in wall time + the ttl factor of the
    cluster's format level at the later observation x ttl + slack (level 0:
    the extender's horizon, 1.5; level 1: the last grant's deadline, 1); with
    no end in wall time (no from_wall_ns and no fit) that ceiling is not
    checked, the order still is. With no format level known the ceiling
    holds when it holds at every level, fails when it fails at every level,
    and is UNDECIDED otherwise (never a pass on a level not shown). None
    when it is not compared: no row, a renewing state at either observation
    (granted), a state the row does not list, a value not recorded, or a
    master restart between in a history that records no restart's wall
    time at all (restart_wall_ns 'unrecorded': a history from before the
    field). Two pairs with a renewing state are compared (the C5 background
    form r0.1, rule 2): the expired state -> a renewing one listed in the
    row's restart_steps, across a master restart with its wall time
    recorded (the restart re-arms a run-out lease to its start + ttl), as
    above: monotone and at most the restart's wall time + ttl + slack;
    and a renewing state -> the expired state across such a restart, the
    later expiry not earlier and within the restart's window [wall time,
    wall time + ttl + slack] (2c: it only accepts; anything else is None,
    left to the rules above and the outage rule, unchanged)."""
    if not isinstance(before, Workspace) or not isinstance(after, Workspace) or restart_wall_ns == 'unrecorded':
        return None
    for fact, row in _restart_allow.items():
        bs, as_ = dict(before[1]).get(row['field']), dict(after[1]).get(row['field'])
        rearm = (bs == row['expired'] and row['renews'].get(as_) is True and (bs, as_) in row['restart_steps']
                 and isinstance(restart_wall_ns, int) and not isinstance(restart_wall_ns, bool))
        ran_out = (row['renews'].get(bs) is True and as_ == row['expired']
                   and isinstance(restart_wall_ns, int) and not isinstance(restart_wall_ns, bool))
        if not (rearm or ran_out) and (row['renews'].get(bs, True) or row['renews'].get(as_, True)):
            return None
        b, a = (before.clock or {}).get(fact), (after.clock or {}).get(fact)
        if b is None or a is None:
            return None
        if ran_out:
            return True if a >= b and restart_wall_ns <= a <= restart_wall_ns + row['ttl'] + row['slack'] else None
        if a < b:
            return False
        if restart_wall_ns is not None:
            return a <= restart_wall_ns + row['ttl'] + row['slack']
        end = (after.clock or {}).get('end_wall_ns')
        if end is None:
            return True
        lv = (after.clock or {}).get('level')
        if lv in row['extend']:
            return a <= end + row['extend'][lv] + row['slack']
        held = {a <= end + x + row['slack'] for x in row['extend'].values()}
        return held.pop() if len(held) == 1 else UNDECIDED
    return None


# restart_expiry's answer when the format level decides it and none is known.
UNDECIDED = 'undecided'


def undecided_why(part, before, after, restart_wall_ns=None):
    """Why same_part could not decide this pair (it returned None), or None."""
    if part != 'workspace' or restart_expiry(before, after, restart_wall_ns) != UNDECIDED:
        return None
    for fact, row in _restart_allow.items():
        c = after.clock or {}
        return ('its lease expiry %s across no master restart lies within the ceiling of one format level and above the other\'s '
                '(the reading end + %s), and the history shows no format level (%s)'
                % (c.get(fact), ', '.join('level %d: %g s' % (lv, (x + row['slack']) / 1e9) for lv, x in sorted(row['extend'].items())),
                   c.get('level_why')))
    return None


EXPIRY_RULES = ('across a master restart', 'no restart')
NOT_COMPARED = 'not compared'


def expiry_rule(part, before, after, restart_wall_ns=None):
    """Which rule of checks.json across_master_restart compared the expiry
    of this pair (restart_expiry not None): 'across a master restart' (a
    restart with its wall time between) or 'no restart'. NOT_COMPARED when
    the row had a lease to look at (both workspace answers print the row's
    state field) but did not compare it (a renewing state, a value missing,
    an unrecorded restart); None when there was no lease to look at."""
    if part != 'workspace' or not isinstance(before, Workspace) or not isinstance(after, Workspace) or not _restart_allow:
        return None
    if not all(dict(v[1]).get(row['field']) is not None for v in (before, after) for row in _restart_allow.values()):
        return None
    if restart_expiry(before, after, restart_wall_ns) in (None, UNDECIDED):
        return NOT_COMPARED
    return EXPIRY_RULES[0] if restart_wall_ns is not None else EXPIRY_RULES[1]


def compared_note(counts):
    """C5's note line: {rule: pairs} of expiry_rule, each pair once; the
    total compared, and of it the pairs across a master restart. Zero is
    printed as zero: a history whose leases the row looked at and compared
    none says so (NOT_COMPARED pairs are not in the total)."""
    return 'lease expiry pairs compared: %d (%s: %d)' % (sum(counts.get(r, 0) for r in EXPIRY_RULES), EXPIRY_RULES[0], counts.get(EXPIRY_RULES[0], 0))


def time_explains(key, bv, av, before, after, fact_compared=False):
    """Whether time alone steps a time_derived fact from bv to av: a listed
    step, its fact equal in both observations (or already compared across a
    master restart and found within its bound: fact_compared,
    restart_expiry), and the earlier validity not larger than the longest
    time between the two readings (the later observation's end minus the
    earlier one's start)."""
    if key not in _time_derived:
        return False
    fact, validity, steps = _time_derived[key]
    if (bv, av) not in steps:
        return False
    bc, ac = before.clock or {}, after.clock or {}
    if bc.get(fact) is None or (bc.get(fact) != ac.get(fact) and not fact_compared):
        return False
    if bc.get(validity) is None or bc.get('from_ns') is None or ac.get('at_ns') is None:
        return False
    return bc[validity] <= ac['at_ns'] - bc['from_ns']


def outage_explains(key, bv, av, before, after, outage):
    """Whether a recorded master outage steps a time_derived fact from bv
    to av (the row's across_master_outage, the architect's corrected
    ruling): a listed step, judged from the LATER observation. Its expiry is
    the lease of the last renewal, so the last renewal is that expiry minus
    the lease length; the step is explained only when the master's restart
    completed (the latest one between, on the history's clock) later than
    the last renewal + the serving bound, the restart's completion put on
    the wall clock by the later observation's own relation of its wall and
    monotonic times (its reading end in wall time minus its stamp). When the
    two clocks cannot be related, only the sufficient form: the longest
    outage at least the full serving bound. outage: (longest outage ns,
    latest restart completion mono_ns, the starts that interrupt it), or
    None (no allowance). An interrupted outage explains nothing: a start
    that may have run the master may have renewed the lease inside it."""
    if outage is None or key not in _outage_derived or outage[2]:
        return False
    fact, validity, steps = _time_derived[key]
    if (bv, av) not in steps:
        return False
    lease, bound = _outage_derived[key]
    longest, restarted = outage[0], outage[1]
    ac = after.clock or {}
    expiry, end, at = ac.get(fact), ac.get('end_wall_ns'), ac.get('at_ns')
    if isinstance(expiry, int) and isinstance(end, int) and isinstance(at, int):
        return restarted + (end - at) > expiry - lease + bound
    return longest >= bound


def changed_fields(part, before, after):
    """The kept facts of a workspace answer that differ between two values
    (the names a finding gives), or [] for any other part."""
    if part != 'workspace' or not isinstance(before, Workspace) or not isinstance(after, Workspace):
        return []
    bf, af = dict(before[1]), dict(after[1])
    return [k for k in list(bf) + [k for k in af if k not in bf] if bf.get(k) != af.get(k)]


def releases(recs):
    """[(invoke seq, complete seq, source, target)] of each delete
    (release_on_delete verb, an outcome it lists) of a volume the history
    shows restored from a source (restored_by completed ok, its source arg):
    the delete releases the target from that source's dependents. An ok
    delete ends the target; a later volume of its name is not that
    restore's target."""
    if _release is None:
        return []
    inv_of, source, out = {}, {}, []
    for r in recs:
        if r['kind'] == 'invoke':
            inv_of[r['seq']] = r
            continue
        if r['kind'] != 'complete' or r.get('of') not in inv_of:
            continue
        inv = inv_of[r['of']]
        vol = inv.get('volume')
        if inv['verb'] == _release['restored_by'] and r['outcome'] in _release['restored_outcomes']:
            src = (inv.get('args') or {}).get(_release['source_arg'])
            if src:
                source[vol] = src
        elif inv['verb'] == _release['verb'] and r['outcome'] in _release['outcomes'] and source.get(vol):
            out.append((inv['seq'], r['seq'], source[vol], vol))
            if r['outcome'] == 'ok':
                del source[vol]
    return out


def released_head(before, after, released):
    """A HEAD whose only difference is its generation moved LATER by at most
    `released` x per_release (release_on_delete): `released` is the number
    of deletes of restore targets between the two observations (ok and
    unknown). Epoch, holder and state equal."""
    if _release is None or not released:
        return False
    if not (isinstance(before, tuple) and isinstance(after, tuple) and len(before) == len(after) == 5 and before[0] == after[0] == 'head'):
        return False
    b, a = before[1], after[1]
    return before[2:] == after[2:] and isinstance(b, int) and isinstance(a, int) and b < a <= b + released * _release['per_release']


def same_part(part, before, after, restart_wall_ns=None, released=0, outage=None):
    """Whether the later value of a part shows the same state as the earlier
    one. Equal values are; so is a workspace answer whose only difference is
    one step of a time_derived fact that time alone explains (checks.json
    observation.time_derived), every other kept fact equal. Direction
    matters: `before` is the earlier observation. restart_wall_ns is the wall
    time of a master restart between the two (None: none, or not recorded).
    While the lease is in a state that does not renew, its expiry IS
    compared (restart_expiry), step or no step. released: the restore
    targets of this volume released between the two (releases): its HEAD
    generation may move later by that many (released_head), nothing else.
    outage: the recorded master outages between the two (the history
    reader's master_outage_between), or None: across them a listed lease
    state step is explained by arithmetic (outage_explains); the time
    fields are not kept facts, and every other kept fact (holder, epoch,
    replica, host, moves, bindings, ACK) must still be equal. None when it
    cannot be decided: the expiry's ceiling depends on a format level the
    history does not show (undecided_why)."""
    if part == (_release or {}).get('part') and before != after:
        return released_head(before, after, released)
    across = restart_expiry(before, after, restart_wall_ns) if part == 'workspace' else None
    if across is False:
        return False
    if across == UNDECIDED:
        # Only the expiry's ceiling waits on the level. A kept fact that
        # differs even if the expiry holds (the most it can explain) is a
        # change at either level; otherwise the pair is undecided.
        return False if kept_same(part, before, after, True, outage) is False else None
    return kept_same(part, before, after, across is True, outage, restart_wall_ns)


def restart_explains(key, bv, av, before, after, restart_wall_ns, fact_compared):
    """Whether a master restart between the two observations steps the lease
    state from bv to av (across_master_restart restart_steps: expired ->
    revoking, the restart re-arming a revoking record's lease): a listed
    step, a restart with its wall time recorded (restart_wall_ns an int),
    the expiry already compared across it and within its ceiling
    (fact_compared: monotone, at most the wall time + ttl + slack), and the
    later expiry after the restart's wall time (the restart's own lease, not
    an older one)."""
    if not isinstance(restart_wall_ns, int) or isinstance(restart_wall_ns, bool) or not fact_compared:
        return False
    for fact, row in _restart_allow.items():
        if key != row['field'] or (bv, av) not in row['restart_steps']:
            continue
        a = (after.clock or {}).get(fact)
        if isinstance(a, int) and a > restart_wall_ns:
            return True
    return False


def kept_same(part, before, after, fact_compared, outage=None, restart_wall_ns=None):
    """same_part past the expiry: equal values, or a workspace answer whose
    only difference is one time_derived step that time or a recorded outage
    explains (fact_compared: the expiry already compared and within its
    bound), every other kept fact equal."""
    if before == after:
        return True
    if part != 'workspace' or not isinstance(before, Workspace) or not isinstance(after, Workspace):
        return False
    (bx, bf), (ax, af) = before, after
    if bx != 0 or ax != 0 or len(bf) != len(af):
        return False
    stepped = False
    for (bk, bv), (ak, av) in zip(bf, af):
        if (bk, bv) == (ak, av):
            continue
        if bk == ak and not stepped and (time_explains(bk, bv, av, before, after, fact_compared) or outage_explains(bk, bv, av, before, after, outage)
                                         or restart_explains(bk, bv, av, before, after, restart_wall_ns, fact_compared)):
            stepped = True
            continue
        return False
    return stepped


def show_part(state, part):
    v = state[0].get(part)
    if part in ('dirs', 'files'):
        return '%d entries' % len(v)
    return repr(v)[:120]


# --- refused_effect ----------------------------------------------------------

# The conditions effect.to may state, per kind of part. Each names a state
# the observation can show; there is deliberately no "exit non-zero": a
# crashed master or a wrong flag answers that too, so an effect must name
# the state by the answer it gives (its exit status AND its text).
RECORD_CONDITIONS = ('stderr_contains', 'text_contains')   # besides a field's exact value
LIST_CONDITIONS = ('has', 'lacks')


def effect_state(part, to, after):
    """Whether the observation `after` shows `part` in the state effect.to
    names: (mismatches, cannot). `mismatches` lists what the part shows
    instead ([] when it is in that state); `cannot` lists the conditions the
    observation cannot evaluate (a stderr not recorded, a part not recorded,
    a condition this reader does not accept), which leaves the refusal NOT
    JUDGED, never passed. The effect is a state that stays: what the part
    held before does not matter (another value, or already this one).
    `to` is an object of conditions on the part as the observation records it:
      a record part (head, workspace): each key a field and its exact value
        (e.g. "exit": 1), "stderr_contains": a phrase in result.<part>.stderr
        (the first lines of the command's stderr, a list or a string), and
        "text_contains": a phrase in result.<part>.text;
      a list part (snapshots, dirs, files): "has" and "lacks", entries the
        part holds and does not hold."""
    if not isinstance(to, dict) or not to:
        return [], ['effect.to %r is not an object of conditions' % (to,)]
    a = (after.get('result') or {}).get(part)
    out, cannot = [], []
    if part in ('dirs', 'files', 'snapshots'):
        if not isinstance(a, list):
            return [], ['%s not recorded as a list after it' % part]
        for key, val in to.items():
            if key not in LIST_CONDITIONS:
                cannot.append('%s: condition %r not accepted for a list part (%s)' % (part, key, ', '.join(LIST_CONDITIONS)))
            elif key == 'has' and sorted(set(val) - set(a)):
                out.append('%s lacks %s' % (part, sorted(set(val) - set(a))))
            elif key == 'lacks' and sorted(set(val) & set(a)):
                out.append('%s holds %s' % (part, sorted(set(val) & set(a))))
        return out, cannot
    if not isinstance(a, dict):
        return [], ['%s not recorded as a record after it (%r)' % (part, a)]
    for key, val in to.items():
        if key in RECORD_CONDITIONS:
            field = key[:-len('_contains')]
            got = a.get(field)
            if got is None:
                cannot.append('%s.%s not recorded' % (part, field))
                continue
            text = '\n'.join(got) if isinstance(got, list) else str(got)
            if val not in text:
                out.append('%s.%s does not contain %r: %r' % (part, field, val, text[:200]))
        elif key.endswith('_contains') or key == 'exit_nonzero':
            cannot.append('%s: condition %r not accepted (fields, %s)' % (part, key, ', '.join(RECORD_CONDITIONS)))
        elif key not in a:
            cannot.append('%s.%s not recorded' % (part, key))
        elif a.get(key) != val:
            out.append('%s.%s is %r, effect %r' % (part, key, a.get(key), val))
    return out, cannot


# --- C6 placement ----------------------------------------------------------

def placement_duplicates(inv, obs):
    """Why an observation lists an operation's own name more than once (the
    verb's list_member placement row: its field, the request's arg), or ''
    (no such row, no list, or the name at most once). Membership alone
    cannot see a duplicated snapshot: the fault-window rule reads this."""
    row = _placement.get(inv.get('verb'))
    if not row or row.get('by') != 'list_member':
        return ''
    names = (obs.get('result') or {}).get(row['field'])
    name = (inv.get('args') or {}).get(row['arg'])
    if not isinstance(names, list) or name is None or names.count(name) < 2:
        return ''
    return 'by snapshot names: %r listed %d times' % (name, names.count(name))


def place_by_names(row, name, bnames, names, base):
    """C6's placement by a placement row (by list_member): the case the
    two lists of names show, mapped by the row to its outcome."""
    lost = sorted(set(bnames) - set(names))
    if name in bnames:
        case, why = 'present_before', 'by snapshot names: %r already present before it (observation seq %d)' % (name, base['seq'])
    elif lost:
        case, why = 'others_lost', 'by snapshot names: other snapshots lost: %s' % ', '.join(lost[:4])
    elif name in names:
        case, why = 'present', 'by snapshot names: %r present' % name
    else:
        case, why = 'absent', 'by snapshot names: %r absent' % name
    return PLACEMENT_OUTCOMES[row['outcomes'][case]], why


def _is_int(v):
    return isinstance(v, int) and not isinstance(v, bool)


def head_case(base, obs, loop=None):
    """The head_commit case HEAD shows for an unknown cut: the observation
    `obs` after it against `base`, the one right before its invoke:
    (case, why), case None when a field is not recorded (the row waits for
    it). Reads head_diag's Position, Current and Activity, and head's
    holder and state; NEVER HEAD's generation (a session's begin and its
    rollback each raise it without a commit, layout/head.go:537), nor its
    epoch (a restart's claim raises it, the image unchanged:
    layout/claim.go:20-50). At v1.0.0 (bef007fd): a committing cut writes
    Current (the new root) and Position (its LSN) in one update
    (layout/commit.go:148-152), a Position never moves back (:121-123),
    the commit lands only in the cut's snap session (:113-115), which an
    unresolved CAS keeps open (core/storage/chunk_layer.go:1090-1092); a
    start of the same holder rolls that session back (layout/start.go:95-106)
    by Abort, which sets only Activity (layout/head.go:485-511); a cut
    with nothing new commits nothing (chunk_layer.go:1033-1052)."""
    bres, res = base.get('result') or {}, obs.get('result') or {}
    bh, h, bd, d = bres.get('head'), res.get('head'), bres.get('head_diag'), res.get('head_diag')
    if not isinstance(bh, dict) or not isinstance(h, dict):
        return None, 'no HEAD before and after (observations seq %d, %d)' % (base['seq'], obs['seq'])
    if not isinstance(bd, dict) or not isinstance(d, dict) or any(k not in x for x in (bd, d) for k in ('position', 'current', 'activity')):
        return None, 'head_diag position, current and activity not recorded before and after (observations seq %d, %d): the row waits for them' % (base['seq'], obs['seq'])
    bp, p, bc, c, act = bd['position'], d['position'], bd['current'], d['current'], d['activity']
    if not _is_int(bp) or not _is_int(p) or not isinstance(act, dict):
        return None, 'head_diag position %r, %r or activity %r not as the product records them' % (bp, p, act)
    if act.get('kind') != 'idle':
        return 'session_open', 'by HEAD: activity %s(%s) open at Position %d: the cut may still be in flight' % (
            act.get('kind'), act.get('session', ''), p)
    if h.get('holder') != bh.get('holder'):
        # No operation of the history between moved it (a move, a forced
        # move or a restore supersedes first). With the product loop on the
        # product may move it itself: not placed; with it off, the product
        # changed the holder unasked: a third state.
        moved = 'another holder: %r, then %r' % (bh.get('holder'), h.get('holder'))
        if loop is False:
            return 'holder_changed_unasked', moved + ', with the product loop off and no operation of the history moving it'
        if loop is True:
            return 'holder_moved', moved + ', with the product loop on (it may move the volume itself)'
        return 'holder_moved', moved + ', and the history does not record whether the product loop is on'
    if p < bp:
        return 'moved_back', 'HEAD Position moved back: %d -> %d' % (bp, p)
    if bc is not None and c is None:
        return 'current_lost', 'HEAD Current lost (a root, then null)'
    if h.get('state') != bh.get('state'):
        return 'state_changed', 'HEAD state %r -> %r: a cut keeps it' % (bh.get('state'), h.get('state'))
    if p > bp or c != bc:
        return 'committed', 'by HEAD: Position %d -> %d, Current %s' % (bp, p, 'moved' if c != bc else 'unchanged')
    return 'unchanged_idle', 'by HEAD: Position %d and Current unchanged, activity idle (no commit)' % p


def loop_on(recs):
    """Whether the run's product loop is on (its master runs
    --lifecycle-product-loop-interval), from the latest run header
    (run_header, or a generated run's gen_header) that records
    product_loop_interval: True when set, False when empty; None when no
    header records it."""
    for r in reversed(list(recs)):
        if r.get('kind') == 'observe' and r.get('verb') in ('run_header', 'gen_header'):
            res = r.get('result') or {}
            if 'product_loop_interval' in res:
                return bool(str(res['product_loop_interval']).strip())
    return None


def self_commit(recs, vol, before):
    """Why the product itself may commit `vol`'s HEAD with no operation in
    the history (a periodic cut or a scheduled snapshot), or None. The
    latest attach of `vol` before seq `before` records its holder's
    chunk_capture_interval (--chunk-capture-interval, off by default at
    v1.0.0: cmd/blockvolume/main.go:229, cmd/blockvolume/chunk_remote.go:28)
    and chunk_snapshot_schedule (--chunk-snapshot-schedule, daily:7 by
    default: main.go:230-231, chunk_remote.go:121-129); a restart keeps its
    command line. Both must be off ("0", "off"); no attach, or one that
    does not record them, may let the product commit."""
    last = None
    for r in recs:
        if r['seq'] >= before:
            break
        if r.get('kind') == 'invoke' and r.get('verb') == 'attach' and r.get('volume') == vol:
            last = r
    if last is None:
        return 'no attach of %s in the history records its periodic cut and snapshot schedule' % vol
    a = last.get('args') or {}
    cap, sched = a.get('chunk_capture_interval'), a.get('chunk_snapshot_schedule')
    if cap is None or sched is None:
        return 'the attach seq %d records no %s' % (last['seq'], 'chunk_capture_interval' if cap is None else 'chunk_snapshot_schedule')
    if str(cap) != '0':
        return 'a periodic cut (chunk_capture_interval %s, the attach seq %d)' % (cap, last['seq'])
    if str(sched) != 'off':
        return 'a scheduled snapshot (chunk_snapshot_schedule %s, the attach seq %d)' % (sched, last['seq'])
    return None


# BL: the record that marks the upgrade (the first binary renamed over the
# one the processes run), and the backlog an observation shows.
UPGRADE_MARKS = ('binary_install',)


def _hash_hex(root):
    h = root.get('Hash') if isinstance(root, dict) else None
    if not isinstance(h, list) or len(h) != 32 or not all(_is_int(b) and 0 <= b < 256 for b in h):
        return None
    return bytes(h).hex()


def backlog(obs):
    """The objects of one observation's volume directory by kind (the
    listing, files: root/, seg/, pool/), and its unreachable roots: a root
    object HEAD names neither as Current nor as a snapshot's Root
    (layout.HeadRoots, core/frontend/chunkstore/layout/verify.go:182-200;
    a root object is root/<hex of its hash>, layout.go:34-36). v1.0.0's
    cleaning removes pool names only (core/frontend/chunkstore/clean_b.go:23-33),
    so a root or segment an old cut superseded stays (docs/upgrade-v1.0.1.md
    on main: "v1.0.0 left the roots and segments of old cuts in place").
    Segments are counted, not attributed (a segment names no root).
    (counts, why), counts None when the listing or HEAD is not recorded."""
    res = obs.get('result') or {}
    files, d = res.get('files'), res.get('head_diag')
    if not isinstance(files, list):
        return None, 'no listing (%s)' % res.get('listing_error', 'none recorded')
    if not isinstance(d, dict) or 'current' not in d or 'snapshots' not in d:
        return None, 'head_diag current and snapshots not recorded'
    named = set()
    if d.get('current') is not None:
        named.add(_hash_hex(d['current']))
    for snap in (d.get('snapshots') or {}).values():
        if isinstance(snap, dict):
            named.add(_hash_hex(snap.get('Root')))
    if None in named:
        return None, 'a root hash in head_diag is not 32 bytes'
    roots = [f[len('root/'):] for f in files if f.startswith('root/')]
    counts = {'root': len(roots), 'seg': sum(f.startswith('seg/') for f in files), 'pool': sum(f.startswith('pool/') for f in files)}
    counts['unreachable'] = sum(r not in named for r in roots)
    return counts, 'root %(root)d (unreachable %(unreachable)d), seg %(seg)d, pool %(pool)d' % counts


# The observations of the holder's maintenance loop (v3_op_maintenance).
MAINTENANCE_VERBS = ('maintenance',)


def maintenance_pass(obs):
    """One maintenance observation (the holder status's
    Volumes[].Chunk.Maintenance, product PR #737): (state, why), state
    'clean' (a completed pass, passesOk > 0, whose last pass removed nothing
    and reported no error: the page's "After the upgrade" condition for the
    --orphans check), 'removed' (the last pass removed objects), 'error'
    (it failed), 'none' (no pass yet) or 'absent' (the status has no
    maintenance loop, or it was not read)."""
    m = (obs.get('result') or {}).get('maintenance')
    if not isinstance(m, dict) or not m.get('present'):
        return 'absent', 'no maintenance loop in the holder status'
    last, n = m.get('lastPass'), m.get('passesOk')
    if not _is_int(n) or not isinstance(last, dict):
        return 'none', 'no pass ended yet (passesOk %r)' % (n,)
    removed = last.get('removed')
    totals = 'passesOk %d, last pass removed %r (roots %r, segments %r, chunks %r)' % (
        n, removed, last.get('removedRoots'), last.get('removedSegments'), last.get('removedChunks'))
    if last.get('error'):
        return 'error', totals + ', error %r' % last['error']
    if _is_int(removed) and removed > 0:
        return 'removed', totals
    if n > 0 and removed == 0:
        return 'clean', totals
    return 'none', totals


def maintenance_count(obs):
    """The completed pass count (passesOk) a maintenance observation shows,
    or None when the status has no maintenance loop."""
    m = (obs.get('result') or {}).get('maintenance')
    if not isinstance(m, dict) or not m.get('present') or not _is_int(m.get('passesOk')):
        return None
    return m['passesOk']


def maintenance_removed_meta(obs):
    """The roots and segments the last pass removed (removedRoots +
    removedSegments), or None when not recorded."""
    m = (obs.get('result') or {}).get('maintenance')
    last = m.get('lastPass') if isinstance(m, dict) else None
    if not isinstance(last, dict) or not _is_int(last.get('removedRoots')) or not _is_int(last.get('removedSegments')):
        return None
    return last['removedRoots'] + last['removedSegments']


# NB: the record that names a binary renamed in (its name and the build's
# product.sha), and what a launch record starts.
INSTALL_VERB = 'binary_install'


def launch_key(inv):
    """(process key, binary) a launch invocation starts, or None: an attach
    starts the volume's holder (blockvolume); a restart starts the
    blockmaster (args.process blockmaster) or a volume's holder
    (args.volume)."""
    args = inv.get('args') or {}
    if inv.get('verb') == 'attach' and inv.get('volume'):
        return inv['volume'], 'blockvolume'
    if inv.get('verb') == 'restart':
        if args.get('process') == 'blockmaster':
            return 'blockmaster', 'blockmaster'
        if args.get('volume'):
            return args['volume'], 'blockvolume'
    return None


# UP: the native upgrade v1.0 -> v1.1 and the old build put back.
# The CLI whose build answers an observation (the last binary_install of it
# names that build; the run's first copy is not recorded), and the binary a
# holder start runs (launch_key).
UPGRADE_CLI = 'sw-block'
UPGRADE_HOLDER = 'blockvolume'
# The operations that write a new HEAD (a cut commits the dirty data, a
# snapshot writes a root): HEAD's format version rises at one of these,
# never at a start.
UPGRADE_COMMIT_VERBS = ('cut', 'snapshot')
# The record whose format version the upgrade changes, and the observation's
# field that carries it (0 for the v1.0 record, 1 for v1.1).
UPGRADE_RECORD = 'HEAD'
UPGRADE_VERSION_FIELD = 'head_version'
# The verbs that write HEAD besides a holder start and a commit: a move
# (its answer: a new epoch and head_gen). An ok call of one wrote HEAD when
# its answer has no head_gen, or shows it above the gen seen before it; a
# gen another verb returns is no evidence of a write.
RECORD_GEN_FIELD = 'head_gen'
RECORD_WRITER_VERBS = ('move',)
# The v1.0.x reader's refusal of a HEAD with a version field (product
# v1.0.2, 2a91bfe: core/frontend/chunkstore/layout/layout.go:40
# ErrMalformed "layout: malformed", head.go:325 ErrHeadNewerVersion, :349
# the version and the cure appended), answered by sw-block with code
# internal (cmd/sw-block/chunk.go:342 codeInternalCLI). The whole message,
# matched exactly: any other text, code or a missing message is not it.
NEWER_VERSION_CODE = 'internal'
NEWER_VERSION_MESSAGE = re.compile(r'layout: malformed: HEAD written by a newer version: use a newer binary '
                                   r'\(version ([1-9][0-9]*); this binary reads only the v1\.0 format\)')
# The holder's exit statuses its shipped unit never restarts
# (deploy/systemd/sw-blockvolume@.service RestartPreventExitStatus=78 79:
# :78 at v1.0.2 2a91bfe, :81 at the v1.1 candidate 39bcac4). Any other
# status is restarted by Restart=on-failure (a start refused on every
# launch is then a restart loop).
FINAL_START_STATUSES = (78, 79)


def record_version(obs):
    """HEAD's format version an observation read (result.head_version:
    0 for the v1.0 record, 1 for v1.1), with a readable HEAD; else None."""
    res = obs.get('result') or {}
    v = res.get(UPGRADE_VERSION_FIELD)
    if observed_gen(obs) is None or not isinstance(v, int) or isinstance(v, bool) or v < 0:
        return None
    return v


def newer_version_refusal(obs):
    """N when an observation's show answered the newer-version refusal
    (code internal and exactly NEWER_VERSION_MESSAGE, version N >= 1);
    otherwise None."""
    se = (obs.get('result') or {}).get('show_error')
    if not isinstance(se, dict) or se.get('code') != NEWER_VERSION_CODE or not isinstance(se.get('message'), str):
        return None
    m = NEWER_VERSION_MESSAGE.fullmatch(se['message'])
    return int(m.group(1)) if m else None


# The format gate (product #933, read at the pin e974f966): the cluster's
# format level (0 until the operator's finalize, then 1, never lower), the
# level each assignment carries, and the level a holder's layer attached at.
# The layer decides once at attach (core/storage/chunk_v11_format.go:10-38,
# chunk_layer.go:378-405): at level 1 it runs the v1.1 format; at level 0 it
# runs v1.0, unless HEAD is already version 1, when it runs v1.1 "behind"
# the volume; /status/durable Chunk.Stats says which (chunk_seam.go:550-555:
# FormatV11, FormatLevelBehindVolume), recorded in the observation's
# chunk_stats. /status FormatLevel is the latest assignment's level
# (frontend/types.go:39-42), recorded as format_level.
FINALIZE_VERB = 'finalize_format'
RETIRE_VERB = 'retire_host'
GATE_CELLS = ('rolling', 'finalize')
# The format gate's typed reasons (product #939, core/rpc/lifecycleclient
# reason.go): BINARY_TOO_OLD on a move or placement refused because the
# target reported a read level below the cluster's (only for a host that
# reported: an unreported host is placeable, #942), FORMAT_HOSTS_TOO_OLD on
# the finalize's hosts refusal. The runner records the answer's typed
# reason as typed_reason (the finalize's --json reason, a force-move --json
# reason); nothing reads a message text.
BINARY_TOO_OLD = 'BINARY_TOO_OLD'
# How long a process's read-level report stays fresh after its last
# heartbeat: blockmaster --freshness-window, default 30 s
# (cmd/blockmaster/main.go:113 at seaweed-block main 00916176; the
# observation store's own fallback, 10 s, applies only to a zero value). The
# v11-upgrade scenario starts blockmaster without the flag.
FRESHNESS_WINDOW_NS = 30 * 1000000000
FORMAT_HOSTS_TOO_OLD = 'FORMAT_HOSTS_TOO_OLD'


def attach_level(obs):
    """(level, behind) of the observed holder's layer, from its two typed
    flags (chunk_stats FormatV11 and FormatLevelBehindVolume, both always
    sent by a build with the gate): level 1 when it runs v1.1 and is not
    behind (attached at level 1); (0, True) behind (attached at level 0 over
    a version-1 HEAD, also running v1.1); (0, False) on v1.0. Both must be
    booleans and consistent (behind runs v1.1): a missing, null or
    non-boolean flag, or behind without v1.1, is no evidence (None), so
    FormatV11 alone never proves level 1."""
    st = (obs.get('result') or {}).get('chunk_stats')
    if not isinstance(st, dict):
        return None
    v11, behind = st.get('FormatV11'), st.get('FormatLevelBehindVolume')
    if not isinstance(v11, bool) or not isinstance(behind, bool) or (behind and not v11):
        return None
    return (1 if v11 and not behind else 0), behind


# The upgrade compare pass (product UpgradePass, read at the pin e974f966): a store upgraded at an attach at format level 1 runs it unless
# the start proves a clean stop (seeded) or nothing is unknown (none); at
# level 0 the store is not upgraded and no pass runs. The holder's
# /status/durable Chunk.Stats.UpgradePass (core/storage/chunk_seam.go:549,
# chunk_upgrade_wire.go:23-36: State none, seeded, running, done or failed;
# Compared, Total, Outcome), recorded whole in chunk_stats; a layer that
# never prepared a pass (level 0) reports the zero State "". While the pass
# has not ended every cut, snapshot, backup or sealing detach is answered at
# once with code in_progress (HTTP 409, retryable; chunk_control.go:276-280,
# :316-318; chunk_upgrade_pass.go:25-37), before anything is written
# (chunk_layer.go:1532-1536, admitUpgradePass before the cut starts).
UPGRADE_PASS_RUNNING = 'running'
UPGRADE_PASS_NONE = ('', 'none')
UPGRADE_PASS_SEEDED = 'seeded'
UPGRADE_PASS_COMPARED = ('running', 'done')
UPGRADE_PASS_ENDED = ('', 'none', 'seeded', 'done')
UPGRADE_PASS_FAILED = 'failed'
UPGRADE_PASS_HELD_CODE = 'in_progress'


def upgrade_pass(obs):
    """The state of the observed holder's upgrade compare pass
    (chunk_stats UpgradePass.State), or None when the observation records
    none (a build before the pass, or no holder answer)."""
    st = (obs.get('result') or {}).get('chunk_stats')
    p = st.get('UpgradePass') if isinstance(st, dict) else None
    if not isinstance(p, dict) or not isinstance(p.get('State'), str):
        return None
    return p['State']


def upgrade_pass_held(comp):
    """Whether a commit's answer is the compare pass's typed hold: the
    product's error body with code in_progress, as the declared executor
    records it, the result's typed code (result.code, declared.DecodeErrorBody)
    and never the "<code>: <message>" detail beside it. The outcome table has
    no row for the code, so the answer decodes unknown; an ok answer is
    never a hold."""
    if comp is None or comp.get('outcome') == 'ok':
        return False
    return (comp.get('result') or {}).get('code') == UPGRADE_PASS_HELD_CODE


def assigned_level(obs):
    """The format level of the observed holder's latest assignment (its
    /status FormatLevel, format_level), or None when not recorded."""
    v = (obs.get('result') or {}).get('format_level')
    if not isinstance(v, int) or isinstance(v, bool) or v < 0:
        return None
    return v


def typed_reason(comp):
    """The product's typed reason an answer carried (result typed_reason),
    or None."""
    v = ((comp or {}).get('result') or {}).get('typed_reason')
    return v if isinstance(v, str) and v else None


def finalize_refused_hosts(comp):
    """The hosts a finalize refused with the typed hosts refusal
    (FORMAT_HOSTS_TOO_OLD) names (result hosts_too_old, from the answer's
    typed hosts), or None when the answer is not that refusal."""
    if comp is None or comp.get('outcome') != 'refused' or typed_reason(comp) != FORMAT_HOSTS_TOO_OLD:
        return None
    h = (comp.get('result') or {}).get('hosts_too_old')
    return list(h) if isinstance(h, list) and all(isinstance(x, str) for x in h) else None


# The head_commit cases on which the checker reads the next observation.
READ_ON = ('session_open',)


def next_rule(verb):
    """(superseded_by, allowed_between) of `verb`'s head_commit row."""
    row = _placement[verb]
    return tuple(row['superseded_by']), tuple(row['allowed_between'])


def place_case(verb, case):
    """The outcome `verb`'s row maps `case` to (None: not placed)."""
    return PLACEMENT_OUTCOMES[_placement[verb]['outcomes'][case]]


def place_by_next(verb, base, obs, recs=()):
    """(case, outcome, why) of one observation after an unknown `verb` of
    a head_commit row, against `base`; case and outcome None when a field
    is not recorded. `recs`, the history, says whether the loop is on."""
    case, why = head_case(base, obs, loop_on(recs))
    return case, (None if case is None else place_case(verb, case)), why


def not_sent_by_description(inv, comp):
    """Why an unknown answer was not sent, when a row of the description
    declares it (placement not_sent: its verb, its typed code, and its
    message carrying the row's phrase; outcomes.json cites where the call
    answers before it opens or writes anything), else None. Such an answer
    is resolved 'did not' with no observation: the call never reached the
    product's state."""
    if comp is None or comp.get('outcome') != 'unknown':
        return None
    res = comp.get('result') or {}
    code, detail = res.get('code'), str(res.get('detail') or res.get('error') or '')
    for verb, c, phrase, path in _not_sent:
        if inv.get('verb') == verb and code == c and phrase in detail:
            return 'not sent: %s answered %s with %r before it opened or wrote anything (outcomes.json not_sent row)' % (path, c, phrase)
    return None


def placed_by_first_observation(inv, comp):
    """Whether an unknown answer is placed by the first observation of its
    volume after it, healthy point or not: its verb and typed code are a
    first_observation row of the description (outcomes.json: a snapshot
    delete answered layout_busy; the row's cite, at its product commit,
    shows the operation's id is fresh, never sent again, and nothing else
    runs a stalled delete, so it takes no effect after its answer), and its
    invoke carries no request id (one the runner could send again). There
    the placement can only be 'did not'."""
    if comp is None or comp.get('outcome') != 'unknown':
        return False
    code = (comp.get('result') or {}).get('code')
    args = inv.get('args') or {}
    if any(k in args for k in ('request', 'request_id')):
        return False
    return (inv.get('verb'), code) in _first_observation


def first_observation_readable(obs):
    """The declared first-observation row places a delete by its snapshot listing."""
    names = (obs.get('result') or {}).get('snapshots')
    return isinstance(names, list) and all(isinstance(name, str) for name in names)


def place_snapshot_delete(name, base, obs):
    """An unknown snapshot_delete, placed by HEAD's snapshot names (the
    observation's snapshots field) after it against the observation before
    it. Its answer can be unknown after the request was admitted: at the
    v1.1.1 release candidate (seaweed-block 98849ed7) the holder's route
    admits a delete operation (core/host/volume/chunk_control.go:1150,
    AdmitSnapshotDeleteOperation, which writes the operation's receipt:
    core/frontend/chunkstore/snapshot_delete_operation.go:27-60,
    snapshot_operation.go:151-263, :353), runs it and resumes it while it
    answers layout.ErrBusy ("layout: another transaction is open",
    core/frontend/chunkstore/layout/head.go:575) for up to 30 s
    (chunk_control.go:1145-1183, holderDeleteResume :1206), then answers
    that error as layout_busy (:463-464). A run may have staged its intent
    pages before the busy answer (catalog_snapshot_delete_intent.go:23-60),
    and the operation stays resumable (stalled), so the product does not
    prove that nothing was written: the answer stays unknown, and its effect
    is what HEAD's names show. The name was there before it (else not
    placed); another name lost is a third state; the name still there: it
    did not take effect. Gone: it took effect only when retention could not
    have retired it, for the holder's maintenance retains on every pass
    without a history invoke (cmd/blockvolume/chunk_maintenance.go:37,
    BCatalog.Retain, core/frontend/chunkstore/retain_b.go:110-170). The
    evidence that excludes it: no RETENTION entry in either listing (the
    default policy, retain_b.go:23-27; retain/retain.go:43-46: keep the
    newest 10 unpinned non-scheduled snapshots, :126-133) and the name's
    class recorded before it (head_diag) and not scheduled, in a HEAD that
    holds at most 10 snapshots (layout/head.go:26): the default policy
    keeps it. Without that evidence a gone name is not placed. Returns
    (outcome, why)."""
    bnames, names = (base.get('result') or {}).get('snapshots'), (obs.get('result') or {}).get('snapshots')
    if not isinstance(bnames, list) or not isinstance(names, list):
        return None, 'snapshot names not recorded before and after it (observations seq %d, %d)' % (base['seq'], obs['seq'])
    if name not in bnames:
        return None, 'by snapshot names: %r absent before it (observation seq %d): a delete of it cannot be placed' % (name, base['seq'])
    lost = sorted(set(bnames) - set(names) - {name})
    if lost:
        return 'third', 'by snapshot names: other snapshots lost: %s' % ', '.join(lost[:4])
    if name in names:
        return 'did not', 'by snapshot names: %r still present' % name
    classes = snapshot_classes(base)
    cls = classes.get(name) if classes else None
    # head_diag.snapshots.<name>.Meta.ExpiresNs: 0 is no expiry; any other value is an expiry that may be past
    # by the time retention plans (the plan reads ExpiresNs, retain_b.go:132), so it does not exclude retention
    meta = ((((base.get('result') or {}).get('head_diag') or {}).get('snapshots') or {}).get(name) or {})
    expires = (meta.get('Meta') or {}).get('ExpiresNs') if isinstance(meta, dict) and isinstance(meta.get('Meta'), dict) else None
    no_expiry = isinstance(expires, int) and not isinstance(expires, bool) and expires == 0
    policy = retention_policy(base, obs)
    if policy != 'unset' or not isinstance(cls, str) or cls == SCHEDULED_CLASS or not no_expiry:
        why = ('a RETENTION entry is listed' if policy == 'set' else 'whether a RETENTION entry exists is not recorded' if policy is None else
               'its class is not recorded (observation seq %d)' % base['seq'] if not isinstance(cls, str) else 'it is a scheduled snapshot'
               if cls == SCHEDULED_CLASS else 'its expiry %r is not recorded as none (ExpiresNs 0)' % expires)
        return None, ('by snapshot names: %r gone, but the holder\'s retention may have retired it (%s): not attributable to this request'
                      % (name, why))
    return 'took effect', 'by snapshot names: %r gone; retention excluded (no RETENTION entry, class %r, the default policy keeps it)' % (name, cls)


def place_by_status(inv, obs, base):
    """Placement of a snapshot, delete, move or restore from the observation
    after it (and, for a snapshot, the one before it): (outcome, why), the
    outcome 'took effect', 'did not', 'third', or None when not placed."""
    verb, args = inv['verb'], inv.get('args') or {}
    res = obs.get('result') or {}
    head, files = res.get('head'), res.get('files')
    err = (res.get('show_error') or {}).get('code') if isinstance(res.get('show_error'), dict) else None
    if verb == 'snapshot_delete':
        return place_snapshot_delete(args.get('name'), base, obs)
    if verb == 'snapshot':
        # By HEAD's snapshot names when both observations record them (the
        # checks.json placement row: the one definition); by the root/
        # objects only when neither does (code, here alone).
        bres = base.get('result') or {}
        row = _placement.get(verb)
        part = row['field'] if row else 'snapshots'
        bnames, names = bres.get(part), res.get(part)
        if row and isinstance(bnames, list) and isinstance(names, list):
            return place_by_names(row, args.get(row['arg']), bnames, names, base)
        if isinstance(bnames, list) or isinstance(names, list):
            return None, 'snapshot names recorded by one observation only (seq %d, %d)' % (base['seq'], obs['seq'])
        bfiles = bres.get('files')
        if not isinstance(files, list) or not isinstance(bfiles, list):
            return None, 'no listing before and after (observations seq %d, %d)' % (base['seq'], obs['seq'])
        before = {f for f in bfiles if f.startswith('root/')}
        now = {f for f in files if f.startswith('root/')}
        if before - now:
            return 'third', 'by root objects: root objects lost: %s' % ', '.join(sorted(before - now)[:4])
        return ('took effect' if now - before else 'did not'), 'by root objects (no snapshot names recorded): roots %d -> %d' % (len(before), len(now))
    if verb == 'restore':
        if isinstance(head, dict):
            if not isinstance(files, list):
                return None, 'no listing (%s)' % res.get('listing_error', 'none recorded')
            missing = sorted(LIVE - set(files))
            return ('third', 'HEAD answers but %s missing' % ', '.join(missing)) if missing else ('took effect', 'HEAD and VOLUME present')
        if err == NOT_FOUND:
            # The code alone: the name unknown to the master, or its HEAD
            # absent (NOT_FOUND). Objects under the name are a third state
            # either way; no directory of the name at all is "did not" either
            # way; a directory with no file listed under it is "did not" for
            # an empty directory of a known name and a third state for a name
            # the master has no record of: not placed.
            if res.get('listing_error'):
                return None, 'no listing (%s)' % res['listing_error']
            if isinstance(files, list) and files:
                return 'third', 'no HEAD but objects present: %s' % ', '.join(sorted(files)[:4])
            dirs = res.get('dirs')
            if res.get('dirs_error') or not isinstance(dirs, list):
                return None, ('no directory listing (%s): %s answers both a name the master has no record of and an absent HEAD, '
                              'so only the directories can show nothing is left' % (res.get('dirs_error', 'none recorded'), NOT_FOUND))
            if not dirs:
                return 'did not', '%s and no directory of the name' % NOT_FOUND
            return None, ('%s with directories %s and no file listed under them: the code cannot tell an empty directory of a name the master knows '
                          '(did not) from a directory left by a name it has no record of (third)' % (NOT_FOUND, ', '.join(sorted(dirs)[:4])))
        return None, 'no status (%r)' % (head if head is not None else res.get('show_error'))
    if not isinstance(head, dict):
        if verb == 'delete' and err == NOT_FOUND:   # either case: absent instead of its tombstone
            return 'third', 'the volume is absent instead of its tombstone'
        return None, 'no status (%r)' % (head if head is not None else res.get('show_error'))
    if not isinstance(files, list):
        return None, 'no listing (%s)' % res.get('listing_error', 'none recorded')
    state = head.get('state')
    if verb == 'delete':
        if state == 'deleted':
            if set(files) == TOMBSTONE:
                return 'took effect', 'HEAD deleted, tombstone only'
            return 'third', 'HEAD deleted but the directory holds %s' % ', '.join(sorted(set(files) ^ TOMBSTONE)[:4])
        if state in ('deleting', 'purging'):
            return 'third', 'HEAD in state %s' % state
    if LIVE - set(files):
        return 'third', 'HEAD in state %r but %s missing' % (state, ', '.join(sorted(LIVE - set(files))))
    if verb == 'delete':
        return 'did not', 'HEAD in state %r' % state
    # move: the holder's server and the epoch tell the two outcomes apart
    server, epoch = str(head.get('holder', '')).split('/')[0], head.get('epoch')
    if server == args.get('to') and isinstance(epoch, int) and epoch > args.get('epoch'):
        return 'took effect', 'holder %s at epoch %d' % (head.get('holder'), epoch)
    if server == args.get('from') and epoch == args.get('epoch'):
        return 'did not', 'holder %s at epoch %d' % (head.get('holder'), epoch)
    return 'third', 'holder %r at epoch %r: neither %s at a new epoch nor %s at %r' % (head.get('holder'), epoch, args.get('to'), args.get('from'), args.get('epoch'))


# --- C7 --------------------------------------------------------------------

def after_delete_findings(vol, obs):
    """The volume's first observation after its ok delete shows HEAD in state
    deleted (the tombstone), and its directory holds exactly HEAD and VOLUME:
    any pool, seg, root or RETENTION object is a finding, and so is a missing
    HEAD (the tombstone keeps a later volume of the same name out of it)."""
    f = []
    res = obs.get('result') or {}
    head = res.get('head')
    if not isinstance(head, dict) or head.get('state') != 'deleted':
        f.append('%s after delete: ops chunk show answered %r, not HEAD in state deleted' % (vol, head or res.get('show_error')))
    files = res.get('files')
    if files is None:
        f.append('%s after delete: no listing (%s)' % (vol, res.get('listing_error', 'none recorded')))
        return f
    extra = sorted(set(files) - TOMBSTONE)
    if extra:
        f.append('%s after delete: objects left: %s' % (vol, ', '.join(extra[:8])))
    missing = sorted(TOMBSTONE - set(files))
    if missing:
        f.append('%s after delete: %s missing from its directory (the tombstone keeps the name out of it)' % (vol, ', '.join(missing)))
    return f


def recreate_finding(vol, comp):
    """In v1 the master keeps a deleted name's reservation: a create of that
    name after its ok delete is REFUSED (FailedPrecondition, the reservation's
    reason). A finding if it is not; None if it is. If a build lets it
    through, this goes red so that someone decides it."""
    detail = (comp.get('result') or {}).get('detail', '') if comp else ''
    if comp is None or comp['outcome'] != 'refused' or 'FailedPrecondition' not in detail or RESERVED_NAME not in detail:
        return ('%s created again after its delete: %s, not refused for the name''s reservation (FailedPrecondition, %r): %s'
                % (vol, comp['outcome'] if comp else 'no completion', RESERVED_NAME, detail or (comp.get('result') if comp else '')))
    return None


# --- faults ----------------------------------------------------------------

def process_of(inv):
    """The process a kill or restart names (args.process), as a string."""
    return str((inv.get('args') or {}).get('process', ''))


def holder_identity(healthy_obs):
    """{volume: (pid, start)} of each volume's holder process, from a healthy
    record's result.holders; empty when the record names none. A volume
    whose identity changes between two healthy records with no kill or
    restart reaching it had its holder restarted (DUR decides that)."""
    seen = (healthy_obs.get('result') or {}).get('holders') or {}
    return {vol: (h.get('pid'), h.get('start')) for vol, h in seen.items()}


def not_serving(healthy_obs):
    """The volumes a healthy record shows not serving (result.not_serving,
    each holder's own /status, which does not need the master), as a sorted
    list; None when the record does not say."""
    ns = (healthy_obs.get('result') or {}).get('not_serving')
    return sorted(ns) if isinstance(ns, list) else None


# The intended state a lifecycle operation answered ok sets on its volume: an
# attach leaves it held; a stop, a move or a delete not held. A move only
# hands the volume off (the source stops, the clean move is recorded) and
# nothing serves it until the next attach on the target host: the model's
# "moved" state is unattached. One answered unknown leaves the volume
# unsettled until a settled record places it.
LIFECYCLE = {'attach': 'held', 'stop': 'not_held', 'move': 'not_held', 'delete': 'not_held'}
# Of those, the verbs whose unknown is resolved by a settled record. A delete
# is placed by its own observation rule; the runner writes no settled record
# for it.
NEEDS_SETTLED = ('attach', 'stop', 'move')
SETTLED_STATES = ('held', 'not_held')


def intended_states(recs, upto_seq):
    """{volume: 'held' | 'not_held' | 'unsettled'} as the records before seq
    `upto_seq` leave it: a lifecycle operation's completion (ok: its state;
    unknown: unsettled; refused: no change), and a settled record (its
    state). A volume with neither is absent."""
    out, inv_of = {}, {}
    for r in recs:
        if r['seq'] >= upto_seq:
            break
        if r['kind'] == 'invoke':
            inv_of[r['seq']] = r
        elif r['kind'] == 'complete':
            inv = inv_of.get(r['of'])
            st = LIFECYCLE.get(inv['verb']) if inv else None
            if st is not None and r['outcome'] == 'ok':
                out[inv.get('volume')] = st
            elif st is not None and r['outcome'] == 'unknown':
                out[inv.get('volume')] = 'unsettled'
        else:
            got = settled(r)
            if got is not None:
                out[got[0]] = got[1]
    return out


def third_state(healthy_obs):
    """[(volume, why)] of each volume a healthy record shows in neither
    consistent state (result.third_state: a holder alive but not serving, or
    the holder gone while the workspace is still live past the bound)."""
    rows = (healthy_obs.get('result') or {}).get('third_state') or []
    return [(str(r.get('volume')), str(r.get('why', ''))) for r in rows if isinstance(r, dict)] if isinstance(rows, list) else [('?', 'third_state %r' % (rows,))]


def settled(obs):
    """(volume, state, evidence) of an observe record of verb settled whose
    state is one of SETTLED_STATES; None for any other record."""
    if obs.get('kind') != 'observe' or obs.get('verb') != 'settled':
        return None
    res = obs.get('result') or {}
    if res.get('state') not in SETTLED_STATES or not res.get('volume'):
        return None
    return res['volume'], res['state'], res.get('evidence')


def kill_scope(inv):
    """The volumes a kill reaches on the data path: a holder kill names its
    volume in args.volume (the record's own volume stays ""), and reaches
    that volume only; a kill of the master reaches no holder, so no volume;
    a kill naming no volume (an older history, or a process the runner could
    not map) reaches every volume, None."""
    args = inv.get('args') or {}
    if args.get('volume'):
        return {args['volume']}
    if _master is not None and args.get('process') == _master:
        return set()
    return None
