"""Checkers of a run's history file (runner spec S4), judging the history alone.

python3 -I history_check.py HISTORY.jsonl [--json OUT] [--product DIR]

The checkers are generic: product facts (bounds, recovery terms, fault
targets, observation parts) come from DIR/checks.json, and the product's
reading code (observation parts, placement of an unknown, the shape a delete
leaves, a kill's scope) from the reader module it names. DIR defaults to the
block product (packs/v3block/product); the rules below name block's facts as
the example.

A rerun is never folded: each attempt is its own invoke and complete, its
args carrying the request and "attempt": n, and a request's outcome is its
LAST attempt's (superseded()). C0 and C7 judge a request by its last
attempt. C6 places EVERY unknown attempt, a replaced one too: the driver
re-issues an unknown only after observing the subject and placing the
attempt (it did not take effect), and that observation, right after the
attempt, places it here. C5 judges EVERY refused attempt under its limit, like any refusal:
the driver observes the subject after each refused attempt it re-issues, so
that observation is the "after" of attempt n and the "before" of attempt
n+1, and a refused attempt that changed the observed state fails C5 even
when the request's last attempt is ok.

Each checker returns PASS, FAIL or UNKNOWN with its findings, and "judged":
the number of items it actually judged (C0 operations with a known outcome,
C1 reads compared, C2 restored blocks compared, C3 cross reads compared, C5
refusals judged, C6 unknowns resolved plus recoveries timed, C7 deleted
volumes observed, DUR reads judged after a kill (without a holder kill, the
reads judged by C1's rule), MO outages judged); --json carries it. A PASS
with judged 0 cannot happen: a checker that judged nothing says "not
exercised", and check() fails any verdict that would. A history that
does not parse, or breaks the writer's own rules, is UNKNOWN for every
checker: nothing is judged from a file that cannot be read whole. The exit
code is 0 only when every checker passes.

  C0  every invoke has its complete; no outcome stays UNRESOLVED: an
      unknown completion passes only when C6's resolution of it (one
      function, resolve_unknown, through the product's placement: for a
      snapshot the checks.json placement row) places it (took effect or did
      not) or a settled record resolves it; an unknown left unresolved, in a
      third state, unsettled, or of a verb with no rule fails; a refusal
      (refused or refused_effect) only
      where its own step declared it (args.expect = refused), never by verb;
      a declared refusal answered ok is a finding (half of the spec's C6);
      every fault applied (outcome ok or unknown) is restored: a fault_restore
      of the same fault_key completed ok later in the file, else 'fault left
      applied'; a fault operation whose outcome is unknown is a RUNNER
      failure (the environment is not known), never a product result
  C1  every acknowledged write is read back: each read returns a value the
      shadow allows; and no written block goes unread after its last write
      (a count that must be 0; a later delete does not excuse it)
  C2  a restore target's FIRST read of each block is a content the source's
      shadow allowed between the snapshot's invoke and complete
  C3  independence after a restore, both ways: no write to the source made
      after the snapshot shows in the target, and no write to the target shows
      in the source
  C5  a refused operation changed nothing: every completed operation with
      outcome refused (any verb) is judged between two observations of its
      volume (records of kind and verb observe; the generator's gen_* records
      are not observations). BEFORE is the latest observation of the volume
      before the refusal's invoke, with no operation touching the volume
      completing ok or unknown in between; AFTER is the first observation of
      the volume after the refusal's complete, with no operation touching the
      volume invoked in between. An operation touches its volume, a restore
      also its source, a fault operation every volume (the history does
      not map volumes to VMs), and a process kill or restart the volumes it
      reaches (the product's kill_scope: a holder's own volume, the master's
      none). Compared, the whole observed state: HEAD
      (generation, epoch, holder, state) or the show error's code, HEAD's
      snapshot names (result.snapshots), the control plane's workspace answer (exit, and the stable facts of its
      text: the lease expiry and the validity at query are dropped, and a
      text not in its "key: value" shape is not comparable), the volume's
      directories (result.dirs, so a name that never existed is observed as
      having none) and its file listing (result.files). A part recorded in
      neither observation is not compared and is named in a note, except a
      required part (REQUIRED_PARTS: HEAD and the workspace answer), whose
      absence leaves the refusal not judged; a part recorded in one only, an
      unreadable HEAD, or a listing error leaves the refusal not judged.
      The product reader may lay a part's change to the subject's own
      background work (explain_background; for the block product, rule (b):
      a HEAD that moved in its generation alone, explained only by the same
      holder process's HEAD-write counters in its background causes, exactly;
      fewer counted writes than the change, with the counters present and no
      other operation between, is a violation; anything it cannot count is
      UNKNOWN, named, never a pass. Rule (b) needs each observation's HEAD
      read bracketed by the holder's counters, read before and after it,
      typed and equal (recorded from runner d308ec8 on): a history recorded
      before that has no such bracket and now reads UNKNOWN where it read
      explained, the conservative direction, by design; no old history is
      rewritten).
      BASELINE: two consecutive observations of a volume with no operation
      touching it invoked between them must show the same state; the product
      works in the background (checkpoint publishing, cleaning), and a
      difference there makes C5 UNKNOWN for the run, and so does a history
      with refusals but no such pair. CLEANING PASS (checks.json
      observation.cleaning_pass, the architect's ruling): a pair whose
      holder ran, by the launch records, a build the row lists as reporting
      no maintenance (fail-closed: the latest launch of the holder, none
      open, nothing ending or replacing it since its invoke, no unit
      restart without its build, no other identity in a healthy record;
      and neither observation carries the holder's typed record), with
      every compared HEAD field present on both sides, may differ by its
      cleaning pass alone: HEAD's generation
      risen, even with activity idle at both (odd only with a cleaning
      session open at the later one), every other HEAD field equal (epoch,
      holder, state, claim id, position, current root, each snapshot's
      fields), and the listing unchanged or less names under the row's
      prefix; reported per volume as "explained by cleaning pass (old
      build): n". C5 does not check that the removed names were
      unreachable: that rests on the read checkers (C0, C1, DUR).
      A LEASE THAT DOES NOT RENEW (checks.json
      observation.across_master_restart: its state at both observations is
      one with renews false) has an expiry that is compared, and MONOTONE:
      equal or later, never earlier. ACROSS A MASTER RESTART (a blockmaster
      restart completed ok between the two observations, its complete's
      started_wall_ns recorded) it is at most that wall time + the row's TTL
      + slack; ACROSS NO RESTART at most the later reading's end in wall
      time (from_wall_ns + mono_ns - from_mono_ns; in a history before
      from_wall_ns, mono_ns + the history's fit from the printed validity,
      and no ceiling when there is no fit) + the row's factor x TTL + slack.
      In a history that records no restart's started_wall_ns at all, the
      expiry across its master restart is not compared. A time_derived step
      whose fact moved within these bounds is time alone, every other kept
      fact equal. RELEASE (checks.json observation.release_on_delete): a
      delete (ok or unknown) of a volume the history shows restored from a
      source, invoked and completed between two observations of the source,
      lets the source's HEAD generation move later, by at most the number of
      such deletes between (ok and unknown), and nothing else; a refused delete allows nothing. OBSERVATION: a lease printed in its expired state with an
      expiry after the reading's end in wall time + skew/2 (the row's
      skew_seconds) FAILS; an observation without from_wall_ns is not
      checked.
      Each refusal belongs to a LIMIT: the generator's gen_step names the
      limit a negative operation probes; other refusals are "ordinary <verb>".
      Every refused attempt of a rerun request is a refusal of its limit
      (a refusal a later attempt replaced is still judged and counted).
      RERUN_GUARD: an observe record "rerun_guard" {action, attempt,
      elapsed_ms} says the wall-clock guard, not the declared count, ended a
      request's attempts; the limit that request probed (its latest invoke on
      the volume before the record) is then UNKNOWN, whatever was judged.
      The findings report judged / refusals per limit. FAIL if a judged
      refusal shows a different state; UNKNOWN if a limit that occurred has
      no judged refusal; PASS only if every limit that occurred was judged at
      least once and none changed anything; FAIL (not exercised) if there was
      no refusal at all, like the other checkers. A negative operation
      answered ok or placed as taking effect is a FAIL ("negative not refused").
      A placement that shows no effect counts as a refusal. Without a placement
      that proves either, the negative remains UNKNOWN.
      REFUSED_EFFECT: a refusal with a definite, documented change, its
      complete carrying result.effect {part, to, cite}. The effect is a
      state that stays, judged on the same two observations as a refusal:
      after the operation effect.part HAS the documented state (the product
      reader's effect_state; before it, another value or already this one,
      as for a repeated refusal), and every other compared part is
      unchanged; anything else FAILS. A condition the observation cannot
      evaluate (a stderr not recorded) leaves it NOT JUDGED, never passed.
      Baseline and limits as for refused. A
      refused_effect without its effect breaks the writer's rule: the
      history is unreadable (UNKNOWN for every checker)
  C7  after a delete with outcome ok, the volume's next observation shows HEAD
      in state deleted (the tombstone), and its directory holds exactly HEAD
      and VOLUME: any pool, seg, root or RETENTION object is a FAIL, and so is
      a missing HEAD (the tombstone keeps a later volume of the same name out
      of this directory). In v1 a create of that name afterwards is refused
      (FailedPrecondition: the master keeps the name's deletion reservation).
  DUR durability with flush: a write is durable once acknowledged with its
      fsync (a write record without "flush": false), or once a later flush
      of its volume is acknowledged; a flush with outcome unknown makes
      nothing durable. An unknown write may take effect until its holder is
      known dead. A holder kill (args.volume) reaches that volume only, a
      master kill no volume, a kill naming no volume every volume (noted).
      After a kill that reaches its volume a block may read only its last
      durable value, the value of a write invoked after it, or of an unknown
      write whose holder was alive after the durable point; anything else
      FAILS (an older value no open unknown explains, content no write
      produced, ZERO when a durable write exists). The kill settles the
      unknowns: from the first read after it the value is stable, and a
      change with no write in between FAILS. Counted on PASS: "acknowledged,
      not flushed, lost: n" and "unknown write landed after a later durable
      write: n". Without a kill, C1's rule judged the same way.
      No kill and no unflushed write: FAIL (not exercised)

  C6  bounds and "none stays unknown". Latency: an operation is judged only
      against a bound an operator page states (BOUNDS, with its page and
      line); a verb without one is NOT JUDGED and listed ("no stated bound"),
      and so is an operation open while a process was down (the table holds
      no per-fault bound). Recovery: a holder (blockvolume) restart must be
      followed by a healthy observation with healthy true by the pages'
      deadline, on the history's clock: max(the holder kill's completion +
      the re-grant 65 s, the restart's completion) + the start wait 30 s
      (RECOVERY); a blockmaster restart, for which the pages
      state no bound, and a holder restart a master fault overlaps, are NOT
      JUDGED and listed. A holder the unit starts again after a master
      outage (a unit_restart record whose exit lies before the master's ok
      restart completed) is shown serving by max(its exit + regrant, that
      restart's completion + master_barrier) + start wait, or it is a
      violation (unit_restart_findings); master_barrier is the one of the
      cluster's format level at that restart (level 1 50 s, level 0 65 s;
      with no level shown a verdict both levels give, else UNKNOWN). A
      unit_restart whose record shows its launch begun more than
      UNIT_LAUNCH_ALLOWANCE_S after its due time (exit + RestartSec) is the
      runner's lateness, coverage (unit_restart_runner_late), not timed; a
      record whose launch timing is partial, mistyped or inconsistent is
      invalid evidence, coverage (unit_restart_timing_invalid), not timed. An
      UPPER bound only: returning
      earlier is never judged (a lease the master still holds is renewed at
      once). Unknowns: a resolution point is a `healthy`
      observation with healthy true and no operation in flight, or the end
      record. Every operation whose outcome is unknown (or that never
      completed) is due at the first point after it, and must be RESOLVED by
      an observation after that point (after its completion when the point is
      the end): a write by an ok read of the same block returning its value
      (took effect) or a value the block allowed before it (did not); a
      snapshot by HEAD's snapshot names against the observation before it
      (its name present: took effect; absent: did not; another name lost: a
      third state), or, only when neither observation records the names,
      by the volume's root/ objects (a new root: took effect; the same
      roots: did not), the note saying which rule judged it; a delete, move
      or restore by the status (HEAD) and the listing; a verb the product
      places so (product PLACED_RIGHT_AFTER, a head_commit placement
      row: a cut) by the next observation of its volume after it, against
      the one right before its invoke, reading on while the product says it
      may still be in flight, not by a healthy point: took effect, did not,
      or superseded by a later committing operation (the row's
      superseded_by) answered ok; another operation between outside the
      row's allowed_between leaves it unplaced. FAIL on a third state,
      on an unknown no clean observation places (none after the point, or the
      volume or block changed in between), on a run whose last healthy
      record is not healthy, and on a kill with no healthy point after it.
      A volume's intended state (product LIFECYCLE): held after an ok
      attach; not held after an ok stop, move (a hand-off: nothing serves
      the volume until the next attach) or delete; unsettled after one of
      them answered unknown. An unknown attach, stop or move (product
      NEEDS_SETTLED; a delete has its own observation rule) is resolved by
      a `settled` observation of its volume (counted once) within the
      recovery deadline max(the latest kill reaching the volume before its
      end + regrant, its end) + start_wait, or its end + regrant +
      start_wait with no kill; none in time FAILS ("unsettled"). Another
      lifecycle operation of the volume invoked first, inside the deadline,
      supersedes it (noted; the verb's own rule then places it). A verb
      with an observation rule (delete, move) is still checked by it for a
      third state. Any `third_state` entry of a healthy record FAILS.
      A read changes nothing and needs no placing; an unknown of another
      verb has no rule and makes the verdict UNKNOWN. Every judged verdict
      carries the finding "unknowns resolved: <n>" (a run with healthy
      points and n = 0 PASSes; the night requires n > 0 in some run). FAIL
      (not exercised) if the history holds neither an unknown nor a healthy
      record. AFTER A STORE FAULT: a `store_pause` record (the driver paused
      the store around one operation, then continued it) is followed by the
      requests the run issues on that volume before its next step (the
      record's followups: a later snapshot and a detach); every one it names
      must run and answer ok, and at least one must run, or C6 FAILS: the
      store fault must leave the volume usable.
  VF  every read-only store verify the run recorded is clean: an observation
      the product reader names (VERIFY_VERBS; v3block: v3_op_verify and
      v3_op_verify_orphans) holds the verify's own answer, decoded as its
      typed result (the product reader's verify_result, never a text
      search): exit 0, the pass complete and no finding is clean; a
      finding, or exit 3, FAILS, naming each; with orphans asked, the pass
      must say it checked them and an ORPHAN finding (a name no reachable
      root names) FAILS too. An incomplete pass (exit 1), an answer that
      does not decode, or one whose exit and result disagree is UNKNOWN:
      not evidence. FAIL (not exercised) when the history holds none.
  AW  a required wait answered: every await record that states what it
      requires (expect "later": the field a number that moved later; hold:
      a field that keeps its first value, the intended holder) answered ok;
      a timeout, an unreadable field, a number that moved earlier or a held
      field that changed FAILS, naming the record. FAIL (not exercised)
      without one.
  NB  every intended process started the NEW build: for each binary the
      run renamed in (the product's INSTALL_VERB record: its name and the
      build's product.sha), each process it starts (the product's
      launch_key) that the history launched has its last ok launch, before
      any later rename of that binary to another build, after the rename
      and naming that build; FAIL naming each other one.
  BL  the backlog the old build leaves for the first new-build cleaning: the
      last observation of each volume before the upgrade (the first record
      the product reader names in UPGRADE_MARKS), counted by its backlog
      (objects by kind; the unreachable ones HEAD no longer names). FAIL
      when no volume holds an unreachable object there (the cleaning would
      pass with nothing to remove), or when the history has no upgrade.
      Then each such volume after the swap (the rc.1 bar): the maintenance
      observation (product MAINTENANCE_VERBS) of the first new-build pass
      (a completed pass count of 1) must show roots and segments removed
      (> 0); a later completed pass that removed nothing with no error, and
      the volume's next observation: zero unreachable roots, or FAIL. No
      such pass or observation: FAIL, not judged (a holder status without
      its maintenance loop, or a run that did not wait).
  TM  the pages' timing rules for a start (checks.json start_after): after
      a completion (ok) of the row's verb on a volume, the next invocation
      of its then verb on that volume comes within within_seconds, or at
      least else_not_before_seconds later, on the history's clock (the
      records' mono_ns); a gap between the two FAILS, naming both records.
      FAIL (not exercised) when no such pair is in the history.
  FM  T8's forced move after a network cut of host 0 (checks.json net_cut):
      on the history's clock, a move admitted before the barrier's floor (the
      last pre-cut lease expiry + the skew) or refused after its ceiling (the
      cut + the recovery regrant) FAILS; host 1's image is one cut's (the
      last published on host 0, or a later one of unknown outcome), never a
      mix, and the move's kept generation is host 1's; writes acknowledged
      after it are an expected, counted loss (unread ones coverage, never a
      silent zero), a loss before it FAILS; with no kill, host 0's last
      acknowledgement precedes host 1's first serving observation; the
      returning host 0 never serves and exits moved_exit (moved_reason).
  NH  T8's partition heal (checks.json net_cut): V1, no write to a host-0
      volume invoked after the cut + the serving bound is acknowledged until
      host 0 serves again; V2, after the uncut host 0's holder serves again
      by max(the cut + regrant, the uncut + holder_retry) + the start wait, every read
      there returns what was acknowledged (overlaps allowed), and host 1
      keeps serving through the cut.
  MO  a short master outage interrupts nothing (checks.json master_outage):
      the window runs from an ok kill of the master's completion to its next
      ok restart's completion on the history's clock; one at most
      max_seconds long is judged, a longer one (or one never restarted) is
      NOT JUDGED and listed. Inside it: every write invoked is answered ok;
      every single-look healthy record (result.look "single", one per look)
      shows no volume intended to be held (or with no lifecycle record) not
      serving, the others noted; and every holder identity such a look
      shows equals the last one recorded before the kill. A judged window
      with no write or no look is UNKNOWN ("short master outage not exercised
      in window"). Reported: "short master outages judged: <n>". FAIL (not
      exercised) when the history holds no ok kill of the master.
  WP  the guest write pause of one cut's barrier, less the device sync
      inside that pause, is within the product's budget W (the reader's
      WRITE_PAUSE_BUDGET_NS, a constant no run can loosen; block: 4 ms plus
      one device flush of the dirty tail since the pre-barrier sync, the
      v1.1 cost table). Per cut the judged value is pause - sync
      (BarrierPauseNs - SyncNs; SyncNs runs from the barrier lock to after
      the sync, inside the pause), idle and under load.
      Sources, typed only: every ok answer of the reader's
      WRITE_PAUSE_VERBS (answer_pause: the pause, the in-pause sync and the
      per-candidate operations in the pause), and every observation's last
      cut (observed_cut: the holder process, its cut count and the same
      three values of the cut). A reading of the same process and count as
      the reading before it is the same cut, counted once; a reading whose
      count rose by exactly the number of ok cut operations between it and
      the reading before it is the last of those operations' cut, counted
      once (the larger pause, the smaller sync and the larger operation
      count judged, a difference noted); any other rise is a cut of its
      own. A cut is under load when a guest I/O operation (the reader's
      GUEST_LOAD_VERBS) of its volume was in flight over its interval (an
      answered cut: its invoke to its completion; a cut seen only in an
      observation: over the whole span since the reading before), idle
      when none was, else not placed (measured, in neither class). FAIL
      naming every cut whose pause - sync is over W with its pause, sync
      and pause - sync, and every cut with per-candidate operations in the
      pause (PauseCandidateOps > 0: the pause must do O(1) work); a total
      over W whose excess is all in-pause sync is a named finding ("total
      over W by the in-pause sync only: pause X, sync Y, pause-sync Z"),
      not a FAIL. Otherwise UNKNOWN (never PASS) when no ok cut carries its
      pause, when an ok cut or a counted cut lacks it, when a measured cut's
      sync is not recorded (never a PASS by subtracting zero) or is longer
      than its pause (the record contradicts itself), when no idle cut is
      measured, or when the history holds guest I/O and no cut under load
      is measured; else PASS. Reported: each cut's pause, sync and pause -
      sync, and per class the maxima of pause - sync, of sync and of pause;
      cuts whose answer or observation carries no PauseCandidateOps (a
      product build that sends none) are noted, the value never invented.
      WP gates a run only where a scenario names it in --checkers
      (NAMED_ONLY).
  GT  named product tests, each run K times in its own process (the reader's
      GO_TEST_VERB summary of a v3_go_test step, and its GO_TEST_RUN_VERB
      record of each run): per test, FAIL when any run did not pass (a
      failed, skipped, timed-out or unknown run: pass is the test's own
      pass event and exit 0), when it ran fewer times than asked (a test
      that never ran, a failed build, an interrupted step: never read as a
      pass) or when the record contradicts itself; a step with run records
      and no summary is judged from those records. Each test's finding names
      "k/K failed (r%)" (K the runs made) and its failing runs with their
      first error lines. UNKNOWN when the history holds no go_test record.
      GT gates a run only where a scenario names it in --checkers
      (NAMED_ONLY).
  UP  the native upgrade v1.0 -> v1.1 and the old build put back (the
      product reader's record_version, newer_version_refusal, UPGRADE_*,
      FINAL_START_STATUSES). The builds: old is the build of the last ok
      start before the first binary install, new the first install's build
      that is not it; a back cell is an install of the old build after one
      of the new. The CLI that answers an observation is the build of the
      last UPGRADE_CLI install before it (none recorded: not classified); a
      start's build is its recorded build, else that of the last
      UPGRADE_HOLDER install before it.
      1. Per volume, over the observations with a readable HEAD and its
      head_version, the version never decreases, and each rise lies
      between two observations that bracket an ok cut or snapshot of the
      volume (UPGRADE_COMMIT_VERBS) after any start between them: a rise
      across a start with no commit, or with no commit at all, FAILS (HEAD
      turned version 1 at a start); one bracketing only an unknown commit,
      or a commit then a start, is UNKNOWN (not placed).
      1b. A record the new build commits follows the level its holder
      attached at (the format gate: attach_level, from the holder's
      FormatV11 and FormatLevelBehindVolume as an observation between its
      start and the reading records them): an ok commit that advanced the
      record's gen leaves version 1 or more at level 1, version 0 at level
      0; at level 0 behind a version-1 record it is noted. No level
      recorded is UNKNOWN, never PASS.
      1c. The store upgrade follows the attach level (upgrade_pass, the
      holder's compare pass state as an observation records it): a holder
      observed attached at level 0 (not behind) shows no pass (UPGRADE_PASS_NONE),
      else FAIL; a failed pass FAILS. Per new-build start (until the
      volume's next start): an ok commit whose next observation shows the
      pass running FAILS (committed while it ran: the pass holds every
      commit until it ends); a commit answered with the pass's typed hold
      (upgrade_pass_held) by a holder attached at level 0, or after an
      observation of that start showed the pass ended, FAILS; one with no
      observation of the pass before or after it is UNKNOWN. Cells clean
      and unclean (run_header upgrade_cell): no observation of a holder
      attached at level 1 showing the seeded upgrade (clean), or the compare
      pass running or done (unclean), is not exercised.
      2. Every observation by the old CLI of a volume whose last known
      head_version is 1 or more must answer the newer-version refusal
      (code internal and exactly the product's text, any version N >= 1):
      a readable HEAD there FAILS (the old build read a newer HEAD), any
      other error FAILS (not the refusal), no answer is UNKNOWN.
      3. Zero writes by the old build: for each volume the old build
      started after it was installed again, HEAD's gen at the last new-CLI
      observation before that install equals the gen at the first new-CLI
      observation after the new CLI's reinstall, made before any new-build
      start of the volume; either observation missing is UNKNOWN for that
      volume.
      4. Each start of the old build on a volume with a HEAD of version 1
      or more, or with a v1.1 local store, must never serve: an ok start
      FAILS (the old holder served); a refused one passes; one that exited
      (its exit status recorded) passes when the observations bracketing it
      show HEAD's gen unchanged and no I/O served (start_effect), FAILS
      when they show it took effect, and is UNKNOWN unbracketed (an exit
      record alone shows no absence of effect); the status is noted:
      by design a v1.0.x holder refuses the volume, writes nothing (item
      3) and exits with a status its unit treats as retryable (75 at the
      grant gate, 1 at the store marker; docs/releases/v1.1.md), not
      v1.1's final FINAL_START_STATUSES. No exit status is UNKNOWN. A local store is v1.1 once an ok start of the
      new build of that volume on that server attached it at format level 1
      (the level is the master's and only rises): the level an observation
      of that start records (attach_level, else assigned_level), else level
      1 when an ok finalize (FINALIZE_VERB) answered before that start. A
      new-build start at level 0 leaves a v1.0 store, so the old build's
      start after it is a rollback (item 4r). An old start after a
      new-build start whose level the history does not tell (no such
      observation, no ok finalize before it) is UNKNOWN, never judged by
      assumption.
      4r. A rollback at level 0: an old-build start on a store the new
      build attached at level 0 only (typed evidence as in item 4), the
      record still version 0, must serve: the start ok (refused or failed
      FAILS, unknown is UNKNOWN); every observation of that volume by the
      old CLI after the old build came back reads the record (a
      newer-version refusal or another error FAILS); every read of the
      volume after the start returns an acknowledged content (C1's replay;
      else FAIL). It is exercised by an ok start, a record the old CLI read
      and a matching read after it; a rollback missing either is not
      exercised. With a rollback judged and no newer record or v1.1 local
      store, items 2, 3 and 4 are not applicable (noted), not unexercised;
      with only untold levels they are UNKNOWN. Item 3 skips a volume whose
      old starts are all rollbacks (a rollback serves, and may write).
      4b. No version-1 record without the gate: on a volume whose first ok
      holder start ran the old build, the first observation with
      head_version 1 or more must follow an ok finalize; none before it
      FAILS (the format moved without the gate); a finalize answered
      unknown (or not at all) before it, and no ok one, is UNKNOWN; a
      history in which no observation records a new-build holder's attach
      level (a build before the gate) leaves it UNKNOWN.
      5. No back cell: items 2-4 not exercised (coverage), never PASS by
      absence; so is an item a back cell gives nothing to judge. A run
      whose header declares no back cell (run_header upgrade_back "", gate
      row 2) and holds none: items 2-4 not applicable (noted). No
      observation with head_version: UNKNOWN.
      Items 2-5 are the back cell's: a run whose header names a gate cell
      (run_header upgrade_cell rolling or finalize, GATE_CELLS) is judged
      by rows 5 and 6 instead.
      Row 5 (cells rolling and finalize), before the first finalize that
      answered ok or unknown: no observation reads a version-1 record; no
      holder is observed attached at, or assigned, a level above 0; no
      answer carries the format gate's typed refusal (typed_reason
      BINARY_TOO_OLD); every start of the old build on a volume the new
      build committed answers ok (no stranded volume: refused or failed
      FAILS, unknown is UNKNOWN). The rolling cell with no such start, or
      with no new-build commit judged at level 0, is not exercised.
      Row 6 (cell finalize). Only typed fields decide (product #939). The
      finalize blocks only on a fresh report below level 1 of a process
      holding a volume (product finalizeCheck, INV-FMT-FINALIZE-001): a
      held volume with no report or a stale one, a host with no report,
      and an old process holding nothing are listed and do not block. By
      the history (finalize_blockers): a host where an old-build holder
      runs (an ok start not ended since, after the master's last start)
      blocks; one whose running old holder started before a master
      restart may (the new master holds no report until a heartbeat); one whose old holder
      ended within the freshness window (FRESHNESS_WINDOW_NS) before the
      finalize, or whose end or start answered unknown, may; one whose old
      holder ended earlier, or before a master start, an idle host, and a
      host retired since do not. A finalize refused with the typed hosts
      refusal (finalize_refused_hosts, FORMAT_HOSTS_TOO_OLD) must name
      every host that blocks (naming another is noted, a maybe one is not
      judged); one answering ok with a blocking host FAILS, with only
      maybe ones is UNKNOWN; the first ok must not say already. After it, a hosts refusal or
      a fresh raise FAILS (the level dropped), and every holder the new
      build starts must be observed attached and assigned at level 1 (no
      observation of either level is UNKNOWN).
      Placement reads only live reports: a host is refused as a placement
      or move target while an old holder runs there, by the history (the
      latest start of a volume on it ran the old build and answered ok,
      after the master's last start, with no kill, stop, move or forced
      move of that volume and no retire since); an emptied host's report
      expires after the freshness window (blockmaster --freshness-window,
      30 s by default) and one not reported to this master is placeable
      (#942), so a move to such a host is noted, not judged. A move or
      forced move to a host running an old holder after the ok finalize
      must be refused with typed_reason BINARY_TOO_OLD: accepted FAILS,
      refused without that typed reason FAILS, unknown is UNKNOWN; a dry
      run's preview carries no typed reason (#939 types the move, not the
      preview), so a refused dry run is noted, an admitted one FAILS. After
      a refusal HEAD's epoch at the first observation after equals the last
      before (else the volume did not stay: FAIL). A move to an old host
      that has not reported to this master is not judged. Moves are judged
      when the history holds them and are not required: a finalize cell
      with none is not unexercised for them (the product's
      TestFormatGateRefusesPlacementAndMoveOntoAnOldHost, the grant gate
      refusing an old binary typed, and row 3's cell, an old binary on a
      v1.1 store refused at the store marker with zero writes, cover it). A finalize answered unknown leaves the rows after it
      UNKNOWN. Not exercised: no refused finalize naming an old host, no ok
      finalize, no new-build start after it with its level, or no commit
      judged at level 1.
      FAIL on any violation or coverage finding; else UNKNOWN on any
      unknown; else PASS. UP gates a run only where a scenario names it in
      --checkers (NAMED_ONLY).
  RG  resource growth over a soak's samples (the product reader's
      RESOURCE_SAMPLE_VERB records, RESOURCE_SERIES and RESOURCE_CAP): one
      series per owner and name (a holder's rss, heap_inuse, fds, threads
      and wal; a volume's objects), its points the samples' non-null values
      on the history's clock (a null is not a sample). A holder's owner is
      one process lifetime (RESOURCE_LIFETIME: its name, pid and start
      time): a restart starts a new series with its own warm-up. The first hour of a
      series is its warm-up and is not judged; a series is judged with at
      least RG_MIN_POINTS points over RG_MIN_SPAN_H hours after it, else it
      is noted not judged (too few samples). Rule slope: the least-squares
      slope per hour over the judged span, the slope over its last 8 h (two
      4 h windows) and the max are reported; UNBOUNDED (FAIL) when the
      whole-span slope is above the bound AND the last 8 h's slope is still
      above half of it (a series that levels off has a late slope near 0;
      one early high window cannot excuse a steady leak). A volume's objects
      with its maintenance pass on are judged less the operation receipts
      the history accounts for (one per RESOURCE_CONSERVED receipt_verbs
      request on it answered ok before the sample, capped at receipt_trim:
      the product keeps receipts until it holds that many), printed as
      "receipts subtracted: n". Rule drain: the
      judged span is cut into 4 h windows counted back from its last point
      (a part shorter than 4 h at its start is no window); the floor and top
      are the span's min and max, and every window holds a point within the
      bound (a fraction of top - floor) above the floor, else FAIL (never
      drained in that window); a window without a point is not judged. The
      cap: every sample's allocated bytes at most its apparent bytes plus
      one filesystem block (the sample's block size, else the reader's
      default for a legacy sample with no state, said), else FAIL; the cap
      is judged on its own evidence (the samples holding both sizes and, for
      a sample with a state, its measured block size: a null block size is
      no evidence, and it is owed like the sizes), and a run with none is
      UNKNOWN. The
      result's coverage gives, per series
      name, the judged series, their owners and the series too short to
      judge (a note per name: n = 1 is a claim about one process), and
      what the run does not sample at all (the reader's
      RESOURCE_NOT_SAMPLED, named "not covered by this run"). FAIL on any
      finding; else UNKNOWN when some series name has no judged series at
      all (or no sample was recorded), or when an owner is not covered:
      every holder lifetime the sampler saw active owes each holder series'
      value and the cap's, unread (a read failed: the sample's unread list)
      in at most RG_MAX_UNREAD_FRACTION of its active samples, and every
      holder and volume owes its identity or listing read in at most that
      fraction of its samples; a positively stopped holder or absent volume
      owes nothing (the sample's state); a sweep whose enumeration of the
      holders failed (RESOURCE_ENUMERATION_KIND) is owed beyond that
      fraction of the sweeps too. A DECLARED WINDOW THAT COVERS THE STORE
      (checks.json unknown_windows, by declared_windows over the product's
      rows): a sample read from the store (the reader's
      RESOURCE_STORE_READS kinds: a volume's listing, through the filer)
      that went unread (state unread) made inside one, after its apply's ok completion and before or at its
      end (an unclosed window runs to the end of the history), is owed
      nothing: neither counted unread nor counted as a sample owed. A row
      covers the store when its declared scope is shared_backend (its
      fault's process is the shared backend every volume's store is on: the
      store a volume's listing reads) and its apply names no volumes or the
      sample's volume; a per_volume row's process is not that store and
      covers nothing. A read outside every window, inside an undeclared
      fault or inside a window that does not cover the store still counts.
      A holder's identity (read from the ownership ledger and the holder's
      status address) and a value unread in an active sample (a holder's
      values, the cap's) are not excused: none is read from the store.
      coverage.excused names every excused read, per owner: the read, the
      count, the samples' seqs and the windows (key, scope, apply seq, proof
      seq, end seq); a note says each. coverage.unread reports, per
      owner lifetime and value unread, the count and fraction over the
      whole span and over its last 8 h (the late slope's window): report
      only, the rule is the whole span's. A soak a cap ended is capped
      (coverage.capped, findings "capped: ..."): no sampler end record, a
      sampler stopped by its duration or context, or an activity it waited
      for ended by its own hard bound (RESOURCE_END_VERB,
      RESOURCE_CAPPED_STOPS); capped is UNKNOWN, never PASS, and a growth
      found in it still FAILs. Never PASS on too few samples or on one
      owner's evidence for another's; else PASS. judged counts the series judged. RG gates a run only where a
      scenario names it in --checkers (NAMED_ONLY).

A fault is an operation of module Runner (verbs fault_apply and fault_restore,
args fault_key, resource, vm_id), never a record kind of its own. A fault is
ACTIVE from its apply's INVOKE to its restore's COMPLETE, the widest interval:
fault_windows() is that definition and every checker bound to faults uses it.
After a fault operation whose outcome is unknown, C1 C2 C3 answer UNKNOWN: the
history does not map volumes to resources, so no volume is judged.

The shadow (spec S3): per volume and block, the set of values the block may
hold. A new volume holds zeros. An acknowledged write makes its value the
only one; a write whose outcome is unknown adds its value, and that value
stays possible beside every later one (the runner cannot know that the write
can no longer land). A restore target starts as its snapshot's sets.
"""
import argparse
import hashlib
import importlib.util
import json
import math
import os
import re
import statistics
import sys
import time

ZERO = None       # sha256 of one block of zeros, the product's block_bytes: set by load_product
KINDS = {'invoke', 'complete', 'observe', 'end'}   # a fault is an operation of module Runner, not a kind
# refused_effect: the product refused definitely and made a definite,
# documented change; its complete carries result.effect {part, to, cite},
# copied by the runner from the outcome map. It is "not ok" everywhere, and
# C5 judges its change strictly.
OUTCOMES = {'ok', 'refused', 'refused_effect', 'unknown'}
REFUSALS = ('refused', 'refused_effect')

# The product description: a directory holding checks.json (see the runner's
# packs/<product>/product/). Its facts fill the tables below, and its reader
# module (checks.json reader.module) reads observations and places operations.
# The default is the block product, so a call without --product is unchanged.
DEFAULT_PRODUCT = os.path.join(os.path.dirname(os.path.abspath(__file__)), os.pardir, 'packs', 'v3block', 'product')
CHECKS = {}        # checks.json as read
PRODUCT = None     # the product's reader module
BOUNDS = {}        # C6 latency bounds: verb -> (seconds, cite); filled in place by load_product
RECOVERY = {}      # C6 recovery terms: term -> (seconds, cite); filled in place by load_product
STATE_PARTS = ()   # the observation parts compared, in checks.json's order
REQUIRED_PARTS = ()   # of those, the parts C5 requires in both observations of a judged refusal
MASTER = None      # the fault target whose role is master
MASTER_OUTAGE = None   # MO: (max seconds, cite) of an outage the pages say interrupts nothing, or None
NET_CUT = None   # FM: checks.json net_cut (the network cut's names and the forced move's), or None
UNKNOWN_WINDOWS = ()   # C0: checks.json unknown_windows (the declared fault windows an unknown that resolves is excused in)
HOLDER_PREFIX = None   # a process whose name starts with this is a holder
PLACED_BY_OBSERVATION = ('write',)   # extended by the product's PLACED_BY_STATUS


def _load_module(name, product_dir):
    """The reader module, by file: <product_dir>/<name>.py, else the file of
    that name beside this one. By file, not by import: the checkers run under
    python -I, which puts no script directory on the path."""
    for d in (product_dir, os.path.dirname(os.path.abspath(__file__))):
        path = os.path.join(d, name + '.py')
        if os.path.isfile(path):
            spec = importlib.util.spec_from_file_location(name, path)
            mod = importlib.util.module_from_spec(spec)
            spec.loader.exec_module(mod)
            return mod
    raise FileNotFoundError('reader module %r: not in %s nor beside the checker' % (name, product_dir))


def load_product(product_dir):
    """Read checks.json from `product_dir` and load its reader module. The
    tables BOUNDS and RECOVERY are filled in place (a test may patch them)."""
    global CHECKS, PRODUCT, STATE_PARTS, REQUIRED_PARTS, MASTER, HOLDER_PREFIX, PLACED_BY_OBSERVATION, ZERO, MASTER_OUTAGE, NET_CUT, UNKNOWN_WINDOWS
    with open(os.path.join(product_dir, 'checks.json'), encoding='utf-8') as fh:
        checks = json.load(fh)
    mod = _load_module(checks['reader']['module'], product_dir)
    mod.bind(checks)
    if hasattr(mod, 'bind_product_dir'):
        mod.bind_product_dir(product_dir)
    parts = tuple(checks['observation']['compared'])
    mod.observed_state({'result': {}}, parts)   # a part the reader cannot read fails here, not mid-run
    required = tuple(checks['observation'].get('required', ()))
    if set(required) - set(parts):
        raise ValueError('required parts %s are not compared parts' % ', '.join(sorted(set(required) - set(parts))))
    CHECKS, PRODUCT, STATE_PARTS, REQUIRED_PARTS = checks, mod, parts, required
    ZERO = hashlib.sha256(bytes(checks['block_bytes']['bytes'])).hexdigest()
    BOUNDS.clear()
    BOUNDS.update({r['verb']: (r['seconds'], r['cite']) for r in checks.get('bounds', [])})
    RECOVERY.clear()
    for r in checks.get('recovery', []):
        if 'by_format_level' not in r:
            RECOVERY[r['term']] = (r['seconds'], r['cite'])
            continue
        # A term keyed on the cluster's format level: {level: (seconds, cite)}.
        by = r['by_format_level']
        if 'seconds' in r or not isinstance(by, dict) or not by or not all(
                k.isdigit() and isinstance(v, dict) and set(v) == {'seconds', 'cite'} and isinstance(v['seconds'], (int, float))
                and not isinstance(v['seconds'], bool) and v['seconds'] > 0 and v['cite'] for k, v in by.items()):
            raise ValueError('recovery %r: by_format_level is {level: {seconds, cite}}, with no seconds of its own' % r.get('term'))
        RECOVERY[r['term']] = {int(k): (v['seconds'], v['cite']) for k, v in by.items()}
    roles = {}
    for t in checks.get('fault_targets', []):
        roles.setdefault(t.get('role'), t)
    MASTER = roles['master']['name'] if 'master' in roles else None
    HOLDER_PREFIX = roles['holder'].get('prefix') if 'holder' in roles else None
    PLACED_BY_OBSERVATION = ('write',) + tuple(mod.PLACED_BY_STATUS)
    rows = checks['finding_kinds']['rows']
    kinds = {r['case']: r['kind'] for r in rows}
    if len(kinds) != len(rows) or set(kinds.values()) - set(KIND_NAMES) or set(CASES) - set(kinds):
        raise ValueError('finding_kinds: each case once, a kind of %s, every case of %s' % (', '.join(KIND_NAMES), ', '.join(CASES)))
    FINDING_KINDS.clear()
    FINDING_KINDS.update(kinds)
    mo_row = checks.get('master_outage')
    MASTER_OUTAGE = (mo_row['max_seconds'], mo_row['cite']) if mo_row else None
    NET_CUT = checks.get('net_cut')
    UNKNOWN_WINDOWS = unknown_window_rows(checks.get('unknown_windows', []))


# The scopes of a declared fault window (checks.json unknown_windows scope):
# shared_backend, the fault's process serves every volume (an apply naming no
# volumes covers every volume); per_volume, it serves some volumes (its apply
# must name them: one naming none covers nothing, and says so).
WINDOW_SCOPES = ('shared_backend', 'per_volume')


def unknown_window_rows(rows):
    """checks.json unknown_windows, checked: each row a non-empty
    fault_key_prefix, a subjects_arg, a scope of WINDOW_SCOPES and a cite;
    ValueError otherwise."""
    if not isinstance(rows, list) or not all(isinstance(w, dict) and isinstance(w.get('fault_key_prefix'), str) and w['fault_key_prefix']
                                             and isinstance(w.get('subjects_arg'), str) and w['subjects_arg']
                                             and w.get('scope') in WINDOW_SCOPES and w.get('cite') for w in rows):
        raise ValueError('unknown_windows: each row a non-empty fault_key_prefix, a subjects_arg, a scope of %s and a cite' % ', '.join(WINDOW_SCOPES))
    return tuple(rows)


class Malformed(ValueError):
    pass


def read_history(lines):
    """Records in file order; Malformed for anything the writer never writes."""
    recs, open_inv, done = [], {}, set()
    last_mono = -1
    for n, raw in enumerate(lines, 1):
        raw = raw.strip()
        if not raw:
            continue
        try:
            r = json.loads(raw)
        except ValueError as e:
            raise Malformed('line %d: %s' % (n, e))
        if not isinstance(r, dict) or r.get('kind') not in KINDS:
            raise Malformed('line %d: no kind' % n)
        if r.get('seq') != len(recs) + 1:
            raise Malformed('line %d: seq %r, want %d' % (n, r.get('seq'), len(recs) + 1))
        mono = r.get('mono_ns')
        if not isinstance(mono, int) or mono < last_mono:
            raise Malformed('line %d: clock %r after %d' % (n, mono, last_mono))
        last_mono = mono
        if recs and recs[-1]['kind'] == 'end':
            raise Malformed('line %d: a record after the end record' % n)
        # The writer omits an empty volume (a kill, a restart, a healthy
        # record names none): it is the empty name, not a missing field.
        if r['kind'] != 'end':
            r.setdefault('volume', '')
        k = r['kind']
        if k == 'invoke':
            if not r.get('op') or not r.get('verb'):
                raise Malformed('line %d: invocation without op or verb' % n)
            open_inv[r['seq']] = r
        elif k == 'complete':
            of = r.get('of')
            if of in done or of not in open_inv:
                raise Malformed('line %d: completion of %r, not an open invocation' % (n, of))
            if r.get('outcome') not in OUTCOMES:
                raise Malformed('line %d: outcome %r' % (n, r.get('outcome')))
            if r['outcome'] == 'refused_effect':
                # The runner copies the effect from the outcome map; without it
                # the record breaks the writer's own rule, and nothing is judged.
                eff = (r.get('result') or {}).get('effect')
                if not isinstance(eff, dict) or not isinstance(eff.get('part'), str) or 'to' not in eff or not eff.get('cite'):
                    raise Malformed('line %d: refused_effect without result.effect {part, to, cite}: %r' % (n, eff))
            inv = open_inv.pop(of)
            if (r.get('op'), r.get('verb'), r.get('volume')) != (inv.get('op'), inv.get('verb'), inv.get('volume')):
                raise Malformed('line %d: completion does not match its invocation' % n)
            done.add(of)
        recs.append(r)
    return recs


def operations(recs):
    """(invoke, complete or None) per invocation, in invocation order."""
    comp = {r['of']: r for r in recs if r['kind'] == 'complete'}
    return [(r, comp.get(r['seq'])) for r in recs if r['kind'] == 'invoke']


def superseded(recs):
    """Invoke seqs of attempts a later attempt of the same request replaced.
    A rerun is never folded: each attempt is its own invoke and complete,
    its args carrying the request (whatever arg the action names it by) and
    "attempt": n, and the request's outcome is its LAST attempt's. Attempts
    of one request share verb, volume and every arg but "attempt", and are
    numbered on from 1; an attempt 1 (or a number that does not follow)
    starts a new request, so a later operation with the same args is its
    own. An invoke with no attempt is a request of one attempt."""
    groups, open_ = [], {}   # open_: key -> index into groups of its request so far
    for r in recs:
        if r['kind'] != 'invoke':
            continue
        args = dict(r.get('args') or {})
        n = args.pop('attempt', None)
        if n is None:
            continue
        key = (r['verb'], r.get('volume'), json.dumps(args, sort_keys=True))
        g = open_.get(key)
        if n != 1 and g is not None and groups[g][-1][0] == n - 1:
            groups[g].append((n, r['seq']))
        else:
            open_[key] = len(groups)
            groups.append([(n, r['seq'])])
    return {seq for g in groups for _, seq in g[:-1]}


FAULT_VERBS = ('fault_apply', 'fault_restore')


def fault_windows(recs):
    """The faults of the history: (fault_key, resource, start, end), start the
    seq of the apply's INVOKE, end the seq of the restore's COMPLETE with
    outcome ok, or None while the fault was never proven restored. The fault
    is active over [start, end]: the widest interval, so a checker never
    takes a moment the fault may have covered for one it did not."""
    out, open_ = [], {}
    for inv, comp in operations(recs):
        if inv['verb'] not in FAULT_VERBS:
            continue
        key = (inv.get('args') or {}).get('fault_key')
        if inv['verb'] == 'fault_apply':
            if comp is None or comp['outcome'] != 'refused':
                open_[key] = len(out)
                out.append([key, (inv.get('args') or {}).get('resource'), inv['seq'], None])
        elif key in open_ and comp is not None and comp['outcome'] == 'ok':
            out[open_.pop(key)][3] = comp['seq']
    return [tuple(w) for w in out]


def unknown_environment(recs):
    """The seq of the first fault operation whose outcome is unknown (or that
    never completed), or None."""
    for inv, comp in operations(recs):
        if inv['verb'] in FAULT_VERBS and (comp is None or comp['outcome'] == 'unknown'):
            return inv['seq']
    return None


# --- the kind of a finding --------------------------------------------------
#
# Every finding is of one kind, and the rule is DATA: checks.json
# "finding_kinds" maps each CASE a checker names to its kind. A VIOLATION is
# the history holding the evidence and the product breaking a rule on it;
# COVERAGE is the history lacking what is needed to judge; a NOTE is context
# and decides nothing. A checker names the case where it makes the finding
# (Finding(text, case), and the Coverage and Note shorthands), never its
# kind; a plain string names no case and is a violation. There is no fourth
# verdict: a FAIL whose findings hold coverage and no violation is a coverage
# FAIL ("fail_kind": "coverage", printed "FAIL (coverage)"); any violation
# makes it a violation FAIL. A coverage FAIL is never PASS, and judged 0
# stays FAIL. check() writes each verdict's "kinds" (one per finding) and,
# for a FAIL, its "fail_kind"; the findings' text is unchanged.

KIND_NAMES = ('violation', 'coverage', 'note')
# The cases this module names; checks.json must give each its kind.
CASES = ('not_exercised', 'context', 'unread_write', 'deleted_unobserved', 'unknown_unobserved', 'unknown_unplaced',
         'kill_restart_unhealthy', 'kill_restart_failed', 'kill_unrecovered_in_history', 'incomplete_history',
         'stall_harness', 'stall_product', 'restart_harness_ended', 'unit_restart_runner_late', 'unit_restart_timing_invalid')
FINDING_KINDS = {}   # case -> kind (checks.json finding_kinds), set by load_product


class Finding(str):
    """A finding that names its case (checks.json finding_kinds)."""

    def __new__(cls, text, case):
        s = str.__new__(cls, text)
        s.case = case
        return s


def Coverage(text, case='not_exercised'):
    """A finding of a case the run did not exercise (not_exercised by default)."""
    return Finding(text, case)


def Note(text):
    """A finding that is context (case context)."""
    return Finding(text, 'context')


def notes_of(items):
    """Each item as a Note, keeping one that already names its case (a list
    of context lines)."""
    return [x if hasattr(x, 'case') else Note(x) for x in items]


def kind_of(finding):
    """A finding's kind: its case's in checks.json; a plain string a
    violation."""
    case = getattr(finding, 'case', None)
    return 'violation' if case is None else FINDING_KINDS[case]


def fail_kind(findings):
    """A FAIL's kind: coverage when its findings hold coverage and no
    violation; otherwise violation."""
    kinds = {kind_of(x) for x in findings}
    return 'coverage' if 'coverage' in kinds and 'violation' not in kinds else 'violation'


def verdict(findings, unknown=False, judged=0):
    """A checker's verdict object. `judged` is the number of items the
    checker actually judged (its own count, machine-readable in --json)."""
    if findings:
        return {'verdict': 'FAIL', 'findings': findings, 'judged': judged}
    return {'verdict': 'UNKNOWN' if unknown else 'PASS', 'findings': [], 'judged': judged}


def c0(recs):
    """A refusal is expected only where its own invocation declares it
    (args.expect == "refused", one step of the scenario), never by verb.
    An I/O expected NOT to answer ok (args.expect == "not_ok", a device
    step of the scenario: a read or write to a holder past its fence) is
    accepted only on a cut-off host (its args.host must name one: absent or
    null is a finding, the step judged as undeclared): its args.host is the host of a
    net_cut fault (fault_key "net_cut:<host>") and its invocation lies
    inside that fault's proven window, bound to the latest cut naming the
    host and the step's volume invoked before it (after that cut's ok
    fault_apply completion, before the ok completion of its own
    fault_restore: the heal proven; an older cut's window never counts);
    anywhere else the declaration is the finding ("not_ok declared
    outside a cut-off host's fence"). Inside, it is judged by that
    declaration: an ok answer is the finding, an unknown or a refusal is
    the declared outcome (not an unresolved one; a write's unknown is still
    placed by C6 and its data judged by C1; NH and FM judge an ok past the
    fence too).
    An I/O to a cut volume declared recovering (args.expect ==
    "recovering", the probe series' after the heal) may answer anything:
    an ok is its first ok; a refusal or an unknown is accepted only when the
    history itself shows the volume still recovering: its invocation lies
    inside [the heal proven, the heal proven + net_cut recovering_seconds]
    (the heal: the ok completion of the fault_restore of the latest net_cut
    naming the volume invoked before the step, proven or not: an older
    cut's heal never counts) and no ok answer on that volume completed
    between the heal and the invocation; otherwise the declaration is the finding
    ("recovering declared outside a cut volume's recovery"). Accepting it
    takes nothing from C1 or C6: an unknown write declared so may have been
    applied (a new holder applies it and the answer is lost), so it stays in
    C6's resolution and C1 admits its old and its new value (as for every
    unknown write: neither reads args.expect). Either declaration excuses a
    device read or write only; on any other step it is a finding and the
    step is judged as undeclared.
    An UNDECLARED probe (a device read or write, args.probe true, no
    args.expect) of a cut volume is
    judged by its whole interval, never by when the series planned it: from
    its invocation to its completion (or the run's end when it has none).
    Its cut is the latest net cut invoked before it naming its volume, or a
    whole-host cut of its args.host; a newer whole-host cut with no
    args.host on the probe is ambiguous and excuses nothing (no older cut's
    band is borrowed). The band starts at that cut's
    fault_apply invocation + net_cut serving_bound_seconds -
    renewal_interval_seconds (the earliest the holder may fence) and ends at
    the cut's proof + serving_bound_seconds. A refusal, an unknown or no
    answer is C0's finding (as below) only when its interval ended before
    the band start, or it was invoked at or after the band's end; an interval
    that reaches the band (ends at or after its start, invoked before its
    end) is "in band, undeclared": no finding, no product evidence either
    way, its seqs listed under that name. C6's placement of an unknown write
    and C1's judgment of its data are unchanged (it may have applied).
    No outcome stays UNRESOLVED: an unknown completion that C6's resolution
    resolves (resolve_unknown, the same function: placed took effect or
    did not, or settled) passes; one unresolved, in a third state,
    unsettled, or of a verb with no rule fails.
    A DECLARED FAULT WINDOW (checks.json unknown_windows: a fault the
    history declares by its fault_apply and fault_restore of one fault_key
    with a row's prefix, e.g. the generator's store pause; declared_windows)
    excuses an unknown that C6's resolution leaves unresolved, and only one
    that resolves: the operation was invoked inside the window's proven
    span (after the apply's ok completion, before the ok completion of the
    first fault_restore of its key after it) on a volume it covers (the
    volumes the apply names in the row's subjects_arg; none named: every
    volume for a row of scope shared_backend, none for one of scope
    per_volume, which is then a finding), and the first observation (or read) of its volume after the
    window's end places it, through the same resolve_unknown and the same
    placement rules (took effect or did not; nothing changing the volume
    between), and no later observation of the volume, before a re-issue or
    a reset of it, shows a "did not" taking effect. The same checks apply
    when the ordinary placement (a healthy point) resolves an unknown
    invoked inside a window. Resolved, it is judged
    and noted ("unknown inside the declared fault window ..., resolved");
    otherwise ("... not resolved", a window never closed too) it FAILs.
    Outside every declared window the rule above is unchanged. The rule is
    window_resolution's, the one C6 applies to the same unknowns."""
    f, judged = [], 0   # judged: operations (requests, by their last attempt) with a known or resolved outcome checked
    env = []   # a stalled master restart stopped by something the history does not name: unknown environment
    declared_not_ok = []   # (invoke, complete) of the steps declared expect not_ok
    declared_recovering = []   # (invoke, complete) of the steps declared expect recovering
    in_band = []   # seqs of the undeclared probes whose interval reaches their cut's band
    window_excused = []   # notes: the unknowns a declared fault window excused, each resolved
    ops_ = operations(recs)
    cuts = net_cuts(ops_)
    if not ops_:
        return verdict([Coverage('no operation in the history: nothing was exercised')])
    run_end = max(r['mono_ns'] for r in recs)
    earlier = superseded(recs)
    points = healthy_points(recs)
    # C6 places nothing where it does not judge (an unknown environment, or
    # overlapping operations): there no unknown is resolved for C0 either.
    # The shadow is per (volume, block), so an overlap withholds placement
    # only on the volumes it touched (a restore: its source and its target).
    environment_known = unknown_environment(recs) is None
    overlapped = overlaps(recs)

    def placing_for(inv):
        vols = {inv.get('volume'), (inv.get('args') or {}).get('source') if inv['verb'] == 'restore' else None}
        vols.discard(None)
        return environment_known and not (vols & overlapped)
    for inv, comp in ops_:
        name = '%s %s seq %d' % (inv['verb'], inv.get('volume', ''), inv['seq'])
        if inv['seq'] in earlier:
            # An attempt a later attempt of its request replaced: the
            # request's outcome is the last attempt's, judged there. The
            # attempt itself must still have completed.
            if comp is None:
                f.append('no completion: ' + name)
            continue
        args_ = inv.get('args') or {}
        if (inv['verb'] in DECLARED_IO_VERBS and args_.get('probe') is True and args_.get('expect') in (None, '')
                and (comp is None or comp['outcome'] == 'unknown' or comp['outcome'] in REFUSALS)
                and probe_in_band(inv, comp, cuts, run_end)):
            in_band.append(inv['seq'])
            continue
        if comp is not None and comp['outcome'] != 'unknown':
            judged += 1
        if inv['verb'] in FAULT_VERBS:
            if comp is None or comp['outcome'] != 'ok':
                f.append('RUNNER failure, not a product result: %s %s seq %d %s: the environment is not known: %s' % (
                    inv['verb'], (inv.get('args') or {}).get('fault_key', ''), inv['seq'],
                    'never completed' if comp is None else 'outcome ' + comp['outcome'],
                    '' if comp is None else (comp.get('result') or {}).get('detail', '')))
            continue
        expected = (inv.get('args') or {}).get('expect') == 'refused'
        not_ok = (inv.get('args') or {}).get('expect') == 'not_ok'
        recovering = (inv.get('args') or {}).get('expect') == 'recovering'
        if (not_ok or recovering) and inv['verb'] not in DECLARED_IO_VERBS:
            f.append('expect %s declared on a step that is not a device read or write: %s' % ((inv.get('args') or {}).get('expect'), name))
            not_ok = recovering = False   # judged as undeclared
        if not_ok and not host_name((inv.get('args') or {}).get('host')):
            f.append('expect not_ok declared with no host (args.host %r): %s' % ((inv.get('args') or {}).get('host'), name))
            not_ok = False   # judged as undeclared: a cut's window is a host's, and no host names none
        if not_ok:
            declared_not_ok.append((inv, comp))
        if recovering:
            declared_recovering.append((inv, comp))
        if comp is None:
            f.append('no completion: ' + name)
        elif not_ok and not in_cut_window(inv, cuts):
            f.append("not_ok declared outside a cut-off host's fence: %s (host %r)" % (name, (inv.get('args') or {}).get('host')))
        elif not_ok:
            if comp['outcome'] == 'ok':
                f.append('declared not ok (expect not_ok) answered ok: ' + name)
            elif comp['outcome'] == 'unknown':
                judged += 1   # the declared outcome: no answer, not an unresolved one
        elif recovering and comp['outcome'] != 'ok':
            why = not_recovering(inv, ops_, cuts)
            if why:
                f.append("recovering declared outside a cut volume's recovery: %s: %s" % (name, why))
            elif comp['outcome'] == 'unknown':
                judged += 1   # the declared outcome: no answer yet; a write's stays C6's to place and C1's to judge
        elif comp['outcome'] == 'unknown' and inv['verb'] == 'kill' and (inv.get('args') or {}).get('during') in ('start', 'cut') \
                and (comp.get('result') or {}).get('not_exercised') is True:
            # An upgrade kill whose observation missed (start or cut):
            # no attempt proved an unpublished in-flight cut or a start. The
            # cell was not exercised: coverage, not an unresolved outcome.
            f.append(Coverage('cell not exercised: %s: %s' % (name, (comp.get('result') or {}).get('detail', ''))))
        elif comp['outcome'] == 'unknown':
            stalled = stall_of(recs, inv, comp)
            if stalled is not None and not stall_matches(stalled, comp):
                # A stall that does not name this restart's launch (name, pid,
                # start): not attributed. UNKNOWN, and the restart is judged
                # as any unknown (not harness-ended).
                env.append('seq %d restart %s (stall seq %d): stall: its identity (name %r, pid %r, start %r) does not match the restart\'s launch: not attributed'
                           % (inv['seq'], MASTER, stalled['seq'], (stalled.get('result') or {}).get('name'), (stalled.get('result') or {}).get('pid'),
                              (stalled.get('result') or {}).get('start')))
                stalled = None
            if stalled is not None:
                # A master restart during which the stall watch fired: two
                # verdicts. The STALL is classed by the evidence the history
                # holds (stall_class: harness, unknown environment, or a
                # product candidate). The RESTART, once the watch SENT its
                # SIGQUIT (a Go process dumps every goroutine and exits,
                # status 2), was ended by the harness: coverage, never
                # resolved. A SIGQUIT not sent (identity changed, recording
                # failed, result not recorded) leaves the restart unknown,
                # judged as any unknown below.
                kind, text = stall_class(recs, inv, stalled)
                (env if kind == 'environment' else f).append(text)
                res = stalled.get('result') or {}
                if res.get('sigquit') == 'sent':
                    f.append(Finding('%s: harness-ended: the stall watch sent SIGQUIT to pid %s (start %s; a Go process dumps its goroutines and exits): '
                                     'the restart\'s outcome is the harness\'s, not judged (stall seq %d)'
                                     % (name, res.get('pid'), res.get('start'), stalled['seq']), 'restart_harness_ended'))
                    continue
            state, why, rnotes, trace = 'not placed: C6 does not judge this history', [], [], {}
            if placing_for(inv):
                _, state, why, rnotes, _, _ = resolve_unknown(recs, ops_, inv, comp, points, earlier, trace=trace)
            # Invoked inside a declared fault window: whichever path placed
            # it, the one rule C6 applies too (window_resolution).
            win = window_resolution(recs, ops_, inv, comp, points, earlier, state, rnotes, trace)
            if win is not None:
                resolved_, where, lines = win
                if resolved_:
                    judged += 1
                    window_excused.append(Note('unknown inside %s, resolved: %s' % (where, '; '.join(lines) or name)))
                else:
                    f.append('outcome unknown inside %s, not resolved: %s: %s: %s' % (
                        where, name, (comp.get('result') or {}).get('detail', '') or (comp.get('result') or {}).get('code', ''), '; '.join(lines)))
            elif state == 'resolved':
                judged += 1   # placed (took effect or did not) or settled: resolved, not unknown
            else:
                text = 'outcome unknown: %s: %s' % (name, (comp.get('result') or {}).get('detail', '')) + ('' if state == 'unresolved' else ' (%s)' % state)
                # The same unknown has the same kind here as in C6: the case
                # its resolution named.
                f.append(Finding(text, why[0].case) if state == 'unresolved' and why and hasattr(why[0], 'case') else text)
        elif comp['outcome'] in REFUSALS and not expected:
            f.append('refusal not expected: %s: %s' % (name, (comp.get('result') or {}).get('detail', '')))
        elif comp['outcome'] == 'ok' and expected:
            f.append('declared refusal answered ok: ' + name)
    for key, resource, start, end in fault_windows(recs):
        if end is None:
            f.append('fault left applied: %s on %s (applied at seq %d, no fault_restore completed ok after it)' % (key, resource, start))
    # How many answers the not_ok declarations excused, and where: a PASS
    # shows them (a note, deciding nothing).
    notok_notes = []
    if declared_not_ok:
        excused = sum(1 for _, c in declared_not_ok if c is not None and c['outcome'] != 'ok')
        notok_notes.append(Note('declared not ok: %d (%s); answers excused: %d' % (
            len(declared_not_ok), ', '.join('seq %d %s %s' % (i['seq'], i['verb'], i.get('volume', '')) for i, _ in declared_not_ok), excused)))
    if declared_recovering:
        excused = sum(1 for i, c in declared_recovering if c is not None and c['outcome'] != 'ok' and not not_recovering(i, ops_, cuts))
        notok_notes.append(Note('declared recovering: %d (%s); answers excused: %d' % (
            len(declared_recovering), ', '.join('seq %d %s %s' % (i['seq'], i['verb'], i.get('volume', '')) for i, _ in declared_recovering), excused)))
    notok_notes += window_excused
    if in_band:
        notok_notes.append(Note('in band, undeclared: %d (seqs %s): not findings, no product evidence either way'
                                % (len(in_band), ', '.join(str(x) for x in in_band))))
    if env and not f:
        return {'verdict': 'UNKNOWN', 'findings': env + notok_notes, 'judged': judged}
    # Beside other findings an unknown environment stays what it is: not a
    # product finding and not the harness's (a note, deciding nothing).
    if not f and not env and notok_notes:
        return {'verdict': 'PASS', 'findings': notok_notes, 'judged': judged}   # notes only: the PASS shows what was excused
    return verdict(f + [Note(x) for x in env] + notok_notes, judged=judged)


def c0s(recs):
    """C0's structural subset, for a history C0's refusal rule does not fit
    (a concurrent one: an open-loop load beside a probe series, whose
    answers another judge types). Three of C0's rules, worded as C0 words
    them: every invocation has its completion (a superseded attempt too);
    a fault operation that did not answer ok is a RUNNER failure (the
    environment is not known); every fault applied is proven restored ("fault
    left applied"). It judges no answer of a non-fault operation: no
    refusal, no unknown, no declaration."""
    f, judged = [], 0
    ops_ = operations(recs)
    if not ops_:
        return verdict([Coverage('no operation in the history: nothing was exercised')])
    for inv, comp in ops_:
        if comp is not None:
            judged += 1
        if inv['verb'] in FAULT_VERBS:
            if comp is None or comp['outcome'] != 'ok':
                f.append('RUNNER failure, not a product result: %s %s seq %d %s: the environment is not known: %s' % (
                    inv['verb'], (inv.get('args') or {}).get('fault_key', ''), inv['seq'],
                    'never completed' if comp is None else 'outcome ' + comp['outcome'],
                    '' if comp is None else (comp.get('result') or {}).get('detail', '')))
        elif comp is None:
            f.append('no completion: %s %s seq %d' % (inv['verb'], inv.get('volume', ''), inv['seq']))
    for key, resource, start, end in fault_windows(recs):
        if end is None:
            f.append('fault left applied: %s on %s (applied at seq %d, no fault_restore completed ok after it)' % (key, resource, start))
    return verdict(f, judged=judged)


# The verbs an expect not_ok or recovering may excuse: the device I/O
# (actions.json not_ok_when: v3_op_read and v3_op_write). On any other step
# the declaration is a finding and the step is judged as undeclared (an
# unknown restart takes the unknown and stall path).
DECLARED_IO_VERBS = ('read', 'write')


def net_cuts(ops_):
    """Every net cut of the history, proven or not, in invocation order:
    its key, host, volumes (args.cut_set, else args.volumes), the seq of
    its fault_apply's invocation, of its ok completion (the proof; None
    when pending or not ok), and its heal: the ok completion of a
    fault_restore of its key invoked while it was the key's latest cut
    (seq and mono_ns; None while none came)."""
    out, latest = [], {}
    for inv, comp in ops_:
        args = inv.get('args') or {}
        key = str(args.get('fault_key') or '')
        if not key.startswith('net_cut:'):
            continue
        if inv['verb'] == 'fault_apply':
            vols = str(args.get('cut_set') or '').split() or str(args.get('volumes') or '').split()
            proven = comp is not None and comp['outcome'] == 'ok'
            latest[key] = {'key': key, 'host': key[len('net_cut:'):], 'volumes': set(vols), 'inv_seq': inv['seq'], 'inv_ns': inv['mono_ns'],
                           'proof_seq': comp['seq'] if proven else None, 'proof_ns': comp['mono_ns'] if proven else None,
                           'heal_seq': None, 'heal_ns': None}
            out.append(latest[key])
        elif inv['verb'] == 'fault_restore' and key in latest and comp is not None and comp['outcome'] == 'ok' \
                and latest[key]['heal_seq'] is None:
            latest[key]['heal_seq'], latest[key]['heal_ns'] = comp['seq'], comp['mono_ns']
    return out


def declared_windows(ops_, rows=None):
    """Every declared fault window (checks.json unknown_windows: a fault
    whose fault_key starts with a row's fault_key_prefix), in invocation
    order: its key, its scope and subjects (the volumes the apply's args
    name in the row's subjects_arg, space separated; none named: every
    volume for a shared_backend row, none for a per_volume one), proof_seq (the apply's ok completion: an apply
    not answered ok proves no window) and end_seq (the ok completion of the
    first fault_restore of the key invoked after that proof; None while none
    came: a restore invoked before the proof closes nothing). rows: the
    unknown_windows rows judged by (unknown_window_rows); None, the
    module's (UNKNOWN_WINDOWS, as load_product read them): C0 and C6."""
    rows = UNKNOWN_WINDOWS if rows is None else rows
    out, open_ = [], {}
    for inv, comp in ops_:
        args = inv.get('args') or {}
        key = str(args.get('fault_key') or '')
        row = next((w for w in rows if key.startswith(w['fault_key_prefix'])), None)
        if row is None:
            continue
        if inv['verb'] == 'fault_apply':
            open_.pop(key, None)
            if comp is not None and comp['outcome'] == 'ok':
                open_[key] = {'key': key, 'volumes': set(str(args.get(row['subjects_arg']) or '').split()),
                              'scope': row['scope'], 'arg': row['subjects_arg'], 'proof_seq': comp['seq'], 'end_seq': None}
                out.append(open_[key])
        elif inv['verb'] == 'fault_restore' and key in open_ and inv['seq'] > open_[key]['proof_seq'] \
                and comp is not None and comp['outcome'] == 'ok':
            # Only a restore INVOKED after the apply's proof closes the
            # window: one sent before it may have run before the fault.
            open_.pop(key)['end_seq'] = comp['seq']
    return out


def declared_window(inv, windows):
    """The declared fault window an operation was invoked inside: after its
    apply's ok completion and before its end (or with no end yet), on a
    volume it names, or naming none (window_resolution refuses a per_volume
    one naming none); None when there is none."""
    for w in windows:
        if w['proof_seq'] < inv['seq'] and (w['end_seq'] is None or inv['seq'] < w['end_seq']) \
                and (not w['volumes'] or inv.get('volume') in w['volumes']):
            return w
    return None


def host_name(host):
    """Whether args.host names a host: a non-empty string (absent or null
    names none)."""
    return isinstance(host, str) and host != ''


def latest_cut(inv, cuts, host):
    """The latest net cut of host whose fault_apply was invoked before inv
    and that names inv's volume: proven or not, a cut whose proof is pending
    may already be in effect. A cut naming no volumes (a whole-host cut)
    names every volume of its host. None when there is none, or when host
    names no host (fail closed: no host is no filter for nothing)."""
    if not host_name(host):
        return None
    vol = inv.get('volume')
    mine = [c for c in cuts if c['inv_seq'] < inv['seq'] and c['host'] == host and (not c['volumes'] or vol in c['volumes'])]
    return mine[-1] if mine else None


def probe_in_band(inv, comp, cuts, run_end):
    """Whether an undeclared probe's interval [its invocation, its completion
    or run_end] reaches its cut's band: it ends at or after the band's start
    (the cut's fault_apply invocation + net_cut serving_bound_seconds -
    renewal_interval_seconds) and was invoked before the band's end (the
    cut's proof + serving_bound_seconds; no end while unproven). Its cut is
    recovering_cut's: the latest net cut invoked before it that names its
    volume (no host needed), or a whole-host cut of its args.host; a newer
    whole-host cut with no args.host on the probe is an ambiguous scope and
    binds nothing (no older cut's band is borrowed). False then, or when
    checks.json states no such bounds."""
    bound, interval = (NET_CUT or {}).get('serving_bound_seconds'), (NET_CUT or {}).get('renewal_interval_seconds')
    if not all(isinstance(x, (int, float)) and not isinstance(x, bool) and x > 0 for x in (bound, interval)):
        return False
    c, _ = recovering_cut(inv, cuts)
    if c is None:
        return False
    start = c['inv_ns'] + (bound - interval) * 1e9
    end = None if c['proof_ns'] is None else c['proof_ns'] + bound * 1e9
    last = comp['mono_ns'] if comp is not None else run_end
    return last >= start and (end is None or inv['mono_ns'] < end)


def recovering_cut(inv, cuts):
    """The cut a step declared recovering binds to, and why there is none:
    the latest net cut invoked before it that covers its volume. A cut
    naming the volume covers it; a whole-host cut (no volume list) covers it
    when the step's args.host is that cut's host, does not when it names
    another host, and leaves the scope ambiguous when it names none (no
    binding: fail closed, never an older cut's heal instead)."""
    vol, host = inv.get('volume'), (inv.get('args') or {}).get('host')
    for c in reversed([c for c in cuts if c['inv_seq'] < inv['seq']]):
        if vol in c['volumes']:
            return c, ''
        if not c['volumes']:
            if not host_name(host):
                return None, ('the latest cut before it (fault_apply seq %d) names no volumes (the whole host %s) and the step names no host: '
                              'its scope is ambiguous' % (c['inv_seq'], c['host']))
            if host == c['host']:
                return c, ''
    return None, 'no cut naming %s before it' % vol


def not_recovering(inv, ops_, cuts):
    """Why a step declared recovering is not in its volume's recovery, from
    the history alone; '' when it is. It binds to the latest cut naming its
    volume invoked before it (recovering_cut, proven or not); that same cut's
    heal must have completed ok before it, it must be invoked at most net_cut
    recovering_seconds after that heal, and no ok answer on the volume may
    have completed between them. An older cut's heal never counts."""
    bound = (NET_CUT or {}).get('recovering_seconds')
    if not isinstance(bound, (int, float)) or isinstance(bound, bool) or bound <= 0 or not (NET_CUT or {}).get('recovering_cite'):
        return 'checks.json net_cut states no cited recovering_seconds'
    vol = inv.get('volume')
    c, why = recovering_cut(inv, cuts)
    if c is None:
        return why
    if c['heal_seq'] is None or c['heal_seq'] > inv['seq']:
        return 'no proven heal of the latest cut naming %s (fault_apply seq %d%s) before it' % (
            vol, c['inv_seq'], '' if c['proof_seq'] is not None and c['proof_seq'] < inv['seq'] else ', not proven')
    late = (inv['mono_ns'] - c['heal_ns']) / 1e9
    if late > bound:
        return 'invoked %.3f s after the heal seq %d, past recovering_seconds %g' % (late, c['heal_seq'], bound)
    for i, x in ops_:
        if i.get('volume') == vol and x is not None and x['outcome'] == 'ok' and c['heal_seq'] < x['seq'] < inv['seq']:
            return 'an ok answer on %s (seq %d) completed after the heal seq %d and before it' % (vol, x['seq'], c['heal_seq'])
    return ''


def in_cut_window(inv, cuts):
    """Whether a not_ok step is on a cut-off host: it binds to the latest
    cut of its args.host (which must name a host) naming its volume invoked
    before it (latest_cut),
    and lies inside that cut's own window: after its proof, before its own
    heal's ok completion. An older cut's window never counts."""
    c = latest_cut(inv, cuts, host=(inv.get('args') or {}).get('host'))
    return c is not None and c['proof_seq'] is not None and c['proof_seq'] < inv['seq'] and (c['heal_seq'] is None or inv['seq'] < c['heal_seq'])


def stall_of(recs, inv, comp):
    """The stall observation (verb stall) a blockmaster restart recorded
    between its invocation and its completion (the stall watch fired during
    it), or None."""
    if inv['verb'] != 'restart' or MASTER is None or PRODUCT.process_of(inv) != MASTER or comp is None:
        return None
    return next((r for r in recs if inv['seq'] < r['seq'] < comp['seq'] and r['kind'] == 'observe' and r.get('verb') == 'stall'), None)


def stall_matches(stall, comp):
    """Whether the stall observation names the restart's launched identity:
    its launch name, pid and start time equal those the restart's
    completion records (name, pid, pid_start), each present."""
    res, launched = stall.get('result') or {}, comp.get('result') or {}
    keys = (('name', 'name'), ('pid', 'pid'), ('start', 'pid_start'))
    return all(res.get(a) not in (None, '') and str(res.get(a)) == str(launched.get(b)) for a, b in keys)


def harness_stop_of(recs, pid, start, before):
    """The seq of the harness's own record of stopping the process (pid,
    start): a kill during start (the kill-start catch) whose per-attempt
    facts name that pid and start time AND record that its stop went and the
    process was seen stopped (stopped true); an attempt that only aimed at
    it proves nothing. Only a stop recorded before the stall (its completion
    before seq `before`) explains it: a later one cannot. None when the
    history holds none."""
    if not pid or not start:
        return None
    for inv, comp in operations(recs):
        if inv['verb'] != 'kill' or (inv.get('args') or {}).get('during') != 'start' or comp is None or comp['seq'] >= before:
            continue
        for a in (comp.get('result') or {}).get('attempts') or []:
            if isinstance(a, dict) and str(a.get('pid')) == str(pid) and str(a.get('start')) == str(start) and a.get('stopped') is True:
                return inv['seq']
    return None


def stall_class(recs, inv, stall):
    """The architect's ruling on a master restart unknown because the stall
    watch fired, by the evidence the history holds: ('harness', coverage)
    only when the process was stopped (state T) AND the history records the
    harness stopping that pid and start (a kill during start's attempt
    record, or a STOP of that pid and start in the run's catch ledger the
    stall observation carries, catch_stop); ('environment', text) for state T
    with no such record: something else stopped it (C0 UNKNOWN, neither a
    product finding nor the harness); ('product', violation) only for a
    positively read R, S or D with the stalled identity (pid and start) and
    a goroutine dump (top frames, no extraction error): a product finding
    candidate, named with the stall file, the dump and the top frames of the
    main goroutine (goroutine 1) the runner read from the dump. Anything
    else (the stall file unreadable, its state missing, empty, unreadable or
    unrecognised, the identity missing, no dump) is ('environment', text):
    UNKNOWN, "the stall's state is not known" or "its dump is not known",
    never a violation."""
    res = stall.get('result') or {}
    pid, start, state = res.get('pid'), res.get('start'), res.get('state')
    name = 'seq %d restart %s (stall seq %d)' % (inv['seq'], MASTER, stall['seq'])
    if res.get('unreadable') or not pid or not start or state not in ('T', 'R', 'S', 'D'):
        return 'environment', ('%s: stall: the stall\'s state is not known (state %r, pid %r, start %r%s): UNKNOWN, not a product finding'
                               % (name, state, pid, start, '; the stall file unreadable: %s' % res.get('unreadable') if res.get('unreadable') else ''))
    if state == 'T':
        by = harness_stop_of(recs, pid, start, stall['seq'])
        # A catch left running that stopped this pid: the run's catch ledger
        # read at the stall (catch_stop: the catches that recorded a STOP of
        # this pid at its start; unreadable proves nothing).
        catch = str(res.get('catch_stop') or '').strip()
        if catch == 'unreadable':
            catch = ''
        if by is not None or catch:
            source = ('the kill during start seq %d stopped that pid and start' % by) if by is not None else \
                ('the run\'s catch %s recorded a STOP of that pid and start (catches alive at the stall: %s)' % (catch, res.get('catches_alive') or 'none'))
            return 'harness', Finding('%s: stall: pid %s (start %s) stopped (state T) by the harness: %s; no product finding'
                                      % (name, pid, start, source), 'stall_harness')
        return 'environment', ('%s: stall: pid %s (start %s) stopped (state T) with no harness stop of it recorded: something else stopped it '
                               '(unknown environment, not a product finding)' % (name, pid, start))
    frames = res.get('dump_frames') if isinstance(res.get('dump_frames'), list) else []
    if not frames or res.get('dump_error'):
        return 'environment', ('%s: stall: pid %s (start %s) in state %s, but its goroutine dump is not known (%s): UNKNOWN, not a product finding'
                               % (name, pid, start, state, res.get('dump_error') or 'no goroutine 1 frames recorded'))
    top = '; '.join(str(x) for x in frames[:5])
    return 'product', Finding('%s: stall: product finding candidate: %s pid %s stalled %s ms after its store reload with no listen line (state %s, wchan %s); '
                              'stall file %s; goroutine dump in %s; goroutine 1 %s: %s'
                              % (name, MASTER, pid, res.get('since_reload_ms'), state, res.get('wchan'), res.get('file'), res.get('log'),
                                 res.get('dump_header') or '', top), 'stall_product')


class Shadow:
    """What each block of each volume may hold, built in completion order."""

    def __init__(self):
        self.allowed = {}   # (volume, lba) -> set of sha256
        self.pending = {}   # (volume, lba) -> values of unknown writes (never shrink)
        self.base = {}      # volume -> {lba: set} its initial content (a restore's snapshot)
        # (volume, lba) whose allowed values hold a completed forced move's
        # alternatives (with_declared_loss), not yet chosen by a read: the
        # move selected ONE image, so the first ok read settles them.
        self.moved = set()

    def may_hold(self, vol, lba):
        s = self.allowed.get((vol, lba))
        if s is None:
            s = set(self.base.get(vol, {}).get(lba, {ZERO}))
        return s | self.pending.get((vol, lba), set())

    def write(self, vol, lba, sha, outcome):
        if outcome == 'ok':
            self.allowed[(vol, lba)] = {sha}
        elif outcome == 'unknown':
            self.allowed[(vol, lba)] = self.may_hold(vol, lba) | {sha}
            self.pending.setdefault((vol, lba), set()).add(sha)

    def lbas(self, vol):
        return {lba for (v, lba) in list(self.allowed) + list(self.pending) if v == vol} | set(self.base.get(vol, {}))


# Verbs with no data effect in the data checkers' shadow: a plain cut (one
# naming no snapshot) is only appended as an event; snapshots are frozen by
# the snapshot verb, restores by restore, durability by flush and kill. So a
# cut overlapping a write cannot change a C1, C2, C3, C5, DUR or C6 verdict.
# An allowlist: every other verb (snapshot, restore, detach, move, delete...)
# keeps counting as an overlap.
NO_DATA_VERBS = ('cut',)


def overlaps(recs):
    """Volumes on which two operations were open at once. The data checkers
    apply operations at their completion and freeze a snapshot as its
    invoke set plus the writes completed during it: right only when the
    operations on a volume never overlap (M0 issues them one at a time). On
    an overlap they answer UNKNOWN rather than judge. A restore touches its
    source and its target. A plain cut (NO_DATA_VERBS, naming no snapshot)
    is not counted."""
    open_on, found = {}, set()
    for r in recs:
        if r['kind'] == 'invoke':
            if r['verb'] in NO_DATA_VERBS and not any((r.get('args') or {}).get(k) for k in ('snapshot', 'name')):
                continue   # a plain cut changes no state the data checkers keep: its order against a write changes no verdict
            vols = {r.get('volume')}
            if r['verb'] == 'restore':
                vols.add((r.get('args') or {}).get('source'))
            vols.discard(None)
            for v in vols:
                if open_on.get(v):
                    found.add(v)
                open_on.setdefault(v, set()).add(r['seq'])
        elif r['kind'] == 'complete':
            for s in open_on.values():
                s.discard(r['of'])
    return found


def unknown_on_overlap(fn):
    def wrapped(recs, **kw):
        u = unknown_environment(recs)
        if u is not None:
            return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['the environment is not known from seq %d (a fault operation without a known outcome): this checker does not judge' % u]}
        o = overlaps(recs)
        if o:
            return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['operations overlap on %s: this checker judges only one-at-a-time histories' % ', '.join(sorted(o))]}
        return fn(recs, **kw)
    wrapped.__name__, wrapped.__doc__ = fn.__name__, fn.__doc__
    return wrapped


def lost_suffix_values(writes, lifted):
    """What a block may hold besides its current values once its declared
    loss applies (with_declared_loss): `writes` the block's writes in
    completion order, each (completion seq, values before it, values after
    it); `lifted` the completion seqs the move may have lost. Only the
    trailing run of lifted writes may be lost (a later write that is not
    lifted stands): the values before the first of them and after each.
    An empty set when the latest write is not lifted."""
    k = len(writes)
    while k and writes[k - 1][0] in lifted:
        k -= 1
    if k == len(writes):
        return set()
    out = set(writes[k][1])
    for w in writes[k:]:
        out |= w[2]
    return out


def written_blocks(inv):
    """(lba, sha256) of each block a write or fill operation writes, from its
    recorded args only. A write: its lba and sha256. A fill: for k in
    0..chunks-1, lba k*lba_stride holding the tag <volume>|<round>|<lba>|
    repeated to block_bytes (the content its record states). The fill
    fsyncs once after its last block and is ok only after that fsync, so
    each block is judged as a flushed write with the fill's outcome."""
    args = inv.get('args') or {}
    if inv['verb'] == 'write':
        return [(args['lba'], args['sha256'])]
    out, n = [], args['block_bytes']
    for k in range(args['chunks']):
        lba = k * args['lba_stride']
        t = ('%s|%s|%d|' % (inv['volume'], args['round'], lba)).encode()
        out.append((lba, hashlib.sha256((t * (n // len(t) + 1))[:n]).hexdigest()))
    return out


WRITE_VERBS = ('write', 'fill')   # the operations C1 and DUR take as block writes


def replay(recs, losses=None):
    """Walk the history once and hand each event to the checkers that need it.

    Writes and reads are applied at their completion (M0 issues them one at a
    time); a snapshot freezes, per block, the values allowed at its invoke
    plus those of any write that completed during it. `losses`, from
    with_declared_loss: [(move completion seq, volume, lifted write
    completion seqs)]; at that completion, and not before, each block of the
    volume may also hold what lost_suffix_values gives, until the block's
    first ok read after it chooses one of them (the move selected one
    image) or a write replaces them.
    """
    sh = Shadow()
    events = []
    inv_of = {r['seq']: r for r in recs if r['kind'] == 'invoke'}
    snap_open = {}       # invocation seq -> (volume, {lba: set}) of an open snapshot
    frozen = {}          # (volume, snapshot) -> {lba: set}, the latest of that name
    images = {}          # restore completion seq -> the snapshot image it restored (None: none existed)
    at_move = {}         # move completion seq -> [(volume, lifted)]
    for done, lvol, lifted in losses or []:
        at_move.setdefault(done, []).append((lvol, lifted))
    hist = {}            # (volume, lba) -> [(completion seq, before, after)] of its writes, for a declared loss
    for r in recs:
        if r['kind'] == 'complete' and r['seq'] in at_move:
            for lvol, lifted in at_move[r['seq']]:
                for (v, lba), ws in hist.items():
                    extra = lost_suffix_values(ws, lifted) if v == lvol else set()
                    if extra:
                        sh.allowed[(v, lba)] = sh.may_hold(v, lba) | extra
                        sh.moved.add((v, lba))
        if r['kind'] == 'invoke' and r['verb'] == 'snapshot':
            vol = r['volume']
            snap_open[r['seq']] = (vol, {lba: sh.may_hold(vol, lba) for lba in sh.lbas(vol)})
            continue
        if r['kind'] != 'complete':
            if r['kind'] == 'observe':
                events.append(('observe', r, None))
            continue
        inv = inv_of[r['of']]
        if inv['verb'] in FAULT_VERBS:   # an operation on a VM, not on a volume
            events.append(('fault', inv, r))
            continue
        vol, verb, out = inv['volume'], inv['verb'], r['outcome']
        args, res = inv.get('args') or {}, r.get('result') or {}
        if verb in WRITE_VERBS:
            # A fill is one write per block it names (written_blocks).
            for lba, sha in written_blocks(inv) if out in ('ok', 'unknown') else []:
                # A write completed while a snapshot of ITS volume was open may be
                # in that snapshot; a refused write changed nothing.
                for svol, s in snap_open.values():
                    if svol == vol:
                        s.setdefault(lba, sh.may_hold(vol, lba))
                        s[lba] = s[lba] | {sha}
                before = sh.may_hold(vol, lba)
                sh.write(vol, lba, sha, out)
                if out == 'ok':
                    # An acknowledged write replaces the move's alternatives. An
                    # unknown one does not: its value is pending (it may land or
                    # not), apart from the recovered image a read still settles.
                    sh.moved.discard((vol, lba))
                if at_move:
                    hist.setdefault((vol, lba), []).append((r['seq'], before, sh.may_hold(vol, lba)))
            events.append((verb, inv, r))
        elif verb == 'read':
            if out == 'ok':
                key, got = (vol, args['lba']), res.get('sha256')
                may = sh.may_hold(*key)
                events.append(('read', inv, r, may))
                if key in sh.moved and got in may:
                    # The move selected one image: the value read is this
                    # block's from now on (an unknown write's value stays
                    # pending: it may still land).
                    sh.allowed[key] = {got}
                    sh.moved.discard(key)
        elif verb == 'snapshot':
            _, taken = snap_open.pop(r['of'])
            if out == 'ok':
                frozen[(vol, args['name'])] = taken
            events.append(('snapshot', inv, r))
        elif verb == 'restore':
            if out == 'ok':
                # The image is the snapshot AS IT STOOD when the restore completed:
                # a snapshot of that name taken later is not this restore's.
                snap = frozen.get((args['source'], args['snapshot']))
                images[r['seq']] = None if snap is None else {k: set(v) for k, v in snap.items()}
                if snap is not None:
                    sh.base[vol] = images[r['seq']]
                for key in [k for k in hist if k[0] == vol]:
                    del hist[key]   # the restored image replaces the block's writes
                sh.moved = {k for k in sh.moved if k[0] != vol}
            events.append(('restore', inv, r))
        else:
            events.append((verb, inv, r))
    sh.frozen = frozen   # every snapshot as last taken, by (volume, name)
    return sh, events, images


@unknown_on_overlap
def c1(recs, losses=None):
    sh, events, _ = replay(recs, losses)
    f, judged = [], 0   # judged: reads compared
    last_write = {}   # (vol, lba) -> index of the last write event
    last_read = {}    # (vol, lba) -> index of the last ok read event
    for i, ev in enumerate(events):
        kind, inv = ev[0], ev[1]
        if kind in WRITE_VERBS and ev[2]['outcome'] in ('ok', 'unknown'):
            for lba, _ in written_blocks(inv):
                last_write[(inv['volume'], lba)] = i
        elif kind == 'read':
            judged += 1
            key = (inv['volume'], inv['args']['lba'])
            got = (ev[2].get('result') or {}).get('sha256')
            if got not in ev[3]:
                f.append('read %s lba %d seq %d returned %s, not one of %s' % (key[0], key[1], inv['seq'], got, sorted(ev[3])))
            last_read[key] = i
    # Every written block is read after its last write: a volume deleted at
    # the end must be read before its delete, so a delete excuses nothing.
    if not last_write:
        f.append(Coverage('no write in the history: C1 judges nothing'))
    # No read with writes present already fails below (written, never read).
    unread = sorted(k for k, w in last_write.items() if last_read.get(k, -1) < w)
    if unread:
        f.append(Finding('written, never read afterwards: %d (%s)' % (len(unread), ', '.join('%s lba %d' % k for k in unread[:8])), 'unread_write'))
    return verdict(f, judged=judged)


def restores(recs):
    """(target, source, snapshot, restore completion seq) of each ok restore."""
    out = []
    for inv, comp in operations(recs):
        if inv['verb'] == 'restore' and comp and comp['outcome'] == 'ok':
            a = inv.get('args') or {}
            out.append((inv['volume'], a.get('source'), a.get('snapshot'), comp['seq']))
    return out


@unknown_on_overlap
def c2(recs):
    _, events, images = replay(recs)
    f, judged = [], 0   # judged: restored blocks compared
    if not restores(recs):
        return verdict([Coverage('no restore in the history: C2 judges nothing')])
    for target, source, snap, at in restores(recs):
        image = images.get(at)
        if image is None:
            f.append('restore of %s from %s/%s: no snapshot of that name had completed before the restore' % (target, source, snap))
            continue
        # The restored content of a block is seen only by a read of the
        # target with no earlier write of the target at that block; a block
        # written first is not checked here (C1 covers it).
        first, written = {}, set()
        for ev in events:
            if ev[1].get('volume') != target or ev[0] not in ('read', 'write') or ev[2]['seq'] < at:
                continue
            lba = ev[1]['args']['lba']
            if ev[0] == 'write' and ev[2]['outcome'] in ('ok', 'unknown'):
                written.add(lba)
            elif ev[0] == 'read' and lba not in written:
                first.setdefault(lba, ev)
        if not first:
            f.append(Coverage('%s: no restored block was read (each was written first, or none was read): C2 judges nothing' % target))
            continue
        for lba, ev in sorted(first.items()):
            judged += 1
            got = (ev[2].get('result') or {}).get('sha256')
            allowed = image.get(lba, {ZERO})
            if got not in allowed:
                f.append('%s lba %d: first read %s, not a content of %s/%s (%s)' % (target, lba, got, source, snap, sorted(allowed)))
    return verdict(f, judged=judged)


@unknown_on_overlap
def c3(recs):
    """Independence after a restore, both ways. A direction is exercised only
    by the LATEST write on one side at a block being acknowledged (ok) and of
    a content the other side may not already hold there, followed by an ok read
    of the SAME block on the other side, with no write by the reading side to
    that block after it (the reader's own write masks it); an overwritten value
    counts for nothing. A write that cannot tell propagation from
    isolation (the other side may hold the same content anyway), an unknown or
    refused write, a read before the write, or a read of another block
    exercises nothing. A direction not exercised is a FAIL: C3 judged nothing."""
    _, events, images = replay(recs)
    f, judged = [], 0   # judged: cross reads compared (a read of a block the other side wrote after the restore)
    if not restores(recs):
        return verdict([Coverage('no restore in the history: C3 judges nothing')])
    exempted = []   # the target -> source directions the release probe exempts (checks.json c3_exemption)
    for target, source, snap, at in restores(recs):
        image = images.get(at) or {}
        written = {source: {}, target: {}}   # volume -> lba -> {sha: completion seq} after the restore (ok or unknown)
        latest = {source: {}, target: {}}    # volume -> lba -> (value if acknowledged else None, completion seq) of its LATEST write
        exercised = {source: False, target: False}   # keyed by the WRITTEN side
        for ev in events:
            if ev[0] not in ('read', 'write') or ev[2]['seq'] <= at or ev[1].get('volume') not in written:
                continue
            vol, lba = ev[1]['volume'], ev[1]['args']['lba']
            other = target if vol == source else source
            if ev[0] == 'write' and ev[2]['outcome'] in ('ok', 'unknown'):
                written[vol].setdefault(lba, {})[ev[1]['args']['sha256']] = ev[2]['seq']
                # Only the latest write counts: an earlier value was overwritten;
                # an unknown latest write leaves the content ambiguous.
                latest[vol][lba] = (ev[1]['args']['sha256'] if ev[2]['outcome'] == 'ok' else None, ev[2]['seq'])
            elif ev[0] == 'read':
                got = (ev[2].get('result') or {}).get('sha256')
                # ev[3]: what the reading volume may hold here by its own history.
                # The witness is UNMASKED only if it completed after the reader's own
                # last write at this block: a later own write overwrites anything
                # the witness could have propagated.
                w_sha, w_seq = latest[other].get(lba, (None, 0))
                own_seq = latest[vol].get(lba, (None, 0))[1]
                if w_sha is not None and w_seq > own_seq and w_sha not in ev[3]:
                    exercised[other] = True   # acknowledged, unmasked and distinguishable here
                if written[other].get(lba):
                    judged += 1
                foreign = set(written[other].get(lba, {})) - (image.get(lba, set()) if vol == target else set())
                if got in foreign:
                    if vol == target:
                        f.append('%s lba %d seq %d holds a write to %s made after the snapshot' % (target, lba, ev[1]['seq'], source))
                    else:
                        f.append('%s lba %d seq %d holds a write to the target %s' % (source, lba, ev[1]['seq'], target))
        # The directions are told apart by content: a hash written to both
        # volumes at the same block makes them indistinguishable.
        shared = sorted('lba %d' % lba for lba in set(written[source]) & set(written[target]) if set(written[source][lba]) & set(written[target][lba]))
        if shared:
            return {'verdict': 'UNKNOWN', 'judged': judged, 'findings': f + ['%s and %s were written the same content at %s: the directions cannot be told apart' % (source, target, ', '.join(shared[:4]))]}
        if not exercised[source]:
            f.append(Coverage('%s -> %s not exercised: no write to the source read back on the target at the same block' % (source, target)))
        if not exercised[target]:
            rel = release_probe_exempts(recs, source, target, at)
            if rel is not None:
                exempted.append('%s -> %s exempt: the release probe, release seq %d' % (target, source, rel))
            else:
                f.append(Coverage('%s -> %s not exercised: no write to the target read back on the source at the same block' % (target, source)))
    rule = CHECKS['c3_exemption']
    declared, late = probe_declarations(recs)
    if len(declared) > rule['per_run']:
        f.append('C3 rule broken: %d %s steps declared (gen_step forced %r), at most %d per run' % (len(declared), rule['name'], rule['forced'], rule['per_run']))
    for d in late:
        f.append('C3 rule broken: gen_step seq %d declares a %s after its release completed (seq %d): a declaration is made at issue' % (d[0], rule['name'], d[1]))
    v = verdict(f, judged=judged)
    v['exempt_directions'] = len(exempted)
    v['findings'] = v['findings'] + notes_of(exempted)
    return v


def probe_declarations(recs):
    """The release probe's declarations (checks.json c3_exemption): each
    gen_step of a release forced as the probe ('forced'), made when the step
    was ISSUED: (step seq, release invoke seq) for a declaration followed by
    its release's invocation, and, apart, (step seq, completion seq) for a
    mark recorded after its release completed (refused: a declaration
    cannot be added after the answer is known)."""
    forced = CHECKS['c3_exemption']['forced']
    ops_ = operations(recs)
    declared, late = [], []
    for r in recs:
        res = r.get('result') or {}
        if r['kind'] != 'observe' or r.get('verb') != 'gen_step' or res.get('forced') != forced or res.get('action') != 'v3_op_release':
            continue
        vol, tgt = r.get('volume'), (res.get('params') or {}).get('target_volume')
        nxt = next((i for i, _ in ops_ if i['verb'] == 'release' and i['seq'] > r['seq'] and i.get('volume') == vol
                    and (i.get('args') or {}).get('target') == tgt), None)
        done = [c['seq'] for i, c in ops_ if i['verb'] == 'release' and c is not None and c['seq'] < r['seq'] and i.get('volume') == vol
                and (i.get('args') or {}).get('target') == tgt]
        if nxt is not None and not any(g['seq'] > r['seq'] for g in recs if g['seq'] < nxt['seq'] and g.get('verb') == 'gen_step'):
            declared.append((r['seq'], nxt['seq']))
        elif done:
            late.append((r['seq'], done[-1]))
        else:
            declared.append((r['seq'], None))   # a declared probe whose release never came: still counted
    return declared, late


def release_probe_exempts(recs, source, target, at):
    """The release probe's exemption of target -> source for the pair
    (source, target) restored at completion seq `at`: the seq of the release
    that exempts it, or None (the direction is owed). checks.json
    c3_exemption declares it. A release of the target, by the source, after
    the restore exempts the direction only when it is DECLARED and ALL three
    history conditions hold:
      the declaration: its gen_step, issued before it (probe_declarations),
          is forced as the probe; an undeclared release never exempts;
      (a) it answered the exemption's answer (refused: the negative release
          of a live restore target, its declared answer);
      (b) no write (ok or unknown) to the target came before it, after the
          restore: the target still names the source's chunk, so it cannot
          have been written and judged;
      (c) the source was stopped or reserved at it (an ok stop of the source
          after its last ok attach, before the release) and does not serve
          again after it (no ok or unknown attach, no ok read or write of
          the source; an unknown attach may have brought it back): while
          the source serves, the target can still be written and the
          direction judged.
    The declaration only narrows: a declared probe whose history conditions
    fail is not exempt. A release never issued, undeclared, answered
    otherwise, preceded by a target write, or followed by the source
    serving leaves the direction owed."""
    answer = CHECKS['c3_exemption']['answer']
    issued = {rel for _, rel in probe_declarations(recs)[0] if rel is not None}
    ops_ = operations(recs)
    for inv, comp in ops_:
        if inv['verb'] != 'release' or inv.get('volume') != source or (inv.get('args') or {}).get('target') != target or inv['seq'] <= at:
            continue
        if inv['seq'] not in issued:   # undeclared
            continue
        if comp is None or comp['outcome'] != answer:   # (a)
            continue
        rel = inv['seq']
        before = [(i, c) for i, c in ops_ if i['seq'] < rel and c is not None and c['outcome'] == 'ok']
        if any(i['verb'] == 'write' and i.get('volume') == target and i['seq'] > at
               for i, c in ops_ if i['seq'] < rel and c is not None and c['outcome'] in ('ok', 'unknown')):   # (b)
            continue
        attached = max((i['seq'] for i, _ in before if i['verb'] == 'attach' and i.get('volume') == source), default=0)
        stopped = any(i['verb'] == 'stop' and i.get('volume') == source and i['seq'] > attached for i, _ in before)
        # An attach answered unknown may have brought the source back: it
        # counts as serving, as an unknown target write counts in (b).
        serves = any(i.get('volume') == source and i['seq'] > rel and c is not None and
                     (i['verb'] in ('attach', 'read', 'write') and c['outcome'] == 'ok' or i['verb'] == 'attach' and c['outcome'] == 'unknown')
                     for i, c in ops_)
        if stopped and not serves:   # (c)
            return comp['seq']
    return None


def c7(recs):
    f = []
    earlier = superseded(recs)   # an ok is always a request's last attempt (nothing reruns an ok)
    deleted = {}    # volume -> completion seq of its ok delete
    creates = []    # (volume, invocation seq, completion) of every create
    for inv, comp in operations(recs):
        if inv['verb'] == 'delete' and comp and comp['outcome'] == 'ok':
            deleted[inv['volume']] = comp['seq']
        elif inv['verb'] == 'create' and inv['seq'] not in earlier:   # a request's answer is its last attempt's
            creates.append((inv['volume'], inv['seq'], comp))
    if not deleted:
        return verdict([Coverage('no delete with outcome ok in the history: C7 judges nothing')])
    seen = set()
    for r in recs:
        vol = r.get('volume')
        # An observation of the volume, not a generator record (gen_step and
        # the like are observe records that name a volume too).
        if r['kind'] != 'observe' or r.get('verb') != 'observe' or vol not in deleted or vol in seen or r['seq'] < deleted[vol]:
            continue
        seen.add(vol)
        # The product's shape of a deleted volume (its tombstone).
        f += PRODUCT.after_delete_findings(vol, r)
    # In v1 the master keeps a deleted name's reservation: a create of that
    # name after its ok delete is REFUSED; the product reader judges the answer.
    recreated = set()
    for vol, at, comp in creates:
        if vol not in deleted or at < deleted[vol]:
            continue
        recreated.add(vol)
        bad = PRODUCT.recreate_finding(vol, comp)
        if bad:
            f.append(bad)
    if not recreated:
        f.append(Coverage('no create of a deleted name was attempted: the reservation rule was not exercised'))
    never = sorted(set(deleted) - seen)
    if never:
        f.append(Finding('deleted but never observed afterwards: %s' % ', '.join(never), 'deleted_unobserved'))
    return verdict(f, judged=len(seen))   # judged: deleted volumes observed


def touches(inv, vol):
    """Whether an operation may change volume `vol` as far as the history
    tells: its own volume, a restore's source, every volume for a fault
    operation (a VM fault is not mapped to volumes), and for a process kill
    or restart the volumes it reaches (the product's kill_scope, one
    definition: a holder's own volume; the master's none; a process it
    cannot map, every volume)."""
    if inv['verb'] in FAULT_VERBS:
        return True
    if inv['verb'] in ('kill', 'restart'):
        scope = kill_scope(inv)
        return scope is None or vol in scope
    return vol in (inv.get('volume'), (inv.get('args') or {}).get('source') if inv['verb'] == 'restore' else None)


def observed_state(obs, wall_fit=None, levels=None):
    """The comparable state of an observation: {part: value} for each part it
    records, and {part: why} for each part it records but cannot compare. The
    parts are checks.json's observation.compared; the product reader reads them.
    wall_fit: the history's fitted wall offset (history_wall_fit). levels:
    the history's format levels (format_levels), or None."""
    if levels is None:
        return PRODUCT.observed_state(obs, STATE_PARTS, wall_fit)
    return PRODUCT.observed_state(obs, STATE_PARTS, wall_fit, levels(obs['seq']))


def format_levels(recs):
    """seq -> (the cluster's format level at that record or None, why), from
    the product reader (format_levels); a reader without one shows none."""
    if hasattr(PRODUCT, 'format_levels'):
        return PRODUCT.format_levels(recs)
    return lambda seq: (None, 'the product reader shows no format level')


def level_terms(term, level):
    """[(level or None, seconds, cite)] of a recovery term at a known level
    (one) or, with none known, at every level it names. A term not keyed on
    the level is one entry with level None. The unknown-level reading: a
    caller judges against every entry, and keeps a verdict only when all
    give the same one (inside every bound: holds; past every bound: a
    violation); otherwise the case is UNKNOWN or not judged, never a PASS."""
    t = RECOVERY[term]
    if isinstance(t, tuple):
        return [(None, t[0], t[1])]
    if level in t:
        return [(level, t[level][0], t[level][1])]
    return [(lv, t[lv][0], t[lv][1]) for lv in sorted(t)]


def history_wall_fit(recs):
    """The product reader's fit of the history's wall clock (for records
    without from_wall_ns), or None."""
    return PRODUCT.wall_fit([r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'observe'])


def master_restarts(recs):
    """[(complete seq, wall ns or None)] of each master restart completed ok:
    the wall time from its complete's result.started_wall_ns (None in a
    history before the field)."""
    inv_of = {r['seq']: r for r in recs if r['kind'] == 'invoke'}
    out = []
    for r in recs:
        if r['kind'] != 'complete' or r.get('outcome') != 'ok':
            continue
        inv = inv_of.get(r.get('of'))
        if inv is None or inv['verb'] != 'restart' or MASTER is None or (inv.get('args') or {}).get('process') != MASTER:
            continue
        w = (r.get('result') or {}).get('started_wall_ns')
        out.append((r['seq'], w if isinstance(w, int) else None))
    return out


def master_restart_between(restarts, lo, hi):
    """What lies between seqs lo and hi of master restarts (master_restarts),
    as the product reader's same_part takes it: None for no restart; the
    wall time (ns) of the latest when every one records it; 'unrecorded'
    when one does not and the history records the field nowhere (a history
    from before it: the expiry is not compared across that restart). A
    restart without the field in a history that has it elsewhere gets no
    allowance (None: the rule with no restart)."""
    walls = [w for s, w in restarts if lo < s < hi]
    if not walls:
        return None
    if None in walls:
        return 'unrecorded' if all(w is None for _, w in restarts) else None
    return max(walls)


def start_without_effect(comp):
    """Whether a kill during start of the master (v3_op_kill_starting)
    proves that none of its launches ran as a master that could renew a
    lease: refused (nothing started), or every attempt recorded with its
    process never let go (continued false, an authoritative record) or let
    go with its listen port not held at the kill (continued true, port_held
    "false": it never listened, so it answered no renewal), each SIGKILL
    certain. continued unknown (null or absent: the catch's output missing
    or failed) proves nothing; nor does a record without per-attempt
    facts."""
    if comp is None:
        return False
    if comp['outcome'] == 'refused':
        return True
    att = (comp.get('result') or {}).get('attempts')
    if not isinstance(att, list) or not att:
        return False
    # continued: true (the SIGCONT sent), false (an authoritative record it
    # was not), or null/absent (unknown: the catch's output missing or
    # failed). Only false, or true with the port read free at the kill,
    # proves the launch could not renew; unknown interrupts.
    return all(isinstance(a, dict) and a.get('killed') is True
               and (a.get('continued') is False or (a.get('continued') is True and a.get('port_held') == 'false')) for a in att)


def master_outages(recs):
    """master_windows with what interrupts each: [(kill invoke, kill
    completion, restart invoke, restart completion or None, [seq])], the
    seqs of the starts of the master between the kill's completion and the
    ok restart's invoke that may have run it and renewed leases inside the
    window: a restart of it answered other than ok or never completed, or a
    kill during its start that does not prove its launches without effect
    (start_without_effect)."""
    ops_ = operations(recs)
    out = []
    for kinv, kcomp, rinv, rcomp in master_windows(recs):
        hi = rinv['seq'] if rinv is not None else float('inf')
        cut = []
        for inv, comp in ops_:
            if not (kcomp['seq'] < inv['seq'] < hi) or PRODUCT.process_of(inv) != MASTER:
                continue
            if inv['verb'] == 'restart' and (comp is None or comp['outcome'] != 'ok'):
                cut.append(inv['seq'])
            elif inv['verb'] == 'kill' and (inv.get('args') or {}).get('during') == 'start' and not start_without_effect(comp):
                cut.append(inv['seq'])
        out.append((kinv, kcomp, rinv, rcomp, cut))
    return out


def master_outage_between(outages, lo, hi):
    """The recorded master outages lying between seqs lo and hi, on the
    history's clock: an ok kill of the master invoked after lo and the next
    ok restart of it completed before hi (master_outages). (the longest
    outage, from a kill's completion to its restart's completion, in ns;
    the latest restart's completion, mono_ns; the seqs of the starts that
    interrupt one of them), or None when there is none. An interrupted
    outage explains nothing (product outage_explains)."""
    longest = latest = None
    cut = []
    for kinv, kcomp, rinv, rcomp, interrupts in outages:
        if rcomp is None or kinv['seq'] <= lo or rcomp['seq'] >= hi:
            continue
        d = rcomp['mono_ns'] - kcomp['mono_ns']
        longest = d if longest is None else max(longest, d)
        latest = rcomp['mono_ns'] if latest is None else max(latest, rcomp['mono_ns'])
        cut += interrupts
    return None if longest is None else (longest, latest, cut)


def named_parts(diff, a, b, outage=None):
    """The changed parts, a workspace part with the facts that changed; and
    "outage interrupted" with the starts that interrupted a master outage
    between the two (which then explains nothing)."""
    out = []
    for p in diff:
        fields = PRODUCT.changed_fields(p, a[0].get(p), b[0].get(p)) if hasattr(PRODUCT, 'changed_fields') else []
        out.append('%s (%s)' % (p, ', '.join(fields)) if fields else p)
    if out and outage is not None and outage[2]:
        out.append('outage interrupted: master start seq %s' % ', '.join(str(x) for x in outage[2]))
    return out


def released_between(rel, vol, lo, hi):
    """How many deletes of restore targets of `vol` the product reader's
    releases (rel) show invoked and completed between seqs lo and hi: the
    COUNT BOUND, an ok delete counts 1 and an unknown one 0 or 1, so the
    bound is the ok count + the unknown count."""
    return sum(1 for i, c, s, t in rel if s == vol and lo < i and c < hi)


def state_diff(a, b, restart_wall_ns=None, released=0, outage=None, undecided=None):
    """The parts in which two comparable states differ, and the parts not
    compared because neither records them, or (None, why) when they cannot be
    compared. undecided: a list that receives why each part the product
    reader could not decide was not (a lease expiry the format level would
    decide), also when a definite difference is returned beside it: a
    caller that explains the definite differences away must not count the
    pair as judged."""
    (sa, ba), (sb, bb) = a, b
    if ba or bb:
        return None, 'records %s' % '; '.join('%s: %s' % kv for kv in sorted({**ba, **bb}.items()))
    one = sorted(set(sa) ^ set(sb))
    if one:
        return None, 'records %s in one observation only' % ', '.join(one)
    # `a` is the earlier observation: the product reader decides whether the
    # later value is the same state (it may allow a step that time alone
    # makes), or that it cannot decide (None: the pair is not compared).
    # A definite change in any part stands, whatever another part leaves
    # undecided; only a pair with no definite change and an undecided part
    # is not compared.
    undecided_ = undecided
    diff, undecided = [], []
    for p in STATE_PARTS:
        if p not in sa:
            continue
        same = PRODUCT.same_part(p, sa[p], sb[p], restart_wall_ns, released, outage=outage)
        if same is None:
            why = PRODUCT.undecided_why(p, sa[p], sb[p], restart_wall_ns) if hasattr(PRODUCT, 'undecided_why') else None
            undecided.append('%s: %s' % (p, why or 'the product reader cannot decide it'))
        elif not same:
            diff.append(p)
    if undecided_ is not None:
        undecided_ += undecided
    if undecided and not diff:
        return None, '; '.join(undecided)
    return diff, [p for p in STATE_PARTS if p not in sa]


def show_part(state, part):
    return PRODUCT.show_part(state, part)


def note_compared(compared, before, after, a, b, restart_wall_ns):
    """Record in `compared` {(earlier seq, later seq): rule} which rule of
    the product reader compared a pair (expiry_rule), when one did. A note
    only: it changes no verdict."""
    (sa, ba), (sb, bb) = a, b
    if compared is None or ba or bb:
        return
    for p in STATE_PARTS:
        if p in sa and p in sb:
            rule = PRODUCT.expiry_rule(p, sa[p], sb[p], restart_wall_ns)
            if rule is not None:
                compared[(before['seq'], after['seq'])] = rule


def limits_of(recs):
    """{invoke seq: limit}: the limit the generator's latest gen_step names for
    the operations it proposed, else "ordinary <verb>"."""
    out, step = {}, None
    for r in recs:
        if r['kind'] == 'observe' and r.get('verb') == 'gen_step':
            step = (r.get('result') or {}).get('negative')
        elif r['kind'] == 'invoke':
            out[r['seq']] = step if step else 'ordinary %s' % r['verb']
    return out


def baseline(recs, compared=None, cleaned=None, attributed=None, unread=None):
    """(pairs checked, findings): every two consecutive observations of a
    volume with no operation touching it invoked between them. compared:
    filled as note_compared does. A changed pair the product reader explains
    as a holder's cleaning pass on a build that reports no maintenance
    (cleaning_pass, the architect's ruling) is no finding: it is counted in
    `cleaned` {volume: [line]}, which C5 reports per volume, never
    silently. A pair left open by a lease expiry only the cluster's format
    level would decide (state_diff's undecided) is not established: not
    counted, whether nothing else differs or the cleaning pass explains the
    rest; a definite change no pass explains is still a finding. A change
    the product reader attributes to the holder's own background work
    (background_attribution) would be counted in `attributed` {volume:
    [line]}, a note per volume; it attributes none today (no
    publication-bound evidence ties a HEAD generation to its writer), so
    every other change stays a finding, naming what the observations prove
    and why it is not attributed. An observation the product reader says
    recorded no state (unread: its read failed before reaching the
    volume, the C5 background form's rule 3) is skipped: it neither forms
    a pair nor breaks one, and is counted in `unread` {volume: n}."""
    last, checked, f = {}, 0, []
    restarts = master_restarts(recs)
    windows = master_outages(recs)
    fit = history_wall_fit(recs)
    levels = format_levels(recs)
    rel = PRODUCT.releases(recs)
    builds = PRODUCT.holder_builds(recs) if hasattr(PRODUCT, 'holder_builds') else {}
    for r in recs:
        if r['kind'] == 'invoke':
            for vol in list(last):
                if touches(r, vol):
                    del last[vol]
        elif r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume'):
            vol = r['volume']
            if hasattr(PRODUCT, 'unread') and PRODUCT.unread(r):
                if unread is not None:
                    unread[vol] = unread.get(vol, 0) + 1
                continue
            if vol in last:
                sa, sb, rw = observed_state(last[vol], fit, levels), observed_state(r, fit, levels), master_restart_between(restarts, last[vol]['seq'], r['seq'])
                outage = master_outage_between(windows, last[vol]['seq'], r['seq'])
                und = []
                diff, _ = state_diff(sa, sb, rw, released_between(rel, vol, last[vol]['seq'], r['seq']), outage, undecided=und)
                if diff is not None:
                    note_compared(compared, last[vol], r, sa, sb, rw)
                if diff is not None:
                    line = PRODUCT.cleaning_pass(last[vol], r, sa[0], sb[0], diff, builds)[0] if diff and hasattr(PRODUCT, 'cleaning_pass') else None
                    bg, bg_why = (None, None)
                    if line is None and diff and hasattr(PRODUCT, 'background_attribution'):
                        bg, bg_why = PRODUCT.background_attribution(last[vol], r, sa[0], sb[0], diff)
                    # The pass explains the other changes, but a lease expiry
                    # only the format level would decide stays open: the pair
                    # is not established, as an expiry-only pair (no
                    # coverage, no finding, no cleaning count).
                    if line is None or not und:
                        checked += 1
                    if line is not None and not und:
                        if cleaned is not None:
                            cleaned.setdefault(vol, []).append(line)
                    elif line is None and bg is not None and not und:
                        if attributed is not None:
                            attributed.setdefault(vol, []).append('observations seq %d, %d: %s' % (last[vol]['seq'], r['seq'], bg))
                    elif line is None and diff:
                        f.append('baseline: %s changed with no operation on it (%s; observations seq %d, %d): the product works in the background here, C5 cannot lay a change to a refusal%s'
                                 % (vol, ', '.join(named_parts(diff, sa, sb, outage)), last[vol]['seq'], r['seq'],
                                    ('; not attributed: %s' % bg_why) if bg_why else ''))
            last[vol] = r
    return checked, f


def guard_trips(recs, limit):
    """{limit: finding} for each rerun_guard record: the wall-clock guard
    ended a request's attempts before its declared count, so the limit its
    request probed (the latest invoke on the record's volume before it) is
    not judged."""
    out, last = {}, {}
    for r in recs:
        if r['kind'] == 'invoke':
            last[r.get('volume')] = r
        elif r['kind'] == 'observe' and r.get('verb') == 'rerun_guard':
            res = r.get('result') or {}
            inv = last.get(r.get('volume'))
            lim = limit[inv['seq']] if inv is not None else 'rerun of %s' % res.get('action')
            out.setdefault(lim, 'limit %s: the rerun guard ended %s on %s at attempt %s after %s ms (seq %d), before its declared count: not judged'
                           % (lim, res.get('action'), r.get('volume'), res.get('attempt'), res.get('elapsed_ms'), r['seq']))
    return out


@unknown_on_overlap
def c5(recs):
    """A refused operation changed nothing; a refused_effect changed exactly
    its effect. Judged only when the operations never overlap
    (unknown_on_overlap): an operation open on the volume during the refusal
    could move HEAD between the two observations, and the observations could
    no longer be laid to the refusal alone. A refusal whose pair is left open
    by a lease expiry only the cluster's format level would decide (with no
    other difference, or with every other difference explained as the
    holder's background work) is not judged, adds no coverage, and makes C5
    UNKNOWN, naming it: never a PASS on a level the history does not show;
    a definite change beside such an expiry is still judged."""
    ops_ = operations(recs)
    # Every refused attempt is judged under its limit: an earlier attempt (a
    # rerun through, say, the lease horizon) is a refusal like any other,
    # between the driver's observation before it and after it. Only the
    # "negative not refused" rule reads a request's LAST attempt.
    earlier = superseded(recs)
    refusals = [(inv, comp) for inv, comp in ops_ if comp is not None and comp['outcome'] in REFUSALS]
    restarts = master_restarts(recs)
    maintained = 0   # the C5 background form: refusal pairs judged across maintenance
    windows = master_outages(recs)
    fit = history_wall_fit(recs)
    levels = format_levels(recs)
    rel = PRODUCT.releases(recs)
    # An observation that contradicts itself (a lease printed expired while
    # still valid) is a product result, whatever the refusals show.
    of = [x for r in recs if r['kind'] == 'observe' and r.get('verb') == 'observe' for x in PRODUCT.observation_findings(r)]
    inv_of = {r['seq']: r for r in recs if r['kind'] == 'invoke'}   # a completion carries no args
    limit = limits_of(recs)
    f, notes, gaps = [], [], set()
    unexplained = []   # rule (b): a HEAD generation change the holder's counters do not account for
    undecided = []     # refusals left open by a lease expiry only the format level would decide
    per = {}   # limit -> [refusals, judged], every refused attempt
    compared = {}   # (earlier seq, later seq) -> the reader's rule that compared the pair (a note)
    attempts_judged = 0   # of those, attempts a later attempt of the same request replaced
    points = healthy_points(recs)
    negative_landed, negative_unplaced = [], []
    for inv, comp in ops_:
        seq = inv['seq']
        if seq in earlier or comp is None or (inv.get('args') or {}).get('expect') != 'refused':
            continue
        outcome = comp['outcome']
        name = 'seq %d %s %s (%s)' % (seq, inv['verb'], inv.get('volume'), limit[seq])
        if outcome == 'ok':
            f.append('negative not refused: %s answered ok' % name)
        elif outcome == 'unknown':
            _, _, _, evidence, _, placement = resolve_unknown(recs, ops_, inv, comp, points, earlier)
            if placement == 'took effect':
                negative_landed.append('negative not refused: %s answered unknown and took effect' % name)
            elif placement == 'did not' and not (comp.get('result') or {}).get('reread_unknown'):
                # A replay that removed an earlier record changed state even
                # when the target is absent by the time of the observation.
                tally = per.setdefault(limit[seq], [0, 0])
                tally[0] += 1
                tally[1] += 1
            else:
                negative_unplaced.append('negative not refused: %s answered unknown' % name)
            notes.extend(evidence)
    if not (refusals or f or negative_landed or negative_unplaced or per):
        return {'verdict': 'FAIL', 'findings': of + [Coverage('no refused operation in the history: C5 not exercised')]}
    for inv, comp in refusals:
        vol = inv.get('volume')
        last = inv['seq'] not in earlier
        lim = limit[inv['seq']]
        per.setdefault(lim, [0, 0])[0] += 1
        name = 'seq %d %s %s' % (inv['seq'], inv['verb'], vol or '(no volume)')
        if not last:
            name += ' (attempt %s, replaced by a later attempt)' % (inv.get('args') or {}).get('attempt')
        if not vol:
            notes.append('not judged: %s: an operation on no volume' % name)
            continue
        before = after = None
        for r in recs:   # the latest observation before the invoke; a completion on the volume that may have changed it voids it
            if r['seq'] >= inv['seq']:
                break
            if r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume') == vol:
                before = r
            elif before is not None and r['kind'] == 'complete' and r['outcome'] != 'refused' and touches(inv_of[r['of']], vol):
                before = None
        for r in recs:   # the first observation after the complete, unless an operation on the volume is invoked first
            if r['seq'] <= comp['seq']:
                continue
            if r['kind'] == 'invoke' and touches(r, vol):
                break
            if r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume') == vol:
                after = r
                break
        if before is None or after is None:
            notes.append('not judged: %s: no valid observation %s it' % (name, 'before' if before is None else 'after'))
            continue
        b, a = observed_state(before, fit, levels), observed_state(after, fit, levels)
        rw = master_restart_between(restarts, before['seq'], after['seq'])
        und = []
        diff, missing = state_diff(b, a, rw, released_between(rel, vol, before['seq'], after['seq']), master_outage_between(windows, before['seq'], after['seq']), undecided=und)
        if diff is not None:
            note_compared(compared, before, after, b, a, rw)
        if diff is None and und:
            # Only what the format level would decide is open: never a PASS.
            undecided.append('not judged: %s (%s): observations seq %d, %d: %s' % (name, lim, before['seq'], after['seq'], missing))
            continue
        if diff is None:
            notes.append('not judged: %s: observations seq %d, %d: %s' % (name, before['seq'], after['seq'], missing))
            continue
        lacking = [p for p in REQUIRED_PARTS if p in missing]
        if lacking:
            notes.append('not judged: %s: observations seq %d, %d record no %s (required)' % (name, before['seq'], after['seq'], ', '.join(lacking)))
            continue
        effect = (comp.get('result') or {}).get('effect') if comp['outcome'] == 'refused_effect' else None
        if effect is not None and effect['part'] not in STATE_PARTS:
            notes.append('not judged: %s: its effect names %r, not a compared part (%s)' % (name, effect['part'], ', '.join(STATE_PARTS)))
            continue
        if effect is not None and effect['part'] in missing:
            notes.append('not judged: %s: observations seq %d, %d record no %s (its effect)' % (name, before['seq'], after['seq'], effect['part']))
            continue
        span = '(observations seq %d, %d)' % (before['seq'], after['seq'])
        # Maintenance by content (rule 1): with no other operation on the
        # volume between, a maintenance-shaped difference is no change of
        # the judged state: the refusal changed nothing, the limit printed.
        if effect is None and diff and hasattr(PRODUCT, 'background_attribution') and not any(
                r['kind'] == 'invoke' and r['seq'] != inv['seq'] and before['seq'] < r['seq'] < after['seq'] and touches(r, vol) for r in recs):
            bg, _ = PRODUCT.background_attribution(before, after, b[0], a[0], diff)
            if bg is not None:
                notes.append('%s (%s) %s: changed nothing: maintenance between observations: %s; %s' % (name, lim, comp['outcome'], bg, PRODUCT.maintenance_limit()))
                maintained += 1
                diff = []
        # The product reader may lay a part's change to the subject's own
        # background work it can account for (the architect's rule (b) on
        # #201): such a part leaves the diff, explained (a note) or not
        # explained (UNKNOWN, named), never a pass on what it cannot count.
        violations = []
        if hasattr(PRODUCT, 'explain_refusal_records'):
            # A refusal whose product keeps a record of it (the reader names
            # which, with its citation): exactly that record judged, the
            # listing leaves the diff, explained (a note), not explained
            # (UNKNOWN, named) or a violation; any other change stays.
            diff, kept, open_, bad = PRODUCT.explain_refusal_records(recs, inv, comp, before, after, b[0], a[0], diff)
            notes += ['%s (%s) %s: %s' % (name, lim, comp['outcome'], x) for x in kept]
            unexplained += ['%s (%s) %s: %s' % (name, lim, comp['outcome'], x) for x in open_]
            violations += ['%s (%s) %s: %s' % (name, lim, comp['outcome'], x) for x in bad]
        if hasattr(PRODUCT, 'explain_background'):
            # alone: no operation but this one touched the volume between the two observations
            alone = not any(r['kind'] == 'invoke' and r['seq'] != inv['seq'] and before['seq'] < r['seq'] < after['seq'] and touches(r, vol) for r in recs)
            diff, done, open_, bad = PRODUCT.explain_background(before, after, b[0], a[0], diff, effect['part'] if effect else None, alone)
            notes += ['%s (%s) %s: %s' % (name, lim, comp['outcome'], x) for x in done]
            unexplained += ['%s (%s) %s: %s' % (name, lim, comp['outcome'], x) for x in open_]
            violations += ['%s (%s) %s: %s' % (name, lim, comp['outcome'], x) for x in bad]
        found = ['%s (%s) %s but its %s changed: %s -> %s %s'
                 % (name, lim, comp['outcome'], part, show_part(b, part), show_part(a, part), span)
                 for part in diff if effect is None or part != effect['part']] + violations
        if effect is not None:
            # The effect is a state that stays: after the operation its part
            # HAS the documented value (before: another value, or already
            # this one, as for a repeated refusal); every other part is
            # unchanged (above).
            bad, cannot = PRODUCT.effect_state(effect['part'], effect['to'], after)
            if bad:
                found.append('%s (%s) refused_effect but its %s is not in the documented state: %s (effect %r, %s) %s'
                             % (name, lim, effect['part'], '; '.join(bad), effect['to'], effect['cite'], span))
            elif cannot and not found:
                notes.append('not judged: %s: observation seq %d cannot show its effect: %s' % (name, after['seq'], '; '.join(cannot)))
                continue
        if und and not found:
            # Every definite difference explained away (or none): the expiry
            # the format level would decide is still open. The pair is not
            # judged and adds no coverage, as an expiry-only pair.
            undecided.append('not judged: %s (%s): observations seq %d, %d: %s' % (name, lim, before['seq'], after['seq'], '; '.join(und)))
            continue
        gaps.update(missing)
        per[lim][1] += 1
        if not last:
            attempts_judged += 1
        f += found
    report = ['limit %s: %d of %d refusal(s) judged' % (lim, j, n) for lim, (n, j) in sorted(per.items())]
    if maintained:
        report.append('refusal pairs judged across maintenance: %d' % maintained)
    if gaps:
        notes.append('not compared (recorded by no observation): %s' % ', '.join(p for p in STATE_PARTS if p in gaps))
    replaced = sum(1 for inv, _ in refusals if inv['seq'] in earlier)
    if replaced:
        notes.append('refused attempts a later attempt of the same request replaced: %d (%d judged), each counted under its limit'
                     % (replaced, attempts_judged))
    judged = sum(j for _, j in per.values())   # judged: refused attempts judged
    guarded = guard_trips(recs, limit)
    report += [guarded[lim] for lim in sorted(guarded)]
    cleaned, attributed = {}, {}
    unread = {}
    checked, bf = baseline(recs, compared, cleaned, attributed, unread)
    if unread:
        notes.append('baseline: observations not read (%s): %d (%s); %s' % (
            PRODUCT.UNREAD_WHY, sum(unread.values()), ', '.join('%s %d' % (v, unread[v]) for v in sorted(unread)), PRODUCT.UNREAD_LIMIT))
    notes += [PRODUCT.cleaning_note(vol, cleaned[vol]) for vol in sorted(cleaned)]
    notes += [PRODUCT.background_note(vol, attributed[vol]) for vol in sorted(attributed)]
    counts = {}
    for rule in compared.values():
        counts[rule] = counts.get(rule, 0) + 1
    if counts:   # the row had leases to look at: the line is printed, a zero as zero
        notes.append(PRODUCT.compared_note(counts))
    if of or negative_landed:
        return {'verdict': 'FAIL', 'judged': judged, 'findings': of + negative_landed + bf + f + notes_of(report + notes + negative_unplaced)}
    if bf or not checked:   # a change at a refusal may be the background work: not laid to the refusal
        return {'verdict': 'UNKNOWN', 'judged': judged, 'findings': (bf or ['baseline not established: no two consecutive observations of a volume with nothing between them']) + f + report + notes + negative_unplaced}
    if f:
        return {'verdict': 'FAIL', 'judged': judged, 'findings': f + notes_of(unexplained + report + notes + negative_unplaced)}
    if unexplained or undecided or negative_unplaced:
        return {'verdict': 'UNKNOWN', 'judged': judged, 'findings': unexplained + undecided + negative_unplaced + report + notes}
    unjudged = [lim for lim, (n, j) in sorted(per.items()) if not j]
    if unjudged or guarded:
        first = ['limit(s) with no judged refusal: %s' % ', '.join(unjudged)] if unjudged else []
        first += ['limit(s) a rerun guard left not judged: %s' % ', '.join(sorted(guarded))] if guarded else []
        return {'verdict': 'UNKNOWN', 'judged': judged, 'findings': first + report + notes}
    return {'verdict': 'PASS', 'judged': judged, 'findings': report + notes}


def flushed(args):
    """A write record without a flush key, or with "flush": true, was issued
    with the fsync; "flush": false was not. Anything else is not a record the
    runner writes."""
    f = args.get('flush', True)
    if f is not True and f is not False:
        raise TypeError('write flush %r' % (f,))
    return f


def killed(inv, comp):
    """A process kill counts unless it was refused (an unknown kill may have
    killed)."""
    return inv['verb'] == 'kill' and (comp is None or comp['outcome'] != 'refused')


def kill_scope(inv):
    """The volumes a kill reaches on the data path: a set (empty: none), or
    None for every volume. The product reader reads the kill's arguments
    (for block: a holder kill reaches its volume, a master kill none)."""
    return PRODUCT.kill_scope(inv)


@unknown_on_overlap
def dur(recs, losses=None):
    """Durability with flush.
    Scope (M2): one holder at a time on the same store, one replica: a
    volume's data path is its holder and that holder's store, nothing else.
    Replicated volumes (a failover to another replica) are M3's and are not
    judged here; a PASS says so. Per volume and block:
      durable   the values the last durable write may have left: a flushed
                write acknowledged (ok), or the writes since the previous
                durable state once a flush of the same volume is acknowledged
                (from the last acknowledged write on; with none acknowledged,
                added to the previous durable values). A flush with outcome
                unknown or refused makes nothing durable.
      volatile  every write completed (ok or unknown) since the durable state.
      open      the values of unknown writes whose holder is not known dead:
                such a write may take effect at any time until then, also
                after a later durable write.
      may hold  what a read may return: C1's shadow (an ok write its value
                only, an unknown write adds its value), with open unknowns.
    A kill (verb kill, outcome not refused, applied at its invoke) reaches
    the volumes kill_scope() names. A holder kill (args.volume) makes that
    volume's holder known dead: it may lose that volume's unflushed writes
    and settles that volume's open unknowns, and no other volume's. A kill of
    the master reaches no holder: it loses nothing and settles nothing (the
    data path is the holders'), so a run whose only kills are the master's
    is judged as a run without a kill. A kill naming no volume is applied to
    every volume, and a note says so: there it allows each volume to lose
    unflushed writes the killed process may not explain, and settles every
    open unknown, so an unknown whose holder in fact survived and lands
    later is reported although the product may be right; every finding
    after such a kill says that it was applied to every volume.
    A holder restarted with no recorded kill (a healthy observation whose
    result.holders gives the volume another pid or start time than the
    previous healthy observation, with no kill or restart reaching that
    volume between them; for example its lease lost in a long master outage
    and the unit restarted it) is a kill of that volume at the later healthy
    record, reported "holder of <v> restarted with no recorded kill (healthy
    seq a -> b)". Reads between the restart and that record are judged as
    before a kill.
    At a kill each block may hold durable | volatile | open: the last durable
    value, any write invoked after it, or any unknown write whose holder was
    alive after the durable point. Then the unknowns are settled: the first
    read of the block after the kill fixes its value, and a later read that
    differs with no write (and no kill) in between FAILS. That first read
    also fixes what the next kill may leave: the durable set before the kill
    plus the value read, or the value read alone when it is one of that
    durable set (it says which durable value it was). So a value lost at one
    kill does not come back at the next, and a durable value read does not
    vanish at the next kill unless a later write explains it. A read outside its
    block's may hold FAILS; after a kill the finding says which: ZERO although
    a durable write exists, content no write produced, or an older value than
    the last durable one that no open unknown explains.
    Counted and reported on PASS: on the first read after a kill, every
    acknowledged unflushed write after the value read ("acknowledged, not
    flushed, lost: n"; not counted when an older unknown landed over them);
    and every read whose value only an unknown write invoked before the last
    durable write explains ("unknown write landed after a later durable
    write: n"). Without a kill this is C1's rule, judged the same way here,
    and every written block is read after its last write. No kill and no
    unflushed write: FAIL, not exercised.
    `losses` (with_declared_loss): at each listed move's completion, and not
    before, a block of the moved volume whose latest writes the move may
    have lost may also hold, and keep durable, what it held before the
    first of them (lost_suffix_values), until the block's first ok read
    after it chooses one (the move selected one image: that value is then
    the block's current and durable one) or a write replaces them."""
    ops_ = operations(recs)
    at_move = {}   # move completion seq -> [(volume, lifted write completion seqs)]
    for done, lvol, lifted in losses or []:
        at_move.setdefault(done, []).append((lvol, lifted))
    comp_of = {inv['seq']: comp for inv, comp in ops_}
    # Kills that reach a holder; a master kill reaches none.
    nkills = sum(1 for inv, comp in ops_ if killed(inv, comp) and kill_scope(inv) != set())
    unscoped = []   # seqs of kills applied to every volume
    nunflushed = sum(1 for inv, _ in ops_ if inv['verb'] == 'write' and not flushed(inv.get('args') or {}))
    if not nkills and not nunflushed:
        return verdict([Coverage('no kill of a holder and no unflushed write in the history: DUR not exercised')])
    _, _, images = replay(recs)
    base = {}    # volume -> {lba: set}, a restore target's initial content
    st = {}      # (volume, lba) -> block state
    inv_of = {}
    f, lost, landed, unread_after_kill, judged_after_kill, reads_judged = [], 0, 0, 0, 0, 0
    last_write, last_read = {}, {}

    def block(vol, lba):
        b = st.get((vol, lba))
        if b is None:
            init = set(base.get(vol, {}).get(lba, {ZERO}))
            # kill: (kill seq, durable, volatile, early unknowns, open unknowns) until the
            # first read after the kill; settled: the value that read fixed.
            # writes: (completion seq, cur before, cur after) of each, for a declared loss;
            # moved: a completed move's alternatives, not yet chosen by a read.
            b = st[(vol, lba)] = {'durable': init, 'volatile': [], 'cur': set(init), 'open': set(),
                                  'produced': set(init), 'kill': None, 'settled': None, 'writes': [], 'moved': False}
        return b

    kinds = {}   # kill seq -> what the findings say about it

    def apply_kill(seq, scope):
        # scope: a set of volumes, or None for every volume.
        for (kv, _), b in st.items():
            if scope is not None and kv not in scope:
                continue
            drop_kill(b)
            vals = {s for s, _ in b['volatile']}
            early = b['open'] - b['durable'] - vals   # unknowns invoked before the durable point
            allowed = b['durable'] | vals | b['open']
            b['kill'] = (seq, set(b['durable']), list(b['volatile']), early, set(b['open']))
            b['cur'], b['open'], b['durable'], b['volatile'] = set(allowed), set(), set(allowed), []
            b['settled'] = None

    # Holder identities from healthy records: volume -> (pid, start) and the
    # healthy seq it was seen at; covered: volumes a kill or restart reached
    # since (None: one that names no volume reached every volume).
    holders, holder_seq, covered = {}, {}, set()
    restarted = []

    def drop_kill(b):
        # A block whose kill was never resolved by a read: its acknowledged
        # unflushed writes are neither lost nor kept as far as the history shows.
        nonlocal unread_after_kill
        if b['kill'] is not None and any(ack for _, ack in b['kill'][2]):
            unread_after_kill += 1
        b['kill'] = None

    for i, r in enumerate(recs):
        if r['kind'] == 'invoke':
            inv_of[r['seq']] = r
            if r['verb'] in ('kill', 'restart'):
                # Either one explains a new holder at the next healthy record
                # (a refused one too: the check is about explaining, not judging).
                reach = kill_scope(r)
                covered.update({None} if reach is None else reach)
            scope = kill_scope(r) if killed(r, comp_of.get(r['seq'])) else set()
            if scope is None:
                unscoped.append(r['seq'])
                kinds[r['seq']] = ' (a kill naming no volume, applied to every volume)'
            if scope != set():
                apply_kill(r['seq'], scope)
            continue
        if r['kind'] == 'observe' and r.get('verb') == 'healthy':
            # The product reader names each volume's holder identity in the
            # healthy record; a changed identity is a restarted holder.
            seen = PRODUCT.holder_identity(r)
            for hv, ident in sorted(seen.items()):
                if hv in holders and holders[hv] != ident and hv not in covered and None not in covered:
                    restarted.append('holder of %s restarted with no recorded kill (healthy seq %d -> %d)' % (hv, holder_seq[hv], r['seq']))
                    kinds[r['seq']] = ' (holder of %s restarted with no recorded kill)' % hv
                    apply_kill(r['seq'], {hv})
                holders[hv], holder_seq[hv] = ident, r['seq']
            # A kill or restart is "between" two healthy records of a volume
            # only until the volume's next one.
            covered.difference_update(seen)
            if seen:
                covered.discard(None)
            continue
        if r['kind'] != 'complete':
            continue
        for lvol, lifted in at_move.get(r['seq'], []):
            # The move's declared loss, from its completion on: the block may
            # hold, and keep through a later kill, what it held before the
            # lost writes; the obligations before the move stand.
            for (v, _), b in st.items():
                extra = lost_suffix_values(b['writes'], lifted) if v == lvol else set()
                if extra:
                    b['cur'] |= extra
                    b['durable'] |= extra
                    b['moved'] = True
        inv = inv_of[r['of']]
        verb, out, vol, args = inv['verb'], r['outcome'], inv.get('volume'), inv.get('args') or {}
        if verb in WRITE_VERBS and out in ('ok', 'unknown'):
            for lba, sha in written_blocks(inv):
                # A fill's blocks are flushed writes (its one fsync precedes its ok).
                fl = flushed(args) if verb == 'write' else True
                b = block(vol, lba)
                before = set(b['cur'])
                drop_kill(b)
                if out == 'ok':
                    # An acknowledged write replaces the move's alternatives; an
                    # unknown one stays open beside them (a read still settles them).
                    b['moved'] = False
                b['settled'] = None
                b['produced'].add(sha)
                if out == 'ok':
                    b['cur'] = {sha}
                else:
                    b['cur'].add(sha)
                    b['open'].add(sha)
                if fl and out == 'ok':
                    b['durable'], b['volatile'] = {sha}, []
                else:
                    b['volatile'].append((sha, out == 'ok'))   # ok here is acknowledged and NOT flushed
                b['writes'].append((r['seq'], before, set(b['cur'])))
                last_write[(vol, lba)] = i
        elif verb == 'flush' and out == 'ok':
            for (v, _), b in st.items():
                if v != vol or not b['volatile']:
                    continue
                vals = [s for s, _ in b['volatile']]
                acked = [k for k, (_, ack) in enumerate(b['volatile']) if ack]
                b['durable'] = set(vals[acked[-1]:]) if acked else b['durable'] | set(vals)
                b['volatile'] = []
        elif verb == 'restore' and out == 'ok':
            base[vol] = images.get(r['seq']) or {}
            for key in [k for k in st if k[0] == vol]:
                del st[key]
        elif verb == 'read' and out == 'ok':
            lba = args['lba']
            b = block(vol, lba)
            got = (r.get('result') or {}).get('sha256')
            allowed = b['cur'] | b['open']
            k, settled = b['kill'], b['settled']
            reads_judged += 1
            if got not in allowed:
                if settled is not None:
                    f.append('read %s lba %d seq %d returned %s, but the read at seq %d after the kill at seq %d%s returned %s, with no write in between: the value changed after the unknowns were settled'
                             % (vol, lba, inv['seq'], got, settled[1], settled[0],
                                kinds.get(settled[0], ''), settled[2]))
                elif k is None:
                    f.append('read %s lba %d seq %d returned %s, not one of %s' % (vol, lba, inv['seq'], got, sorted(allowed)))
                else:
                    if got == ZERO:
                        why = 'ZERO although a durable write exists'
                    elif got not in b['produced']:
                        why = 'content no write produced'
                    else:
                        why = 'an older value than the last durable one that no open unknown explains'
                    f.append('after the kill at seq %d%s, read %s lba %d seq %d returned %s: %s (allowed %s)' % (
                        k[0], kinds.get(k[0], ''), vol, lba, inv['seq'], got, why, sorted(allowed)))
            elif k is not None:
                _, kdur, vlist, early, _ = k
                if got in early and got not in kdur and got not in {s for s, _ in vlist}:
                    landed += 1
                else:
                    at = max((n for n, (s, _) in enumerate(vlist) if s == got), default=-1)
                    lost += sum(1 for _, ack in vlist[at + 1:] if ack)
            elif got not in b['cur'] and got not in b['durable'] and got not in {s for s, _ in b['volatile']}:
                landed += 1   # only an open unknown from before the durable point explains it
            if k is not None:
                judged_after_kill += 1
                b['kill'] = None
                # Settled: the holder is dead, every unknown took effect or
                # never will; the block holds the value read until a write.
                b['cur'] = {got}
                # The next kill may leave only the durable set before this
                # kill plus the value read: a write lost here, or an unknown
                # settled as not taken effect, does not come back. A value
                # read that is one of that durable set and of nothing newer
                # names the durable value: the others do not come back either.
                newer = {s for s, _ in k[2]}   # writes after the durable point
                b['durable'] = {got} if got in k[1] and got not in newer else k[1] | {got}
                b['settled'] = (k[0], inv['seq'], got)
            if b.get('moved') and got in allowed and got in b['open']:
                # An open unknown's value read: that write landed and
                # replaces the recovered alternatives for later reads. Its
                # durability is not known, so the durable alternatives stay
                # for a later kill, and the image stays unsettled.
                b['cur'] = {got}
            elif b.get('moved') and got in b['cur']:
                # The move selected one image: the value read is the block's
                # current and durable value from now on, so neither a later
                # read nor a later kill brings back an alternative it did
                # not choose. Open unknowns stay open: they may still land.
                b['cur'], b['durable'], b['volatile'], b['moved'] = {got}, {got}, [], False
            last_read[(vol, lba)] = i
    for b in st.values():
        drop_kill(b)
    nkills += len(restarted)   # a holder restarted with no recorded kill is a kill
    if nkills:
        if not judged_after_kill:
            f.append(Coverage('%d kill(s), no block read after any of them: the durability rule judged nothing' % nkills))
    else:
        # C1's rule without a kill: every written block is read after its last write.
        unread = sorted(key for key, w in last_write.items() if last_read.get(key, -1) < w)
        if unread:
            f.append(Finding('written, never read afterwards: %d (%s)' % (len(unread), ', '.join('%s lba %d' % key for key in unread[:8])), 'unread_write'))
    notes = ['acknowledged, not flushed, lost: %d' % lost, 'unknown write landed after a later durable write: %d' % landed] + restarted
    notes.append("scope: same holder, same store, one replica (M2); replicated volumes are M3's and not judged here")
    if unscoped:
        notes.append('kill(s) naming no volume, applied to every volume: seq %s' % ', '.join(str(x) for x in unscoped))
    if unread_after_kill:
        notes.append('acknowledged, not flushed, not read after the kill: %d block(s)' % unread_after_kill)
    # judged: the reads judged after a kill; in a run without a holder kill,
    # the reads judged by C1's rule (its unflushed writes are what it tests).
    judged = judged_after_kill if nkills else reads_judged
    if not f and not judged:
        f.append(Coverage('no read judged: DUR not exercised'))
    return {'verdict': 'FAIL' if f else 'PASS', 'judged': judged, 'findings': f + notes_of(notes)}



# C6 latency bounds (BOUNDS) and recovery terms (RECOVERY) come from the
# product's checks.json, each with its cite: only a bound a page states, never
# an invented number. Recovery is a bound on REACHING a healthy point, not the
# latency of an operation: a holder is healthy again by
#   max(kill completion + regrant, restart completion) + start_wait.
# (For block: no stated operation bound, regrant 65 s, start wait 30 s, no
# restart bound for the master.)
RUNNER_VERBS = FAULT_VERBS + ('kill', 'restart')   # the environment's operations, not the product's


def healthy_points(recs):
    """Seqs of the healthy observations with healthy true and no operation in flight."""
    open_, out = set(), []
    for r in recs:
        if r['kind'] == 'invoke':
            open_.add(r['seq'])
        elif r['kind'] == 'complete':
            open_.discard(r['of'])
        elif r['kind'] == 'observe' and r.get('verb') == 'healthy' and (r.get('result') or {}).get('healthy') is True and not open_:
            out.append(r['seq'])
    return out


def _volume_changed(recs, vol, lo, hi, lba=None):
    """The first operation on `vol` invoked in (lo, hi) that may change what a
    placement reads: any verb but read, and for a block (lba given) a write to
    that block, a restore onto the volume or a delete. A refused one changed
    nothing."""
    for inv, comp in operations(recs):
        if not lo < inv['seq'] < hi or inv.get('volume') != vol:
            continue
        if comp is not None and comp['outcome'] == 'refused':
            continue
        if lba is not None and not ((inv['verb'] == 'write' and (inv.get('args') or {}).get('lba') == lba) or inv['verb'] in ('restore', 'delete')):
            continue
        if lba is None and inv['verb'] in CHECKS.get('volume_baseline', {}).get('nonchanging_verbs', ('read', 'write')):
            continue
        return inv
    return None


def _place_write(recs, inv, done, after):
    vol, lba, sha = inv['volume'], inv['args']['lba'], inv['args']['sha256']
    prior = replay([r for r in recs if r['seq'] < inv['seq']])[0].may_hold(vol, lba)
    for i2, c2 in operations(recs):
        if i2['seq'] <= done or i2.get('volume') != vol:
            continue
        if i2['verb'] == 'read' and i2['args']['lba'] == lba and i2['seq'] > after and c2 is not None and c2['outcome'] == 'ok':
            ch = _volume_changed(recs, vol, done, i2['seq'], lba)
            if ch is not None:
                return None, 'seq %d %s changed the block before the read seq %d' % (ch['seq'], ch['verb'], i2['seq'])
            got = (c2.get('result') or {}).get('sha256')
            if got == sha:
                return 'took effect', 'read seq %d' % i2['seq']
            if got in prior:
                return 'did not', 'read seq %d' % i2['seq']
            return 'third', 'read seq %d returned %s: neither its value %s nor a prior one %s' % (i2['seq'], got, sha, sorted(prior))
    return None, 'no ok read of %s lba %d after seq %d' % (vol, lba, after)


def _observation(recs, vol, after, readable=None):
    for r in recs:
        if (r['seq'] > after and r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume') == vol
                and (readable is None or readable(r))):
            return r
    return None


def _observation_before(recs, vol, before):
    """The latest observation of `vol` before seq `before`, or None."""
    best = None
    for r in recs:
        if r['seq'] >= before:
            break
        if r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume') == vol:
            best = r
    return best


def _of_volume(inv, vol):
    """Whether an operation may touch `vol`: one of `vol`, or one naming no
    volume (a process's kill or restart) that does not name another."""
    if inv.get('volume'):
        return inv['volume'] == vol
    named = (inv.get('args') or {}).get('volume')
    return not named or named == vol


def _place_by_next(recs, inv, done):
    """An unknown verb of a next-observation row (product next_rule: a
    cut), placed by the product's place_by_next against the observation
    right before its invoke: the latest observation of its volume with a
    lower seq, with nothing of the volume between but the row's
    allowed_between verbs. Then the observations of the volume after its
    completion, in order, until the first the product places (an open
    session: the operation may still be in flight, read on). Between it
    and that observation, a verb of the row's superseded_by with an ok
    outcome resolves it as superseded (that operation explains the state;
    a refused one changed nothing; an unknown one, or one never answered,
    explains nothing: not placed); any other verb outside allowed_between
    leaves it not placed. A holder the product may commit beside the
    history (product self_commit: a periodic cut, a scheduled snapshot) is
    not placed. Returns (how, why, at); how None: not
    placed, a coverage case (the history lacks what places it)."""
    vol, verb = inv['volume'], inv['verb']
    superseded_by, allowed = PRODUCT.next_rule(verb)
    comps = {i['seq']: c for i, c in operations(recs)}
    ops_ = [i for i, c in operations(recs) if i['seq'] != inv['seq'] and _of_volume(i, vol)
            and not (c is not None and c['outcome'] == 'refused')]
    base = _observation_before(recs, vol, inv['seq'])
    if base is None:
        return None, 'no observation of %s before it' % vol, 'the next observation'
    pre = next((i for i in ops_ if base['seq'] < i['seq'] < inv['seq'] and i['verb'] not in allowed), None)
    if pre is not None:
        return None, 'seq %d %s ran between the observation seq %d and it: no observation right before it' % (pre['seq'], pre['verb'], base['seq']), 'the next observation'
    sched = PRODUCT.self_commit(recs, vol, inv['seq'])
    if sched is not None:
        return PRODUCT.place_case(verb, 'self_commit'), 'not placed: %s may commit beside it' % sched, 'the next observation'
    last = None
    for r in recs:
        if r['seq'] <= done or r['kind'] != 'observe' or r.get('verb') != 'observe' or r.get('volume') != vol:
            continue
        at = 'observation seq %d' % r['seq']
        between = [i for i in ops_ if done < i['seq'] < r['seq']]
        later = [i for i in between if i['verb'] in superseded_by]
        if later:
            open_ = [i for i in later if comps.get(i['seq']) is None or comps[i['seq']]['outcome'] != 'ok']
            if open_:
                return None, 'seq %d %s between it and %s answered %s: it explains nothing' % (
                    open_[0]['seq'], open_[0]['verb'], at, 'nothing' if comps.get(open_[0]['seq']) is None else comps[open_[0]['seq']]['outcome']), at
            return PRODUCT.place_case(verb, 'superseded'), 'superseded by seq %d %s (ok) before %s' % (later[0]['seq'], later[0]['verb'], at), at
        other = next((i for i in between if i['verb'] not in allowed), None)
        if other is not None:
            return None, 'seq %d %s ran between it and %s' % (other['seq'], other['verb'], at), at
        case, how, why = PRODUCT.place_by_next(verb, base, r, recs)
        if how is not None:
            return how, why + ' (at %s, against the observation seq %d)' % (at, base['seq']), at
        if case not in PRODUCT.READ_ON:
            return None, why, at
        last = (why, at)
    if last is not None:
        return None, 'the history ends still in flight: %s (the last, %s)' % last, last[1]
    return None, 'no observation of %s after it' % vol, 'the next observation'


def _baseline(recs, vol, before):
    """The latest observation of `vol` before seq `before` with nothing that may
    change it in between (C5's rule, writes aside)."""
    best = None
    for r in recs:
        if r['seq'] >= before:
            break
        if r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume') == vol:
            best = r
    if best is None or _volume_changed(recs, vol, best['seq'], before) is not None:
        return None
    return best


def recovery_findings(recs, ops_, healthy):
    """Recovery on the history's one clock, as the pages read: the holder is
    healthy again (the first healthy observation with healthy true after its
    restart) by max(its kill's completion + regrant, the restart's
    completion) + start_wait. A blockmaster restart has no stated bound and
    is listed; so is a holder restart whose recovery a blockmaster kill or
    restart overlaps (the pages then move the re-grant to after the master's
    restart), a restart without an ok completion, and one with no ok kill of
    the holder before it (no moment to measure from)."""
    f, notes, timed = [], [], 0   # timed: recoveries measured against the deadline
    regrant, rwhere = RECOVERY['regrant']
    wait, wwhere = RECOVERY['start_wait']
    for inv, comp in ops_:
        if inv['verb'] != 'restart':
            continue
        proc = PRODUCT.process_of(inv)
        name = 'restart seq %d %s' % (inv['seq'], proc)
        if proc == MASTER:
            notes.append('recovery not judged: %s (no restart bound stated for the master)' % name)
            continue
        if HOLDER_PREFIX is None or not proc.startswith(HOLDER_PREFIX):
            notes.append('recovery not judged: %s (not a holder)' % name)
            continue
        if comp is None or comp['outcome'] != 'ok':
            notes.append('recovery not judged: %s (%s: no moment to measure from)' % (name, 'no completion' if comp is None else 'outcome ' + comp['outcome']))
            continue
        h = next((r for r in healthy if r['seq'] > comp['seq'] and (r.get('result') or {}).get('healthy') is True), None)
        if h is None:
            f.append('%s: never healthy afterwards (bounds: re-grant %g s, %s; start wait %g s, %s)' % (name, regrant, rwhere, wait, wwhere))
            continue
        # The holder's stop: its latest kill before this restart.
        kills = [(i2, c2) for i2, c2 in ops_ if i2['verb'] == 'kill' and i2['seq'] < inv['seq']
                 and PRODUCT.process_of(i2) == proc]
        start = kills[-1][0]['seq'] if kills else inv['seq']
        master = next((i2 for i2, _ in ops_ if i2['verb'] in ('kill', 'restart') and start < i2['seq'] < h['seq']
                       and PRODUCT.process_of(i2) == MASTER), None)
        if master is not None:
            notes.append('recovery not judged: %s (%s %s seq %d before its healthy point)' % (name, MASTER, master['verb'], master['seq']))
            continue
        if not kills or kills[-1][1] is None or kills[-1][1]['outcome'] != 'ok':
            notes.append('recovery not judged: %s (no kill of %s completed ok before it: the stop is not known)' % (name, proc))
            continue
        stop = kills[-1][1]['mono_ns']
        regranted = stop + regrant * 10**9
        deadline = max(regranted, comp['mono_ns']) + wait * 10**9
        timed += 1
        if h['mono_ns'] > deadline:
            s = lambda ns: (ns - stop) / 1e9   # seconds after the stop
            f.append('%s: healthy at %.3f s after the stop (healthy seq %d), past the deadline %.3f s = max(re-grant: stop + %g s = %.3f s, '
                     'restart completion %.3f s) + start wait %g s (%s; %s)'
                     % (name, s(h['mono_ns']), h['seq'], s(deadline), regrant, s(regranted), s(comp['mono_ns']), wait, rwhere, wwhere))
    return f, notes, timed


# The runner's own allowance between a unit restart's due time (its exit +
# RestartSec) and the start of its launch (unit_restart launch_ts - due_ts):
# scheduling slack of the runner's unit emulation, not a product bound.
UNIT_LAUNCH_ALLOWANCE_S = 2

UNIT_TIMING_KEYS = ('exit_ts', 'due_ts', 'launch_ts')


def unit_timing(r):
    """A unit_restart record's launch timing: (None, None) with none of
    UNIT_TIMING_KEYS (a legacy record, read from exited_ms_before alone);
    ((exit_ts, due_ts, launch_ts), None) for a whole, consistent bundle;
    (None, why) for anything else, the record's volume and
    exited_ms_before included (a record carrying any of the three is
    checked whole, never skipped). Whole and consistent: the three keys
    integers (the history's clock, ns), restart_sec a non-negative number,
    due_ts = exit_ts + restart_sec (as the runner computes it), exit_ts no
    later than the record's stamp minus exited_ms_before (both read the
    same exit age, the stamp later; exit_ts is itself an upper-bound
    estimate of the exit from one remote age sample, not an exact event
    time across the two clocks), and due_ts <= launch_ts <= the record's
    stamp (the record is written once the launch returned)."""
    res = r.get('result') or {}
    present = [k for k in UNIT_TIMING_KEYS if k in res]
    if not present:
        return None, None
    isint = lambda x: isinstance(x, int) and not isinstance(x, bool)
    vol, ago = res.get('volume'), res.get('exited_ms_before')
    if not isinstance(vol, str) or not vol:
        return None, 'volume %r not a volume name' % (vol,)
    if not isint(ago) or ago < 0:
        return None, 'exited_ms_before %r not a non-negative integer' % (ago,)
    if len(present) < len(UNIT_TIMING_KEYS):
        return None, 'the launch timing is partial (%s without %s)' % (
            ', '.join(present), ', '.join(k for k in UNIT_TIMING_KEYS if k not in res))
    bad = [k for k in UNIT_TIMING_KEYS if not isint(res[k])]
    if bad:
        return None, '%s not an integer' % ', '.join(bad)
    rs = res.get('restart_sec')
    if not isinstance(rs, (int, float)) or isinstance(rs, bool) or not math.isfinite(rs) or rs < 0:
        return None, 'restart_sec %r not a non-negative number' % (rs,)
    ex, du, la = (res[k] for k in UNIT_TIMING_KEYS)
    if du - ex != int(rs * 10**9):
        return None, 'due_ts - exit_ts = %d ns, not restart_sec %g s' % (du - ex, rs)
    if ex > r['mono_ns'] - ago * 10**6:
        return None, 'exit_ts %d later than the record stamp minus exited_ms_before (%d)' % (ex, r['mono_ns'] - ago * 10**6)
    if la < du:
        return None, 'launch_ts %d before due_ts %d' % (la, du)
    if la > r['mono_ns']:
        return None, 'launch_ts %d after the record itself (%d)' % (la, r['mono_ns'])
    return (ex, du, la), None


def unit_restart_findings(recs, healthy, undecided=None):
    """A holder the unit started again after a master outage, on the
    history's one clock, in the page's own terms: a re-grant comes at most
    regrant after the holder's process stopped and, if blockmaster
    restarted meanwhile, at most master_barrier after that restart (the
    restart deadline start + TTL plus the skew at format level 1, also the
    horizon written before the restart plus the skew at level 0: checks.json
    recovery master_barrier by_format_level), whichever is later; then the
    start wait. An UPPER bound only: a holder serving earlier is never
    judged, and this rule has no lower-bound check. A unit restart with no
    healthy record showing it serving and none past the bound is a
    coverage finding (kill_unrecovered_in_history): the recovery is not
    observed, so C6 FAILs (coverage), never PASS. A record that carries
    exit_ts, due_ts and launch_ts (the history's clock, ns) takes its exit
    from exit_ts, and when its launch began more than
    UNIT_LAUNCH_ALLOWANCE_S after due_ts (the exit + RestartSec) the
    lateness is the runner's (its unit emulation), not the product's: a
    coverage finding (unit_restart_runner_late), and that restart is not
    timed; so C6 FAILs (coverage), never PASS on it. A record carrying any
    of the three whose bundle is not whole and consistent (unit_timing) is
    invalid evidence: a coverage finding (unit_restart_timing_invalid), with
    or without a master outage, never timed and never read the legacy way.
    For each unit_restart record
    after a recorded master outage (an ok kill of the master invoked before
    the record, and its next ok restart completed after the holder's exit),
    the bound is max(the exit + regrant, that restart's completion +
    master_barrier) + start_wait, and the first healthy record after the
    unit restart showing the volume served by a holder (in holders with a
    pid, not in not_serving) must come by it: later is a violation. The
    exit is the record's stamp minus exited_ms_before (an upper bound on
    the exit: the bound is never tighter than the page's). A unit_restart
    with no master outage around its exit is left to the rules as they
    were. master_barrier is keyed on the cluster's format level at that
    restart (level_terms): with none shown, a recovery inside the bound at
    every level passes, one past it at every level is a violation, and one
    between is appended to `undecided` (C6 UNKNOWN), never judged on a level
    not shown. Returns (findings, notes, timed)."""
    f, notes, timed = [], [], 0
    if 'master_barrier' not in RECOVERY:
        return f, notes, timed
    regrant, rwhere = RECOVERY['regrant']
    wait, wwhere = RECOVERY['start_wait']
    levels = format_levels(recs)
    s = 10**9
    windows = master_windows(recs)
    for r in recs:
        if r['kind'] != 'observe' or r.get('verb') != 'unit_restart':
            continue
        res = r.get('result') or {}
        vol, ago = res.get('volume'), res.get('exited_ms_before')
        # A record carrying launch timing is validated whole first (its
        # volume and exit age too): malformed is reported, never skipped.
        times, invalid = unit_timing(r)
        if invalid:
            f.append(Finding('unit restart seq %d %s: %s: the record is not evidence of when the unit relaunched it, not judged'
                             % (r['seq'], vol, invalid), 'unit_restart_timing_invalid'))
            continue
        if not vol or not isinstance(ago, int) or isinstance(ago, bool) or ago < 0:
            continue
        exited = r['mono_ns'] - ago * 10**6
        stamped = times is not None
        if stamped:
            exited = times[0]
        rest = [rc for ki, kc, ri, rc in windows if rc is not None and ki['seq'] < r['seq'] and rc['mono_ns'] > exited]
        if not rest:
            continue
        last_rc = max(rest, key=lambda rc: rc['mono_ns'])
        restarted = last_rc['mono_ns']
        lv, lwhy = levels(last_rc['seq'])
        terms = level_terms('master_barrier', lv)
        name = 'unit restart seq %d %s' % (r['seq'], vol)
        if stamped and times[2] - times[1] > UNIT_LAUNCH_ALLOWANCE_S * s:
            f.append(Finding("%s: launched %.3f s after it was due (exit + RestartSec), past the launch allowance %g s: the runner's unit "
                             "emulation was late, not judged as the product's" % (name, (times[2] - times[1]) / 1e9, UNIT_LAUNCH_ALLOWANCE_S),
                             'unit_restart_runner_late'))
            continue
        served = None
        for h in healthy:
            if h['seq'] <= r['seq']:
                continue
            hr = h.get('result') or {}
            held = (hr.get('holders') or {}).get(vol)
            if isinstance(held, dict) and 'pid' in held and vol not in (hr.get('not_serving') or []):
                served = h
                break
        late = lambda ns: (ns - exited) / 1e9

        def bound(t):
            tl, barrier, bwhere = t
            deadline = max(exited + regrant * s, restarted + barrier * s) + wait * s
            at = '' if tl is None else (' (format level %d: %s)' % (tl, lwhy) if len(terms) == 1 else ' (at format level %d)' % tl)
            return deadline, 'max(exit + regrant %g s = %.3f s, master restart seq %d completion + master_barrier %g s%s = %.3f s) + start wait %g s (%s; %s; %s)' % (
                regrant, late(exited + regrant * s), last_rc['seq'], barrier, at, late(restarted + barrier * s), wait, rwhere, bwhere, wwhere)
        lo, hi = min((bound(t) for t in terms), key=lambda b: b[0]), max((bound(t) for t in terms), key=lambda b: b[0])

        def between(what):
            undecided_ = '%s: %s, past the bound %.3f s at format level %s but within %.3f s at level %s; the history shows no format level (%s): not judged' % (
                name, what, late(lo[0]), min(terms, key=lambda t: t[1])[0], late(hi[0]), max(terms, key=lambda t: t[1])[0], lwhy)
            notes.append(undecided_)
            if undecided is not None:
                undecided.append(undecided_)
        if served is None:
            if any(h['seq'] > r['seq'] and h['mono_ns'] > hi[0] for h in healthy):
                f.append('%s: not shown serving by the bound %.3f s after its exit = %s' % (name, late(hi[0]), hi[1]))
                timed += 1
            elif any(h['seq'] > r['seq'] and h['mono_ns'] > lo[0] for h in healthy):
                between('not shown serving by the last healthy record')
            else:
                # No evidence of the recovery either way: the history ends
                # (or its healthy records stop) before the bound. Coverage,
                # as C6 treats a kill the history never shows recovered: the
                # run FAILs (coverage), never PASS on it.
                f.append(Finding('%s: no healthy record after it shows it serving, and none lies past the bound %.3f s after its exit = %s: the recovery is not observed'
                                 % (name, late(hi[0]), hi[1]), 'kill_unrecovered_in_history'))
            continue
        if served['mono_ns'] > hi[0]:
            timed += 1
            f.append('%s: serving at %.3f s after its exit (healthy seq %d), past the bound %.3f s = %s' % (name, late(served['mono_ns']), served['seq'], late(hi[0]), hi[1]))
        elif served['mono_ns'] > lo[0]:
            between('serving at %.3f s after its exit (healthy seq %d)' % (late(served['mono_ns']), served['seq']))
        else:
            timed += 1
    return f, notes, timed


def _settle(recs, ops_, inv, comp):
    """An unknown lifecycle operation leaves its volume unsettled until a
    settled record of the volume places it, within the recovery deadline:
    max(the latest completed, not refused kill reaching the volume before the operation's end +
    regrant, the operation's end) + start_wait; with no such kill, the end +
    regrant + start_wait. Returns ('resolved', why), ('fail', why), or
    ('superseded', why) when another lifecycle operation of the volume was
    invoked first, inside the deadline (its own answer sets the intent)."""
    vol = inv.get('volume')
    end = inv if comp is None else comp
    regrant, rwhere = RECOVERY['regrant']
    wait, wwhere = RECOVERY['start_wait']
    s = 10**9
    kills = [c2 for i2, c2 in ops_ if killed(i2, c2) and c2 is not None and i2['seq'] < end['seq']
             and (lambda sc: sc is None or vol in sc)(kill_scope(i2))]
    if kills:
        deadline = max(kills[-1]['mono_ns'] + regrant * s, end['mono_ns']) + wait * s
        terms = 'max(kill seq %d + %g s, the end) + %g s' % (kills[-1]['of'], regrant, wait)
    else:
        deadline = end['mono_ns'] + (regrant + wait) * s
        terms = 'the end + %g s + %g s (no kill)' % (regrant, wait)
    terms += ' (%s; %s)' % (rwhere, wwhere)
    late = lambda ns: (ns - end['mono_ns']) / 1e9
    for r in recs:
        if r['seq'] <= end['seq']:
            continue
        if r['kind'] == 'invoke' and r.get('volume') == vol and r['verb'] in PRODUCT.LIFECYCLE:
            if r['mono_ns'] <= deadline:
                return 'superseded', 'seq %d %s invoked before it settled' % (r['seq'], r['verb'])
            break
        got = PRODUCT.settled(r)
        if got is not None and got[0] == vol:
            if r['mono_ns'] <= deadline:
                return 'resolved', 'settled %s (seq %d, %.3f s after its end)' % (got[1], r['seq'], late(r['mono_ns']))
            return 'fail', 'settled only at seq %d, %.3f s after its end, past the deadline %.3f s = %s' % (r['seq'], late(r['mono_ns']), late(deadline), terms)
    return 'fail', 'never settled within the deadline %.3f s after its end = %s' % (late(deadline), terms)


def _call_matches(x, call):
    """Whether invocation x is the expected call (verb, recorded volume,
    {arg: value}): the volume it is recorded on (a restore's target) and
    each named arg (a restore's source, a release's target) exactly."""
    verb, vol, args = call
    got = x.get('args') or {}
    return x['verb'] == verb and (x.get('volume') or '') == vol and all(k in got and str(got[k]) == v for k, v in args.items())


ENDPOINT_ARGS = ('source', 'target')   # the other volume a restore or a release touches


def _touched(x):
    got = x.get('args') or {}
    return ({x.get('volume')} | {got.get(k) for k in ENDPOINT_ARGS}) - {None, ''}   # empty: unattributed, kept in the window


def after_store_fault(recs):
    """C6's rule after a store fault: (failures, notes). The requests that
    touch the record's volumes (its subject, and every volume its resolved
    follow-ups are recorded on or name as an endpoint: a restore's target and
    source, a release's source and target; a request touches the volume it
    is recorded on and its source or target arg) between a
    store_pause record and the run's next step (gen_step, gen_sweep or the
    end) must each answer ok, and there must be at least one; a request on
    another volume there is another writer's (a session's checkpoint, a
    steady load running beside the run), never a follow-up. A record that
    names no volume takes every request. Each follow-up the record names
    (action, volume, parameters) must be one of them, in order: the
    product reader's followup_calls gives the invocations it makes (verb,
    volume, record args); a later attempt of the same call is that call
    again. An invocation that is no named follow-up,
    a named one that never ran, or a named one the reader cannot resolve
    FAILS. Only a reader with no followup_calls at all (an older reader)
    keeps the count rule, and says so in a note: "matched by count only"."""
    f, notes = [], []
    comp = {x['of']: x for x in recs if x['kind'] == 'complete'}
    for i, r in enumerate(recs):
        if r['kind'] != 'observe' or r.get('verb') != 'store_pause':
            continue
        ran = []
        subject = r.get('volume')
        subjects = {subject}
        if hasattr(PRODUCT, 'followup_calls'):
            for fu in (r.get('result') or {}).get('followups') or []:
                subjects.add(fu.get('volume') or subject)
                for c in PRODUCT.followup_calls(fu) or []:
                    subjects.add(c[1])
                    subjects.update(c[2].get(k) for k in ENDPOINT_ARGS)
        subjects -= {None, ''}
        for x in recs[i + 1:]:
            if x['kind'] == 'observe' and x.get('verb') in ('gen_step', 'gen_sweep'):
                break
            if x['kind'] != 'invoke' or x['verb'] in FAULT_VERBS or x['verb'] in RUNNER_VERBS:
                continue
            touched = _touched(x)
            if subject and touched and not touched & subjects:
                continue   # another writer's request on another volume (a session's checkpoint, a steady load): not on the fault's subject
            ran.append(x)
            c = comp.get(x['seq'])
            if c is None or c['outcome'] != 'ok':
                f.append('after the store fault (record seq %d): seq %d %s %s answered %s: a request after a store fault must succeed'
                         % (r['seq'], x['seq'], x['verb'], x.get('volume', ''), 'nothing' if c is None else c['outcome']))
        followups = (r.get('result') or {}).get('followups') or []
        if not ran:
            f.append('after the store fault (record seq %d): no request followed it: a store fault must be followed by a request that succeeds' % r['seq'])
            continue
        if not hasattr(PRODUCT, 'followup_calls'):
            # An older reader: the count rule, stated as such.
            notes.append('after the store fault (record seq %d): its follow-ups matched by count only (the product reader resolves no follow-up)' % r['seq'])
            if len(ran) < len(followups):
                f.append('after the store fault (record seq %d): %d of the %d requests it names ran: each must run and succeed' % (r['seq'], len(ran), len(followups)))
            continue
        calls, unresolved = [], []
        for fu in followups:
            cs = PRODUCT.followup_calls(fu)
            if cs is None:
                unresolved.append(fu.get('action'))
                continue
            calls += [(fu, c) for c in cs]
        if unresolved:
            f.append('after the store fault (record seq %d): follow-up %s cannot be resolved (not in the product description): its evidence is not judged by count'
                     % (r['seq'], ', '.join(str(u) for u in unresolved)))
            continue
        j = 0
        for x in ran:
            if j < len(calls) and _call_matches(x, calls[j][1]):
                j += 1
            elif j > 0 and _call_matches(x, calls[j - 1][1]):
                continue   # a later attempt of the call just matched
            else:
                want = ('%s %s %s' % (calls[j][0].get('action'), calls[j][0].get('volume'), calls[j][0].get('params'))) if j < len(calls) else 'nothing more'
                f.append('after the store fault (record seq %d): seq %d %s %s %s is not the follow-up it names next (%s)'
                         % (r['seq'], x['seq'], x['verb'], x.get('volume', ''), x.get('args'), want))
                break
        else:
            if j < len(calls):
                fu = calls[j][0]
                f.append('after the store fault (record seq %d): the follow-up %s %s %s never ran: each must run and succeed'
                         % (r['seq'], fu.get('action'), fu.get('volume'), fu.get('params')))
    return f, notes


def start_effect(recs, ops_, inv, comp):
    """(effect, why) of one holder start whose process exited, by the
    observations bracketing it: an exit record alone shows no absence of
    effect (the launcher polls readiness; a HEAD claim, a brief serve or a
    fence can lie between its polls). The last observation of the volume
    with a readable HEAD before the start and the first after its
    completion: 'none' when HEAD's gen is unchanged between them and no
    read or write of the volume answered ok between them; 'changed' when
    the gen moved, or a read or write was served, and no other start of the
    volume (any not refused: an unknown or unanswered one may have claimed
    the record before timing out), commit or write lies between to explain
    it; None when the start is not bracketed, or another operation could
    explain the change."""
    key = PRODUCT.launch_key(inv)
    vol = key[0] if key is not None else None
    if vol is None or comp is None:
        return None, 'not a holder start with an answer'
    gen_of, rec = PRODUCT.observed_gen, PRODUCT.UPGRADE_RECORD
    seen = [r for r in recs if r.get('kind') == 'observe' and r.get('verb') == 'observe' and r.get('volume') == vol and gen_of(r) is not None]
    before = next((r for r in reversed(seen) if r['seq'] < inv['seq']), None)
    after = next((r for r in seen if r['seq'] > comp['seq']), None)
    if before is None or after is None:
        return None, 'no observation of %s with a readable %s %s it' % (vol, rec, 'before' if before is None else 'after')
    io, others = [], []
    for i2, c2 in ops_:
        if not (before['seq'] < i2['seq'] < after['seq']) or i2 is inv:
            continue
        k2 = PRODUCT.launch_key(i2)
        if i2['verb'] in ('read', 'write') and i2.get('volume') == vol and c2 is not None and c2['outcome'] == 'ok':
            io.append(i2['seq'])
        # A competing holder launch of the volume explains a change unless it
        # is proven effect-free: one answered ok, unknown or never may have
        # claimed the record before timing out; only a refused one did not.
        if (k2 is not None and k2[0] == vol and k2[1] == PRODUCT.UPGRADE_HOLDER and not (c2 is not None and c2['outcome'] == 'refused')) \
                or (i2['verb'] in tuple(PRODUCT.UPGRADE_COMMIT_VERBS) + ('write',) and i2.get('volume') == vol):
            others.append(i2['seq'])
    ga, gb = gen_of(before), gen_of(after)
    span = 'observations seq %d and %d' % (before['seq'], after['seq'])
    if ga == gb and not io:
        return 'none', '%s gen %d unchanged and no I/O served (%s)' % (rec, ga, span)
    if others:
        return None, 'seq %s could explain the change between %s' % (', '.join(map(str, others)), span)
    if ga != gb:
        return 'changed', '%s gen %d -> %d (%s)' % (rec, ga, gb, span)
    return 'changed', 'I/O served at seq %s (%s)' % (', '.join(map(str, io)), span)


def resolve_unknown(recs, ops_, inv, comp, points, earlier, window_end=None, trace=None):
    """Resolve one unknown operation for C0, C5 and C6. A lifecycle verb (NEEDS_SETTLED) by
    its settled record; a write by reading its block; a verb the product
    places by status (PLACED_BY_OBSERVATION) by the observation after it
    (the one right after it for an attempt a later attempt replaced; else
    the first after the next healthy point, or after it at the end) against
    the one before it where the verb needs one, through the product
    reader's place_by_status (for a snapshot, the checks.json placement row
    it reads). Returns (name, state, findings, notes, resolved, placement): state is
    'resolved' (it took effect or it did not, or it settled), 'third',
    'unresolved', 'unsettled' or 'unruled' (no rule for its verb); resolved
    the count of resolutions (0 or 1). Placement is the observed effect
    or None when there is only a settlement or no placement. A holder start (attach, restart)
    whose completion records the launcher's exit status is resolved first
    when its bracketing observations show nothing changed (start_effect):
    it did not take effect; the exit record alone is no such evidence.
    window_end (window_resolution only): the seq of a declared fault
    window's end; the operation is then placed by the first observation (or
    read) after it instead of the next healthy point. trace (a dict, or
    None): filled with the observation that placed it, its baseline and the
    placement (obs, base, how) when an observation placed it took effect or
    did not, so window_resolution can check that placement whichever path
    made it."""
    name = 'seq %d %s %s' % (inv['seq'], inv['verb'], inv.get('volume', ''))
    replaced = inv['seq'] in earlier
    if replaced:
        name += ' (attempt %s, replaced by a later attempt)' % (inv.get('args') or {}).get('attempt')
    notes = []
    settled_ok = False
    placed_by = None   # (observation, baseline) of a placement by status
    # A holder start whose completion records the launcher's exit status
    # (the process's own exit record, typed) and whose bracketing
    # observations show nothing changed (start_effect): it did not take
    # effect. The exit record alone is no such evidence: otherwise judged
    # by its verb's rule below.
    key = PRODUCT.launch_key(inv)
    st = ((comp or {}).get('result') or {}).get('exit_status')
    if comp is not None and key is not None and key[1] == PRODUCT.UPGRADE_HOLDER and isinstance(st, int) and not isinstance(st, bool):
        effect, why = start_effect(recs, ops_, inv, comp)
        if effect == 'none':
            notes.append('%s placed: did not take effect: its process exited (exit status %d) and %s' % (name, st, why))
            return name, 'resolved', [], notes, 1, 'did not'
    # An answer the product's description declares not sent (an outcomes row
    # with placement not_sent, narrowed by its phrase): it did not take effect,
    # with no observation needed.
    unsent = getattr(PRODUCT, 'not_sent_by_description', lambda i, c: None)(inv, comp)
    if unsent:
        notes.append('%s placed did not: %s' % (name, unsent))
        return name, 'resolved', [], notes, 1, 'did not'
    if inv['verb'] in PRODUCT.NEEDS_SETTLED:
        # An unknown lifecycle operation is resolved by the settled record;
        # a verb with its own placement rule is still checked by it below
        # for a third state.
        how, why = _settle(recs, ops_, inv, comp)
        if how == 'fail':
            return name, 'unsettled', ['unsettled: %s: %s' % (name, why)], notes, 0, None
        if how == 'resolved':
            settled_ok = True
            if inv['verb'] not in PLACED_BY_OBSERVATION:
                return name, 'resolved', [], notes, 1, None
        else:
            notes.append('not settled: %s: %s; placed by its own rule' % (name, why))
    if inv['verb'] not in PLACED_BY_OBSERVATION:
        return name, 'unruled', [], notes, 0, None
    done = inv['seq'] if comp is None else comp['seq']
    unseen = False   # no observation (or read) placed it: the history lacks what places it
    if inv['verb'] in getattr(PRODUCT, 'PLACED_RIGHT_AFTER', ()):
        how, why, at = _place_by_next(recs, inv, done)
        # A cut not placed (in flight at the end, no observation, another
        # operation between, a holder that may commit beside it) is a gap of
        # the history (coverage); a third state stays a violation.
        unseen = how is None
    else:
        # A typed answer the product's description places by the first
        # observation after it (placed_by_first_observation: it cannot take
        # effect later): that observation, healthy point or not.
        first = window_end is None and not replaced and getattr(PRODUCT, 'placed_by_first_observation', lambda i, c: False)(inv, comp)
        due = None if (replaced or first or window_end is not None) else next((p for p in points if p > done), None)   # a replaced attempt: the observation right after it
        after = done if due is None else due
        at = ('its typed %s answer' % (comp.get('result') or {}).get('code') if first else 'its re-issue' if replaced else 'the end')             if due is None else 'healthy point seq %d' % due
        if window_end is not None:
            after, at = max(done, window_end), 'the end of its declared fault window, seq %d' % window_end
        if inv['verb'] == 'write':
            how, why = _place_write(recs, inv, done, after)
            unseen = how is None and why.startswith('no ok read of ')
        else:
            readable = getattr(PRODUCT, 'first_observation_readable', None) if first else None
            obs = _observation(recs, inv['volume'], after, readable)
            base = _baseline(recs, inv['volume'], inv['seq']) if inv['verb'] in PRODUCT.NEEDS_BASELINE else None
            if obs is None:
                how, why, unseen = None, 'no observation of %s after %s' % (inv['volume'], at), True
            elif inv['verb'] in PRODUCT.NEEDS_BASELINE and base is None:
                how, why = None, 'no clean observation of %s before it' % inv['volume']
            elif _volume_changed(recs, inv['volume'], done, obs['seq']) is not None:
                ch = _volume_changed(recs, inv['volume'], done, obs['seq'])
                how, why = None, 'seq %d %s changed %s before the observation seq %d' % (ch['seq'], ch['verb'], inv['volume'], obs['seq'])
            else:
                how, why = PRODUCT.place_by_status(inv, obs, base)
                placed_by = (obs, base)
                if window_end is not None and how is not None:
                    why = '%s (observation seq %d)' % (why, obs['seq'])
            if first:
                if how == 'took effect':
                    how, why = 'third', ('placed took effect after a typed %s answer, which the product description says cannot '
                                         'take effect later (outcomes.json first_observation row): %s'
                                         % ((comp.get('result') or {}).get('code'), why))
                again = next(((i, c) for i, c in ops_ if i['seq'] > done and i['verb'] == inv['verb'] and i.get('volume') == inv.get('volume')
                              and (i.get('args') or {}).get('name') == (inv.get('args') or {}).get('name')), None)
                if again is not None:
                    ai, ac = again
                    code = ((ac or {}).get('result') or {}).get('code')
                    notes.append('%s: its re-issue seq %d answered %s%s (noted; it decides nothing)'
                                 % (name, ai['seq'], (ac or {}).get('outcome', 'nothing'), ' ' + code if code else ''))
    if how is None:
        if settled_ok:   # the settled record already resolved it
            return name, 'resolved', [], notes, 1, None
        return name, 'unresolved', [Finding('unknown not resolved: %s (due at %s): %s' % (name, at, why),
                                            'unknown_unobserved' if unseen else 'unknown_unplaced')], notes, 0, None
    if how == 'third':
        return name, 'third', ['unknown in a third state: %s (due at %s): %s' % (name, at, why)], notes, (1 if settled_ok else 0), None
    if not settled_ok and (inv['verb'] in PRODUCT.NOTED or window_end is not None):
        notes.append('%s placed %s: %s' % (name, how, why))   # names which rule judged it
    if trace is not None and placed_by is not None and how in ('took effect', 'did not'):
        trace.update(obs=placed_by[0], base=placed_by[1], how=how)
    return name, 'resolved', [], notes, 1, how


def window_resolution(recs, ops_, inv, comp, points, earlier, state, notes, trace):
    """THE fault-window rule of every checker that judges unknowns (C0, C6).

    INVARIANT: every path that resolves or places an unknown answer invoked
    inside a declared fault window -- the ordinary placement (the next
    healthy point, or any rule of resolve_unknown) or the window fallback --
    applies the same checks: the window closed by a restore invoked after
    the apply's proof (declared_windows), the scope covers the volume, and
    the observation that placed it and every later one up to a re-issue,
    delete or reset agree with the placement and list it at most once
    (_contradicted_later). Each checker hands this helper EVERY unknown with
    its ordinary resolution (state, notes, and the trace resolve_unknown
    filled); the guard and per-path tests in test_c0_fault_window.py
    (EveryPathOneRule) hold it.

    None when the operation was not invoked inside a declared window
    (declared_windows, declared_window), or when its ordinary resolution is
    neither resolved nor unresolved (a third state, unsettled, unruled or
    not placed stands as it is). Else (resolved, where, lines): an
    ordinarily unresolved one is placed by the first observation (or read)
    of its volume after the window's end, through resolve_unknown's own
    rules (nothing changing the volume between); then, whichever path
    placed it by an observation, the checks above. lines are the
    placement's notes when resolved, otherwise why not. A per_volume window
    whose apply names no volumes covers nothing: not resolved, said so."""
    w = declared_window(inv, declared_windows(ops_))
    if w is None or state not in ('resolved', 'unresolved'):
        return None
    where = 'the declared fault window %s (seq %d to %s)' % (w['key'], w['proof_seq'], w['end_seq'] if w['end_seq'] is not None else 'never closed')
    if w['scope'] == 'per_volume' and not w['volumes']:
        return False, where, ['its fault targets a per-volume process and its apply names no volumes (args.%s): it covers nothing' % w['arg']]
    if w['end_seq'] is None:
        return False, where, ['the window never closed: no fault_restore of its key invoked after the apply\'s proof completed ok']
    placed, lines = trace, [str(x) for x in notes]
    if state == 'unresolved':
        placed = {}
        name, wstate, findings, wnotes, _, _ = resolve_unknown(recs, ops_, inv, comp, points, earlier, window_end=w['end_seq'], trace=placed)
        if wstate != 'resolved':
            return False, where, [str(x) for x in findings] or ['state %s' % wstate]
        lines = [str(x) for x in wnotes]
    elif placed.get('obs') is not None and not lines:
        lines = ['seq %d %s %s placed %s by the ordinary placement (observation seq %d)'
                 % (inv['seq'], inv['verb'], inv.get('volume', ''), placed['how'], placed['obs']['seq'])]
    if placed.get('obs') is not None:
        bad = _contradicted_later(recs, ops_, inv, placed['obs'], placed['base'], placed['how'])
        if bad:
            return False, where, ['placed %s by observation seq %d; then %s' % (placed['how'], placed['obs']['seq'], bad)]
    return True, where, lines


# The verbs after which a volume's later observations no longer speak of an
# earlier operation on it (the volume itself removed, replaced or made anew).
RESETTING_VERBS = ('delete', 'restore', 'create')


def _contradicted_later(recs, ops_, inv, obs, base, how):
    """Why the placement `how` (took effect or did not) that observation
    `obs` made of an unknown operation does not stand, or '': `obs` or a
    later observation of its volume, before the next operation on the
    volume naming the same args.name (a re-issue, or one undoing it, such as
    its delete) or resetting the volume (RESETTING_VERBS), lists it twice
    (the product reader's placement_duplicates), or the same placement rule,
    against the same baseline, places it the other way: a "did not" that
    took effect (it appeared later) or a "took effect" that did not (it was
    lost later, with nothing in the history removing it)."""
    vol, nm = inv.get('volume'), (inv.get('args') or {}).get('name')
    twice = getattr(PRODUCT, 'placement_duplicates', lambda i, o: '')
    stop = next((i['seq'] for i, c in ops_ if i['seq'] > inv['seq'] and i.get('volume') == vol and not (c is not None and c['outcome'] == 'refused')
                 and ((nm is not None and (i.get('args') or {}).get('name') == nm) or i['verb'] in RESETTING_VERBS)), None)
    dup = twice(inv, obs)
    if dup:
        return 'it is listed twice: %s (observation seq %d)' % (dup, obs['seq'])
    for r in recs:
        if stop is not None and r['seq'] > stop:
            break
        if r['seq'] > obs['seq'] and r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume') == vol:
            dup = twice(inv, r)
            if dup:
                return 'it is listed twice: %s (observation seq %d)' % (dup, r['seq'])
            later, why = PRODUCT.place_by_status(inv, r, base)
            if how == 'did not' and later == 'took effect':
                return 'it appeared later: %s (observation seq %d)' % (why, r['seq'])
            if how == 'took effect' and later == 'did not':
                return 'it was lost later, with no delete of it or reset of the volume between: %s (observation seq %d)' % (why, r['seq'])
    return ''


@unknown_on_overlap
def c6(recs):
    """Bounds and "none stays unknown" (see the module docstring)."""
    f, notes, unruled, resolved = [], [], [], 0
    ops_ = operations(recs)
    healthy = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'healthy']
    # Every unknown attempt is placed, an earlier one a later attempt of its
    # request replaced too: the driver re-issues an unknown only after it
    # observed the subject and placed the attempt (did not take effect), so
    # that observation, right after it, places it here by the same rule.
    earlier = superseded(recs)
    unknowns = [(inv, comp) for inv, comp in ops_ if inv['verb'] not in RUNNER_VERBS and inv['verb'] != 'read'
                and (comp is None or comp['outcome'] == 'unknown')]
    if not unknowns and not healthy:
        return {'verdict': 'FAIL', 'findings': [Coverage('no unknown outcome and no healthy point in the history: C6 not exercised')]}
    # Latency, only against a stated bound and never under a fault.
    down = []   # (kill invoke seq, seq of the first healthy point after it or None)
    points = healthy_points(recs)
    for inv, comp in ops_:
        if inv['verb'] == 'kill':
            down.append((inv['seq'], next((p for p in points if p > inv['seq']), None)))
    unbounded = set()
    for inv, comp in ops_:
        if inv['verb'] in RUNNER_VERBS or comp is None or comp['outcome'] == 'unknown':
            continue
        if inv['verb'] not in BOUNDS:
            unbounded.add(inv['verb'])
            continue
        if any(k < comp['seq'] and (p is None or p > inv['seq']) for k, p in down):
            notes.append('latency not judged: seq %d %s ran while a process was down (no per-fault bound)' % (inv['seq'], inv['verb']))
            continue
        secs, where = BOUNDS[inv['verb']]
        took = (comp['mono_ns'] - inv['mono_ns']) / 1e9
        if took > secs:
            f.append('seq %d %s %s took %.3f s, above the %g s bound (%s)' % (inv['seq'], inv['verb'], inv.get('volume', ''), took, secs, where))
    if unbounded:
        notes.append('no stated bound: %s (latency not judged)' % ', '.join(sorted(unbounded)))
    # Health: every kill is followed by a healthy point; the run ends healthy.
    for k, p in down:
        if p is None:
            # A restart of the killed process whose healthy wait then ran out
            # (a healthy record after it, none healthy) is the product not
            # coming back; a history that ends before the restart or before
            # a healthy record after it lacks the evidence.
            proc = next((i.get('args') or {}).get('process') for i, _ in ops_ if i['seq'] == k)
            # A restart answered other than ok is the product asked to come
            # back and not coming back, healthy record or not.
            rs, rc = next(((i['seq'], c) for i, c in ops_ if i['verb'] == 'restart' and i['seq'] > k and (i.get('args') or {}).get('process') == proc), (None, None))
            waited = rs is not None and any(r['seq'] > rs for r in healthy)
            failed = rs is not None and (rc is None or rc['outcome'] != 'ok')
            f.append(Finding('kill seq %d: no healthy point after it (never shown healthy again)' % k,
                             'kill_restart_failed' if failed else 'kill_restart_unhealthy' if waited else 'kill_unrecovered_in_history'))
    if healthy and (healthy[-1].get('result') or {}).get('healthy') is not True:
        res = healthy[-1].get('result') or {}
        f.append('the run ended unhealthy: last healthy record seq %d: down %s, not serving %s' % (healthy[-1]['seq'], res.get('down'), res.get('not_serving')))
    sf, sn = after_store_fault(recs)
    f += sf
    notes += sn
    f_rec, n_rec, timed = recovery_findings(recs, ops_, healthy)
    f += f_rec
    notes += n_rec
    unit_undecided = []
    f_unit, n_unit, t_unit = unit_restart_findings(recs, healthy, unit_undecided)
    f += f_unit
    notes += n_unit
    timed += t_unit
    # A volume in neither consistent state, as the healthy record shows it.
    for r in healthy:
        for vol, why in PRODUCT.third_state(r):
            f.append('third state: %s at healthy seq %d: %s' % (vol, r['seq'], why))
    # None stays unknown.
    for inv, comp in unknowns:
        trace = {}
        name, state, ff, nn, r, _ = resolve_unknown(recs, ops_, inv, comp, points, earlier, trace=trace)
        # Invoked inside a declared fault window: whichever path placed it,
        # the one rule C0 applies too (window_resolution).
        win = window_resolution(recs, ops_, inv, comp, points, earlier, state, nn, trace)
        if win is not None:
            resolved_, where, lines = win
            if resolved_:
                ff, r, state = [], 1, 'resolved'
                nn = ['unknown inside %s, resolved: %s' % (where, '; '.join(lines) or name)]
            else:
                ff, r, state = ['unknown not resolved inside %s: %s: %s' % (where, name, '; '.join(lines))], 0, 'unresolved'
        f += ff
        notes += nn
        resolved += r
        if state == 'unruled':
            unruled.append(name)
    # Always reported, in this exact form, so a night can require n > 0 in
    # at least one run; a single run with n = 0 and its healthy points PASSes.
    count = 'unknowns resolved: %d' % resolved
    judged = resolved + timed   # judged: unknowns resolved plus recoveries timed
    if f:
        return {'verdict': 'FAIL', 'judged': judged, 'findings': f + notes_of(notes + [count])}
    if unruled or unit_undecided:
        first = ['no resolution rule for an unknown: %s' % ', '.join(unruled)] if unruled else []
        return {'verdict': 'UNKNOWN', 'judged': judged, 'findings': first + unit_undecided + [x for x in notes if x not in unit_undecided] + [count]}
    if not judged:
        # Healthy points alone, with no unknown to resolve and no recovery
        # to time: nothing was judged, so no PASS.
        return {'verdict': 'FAIL', 'judged': 0, 'findings': [Coverage('no unknown resolved and no recovery timed: C6 not exercised')] + notes_of(notes + [count])}
    return {'verdict': 'PASS', 'judged': judged, 'findings': notes + [count]}


def master_windows(recs):
    """(kill invoke, kill completion, restart invoke, restart completion or
    None) of each master outage: an ok kill of the master and the next ok
    restart of it after that kill's completion."""
    out = []
    ops_ = operations(recs)
    for i, (inv, comp) in enumerate(ops_):
        if inv['verb'] != 'kill' or PRODUCT.process_of(inv) != MASTER or comp is None or comp['outcome'] != 'ok':
            continue
        nxt = next(((i2, c2) for i2, c2 in ops_[i + 1:] if i2['verb'] == 'restart' and PRODUCT.process_of(i2) == MASTER
                    and i2['seq'] > comp['seq'] and c2 is not None and c2['outcome'] == 'ok'), None)
        out.append((inv, comp) + (nxt if nxt else (None, None)))
    return out


def mo(recs):
    """A short master outage interrupts nothing: inside the window from an ok
    kill of the master's completion to its ok restart's completion, when the
    window is at most MASTER_OUTAGE seconds on the history's clock, (a) every
    write invoked in it is answered ok, (b) every single-look healthy record
    in it (result.look == "single") shows no volume intended to be held not
    serving (product intended_states; a volume with no lifecycle record
    counts as held), (c) every
    holder identity such a look shows equals the volume's last identity
    recorded before the kill. A window with no write or no look is UNKNOWN; a
    longer window, or a kill never restarted, is not judged and listed. FAIL
    (not exercised) when the history holds no ok kill of the master."""
    if MASTER is None or MASTER_OUTAGE is None:
        return {'verdict': 'UNKNOWN', 'findings': ['the product description states no master or no short-outage bound: MO does not judge']}
    windows = master_windows(recs)
    if not windows:
        return {'verdict': 'FAIL', 'findings': [Coverage('no ok kill of %s in the history: MO not exercised' % MASTER)]}
    limit, cite = MASTER_OUTAGE
    ops_ = operations(recs)
    healthy = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'healthy']
    f, notes, unexercised, judged = [], [], [], 0
    for kinv, kcomp, rinv, rcomp in windows:
        name = 'outage kill seq %d' % kinv['seq']
        if rcomp is None:
            notes.append('not judged: %s: no ok restart of %s after it' % (name, MASTER))
            continue
        secs = (rcomp['mono_ns'] - kcomp['mono_ns']) / 1e9
        if secs > limit:
            notes.append('not judged: %s: %.3f s to the restart, above the %g s short outage (%s)' % (name, secs, limit, cite))
            continue
        lo, hi = kcomp['seq'], rcomp['seq']
        name = '%s (%.3f s)' % (name, secs)
        writes = [(i2, c2) for i2, c2 in ops_ if i2['verb'] == 'write' and lo < i2['seq'] < hi]
        looks = [r for r in healthy if lo < r['seq'] < hi and (r.get('result') or {}).get('look') == 'single']
        for i2, c2 in writes:
            if c2 is None or c2['outcome'] != 'ok':
                f.append('%s: write seq %d %s lba %s answered %s inside the window' % (
                    name, i2['seq'], i2.get('volume'), (i2.get('args') or {}).get('lba'), 'nothing' if c2 is None else c2['outcome']))
        before = {}
        for r in healthy:
            if r['seq'] >= kinv['seq']:
                break
            before.update(PRODUCT.holder_identity(r))
        for r in looks:
            ns = PRODUCT.not_serving(r)
            if ns is None:
                f.append('%s: look seq %d does not say which volumes serve' % (name, r['seq']))
            elif ns:
                # Only a volume intended to be held must serve: one stopped,
                # moved away or deleted is not held, and one unsettled is
                # placed by C6, not here.
                intent = PRODUCT.intended_states(recs, r['seq'])
                must = [v for v in ns if intent.get(v, 'held') == 'held']
                rest = [v for v in ns if v not in must]
                if must:
                    f.append('%s: look seq %d shows not serving: %s' % (name, r['seq'], ', '.join(must)))
                if rest:
                    notes.append('%s: look seq %d: not serving, not intended to be held: %s' % (
                        name, r['seq'], ', '.join('%s (%s)' % (v, intent[v]) for v in rest)))
            for vol, ident in sorted(PRODUCT.holder_identity(r).items()):
                if vol not in before:
                    notes.append('%s: look seq %d: no identity of the holder of %s recorded before the kill' % (name, r['seq'], vol))
                elif ident != before[vol]:
                    f.append('%s: look seq %d: holder of %s is %r, was %r before the kill' % (name, r['seq'], vol, ident, before[vol]))
        if not writes or not looks:
            unexercised.append(Coverage('short master outage not exercised in window: %s (%d write(s), %d look(s))' % (name, len(writes), len(looks))))
            continue
        judged += 1
        unwritten = sorted(set(before) - {i2.get('volume') for i2, _ in writes})
        if unwritten:
            notes.append('%s: no write in the window on %s' % (name, ', '.join(unwritten)))
    count = 'short master outages judged: %d' % judged
    if f:
        return {'verdict': 'FAIL', 'judged': judged, 'findings': f + unexercised + notes_of(notes + [count])}
    if unexercised or not judged:
        return {'verdict': 'UNKNOWN', 'judged': judged, 'findings': unexercised + notes + [count]}
    return {'verdict': 'PASS', 'judged': judged, 'findings': notes + [count]}   # judged: outages judged


def tm(recs):
    """The start_after rows (see TM above)."""
    rows = CHECKS.get('start_after') or []
    inv = {r['seq']: r for r in recs if r['kind'] == 'invoke'}
    f, judged, report = [], 0, []
    for row in rows:
        n = 0
        for i, r in enumerate(recs):
            if r['kind'] != 'complete' or r.get('outcome') != 'ok' or inv.get(r['of'], {}).get('verb') != row['after']:
                continue
            vol = r.get('volume')
            nxt = next((x for x in recs[i + 1:] if x['kind'] == 'invoke' and x.get('verb') == row['then'] and x.get('volume') == vol), None)
            if nxt is None:
                continue
            gap = (nxt['mono_ns'] - r['mono_ns']) / 1e9
            n += 1
            if row['within_seconds'] < gap < row['else_not_before_seconds']:
                f.append('%s: %s %s completed at seq %d, then %s invoked at seq %d, %.1f s later: within %d s or after %d s (%s)'
                         % (row['name'], row['after'], vol, r['seq'], row['then'], nxt['seq'], gap, row['within_seconds'], row['else_not_before_seconds'], row['cite']))
        judged += n
        report.append(Note('%s: %d judged' % (row['name'], n)))
    if not judged:
        return {'verdict': 'FAIL', 'judged': 0, 'findings': [Coverage('no start after a timed step in the history: TM not exercised')] + report}
    return {'verdict': 'FAIL' if f else 'PASS', 'judged': judged, 'findings': f + report}


def vf(recs):
    """Every recorded store verify is clean (see VF above)."""
    verbs = getattr(PRODUCT, 'VERIFY_VERBS', ())
    f, unknown, judged = [], [], 0
    for r in recs:
        if r['kind'] != 'observe' or r.get('verb') not in verbs:
            continue
        state, why = PRODUCT.verify_result(r)
        name = 'seq %d %s %s' % (r['seq'], r['verb'], r.get('volume', ''))
        if state == 'unknown':
            unknown.append(Coverage('%s: not judged: %s' % (name, why), 'unknown_unobserved'))
            continue
        judged += 1
        if state == 'findings':
            f.append('%s: %s' % (name, why))
    if not judged and not unknown:
        return {'verdict': 'FAIL', 'judged': 0, 'findings': [Coverage('no store verify in the history: VF not exercised')]}
    report = [Note('store verifies judged: %d' % judged)]
    if f:
        return {'verdict': 'FAIL', 'judged': judged, 'findings': f + unknown + report}
    if unknown:
        return {'verdict': 'UNKNOWN', 'judged': judged, 'findings': unknown + report}
    return {'verdict': 'PASS', 'judged': judged, 'findings': report}


def bl(recs):
    """BL, the backlog the old build leaves and the first new-build cleaning
    (the T5 C1 cell). Before the first record of the product's
    UPGRADE_MARKS (the first binary swap), the last observation of each
    volume, counted by the product reader's backlog (objects by kind, and
    the unreachable ones HEAD names no longer): FAIL when no volume holds an
    unreachable object there (the cleaning would pass with nothing to
    remove). Then, for each volume that held a backlog, after the swap: the
    maintenance observation (product MAINTENANCE_VERBS) of the first
    new-build pass (count 1) must show roots and segments removed (> 0);
    then a later completed pass that removed nothing with no error, and the
    volume's next observation: its unreachable count must be ZERO (the rc.1
    bar), a FAIL naming the counts otherwise. No such pass or observation: FAIL,
    not judged (the holder status lacks the maintenance loop, or the run
    did not wait for a pass)."""
    marks = getattr(PRODUCT, 'UPGRADE_MARKS', ())
    if not marks or not hasattr(PRODUCT, 'backlog'):
        return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['the product names no upgrade mark or backlog reader: BL not judged']}
    upgrade = next((r['seq'] for r in recs if r['kind'] == 'observe' and r.get('verb') in marks), None)
    if upgrade is None:
        return {'verdict': 'FAIL', 'judged': 0, 'findings': [Coverage('no upgrade in the history (%s): BL not exercised' % ', '.join(marks))]}
    last = {}
    for r in recs:
        if r['seq'] >= upgrade:
            break
        if r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume'):
            last[r['volume']] = r
    f, report, before = [], [], {}
    for vol in sorted(last):
        counts, why = PRODUCT.backlog(last[vol])
        if counts is None:
            report.append(Note('%s: not counted (observation seq %d): %s' % (vol, last[vol]['seq'], why)))
            continue
        report.append(Note('%s before the upgrade (observation seq %d): %s' % (vol, last[vol]['seq'], why)))
        if counts.get('unreachable', 0) > 0:
            before[vol] = counts['unreachable']
    if not before:
        f.append(Coverage('no volume holds an unreachable object before the upgrade (seq %d): the first new-build cleaning has nothing to remove' % upgrade))
        return {'verdict': 'FAIL', 'judged': 0, 'findings': f + report}
    mverbs = getattr(PRODUCT, 'MAINTENANCE_VERBS', ())
    judged = 0
    for vol in sorted(before):
        mrecs = [r for r in recs if r['seq'] > upgrade and r['kind'] == 'observe' and r.get('verb') in mverbs and r.get('volume') == vol]
        first = next((r for r in mrecs if PRODUCT.maintenance_count(r) == 1), None)
        if first is None:
            f.append(Coverage('%s: the cleaning not judged: no maintenance observation of the first new-build pass (a completed pass count of 1) after the'
                              ' upgrade (seq %d): the holder status lacks its maintenance loop, or the run did not wait for that pass' % (vol, upgrade)))
            continue
        meta = PRODUCT.maintenance_removed_meta(first)
        clean = next(((r, why) for r in mrecs if r['seq'] > first['seq'] for state, why in [PRODUCT.maintenance_pass(r)] if state == 'clean'), None)
        if clean is None:
            f.append(Coverage('%s: the cleaning not judged: no later completed pass that removed nothing after the first (seq %d)' % (vol, first['seq'])))
            continue
        after = next((r for r in recs if r['seq'] > clean[0]['seq'] and r['kind'] == 'observe' and r.get('verb') == 'observe'
                      and r.get('volume') == vol), None)
        counts, why = PRODUCT.backlog(after) if after else (None, 'no observation after it')
        if counts is None:
            f.append(Coverage('%s: the cleaning not judged: after the clean pass (seq %d): %s' % (vol, clean[0]['seq'], why)))
            continue
        judged += 1
        report.append(Note('%s: first pass (seq %d) removed %s roots and segments; %s (seq %d); after it (observation seq %d): %s' % (
            vol, first['seq'], meta, clean[1], clean[0]['seq'], after['seq'], why)))
        if not meta or meta <= 0:
            f.append('%s: the first new-build pass (seq %d) removed no root or segment of the backlog (%d unreachable before the upgrade)'
                     % (vol, first['seq'], before[vol]))
        if counts['unreachable'] != 0:
            f.append('%s: the backlog is not cleaned to zero: %d unreachable before the upgrade, %d after a completed pass that removed'
                     ' nothing (seq %d, observation seq %d)' % (vol, before[vol], counts['unreachable'], clean[0]['seq'], after['seq']))
    return {'verdict': 'FAIL' if f else 'PASS', 'judged': judged, 'findings': f + report}


def aw(recs):
    """AW, a required wait answered: every await record (observe verb
    await) that states what it requires (expect: a later number; hold: a
    field that keeps its first value) answered ok. An await that timed out,
    could not read its field, saw the number move earlier, or saw the held
    field change FAILS, naming its record. FAIL (not exercised) when the
    history holds no such await."""
    awaits = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'await'
              and ((r.get('result') or {}).get('expect') or (r.get('result') or {}).get('hold'))]
    if not awaits:
        return {'verdict': 'FAIL', 'judged': 0, 'findings': [Coverage('no await that requires a value: AW not exercised')]}
    f = []
    for r in awaits:
        res = r.get('result') or {}
        if res.get('outcome') != 'ok':
            text = 'seq %d await %s %s (expect %s, hold %s): %s: %s' % (
                r['seq'], r.get('volume', ''), res.get('field'), res.get('expect') or '-', res.get('hold') or '-',
                res.get('outcome'), res.get('why', ''))
            # A field never read is a gap of the history; a timeout, an
            # earlier number or another holder is the product's answer.
            f.append(Coverage(text, 'unknown_unobserved') if 'could not be read' in str(res.get('why', '')) else text)
    report = [Note('required awaits judged: %d' % len(awaits))]
    return {'verdict': 'FAIL' if f else 'PASS', 'judged': len(awaits), 'findings': f + report}


def nb(recs):
    """NB, every intended process started the NEW build: for each binary the
    run renamed in (the product's INSTALL_VERB records: its name and the
    build's product.sha), every process key that binary starts (the
    product's launch_key: the blockmaster, each volume's holder) and that
    the history launched at all must have its last ok launch, before any
    later rename of that binary to another build, AFTER the rename and
    naming that build (the launch's recorded build). FAIL naming each that
    still runs another build; FAIL (not exercised) with no rename."""
    iverb = getattr(PRODUCT, 'INSTALL_VERB', None)
    if not iverb or not hasattr(PRODUCT, 'launch_key'):
        return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['the product names no install record or launch key: NB not judged']}
    first, end = {}, {}
    for r in recs:
        if r['kind'] != 'observe' or r.get('verb') != iverb:
            continue
        res = r.get('result') or {}
        name, sha = res.get('name'), res.get('product_sha')
        if name not in first:
            first[name] = (r['seq'], sha)
        elif sha != first[name][1] and name not in end:
            end[name] = r['seq']
    if not first:
        return {'verdict': 'FAIL', 'judged': 0, 'findings': [Coverage('no binary renamed in: NB not exercised')]}
    last = {}
    for inv, comp in operations(recs):
        key = PRODUCT.launch_key(inv)
        if key is None or key[1] not in first or comp is None or comp['outcome'] != 'ok':
            continue
        if inv['seq'] < end.get(key[1], float('inf')):
            last[key] = (inv, comp)
    if not last:
        return {'verdict': 'FAIL', 'judged': 0, 'findings': [Coverage('no process a renamed-in binary starts was launched: NB not exercised')]}
    f, judged = [], 0
    for (proc, binary), (inv, comp) in sorted(last.items()):
        seq, sha = first[binary]
        build = (comp.get('result') or {}).get('build')
        judged += 1
        if inv['seq'] < seq:
            f.append('%s: its last launch (seq %d) is before %s was renamed in (seq %d): still the old build %s' % (proc, inv['seq'], binary, seq, build))
        elif build != sha:
            f.append('%s: its last launch (seq %d) runs build %s, not the new %s (renamed in at seq %d)' % (proc, inv['seq'], build, sha, seq))
    report = [Note('processes judged on the new build: %d (%s)' % (judged, ', '.join('%s %s' % (b, first[b][1]) for b in sorted(first))))]
    return {'verdict': 'FAIL' if f else 'PASS', 'judged': judged, 'findings': f + report}


def _one_clock(recs, name):
    """None when every record is stamped on the runner's clock, else the
    UNKNOWN verdict refusing the history as input. FM's and NH's fences
    (the cut proven + the serving bound) compare the cut's mono_ns with each
    read's and write's: they hold only on one clock. The history guarantees
    it by its writer: one runner process stamps every record's mono_ns (its
    monotonic clock since the file opened, under one lock), and a record
    names no clock of its own. A record carrying a clock field names a
    second clock (another host's, another process's): refused as input."""
    other = [r['seq'] for r in recs if 'clock' in r]
    if not other:
        return None
    return {'verdict': 'UNKNOWN', 'judged': 0,
            'findings': ['records %s stamped on a second clock (%r, not the runner\'s): refused as input, %s does not judge'
                         % (', '.join('seq %d' % q for q in other[:5]), recs[other[0] - 1]['clock'], name)]}


def _write_lsn(c, nc):
    """(before, after] of a write's LSN from its completion (net_cut
    write_lsn_before and write_lsn_after, or a plain write_lsn as before =
    after); None when not recorded."""
    res = c.get('result') or {}
    isint = lambda v: isinstance(v, int) and not isinstance(v, bool)
    b, a = res.get(nc['write_lsn_before']), res.get(nc['write_lsn_after'])
    if isint(b) and isint(a) and b <= a:
        return (b, a)
    one = res.get(nc['write_lsn'])
    return (one, one) if isint(one) else None


def forced_move_losses(recs):
    """The loss each ADMITTED forced move (net_cut.move_verb, not a dry run,
    answered ok) declares, as the product states it (the architect's ruling
    on C1 and DUR after a forced move). Its candidates are the old host's
    (net_cut.host_field equal to net_cut.host0; a write that names no host
    is not attributed: unattributed, UNKNOWN, named; another host's write is
    no candidate) acknowledged writes to the moved volume completed before the move's
    invocation (and after the same volume's previous admitted move: an
    earlier write was that move's to declare) whose LSN interval lies wholly
    above the move's kept LSN or straddles it (FM counts them as the move's
    loss). The range is read only
    from the move's typed answer (net_cut.lost_typed true; net_cut.typed_why),
    never from its readout text: a move with no typed range leaves every
    candidate unplaced, named. A candidate is
    declared lost when the move proved its lost range (net_cut.lost_proven)
    and its acknowledgment lies before the range's end (net_cut.lost_until),
    a time on the MASTER's clock; the acknowledgment is the runner's (its
    wall clock: an observation's from_wall_ns - from_mono_ns). The two are
    related only by the run header (net_cut.header_verb): with
    net_cut.same_host_field true (one host, one clock) they are compared
    directly; false, the header's measured offset (net_cut.offset_field,
    the master's clock minus the runner's) and its uncertainty e
    (net_cut.offset_err_field) place the write: completed more than e before
    the end, declared; invoked more than e after it, late (not declared: the
    stale-write findings judge it); between, unplaced. Two hosts with no
    offset, or no same-host field at all, leave every candidate unplaced:
    never a direct comparison. Unplaced too: the range unproven, its start
    (net_cut.lost_after) not recorded on a proven range or not the move's
    kept LSN, its end not recorded, no wall reading.
    [{volume, move, done (the move's completion seq), kept, cands, declared,
    late, unplaced, why, unattributed}], each candidate (invocation,
    completion, (before, after))."""
    nc = NET_CUT
    if not nc:
        return []
    ops_ = operations(recs)
    offs = [r['from_wall_ns'] - r['from_mono_ns'] for r in recs if r['kind'] == 'observe'
            and isinstance(r.get('from_wall_ns'), int) and isinstance(r.get('from_mono_ns'), int)]
    off = max(offs) if offs else None
    hdr = next(((r.get('result') or {}) for r in recs if r['kind'] == 'observe' and r.get('verb') == nc['header_verb']), {})
    same = hdr.get(nc['same_host_field'])
    isint = lambda v: isinstance(v, int) and not isinstance(v, bool)
    moff, merr = hdr.get(nc['offset_field']), hdr.get(nc['offset_err_field'])
    clock_why = None
    if not isinstance(same, bool):
        clock_why = 'the run header records no %s: the master\'s clock is not related to the runner\'s' % nc['same_host_field']
    elif not same and not (isint(moff) and isint(merr) and merr >= 0):
        clock_why = 'the master runs on another host and the run header records no measured offset (%s, %s)' % (nc['offset_field'], nc['offset_err_field'])
    elif same:
        moff, merr = 0, 0
    out, prev = [], {}   # prev: volume -> the completion seq of its previous admitted move
    for mi, mc in ops_:
        if mi['verb'] != nc['move_verb'] or (mi.get('args') or {}).get(nc['dry_run_arg']) is True or mc is None or mc['outcome'] != 'ok':
            continue
        res = mc.get('result') or {}
        kept, vol = res.get(nc['kept_lsn']), mi.get('volume')
        after, prev[vol] = prev.get(vol, 0), mc['seq']
        cands, unattributed = [], []
        for i, c in ops_:
            if i['verb'] == 'write' and i.get('volume') == vol and c is not None and c['outcome'] == 'ok' and after < c['seq'] < mi['seq']:
                host = _fm_host(i, nc)
                if host not in (nc['host0'], None):
                    continue   # another host's write: not the old holder's, judged as any write
                lsn = _write_lsn(c, nc)
                if lsn is not None and isinstance(kept, int) and lsn[1] > kept:
                    # Only the old host's own write qualifies; a write that
                    # names no host is not attributed (UNKNOWN, named).
                    (cands if host == nc['host0'] else unattributed).append((i, c, lsn))
        until, start = res.get(nc['lost_until']), res.get(nc['lost_after'])
        why = None
        # The range only from the move's TYPED answer (net_cut.lost_typed),
        # never from its readout text (the architect's ruling).
        if res.get(nc['lost_typed']) is not True:
            why = 'move seq %d: the lost range is not typed: --json lacks it at this product, or the pin predates #768' % mi['seq']
        elif res.get(nc['lost_proven']) is not True:
            why = 'move seq %d did not prove its lost range (%s)' % (mi['seq'], nc['lost_proven'])
        elif not isint(start):
            why = 'move seq %d recorded no start of its proven lost range (%s)' % (mi['seq'], nc['lost_after'])
        elif start != kept:
            why = 'move seq %d: its lost range starts above LSN %s (%s), not its kept LSN %s (%s): the range and the image disagree' % (
                mi['seq'], start, nc['lost_after'], kept, nc['kept_lsn'])
        elif not isinstance(until, int) or isinstance(until, bool):
            why = 'move seq %d recorded no end of its lost range (%s)' % (mi['seq'], nc['lost_until'])
        elif off is None:
            why = 'no observation relates the history\'s clock to wall time (from_wall_ns)'
        elif clock_why is not None:
            why = clock_why
        declared, late, unplaced = [], [], []
        for x in cands:
            if why is not None:
                unplaced.append(x)
                continue
            # On the master's clock: the write was acknowledged between its
            # invocation and its completion.
            lo, hi = x[0]['mono_ns'] + off + moff, x[1]['mono_ns'] + off + moff
            if hi < until - merr:
                declared.append(x)
            elif lo > until + merr if merr else lo >= until:
                late.append(x)
            else:
                unplaced.append(x)
        if unplaced and why is None:
            why = ('acknowledged within the offset\'s uncertainty %d ns of the lost range\'s end' % merr) if merr else 'acknowledged across the lost range\'s end'
        out.append({'volume': vol, 'move': mi, 'done': mc['seq'], 'kept': kept, 'cands': cands, 'declared': declared, 'late': late, 'unplaced': unplaced, 'why': why,
                    'unattributed': unattributed})
    return out


def with_declared_loss(name, core):
    """C1 or DUR with the product's declared loss after an admitted forced
    move excluded (forced_move_losses). The loss is a transition at the
    move's completion, never before it: every write keeps its obligation
    until the move completes (a read before the move still owes it, and so
    does a durable or flushed prefix at a kill before the move). At the
    move's completion, each block of the moved volume whose latest writes
    are declared or unplaced candidates may also hold what it held before
    the first of them (they may or may not have survived on the new
    holder); a later write is judged as before. Each move applies its own
    loss at its own completion (core's `losses`). Each declared one is named
    "counted by FM as the forced move's loss" with the count beside FM's;
    unplaced ones, or counts that differ (a late write is not excluded),
    make the verdict UNKNOWN unless the checker FAILS on its own. Everything
    else is judged as before: a write at or below the kept LSN read back old
    is still a violation."""
    def judged(recs):
        losses = forced_move_losses(recs)
        if not losses:
            return core(recs)
        spec = [(L['done'], L['volume'], {c['seq'] for _, c, _ in L['declared'] + L['unplaced'] + L['unattributed']}) for L in losses]
        out = core(recs, losses=spec)
        notes, unknown = [], []
        for L in losses:
            ms = L['move']['seq']
            for i, c, l in L['unattributed']:
                unknown.append('%s lba %s write seq %d (LSN (%d, %d], above the kept LSN %s of move seq %d): the write names no host (%s): whether it is the old host\'s, '
                               'and so the move\'s declared loss, is not known (UNKNOWN, not judged)'
                               % (L['volume'], (i.get('args') or {}).get('lba'), i['seq'], l[0], l[1], L['kept'], ms, NET_CUT['host_field']))
            for i, c, l in L['declared']:
                notes.append("%s lba %s write seq %d (LSN (%d, %d], above the kept LSN %s of move seq %d): counted by FM as the forced move's loss"
                             % (L['volume'], (i.get('args') or {}).get('lba'), i['seq'], l[0], l[1], L['kept'], ms))
            for i, c, l in L['unplaced']:
                unknown.append('%s lba %s write seq %d (LSN (%d, %d], above the kept LSN %s of move seq %d): %s: whether the move declared it lost is not known (UNKNOWN, not judged)'
                               % (L['volume'], (i.get('args') or {}).get('lba'), i['seq'], l[0], l[1], L['kept'], ms, L['why']))
            notes.append('%s: %d write(s) excluded as move seq %d\'s declared loss; FM counts %d' % (name, len(L['declared']), ms, len(L['cands'])))
            if not L['unplaced'] and len(L['declared']) != len(L['cands']):
                unknown.append('%s: move seq %d: %d write(s) excluded, FM counts %d: the counts differ (write(s) %s acknowledged at or after the lost range\'s end are not its declared loss) (UNKNOWN)'
                               % (name, ms, len(L['declared']), len(L['cands']), ', '.join('seq %d' % i['seq'] for i, _, _ in L['late'])))
        if out['verdict'] == 'FAIL':
            return dict(out, findings=list(out['findings']) + [Note(x) for x in unknown + notes])
        if unknown:
            return dict(out, verdict='UNKNOWN', findings=list(out['findings']) + unknown + notes)
        return dict(out, findings=list(out['findings']) + notes)
    judged.__doc__ = core.__doc__
    return judged


def _fm_host(r, nc):
    """The host a record names (args for an invocation, result for an
    observation), or None."""
    return ((r.get('args') if r['kind'] == 'invoke' else r.get('result')) or {}).get(nc['host_field'])


def _fm_candidates(ops_, nc, vol, host0, before):
    """The cuts host 1's image may be, for volume vol, invoked before seq
    `before`: the last publication (a verb of publish_verbs answered ok on
    host 0) and each later one whose outcome was unknown. [(inv, comp,
    'published' | 'unknown')], the last known published first; [] when none
    is known published."""
    pubs = [(i, c) for i, c in ops_ if i['verb'] in nc['publish_verbs'] and i.get('volume') == vol and i['seq'] < before
            and c is not None and _fm_host(i, nc) in (host0, None)]
    ok = [(i, c) for i, c in pubs if c['outcome'] == 'ok']
    if not ok:
        return []
    last = ok[-1]
    later = [(i, c, 'unknown') for i, c in pubs if c['outcome'] == 'unknown' and i['seq'] > last[1]['seq']]
    return [(last[0], last[1], 'published')] + later


def _fm_image_by_lsn(writes, reads, kept_lsn, lsn_of):
    """Host 1's reads against the image the move kept, by LSN. A write's LSN
    is the interval (before, after] its recorded HeadLSN reads bracket
    (lsn_of: (before, after); a plain lsn reads as before = after): IN the
    image when after <= kept_lsn, OUT when before >= kept_lsn, EITHER (in or
    out, never a mix by itself) between. (fits, lost_before, newer,
    out_writes, either_writes): lost_before the blocks whose in-image value
    did not read back, newer the blocks that read a value written only OUT,
    out_writes and either_writes [(write inv, read value)]."""
    lost_before, newer, out_writes, either_writes = [], [], [], []
    for lba, got in reads.items():
        ws = sorted(writes.get(lba, []), key=lambda ic: ic[0]['seq'])   # one at a time: the history's order
        side = lambda c: 'in' if lsn_of(c)[1] <= kept_lsn else 'out' if lsn_of(c)[0] >= kept_lsn else 'either'
        inside = [(i, c) for i, c in ws if side(c) == 'in']
        either = [(i, c) for i, c in ws if side(c) == 'either' and (not inside or i['seq'] > inside[-1][0]['seq'])]
        after = [(i, c) for i, c in ws if side(c) == 'out']
        out_writes += [(i, got) for i, _ in after]
        either_writes += [(i, got) for i, _ in either]
        allowed = {i['args']['sha256'] for i, _ in either}
        if inside:
            allowed.add(inside[-1][0]['args']['sha256'])
        if got in allowed:
            continue
        if any(got == i['args']['sha256'] for i, _ in after):
            newer.append(lba)
        elif inside:
            lost_before.append(lba)
    return not lost_before and not newer, lost_before, newer, out_writes, either_writes


def _fm_image(writes, reads, cand):
    """Whether host 1's reads fit the image of cut `cand` (inv, comp, _):
    per block, a write completed before the cut's invocation is in it, one
    invoked after its completion is not, one overlapping it may be either.
    (fits, lost_before, out_writes): lost_before the blocks whose in-cut
    value did not read back; out_writes [(write inv, read value)] of the
    writes acknowledged after the cut on a block read back."""
    cinv, ccomp, _ = cand
    fits, lost_before, out_writes = True, [], []
    for lba, got in reads.items():
        ws = writes.get(lba, [])
        inside = [(i, c) for i, c in ws if c['mono_ns'] < cinv['mono_ns']]
        either = [(i, c) for i, c in ws if not c['mono_ns'] < cinv['mono_ns'] and not i['mono_ns'] > ccomp['mono_ns']]
        after = [(i, c) for i, c in ws if i['mono_ns'] > ccomp['mono_ns']]
        allowed = {i['args']['sha256'] for i, _ in either}
        if inside:
            allowed.add(inside[-1][0]['args']['sha256'])
        for i, _ in after:
            out_writes.append((i, got))
        if inside and got not in allowed:
            fits = False
            lost_before.append(lba)
        elif not inside and any(got == i['args']['sha256'] for i, _ in after) and got not in allowed:
            fits = False   # a value written only after the cut: newer than the image
    return fits, lost_before, out_writes


def fm(recs):
    """FM, T8's forced move after a network cut of host 0 (checks.json
    net_cut, its cites). On the history's one clock, for each forced move
    (move_verb) of a volume after a proven cut (fault_apply of fault_key
    answered ok): (1) the barrier: a move ANSWERED ok before the barrier's
    floor (the last pre-cut observation's lease expiry + the skew, the
    product reader's barrier_floor_mono) FAILS, and one invoked after its
    ceiling (the cut + the recovery regrant) and refused FAILS; at least one
    attempt before the floor and one admission are needed, else coverage.
    (2) host 1's image is exactly one cut's: its reads after the move fit the
    last cut known published on host 0, or a later one whose outcome was
    unknown, never a mix (a block newer than every candidate, or older than
    its in-cut value); the move's kept generation equals host 1's first
    observed one (host 1's identity: its first observation shows the kept
    position, the move's new epoch and holder, and a generation at or above
    the kept one, the rise counted by its own attach writes; and the root
    host 0 last showed at the kept position, when recorded). (3) the writes acknowledged after the image's cut are an
    expected, COUNTED loss, reported (lost of acknowledged, unread), never
    silently zero: every block written before the move must be read back on
    host 1, each one not read back is coverage, named (its in-image value
    unverified or its loss uncounted); a loss before that cut is a
    violation. After the move host 1 is an ordinary writer: a block it
    wrote before its first read of it is judged against that write (the
    latest completed, or one overlapping the read), not the image; one
    written before the move and so rewritten is coverage (its image value
    not verified), never counted as read back. (4) with no kill of host 0's holder between the cut and the
    move, host 0's last acknowledgement precedes host 1's first serving
    observation. (5) after the move, host 0 never serves the volume again,
    no write is answered by it, and its holder exits moved_exit with
    moved_reason. FAIL (not exercised) without a proven cut or a move.

    The architect's early read, applied: the floor is the PRINTED lease
    expiry + the skew, which sits at or below the real barrier at either
    format level (level 1: the latest deadline + the skew; level 0: also
    the stored horizon + the skew): a move admitted before it is certainly
    early, but FM's PASS
    does not show the barrier exact (each judged move says so). The ceiling
    FAILS only a BARRIER refusal (result reason net_cut.barrier_reason, or
    net_cut.barrier_text in its detail); another refusal after it is not
    judged; a master restart after the cut and completed before a refusal
    moves that refusal's ceiling to the later of the cut + regrant and the
    restart's completion + master_barrier (per refusal: a restart invoked
    after a refusal's completion cannot excuse it; one whose invocation to
    completion overlaps the call's leaves that refusal not judged, a note).
    Host 1's image comes from the PRODUCT's answers: the move's kept
    generation and LSN must agree with host 0's last printed HEAD (generation
    and head_diag position) before the move, a disagreement UNKNOWN, named;
    when the image is judged by LSN each of these is required (missing:
    UNKNOWN, named); the kept generation and host 1's first observed one are
    required always (missing: UNKNOWN, or coverage with no host 1
    observation);
    a write is in the image when its recorded LSN (its completion's
    net_cut.write_lsn) is at or below the kept LSN; the mapping is refused
    when two writes to the volume overlap in the history (the recorded LSN
    is a write's own only one at a time). With no LSN recorded per write, or
    the mapping refused, the recorded cuts are the candidates only when host 0's attach
    recorded its cut timer and snapshot schedule off (net_cut.timer_arg,
    schedule_arg); otherwise (host 0 may cut by itself) the image is not
    judged: coverage.

    THE HISTORY CONTRACT (the field names are checks.json net_cut's; the
    runner's net_cut fault, forced move and observations write them):
    - the cut: invoke verb fault_apply, args.fault_key = net_cut.fault_key;
      its completion answered ok = the cut proven, at that record's mono_ns.
      The uncut: fault_restore of the same key.
    - a move attempt: invoke verb net_cut.move_verb, volume V, args
      {target_host: net_cut.host1, net_cut.dry_run_arg: true|false,
      request, confirm}; completion outcome ok | refused | unknown; on ok
      and not a dry run, result[net_cut.kept_gen] = the kept generation G
      (from "kept HEAD gen G, remote LSN L"), and kept_lsn; on refused,
      result.detail (and admissible_at_ns when printed).
    - which host: args[net_cut.host_field] on every write and read of a
      host volume, result[net_cut.host_field] on every observation of it:
      net_cut.host0 (the holder inside the cut namespace) or net_cut.host1.
    - a serving observation: observe of V with result {host, pid, start,
      serving: true}, pid and start the holder's own (identity-checked:
      its status port's listener is that pid at that start time). One
      without pid and start is not counted as host 1 serving (rule 4 then
      not judged); host 0 serving after the move FAILS whatever it names.
    - host 0's exit: observe (the unit's restart record) with result
      {volume V, host: net_cut.host0, pid, start,
      net_cut.exit_field: N, net_cut.reason_field: R}.
    - cuts and snapshots of V on host 0: the verbs of net_cut.publish_verbs,
      args.host = host0; observations carry head.gen and the lease text
      with from_mono_ns and from_wall_ns (the barrier's floor).
    - one clock: the cut proven and every read and write invocation are
      stamped by the runner (_one_clock); a record on a second clock
      refuses the history as input (UNKNOWN)."""
    nc = NET_CUT
    if not nc:
        return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['the product description states no net_cut row: FM does not judge']}
    refused = _one_clock(recs, 'FM')
    if refused:
        return refused
    ops_ = operations(recs)
    host0, host1, hf = nc['host0'], nc['host1'], nc['host_field']
    cuts = [(i, c) for i, c in ops_ if i['verb'] == 'fault_apply' and (i.get('args') or {}).get('fault_key') == nc['fault_key']
            and c is not None and c['outcome'] == 'ok']
    if not cuts:
        return {'verdict': 'FAIL', 'judged': 0, 'findings': [Coverage('no proven network cut (%s): FM not exercised' % nc['fault_key'])]}
    regrant, rwhere = RECOVERY['regrant']
    mbar = 'master_barrier' in RECOVERY
    levels = format_levels(recs)
    f, notes, judged, env = [], [], 0, []
    obs = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'observe']
    for cinv, ccomp in cuts:
        t_cut = ccomp['mono_ns']
        moves = [(i, c) for i, c in ops_ if i['verb'] == nc['move_verb'] and i['seq'] > ccomp['seq']]
        if not moves:
            f.append(Coverage('cut seq %d: no forced move after it: FM not exercised' % cinv['seq']))
            continue
        for vol in sorted({i.get('volume') for i, _ in moves}):
            vm = [(i, c) for i, c in moves if i.get('volume') == vol]
            name = 'cut seq %d, %s' % (cinv['seq'], vol)
            # (1) the barrier.
            # The latest pre-cut observation that prints the lease.
            pre = [r for r in obs if r.get('volume') == vol and r['seq'] < cinv['seq'] and r.get('result', {}).get(hf) in (host0, None)
                   and PRODUCT.barrier_floor_mono(r) is not None]
            floor = PRODUCT.barrier_floor_mono(pre[-1]) if pre else None
            def ceiling_at(before):
                """The barrier's ceiling for a refusal invoked at seq `before`:
                the cut + regrant, or, when a master restart after the cut
                completed BEFORE that refusal (it re-arms every lease at its
                start), the later of that and the restart + master_barrier
                (checks.json, keyed on the cluster's format level at that
                restart). A restart after the refusal cannot excuse it.
                Returns (lo, hi, why no level): the ceiling at the level
                shown (lo = hi), or with none shown the ceilings at the
                levels that give the earliest and the latest (each a
                (ns, why) pair) and why no level is shown."""
                base = (t_cut + regrant * 10**9, 'the cut + regrant %g s, %s' % (regrant, rwhere))
                lo, hi, nolevel = base, base, None
                for ri, rc in ops_:
                    if ri['verb'] == 'restart' and MASTER is not None and PRODUCT.process_of(ri) == MASTER and rc is not None and rc['outcome'] == 'ok' \
                            and ccomp['seq'] < rc['seq'] < before and mbar:
                        lv, lwhy = levels(rc['seq'])
                        terms = level_terms('master_barrier', lv)
                        at = lambda tl: '' if tl is None else (' (format level %d: %s)' % (tl, lwhy) if len(terms) == 1 else ' (at format level %d)' % tl)
                        cands = [(rc['mono_ns'] + sec * 10**9, 'the master restart seq %d + master_barrier %g s%s, %s'
                                  % (ri['seq'], sec, at(tl), cite)) for tl, sec, cite in terms]
                        if len(cands) > 1:
                            nolevel = lwhy
                        lo = max(lo, min(cands, key=lambda c: c[0]), key=lambda c: c[0])
                        hi = max(hi, max(cands, key=lambda c: c[0]), key=lambda c: c[0])
                return lo, hi, nolevel

            def restart_during(inv, comp):
                """A master restart answered ok whose [invocation, completion]
                overlaps the call's: the master may re-arm the barrier before
                the restart's own completion is recorded (activation precedes
                completion), so it may have re-armed the barrier the call met.
                None, or its invocation. One invoked after the call's
                completion does not overlap; one completed before its
                invocation is ceiling_at's."""
                return next((ri for ri, rc in ops_ if ri['verb'] == 'restart' and MASTER is not None and PRODUCT.process_of(ri) == MASTER
                             and rc is not None and rc['outcome'] == 'ok' and ri['seq'] < comp['seq'] and rc['seq'] > inv['seq']), None)
            refused_before, admitted = False, None
            for i, c in vm:
                if c is None:
                    continue
                dry = (i.get('args') or {}).get(nc['dry_run_arg']) is True
                if c['outcome'] == 'ok' and floor is not None and c['mono_ns'] < floor:
                    f.append('%s: forced move seq %d%s admitted %.3f s before the barrier\'s floor (the last lease expiry + skew, observation seq %d; %s)'
                             % (name, i['seq'], ' (dry run)' if dry else '', (floor - c['mono_ns']) / 1e9, pre[-1]['seq'], nc['barrier_cite']))
                (ceiling, _), (ceiling_hi, cwhy), nolevel = ceiling_at(i['seq'])
                during = restart_during(i, c) if c['outcome'] in REFUSALS and i['mono_ns'] > ceiling else None
                if during is not None:
                    notes.append('%s: forced move seq %d refused after its ceiling (%s), but a master restart overlapped the call (restart seq %d): '
                                 'it may have re-armed the barrier, not judged' % (name, i['seq'], cwhy, during['seq']))
                elif c['outcome'] in REFUSALS and i['mono_ns'] > ceiling:
                    cres = c.get('result') or {}
                    barrier_refusal = cres.get('reason') == nc['barrier_reason'] or nc['barrier_text'] in str(cres.get('detail') or '')
                    if barrier_refusal and i['mono_ns'] > ceiling_hi:
                        f.append('%s: forced move seq %d refused by the barrier %.3f s after its ceiling (%s)'
                                 % (name, i['seq'], (i['mono_ns'] - ceiling_hi) / 1e9, cwhy))
                    elif barrier_refusal:
                        env.append('%s: forced move seq %d refused by the barrier between its ceilings at the two format levels (%.3f s after the earlier, %.3f s before the later: '
                                   'the restart + master_barrier); the history shows no format level (%s): not judged'
                                   % (name, i['seq'], (i['mono_ns'] - ceiling) / 1e9, (ceiling_hi - i['mono_ns']) / 1e9, nolevel))
                    else:
                        notes.append('%s: forced move seq %d refused after the barrier\'s ceiling for another reason (%s): not judged'
                                     % (name, i['seq'], str(cres.get('reason') or cres.get('detail') or '')[:80]))
                # Only the master's barrier refusal (result reason
                # net_cut.barrier_reason) shows the barrier exercised: a refusal
                # made locally, not authorized, or for another reason does not.
                if c['outcome'] in REFUSALS and floor is not None and c['mono_ns'] < floor \
                        and (c.get('result') or {}).get('reason') == nc['barrier_reason']:
                    refused_before = True
                if c['outcome'] == 'ok' and not dry and admitted is None:
                    admitted = (i, c)
            if floor is None:
                f.append(Coverage('%s: no lease observed before the cut: the barrier\'s floor is not known' % name))
            elif not refused_before:
                f.append(Coverage('%s: no forced move refused by the barrier (reason %s) before its floor: the barrier not exercised' % (name, nc['barrier_reason'])))
            if admitted is None:
                f.append(Coverage('%s: no forced move admitted: the move not exercised' % name))
                continue
            judged += 1
            minv, mcomp = admitted
            for L in forced_move_losses(recs):
                if L['move']['seq'] == minv['seq']:
                    notes.append('%s: FM counts move seq %d\'s loss: %d write(s) acknowledged on host 0 above or straddling the kept LSN %s (%s)'
                                 % (name, minv['seq'], len(L['cands']), L['kept'], ', '.join('seq %d' % i['seq'] for i, _, _ in L['cands']) or 'none'))
            notes.append('%s: the barrier\'s floor is the printed lease expiry + skew, at or below the real barrier (the latest deadline + skew; at format level 0 also the stored horizon + skew): '
                         'this PASS does not show the barrier exact' % name)
            # (2) and (3): host 1's image, from the product's answers.
            writes = {}
            for i, c in ops_:
                if i['verb'] == 'write' and i.get('volume') == vol and c is not None and c['outcome'] == 'ok' and i['seq'] < minv['seq'] \
                        and _fm_host(i, nc) in (host0, None):
                    writes.setdefault(i['args']['lba'], []).append((i, c))
            reads = {}
            for i, c in ops_:
                if i['verb'] == 'read' and i.get('volume') == vol and i['seq'] > mcomp['seq'] and _fm_host(i, nc) == host1 \
                        and c is not None and c['outcome'] == 'ok':
                    reads.setdefault(i['args']['lba'], (c.get('result') or {}).get('sha256'))
            # After the move host 1 is an ordinary writer (the architect's
            # ruling): the value host 1's first read of a block may return is
            # the latest of the image's value, host 1's own ok writes of it
            # completed before the read, and its writes overlapping the read
            # or of unknown outcome (either). A block with a host-1 write that
            # explains the read leaves the image and loss rules (2, 3); a read
            # that is neither that latest write nor an overlapping one FAILS.
            # An overwrite is not a verification: a block written before the
            # move and rewritten on host 1 before its read is coverage, named,
            # never counted as read back.
            w1 = [(i, c) for i, c in ops_ if i['verb'] == 'write' and i.get('volume') == vol and i['seq'] > mcomp['seq'] and _fm_host(i, nc) == host1
                  and not (c is not None and c['outcome'] in REFUSALS)]
            first1r = {}
            for i, c in ops_:
                if i['verb'] == 'read' and i.get('volume') == vol and i['seq'] > mcomp['seq'] and _fm_host(i, nc) == host1 \
                        and c is not None and c['outcome'] == 'ok':
                    first1r.setdefault(i['args']['lba'], (i, c))
            overwritten = set()
            for lba, (ri, rc) in sorted(first1r.items()):
                mine = [(i, c) for i, c in w1 if (i.get('args') or {}).get('lba') == lba and i['seq'] < rc['seq']]
                if not mine:
                    continue
                done = [(i, c) for i, c in mine if c is not None and c['outcome'] == 'ok' and c['seq'] < ri['seq']]
                done.sort(key=lambda ic: ic[1]['seq'])
                either = [(i, c) for i, c in mine if (i, c) not in done and (not done or c is None or c['seq'] > done[-1][0]['seq'])]
                got = (rc.get('result') or {}).get('sha256')
                allowed = {i['args'].get('sha256') for i, _ in either} | ({done[-1][0]['args'].get('sha256')} if done else set())
                if done or got in allowed:
                    reads.pop(lba, None)
                    if lba in writes:
                        overwritten.add(lba)
                    if got not in allowed:
                        f.append('%s: host 1\'s read seq %d of block %s returned %s, neither its latest write seq %d on host 1 nor one overlapping the read'
                                 % (name, ri['seq'], lba, (got or '?')[:12], done[-1][0]['seq']))
            if overwritten:
                ow = sorted(overwritten)
                f.append(Coverage('%s: image value of %s not verified: overwritten on host 1 before it was read (%d block(s))'
                                  % (name, ('block %s' % ow[0]) if len(ow) == 1 else 'blocks %s' % ow, len(ow))))
            mres = mcomp.get('result') or {}
            kept_lsn = mres.get(nc['kept_lsn'])
            last0 = next((r for r in reversed(obs) if r.get('volume') == vol and r['seq'] < minv['seq'] and (r.get('result') or {}).get(hf) == host0), None)
            def lsn_of(c):
                """(before, after] of the write's LSN, from result
                lsn_before and lsn_after, or a plain lsn as before = after;
                None when not recorded."""
                res = c.get('result') or {}
                b, a = res.get(nc['write_lsn_before']), res.get(nc['write_lsn_after'])
                isint = lambda v: isinstance(v, int) and not isinstance(v, bool)
                if isint(b) and isint(a) and b <= a:
                    return (b, a)
                one = res.get(nc['write_lsn'])
                return (one, one) if isint(one) else None
            mapped = writes and all(lsn_of(c) is not None for ws in writes.values() for _, c in ws)
            # The recorded LSN (the volume's newest LSN read right after the
            # ack) is a write's own only one write at a time: two writes to the
            # volume overlapping in the history (one invoked before another's
            # completion, or one never completed) refuse the mapping.
            vw = sorted(((i, c) for i, c in ops_ if i['verb'] == 'write' and i.get('volume') == vol and i['seq'] < minv['seq']), key=lambda ic: ic[0]['seq'])
            overlapped = any(c is None or (n + 1 < len(vw) and vw[n + 1][0]['seq'] < c['seq']) for n, (i, c) in enumerate(vw))
            if mapped and overlapped:
                mapped = False
                notes.append('%s: writes overlapped: the LSN mapping is not used' % name)
            attach0 = [i for i, c in ops_ if i['verb'] == nc['attach_verb'] and i.get('volume') == vol and i['seq'] < cinv['seq']
                       and c is not None and c['outcome'] == 'ok' and _fm_host(i, nc) in (host0, None)]
            quiet = bool(attach0) and str((attach0[-1].get('args') or {}).get(nc['timer_arg'])) == nc['timer_off'] \
                and str((attach0[-1].get('args') or {}).get(nc['schedule_arg'])) == nc['schedule_off']
            # The identity proof: the move's kept generation and LSN against
            # host 0's last printed HEAD before the move. The LSN mapping rests
            # on it: when that mapping is the one used, each piece of evidence
            # is required, and a missing one is UNKNOWN, named, never a silent
            # agreement. The quiet fallback (the recorded cuts) does not rest
            # on it: there only a disagreement of evidence present counts.
            by_lsn = bool(mapped) and isinstance(kept_lsn, int)
            g0 = PRODUCT.observed_gen(last0) if last0 is not None else None
            p0 = PRODUCT.observed_position(last0) if last0 is not None else None
            missing = [what for what, v in (('the move\'s kept generation (%s)' % nc['kept_gen'], mres.get(nc['kept_gen'])),
                                            ('an observation of host 0 before the move' if last0 is None else 'its printed generation (observation seq %d)' % last0['seq'], g0),
                                            ('its printed position', p0 if last0 is not None else 0)) if v is None]
            agree = True
            if by_lsn and missing:
                agree = False
                env.append('%s: move seq %d kept LSN %d, but %s not recorded: the image by LSN is not proven (UNKNOWN, not judged)'
                           % (name, minv['seq'], kept_lsn, ', '.join(missing)))
            elif not missing and kept_lsn is not None and (g0, p0) != (mres.get(nc['kept_gen']), kept_lsn):
                agree = False
                env.append('%s: move seq %d kept generation %s, LSN %s, but host 0 last printed generation %s, position %s (observation seq %d): '
                           'the image is not known (UNKNOWN, not judged)' % (name, minv['seq'], mres.get(nc['kept_gen']), kept_lsn, g0, p0, last0['seq']))
            cands = _fm_candidates(ops_, nc, vol, host0, minv['seq'])
            if not agree:
                pass
            elif not reads:
                f.append(Coverage('%s: no read on host 1 after the move: its image not judged' % name))
            elif mapped and isinstance(kept_lsn, int):
                ok, lost_b, newer, out, eith = _fm_image_by_lsn(writes, reads, kept_lsn, lsn_of)
                if lost_b:
                    f.append('%s: blocks %s lost BEFORE the kept image (LSN <= %d) on host 1 after move seq %d' % (name, sorted(lost_b), kept_lsn, minv['seq']))
                if newer:
                    f.append('%s: host 1\'s image after move seq %d is a mix: blocks %s read values written above the kept LSN %d' % (name, minv['seq'], sorted(newer), kept_lsn))
                if ok:
                    lost = [i for i, got in out if got != i['args']['sha256']]
                    unread = [i for lba, ws in writes.items() if lba not in reads and lba not in overwritten for i, c in ws if lsn_of(c)[1] > kept_lsn and lsn_of(c)[0] >= kept_lsn]
                    notes.append('%s: host 1\'s image is the kept LSN %d (the product\'s answer); acknowledged above it, lost on host 1 (expected, counted): %d of %d read back, %d not read back; '
                                 'straddling it (either): %d' % (name, kept_lsn, len(lost), len(out), len(unread), len(eith)))
                    # Every block written before the move is an obligation:
                    # one never read back on host 1 leaves its in-image value
                    # unverified or its loss uncounted: coverage, named.
                    gone = sorted(lba for lba in writes if lba not in reads and lba not in overwritten)
                    if gone:
                        sides = [lsn_of(c) for lba in gone for _, c in writes[lba]]
                        f.append(Coverage('%s: blocks %s acknowledged on host 0 before move seq %d never read back on host 1 (%d write(s) in the kept LSN %d image unverified, '
                                          '%d above it uncounted, %d straddling it): the image and the loss not fully judged'
                                          % (name, gone, minv['seq'], sum(a <= kept_lsn for b, a in sides), kept_lsn,
                                             sum(a > kept_lsn and b >= kept_lsn for b, a in sides), sum(b < kept_lsn < a for b, a in sides))))
            elif not quiet:
                f.append(Coverage('%s: %s, and host 0\'s cut timer and snapshot schedule not recorded off: host 0 may have cut by itself, '
                                  'host 1\'s image not judged' % (name, 'writes overlapped: the LSN mapping is not used' if overlapped else 'no write recorded with its LSN')))
            elif not cands:
                f.append(Coverage('%s: no cut known published on host 0 before the move: host 1\'s image not judged' % name))
            else:
                fit = None
                for cand in cands:
                    ok, lost, out = _fm_image(writes, reads, cand)
                    if ok:
                        fit = (cand, out)
                        break
                if fit is None:
                    _, lost, _ = _fm_image(writes, reads, cands[0])
                    if lost:
                        f.append('%s: blocks %s lost BEFORE the last published cut (seq %d) on host 1 after move seq %d'
                                 % (name, sorted(lost), cands[0][0]['seq'], minv['seq']))
                    f.append('%s: host 1\'s image after move seq %d is a mix: it fits neither the last published cut (seq %d) nor a later unknown one (%s)'
                             % (name, minv['seq'], cands[0][0]['seq'], ', '.join('seq %d' % c[0]['seq'] for c in cands[1:]) or 'none'))
                else:
                    cand, out = fit
                    acked = [i for i, _ in out]
                    lost = [i for i, got in out if got != i['args']['sha256']]
                    unread = [i for lba, ws in writes.items() if lba not in reads and lba not in overwritten
                              for i, c in ws if i['mono_ns'] > cand[1]['mono_ns']]
                    notes.append('%s: host 1\'s image is cut seq %d (%s); acknowledged after it, lost on host 1 (expected, counted): %d of %d read back, %d not read back'
                                 % (name, cand[0]['seq'], cand[2], len(lost), len(acked), len(unread)))
                    # Every block written before the move is an obligation:
                    # one never read back on host 1 is coverage, named.
                    gone = sorted(lba for lba in writes if lba not in reads and lba not in overwritten)
                    if gone:
                        gw = [(i, c) for lba in gone for i, c in writes[lba]]
                        f.append(Coverage('%s: blocks %s acknowledged on host 0 before move seq %d never read back on host 1 (%d write(s) in cut seq %d unverified, '
                                          '%d acknowledged after cut seq %d uncounted): the image and the loss not fully judged'
                                          % (name, gone, minv['seq'], sum(c['mono_ns'] < cand[0]['mono_ns'] for i, c in gw), cand[0]['seq'],
                                             sum(i['mono_ns'] > cand[1]['mono_ns'] for i, c in gw), cand[0]['seq'])))
            # Host 1's identity after the move (the architect's ruling): its
            # first observation shows the position the move kept, the move's
            # new epoch exactly, host 1's own holder (the move's new host and
            # replica, net_cut.holder_join), and a generation at or above the
            # kept one whose difference host 1's own counters account for under
            # its attach causes (its claim writes one; net_cut.attach_causes, of
            # the census net_cut.write_causes). When the root is recorded on both
            # sides at the kept position, it equals host 0's last before the move.
            kept = mres.get(nc['kept_gen'])
            first1 = next((r for r in obs if r.get('volume') == vol and r['seq'] > mcomp['seq'] and r.get('result', {}).get(hf) == host1), None)
            if first1 is None:
                f.append(Coverage('%s: no observation of host 1 after move seq %d: its identity against the move not judged' % (name, minv['seq'])))
            else:
                fs = first1['seq']
                g1, p1 = PRODUCT.observed_gen(first1), PRODUCT.observed_position(first1)
                e1, h1 = PRODUCT.observed_epoch(first1), PRODUCT.observed_holder(first1)
                new_epoch = mres.get(nc['new_epoch'])
                nhost, nrep = mres.get(nc['new_host']), mres.get(nc['new_replica'])
                want = nhost + nc['holder_join'] + nrep if isinstance(nhost, str) and nhost and isinstance(nrep, str) and nrep else None
                gaps = [what for what, v in (('the move\'s kept generation (%s)' % nc['kept_gen'], kept), ('the move\'s kept LSN (%s)' % nc['kept_lsn'], kept_lsn),
                                             ('the move\'s new epoch (%s)' % nc['new_epoch'], new_epoch),
                                             ('the move\'s new host and replica (%s, %s)' % (nc['new_host'], nc['new_replica']), want),
                                             ('host 1\'s printed generation', g1), ('host 1\'s printed position', p1),
                                             ('host 1\'s printed epoch', e1), ('host 1\'s printed holder', h1)) if v is None]
                if gaps:
                    env.append('%s: move seq %d, host 1\'s first observation seq %d: %s not recorded: host 1\'s identity not proven (UNKNOWN, not judged)'
                               % (name, minv['seq'], fs, ', '.join(gaps)))
                else:
                    # What the judged identity rests on: a move whose answer
                    # is not typed (net_cut.identity_source) is named, so a
                    # PASS says its identity is the issued line's text.
                    if mres.get(nc['identity_source']) != nc['identity_typed']:
                        notes.append('%s: move seq %d: identity from the issued line\'s text, not a typed answer (%s %r)'
                                     % (name, minv['seq'], nc['identity_source'], mres.get(nc['identity_source'])))
                    if p1 != kept_lsn:
                        f.append('%s: host 1 first shows position %s, not the kept LSN %s of move seq %d (observation seq %d): a mix' % (name, p1, kept_lsn, minv['seq'], fs))
                    if e1 != new_epoch or h1 != want:
                        f.append('%s: host 1 first shows epoch %s, holder %r, not move seq %d\'s new epoch %s, holder %r (observation seq %d; %s): not this move\'s holder'
                                 % (name, e1, h1, minv['seq'], new_epoch, want, fs, nc['holder_cite']))
                    if g1 < kept:
                        f.append('%s: move seq %d kept generation %s, but host 1 first shows generation %s, below it (observation seq %d)' % (name, minv['seq'], kept, g1, fs))
                    elif g1 > kept:
                        got = PRODUCT.attach_writes(first1, nc['attach_causes'], nc['write_causes'])
                        if got[0] != 'counted':
                            env.append('%s: host 1 first shows generation %s, the kept %s + %d, not counted: %s (%s; UNKNOWN, not judged)' % (name, g1, kept, g1 - kept, got[1], nc['causes_cite']))
                        elif got[1] != g1 - kept:
                            env.append('%s: host 1 first shows generation %s, the kept %s + %d, and its own counters count %d attach write(s) (%s; observation seq %d): not counted (UNKNOWN, not judged)'
                                       % (name, g1, kept, g1 - kept, got[1], got[2], fs))
                        else:
                            notes.append('%s: host 1 first shows generation %s, the kept %s + %d, counted by its own attach writes (%s; observation seq %d)' % (name, g1, kept, g1 - kept, got[2], fs))
                    rec1, r1 = PRODUCT.observed_root(first1)
                    rec0, r0 = PRODUCT.observed_root(last0) if last0 is not None else (False, None)
                    if not (rec0 and rec1):
                        notes.append('%s: image compared by position only: no root (%s) recorded in %s' % (
                            name, nc['root_field'], 'host 0\'s last observation before the move' if not rec0 else 'host 1\'s first observation (seq %d)' % fs))
                    elif PRODUCT.observed_position(last0) != kept_lsn:
                        notes.append('%s: image compared by position only: host 0\'s last observation before the move (seq %d) shows position %s, not the kept LSN %s: its root is not the kept one'
                                     % (name, last0['seq'], PRODUCT.observed_position(last0), kept_lsn))
                    elif r1 != r0:
                        f.append('%s: host 1 first shows root %r, not host 0\'s %r at the kept LSN %s (observations seq %d, %d): another image at the same position'
                                 % (name, r1, r0, kept_lsn, last0['seq'], fs))
            # (4) with no kill drawn, host 0's last acknowledgement before host 1 serves.
            killed = any(i['verb'] == 'kill' and (i.get('args') or {}).get('volume') == vol and cinv['seq'] < i['seq'] < minv['seq'] for i, _ in ops_)
            serving1 = next((r for r in recs if r['kind'] == 'observe' and r.get('volume') == vol and r['seq'] > minv['seq']
                             and (r.get('result') or {}).get(hf) == host1 and (r.get('result') or {}).get(nc['serving_field']) is True
                             and (r.get('result') or {}).get('pid') and (r.get('result') or {}).get('start')), None)
            acks0 = [c for i, c in ops_ if i['verb'] == 'write' and i.get('volume') == vol and _fm_host(i, nc) == host0
                     and c is not None and c['outcome'] == 'ok']
            if not killed:
                if serving1 is None:
                    f.append(Coverage('%s: no serving observation of host 1 (with its holder\'s pid and start) after move seq %d: two holders not judged' % (name, minv['seq'])))
                elif acks0 and acks0[-1]['mono_ns'] >= serving1.get('from_mono_ns', serving1['mono_ns']):
                    f.append('%s: host 0 acknowledged write seq %d at or after host 1 first served (observation seq %d): two holders'
                             % (name, acks0[-1]['of'], serving1['seq']))
            # (r2.588) host 0 answering a read once its lease expired: the cut
            # + the serving bound, through the move and after it (in this kind
            # host 0 never serves again); an unknown or failed read is no answer.
            fence = t_cut + nc['serving_bound_seconds'] * 10**9
            for i, c in ops_:
                if i['verb'] == 'read' and i.get('volume') == vol and _fm_host(i, nc) == host0 and c is not None and c['outcome'] == 'ok' \
                        and i['mono_ns'] > fence:
                    f.append('%s: host 0 answered read seq %d invoked %.3f s after its lease expired (the cut + the serving bound %g s, %s): stale data possible'
                             % (name, i['seq'], (i['mono_ns'] - fence) / 1e9, nc['serving_bound_seconds'], nc['serving_bound_cite']))
            # (5) the returning host 0.
            for r in recs:
                if r['seq'] <= mcomp['seq']:
                    continue
                res = r.get('result') or {}
                if r['kind'] == 'observe' and r.get('volume', res.get('volume')) == vol and res.get(hf) == host0 and res.get(nc['serving_field']) is True:
                    f.append('%s: host 0 serves after move seq %d (observation seq %d)' % (name, minv['seq'], r['seq']))
            for i, c in ops_:
                if i['verb'] == 'write' and i.get('volume') == vol and i['seq'] > mcomp['seq'] and _fm_host(i, nc) == host0 and c is not None and c['outcome'] == 'ok':
                    f.append('%s: host 0 acknowledged write seq %d after move seq %d' % (name, i['seq'], minv['seq']))
            exits = [r for r in recs if r['kind'] == 'observe' and r['seq'] > mcomp['seq'] and (r.get('result') or {}).get(hf) == host0
                     and (r.get('result') or {}).get('volume') == vol and nc['exit_field'] in (r.get('result') or {})]
            if not exits:
                f.append(Coverage('%s: the returning host 0\'s exit after move seq %d is not observed' % (name, minv['seq'])))
            for r in exits:
                res = r['result']
                if res.get(nc['exit_field']) != nc['moved_exit'] or res.get(nc['reason_field']) != nc['moved_reason']:
                    f.append('%s: the returning host 0 exited %r (%r), not %d (%s) (observation seq %d; %s)'
                             % (name, res.get(nc['exit_field']), res.get(nc['reason_field']), nc['moved_exit'], nc['moved_reason'], r['seq'], nc['moved_cite']))
    if env and not f:
        return {'verdict': 'UNKNOWN', 'judged': judged, 'findings': env + notes}
    return verdict(f + [Note(x) for x in env] + notes_of(notes), judged=judged) if f else {'verdict': 'PASS', 'judged': judged, 'findings': notes}


def _nh_holder_at(ops_, recs, nc, vol, before):
    """The host holding volume `vol` at the cut (seq `before`, the cut's
    proof), from settled evidence available AT the cut only: operations on
    it COMPLETED before it, in completion order, each placing it only by an
    answer ok (a host argument is the attempted destination, never
    ownership evidence by itself): a move (net_cut move_verb, or move;
    never a dry run) on its target_host; a stop held by none; an attach
    (net_cut attach_verb) on its host (args[host_field]); any other
    operation naming a host (write, read, cut, snapshot) answered ok shows
    it held there. A refused one changes nothing. A move, stop or attach
    answered unknown, or a move ok naming no target_host, leaves the holder
    NOT KNOWN until an ok one completed later places it again; one invoked
    before the cut and not completed by it (in flight, whatever its later
    answer: an ok completion after the cut is no pre-cut fact) leaves it
    not known at the cut. An unknown or in-flight read or write places
    nothing (it moves no holder). With no such operation, the host of its
    latest identity-named serving observation before the cut (serving true,
    pid and start). Answers (holder, unknown_seq): unknown_seq the seq of
    the invocation that left the holder not known (holder then None), else
    None; holder None with unknown_seq None: held by none, or nothing
    says."""
    hf, moves, attach = nc['host_field'], ('move', nc['move_verb']), nc.get('attach_verb', 'attach')
    lifecycle = moves + ('stop', attach)
    holder, unknown, said = None, None, False
    done, flight = [], []
    for i, c in ops_:
        if i['seq'] >= before or i.get('volume') != vol:
            continue
        if i['verb'] in moves and (i.get('args') or {}).get(nc['dry_run_arg']) is True:
            continue   # a dry run changes nothing, whatever its answer
        if c is not None and c['seq'] < before:
            done.append((c['seq'], i, c))
        elif i['verb'] in lifecycle:
            flight.append(i)
    for _, i, c in sorted(done, key=lambda x: x[0]):
        args, out = i.get('args') or {}, c['outcome']
        if out == 'refused':
            continue
        if i['verb'] in moves:
            placed = args.get('target_host') if out == 'ok' else None
        elif i['verb'] == 'stop':
            if out == 'ok':
                holder, unknown, said = None, None, True
                continue
            placed = None
        elif i['verb'] == attach:
            placed = args.get(hf) if out == 'ok' else None
        elif args.get(hf) and out == 'ok':
            placed = args[hf]
        else:
            continue
        if placed:
            holder, unknown = placed, None
        else:
            holder, unknown = None, i['seq']
        said = True
    if flight:
        return None, flight[-1]['seq']
    if said:
        return holder, unknown
    for r in recs:
        res = r.get('result') or {}
        if r['seq'] < before and r['kind'] == 'observe' and r.get('volume', res.get('volume')) == vol \
                and res.get(nc['serving_field']) is True and res.get('pid') and res.get('start') and res.get(hf):
            holder = res[hf]
    return holder, None


def _nh_span_end(ops_, nc, vol, after):
    """V3's span end for volume `vol` after seq `after`: its first stop or
    move (net_cut move_verb, or move) invoked after it that may have taken
    effect (not answered refused; a dry run never does), as (its
    invocation's mono_ns, invocation, completion or None), or None (the
    span runs to the history's end)."""
    for i, c in ops_:
        if i['seq'] > after and i.get('volume') == vol and i['verb'] in ('stop', 'move', nc['move_verb']) \
                and (i.get('args') or {}).get(nc['dry_run_arg']) is not True and (c is None or c['outcome'] != 'refused'):
            return i['mono_ns'], i, c
    return None


def nh(recs):
    """NH, T8's partition-heal kind after a network cut of host 0 (checks.json
    net_cut, the same field row as FM), on the history's one clock:
    V1 (both kinds): an ok write to a host-0 volume INVOKED later than the
    cut proven + the serving bound (net_cut serving_bound_seconds: a holder
    serves at most that long after its last renewal, which is at or before
    the cut) and before host 0 is shown serving again after the uncut FAILS:
    a write acknowledged after the fence.
    V2 (the heal kind: a volume of host 0 with no forced move after the
    cut): after the uncut, host 0's holder of the volume is shown serving
    again (an identity-checked serving observation) by max(the cut + the
    recovery regrant, the uncut + holder_retry) + the start wait (the
    holder's renewals retry at most every 10 s plus a 2 s call while the
    master gives no reply: checks.json recovery holder_retry); later FAILS (no such
    observation while one lies past that deadline: FAIL; the history ending
    first: coverage). Nothing acknowledged on host 0 is lost: each read on
    host 0 after it serves again returns the last write acknowledged before
    the read, or a write that overlaps the read or whose outcome was not ok
    (it may or may not have landed); another value FAILS. Host 1 keeps
    serving throughout: every observation of a host-1 volume between the
    cut and the uncut that says serving false FAILS; no such observation
    stating serving at all is coverage (continuity not exercised). A
    serving-false answer the runner could not look for (look could_not_look
    with look_reason one of net_cut look_runner_blind: owner_read_failed,
    owner_unnamed, a listener ss lists with no pid) is coverage, not judged
    ("the runner could not look"); one whose cause is the product's
    (owner_changed, status_failed, owner_multiple: two or more named
    processes on the port), or with no cause recorded, still FAILS. serving_error is never read. A
    host-1 volume here is one not cut off: host 1's answer for a cut-off
    volume read inside its V3 span, "not serving" included, is V3's
    evidence (the cut look asks host 1 about the cut host's volumes; host 1
    correctly not serving them is what the one-holder rule wants), never a
    break of host 1's continuity (from its move on, a moved volume is host
    1's), nor is an answer for a volume whose holder is not known at the
    cut (V3's coverage names it).
    V3 (the one-holder rule, direct form; every kind): a volume is CUT OFF
    by a cut when its holder at the cut proven is host 0 (_nh_holder_at:
    placed only by evidence settled AT the cut, the operations on it
    completed ok before the cut proven; a host argument alone is never
    ownership). A volume whose holder an attach, stop or move left NOT
    KNOWN at the cut (answered unknown, or in flight at the cut: invoked
    before it, answered after it or never) is not judged by V3: coverage,
    naming that operation. From the cut
    proven until its holder is observed stopped or moved (_nh_span_end: the
    invocation of its first stop or move that may have taken effect; none:
    the history's end; a span ended by one not answered ok, unknown or
    unanswered, is a note naming it), an identity-named serving observation
    of it (serving true, pid and start: the runner's look brackets them) on
    any host other than host 0 FAILS: two holders. An answer without an
    identity serving it is no second holder. Each observation is placed by its own time, never its
    record's position: the reading lies between from_mono_ns and mono_ns;
    a record carrying only one time (no from_mono_ns) is placed at mono_ns
    alone. Wholly before the cut or wholly at or after the span's end: not
    V3's; straddling either end: not placed (a note when it says serving;
    never a violation). Only an answer PLACED inside the span whose TYPED
    look (net_cut look_field, the serving look's result; serving_error is
    never read) is one of net_cut look_exercises exercises the rule: named
    (a bracketed identity) or nothing_listening (the look reached the host
    and found no process on the volume's status port: a real observation);
    could_not_look, or an answer with no look recorded, says nothing either
    way. A cut-off volume with no such answer (none at all, only answers
    that could not look, or only answers not placed) is coverage ("V3 not
    exercised: no answer from another host inside the cut"; NH gates the
    net-cut scenario, so such a run fails), each cut-off volume on its own
    (a cut look cut short leaves the volumes it did not reach coverage).
    Each cut-off volume's note counts its placed answers by look, and those
    not placed. The cut look's notes
    (cut_look_note) are counted in NH's notes: a cut-off volume with no
    status address on a host the cut leaves, and the unsettled volumes on
    the cut host, not asked.
    FAIL (not exercised) without a proven cut. The record shapes are FM's
    (its docstring's history contract). The cut proven and every read and
    write invocation are stamped on one clock, the runner's (_one_clock); a
    record on a second clock refuses the history as input (UNKNOWN)."""
    nc = NET_CUT
    if not nc:
        return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['the product description states no net_cut row: NH does not judge']}
    refused = _one_clock(recs, 'NH')
    if refused:
        return refused
    ops_ = operations(recs)
    host0, host1, hf, sf = nc['host0'], nc['host1'], nc['host_field'], nc['serving_field']
    bound, bwhere = nc['serving_bound_seconds'], nc['serving_bound_cite']
    regrant, rwhere = RECOVERY['regrant']
    wait, wwhere = RECOVERY['start_wait']
    # Without the row the deadline is not known (0 would be stricter than
    # the product): V2's re-grant deadline is then not judged.
    retry, ywhere = RECOVERY.get('holder_retry', (None, 'holder_retry not declared'))
    cuts = [(i, c) for i, c in ops_ if i['verb'] == 'fault_apply' and (i.get('args') or {}).get('fault_key') == nc['fault_key']
            and c is not None and c['outcome'] == 'ok']
    # A random run's cut skipped for nothing to probe (net_cut_skipped)
    # never passes silently: with no proven cut it is the coverage named,
    # beside one it is a note.
    skipped = sum(1 for r in recs if r['kind'] == 'observe' and r.get('verb') == 'net_cut_skipped')
    if not cuts:
        if skipped:
            return {'verdict': 'FAIL', 'judged': 0, 'findings': [Coverage('net cut not exercised: %d cut(s) skipped (no serving cut volume)' % skipped)]}
        return {'verdict': 'FAIL', 'judged': 0, 'findings': [Coverage('no proven network cut (%s): NH not exercised' % nc['fault_key'])]}
    f, notes, judged = [], [], 0
    v3_failed = set()   # V3: an observation failed once, though in more than one cut's span
    if skipped:
        notes.append('%d cut(s) skipped (no serving cut volume)' % skipped)
    S = 10**9

    def serving_obs(r, host):
        res = r.get('result') or {}
        return r['kind'] == 'observe' and res.get(hf) == host and res.get(sf) is True and res.get('pid') and res.get('start')

    for cinv, ccomp in cuts:
        t_cut = ccomp['mono_ns']
        fence = t_cut + bound * S
        uncut = next(((i, c) for i, c in ops_ if i['verb'] == 'fault_restore' and (i.get('args') or {}).get('fault_key') == nc['fault_key']
                      and i['seq'] > ccomp['seq'] and c is not None and c['outcome'] == 'ok'), None)
        # Host 0's volumes: every volume the history names on host 0.
        vols0 = sorted({i.get('volume') for i, _ in ops_ if i.get('volume') and _fm_host(i, nc) == host0}
                       | {r.get('volume') for r in recs if r['kind'] == 'observe' and (r.get('result') or {}).get(hf) == host0 and r.get('volume')})
        if not vols0:
            f.append(Coverage('cut seq %d: no volume named on host 0: NH not exercised' % cinv['seq']))
        for vol in vols0:
            name = 'cut seq %d, %s' % (cinv['seq'], vol)
            back = next((r for r in recs if uncut is not None and r['seq'] > uncut[1]['seq'] and r.get('volume') == vol and serving_obs(r, host0)), None)
            # V1: no acknowledgement after the fence, until host 0 serves again:
            # a write acknowledged, or a read answered (r2.588: stale data
            # possible); an unknown or failed one is no answer.
            for i, c in ops_:
                if i['verb'] not in ('write', 'read') or i.get('volume') != vol or _fm_host(i, nc) != host0 or c is None or c['outcome'] != 'ok':
                    continue
                if i['mono_ns'] > fence and (back is None or i['seq'] < back['seq']):
                    if i['verb'] == 'write':
                        f.append('%s: V1: write seq %d invoked %.3f s after the fence (the cut + the serving bound %g s, %s) was acknowledged'
                                 % (name, i['seq'], (i['mono_ns'] - fence) / 1e9, bound, bwhere))
                    else:
                        f.append('%s: V1: host 0 answered read seq %d invoked %.3f s after the fence (the cut + the serving bound %g s, %s): '
                                 'host 0 answered a read after its lease expired: stale data possible'
                                 % (name, i['seq'], (i['mono_ns'] - fence) / 1e9, bound, bwhere))
            judged += 1
            moved = any(i['verb'] == nc['move_verb'] and i.get('volume') == vol and i['seq'] > cinv['seq'] for i, _ in ops_)
            if moved:
                continue   # the forced-move kind: FM judges the rest
            if uncut is None:
                f.append(Coverage('%s: no uncut after the cut: the heal not exercised' % name))
                continue
            # V2: re-granted and serving again within the bound.
            back = next((r for r in recs if r['seq'] > uncut[1]['seq'] and r.get('volume') == vol and serving_obs(r, host0)), None)
            if retry is None:
                f.append(Coverage('%s: V2: holder_retry not declared (checks.json recovery): the re-grant deadline not judged' % name))
                if back is None:
                    continue
                deadline = None
            else:
                deadline = max(t_cut + regrant * S, uncut[1]['mono_ns'] + retry * S) + wait * S
            late = lambda ns: (ns - t_cut) / 1e9
            terms = '' if deadline is None else 'max(the cut + regrant %g s, the uncut + holder_retry %g s) + start wait %g s (%s; %s; %s)' % (regrant, retry, wait, rwhere, ywhere, wwhere)
            if deadline is None:
                pass
            elif back is None:
                past = next((r for r in recs if r['kind'] == 'observe' and r['seq'] > uncut[1]['seq'] and r['mono_ns'] > deadline), None)
                if past is not None:
                    f.append('%s: V2: host 0 not shown serving again by %.3f s after the cut = %s' % (name, late(deadline), terms))
                else:
                    f.append(Coverage('%s: V2: the history ends before host 0 is shown serving again (deadline %.3f s after the cut)' % (name, late(deadline))))
                continue
            if deadline is not None and back['mono_ns'] > deadline:
                f.append('%s: V2: host 0 serving again only at %.3f s after the cut (observation seq %d), past %.3f s = %s'
                         % (name, late(back['mono_ns']), back['seq'], late(deadline), terms))
            # V2: nothing acknowledged on host 0 lost.
            writes = [(i, c) for i, c in ops_ if i['verb'] == 'write' and i.get('volume') == vol and _fm_host(i, nc) == host0]
            reads = [(i, c) for i, c in ops_ if i['verb'] == 'read' and i.get('volume') == vol and _fm_host(i, nc) == host0
                     and i['seq'] > back['seq'] and c is not None and c['outcome'] == 'ok']
            checked = 0
            for ri, rc in reads:
                lba = ri['args']['lba']
                ws = [(i, c) for i, c in writes if i['args']['lba'] == lba and i['mono_ns'] < rc['mono_ns']]
                done = [(i, c) for i, c in ws if c is not None and c['outcome'] == 'ok' and c['mono_ns'] < ri['mono_ns']]
                if not done:
                    continue
                base = done[-1]
                allowed = {base[0]['args']['sha256']}
                for i, c in ws:
                    if i['mono_ns'] > base[0]['mono_ns'] and (c is None or c['outcome'] != 'ok' or c['mono_ns'] >= ri['mono_ns']):
                        allowed.add(i['args']['sha256'])
                checked += 1
                got = (rc.get('result') or {}).get('sha256')
                if got not in allowed:
                    f.append('%s: V2: read seq %d of lba %s on host 0 after it serves again returned %s, not the acknowledged write seq %d (or one overlapping it)'
                             % (name, ri['seq'], lba, (got or '?')[:12], base[0]['seq']))
            if not checked:
                f.append(Coverage('%s: V2: no read on host 0 after it serves again of a block acknowledged before: nothing-lost not judged' % name))
            else:
                notes.append('%s: V2: %d read(s) on host 0 after it served again (observation seq %d) checked against the acknowledged writes' % (name, checked, back['seq']))
        # V3: the one-holder rule. A cut-off volume served by another host,
        # identity-named, before its holder is observed stopped or moved.
        spans, not_known = {}, set()
        for vol in vols0:
            holder, unknown_seq = _nh_holder_at(ops_, recs, nc, vol, ccomp['seq'])
            if unknown_seq is not None:
                not_known.add(vol)
                u, uc = next((i, c) for i, c in ops_ if i['seq'] == unknown_seq)
                how = ('not answered by the cut (in flight%s)' % ('; answered %s after it' % uc['outcome'] if uc is not None else '')
                       if uc is None or uc['seq'] >= ccomp['seq'] else 'answered %s' % uc['outcome'])
                f.append(Coverage('cut seq %d, %s: V3: holder not known at the cut: %s seq %d %s, and no operation answered ok before the cut places it after: not judged'
                                  % (cinv['seq'], vol, u['verb'], unknown_seq, how)))
            elif holder == host0:
                e = _nh_span_end(ops_, nc, vol, ccomp['seq'])
                spans[vol] = e[0] if e is not None else None
                if e is not None and (e[2] is None or e[2]['outcome'] != 'ok'):
                    notes.append('cut seq %d, %s: V3: its span ended at %s seq %d answered %s (it may have taken effect): an answer read after it is not judged'
                                 % (cinv['seq'], vol, e[1]['verb'], e[1]['seq'], e[2]['outcome'] if e[2] is not None else 'never'))
        for vol, end in spans.items():
            name = 'cut seq %d, %s' % (cinv['seq'], vol)
            # The answers read inside the span, kept apart by the look's
            # TYPED result (net_cut look_field; never serving_error): placed
            # named, placed nothing_listening (the look reached the host and
            # found nothing on the volume's listener: a real observation),
            # placed could_not_look or untyped (it says nothing), and not
            # placed (straddling the cut or the span's end). Only a placed
            # answer whose look is one of net_cut look_exercises exercises
            # the rule.
            lf, exercises = nc.get('look_field'), nc.get('look_exercises') or ()
            counts, unplaced = {}, 0
            for r in recs:
                res = r.get('result') or {}
                other = res.get(hf)
                if r['kind'] != 'observe' or r.get('volume', res.get('volume')) != vol or other in (None, host0) or not isinstance(res.get(sf), bool):
                    continue
                lo, hi = r.get('from_mono_ns', r['mono_ns']), r['mono_ns']
                if hi < t_cut or (end is not None and lo >= end):
                    continue   # before the cut, or after its holder was stopped or moved: not V3's
                if lo < t_cut or (end is not None and hi >= end):
                    unplaced += 1
                    if serving_obs(r, other):
                        notes.append('%s: V3: %s serving it (observation seq %d) read across the %s: not placed'
                                     % (name, other, r['seq'], 'cut' if lo < t_cut else 'first stop or move of it'))
                    continue
                look = res.get(lf) if lf else None
                look = look if isinstance(look, str) and look else 'untyped'
                counts[look] = counts.get(look, 0) + 1
                if not serving_obs(r, other) or r['seq'] in v3_failed:
                    continue   # no identity serving it: not a second holder
                v3_failed.add(r['seq'])
                f.append('%s: V3: %s serves it (pid %s, start %s; observation seq %d, read %.3f to %.3f s after the cut) while its holder on %s is cut off '
                         'and not observed stopped or moved: two holders' % (name, other, res.get('pid'), res.get('start'), r['seq'], (lo - t_cut) / 1e9, (hi - t_cut) / 1e9, host0))
            notes.append('%s: V3: answers of another host inside the span: %s; %d not placed (across the cut or the span\'s end)'
                         % (name, ', '.join('%d placed %s' % (counts[k], k) for k in sorted(counts)) or 'none placed', unplaced))
            exercised = sum(n for k, n in counts.items() if k in exercises)
            if not exercised:
                why = []
                if counts:
                    why.append('%d placed answer(s) that could not look' % sum(counts.values()))
                if unplaced:
                    why.append('%d answer(s) not placed' % unplaced)
                f.append(Coverage('%s: V3 not exercised: no answer from another host inside the cut (its holder on %s cut off%s)'
                                  % (name, host0, ''.join('; ' + w for w in why))))
        # The cut look's notes in this cut: the pairs it could not ask, and
        # the unsettled volumes on the cut host it did not ask.
        last = uncut[1]['seq'] if uncut is not None else recs[-1]['seq'] + 1
        looked = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'cut_look_note' and ccomp['seq'] < r['seq'] < last]
        unsettled = sorted({r.get('volume') or '?' for r in looked if (r.get('result') or {}).get('intent') == 'unsettled'})
        if unsettled:
            notes.append('cut seq %d: V3: %d unsettled volume(s) on the cut host not asked (%s)' % (cinv['seq'], len(unsettled), ', '.join(unsettled)))
        for r in looked:
            if (r.get('result') or {}).get('intent') != 'unsettled':
                notes.append('cut seq %d, %s: V3: not asked: %s' % (cinv['seq'], r.get('volume') or '?', (r.get('result') or {}).get('why')))
        # V2: host 1 keeps serving through the cut.
        # It needs at least one observation of host 1 stating serving
        # during the cut: with none, the obligation is not exercised. An
        # observation of a cut-off volume inside its V3 span (read before
        # its first stop or move) is V3's, not host 1's: a volume moved to
        # host 1 is host 1's from its move on. Nor is one of a volume whose
        # holder is not known at the cut (its V3 coverage names it): it is
        # not known to be host 1's.
        def v3s(r):
            vol = r.get('volume', (r.get('result') or {}).get('volume'))
            return vol in not_known or (vol in spans and (spans[vol] is None or r.get('from_mono_ns', r['mono_ns']) < spans[vol]))

        # A could_not_look answer whose typed cause (net_cut
        # look_reason_field) is one of look_runner_blind says the runner did
        # not see: coverage, not judged, and not counted as seen; any other
        # cause (owner_changed, status_failed, owner_multiple: the product's), or none, keeps
        # the strict failure. serving_error is never read.
        lf, rf = nc.get('look_field'), nc.get('look_reason_field')
        blind = set(nc.get('look_runner_blind') or ())
        if uncut is not None:
            seen1 = 0
            for r in recs:
                res = r.get('result') or {}
                if r['kind'] == 'observe' and ccomp['seq'] < r['seq'] < uncut[1]['seq'] and res.get(hf) == host1 and isinstance(res.get(sf), bool) \
                        and not v3s(r):
                    vol1 = r.get('volume') or res.get('volume')
                    if res.get(sf) is False and lf and rf and res.get(lf) == nc.get('look_could_not') and res.get(rf) in blind:
                        f.append(Coverage('cut seq %d: V2: host 1\'s answer for %s not judged, the runner could not look (%s %s; observation seq %d)'
                                          % (cinv['seq'], vol1, rf, res.get(rf), r['seq'])))
                        continue
                    seen1 += 1
                    if res.get(sf) is False:
                        f.append('cut seq %d: V2: host 1 not serving %s during the cut (observation seq %d)' % (cinv['seq'], vol1, r['seq']))
            if not seen1:
                f.append(Coverage('cut seq %d: V2: no observation of host 1 stating serving between the cut and the uncut: its continuity not exercised' % cinv['seq']))
    return verdict(f + notes_of(notes), judged=judged) if f else {'verdict': 'PASS', 'judged': judged, 'findings': notes}


def _work(inv, comp):
    """An operation's work interval on the history's clock: its invoke to
    its completion (an open invocation: to the end)."""
    return inv['mono_ns'], (comp['mono_ns'] if comp is not None else float('inf'))


def _wp_cut(name, cls, rd):
    """One measured cut of WP from a reading (answer_pause, observed_cut)."""
    return {'name': name, 'cls': cls, 'ns': rd['pause'], 'sync': rd['sync'], 'sync_why': rd['sync_why'], 'ops': rd['ops']}


def _wp_merge(c, rd, oname, notes):
    """A second reading rd (an observation's, oname) of the same cut c: the
    larger pause, the smaller in-pause sync and the larger count of
    per-candidate operations are judged (never a looser reading than
    either); a difference is noted."""
    ns, sync, ops = rd['pause'], rd['sync'], rd['ops']
    if ns != c['ns']:
        notes.append(Note('%s: its answer says %d ns, %s says %d ns: the larger is judged' % (c['name'], c['ns'], oname, ns)))
        c['ns'] = max(c['ns'], ns)
    if sync is not None and sync != c['sync']:
        if c['sync'] is not None:
            notes.append(Note('%s: its answer says sync %d ns, %s says sync %d ns: the smaller is judged' % (c['name'], c['sync'], oname, sync)))
        c['sync'] = sync if c['sync'] is None else min(c['sync'], sync)
    if ops is not None:
        c['ops'] = ops if c['ops'] is None else max(c['ops'], ops)


def wp(recs):
    """WP, the guest write pause of one cut's barrier less its in-pause
    sync against the product's budget W (see WP above)."""
    budget = getattr(PRODUCT, 'WRITE_PAUSE_BUDGET_NS', None)
    if not isinstance(budget, int) or not all(hasattr(PRODUCT, n) for n in ('WRITE_PAUSE_VERBS', 'GUEST_LOAD_VERBS', 'answer_pause', 'observed_cut')):
        return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['the product names no write-pause budget or reader: WP not judged']}
    rule = getattr(PRODUCT, 'WRITE_PAUSE_RULE', '')
    verbs, loads = tuple(PRODUCT.WRITE_PAUSE_VERBS), tuple(PRODUCT.GUEST_LOAD_VERBS)
    ops_ = operations(recs)
    load_work = {}   # volume -> [(start, end, invoke seq)] of each guest I/O operation
    for inv, comp in ops_:
        if inv['verb'] in loads:
            load_work.setdefault(inv['volume'], []).append(_work(inv, comp) + (inv['seq'],))

    def in_flight(vol, lo, hi):
        return [s for a, b, s in load_work.get(vol, ()) if a < hi and b > lo]

    def throughout(vol, lo, hi):
        return [s for a, b, s in load_work.get(vol, ()) if a <= lo and b >= hi]

    def loaded(seqs):
        return 'under load (guest I/O seq %s in flight)' % ', '.join(map(str, seqs))

    def ops_over(name, cls, ops):
        return ('%s: %s: %d per-candidate operation(s) in the pause (PauseCandidateOps): the pause must do O(1) work'
                % (name, cls, ops))

    cuts, unknown, not_ok, unmeasured_ops = [], [], 0, []
    answered = {}   # volume -> [{start, end, cut: index into cuts or None, cls, name}] of each ok cut operation
    for inv, comp in ops_:
        if inv['verb'] not in verbs:
            continue
        if comp is None or comp['outcome'] != 'ok':
            not_ok += 1
            continue
        vol = inv['volume']
        name = '%s seq %d %s' % (inv['verb'], inv['seq'], vol)
        lo, hi = _work(inv, comp)
        ld = in_flight(vol, lo, hi)
        cls = loaded(ld) if ld else 'idle'
        rd = PRODUCT.answer_pause(comp)
        entry = {'start': lo, 'end': hi, 'cut': None, 'cls': cls, 'name': name}
        if rd['pause'] is None:
            unknown.append(Coverage('%s: ok, its write pause not measured: %s' % (name, rd['pause_why']), 'unknown_unobserved'))
            if rd['ops']:
                unmeasured_ops.append(ops_over(name, cls, rd['ops']))
        else:
            entry['cut'] = len(cuts)
            cuts.append(_wp_cut(name, cls, rd))
        answered.setdefault(vol, []).append(entry)
    notes, prev = [], {}   # prev: volume -> (observation, process, cut seq) of its last reading of the cut count
    for r in recs:
        if r['kind'] != 'observe':
            continue
        oc = PRODUCT.observed_cut(r)
        if oc is None:
            continue
        vol = r['volume']
        proc, seq, rd = oc
        ns = rd['pause']
        p = prev.get(vol)
        prev[vol] = (r, proc, seq)
        if seq == 0 or (p is not None and p[1] == proc and p[2] == seq):
            continue   # no cut yet, or the same cut seen again
        lo = p[0]['mono_ns'] if p is not None else 0
        hi = r['from_mono_ns'] if isinstance(r.get('from_mono_ns'), int) else r['mono_ns']
        oname = 'observation seq %d %s (cut count %d)' % (r['seq'], vol, seq)
        # The operation's cut: the same holder process counted exactly one
        # cut per ok cut operation between the two readings, so the last cut
        # this reading shows is the last of those operations'.
        between = [e for e in answered.get(vol, ()) if e['start'] > lo and e['end'] <= hi]
        if p is not None and proc is not None and p[1] == proc and between and seq - p[2] == len(between):
            e = between[-1]
            if ns is None:
                continue
            if e['cut'] is None:
                e['cut'] = len(cuts)
                cuts.append(_wp_cut('%s (its pause read by %s)' % (e['name'], oname), e['cls'], rd))
                continue
            _wp_merge(cuts[e['cut']], rd, oname, notes)
            continue
        # The count may have risen by more cuts than the answers between the
        # readings and this reading's last cut account for (a capture
        # interval's cuts, or cuts between readings of a new process): each of
        # those is a cut whose pause nobody measured. Never a PASS by silence.
        base = p[2] if p is not None and proc is not None and p[1] == proc else 0
        measured = sum(1 for e in between if e['cut'] is not None)
        # The reading's own last cut counts as a further measurement only when
        # no answered cut lies between the readings: otherwise it may be that
        # answer's cut, already counted (UNKNOWN rather than a false PASS).
        own = 0 if measured else 1
        skipped = (seq - base) - measured - own
        if skipped > 0:
            unknown.append(Coverage('%s: the cut count rose by %d since %s, %d measured by answers and %d by this reading: '
                                    '%d cut(s) whose write pause nobody measured'
                                    % (oname, seq - base, 'observation seq %d' % p[0]['seq'] if base else 'the process start',
                                       measured, own, skipped), 'unknown_unobserved'))
        # A cut no answer measured: it fell between the reading before and
        # this one; under load only when a guest I/O operation was in flight
        # over that whole span, idle only when none touched it.
        ld, whole = in_flight(vol, lo, hi), throughout(vol, lo, hi)
        cls = 'idle' if not ld else (loaded(whole) if whole else 'not placed')
        cname = '%s, a cut after seq %s' % (oname, p[0]['seq'] if p is not None else 'the start')
        if ns is None:
            unknown.append(Coverage('%s: a cut, its write pause not measured: %s' % (oname, rd['pause_why']), 'unknown_unobserved'))
            if rd['ops']:
                unmeasured_ops.append(ops_over(cname, cls, rd['ops']))
            continue
        cuts.append(_wp_cut(cname, cls, rd))
    # Each cut judged: its pause less its in-pause sync (pause-sync) against
    # W; a cut whose sync is not recorded, or longer than its pause, is not
    # judged (never a PASS by subtracting zero).
    over, ops_fail, per_cut, sync_only, no_ops = [], list(unmeasured_ops), [], [], []
    for c in cuts:
        if c['ops'] is None:
            no_ops.append(c['name'])
        elif c['ops'] > 0:
            ops_fail.append(ops_over(c['name'], c['cls'], c['ops']))
        ops_text = ', PauseCandidateOps %d' % c['ops'] if c['ops'] is not None else ''
        if c['sync'] is None:
            c['net'] = None
            unknown.append(Coverage('%s: write pause %d ns, its in-pause sync not recorded (%s): not judged against W, never a PASS by subtracting 0'
                                    % (c['name'], c['ns'], c['sync_why']), 'unknown_unobserved'))
            per_cut.append(Note('%s: %s: pause %d ns, sync not recorded%s' % (c['name'], c['cls'], c['ns'], ops_text)))
            continue
        if c['sync'] > c['ns']:
            c['net'] = None
            unknown.append(Coverage('%s: in-pause sync %d ns longer than its write pause %d ns: the record contradicts itself, not judged'
                                    % (c['name'], c['sync'], c['ns']), 'unknown_unobserved'))
            per_cut.append(Note('%s: %s: pause %d ns, sync %d ns (longer than the pause)%s' % (c['name'], c['cls'], c['ns'], c['sync'], ops_text)))
            continue
        c['net'] = c['ns'] - c['sync']
        per_cut.append(Note('%s: %s: pause %d ns, sync %d ns, pause-sync %d ns%s' % (c['name'], c['cls'], c['ns'], c['sync'], c['net'], ops_text)))
        if c['net'] > budget:
            over.append('%s: %s: write pause %d ns, in-pause sync %d ns, pause-sync %d ns over W = %d ns (%s)'
                        % (c['name'], c['cls'], c['ns'], c['sync'], c['net'], budget, rule))
        elif c['ns'] > budget:
            sync_only.append(Note('%s: %s: total over W by the in-pause sync only: pause %d ns, sync %d ns, pause-sync %d ns (W = %d ns)'
                                  % (c['name'], c['cls'], c['ns'], c['sync'], c['net'], budget)))
    groups = (('idle', [c for c in cuts if c['cls'] == 'idle']),
              ('under load', [c for c in cuts if c['cls'].startswith('under load')]),
              ('not placed (guest I/O in flight over part of the span the cut fell in)', [c for c in cuts if c['cls'] == 'not placed']))
    for label, cs in groups:
        judged_ = [c for c in cs if c['net'] is not None]
        parts = []
        if judged_:
            top = max(judged_, key=lambda c: c['net'])
            parts.append(', max %d ns pause-sync (%s)' % (top['net'], top['name']))
            top = max(judged_, key=lambda c: c['sync'])
            parts.append('; max sync %d ns (%s)' % (top['sync'], top['name']))
        if cs:
            top = max(cs, key=lambda c: c['ns'])
            parts.append('; max pause %d ns (%s)' % (top['ns'], top['name']))
            if len(judged_) < len(cs):
                parts.append('; %d not judged (sync not recorded or longer than the pause)' % (len(cs) - len(judged_)))
        notes.append(Note('%s: %d cut(s)%s' % (label, len(cs), ''.join(parts))))
    if no_ops:
        notes.append(Note('pauseCandidateOps not carried by %d of %d cut(s) (a product build that sends none): per-candidate work '
                          'in the pause not judged for %s%s' % (len(no_ops), len(cuts), ', '.join(no_ops[:3]), ', ...' if len(no_ops) > 3 else '')))
    notes.append(Note('W = %d ns (%s), judged per cut as write pause - in-pause sync; cuts measured: %d; cut operations not ok, not measured: %d'
                      % (budget, rule, len(cuts), not_ok)))
    notes = sync_only + per_cut + notes
    if over or ops_fail:
        return {'verdict': 'FAIL', 'judged': len(cuts), 'findings': over + ops_fail + unknown + notes}
    if not cuts and not unknown:
        return {'verdict': 'UNKNOWN', 'judged': 0,
                'findings': [Coverage('no ok cut carries its write pause (%s): WP not exercised' % ', '.join(verbs))] + notes}
    if unknown:
        return {'verdict': 'UNKNOWN', 'judged': len(cuts), 'findings': unknown + notes}
    gaps = []
    if not groups[0][1]:
        gaps.append(Coverage('no idle cut measured: the idle case not exercised'))
    any_load = sorted(s for w in load_work.values() for _, _, s in w)
    if any_load and not groups[1][1]:
        gaps.append(Coverage('no cut under load measured, though the history holds guest I/O (seq %s%s): the load case not exercised'
                             % (', '.join(map(str, any_load[:5])), ', ...' if len(any_load) > 5 else '')))
    if gaps:
        return {'verdict': 'UNKNOWN', 'judged': len(cuts), 'findings': gaps + notes}
    return {'verdict': 'PASS', 'judged': len(cuts), 'findings': notes}


def _gt_rate(k, n):
    """k of n runs failed, as "k/n failed (r%)"."""
    return '%d/%d failed (%d%%)' % (k, n, int(100.0 * k / n + 0.5)) if n else '0/0 failed'


GT_LISTED_RUNS = 5   # the failing runs a test's finding names one by one


def gt(recs):
    """GT, named product tests run K times each in their own process (see GT above)."""
    need = ('GO_TEST_VERB', 'GO_TEST_RUN_VERB', 'GO_TEST_PASS', 'go_test_tests', 'go_test_run_of', 'go_test_error')
    if not all(hasattr(PRODUCT, n) for n in need):
        return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': [Coverage('the product names no go test reader: GT not judged')]}
    obs = [r for r in recs if r['kind'] == 'observe']
    summaries = [r for r in obs if r['verb'] == PRODUCT.GO_TEST_VERB]
    with_summary = {(r.get('result') or {}).get('group') for r in summaries}
    orphans = {}   # group -> {test: [asked, [runs]]}: run records whose step wrote no summary
    unreadable = []
    for r in obs:
        if r['verb'] != PRODUCT.GO_TEST_RUN_VERB:
            continue
        got = PRODUCT.go_test_run_of(r)
        if got is None:
            unreadable.append(r['seq'])
            continue
        group, test, asked, run = got
        if group in with_summary:
            continue
        t = orphans.setdefault(group, {}).setdefault(test, [asked, []])
        t[0] = max(t[0], asked)
        t[1].append(run)
    steps = []   # (what, why it ran short, [{test, asked, runs, problems}], problems of the record)
    for r in summaries:
        res = r.get('result') or {}
        tests, why = PRODUCT.go_test_tests(r)
        short = ''
        if res.get('build_error'):
            short = 'the test binary did not build: %s' % res['build_error']
        elif res.get('interrupted'):
            short = 'the step was interrupted: %s' % res['interrupted']
        what = 'go_test seq %d (product %s, %s)' % (r['seq'], str(res.get('product_sha', '?'))[:12], res.get('go_version', '?'))
        steps.append((what, short, tests, [why] if why else []))
    for group, tests in sorted(orphans.items(), key=lambda kv: str(kv[0])):
        steps.append(('go_test_run records of step %s' % group,
                      'no go_test summary: the step did not finish, judged from its per-run records',
                      [{'test': name, 'asked': a, 'runs': runs, 'problems': [] if a else ['no count asked']}
                       for name, (a, runs) in sorted(tests.items())], []))
    if unreadable:
        steps.append(('go_test_run records', '', [], ['seq %s cannot be read' % ', '.join(map(str, unreadable))]))
    if not steps:
        return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': [Coverage('no go_test record: GT not exercised')]}
    bad, notes, judged = [], [], 0
    for what, short, tests, problems in steps:
        bad += ['%s: %s' % (what, p) for p in problems]
        for t in tests:
            name, asked, runs = t['test'], t['asked'], t['runs']
            judged += len(runs)
            failing = [x for x in runs if x['outcome'] != PRODUCT.GO_TEST_PASS]
            line = '%s: %s' % (name, _gt_rate(len(failing), len(runs)))
            if failing:
                kinds = {}
                for x in failing:
                    kinds[x['outcome']] = kinds.get(x['outcome'], 0) + 1
                listed = ['run %d %s, %.1f s: %s' % (x['n'], x['outcome'], (x.get('elapsed_ms') or 0) / 1000.0, PRODUCT.go_test_error(x))
                          for x in failing[:GT_LISTED_RUNS]]
                more = '; and %d more' % (len(failing) - GT_LISTED_RUNS) if len(failing) > GT_LISTED_RUNS else ''
                bad.append('%s (%s): %s%s' % (line, ', '.join('%s %d' % kv for kv in sorted(kinds.items())), '; '.join(listed), more))
            else:
                notes.append(Note(line))
            if len(runs) < asked:
                bad.append('%s: ran %d of %d asked%s' % (name, len(runs), asked, ': ' + short if short else ''))
            bad += ['%s: %s' % (name, p) for p in t['problems']]
        if short and not any(len(t['runs']) < t['asked'] for t in tests):
            notes.append(Note('%s: %s' % (what, short)))
        notes.append(Note('%s: %d test(s)' % (what, len(tests))))
    if bad:
        return {'verdict': 'FAIL', 'judged': judged, 'findings': bad + notes}
    return {'verdict': 'PASS', 'judged': judged, 'findings': notes}


UP_READER = ('INSTALL_VERB', 'UPGRADE_CLI', 'UPGRADE_HOLDER', 'UPGRADE_COMMIT_VERBS', 'FINAL_START_STATUSES',
             'UPGRADE_RECORD', 'UPGRADE_VERSION_FIELD', 'record_version', 'newer_version_refusal', 'observed_gen', 'launch_key',
             'RECORD_GEN_FIELD', 'RECORD_WRITER_VERBS',
             'attach_level', 'assigned_level', 'FINALIZE_VERB', 'RETIRE_VERB', 'GATE_CELLS', 'typed_reason', 'BINARY_TOO_OLD',
             'FORMAT_HOSTS_TOO_OLD', 'finalize_refused_hosts',
             'observed_epoch', 'upgrade_pass', 'upgrade_pass_held', 'UPGRADE_PASS_RUNNING', 'UPGRADE_PASS_NONE',
             'UPGRADE_PASS_SEEDED', 'UPGRADE_PASS_COMPARED', 'UPGRADE_PASS_ENDED', 'UPGRADE_PASS_FAILED', 'FRESHNESS_WINDOW_NS')


def upgrade_back(recs):
    """The upgrade scenario's back cell the run header declares
    (upgrade_back: "" for none, gate row 2), or None when not declared."""
    back = None
    for r in recs:
        if r.get('kind') == 'observe' and r.get('verb') == 'run_header':
            b = (r.get('result') or {}).get('upgrade_back')
            if isinstance(b, str):
                back = b
    return back


def upgrade_cell(recs):
    """The upgrade scenario's cell the run header records (upgrade_cell),
    or None."""
    cell = None
    for r in recs:
        if r.get('kind') == 'observe' and r.get('verb') == 'run_header':
            c = (r.get('result') or {}).get('upgrade_cell')
            if isinstance(c, str) and c:
                cell = c
    return cell


def up(recs):
    """UP, the native upgrade v1.0 -> v1.1 and the old build put back (see
    UP above)."""
    if not all(hasattr(PRODUCT, n) for n in UP_READER):
        return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['the product names no upgrade reader: UP not judged']}
    iverb, cli, holder = PRODUCT.INSTALL_VERB, PRODUCT.UPGRADE_CLI, PRODUCT.UPGRADE_HOLDER
    commits, final = tuple(PRODUCT.UPGRADE_COMMIT_VERBS), tuple(PRODUCT.FINAL_START_STATUSES)
    hv, gen_of = PRODUCT.record_version, PRODUCT.observed_gen
    rec, vf = PRODUCT.UPGRADE_RECORD, PRODUCT.UPGRADE_VERSION_FIELD   # the versioned record's name and its version's field, for the findings
    commit_names = ' or '.join(commits)
    obs = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == 'observe' and r.get('volume')]
    if not any(hv(o) is not None for o in obs):
        return {'verdict': 'UNKNOWN', 'judged': 0,
                'findings': [Coverage("no observation records %s (%s's format version): UP not judged" % (vf, rec), 'unknown_unobserved')]}
    ops_ = operations(recs)
    installs = [(r['seq'], (r.get('result') or {}).get('name'), (r.get('result') or {}).get('product_sha'))
                for r in recs if r['kind'] == 'observe' and r.get('verb') == iverb]

    def recorded_build(comp):
        b = (comp.get('result') or {}).get('build') if comp is not None else None
        return b if isinstance(b, str) and b and b != 'unknown' else None

    # The builds: old, the one the run started with (its last ok start
    # before the first install); new, the first other one renamed in.
    first_install = installs[0][0] if installs else float('inf')
    old = None
    for inv, comp in ops_:
        if inv['seq'] < first_install and PRODUCT.launch_key(inv) is not None and comp is not None \
                and comp['outcome'] == 'ok' and recorded_build(comp):
            old = recorded_build(comp)
    shas = []
    for _, _, sha in installs:
        if isinstance(sha, str) and sha and sha not in shas:
            shas.append(sha)
    if old is None and len(shas) == 2:
        old = shas[1]
    new = next((sha for sha in shas if sha != old), None)
    notes, f, unknown, cov = [], [], [], []
    others = [sha for sha in shas if sha not in (old, new)]
    if others:
        unknown.append(Coverage('a third build renamed in (%s): its records not classified old or new' % ', '.join(others), 'unknown_unobserved'))
    back_at = None   # seq of the first install of the old build after one of the new
    seen_new = False
    for seq, _, sha in installs:
        seen_new = seen_new or (new is not None and sha == new)
        if seen_new and old is not None and sha == old:
            back_at = seq
            break
    notes.append(Note('builds: old %s, new %s; back cell: %s' % (old, new, 'from install seq %d' % back_at if back_at else 'none')))

    # The CLI's build at each observation and the installed holder's at
    # each invocation: the last install of that binary before it.
    cli_at, holder_at, cur = {}, {}, {cli: None, holder: None}
    for r in recs:
        if r['kind'] == 'observe' and r.get('verb') == iverb:
            res = r.get('result') or {}
            if res.get('name') in cur:
                cur[res['name']] = res.get('product_sha')
        cli_at[r['seq']], holder_at[r['seq']] = cur[cli], cur[holder]

    def start_build(inv, comp):
        # A start that failed before the runner read the launched
        # executable records no build: the installed holder is the one it ran.
        b = recorded_build(comp)
        return b if b is not None else holder_at.get(inv['seq'])

    versions = {}   # volume -> [(seq, version)] of each readable record with its version
    for o in obs:
        v = hv(o)
        if v is not None:
            versions.setdefault(o['volume'], []).append((o['seq'], v))

    def version_before(vol, seq):
        last = None
        for s, v in versions.get(vol, ()):
            if s >= seq:
                break
            last = (s, v)
        return last

    starts = []   # (volume, invoke, complete) of each holder start
    for inv, comp in ops_:
        k = PRODUCT.launch_key(inv)
        if k is not None and k[1] == holder:
            starts.append((k[0], inv, comp))
    judged = [0, 0, 0, 0, 0]

    hg_field, hw_verbs = PRODUCT.RECORD_GEN_FIELD, tuple(PRODUCT.RECORD_WRITER_VERBS)

    def as_int(x):
        try:
            return int(x)
        except (TypeError, ValueError):
            return None

    def record_writers(vol, a, b):
        """(kind, invoke, complete, build) of each writer of vol's versioned
        record between observations a and b (see rule 1's start allowance):
        a holder start, or an ok operation of a verb the product declares a
        writer of the record (RECORD_WRITER_VERBS: a returned gen alone is no
        evidence of a write), whose answer either has no gen field or shows
        the gen above the highest seen before it (a's, or an earlier writer's
        in the bracket)."""
        out = [('start', i, c, start_build(i, c)) for v, i, c in starts if v == vol and a['seq'] < i['seq'] < b['seq']]
        seen = as_int(gen_of(a))
        for i, c in ops_:
            if i.get('volume') != vol or not a['seq'] < i['seq'] < b['seq'] or PRODUCT.launch_key(i) is not None \
                    or i['verb'] not in hw_verbs or c is None or c['seq'] > b['seq'] or c['outcome'] != 'ok':
                continue
            res = c.get('result') or {}
            if hg_field in res:
                hg = as_int(res.get(hg_field))
                if hg is None or seen is None or hg <= seen:
                    continue
                seen = hg
            out.append((i['verb'], i, c, cli_at.get(i['seq'])))
        return out

    # The cluster's format level at a record: the product reader's
    # format_levels, built once (format_level_at, when a product names one,
    # takes its place).
    if hasattr(PRODUCT, 'format_level_at'):
        level_at = PRODUCT.format_level_at
    elif hasattr(PRODUCT, 'format_levels'):
        _levels = PRODUCT.format_levels(recs)
        level_at = lambda _recs, seq: _levels(seq)[0]
    else:
        level_at = None

    def eligible(w):
        _, i, c, build = w
        return (c is None or c['outcome'] != 'refused') and (new is None or build != old)

    # 1. The version never decreases, and rises at a commit.
    by_vol = {}
    for o in obs:
        if hv(o) is not None:
            by_vol.setdefault(o['volume'], []).append(o)
    for vol, seq_ in sorted(by_vol.items()):
        for a, b in zip(seq_, seq_[1:]):
            va, vb = hv(a), hv(b)
            judged[0] += 1
            if vb < va:
                f.append('%s: %s decreased from %d (observation seq %d) to %d (observation seq %d)' % (vol, vf, va, a['seq'], vb, b['seq']))
                continue
            if vb == va:
                continue
            inside = [(i, c) for i, c in ops_ if i['verb'] in commits and i.get('volume') == vol and a['seq'] < i['seq'] < b['seq']]
            okc = [i['seq'] for i, c in inside if c is not None and c['seq'] < b['seq'] and c['outcome'] == 'ok']
            unk = [i['seq'] for i, c in inside if c is None or c['seq'] > b['seq'] or c['outcome'] == 'unknown']
            sts = [i['seq'] for v, i, _ in starts if v == vol and a['seq'] < i['seq'] < b['seq']]
            rise = '%s: %s rose %d -> %d between observations seq %d and %d' % (vol, vf, va, vb, a['seq'], b['seq'])
            if not okc and unk:
                unknown.append(Coverage('%s, bracketing only the unknown commit seq %s: not placed' % (rise, ', '.join(map(str, unk))), 'unknown_unobserved'))
            elif not okc and va == 0 and vb == 1 and any(eligible(w) for w in record_writers(vol, a, b)):
                # HEAD's version is the layout's format version: any HEAD
                # writer may raise it 0 -> 1 while the cluster format level is
                # 1. A HEAD writer in the bracket is a holder start, an ok
                # operation whose answer shows HEAD's gen advanced over a's, or
                # (an answer without that field) an ok operation of a verb that
                # writes HEAD. A candidate is one not refused and not the old
                # build of an upgrade (a start's build; another operation's,
                # the CLI's then); in an upgrade only a known new build is a
                # known writer, and an unknown build never makes a note. The
                # level is the product reader's (format_level_at) at the
                # writer's own invoke and completion: 1 or more at both a note;
                # 0 at both for every known writer a FAIL (a later finalize
                # does not cover it); otherwise (changing, not shown) UNKNOWN.
                hw = record_writers(vol, a, b)
                cands = [w for w in hw if eligible(w)]
                writers = [w for w in cands if new is None or w[3] == new]
                across = ', '.join('%s seq %d' % (k, i['seq']) for k, i, _, _ in hw)
                lv = level_at
                if not writers:
                    unknown.append(Coverage('%s across %s: the only %s writer that may have written it (%s) is of a build that is not known, so not placed'
                                            % (rise, across, rec, ', '.join('%s seq %d' % (k, i['seq']) for k, i, _, _ in cands)), 'unknown_unobserved'))
                    continue
                levels = [((lv(recs, i['seq']), lv(recs, c['seq']) if c is not None else None) if lv else (None, None)) for _, i, c, _ in writers]   # a writer with no completion has no second stamp: never a note or a level-0 FAIL
                ws = ', '.join('%s seq %d' % (k, i['seq']) for k, i, _, _ in writers)
                if any(a_ is not None and z is not None and a_ >= 1 and z >= 1 for a_, z in levels):
                    notes.append(Note('%s across %s: a %s writer may write %s at its format version (0 -> 1, cluster format level 1 or more during %s)'
                                      % (rise, across, rec, rec, ws)))
                elif all(a_ == 0 and z == 0 for a_, z in levels):
                    f.append('%s across %s at cluster format level 0 (during %s): a %s writer may raise %s\'s format version only at level 1'
                             % (rise, across, ws, rec, rec))
                else:
                    unknown.append(Coverage('%s across %s: a %s writer may write %s at its format version (0 -> 1) only at cluster format level 1; '
                                            'the cluster format level is %s (during %s), so not placed'
                                            % (rise, across, rec, rec,
                                               'not recorded' if not lv or all(a_ is None and z is None for a_, z in levels) else 'changing', ws), 'unknown_unobserved'))
            elif not okc and sts:
                f.append('%s across start seq %s with no ok %s of %s between: %s turned version %d at a start'
                         % (rise, ', '.join(map(str, sts)), commit_names, vol, rec, vb))
            elif not okc:
                f.append('%s with no ok %s of %s between observations seq %d and %d' % (rise, commit_names, vol, a['seq'], b['seq']))
            elif sts and not any(c > max(sts) for c in okc):
                unknown.append(Coverage('%s across commit seq %s then start seq %s: not placed'
                                        % (rise, ', '.join(map(str, okc)), ', '.join(map(str, sts))), 'unknown_unobserved'))
            else:
                notes.append(Note('%s, at commit seq %s' % (rise, ', '.join(map(str, okc)))))

    # 1b. A record the new build commits follows the level its holder
    # attached at: an ok commit of a volume whose serving holder is the new
    # build, after which the record's gen advanced, leaves it at version 1
    # or later when that holder attached at format level 1, and at version 0
    # when it attached at level 0 (not behind a version-1 record). The level
    # is the one an observation of that holder recorded (attach_level),
    # between its start and the reading after the commit; none recorded is
    # UNKNOWN, never PASS.
    def serving_start(vol, seq):
        s_ = None
        for v, i, c in starts:
            if v == vol and i['seq'] < seq and c is not None and c['outcome'] == 'ok':
                s_ = (i, c)
        return s_

    def recorded_levels(vol, after, until):
        """The attach levels observations of vol recorded in (after, until]."""
        return [(o['seq'], PRODUCT.attach_level(o)) for o in obs
                if o['volume'] == vol and after < o['seq'] <= until and PRODUCT.attach_level(o) is not None]
    level_commits = [0, 0]   # commits judged at level 0, at level 1
    if new is not None:
        for inv, comp in ops_:
            vol = inv.get('volume')
            if inv['verb'] not in commits or not vol or comp is None or comp['outcome'] != 'ok':
                continue
            st = serving_start(vol, inv['seq'])
            if st is None or start_build(*st) != new:
                continue
            seq_ = by_vol.get(vol, [])
            a = next((o for o in reversed(seq_) if o['seq'] < inv['seq']), None)
            b = next((o for o in seq_ if o['seq'] > comp['seq']), None)
            if a is None or b is None or gen_of(a) is None or gen_of(b) is None or gen_of(b) <= gen_of(a):
                continue
            if any(v == vol and comp['seq'] < i['seq'] < b['seq'] for v, i, _ in starts):
                continue   # a start between the commit and the reading: the reading is not the commit's alone
            what = ('%s: %s seq %d by the new build advanced %s gen %d -> %d (observations seq %d, %d) and left %s %d'
                    % (vol, inv['verb'], inv['seq'], rec, gen_of(a), gen_of(b), a['seq'], b['seq'], vf, hv(b)))
            lv = recorded_levels(vol, st[1]['seq'], b['seq'])
            if not lv:
                unknown.append(Coverage('%s: no observation of its holder (started seq %d) records the format level it attached at: not judged'
                                        % (what, st[0]['seq']), 'unknown_unobserved'))
                continue
            if len({x for _, x in lv}) > 1:
                unknown.append(Coverage('%s: the observations of its holder record different attach levels (%s): not judged'
                                        % (what, ', '.join('%s at seq %d' % (x, q) for q, x in lv)), 'unknown_unobserved'))
                continue
            judged[0] += 1
            (lq, (level, behind)) = lv[0]
            if behind:
                notes.append(Note('%s: its holder attached at level 0 behind a version-1 %s (observation seq %d)' % (what, rec, lq)))
            elif level >= 1:
                level_commits[1] += 1
                if hv(b) < 1:
                    f.append('%s: its holder attached at format level %d (observation seq %d): a %s committed at level 1 is not version 1'
                             % (what, level, lq, rec))
            else:
                level_commits[0] += 1
                if hv(b) != 0:
                    f.append('%s: its holder attached at format level 0 (observation seq %d): a %s committed at level 0 is not version 0'
                             % (what, lq, rec))

    # 4b. No version-1 record without the gate: on a volume the old build
    # started first, the first version-1 reading follows an ok finalize.
    fins = [(i, c) for i, c in ops_ if i['verb'] == PRODUCT.FINALIZE_VERB]
    gated = any(PRODUCT.attach_level(o) is not None for o in obs)
    for vol, seq_ in sorted(by_vol.items()):
        first_ok = next(((i, c) for v, i, c in starts if v == vol and c is not None and c['outcome'] == 'ok'), None)
        if first_ok is None or old is None or start_build(*first_ok) != old:
            continue
        rise = next((o for o in seq_ if hv(o) >= 1), None)
        if rise is None:
            continue
        judged[0] += 1
        before = [(i, c) for i, c in fins if i['seq'] < rise['seq']]
        okf = [i['seq'] for i, c in before if c is not None and c['seq'] < rise['seq'] and c['outcome'] == 'ok']
        what = '%s: %s %d at observation seq %d' % (vol, vf, hv(rise), rise['seq'])
        if okf:
            notes.append(Note('%s, after the ok finalize seq %d' % (what, okf[0])))
        elif before:
            unknown.append(Coverage('%s: no ok finalize before it, finalize seq %s answered %s: whether the format moved without the gate is not known'
                                    % (what, ', '.join(str(i['seq']) for i, _ in before),
                                       ', '.join((c['outcome'] if c is not None and c['seq'] < rise['seq'] else 'nothing') for _, c in before)),
                                    'unknown_unobserved'))
        elif not gated:
            unknown.append(Coverage('%s: no finalize before it, and no observation records a new-build holder\'s attach level '
                                    '(a build before the format gate): not judged' % what, 'unknown_unobserved'))
        else:
            f.append('%s with no ok finalize before it: the format moved without the gate' % what)

    cell = upgrade_cell(recs)
    pass_rows(obs, ops_, starts, start_build, new, commits, cell, f, unknown, cov, notes)
    gate = cell in PRODUCT.GATE_CELLS
    if gate:
        gate_rows(recs, ops_, obs, starts, start_build, old, new, cell, level_commits, f, unknown, cov, notes)

    # Items 2-5 are the back cell's: a gate cell (rolling, finalize) puts
    # no old build back after the new one, and is judged by its own rows.
    if not gate:
        # 2. The old CLI on a newer record: the typed newer-version refusal.
        unclassified = 0
        for o in obs:
            last = version_before(o['volume'], o['seq'])
            if last is None or last[1] < 1:
                continue
            if cli_at.get(o['seq']) is None:
                unclassified += 1
                continue
            if old is None or cli_at[o['seq']] != old:
                continue
            judged[1] += 1
            vol, n = o['volume'], PRODUCT.newer_version_refusal(o)
            where = '%s: observation seq %d by the old CLI (%s %s), %s version %d at observation seq %d' % (vol, o['seq'], cli, old, rec, last[1], last[0])
            se = (o.get('result') or {}).get('show_error')
            if n is not None:
                if n != last[1]:
                    notes.append(Note('%s: refused as newer, naming version %d' % (where, n)))
            elif gen_of(o) is not None:
                f.append('%s: read %s gen %d: the old build read a newer %s' % (where, rec, gen_of(o), rec))
            elif isinstance(se, dict):
                f.append('%s: answered code %r message %r: not the newer-version refusal' % (where, se.get('code'), se.get('message')))
            else:
                unknown.append(Coverage('%s: answered neither a %s nor an error' % (where, rec), 'unknown_unobserved'))
        if unclassified:
            notes.append(Note('observations of a version-1 %s by a CLI whose build no install names: %d, not judged' % (rec, unclassified)))

        # The old build's starts, classified by typed evidence (item 4's
        # level of each earlier new-build start on that server): on a newer
        # record or a v1.1 local store (it must refuse: items 3, 4), after
        # a new-build start whose level the history does not tell
        # (UNKNOWN), or after new-build starts at level 0 only, the record
        # still version 0: a rollback (item 4r, it must serve).
        # The level a new-build start attached at: what an observation of
        # that start records (until the volume's next start), else 1 when
        # an ok finalize answered before it; None when the history does
        # not tell.
        def start_level(vol, inv, comp):
            nxt = min((i2['seq'] for v2, i2, _ in starts if v2 == vol and i2['seq'] > inv['seq']), default=float('inf'))
            seen = [o for o in obs if o['volume'] == vol and comp['seq'] < o['seq'] < nxt]
            al = {PRODUCT.attach_level(o) for o in seen if PRODUCT.attach_level(o) is not None}
            if len(al) == 1:
                level, behind = al.pop()
                return (1, 'observation of its attach level') if level >= 1 or behind else (0, 'observation of its attach level')
            asl = {PRODUCT.assigned_level(o) for o in seen if PRODUCT.assigned_level(o) is not None}
            if not al and len(asl) == 1:
                return (min(asl.pop(), 1), 'observation of its assigned level')
            okf = next((i['seq'] for i, c in fins if c is not None and c['outcome'] == 'ok' and c['seq'] < inv['seq']), None)
            if okf is not None:
                return 1, 'the ok finalize seq %d before it' % okf
            return None, None
        server_of, stores, classed = {}, {}, []   # stores: (volume, server) -> [(seq, level, why)] of the new build's ok starts
        for vol, inv, comp in starts:
            args = inv.get('args') or {}
            if inv['verb'] == 'attach':
                server_of[vol] = args.get('server')
            server = server_of.get(vol)
            b = start_build(inv, comp)
            last, made = version_before(vol, inv['seq']), list(stores.get((vol, server), []))
            if b == new and new is not None and comp is not None and comp['outcome'] == 'ok':
                stores.setdefault((vol, server), []).append((inv['seq'],) + start_level(vol, inv, comp))
            newer = last is not None and last[1] >= 1
            v11 = next((m for m in made if m[1] == 1), None)
            untold = next((m for m in made if m[1] is None), None)
            if newer:
                kind, why = 'refuse', '%s version %d (observation seq %d)' % (rec, last[1], last[0])
            elif v11 is not None:
                kind, why = 'refuse', 'a v1.1 local store on %s (the new build attached it at format level 1 at start seq %d: %s)' % (server, v11[0], v11[2])
            elif untold is not None:
                kind, why = 'untold', untold
            elif made:
                kind, why = 'rollback', made
            else:
                continue
            if b is None and back_at is not None and inv['seq'] > back_at:
                unknown.append(Coverage('%s: start seq %d (%s) on %s: its build is not recorded'
                                        % (vol, inv['seq'], inv['verb'], why if kind == 'refuse' else 'a local store of the new build'), 'unknown_unobserved'))
                continue
            if old is None or b != old:
                continue
            classed.append((vol, inv, comp, server, kind, why))
        refuse_vols = {v for v, i, c, srv, k, w in classed if k == 'refuse'}
        rollback_vols = {v for v, i, c, srv, k, w in classed if k == 'rollback'}

        # 3. Zero writes by the old build, on the volumes where it must
        # refuse (a rollback serves, and may write: item 4r).
        old_vols = sorted({v for v, i, c in starts if back_at is not None and i['seq'] > back_at and start_build(i, c) == old}
                          - (rollback_vols - refuse_vols))
        reinstall = next((s for s, name, sha in installs if back_at is not None and s > back_at and name == cli and sha == new), None)
        for vol in old_vols:
            pre = None
            for o in obs:
                if o['volume'] == vol and o['seq'] < back_at and new is not None and cli_at.get(o['seq']) == new and gen_of(o) is not None:
                    pre = o
            nstart = next((i['seq'] for v, i, c in starts if v == vol and i['seq'] > back_at and start_build(i, c) == new), None)
            post = next((o for o in obs if reinstall is not None and o['volume'] == vol and o['seq'] > reinstall
                         and cli_at.get(o['seq']) == new and gen_of(o) is not None), None)
            not_cmp = "%s: %s gen across the old build's attempts not compared: " % (vol, rec)
            if pre is None:
                unknown.append(Coverage(not_cmp + 'no observation by the new CLI before the old build was installed (seq %d)' % back_at, 'unknown_unobserved'))
            elif reinstall is None:
                unknown.append(Coverage(not_cmp + 'the new CLI was not installed again after the old build (seq %d)' % back_at, 'unknown_unobserved'))
            elif post is None or (nstart is not None and nstart < post['seq']):
                unknown.append(Coverage(not_cmp + "no observation by the new CLI between its reinstall (seq %d) and the new build's start of %s (seq %s)"
                                        % (reinstall, vol, nstart if nstart is not None else 'none'), 'unknown_unobserved'))
            else:
                judged[2] += 1
                if gen_of(pre) != gen_of(post):
                    f.append("%s: %s gen changed across the old build's attempts: gen %d at observation seq %d (before the old install, seq %d), "
                             "gen %d at observation seq %d (after the new CLI's reinstall, seq %d)"
                             % (vol, rec, gen_of(pre), pre['seq'], back_at, gen_of(post), post['seq'], reinstall))
                else:
                    notes.append(Note("%s: %s gen %d unchanged across the old build's attempts (observations seq %d and %d)"
                                      % (vol, rec, gen_of(pre), pre['seq'], post['seq'])))

        # 4. The old holder's start on a newer record or a v1.1 local store.
        for vol, inv, comp, server, kind, why in classed:
            if kind == 'untold':
                unknown.append(Coverage('%s: start seq %d (%s) of the old build on %s after the new build\'s start seq %d, whose format level '
                                        'the history does not tell (no observation of its level, no ok finalize before it): '
                                        'whether its local store is v1.1 is not known' % (vol, inv['seq'], inv['verb'], server, why[0]),
                                        'unknown_unobserved'))
                continue
            if kind != 'refuse':
                continue
            judged[3] += 1
            name = '%s: start seq %d (%s) of the old build on %s' % (vol, inv['seq'], inv['verb'], why)
            res = (comp.get('result') or {}) if comp is not None else {}
            st = res.get('exit_status')
            if comp is not None and comp['outcome'] == 'ok':
                f.append('%s: the old holder served (outcome ok)' % name)
            elif comp is not None and comp['outcome'] == 'refused':
                notes.append(Note('%s: refused: never served' % name))
            elif isinstance(st, int) and not isinstance(st, bool):
                # The design (docs/releases/v1.1.md): a v1.0.x holder refuses
                # the volume and writes nothing, exiting with a status its unit
                # treats as retryable (75 at the grant gate, 1 at the store
                # marker); v1.1's own final exits (FINAL_START_STATUSES) do not
                # apply to it. The exit alone does not show it never served:
                # the observations bracketing it must show nothing changed.
                effect, why = start_effect(recs, ops_, inv, comp)
                if effect == 'none':
                    notes.append(Note('%s: exited with exit status %d, %s: never served%s'
                                      % (name, st, why, ' (a final refusal)' if st in final else ' (retryable: its unit restarts it until its start limit)')))
                elif effect == 'changed':
                    f.append('%s: exited with exit status %d, but took effect before it exited: %s' % (name, st, why))
                else:
                    unknown.append(Coverage('%s: exited with exit status %d; whether it took effect is not known: %s' % (name, st, why), 'unknown_unobserved'))
            else:
                unknown.append(Coverage('%s: no exit status recorded: whether it never served is not known' % name, 'unknown_unobserved'))

        # 4r. A rollback at level 0: the old build started again on a store
        # the new build attached at level 0 only, the record version 0. It
        # must serve: the start ok; the old CLI's observations of the volume
        # read the record (no newer-version refusal, no other error); every
        # read after the start returns an acknowledged content (the replay
        # C1 judges by). Exercised: an ok start, a record the old CLI read,
        # and a matching read after it.
        rollback_cov = []
        if any(k == 'rollback' for _, _, _, _, k, _ in classed):
            _, events, _ = replay(recs)
        for vol, inv, comp, server, kind, made in classed:
            if kind != 'rollback':
                continue
            name = ('%s: start seq %d (%s) of the old build on %s after the new build attached it at format level 0 only (start seq %s): a rollback'
                    % (vol, inv['seq'], inv['verb'], server, ', '.join(str(m[0]) for m in made)))
            if comp is None or comp['outcome'] == 'unknown':
                unknown.append(Coverage('%s: its answer is unknown' % name, 'unknown_unobserved'))
                continue
            if comp['outcome'] != 'ok':
                f.append('%s: answered %s: the old build must serve the v1.0 store the new build left at level 0' % (name, comp['outcome']))
                continue
            read_ok, cli_ok = 0, 0
            for o in obs:
                if o['volume'] != vol or back_at is None or o['seq'] <= back_at or cli_at.get(o['seq']) != old:
                    continue
                last = version_before(vol, o['seq'])
                if last is not None and last[1] >= 1:
                    continue
                if PRODUCT.newer_version_refusal(o) is not None:
                    f.append('%s: observation seq %d by the old CLI refused the version-0 %s as newer' % (name, o['seq'], rec))
                elif gen_of(o) is not None:
                    cli_ok += 1
                else:
                    se = (o.get('result') or {}).get('show_error')
                    if isinstance(se, dict):
                        f.append('%s: observation seq %d by the old CLI answered code %r message %r: it must read the version-0 %s'
                                 % (name, o['seq'], se.get('code'), se.get('message'), rec))
            for ev in events:
                if ev[0] != 'read' or ev[1].get('volume') != vol or ev[1]['seq'] < comp['seq']:
                    continue
                got = (ev[2].get('result') or {}).get('sha256')
                if got not in ev[3]:
                    f.append('%s: read lba %s seq %d after it returned %s, not an acknowledged content (%s)'
                             % (name, ev[1]['args'].get('lba'), ev[1]['seq'], got, sorted(ev[3])))
                else:
                    read_ok += 1
            if cli_ok and read_ok:
                judged[4] += 1
                notes.append(Note('%s: served; the old CLI read the version-0 %s (%d observation(s)); %d read(s) after it match' % (name, rec, cli_ok, read_ok)))
            else:
                rollback_cov.append(Coverage('the rollback at level 0 (item 4r) not exercised: %s: %s' % (
                    name, 'no observation by the old CLI that read the record' if not cli_ok else 'no read after it')))

        # 5. Never PASS by absence: an item with nothing to judge is not
        # exercised, unless the history's typed evidence makes it not
        # applicable: after a rollback at level 0 (item 4r judged) with no
        # newer record and no v1.1 local store, items 2, 3 and 4 have
        # nothing to refuse.
        level0 = judged[4] > 0 and not refuse_vols
        untold_any = any(k == 'untold' for _, _, _, _, k, _ in classed)
        items = (('the newer-version refusal (item 2)', 1, 'no observation by the old CLI of a volume whose %s was version 1 or more' % rec, ()),
                 ('zero writes by the old build (item 3)', 2, 'no volume the old build started after it was installed again', ('%s gen across' % rec,)),
                 ("the old holder's start answer (item 4)", 3, 'no start of the old build on a newer %s or a v1.1 local store' % rec, ('of the old build on', 'its build is not recorded')))
        declared_none = upgrade_back(recs) == ''
        for label, i, none, owns in items:
            if back_at is None and declared_none:
                notes.append(Note('%s not applicable: the run declares no back cell (run header upgrade_back "", gate row 2)' % label))
            elif back_at is None:
                cov.append(Coverage('%s not exercised: no back cell (no install of the old build after the new one)' % label))
            elif not judged[i] and level0:
                notes.append(Note('%s not applicable at level 0: the old build came back on what the new build left at level 0 (item 4r)' % label))
            elif not judged[i] and untold_any and not refuse_vols:
                unknown.append(Coverage('%s not judged: the format level of the new build\'s start before the old build came back is not told, '
                                        'so whether there is anything to refuse is not known' % label, 'unknown_unobserved'))
            elif not judged[i] and not any(o in u for o in owns for u in unknown):
                cov.append(Coverage('%s not exercised: %s' % (label, none)))
        cov.extend(rollback_cov)
    n = sum(judged)
    notes.append(Note('judged: %d version step(s), %d old-CLI observation(s), %d volume(s) across the old attempts, %d old start(s), %d rollback(s) at level 0' % tuple(judged)))
    if f:
        return {'verdict': 'FAIL', 'judged': n, 'findings': f + unknown + cov + notes}
    if cov:
        return {'verdict': 'FAIL', 'judged': n, 'findings': cov + unknown + notes}
    if unknown:
        return {'verdict': 'UNKNOWN', 'judged': n, 'findings': unknown + notes}
    return {'verdict': 'PASS', 'judged': n, 'findings': notes}


def pass_rows(obs, ops_, starts, start_build, new, commits, cell, f, unknown, cov, notes):
    """UP 1c: the store upgrade's compare pass follows the attach level
    (see UP above)."""
    ps = PRODUCT.upgrade_pass
    if new is None:
        return
    # Each ok start of the new build: (volume, its complete's seq, the
    # volume's next start's invoke seq).
    spans = []
    for v, i, c in starts:
        if c is None or c['outcome'] != 'ok' or start_build(i, c) != new:
            continue
        nxt = min((i2['seq'] for v2, i2, _ in starts if v2 == v and i2['seq'] > i['seq']), default=float('inf'))
        spans.append((v, c['seq'], nxt, i['seq']))

    def span_of(vol, seq):
        return next((s for s in reversed(spans) if s[0] == vol and s[1] < seq < s[2]), None)

    def in_span(sp):
        return [o for o in obs if o['volume'] == sp[0] and sp[1] < o['seq'] < sp[2]]

    def level_of(sp):
        lv = {PRODUCT.attach_level(o) for o in in_span(sp) if PRODUCT.attach_level(o) is not None}
        return lv.pop() if len(lv) == 1 else None
    ran = {'seeded': 0, 'compared': 0}
    for o in obs:
        st = ps(o)
        if st is None:
            continue
        al = PRODUCT.attach_level(o)
        if st == PRODUCT.UPGRADE_PASS_FAILED:
            f.append('%s: observation seq %d shows the upgrade compare pass failed (%s)'
                     % (o['volume'], o['seq'], ((o['result'].get('chunk_stats') or {}).get('UpgradePass') or {}).get('Outcome')))
        if al == (0, False) and st not in PRODUCT.UPGRADE_PASS_NONE:
            f.append('%s: observation seq %d shows its holder attached at format level 0 with the upgrade compare pass %s: '
                     'at level 0 the store is not upgraded and no pass runs' % (o['volume'], o['seq'], st))
        if al is not None and al[0] >= 1 and not al[1] and span_of(o['volume'], o['seq']) is not None:
            if st == PRODUCT.UPGRADE_PASS_SEEDED:
                ran['seeded'] += 1
            elif st in PRODUCT.UPGRADE_PASS_COMPARED:
                ran['compared'] += 1
    held = 0
    for inv, comp in ops_:
        vol = inv.get('volume')
        if inv['verb'] not in commits or not vol or comp is None:
            continue
        sp = span_of(vol, inv['seq'])
        if sp is None:
            continue
        seen = [o for o in in_span(sp) if ps(o) is not None]
        before = next((o for o in reversed(seen) if o['seq'] < inv['seq']), None)
        after = next((o for o in seen if o['seq'] > comp['seq']), None)
        what = '%s: %s seq %d' % (vol, inv['verb'], inv['seq'])
        if comp['outcome'] == 'ok':
            if after is not None and ps(after) == PRODUCT.UPGRADE_PASS_RUNNING:
                f.append('%s answered ok, and observation seq %d after it shows the upgrade compare pass running: '
                         'a commit while the pass runs' % (what, after['seq']))
            continue
        if not PRODUCT.upgrade_pass_held(comp):
            continue
        held += 1
        lv = level_of(sp)
        if lv == (0, False):
            f.append('%s was held by the upgrade compare pass (in_progress), its holder attached at format level 0 '
                     '(started seq %d): no pass runs at level 0' % (what, sp[3]))
        elif before is not None and ps(before) in PRODUCT.UPGRADE_PASS_ENDED:
            f.append('%s was held by the upgrade compare pass (in_progress) after observation seq %d showed it %s'
                     % (what, before['seq'], ps(before) or 'never prepared'))
        elif before is None and after is None:
            unknown.append(Coverage('%s was held by the upgrade compare pass (in_progress): no observation of its holder '
                                    '(started seq %d) shows the pass: not judged' % (what, sp[3]), 'unknown_unobserved'))
        else:
            notes.append(Note('%s held by the upgrade compare pass (in_progress)' % what))
    if cell == 'clean' and not ran['seeded']:
        cov.append(Coverage('row 2 (clean) not exercised: no observation of a holder attached at format level 1 shows the seeded upgrade'))
    if cell == 'unclean' and not ran['compared']:
        cov.append(Coverage('row 2 (unclean) not exercised: no observation of a holder attached at format level 1 shows the upgrade compare pass running or done'))
    notes.append(Note('1c: %d observation(s) at level 1 with the seeded upgrade, %d with the compare pass; %d commit(s) held by it'
                      % (ran['seeded'], ran['compared'], held)))


def gate_rows(recs, ops_, obs, starts, start_build, old, new, cell, level_commits, f, unknown, cov, notes):
    """UP's rows of the format gate (cells rolling and finalize; see UP
    above): row 5 before the first finalize that may have raised the level,
    row 6 from it (cell finalize)."""
    hv, gen_of = PRODUCT.record_version, PRODUCT.observed_gen
    fin_verb, retire_verb = PRODUCT.FINALIZE_VERB, PRODUCT.RETIRE_VERB
    holder = PRODUCT.UPGRADE_HOLDER
    commits = tuple(PRODUCT.UPGRADE_COMMIT_VERBS)
    big = float('inf')

    def text_of(comp):
        res = (comp or {}).get('result') or {}
        return ' '.join(str(res[k]) for k in ('detail', 'reason') if isinstance(res.get(k), str))

    # Each holder start with the server it ran on (an attach names it; a
    # restart runs where the volume's last attach did) and its build.
    server_of, ext = {}, []
    for vol, inv, comp in starts:
        if inv['verb'] == 'attach':
            server_of[vol] = (inv.get('args') or {}).get('server')
        ext.append((vol, inv, comp, server_of.get(vol), start_build(inv, comp)))
    # The master's starts: every launch whose process is not a holder.
    # The master's starts: every launch whose process is not a holder that
    # answered ok (a proven new incarnation); a refused or unknown restart
    # proves none, and keeps whatever the master held.
    master_starts = [i['seq'] for i, c in ops_ if PRODUCT.launch_key(i) is not None and PRODUCT.launch_key(i)[1] != holder
                     and c is not None and c['outcome'] == 'ok']
    # The master's restarts answered unknown (or never): each may have
    # installed a new master with no reports, or not.
    master_uncertain = [i['seq'] for i, c in ops_ if PRODUCT.launch_key(i) is not None and PRODUCT.launch_key(i)[1] != holder
                        and (c is None or c['outcome'] == 'unknown')]
    retires = [(i['seq'], (i.get('args') or {}).get('server')) for i, c in ops_
               if i['verb'] == retire_verb and c is not None and c['outcome'] == 'ok']

    def old_servers(seq):
        """The servers registered at seq whose latest holder start before
        it (any answer but a refusal) ran the old build: an old binary, to
        the master a host that does not read level 1 (it reports level 0,
        or nothing once its process is gone). A server retired after that
        start, and after the master's last start before seq (a start
        imports the cluster spec, registering every host again), is not
        registered."""
        latest = {}
        for vol, inv, comp, server, build in ext:
            if server and inv['seq'] < seq and not (comp is not None and comp['outcome'] == 'refused'):
                latest[server] = (inv['seq'], build)
        last_master = max([m for m in master_starts if m < seq], default=0)
        out = set()
        for server, (s0, build) in latest.items():
            if old is None or build != old:
                continue
            if any(r_server == server and max(s0, last_master) < r_seq < seq for r_seq, r_server in retires):
                continue
            out.add(server)
        return out

    window = PRODUCT.FRESHNESS_WINDOW_NS

    def finalize_blockers(seq):
        """The servers that block a finalize invoked at seq, by the
        history, as (definite, maybe). The product (finalizeCheck,
        INV-FMT-FINALIZE-001) blocks only on a FRESH report below level 1
        of a process holding a volume; a held volume with no report or a
        stale one, a host with no report and an old process holding nothing
        are listed and do not block. A report is fresh for the freshness
        window after the process's last heartbeat (FRESHNESS_WINDOW_NS).
        Per volume, its old-build holder processes:
        - an ok old-build start whose process the history does not end
          runs and reports level 0 fresh: definite when the start lies
          after the master's last start (it got its assignment from that
          master, which so holds its report); a master started since holds
          no report of it until its next heartbeat, and no typed record
          shows that report arriving: maybe;
        - such a process ended (an ok kill, stop, move, forced move that is
          not a dry run, delete, or a later ok start of the volume) stops
          reporting at the end's completion: maybe while the finalize lies
          within the window after it, else not blocking; a master start
          between the end and the finalize clears the reports: not
          blocking;
        - an end answered unknown (or not at all) may not have ended it:
          maybe;
        - an old-build start that failed (its exit recorded) may have
          reported before it exited: maybe within the window after its
          completion, else not blocking; one that answered unknown with no
          exit record may still run and report: maybe, however long ago;
        - only an ok master start (a proven new incarnation) clears the
          reports; a refused or unknown restart clears nothing, but an
          unknown one may have installed a master with no reports: a
          running old holder started before it is maybe, until a later ok
          start of it;
        - an ok retire of the server after the start clears its reports.
        A new-build process reports level 1 and never blocks."""
        t_of = {r['seq']: r.get('mono_ns') for r in recs}
        t_fin = t_of.get(seq)
        last_master = max([m for m in master_starts if m < seq], default=0)
        last_uncertain = max([m for m in master_uncertain if m < seq], default=0)
        definite, maybe = set(), set()
        for idx, (vol, inv, comp, server, build) in enumerate(ext):
            if inv['seq'] >= seq or not server or old is None or build != old:
                continue
            if comp is not None and comp['outcome'] == 'refused':
                continue
            if any(r_server == server and inv['seq'] < r_seq < seq for r_seq, r_server in retires):
                continue
            started_ok = comp is not None and comp['outcome'] == 'ok' and comp['seq'] < seq
            if not started_ok:
                # Only a proven end (the launcher's exit record) starts the
                # freshness clock; with none the process may still run and
                # report: maybe, however long ago.
                st = ((comp or {}).get('result') or {}).get('exit_status') if comp is not None and comp['seq'] < seq else None
                if not isinstance(st, int) or isinstance(st, bool):
                    maybe.add(server)
                    continue
                t_end = t_of.get(comp['seq'])
                if (t_end is None or t_fin is None or t_fin - t_end < window) and not last_master > comp['seq']:
                    maybe.add(server)
                continue
            # The process's end, if the history shows one before seq.
            end, end_maybe = None, False
            nxt = next((i2 for v2, i2, c2, _, _ in ext[idx + 1:] if v2 == vol and i2['seq'] < seq and c2 is not None and c2['outcome'] == 'ok'), None)
            for i2, c2 in ops_:
                if not (comp['seq'] < i2['seq'] < seq):
                    continue
                v2 = i2.get('volume') or (i2.get('args') or {}).get('volume')
                if v2 != vol or i2['verb'] not in ('kill', 'stop', 'move', 'force_move', 'delete'):
                    continue
                if i2['verb'] == 'force_move' and (i2.get('args') or {}).get('dry_run') is not False:
                    continue
                if c2 is not None and c2['outcome'] == 'refused':
                    continue
                if c2 is not None and c2['outcome'] == 'ok' and c2['seq'] < seq:
                    end = c2
                    break
                end_maybe = True
            if end is None and nxt is not None:
                end = next((c2 for i2, c2 in ops_ if i2 is nxt), None)
            if end is None:
                # Running. A master started since the old holder's start holds
                # no report of it until its next heartbeat (finalizeCheck lists
                # a held volume with no report, not blocking), and no typed
                # record shows that report arriving: maybe. An ok start after
                # the master's last start got its assignment from that master,
                # which so holds its report: definite.
                # A master restart answered unknown since may likewise have
                # installed a master with no reports: maybe.
                (maybe if end_maybe or last_master > inv['seq'] or last_uncertain > inv['seq'] else definite).add(server)
                continue
            if last_master > end['seq']:
                continue
            t_end = t_of.get(end['seq'])
            if t_end is None or t_fin is None or t_fin - t_end < window:
                maybe.add(server)
        return definite, maybe - definite

    def running_old(seq):
        """The servers where an old holder runs at seq, by the history:
        the latest start of some volume on that server ran the old build
        and answered ok, after the master's last start, and no kill, stop,
        move or forced move of that volume (any answer but a refusal) and
        no ok retire of the server followed. Its process reports level 0
        live, the only report placement reads (an emptied host's entry
        expires after the freshness window, so a move to it is accepted by
        design and the grant refuses it later)."""
        last_master = max([m for m in master_starts if m < seq], default=0)
        latest = {}
        for vol, inv, comp, server, build in ext:
            if server and inv['seq'] < seq and not (comp is not None and comp['outcome'] == 'refused'):
                latest[(server, vol)] = (inv, comp, build)
        out = set()
        for (server, vol), (inv, comp, build) in latest.items():
            if old is None or build != old or comp is None or comp['outcome'] != 'ok' or inv['seq'] < last_master:
                continue
            if any(r_server == server and inv['seq'] < r_seq < seq for r_seq, r_server in retires):
                continue
            ended = False
            for i2, c2 in ops_:
                if not (comp['seq'] < i2['seq'] < seq) or i2['verb'] not in ('kill', 'stop', 'move', 'force_move'):
                    continue
                if c2 is not None and c2['outcome'] == 'refused':
                    continue
                if i2.get('volume') == vol or (i2.get('args') or {}).get('volume') == vol:
                    ended = True
                    break
            if not ended:
                out.add(server)
        return out

    def committed_by_new(vol, seq):
        """An ok commit of vol before seq while the new build served it."""
        for inv, comp in ops_:
            if inv['verb'] in commits and inv.get('volume') == vol and comp is not None and comp['outcome'] == 'ok' and comp['seq'] < seq:
                srv = None
                for v, i, c in starts:
                    if v == vol and i['seq'] < inv['seq'] and c is not None and c['outcome'] == 'ok':
                        srv = start_build(i, c)
                if srv == new and new is not None:
                    return inv['seq']
        return None

    fins = [(i, c) for i, c in ops_ if i['verb'] == fin_verb]
    decisive = next(((i, c) for i, c in fins if c is None or c['outcome'] in ('ok', 'unknown')), None)
    window_end = decisive[0]['seq'] if decisive else big
    fin_ok = decisive[1] if decisive is not None and decisive[1] is not None and decisive[1]['outcome'] == 'ok' else None
    if decisive is not None and fin_ok is None:
        unknown.append(Coverage('finalize seq %d answered unknown: the format level after it is not known; the rows after it not judged'
                                % decisive[0]['seq'], 'unknown_unobserved'))
    judged5 = [0, 0]   # observations judged at level 0; old-build starts after a new-build commit
    # Row 5, before the finalize: the level is 0 everywhere and nothing is
    # refused for it. (a) no version-1 HEAD; (b) no holder attached at, or
    # assigned, level 1; (c) no answer carries the format gate's refusal;
    # (d) no stranded volume: every start of the old build on a volume the
    # new build committed answers ok.
    for o in obs:
        if o['seq'] >= window_end:
            continue
        v, al, asl = hv(o), PRODUCT.attach_level(o), PRODUCT.assigned_level(o)
        if v is not None:
            judged5[0] += 1
            if v >= 1:
                f.append('%s: %s %d at observation seq %d, before any finalize: a version-1 %s at format level 0'
                         % (o['volume'], PRODUCT.UPGRADE_VERSION_FIELD, v, o['seq'], PRODUCT.UPGRADE_RECORD))
        if al is not None and al[0] >= 1:
            f.append('%s: observation seq %d shows its holder attached at format level %d before any finalize' % (o['volume'], o['seq'], al[0]))
        if asl is not None and asl >= 1:
            f.append('%s: observation seq %d shows its holder assigned format level %d before any finalize' % (o['volume'], o['seq'], asl))
    for inv, comp in ops_:
        if comp is None or comp['seq'] >= window_end:
            continue
        if PRODUCT.typed_reason(comp) == PRODUCT.BINARY_TOO_OLD:
            f.append('%s seq %d of %s answered the format gate\'s typed refusal %s before any finalize: at level 0 every host reads the level'
                     % (inv['verb'], inv['seq'], inv.get('volume') or '-', PRODUCT.BINARY_TOO_OLD))
    for vol, inv, comp, server, build in ext:
        if inv['seq'] >= window_end or old is None or build != old:
            continue
        c_seq = committed_by_new(vol, inv['seq'])
        if c_seq is None:
            continue
        what = '%s: start seq %d (%s) of the old build on %s after the new build\'s commit seq %d' % (vol, inv['seq'], inv['verb'], server, c_seq)
        if comp is None or comp['outcome'] == 'unknown':
            unknown.append(Coverage('%s: its answer is unknown' % what, 'unknown_unobserved'))
            continue
        judged5[1] += 1
        if comp['outcome'] != 'ok':
            f.append('%s answered %s: a stranded volume before the finalize (%s)' % (what, comp['outcome'], text_of(comp)))
        else:
            notes.append(Note('%s served' % what))
    # The rolling cell exercises row 5 whole; the finalize cell judges its
    # part before the finalize as it comes.
    if cell == 'rolling' and not judged5[1]:
        cov.append(Coverage('row 5 (no stranded volume before the finalize) not exercised: no start of the old build on a volume the new build committed'))
    if cell == 'rolling' and not level_commits[0]:
        cov.append(Coverage('row 5 not exercised: no commit by the new build at format level 0 judged'))
    notes.append(Note('row 5: %d observation(s) before the finalize, %d old-build start(s) after a new-build commit' % tuple(judged5)))
    if cell != 'finalize':
        return

    # Row 6, the finalize. (a) A finalize refused while an old host is
    # registered names it, and changes nothing; once a finalize answered ok
    # every later one answers already at level 1 (a refusal, or a fresh
    # raise, says the level dropped); an ok raise with an old host
    # registered fails. (b) Every holder the new build starts after the ok
    # finalize attaches, and is assigned, at level 1. (c) A move or
    # failover to an old host after it is refused with the format gate's
    # answer naming that host, and the volume stays where it was.
    judged6 = [0, 0, 0]
    fin_ok_seq = fin_ok['seq'] if fin_ok is not None else None
    for inv, comp in fins:
        if comp is None:
            continue
        res = comp.get('result') or {}
        named_hosts = PRODUCT.finalize_refused_hosts(comp)
        if fin_ok_seq is not None and inv['seq'] > decisive[0]['seq'] and comp is not fin_ok:
            if named_hosts is not None:
                f.append('finalize seq %d refused (%s) after the ok finalize seq %d: the format level dropped below 1'
                         % (inv['seq'], ', '.join(named_hosts), decisive[0]['seq']))
            elif comp['outcome'] == 'ok' and res.get('already') is not True:
                f.append('finalize seq %d raised the format level again after the ok finalize seq %d: it was lowered between'
                         % (inv['seq'], decisive[0]['seq']))
            elif comp['outcome'] == 'ok' and res.get('format_level') != 1:
                f.append('finalize seq %d answered format level %r after the ok finalize' % (inv['seq'], res.get('format_level')))
            elif comp['outcome'] == 'ok':
                notes.append(Note('finalize seq %d: already at level 1' % inv['seq']))
            continue
        olds, maybes = finalize_blockers(inv['seq'])
        if named_hosts is not None:
            named = set(named_hosts)
            missing = sorted(olds - named)
            if missing:
                f.append('finalize seq %d refused without naming the host(s) %s, whose old holder serves a volume there (it named %s)'
                         % (inv['seq'], ', '.join(missing), ', '.join(sorted(named)) or 'none'))
            elif olds:
                judged6[0] += 1
                notes.append(Note('finalize seq %d refused, naming the old host(s) %s%s' % (
                    inv['seq'], ', '.join(sorted(olds)),
                    '; also %s' % ', '.join(sorted(named - olds)) if named - olds else '')))
            else:
                notes.append(Note('finalize seq %d refused naming %s; no old build was the last to run there'
                                  % (inv['seq'], ', '.join(sorted(named)))))
        elif comp['outcome'] == 'ok':
            if res.get('format_level') != 1:
                f.append('finalize seq %d answered format level %r, not 1' % (inv['seq'], res.get('format_level')))
            if res.get('already') is True:
                f.append('finalize seq %d answered already at level 1 before any finalize of this run raised it' % inv['seq'])
            if olds:
                f.append('finalize seq %d answered ok with the host(s) %s, whose old holder serves a volume there: '
                         'a process that does not read level 1 kept' % (inv['seq'], ', '.join(sorted(olds))))
            for m in sorted(maybes):
                unknown.append(Coverage('finalize seq %d answered ok with %s, whose old-build holder ended (or may have) within the '
                                        'freshness window, answered unknown, or runs since before a master restart (the restarted '
                                        'master may not hold its report yet): whether its level-0 report was still fresh is not known'
                                        % (inv['seq'], m), 'unknown_unobserved'))
    if fin_ok is None:
        cov.append(Coverage('row 6 not exercised: no finalize answered ok'))
        return
    # (b) holders started by the new build after the ok finalize.
    for idx, (vol, inv, comp, server, build) in enumerate(ext):
        if inv['seq'] <= fin_ok['seq'] or comp is None or comp['outcome'] != 'ok' or build != new:
            continue
        nxt = next((i['seq'] for v, i, c, _, _ in ext[idx + 1:] if v == vol), big)
        seen = [o for o in obs if o['volume'] == vol and comp['seq'] < o['seq'] < nxt]
        lv = [(o['seq'], PRODUCT.attach_level(o)) for o in seen if PRODUCT.attach_level(o) is not None]
        asl = [(o['seq'], PRODUCT.assigned_level(o)) for o in seen if PRODUCT.assigned_level(o) is not None]
        # The attach and the assigned level are judged independently: a
        # missing one is UNKNOWN beside the other's judgement.
        if not lv:
            unknown.append(Coverage('%s: start seq %d after the finalize: no observation records the level its holder attached at' % (vol, inv['seq']), 'unknown_unobserved'))
        if not asl:
            unknown.append(Coverage('%s: start seq %d after the finalize: no observation records the level it was assigned' % (vol, inv['seq']), 'unknown_unobserved'))
        if lv and asl:
            judged6[1] += 1
        for q, (level, behind) in lv:
            if level < 1:
                f.append('%s: start seq %d of the new build after the ok finalize seq %d attached at format level 0 (observation seq %d): the level dropped'
                         % (vol, inv['seq'], fin_ok['seq'], q))
        for q, a_ in asl:
            if a_ < 1:
                f.append('%s: start seq %d after the ok finalize seq %d was assigned format level %d (observation seq %d): the level dropped'
                         % (vol, inv['seq'], fin_ok['seq'], a_, q))
    # (c) moves and failovers to an old host after the ok finalize.
    for inv, comp in ops_:
        if inv['seq'] <= fin_ok['seq'] or inv['verb'] not in ('force_move', 'move'):
            continue
        args = inv.get('args') or {}
        target = args.get('target_server') if inv['verb'] == 'force_move' else args.get('to')
        vol = inv.get('volume')
        dry = args.get('dry_run') is True
        if target not in running_old(inv['seq']):
            if target in old_servers(inv['seq']):
                notes.append(Note('%s seq %d of %s to %s, an old host with no old holder running there by the history: placement reads only '
                                  'live reports (an emptied host\'s expire; one not reported to this master is placeable, product #942), '
                                  'not judged' % (inv['verb'], inv['seq'], vol, target)))
            continue
        what = '%s seq %d of %s to the old host %s, an old holder running there, after the ok finalize seq %d' % (inv['verb'], inv['seq'], vol, target, fin_ok['seq'])
        if dry:
            what += ' (a dry run)'
        if comp is None:
            unknown.append(Coverage('%s: never answered' % what, 'unknown_unobserved'))
            continue
        tr_ = PRODUCT.typed_reason(comp)
        if comp['outcome'] == 'ok':
            f.append('%s was accepted: a host that does not read level 1 given work' % what)
            continue
        if tr_ is not None and tr_ != PRODUCT.BINARY_TOO_OLD:
            f.append('%s was refused with the typed reason %s, not %s' % (what, tr_, PRODUCT.BINARY_TOO_OLD))
            continue
        if tr_ is None:
            if comp['outcome'] == 'unknown':
                unknown.append(Coverage('%s: answered unknown, no typed reason' % what, 'unknown_unobserved'))
            elif dry:
                notes.append(Note('%s: refused; a preview carries no typed reason' % what))
            else:
                f.append('%s was refused without the typed reason %s: not the format gate\'s refusal' % (what, PRODUCT.BINARY_TOO_OLD))
            continue
        fr = (PRODUCT.BINARY_TOO_OLD,)
        # The volume stays where it was: HEAD's epoch after equals before.
        epoch_of = PRODUCT.observed_epoch
        before = next((o for o in reversed(obs) if o['volume'] == vol and o['seq'] < inv['seq'] and epoch_of(o) is not None), None)
        after = next((o for o in obs if o['volume'] == vol and o['seq'] > comp['seq'] and epoch_of(o) is not None), None)
        if before is None or after is None:
            unknown.append(Coverage('%s: refused (%s), but no observation of %s %s it to show where the volume stayed'
                                    % (what, fr[0], vol, 'before' if before is None else 'after'), 'unknown_unobserved'))
            continue
        judged6[2] += 1
        if epoch_of(after) != epoch_of(before):
            f.append("%s: refused (%s), yet the %s's epoch went %d -> %d (observations seq %d, %d): the volume did not stay where it was"
                     % (what, fr[0], PRODUCT.UPGRADE_RECORD, epoch_of(before), epoch_of(after), before['seq'], after['seq']))
        else:
            notes.append(Note('%s: refused (%s), %s epoch %d unchanged' % (what, fr[0], PRODUCT.UPGRADE_RECORD, epoch_of(after))))
    for i, label in ((0, 'a finalize refused naming an old host'), (1, 'a holder the new build started after the ok finalize, its level recorded')):
        if not judged6[i]:
            cov.append(Coverage('row 6 not exercised: no %s' % label))
    # (c) is judged when the history holds such a move, and not required:
    # the product's TestFormatGateRefusesPlacementAndMoveOntoAnOldHost covers
    # it, the grant gate refuses an old binary's process (typed), and row 3's
    # cell has an old binary on a v1.1 store refuse at the store marker with
    # zero writes.
    if not judged6[2]:
        notes.append(Note('row 6 (c) not required: no move or failover to a host running an old holder after the ok finalize '
                          '(covered by the product test TestFormatGateRefusesPlacementAndMoveOntoAnOldHost, the grant gate, and row 3)'))
    if not level_commits[1]:
        cov.append(Coverage('row 6 not exercised: no commit by the new build at format level 1 judged'))
    notes.append(Note('row 6: %d refused finalize(s) naming an old host, %d start(s) after the finalize, %d move(s) to an old host' % tuple(judged6)))


RG_WARMUP_H = 1.0    # the first hour of each series: not judged
RG_MIN_SPAN_H = 2.0  # a series is judged with this many hours after its warm-up
RG_MIN_POINTS = 8    # and at least this many points
RG_WINDOW_H = 4.0    # the drain rule's window
RG_LATE_H = 8.0      # the late slope's span: the last 8 h (two windows)
RG_LATE_FRACTION = 0.5   # a series still grows when its late slope is above this fraction of the bound
RG_MAX_UNREAD_FRACTION = 0.05   # an owner with more of its samples unread (a value, or its identity or listing) is not covered
RG_LOAD_FRACTION = 0.5   # each late hour carries at least this fraction of the early hours' median load, per driving kind


def _rg_slope(pts):
    """The least-squares slope of [(hours, value)], per hour."""
    n = len(pts)
    mx = sum(t for t, _ in pts) / n
    my = sum(v for _, v in pts) / n
    den = sum((t - mx) ** 2 for t, _ in pts)
    return sum((t - mx) * (v - my) for t, v in pts) / den if den else 0.0


def _rg_amount(v, unit):
    """A value in its unit, bytes as MiB."""
    if unit == 'bytes':
        return '%.4g MiB' % (v / float(1 << 20))
    return '%.4g %s' % (v, unit)


def _rg_windows(pts):
    """The judged points in 4 h windows counted back from the last point,
    the last window first; a part shorter than 4 h at the start is no window."""
    first, end = pts[0][0], pts[-1][0]
    out, k = [], 0
    while end - (k + 1) * RG_WINDOW_H >= first - 1e-9:
        lo, hi = end - (k + 1) * RG_WINDOW_H, end - k * RG_WINDOW_H
        out.append([v for t, v in pts if lo <= t < hi or (k == 0 and t == end)])
        k += 1
    return out


def _rg_load(recs, times=None):
    """The run's load per hour, by kind (the reader's RESOURCE_LOAD_KINDS):
    ({kind: {hour: n}} run-wide, {volume: {kind: {hour: n}}}, {hour: n}
    ambiguous run-wide, {volume: {hour: n}} ambiguous). The hour is the
    history clock's (mono_ns), as the samples'. A session's own invokes
    (bound to the checkpoint cycle that made them by the records' order,
    the reader's RESOURCE_SESSION_*: never by a name or a volume alone) are
    its checkpoint work, counted in its cycles, not gen_ops; every other invoke
    is gen_ops, on a session's volume too (before, during or after the
    session); an invoke whose owner cannot be told is ambiguous, never
    dropped silently. times, when given ({}), is filled with each counted
    record's clock (mono_ns), run-wide under None and per volume:
    {None or volume: {kind: [mono_ns]}}, for the stopped-kind evidence's
    first hour (_rg_load_matched)."""
    kinds = getattr(PRODUCT, 'RESOURCE_LOAD_KINDS', ())
    sverbs = getattr(PRODUCT, 'RESOURCE_SESSION_VERBS', ())
    named_ops = getattr(PRODUCT, 'RESOURCE_SESSION_NAMED_OPS', ())
    retain_verb, retire_verb, path_f, path_v = getattr(PRODUCT, 'RESOURCE_SESSION_RETAIN', (None, None, None, None))
    sync_verb, sync_f = getattr(PRODUCT, 'RESOURCE_SESSION_SYNC', (None, None))
    cycle_verb, name_f, out_f, incomplete = getattr(PRODUCT, 'RESOURCE_SESSION_CYCLE', (None, None, None, None))
    del_verb, del_path, del_f = getattr(PRODUCT, 'RESOURCE_SESSION_DELETE', (None, None, None))
    # Per volume: the session's span there (its records, first to last).
    span = {}
    for r in recs:
        vol = r.get('volume')
        if r['kind'] == 'observe' and r.get('verb') in sverbs and vol:
            a, b = span.get(vol, (r['mono_ns'], r['mono_ns']))
            span[vol] = (min(a, r['mono_ns']), max(b, r['mono_ns']))
    # Each checkpoint cycle binds its own invokes, by the records' order: it
    # runs from its sync step (the latest one naming its checkpoint on its
    # volume, after that checkpoint's previous cycle) to its cycle record.
    # A cycle without its sync step is unbound: a snapshot of its name before
    # its record cannot be told, and stays ambiguous. Within a bound cycle a
    # snapshot or delete-fallback claim needs exactly one candidate.
    claimed, ambiguous_seq = set(), set()
    res_of = lambda r: r.get('result') or {}
    for e, r in enumerate(recs):
        vol = r.get('volume')
        if r['kind'] != 'observe' or r.get('verb') != cycle_verb or not vol or not res_of(r).get(name_f):
            continue
        name = res_of(r)[name_f]
        start = None
        for i in range(e - 1, -1, -1):
            q = recs[i]
            if q.get('volume') != vol or q['kind'] != 'observe':
                continue
            if q.get('verb') == cycle_verb and res_of(q).get(name_f) == name:
                break   # that checkpoint's previous cycle: no sync step after it
            if q.get('verb') == sync_verb and res_of(q).get(sync_f) == name:
                start = i
                break
        made_snapshot = res_of(r).get(out_f) != incomplete
        if start is None:
            if made_snapshot:
                for i in range(e - 1, -1, -1):
                    q = recs[i]
                    if (q['kind'] == 'invoke' and q.get('volume') == vol and q.get('verb') in named_ops and q.get('verb') != del_verb
                            and (q.get('args') or {}).get('name') == name and q['seq'] not in claimed):
                        ambiguous_seq.add(q['seq'])
                        break
            continue
        inside = recs[start + 1:e]
        # A claim needs exactly one candidate in its window (same verb,
        # volume and name, neither claimed nor already ambiguous): parallel
        # actions share the history, so two or more leave every candidate
        # ambiguous, never gen_ops and never the session's.
        def claim_one(cands):
            cands = [x for x in cands if x['seq'] not in claimed and x['seq'] not in ambiguous_seq]
            if len(cands) == 1:
                claimed.add(cands[0]['seq'])
            elif len(cands) > 1:
                ambiguous_seq.update(x['seq'] for x in cands)
        if made_snapshot:
            claim_one([q for q in inside if q['kind'] == 'invoke' and q.get('volume') == vol and q.get('verb') in named_ops
                       and q.get('verb') != del_verb and (q.get('args') or {}).get('name') == name])
        anchor = 0   # the window of a delete-fallback opens at the sync step, or at the previous retirement record
        for j, q in enumerate(inside):
            if q['kind'] != 'observe' or q.get('volume') != vol or q.get('verb') != retire_verb:
                continue
            path = res_of(q).get(path_f)
            if path == path_v:
                # A retain: the latest unclaimed one before the record (an
                # unclaimed retain stays ambiguous, as before).
                for x in reversed(inside[:j]):
                    if (x['kind'] == 'invoke' and x.get('volume') == vol and x.get('verb') == retain_verb
                            and x['seq'] not in claimed and x['seq'] not in ambiguous_seq):
                        claimed.add(x['seq'])
                        break
            elif path == del_path:
                deleted = res_of(q).get(del_f)
                claim_one([x for x in inside[anchor:j] if x['kind'] == 'invoke' and x.get('volume') == vol and x.get('verb') == del_verb
                           and (x.get('args') or {}).get('name') == deleted])
            anchor = j + 1
    run, per_vol, amb_run, amb_vol = {k: {} for k, _, _ in kinds}, {}, {}, {}
    for r in recs:
        for k, rkind, verb in kinds:
            if r['kind'] != rkind or (verb is not None and r.get('verb') != verb):
                continue
            h = int(r['mono_ns'] // 3600000000000)
            vol = r.get('volume')
            if rkind == 'invoke' and vol in span:
                name = (r.get('args') or {}).get('name')
                if r['seq'] in claimed:
                    continue   # the session's own, bound to its cycle
                a, b = span[vol]
                if r['seq'] in ambiguous_seq or (a <= r['mono_ns'] <= b and ((r.get('verb') in named_ops and not name)
                                                                            or (retain_verb and r.get('verb') == retain_verb))):
                    amb_run[h] = amb_run.get(h, 0) + 1
                    amb_vol.setdefault(vol, {})[h] = amb_vol.get(vol, {}).get(h, 0) + 1
                    continue
            run[k][h] = run[k].get(h, 0) + 1
            if times is not None:
                times.setdefault(None, {}).setdefault(k, []).append(r['mono_ns'])
            if vol:
                d = per_vol.setdefault(vol, {kk: {} for kk, _, _ in kinds})[k]
                d[h] = d.get(h, 0) + 1
                if times is not None:
                    times.setdefault(vol, {}).setdefault(k, []).append(r['mono_ns'])
    return run, per_vol, amb_run, amb_vol


def _rg_idle_spans(recs, reads, snapshot_verbs=()):
    """Every operation on each volume, as (start_ns, end_ns). A record is an
    operation on each volume it names in any role: its volume field, an
    argument whose value is a volume's name, or one naming a snapshot of a
    volume (taken by an invoke of snapshot_verbs, args name), as a restore
    names its source. An invoke spans from itself to its completion (to the
    end of time when it has none: its effect may still land); any other
    record is a point, except an observe whose verb is one of reads
    (RESOURCE_IDLE)."""
    known = set(r['volume'] for r in recs if r.get('volume'))
    snaps_of = {}
    for r in recs:
        nm = (r.get('args') or {}).get('name')
        if r['kind'] == 'invoke' and r.get('verb') in snapshot_verbs and r.get('volume') and isinstance(nm, str):
            snaps_of.setdefault(nm, set()).add(r['volume'])

    def named(r):
        out = {r['volume']} if r.get('volume') else set()
        for val in (r.get('args') or {}).values():
            for x in (val if isinstance(val, list) else [val]):
                if isinstance(x, str):
                    if x in known:
                        out.add(x)
                    out |= snaps_of.get(x, set())
        return out
    done = {r['of']: r['mono_ns'] for r in recs if r['kind'] == 'complete' and 'of' in r}
    invoked = set()
    spans = {}
    for r in recs:
        if r['kind'] == 'observe' and r.get('verb') in reads:
            continue
        if r['kind'] == 'complete' and r.get('of') in invoked:
            continue   # inside its invoke's span
        vols = named(r)
        if not vols:
            continue
        if r['kind'] == 'invoke':
            invoked.add(r['seq'])
            span = (r['mono_ns'], done.get(r['seq'], float('inf')))
        else:
            span = (r['mono_ns'], r['mono_ns'])
        for vol in vols:
            spans.setdefault(vol, []).append(span)
    return spans


def _rg_idle(pts_ns, spans):
    """RG-IDLE's classification of a volume's objects series pts_ns
    ([(mono_ns, value)], sorted) on its volume's operation spans, in integer
    nanoseconds: None when its whole late window (the late slope's: its last
    RG_LATE_H, after the warm-up; its first nanosecond inside) holds an
    operation, or the volume had no operation before it, or too few samples
    follow its last operation; else the series is idle, judged by net zero
    growth: the last sample's objects must not exceed those of the first
    sample after the last operation's end."""
    hour = 3600 * 10 ** 9
    t0, t1 = pts_ns[0][0], pts_ns[-1][0]
    lw = max(t1 - int(round(RG_LATE_H * hour)), t0 + int(round(RG_WARMUP_H * hour)))
    if any(a <= t1 and b >= lw for a, b in spans):
        return None
    before = [b for a, b in spans if b < lw]
    if not before:
        return None
    last = max(before)
    idle = [(t, v) for t, v in pts_ns if t > last]
    if len(idle) < RG_MIN_POINTS or idle[-1][0] - idle[0][0] < int(round(RG_MIN_SPAN_H * hour)):
        return None
    h = lambda ns: round(ns / float(hour), 4)
    return {'judged': 'net zero growth', 'last_operation_h': h(last), 'late_window_h': [h(lw), h(t1)],
            'baseline_h': h(idle[0][0]), 'baseline': idle[0][1], 'last': idle[-1][1], 'max': max(v for _, v in idle),
            'grew': idle[-1][1] > idle[0][1]}


def _rg_load_matched(t0, t1, counts, ambiguous=None, times=None):
    """Whether a series spanning hours t0..t1 had, in its late window, load
    comparable to its early hours, on counts ({kind: {hour: n}}): (ok, why,
    detail). The early hours are the full hours after its warm-up up to its
    midpoint; the late hours the full hours of its last RG_LATE_H (the late
    slope's window, after the warm-up). A kind drove the early hours when its median there is
    above 0; each late hour must carry at least RG_LOAD_FRACTION of that
    median, for every driving kind. No kind driving the early hours while
    the run had load before the late window (a load that ended) is a late
    window lighter than the early hours; no load at all, or no full early
    or late hour, is no comparison: not ok either way. Each kind is held to
    its own stopped-early load too: a kind that had load before the late
    window, drove none of the early hours' median and has none in the late
    window ended, and the late window is lighter whatever another kind
    does. Load whose owner cannot be told (ambiguous: {hour: n}) in the
    early or late hours leaves it not comparable. times ({kind: [mono_ns]},
    the counted records' clocks) narrows the stopped-kind evidence to the
    series' own interval exactly: load in t0's hour before t0 is dropped
    from it; without times that hour counts whole."""
    early = list(range(int(math.ceil(t0 + RG_WARMUP_H)), int(math.floor(t0 + (t1 - t0) / 2.0))))
    late = list(range(int(math.ceil(max(t1 - RG_LATE_H, t0 + RG_WARMUP_H))), int(math.floor(t1))))
    detail = {'early_hours': [early[0], early[-1]] if early else [], 'late_hours': [late[0], late[-1]] if late else [],
              'early_median': {}, 'late_min': {}}
    if not early or not late:
        return False, 'no full hour early (after its warm-up, before its midpoint) or late to compare its load', detail
    amb = sum((ambiguous or {}).get(h, 0) for h in range(early[0], late[-1] + 1))
    if amb:
        detail['ambiguous'] = amb
        return False, ('load ownership ambiguous: %d invoke(s) in hours %d-%d on a session\'s volume during the session that '
                       'neither its records claim nor are plainly another\'s' % (amb, early[0], late[-1] + 1)), detail
    for k, by_h in sorted(counts.items()):
        med = statistics.median(by_h.get(h, 0) for h in early)
        if med > 0:
            detail['early_median'][k] = med
            detail['late_min'][k] = min(by_h.get(h, 0) for h in late)
    # The stopped-kind evidence is this series' own interval: from its first
    # sample (t0), never an earlier lifetime's load nor the setup before it
    # (a volume's create, attach, cut: invokes before its holder's first
    # sample, in the same hour). Counted hourly from t0's hour, less that
    # hour's load before t0 when the records' clocks are given; load after
    # t0 inside the warm-up still counts.
    lo = int(math.floor(t0))

    def before_late(k, by_h):
        n = sum(c for h, c in by_h.items() if lo <= h < late[0])
        if times is not None and lo < late[0]:
            n -= sum(1 for ns in times.get(k, ()) if int(ns // 3600000000000) == lo and ns / 3.6e12 < t0)
        return n
    if not detail['early_median']:
        # The series' load before the late window, if any: a load that ended
        # (before or within the early hours) leaves the late window lighter.
        before = {k: before_late(k, by_h) for k, by_h in counts.items()}
        if any(before.values()):
            return False, ('late window lighter than the early hours: no load in its early hours (hours %d-%d), the load before its '
                           'late window (%s) ended' % (early[0], early[-1] + 1,
                                                       ', '.join('%s %d' % (k, n) for k, n in sorted(before.items()) if n))), detail
        return False, 'no load recorded for its hours: its late window not comparable', detail
    light = ['%s %d in hour %d against an early median of %g' % (k, counts[k].get(h, 0), h, med)
             for k, med in sorted(detail['early_median'].items()) for h in late if counts[k].get(h, 0) < RG_LOAD_FRACTION * med]
    # Each kind's stopped-early load on its own: one that ran before the late
    # window, drove none of the early median and has none late ended.
    for k, by_h in sorted(counts.items()):
        if k in detail['early_median']:
            continue
        before = before_late(k, by_h)
        if before and not any(by_h.get(h, 0) for h in late):
            detail.setdefault('ended', {})[k] = before
            light.insert(0, '%s ended: %d before its late window, none in it' % (k, before))
    if light:
        return False, ('late window lighter than the early hours (each late hour needs %g of the early median, per kind): %s%s'
                       % (RG_LOAD_FRACTION, '; '.join(light[:3]), '; ...' if len(light) > 3 else '')), detail
    return True, '', detail


def _rg_reported(samples):
    """The series RG reports and never judges (the reader's
    RESOURCE_REPORTED): ({label: {samples, hours, slope_per_h,
    late_slope_per_h, max, unit, unread}}, [notes]). A series' slope is the
    least-squares slope after its warm-up, its late slope the last
    RG_LATE_H's; a series too short for one has it null."""
    series, unread = {}, {}
    for kind, owner_f, fields in getattr(PRODUCT, 'RESOURCE_REPORTED', ()):
        for r in samples:
            res = r.get('result') or {}
            if res.get('kind') != kind:
                continue
            for name, field, unit, per_lifetime in fields:
                owner = _rg_owner(res, owner_f) if per_lifetime else res.get(owner_f)
                label = '%s %s %s' % (res.get(owner_f), name, owner)
                v = res.get(field)
                if isinstance(v, (int, float)) and not isinstance(v, bool):
                    series.setdefault(label, (unit, []))[1].append((r['mono_ns'] / 3.6e12, v))
                elif res.get('state') != 'stopped':
                    unread[(res.get(owner_f), name)] = unread.get((res.get(owner_f), name), 0) + 1
    out, notes = {}, []
    for label, (unit, pts) in sorted(series.items()):
        pts.sort()
        post = [(t, v) for t, v in pts if t >= pts[0][0] + RG_WARMUP_H]
        late = [(t, v) for t, v in post if post and t >= post[-1][0] - RG_LATE_H]
        slope = _rg_slope(post) if len(post) > 1 else None
        late_slope = _rg_slope(late) if len(late) > 1 else None
        out[label] = {'samples': len(pts), 'hours': [pts[0][0], pts[-1][0]], 'slope_per_h': slope, 'late_slope_per_h': late_slope,
                      'max': max(v for _, v in pts), 'unit': unit}
        notes.append('%s: reported, not judged: slope %s/h over hours %.1f-%.1f, %s/h over the last %g h, max %s' % (
            label, 'n/a' if slope is None else _rg_amount(slope, unit), pts[0][0], pts[-1][0],
            'n/a' if late_slope is None else _rg_amount(late_slope, unit), RG_LATE_H, _rg_amount(out[label]['max'], unit)))
    for (who, name), n in sorted(unread.items(), key=lambda x: str(x[0])):
        notes.append('%s %s: reported, not judged: %d sample(s) unread' % (who, name, n))
    return out, notes


def _rg_owner(res, owner_f):
    """A series' owner: the record's owner field, and for a kind with a
    lifetime (the reader's RESOURCE_LIFETIME) the identity it was read
    under: '<name> pid <pid> start <start>'."""
    owner = res.get(owner_f)
    fields = getattr(PRODUCT, 'RESOURCE_LIFETIME', {}).get(res.get('kind'), ())
    if fields and all(res.get(k) is not None for k in fields):
        return '%s %s' % (owner, ' '.join('%s %s' % (k, res.get(k)) for k in fields))
    return owner


HOLDER_LOGS = None   # RG's conservation rule: the holders' log files (--holder-logs), None: not given
RG_DEFAULT_BUDGET_S = 300   # a sweep's work budget when the sampler's start record names none


def _rg_conserved_volumes(recs, cons):
    """The volumes the conservation rule judges: every attach of the volume
    recorded its maintenance pass off. {volume: None} judged, {volume: why}
    when attaches disagree (judged by neither rule: fail closed)."""
    seen = {}
    for r in recs:
        if r['kind'] == 'invoke' and r.get('verb') == cons['attach_verb'] and r.get('volume'):
            v = (r.get('args') or {}).get(cons['attach_arg'])
            seen.setdefault(r['volume'], set()).add(None if v is None else str(v))
    out = {}
    for vol, vals in seen.items():
        if cons['attach_off'] in vals:
            out[vol] = None if vals == {cons['attach_off']} else (
                'its attaches record %s %s: the pass was off for only part of the run' % (cons['attach_arg'], ', '.join(sorted(str(v) for v in vals))))
    return out


def _rg_holder_writes(paths, cons):
    """The holders' logged object writes: {volume: [(wall ns, writes)]} from
    every cut-phase line (its time read as UTC), and the count of lines
    whose counts did not parse."""
    import calendar
    line_re = re.compile(cons['log_line'])
    count_res = [re.compile(r'\b%s=(\d+)\b' % re.escape(k)) for k in cons['log_counts']]
    out, bad = {}, 0
    for path in paths or ():
        with open(path, encoding='utf-8', errors='replace') as fh:
            for line in fh:
                m = line_re.match(line)
                if not m:
                    continue
                counts = [c.search(line) for c in count_res]
                if not all(counts):
                    bad += 1
                    continue
                wall = calendar.timegm(time.strptime(m.group(1), '%Y/%m/%d %H:%M:%S')) * 10**9
                out.setdefault(m.group(2), []).append((wall, sum(int(c.group(1)) for c in counts)))
    return out, bad


def _rg_budget_ns(recs):
    """The sampler's sweep budget: a listing ends at its sample's record and
    began at most this long before it."""
    b = None
    for r in recs:
        if r['kind'] == 'observe' and r.get('verb') == 'resource_sampling_start':
            res = r.get('result') or {}
            b = res.get('sweep_budget_seconds') or res.get('interval_seconds') or b
    return int((b or RG_DEFAULT_BUDGET_S) * 10**9), b is None


def _rg_conserve(vol, pts, recs, writes, budget_ns, cons):
    """Judge one conserved volume's listed objects, pts [(mono, wall, value,
    seq)] in order: (findings, notes, not judged why or None)."""
    if len(pts) < 2:
        return [], [], 'objects %s: fewer than two samples: conservation not judged' % vol
    if any(w is None for _, w, _, _ in pts):
        return [], [], 'objects %s: a sample without its wall time (from_wall_ns): conservation not judged' % vol
    logged = sorted(writes.get(vol, ()))
    if not any(pts[0][1] - budget_ns <= w <= pts[-1][1] for w, _ in logged):
        return [], [], ('objects %s: no cut-phase line of this volume in the holder logs within the sampled span: '
                        'conservation not judged (the log is missing, or its clock is not UTC)' % vol)
    invokes, ok_done = [], []
    by_seq = {r['seq']: r for r in recs}
    for r in recs:
        if r.get('volume') != vol or r.get('verb') not in cons['receipt_verbs']:
            continue
        if r['kind'] == 'invoke':
            invokes.append((r['mono_ns'], r['verb'], r['seq']))
        elif r['kind'] == 'complete' and r.get('outcome') == 'ok' and r.get('of') in by_seq:
            ok_done.append((by_seq[r['of']]['mono_ns'], r['mono_ns'], r['verb']))
    # The receipt trim: from the volume's receipt_trim-th receipt request on,
    # the product may delete an old receipt, so a fall or a shortfall is no
    # evidence.
    trim_at = invokes[cons['receipt_trim'] - 1] if len(invokes) >= cons['receipt_trim'] else None
    trimmed = []
    f, skipped, excess_total, first_excess = [], [], 0, None
    windows = 0
    # The leak side is judged per run of consecutive judged windows (a
    # segment), not per window: a write logged near a boundary may belong to
    # either neighbour, so the slack is taken only at a segment's two ends.
    segs, seg = [], None
    for (am, aw, av, aseq), (bm, bw, bv, bseq) in zip(pts, pts[1:]):
        grew = bv - av
        if trim_at is not None and bm >= trim_at[0]:
            trimmed.append(bseq)
        elif grew < 0:
            f.append('REMOVAL: objects %s: listed %d at seq %d, %d at seq %d: fell by %d on a volume whose maintenance pass is off '
                     '(nothing removes an object)' % (vol, av, aseq, bv, bseq, -grew))
            continue
        # At least one receipt per snapshot answered ok wholly inside the
        # window: invoked after a's listing, done before b's could begin.
        floor = sum(1 for im, cm, verb in ok_done if verb in cons['floor_verbs'] and im > am and cm <= bm - budget_ns)
        if (not trimmed or trimmed[-1] != bseq) and grew < floor:
            f.append('SHORTFALL: objects %s: grew %d between seq %d and %d, below the %d receipt(s) of requests answered ok in it '
                     '(a receipt is never a reused name)' % (vol, grew, aseq, bseq, floor))
        if any(am - budget_ns < cm <= bm and verb in cons['intent_verbs'] for _, cm, verb in ok_done):
            skipped.append(bseq)
            seg = None
            continue
        windows += 1
        if seg is None:
            seg = [(am, aw, av, aseq), None]
            segs.append(seg)
        seg[1] = (bm, bw, bv, bseq)
    for (am, aw, av, aseq), (bm, bw, bv, bseq) in segs:
        grew = bv - av
        allow_w = sum(n for w, n in logged if aw - budget_ns - 10**9 < w <= bw + 10**9)
        allow_r = sum(1 for m, _, _ in invokes if am - budget_ns < m <= bm)
        if grew > allow_w + allow_r:
            excess_total += grew - allow_w - allow_r
            if first_excess is None:
                first_excess = (aseq, bseq, grew, allow_w, allow_r)
    if excess_total > cons['fixed']:
        aseq, bseq, grew, allow_w, allow_r = first_excess
        f.append('LEAK: objects %s: %d object(s) beyond the logged writes and receipts over the run (fixed records allow %d); '
                 'first in the judged windows from seq %d to %d: grew %d, %d logged + %d receipt(s)'
                 % (vol, excess_total, cons['fixed'], aseq, bseq, grew, allow_w, allow_r))
    notes, trim_why = [], None
    if trimmed:
        # That span is not vouched for: the volume is UNKNOWN unless it FAILs.
        trim_why = ('objects %s: the receipt trim: its %dth receipt request is seq %d, after which the product may delete an old '
                    'receipt: REMOVAL and SHORTFALL not judged in %d window(s) from seq %d'
                    % (vol, cons['receipt_trim'], trim_at[2], len(trimmed), trimmed[0]))
        if f:
            notes.append(trim_why)
    if skipped:
        notes.append('objects %s: %d window(s) holding a completed %s not judged for a leak (its intent pages are logged '
                     'nowhere), first ending seq %d' % (vol, len(skipped), '/'.join(cons['intent_verbs']), skipped[0]))
    if not f:
        notes.append('objects %s: conserved over %d window(s): never fell, never below its receipts, %d beyond the logged '
                     'writes and receipts (fixed records allow %d); listed %d -> %d'
                     % (vol, windows, excess_total, cons['fixed'], pts[0][2], pts[-1][2]))
    return f, notes, (trim_why if not f else None)


def _rg_receipts(recs, vol, cons):
    """The completions' places ((mono_ns, seq), sorted) of the receipt requests on vol
    answered ok (RESOURCE_CONSERVED receipt_verbs): each wrote one operation
    receipt the product keeps until the volume holds receipt_trim of them. A
    verb in receipt_min_version counts only when the volume's latest
    observation before its invoke shows that head version or more."""
    need, field = cons.get('receipt_min_version') or {}, cons.get('version_field')
    inv, version = set(), None
    for r in recs:
        if r.get('volume') != vol:
            continue
        if r['kind'] == 'observe' and r.get('verb') == 'observe' and field:
            hv = (r.get('result') or {}).get(field)
            if isinstance(hv, int) and not isinstance(hv, bool):
                version = hv
        elif r['kind'] == 'invoke' and r.get('verb') in cons['receipt_verbs']:
            # A verb that writes its receipt only from a head version on is
            # counted only when the latest observation before it shows that
            # version (none observed: not counted).
            if r['verb'] not in need or (version is not None and version >= need[r['verb']]):
                inv.add(r['seq'])
    return sorted((r['mono_ns'], r['seq']) for r in recs if r['kind'] == 'complete' and r.get('outcome') == 'ok' and r.get('of') in inv)


def _rg_minus_receipts(pts, done, trim):
    """[(mono_ns, objects - receipts)]: each sample ((mono_ns, seq, objects))
    less the ok receipt requests whose complete (done: (mono_ns, seq)
    places, sorted) was recorded before it (by clock, and at one tick by
    record order), capped at trim (from the trim-th the product deletes old
    receipts, so the subtraction stops growing)."""
    out, k = [], 0
    for ns, seq, v in sorted(pts):
        while k < len(done) and done[k] < (ns, seq):
            k += 1
        out.append((ns, v - min(k, trim)))
    return out


def rg(recs, rows=None, until_ns=None):
    """RG, resource growth over a soak's samples (see RG above). until_ns:
    judge only the records before it (--rg-until); whether the sampler ended
    its run is still read from the whole history. rows: the
    unknown_windows rows a declared window is read by (None: the product's,
    as load_product read them), passed to declared_windows. For a
    volume with its maintenance pass on, the objects series judged by the
    slope is its objects minus the receipts the history accounts for
    (_rg_minus_receipts): one per receipt request answered ok before the
    sample, capped at receipt_trim. Answered ok, not invoked: any other
    receipt stays in the judged series, the conservative side."""
    every_rec = recs
    if until_ns is not None:
        recs = [r for r in recs if r['mono_ns'] < until_ns]
    need = ('RESOURCE_SAMPLE_VERB', 'RESOURCE_SERIES', 'RESOURCE_CAP')
    if not all(hasattr(PRODUCT, n) for n in need):
        return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': [Coverage('the product names no resource sample reader: RG not judged')]}
    samples = [r for r in recs if r['kind'] == 'observe' and r.get('verb') == PRODUCT.RESOURCE_SAMPLE_VERB]
    f, notes, short = [], [], []
    series = {}   # (name, owner) -> [(hours, value)]
    series_ns = {}   # (name, owner) -> [(mono_ns, value)]: RG-IDLE's windows, in integer nanoseconds
    series_vol = {}   # (name, owner) -> the first volume its load is attributed to
    vol_conflict = {}   # (name, owner) -> the other volumes later samples named
    spec = {s[2]: s for s in PRODUCT.RESOURCE_SERIES}
    cons = getattr(PRODUCT, 'RESOURCE_CONSERVED', None)
    conserved = _rg_conserved_volumes(recs, cons) if cons else {}
    ckind, cowner, calloc, capp, cblock, cblock_default = PRODUCT.RESOURCE_CAP
    sf = getattr(PRODUCT, 'RESOURCE_STATE_FIELD', 'state')
    over_cap, assumed_block, cap_owners, cap_samples = {}, set(), set(), 0
    for r in samples:
        res = r.get('result') or {}
        t = r['mono_ns'] / 3.6e12
        for kind, owner_f, name, field, _, _, _ in PRODUCT.RESOURCE_SERIES:
            v = res.get(field)
            if res.get('kind') == kind and isinstance(v, (int, float)) and not isinstance(v, bool):
                series.setdefault((name, _rg_owner(res, owner_f)), []).append((t, v))
                series_ns.setdefault((name, _rg_owner(res, owner_f)), []).append((r['mono_ns'], v))
            # The volume is the lifetime's identity evidence, whatever metric
            # the sample read: every identity-bound sample of the kind (its
            # lifetime fields all read, not stopped or unread) establishes it
            # for each of the kind's series, the first one stays, a later one
            # with none never broadens the evidence, and one naming another
            # volume is a conflict.
            lifetime = getattr(PRODUCT, 'RESOURCE_LIFETIME', {}).get(kind, ())
            vol = res.get('volume')
            if (res.get('kind') == kind and vol and all(res.get(k) is not None for k in lifetime)
                    and res.get(sf) not in ('unread', 'stopped', 'absent')):
                key = (name, _rg_owner(res, owner_f))
                if key not in series_vol:
                    series_vol[key] = vol
                elif vol != series_vol[key]:
                    vol_conflict.setdefault(key, set()).add(vol)
        a, p, b = res.get(calloc), res.get(capp), res.get(cblock)
        if res.get('kind') == ckind and all(isinstance(x, int) and not isinstance(x, bool) for x in (a, p)):
            # One filesystem block of slack: the sample's measured block size. A
            # modern sample (one with a state) without it is no cap evidence (its
            # block size is owed, never assumed); a legacy sample (no state)
            # takes the reader's default, named.
            if not (isinstance(b, int) and not isinstance(b, bool) and b > 0):
                if sf in res:
                    continue
                b = cblock_default
                assumed_block.add(res.get(cowner))
            cap_samples += 1
            cap_owners.add(str(res.get(cowner)))
            if a > p + b:
                over_cap.setdefault(res.get(cowner), []).append((r['seq'], a, p, b))
    for owner, bad in sorted(over_cap.items(), key=lambda x: str(x[0])):
        seq, a, p, b = bad[0]
        f.append('%s: the store file allocated beyond its size and one %d-byte block in %d sample(s), first seq %d: allocated %d bytes, '
                 'apparent %d' % (owner, b, len(bad), seq, a, p))
    if assumed_block:
        notes.append(Note('the store cap\'s one-block slack: legacy samples (no state) of %s record no filesystem block size: %d assumed'
                          % (', '.join(sorted(str(o) for o in assumed_block)), cblock_default)))
    # The run's load, per hour by kind, run-wide and per volume. A series is
    # attributed its volume's load (a holder's: the volume it serves; a
    # volume's: its own) when that volume has any load of its own, else the
    # run-wide load.
    load_times = {}
    load_run, load_vol, amb_run, amb_vol = _rg_load(recs, load_times)
    idle_cfg = getattr(PRODUCT, 'RESOURCE_IDLE', None)
    idle_spans = _rg_idle_spans(recs, idle_cfg['reads'], idle_cfg.get('snapshot_verbs', ())) if idle_cfg else {}
    # Each volume's deletes (invokes of the delete verb naming it), as
    # (invoke_ns, complete_ns; inf with none), whatever their answer.
    late_dels = {}
    if idle_cfg and idle_cfg.get('delete_verb'):
        del_done = {r['of']: r['mono_ns'] for r in recs if r['kind'] == 'complete' and 'of' in r}
        for r in recs:
            if r['kind'] == 'invoke' and r.get('verb') == idle_cfg['delete_verb'] and r.get('volume'):
                late_dels.setdefault(r['volume'], []).append((r['mono_ns'], del_done.get(r['seq'], float('inf'))))
    excluded_late_delete = 0
    load_cov, lighter = {}, []
    judged = {name: [] for name in spec}       # name -> the owners of its judged series
    not_judged = {name: 0 for name in spec}
    cons_writes = None
    for (name, owner), pts in sorted(series.items(), key=lambda x: (x[0][0], str(x[0][1]))):
        _, _, _, _, rule, bound, unit = spec[name]
        pts_ns = sorted(series_ns.get((name, owner), ()))
        # Excluded, before the conservation dispatch: every objects series RG
        # would otherwise judge (by the slope, RG-IDLE or conservation)
        # whose volume has a delete record (any answer) in the series' late
        # window (its last RG_LATE_H after the warm-up, in integer ns) is
        # not judged, and counted: RG is then UNKNOWN, never PASS. A series
        # too short for RG to judge (RG's own test below, on the whole
        # series) and not conserved stays a not-judged note: judged by
        # nothing, a delete there hides nothing. The soak's generator
        # deletes only volumes too young for RG to judge (0).
        dvol = series_vol.get((name, owner))
        whole = sorted(pts)
        post_w = [t for t, _ in whole if t >= whole[0][0] + RG_WARMUP_H]
        too_short = len(post_w) < RG_MIN_POINTS or (post_w[-1] - post_w[0] if post_w else 0.0) < RG_MIN_SPAN_H - 1e-9
        conserved_here = bool(cons and name == cons['series'] and owner in conserved)
        if (idle_cfg and name == idle_cfg['series'] and dvol is not None and pts_ns and late_dels.get(dvol)
                and (conserved_here or not too_short)):
            hour_ns = 3600 * 10 ** 9
            t0n, t1n = pts_ns[0][0], pts_ns[-1][0]
            lwn = max(t1n - int(round(RG_LATE_H * hour_ns)), t0n + int(round(RG_WARMUP_H * hour_ns)))
            late = [a for a, b in late_dels[dvol] if a <= t1n and b >= lwn]
            if late:
                excluded_late_delete += 1
                lighter.append('excluded: late delete: %s %s: a delete of %s at hour %.2f in its late window (hours %.1f-%.1f): not judged'
                               % (name, owner, dvol, late[0] / float(hour_ns), lwn / float(hour_ns), t1n / float(hour_ns)))
                continue
        if cons and name == cons['series'] and owner in conserved:
            # The pass is off: the objects grow by design, judged by
            # conservation (RESOURCE_CONSERVED), never by the slope.
            if conserved[owner]:
                lighter.append('%s %s: %s: judged by neither the slope nor conservation' % (name, owner, conserved[owner]))
                continue
            if HOLDER_LOGS is None:
                lighter.append('%s %s: its maintenance pass is off: judged by conservation, which needs the holder logs '
                               '(--holder-logs): not judged' % (name, owner))
                continue
            if cons_writes is None:
                cons_writes, bad = _rg_holder_writes(HOLDER_LOGS, cons)
                budget_ns, assumed = _rg_budget_ns(recs)
                if bad:
                    notes.append(Note('conservation: %d cut-phase line(s) without their write counts, not counted' % bad))
                if assumed:
                    notes.append(Note('conservation: the sampler names no sweep budget: %d s assumed' % RG_DEFAULT_BUDGET_S))
            cpts = sorted((r['mono_ns'], r.get('from_wall_ns'), (r.get('result') or {}).get(cons['series']), r['seq']) for r in samples
                          if (r.get('result') or {}).get('kind') == 'volume' and (r.get('result') or {}).get('volume') == owner
                          and isinstance((r.get('result') or {}).get(cons['series']), int))
            cf, cn, why = _rg_conserve(owner, cpts, recs, cons_writes, budget_ns, cons)
            f += cf
            notes += [Note(n) for n in cn]
            if why:
                lighter.append(why)
            else:
                judged[name].append(owner)
            continue
        if cons and name == cons['series'] and owner is not None:
            # The pass is on: its operation receipts stay until the product
            # trims them; they are not judged as growth.
            done = _rg_receipts(recs, owner, cons)
            if done:
                raw = sorted((r['mono_ns'], r['seq'], (r.get('result') or {}).get(cons['series'])) for r in samples
                             if (r.get('result') or {}).get('kind') == 'volume' and (r.get('result') or {}).get('volume') == owner
                             and isinstance((r.get('result') or {}).get(cons['series']), int))
                adj = _rg_minus_receipts(raw, done, cons['receipt_trim'])
                pts = [(ns / 3.6e12, v) for ns, v in adj]
                pts_ns = sorted(adj)
                last = sum(1 for d in done if d < raw[-1][:2]) if raw else 0
                notes.append(Note('%s %s: receipts subtracted: %d (one per ok %s request; the product trims at %d%s)' % (
                    name, owner, min(last, cons['receipt_trim']), ' or '.join(cons['receipt_verbs']), cons['receipt_trim'],
                    ': capped' if last > cons['receipt_trim'] else '')))
        pts.sort()
        post = [(t, v) for t, v in pts if t >= pts[0][0] + RG_WARMUP_H]
        span = post[-1][0] - post[0][0] if post else 0.0
        what = '%s %s' % (name, owner)
        if len(post) < RG_MIN_POINTS or span < RG_MIN_SPAN_H - 1e-9:
            not_judged[name] += 1
            short.append('%s: %d sample(s) over %.1f h after its %g h warm-up: fewer than RG judges (%d over %g h): not judged'
                         % (what, len(post), span, RG_WARMUP_H, RG_MIN_POINTS, RG_MIN_SPAN_H))
            continue
        hours = 'hours %.1f-%.1f' % (post[0][0], post[-1][0])
        # RG-IDLE, classification first: a volume's objects series whose
        # volume had no operation across its whole late window is judged by
        # net zero growth alone (a spike that returns passes; the slope rule
        # does not judge it); every other series keeps the rules below.
        ivol = series_vol.get((name, owner))
        if (idle_cfg and rule == 'slope' and name == idle_cfg['series'] and ivol is not None and (name, owner) not in vol_conflict
                and idle_spans.get(ivol) and pts_ns):
            idle = _rg_idle(pts_ns, idle_spans[ivol])
            if idle is not None:
                load_cov.setdefault(name, {})[str(owner)] = {'attributed': 'volume %s' % ivol, 'comparable': False, 'idle': idle}
                judged[name].append(owner)
                lw = idle['late_window_h']
                if idle['grew']:
                    f.append('IDLE GROWTH: %s: no operation on its volume after hour %.2f (its whole late window, hours %.1f-%.1f, '
                             'idle): rose from %s (the first sample after its last operation, hour %.2f) to %s at its last sample '
                             '(hour %.2f), max %s' % (what, idle['last_operation_h'], lw[0], lw[1], idle['baseline'],
                                                      idle['baseline_h'], idle['last'], lw[1], idle['max']))
                else:
                    notes.append(Note('%s: idle after hour %.2f (no operation in its late window, hours %.1f-%.1f): net zero growth, '
                                      '%s at the first sample after its last operation, %s at its last, max %s'
                                      % (what, idle['last_operation_h'], lw[0], lw[1], idle['baseline'], idle['last'], idle['max'])))
                continue
        if rule == 'slope':
            slope, top = _rg_slope(post), max(v for _, v in post)
            late = [(t, v) for t, v in post if t >= post[-1][0] - RG_LATE_H]
            late_slope = _rg_slope(late) if len(late) > 1 else 0.0
            if slope > bound and late_slope > bound * RG_LATE_FRACTION:
                # A measured growth FAILs whatever the load.
                judged[name].append(owner)
                f.append('UNBOUNDED: %s: slope %s/h over %s, above %s/h, and still %s/h over the last %g h (above %s/h); max %s'
                         % (what, _rg_amount(slope, unit), hours, _rg_amount(bound, unit), _rg_amount(late_slope, unit), RG_LATE_H,
                            _rg_amount(bound * RG_LATE_FRACTION, unit), _rg_amount(top, unit)))
            else:
                # Bounded only under load comparable to the early hours.
                vol = series_vol.get((name, owner))
                if vol is None or (name, owner) in vol_conflict:
                    # Fail closed: no volume, or volumes that conflict.
                    other = sorted(vol_conflict.get((name, owner), ()))
                    det = {'attributed': ('conflict: volumes %s' % ', '.join([vol] + other)) if vol else 'no volume', 'comparable': False}
                    load_cov.setdefault(name, {})[str(owner)] = det
                    lighter.append('%s: %s: its bound not judged' % (
                        what, ('its volume attribution conflicts (volumes %s)' % ', '.join([vol] + other)) if vol
                        else 'no volume its load could be attributed to'))
                    continue
                own = load_vol.get(vol) or {}
                # A volume's objects whose volume had any operation of its
                # own while the series ran (its first sample to its last) are
                # held to its own windows (zeros where it counted no load
                # kind), never to the run-wide load.
                held_own = bool(idle_cfg and name == idle_cfg['series'] and pts_ns
                                and any(a <= pts_ns[-1][0] and b >= pts_ns[0][0] for a, b in idle_spans.get(vol, ())))
                counts = own if any(own.values()) or held_own else load_run
                ok, why, det = _rg_load_matched(pts[0][0], pts[-1][0], counts, amb_vol.get(vol) if counts is own else amb_run,
                                                load_times.get(vol if counts is own else None, {}))
                det['attributed'] = 'volume %s' % vol if counts is own else 'run-wide'
                det['comparable'] = ok
                load_cov.setdefault(name, {})[str(owner)] = det
                if not ok:
                    lighter.append('%s: %s (load %s): its bound not judged' % (what, why, det['attributed']))
                    continue
                # A growth that follows the operations shows in a lighter late
                # window at that window's share of its rate: the late slope is
                # judged scaled to the early load, by the lightest driving
                # kind's ratio (late-hour min / early median, at most 1): exact
                # for a per-operation growth, from above for a time-driven one.
                ratio = min(1.0, min(det['late_min'][k] / float(m) for k, m in det['early_median'].items()))
                scaled = late_slope / ratio
                det['load_ratio'], det['late_slope_scaled_per_h'] = round(ratio, 4), scaled
                if scaled > bound or (slope > bound and scaled > bound * RG_LATE_FRACTION):
                    det['comparable'] = False
                    lighter.append('%s: its late slope %s/h over the last %g h, scaled to the early load (load ratio %.4g, load %s), is '
                                   '%s/h, above %s/h: its bound not judged'
                                   % (what, _rg_amount(late_slope, unit), RG_LATE_H, ratio, det['attributed'], _rg_amount(scaled, unit),
                                      _rg_amount(bound if scaled > bound else bound * RG_LATE_FRACTION, unit)))
                    continue
                judged[name].append(owner)
                notes.append(Note('%s: slope %s/h over %s (bound %s/h), %s/h over the last %g h, max %s%s'
                                  % (what, _rg_amount(slope, unit), hours, _rg_amount(bound, unit), _rg_amount(late_slope, unit), RG_LATE_H,
                                     _rg_amount(top, unit), '' if slope <= bound else ': levels off')))
        elif rule == 'drain':
            windows = _rg_windows(post)
            vals = [v for _, v in post]
            floor, top = min(vals), max(vals)
            band = floor + bound * (top - floor)
            if not windows or any(not w for w in windows):
                not_judged[name] += 1
                short.append('%s: a %g h window without a sample over %s: the drain rule not judged' % (what, RG_WINDOW_H, hours))
                continue
            judged[name].append(owner)
            stuck = [i for i, w in enumerate(windows) if not any(v <= band for v in w)]
            if stuck:
                f.append('%s: never drained to within %g%% of its range above its floor (%s, top %s: at most %.4g %s) in %d of %d '
                         '%g h window(s), the last first: %s' % (what, bound * 100, floor, top, band, unit, len(stuck), len(windows),
                                                                 RG_WINDOW_H, ', '.join(str(i + 1) for i in stuck)))
            else:
                notes.append(Note('%s: drained to within %g%% of its range above its floor (%s, top %s) in each of %d %g h window(s) over %s'
                                  % (what, bound * 100, floor, top, len(windows), RG_WINDOW_H, hours)))
    total = sum(len(o) for o in judged.values())
    # Every owner the sampler saw active owes its evidence; one owner's
    # series prove nothing for another's.
    store_windows = _rg_store_windows(recs, UNKNOWN_WINDOWS if rows is None else rows)
    uncovered, tolerated, unread_report, excused = _rg_obligations(samples, spec, (calloc, capp), cblock, store_windows)
    # The coverage behind the verdict: per series name, the judged series and
    # their owners, and the series too short to judge; and what the run does
    # not sample at all.
    not_covered = dict(getattr(PRODUCT, 'RESOURCE_NOT_SAMPLED', ()))
    coverage = {name: {'judged': len(judged[name]), 'owners': sorted(str(o) for o in judged[name]), 'not_judged': not_judged[name]}
                for name in spec}
    coverage['not_covered'] = not_covered
    if idle_cfg and idle_cfg['series'] in coverage:
        coverage[idle_cfg['series']]['excluded_late_delete'] = excluded_late_delete
    # Reported, never judged: the series' slopes in coverage and notes only.
    coverage['reported'], reported_notes = _rg_reported(samples)
    for name, per in load_cov.items():
        coverage[name]['load'] = per
    last_h = int(max((r['mono_ns'] for r in recs), default=0) // 3600000000000)
    hourly = lambda by_h: [by_h.get(h, 0) for h in range(last_h + 1)]
    coverage['load'] = {'fraction': RG_LOAD_FRACTION, 'kinds': [k for k, _, _ in getattr(PRODUCT, 'RESOURCE_LOAD_KINDS', ())],
                        'run': {k: hourly(v) for k, v in load_run.items()},
                        'volumes': {vol: {k: hourly(v) for k, v in per.items()} for vol, per in sorted(load_vol.items())}}
    # The cap is judged on its own evidence: samples holding both sizes.
    coverage['store_cap'] = {'judged': cap_samples, 'owners': sorted(cap_owners)}
    cov_notes = []
    for name in spec:
        c = coverage[name]
        if c['judged']:
            cov_notes.append(Note('coverage: %s judged on %d series (%s)%s%s' % (
                name, c['judged'], ', '.join(c['owners']),
                ': n = 1, a claim about that one owner' if c['judged'] == 1 else '',
                '; %d shorter series not judged' % c['not_judged'] if c['not_judged'] else '')))
    if cap_samples:
        cov_notes.append(Note('coverage: store cap judged on %d sample(s) of %s' % (cap_samples, ', '.join(sorted(cap_owners)))))
    cov_notes += [Note('%s: not covered by this run (%s)' % (who, why)) for who, why in sorted(not_covered.items())]
    cov_notes += [Note(n) for n in reported_notes]
    notes = cov_notes + notes + [Note(s) for s in short]
    capped = _rg_capped(every_rec)
    coverage['capped'] = capped
    # The read-gap disclosure is computed before any verdict and travels
    # with every one: a FAIL keeps its precedence and its disclosure.
    coverage['uncovered'] = [u for u, _ in uncovered]
    coverage['unread'] = unread_report
    coverage['excused'] = excused
    notes += [Note(t) for t in tolerated]
    for owner, e in sorted(excused.items()):
        notes.append(Note('%s: its %s unread in %d sample(s) excused (seq %s): inside the declared fault window %s' % (
            owner, e['read'], e['count'], ', '.join(map(str, e['seqs'])), '; '.join(
                '%s (apply seq %d, proven at %d, %s; scope %s: the shared store the read is on)' % (
                    w['fault_key'], w['apply_seq'], w['proof_seq'],
                    'ended at %d' % w['end_seq'] if w['end_seq'] is not None else 'never ended: to the end of the history', w['scope'])
                for w in e['windows']))))
    if f:
        return {'verdict': 'FAIL', 'findings': f + [Note('capped: ' + c) for c in capped] + [Note(why) for _, why in uncovered]
                + [Note(w) for w in lighter] + notes,
                'judged': total, 'coverage': coverage}
    if not samples:
        return {'verdict': 'UNKNOWN', 'judged': 0, 'findings': [Coverage('no resource sample in the history: RG not exercised')] + cov_notes,
                'coverage': coverage}
    missing = [Coverage('capped: ' + c) for c in capped]
    missing += [Coverage(why) for _, why in uncovered]
    missing += [Coverage(w) for w in lighter]
    missing += [Coverage('no %s series with enough samples to judge: RG never PASSes on too few samples' % n) for n in spec if not judged[n]]
    if not cap_samples:
        missing.append(Coverage('no sample holds both %s and %s: the store cap not judged' % (calloc, capp)))
    if missing:
        return {'verdict': 'UNKNOWN', 'judged': total, 'coverage': coverage, 'findings': missing + notes}
    return {'verdict': 'PASS', 'findings': notes, 'judged': total, 'coverage': coverage}


def _rg_capped(recs):
    """Why a cap ended the soak before RG's window closed ([] when none):
    no sampler end record (the run was cut), a sampler stopped by its
    duration or its context before every activity it waited for ended, or
    an activity it waited for that its own hard bound ended (the reader's
    RESOURCE_CAPPED_STOPS). RG combines every sampler's samples, so every
    sampler is judged, and none is dropped:
    - each end is bound to its own start by start_token (an end without a
      token, from an older sampler, to the one start between it and the
      previous end, when there is exactly one); its stopped_by is judged,
      and every record of each verb it waited for from its start on: a
      hard-bound stop is kept whatever record of the same verb follows;
    - a start with no end of its own is a sampler a cap cut, and the verbs
      it waited for are judged from it on too;
    - an end whose start cannot be found (with a token or without), or two
      samplers whose scopes overlap, is capped, and an end without its
      start is judged on the whole history.
    A record before the first start is in no sampler's scope."""
    verb = getattr(PRODUCT, 'RESOURCE_END_VERB', None)
    if verb is None:
        return []
    obs = [r for r in recs if r['kind'] == 'observe']
    ends = [i for i, r in enumerate(obs) if r.get('verb') == verb]
    if not ends:
        return ['no %s record: the sampler did not end its run (a cap cut it)' % verb]
    sverb = getattr(PRODUCT, 'RESOURCE_START_VERB', None)
    starts = [i for i, r in enumerate(obs) if sverb and r.get('verb') == sverb]
    token = lambda i: (obs[i].get('result') or {}).get('start_token')
    seq = lambda i: obs[i].get('seq')
    stops = getattr(PRODUCT, 'RESOURCE_CAPPED_STOPS', ())
    out, seen, used, pairs = [], set(), set(), []

    def awaited(verbs, scope):
        for v in verbs or ():
            for r in scope:
                stop = (r.get('result') or {}).get('stopped_by') if r.get('verb') == v else None
                if stop in stops and (v, r.get('seq')) not in seen:
                    seen.add((v, r.get('seq')))
                    out.append('%s: stopped by %s (seq %s)' % (v, stop, r.get('seq')))
    prev = -1
    for e in ends:
        end = obs[e].get('result') or {}
        tok = end.get('start_token')
        if tok:
            own = [i for i in starts if i < e and token(i) == tok and i not in used]
        else:
            between = [i for i in starts if prev < i < e and i not in used]
            own = between if len(between) == 1 and not token(between[0]) else []
            if len(between) > 1:
                out.append('the sampler ended at seq %s names no start_token and %d starts precede it: unmatched' % (seq(e), len(between)))
        who = 'the sampler' if len(ends) == 1 else 'the sampler ended at seq %s' % seq(e)
        if own:
            used.add(own[-1])
            pairs.append((own[-1], e))
            scope = obs[own[-1] + 1:]
        else:
            # An end that binds to no start is always capped, a tokenless
            # one included: never silently judged as if it had a scope.
            out.append('%s: no %s of its own (unmatched): judged on the whole history' % (who, sverb))
            scope = obs
        if end.get('stopped_by') != 'until':
            out.append('%s stopped by its %s, not at the end of %s' % (who, end.get('stopped_by'), ', '.join(end.get('until') or ()) or 'its activities'))
        awaited(end.get('until'), scope)
        prev = e
    for i in starts:
        if i not in used:
            out.append('the sampler started at seq %s has no %s of its own (a cap cut it)' % (seq(i), verb))
            awaited((obs[i].get('result') or {}).get('until'), obs[i + 1:])
    pairs.sort()
    for (s1, e1), (s2, e2) in zip(pairs, pairs[1:]):
        if s2 < e1:
            out.append('the samplers started at seq %s and seq %s overlap: their scopes are not separable' % (seq(s1), seq(s2)))
    return out


def _rg_store_windows(recs, rows):
    """The declared fault windows (declared_windows over rows) that cover
    the store a volume's listing reads: a row's declared scope
    shared_backend (the fault's process is the shared backend store). Each
    with the seq of its apply's invoke."""
    ops_ = operations(recs)
    apply_of = {comp['seq']: inv['seq'] for inv, comp in ops_ if comp is not None}
    return [dict(w, apply_seq=apply_of[w['proof_seq']]) for w in declared_windows(ops_, rows=rows) if w['scope'] == 'shared_backend']


def _rg_covering(windows, r):
    """The store windows a sample record was made inside (after the apply's
    ok completion, before or at the window's end; an unclosed one runs to
    the end of the history) that cover its volume (the apply names none, or
    names it)."""
    vol = (r.get('result') or {}).get('volume') or r.get('volume')
    return [w for w in windows if w['proof_seq'] < r['seq'] and (w['end_seq'] is None or r['seq'] <= w['end_seq'])
            and (not w['volumes'] or vol in w['volumes'])]


def _rg_obligations(samples, spec, cap_fields, block_field=None, windows=()):
    """([(owner, why)] of the owners not covered, [notes of tolerated gaps],
    {owner: {value: {whole, last_8h}}} of the values unread: each window's
    unread count, active samples and fraction, the last 8 h being the late
    slope's window, counted back from the owner's last active sample
    (report only: the rule is the whole span's). Every other owed read is
    reported the same way, with what it is bound to: a holder's identity
    or a volume's listing unread under its name ({name: {identity or
    listing: ...}}; a holder's process identity unbound, never assumed),
    counted back from that name's last sample; and the holders'
    enumeration (the reader's RESOURCE_ENUMERATION_KIND: {kind:
    {enumeration: ...}}), by sweep, counted back from the last sweep.
    A holder lifetime seen active owes each holder series' value and the
    cap's in at most RG_MAX_UNREAD_FRACTION of its active samples unread; a
    holder (by name) and a volume owe their identity and listing read in
    at most that fraction of their samples. Stopped and absent samples owe
    nothing. A sample of a kind read from the store (the reader's
    RESOURCE_STORE_READS: a volume's listing) unread inside one of windows
    (the store windows, _rg_store_windows) owes nothing either: it is not
    counted at all, and the fourth result names it ({name: {read,
    count, seqs, windows}})."""
    sf, uf = getattr(PRODUCT, 'RESOURCE_STATE_FIELD', 'state'), getattr(PRODUCT, 'RESOURCE_UNREAD_FIELD', 'unread')
    fields = {}
    for kind, owner_f, _, field, _, _, _ in PRODUCT.RESOURCE_SERIES:
        fields.setdefault(kind, (owner_f, []))[1].append(field)
    ckind = PRODUCT.RESOURCE_CAP[0]
    if ckind in fields:
        fields[ckind][1].extend(cap_fields)
    active, gaps, seen, unread_state, times = {}, {}, {}, {}, {}   # times: owner -> [(hours, [values unread])]
    name_pts, name_kind, sweep_t = {}, {}, {}   # name -> [(hours, unread)]; tick -> its hours
    ekind = getattr(PRODUCT, 'RESOURCE_ENUMERATION_KIND', None)
    failed_ticks = set()
    excused = {}
    lifetimes = getattr(PRODUCT, 'RESOURCE_LIFETIME', {})
    store_kinds = getattr(PRODUCT, 'RESOURCE_STORE_READS', ())
    for r in samples:
        res = r.get('result') or {}
        kind = res.get('kind')
        t = r['mono_ns'] / 3.6e12
        tick = res.get('tick')
        sweep_t[tick] = min(sweep_t.get(tick, t), t)
        if ekind and kind == ekind:
            failed_ticks.add(tick)
        if kind not in fields:
            continue
        owner_f, need = fields[kind]
        name = str(res.get(owner_f))
        state = res.get(sf)
        if state is None:   # an older record: active when it names its lifetime or holds its value
            lifetime = lifetimes.get(kind, ())
            state = 'active' if (all(res.get(k) is not None for k in lifetime) if lifetime else any(res.get(k) is not None for k in need)) else 'unread'
        inside = _rg_covering(windows, r) if state == 'unread' and kind in store_kinds else []
        if inside:
            # Read from the store a declared window paused: owed nothing.
            e = excused.setdefault(name, {'read': 'identity' if kind in lifetimes else 'listing', 'count': 0, 'seqs': [], 'windows': []})
            e['count'] += 1
            e['seqs'].append(r['seq'])
            for w in inside:
                row = {'fault_key': w['key'], 'scope': w['scope'], 'apply_seq': w['apply_seq'], 'proof_seq': w['proof_seq'], 'end_seq': w['end_seq']}
                if row not in e['windows']:
                    e['windows'].append(row)
            continue
        seen[name] = seen.get(name, 0) + 1
        name_pts.setdefault(name, []).append((t, state == 'unread'))
        name_kind[name] = kind
        if state == 'unread':
            unread_state[name] = unread_state.get(name, 0) + 1
            continue
        if state != 'active':
            continue
        owner = str(_rg_owner(res, owner_f))
        active[owner] = active.get(owner, 0) + 1
        listed = res.get(uf)
        missed = []
        # A modern sample (with a state) also owes its measured block size.
        owed = need + [block_field] if block_field and kind == ckind and sf in res else need
        for k in owed:
            if res.get(k) is None and (k in listed if isinstance(listed, list) else True):
                gaps.setdefault(owner, {})[k] = gaps.setdefault(owner, {}).get(k, 0) + 1
                missed.append(k)
        times.setdefault(owner, []).append((t, missed))
    uncovered, tolerated, report = [], [], {}

    def spans(n, total, late):
        n8 = sum(1 for u in late if u)
        return {'whole': {'unread': n, 'samples': total, 'fraction': n / float(total) if total else 0.0},
                'last_8h': {'unread': n8, 'samples': len(late), 'fraction': n8 / float(len(late)) if late else 0.0}}

    def judge(key, what, n, total):
        if n > RG_MAX_UNREAD_FRACTION * total:
            uncovered.append((key, what + ': not covered'))
        else:
            tolerated.append(what + ' (tolerated: at most %g%% of the whole span)' % (RG_MAX_UNREAD_FRACTION * 100))
    for name, n in sorted(unread_state.items()):
        pts = sorted(name_pts[name])
        late = [u for t, u in pts if t >= pts[-1][0] - RG_LATE_H]
        read = 'identity' if name_kind[name] in lifetimes else 'listing'
        w = spans(n, seen[name], late)
        w['bound_to'] = ('the holder name %s; its process identity unbound (not read)' % name if read == 'identity'
                         else 'the %s %s' % (name_kind[name], name))
        report.setdefault(name, {})[read] = w
        judge(name, '%s: its %s unread in %d of %d sample(s), %d of %d over the last %g h' % (
            name, read, n, seen[name], w['last_8h']['unread'], len(late), RG_LATE_H), n, seen[name])
    # The enumeration of the holders: a sweep whose ledger read failed is
    # owed too (the holders it could not name).
    if failed_ticks:
        last = max(sweep_t.values())
        late = [k in failed_ticks for k, t in sweep_t.items() if t >= last - RG_LATE_H]
        w = spans(len(failed_ticks), len(sweep_t), late)
        w['bound_to'] = 'the sweep: each sweep\'s enumeration of the holders'
        report.setdefault(ekind, {})['enumeration'] = w
        judge(ekind, 'the holders\' enumeration (%s) unread in %d of %d sweep(s), %d of %d over the last %g h' % (
            ekind, len(failed_ticks), len(sweep_t), w['last_8h']['unread'], len(late), RG_LATE_H), len(failed_ticks), len(sweep_t))
    for owner, per in sorted(gaps.items()):
        pts = times[owner]
        late = [m for t, m in pts if t >= pts[-1][0] - RG_LATE_H]
        for k, n in sorted(per.items()):
            n8 = sum(1 for m in late if k in m)
            report.setdefault(owner, {})[k] = {
                'whole': {'unread': n, 'samples': active[owner], 'fraction': n / float(active[owner])},
                'last_8h': {'unread': n8, 'samples': len(late), 'fraction': n8 / float(len(late)) if late else 0.0}}
            what = '%s: %s unread in %d of its %d active sample(s), %d of %d over the last %g h' % (
                owner, k, n, active[owner], n8, len(late), RG_LATE_H)
            if n > RG_MAX_UNREAD_FRACTION * active[owner]:
                uncovered.append((owner, what + ': not covered'))
            else:
                tolerated.append(what + ' (tolerated: at most %g%% of the whole span)' % (RG_MAX_UNREAD_FRACTION * 100))
    return uncovered, tolerated, report, excused


CHECKERS = {'AW': aw, 'BL': bl, 'NB': nb, 'C0': c0, 'C0S': c0s, 'C1': with_declared_loss('C1', c1), 'C2': c2, 'C3': c3, 'C5': c5, 'C6': c6, 'C7': c7, 'DUR': with_declared_loss('DUR', dur), 'MO': mo, 'TM': tm, 'VF': vf, 'FM': fm, 'NH': nh, 'WP': wp, 'GT': gt, 'UP': up, 'RG': rg}
# The --only rule keeps every checker run and written. A checker named here gates a
# run only where a scenario names it in --checkers: never by default, and its
# violation is not a non-gating one under --only. WP, a budget ruled for a
# named run shape (the v1.1 cost table), is selectable, required of no scenario
# that does not name it. GT judges a nightly row's named product tests: UP
# judges the upgrade and the old build put back, which only an upgrade
# scenario exercises: each selectable, required of no scenario that does not
# name it. C0S, C0's structural subset, is the whole-history check of a
# concurrent history (the L runs): selectable, required where named.
NAMED_ONLY = ('GT', 'UP', 'WP', 'RG', 'C0S')

load_product(DEFAULT_PRODUCT)   # the default; main() loads --product over it


def check(lines, rg_until=None):
    """Every checker's verdict on the history. rg_until (--rg-until): RG
    judged only before that bound, resolved on the whole history once it is
    known to be whole; raises RgUntilRefused when it names no bound."""
    if rg_until is not None:
        rg_until_parse(rg_until)
    try:
        recs = read_history(lines)
    except Malformed as e:
        return {name: mark({'verdict': 'UNKNOWN', 'judged': 0, 'findings': ['history unreadable: %s' % e]}) for name in CHECKERS}
    # Positive evidence first: an empty history, or one that does not end with
    # the writer's end record (a crashed runner, a truncated copy), is not a
    # run; every checker fails it rather than pass on what it never saw.
    if not recs:
        return {name: mark({'verdict': 'FAIL', 'judged': 0, 'findings': [Finding('empty history: no evidence', 'incomplete_history')]}) for name in CHECKERS}
    if recs[-1]['kind'] != 'end':
        return {name: mark({'verdict': 'FAIL', 'judged': 0, 'findings': [Finding('the history has no end record: incomplete evidence (seq %d is the last)' % recs[-1]['seq'], 'incomplete_history')]}) for name in CHECKERS}
    # A refusal the product reader says changed something (a replay that
    # removes an earlier attempt's record) is read as unknown by every
    # checker, and placed like any unknown.
    reread = PRODUCT.replay_refusals(recs) if hasattr(PRODUCT, 'replay_refusals') else {}
    if reread:
        recs = [dict(r, outcome='unknown', result=dict(r.get('result') or {}, reread_unknown=reread[r['seq']]))
                if r['kind'] == 'complete' and r['seq'] in reread else r for r in recs]
    bound = None
    if rg_until is not None:
        bound, source = rg_until_bound(recs, rg_until)
    out = {}
    for name, fn in CHECKERS.items():
        try:
            out[name] = fn(recs, until_ns=bound) if name == 'RG' and bound is not None else fn(recs)
        except (KeyError, TypeError) as e:
            out[name] = {'verdict': 'UNKNOWN', 'findings': ['record without a field the checker needs: %r' % (e,)]}
        # Every verdict carries its own count ("judged": the items the checker
        # actually judged); a verdict that judged nothing says 0.
        out[name].setdefault('judged', 0)
        if out[name]['verdict'] == 'PASS' and not out[name]['judged']:
            # Never reached by a checker (each one says "not exercised"
            # itself, and a test holds every checker to it); kept so a new
            # checker cannot PASS on nothing.
            out[name] = {'verdict': 'FAIL', 'judged': 0,
                         'findings': [Coverage('PASS with nothing judged: %s not exercised' % name)] + notes_of(out[name]['findings'])}
    if bound is not None and 'RG' in out:
        rg_until_note(out['RG'], bound, source, recs[-1]['mono_ns'])
    for v in out.values():
        mark(v)
    return out


def mark(v):
    """Write a verdict's kinds: one per finding, and a FAIL's fail_kind."""
    # A PASS breaks no rule: its findings are context.
    v['kinds'] = ['note' if v['verdict'] == 'PASS' else kind_of(x) for x in v['findings']]
    if v['verdict'] == 'FAIL':
        v['fail_kind'] = fail_kind(v['findings'])
    return v


# The 1 h smoke row (--rg-short here and in soak_verdict.py; soak-24h.yaml
# rg_short): RG judges a series only with RG_MIN_POINTS points over
# RG_MIN_SPAN_H hours after its RG_WARMUP_H warm-up, so a run shorter than
# both can never PASS RG. On that row RG still runs and its answer must be
# UNKNOWN for the span alone (rg_span_only, the one definition both steps
# use). Refused on a window, or a recorded run, RG can judge.
RG_SHORT_LINE = 'RG: not judgeable at 1 h (by design; judged in soak 4)'
RG_SHORT_MAX_WINDOW_S = (RG_WARMUP_H + RG_MIN_SPAN_H) * 3600
RG_SHORT_COVERAGE = re.compile(r'^no (\S+) series with enough samples to judge: RG never PASSes on too few samples$')
RG_SHORT_NOTE = re.compile(r'^(\S+) (.+): (\d+) sample\(s\) over ([0-9.]+) h after its [0-9.]+ h warm-up: '
                           r'fewer than RG judges \(\d+ over [0-9.]+ h\): not judged$')


def _rg_unread_counts(node):
    """Every 'unread' count in RG's unread report (nested dicts)."""
    if isinstance(node, dict):
        for k, v in node.items():
            if k == 'unread' and isinstance(v, (int, float)) and not isinstance(v, bool):
                yield v
            else:
                yield from _rg_unread_counts(v)


def rg_run_series(lines):
    """The series RG owes for this run, from the same source RG reads: the
    product reader's RESOURCE_SAMPLE_VERB records and RESOURCE_SERIES, each
    series one (name, owner) with _rg_owner, a numeric value making a
    point. lines: the history's lines (the product loaded). Returns (series
    names in the reader's order, the set of (name, owner) the run's samples
    hold, the run's recorded extent in seconds: the largest of the
    history's first to last record, each sampler window (the reader's
    RESOURCE_START_VERB to RESOURCE_END_VERB, or to the history's last
    record when it never ended) and the first to last sample, on the
    history's clock)."""
    prod = PRODUCT
    names = tuple(sp[2] for sp in prod.RESOURCE_SERIES)
    sverb, everb = getattr(prod, 'RESOURCE_START_VERB', None), getattr(prod, 'RESOURCE_END_VERB', None)
    series, lo, hi, first, last, starts, ends = set(), None, None, None, None, [], []
    for line in lines:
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
                series.add((name, str(_rg_owner(res, owner_f))))
    spans = [0.0]
    if lo is not None:
        spans.append((hi - lo) / 1e9)
    if first is not None:
        spans.append((last - first) / 1e9)
    for st in starts:
        after = [e for e in ends if e >= st]
        spans.append(((min(after) if after else last) - st) / 1e9)
    return names, series, max(spans)


def rg_short_refusal(window_s, span_s):
    """Why the 1 h row's switch is refused, or None: the declared window, or
    the run's recorded extent, is long enough for RG to judge."""
    if window_s >= RG_SHORT_MAX_WINDOW_S:
        return ('rg_short: the window (%g s) is long enough for RG to judge (%g s): RG stays deciding'
                % (window_s, RG_SHORT_MAX_WINDOW_S))
    if span_s >= RG_SHORT_MAX_WINDOW_S:
        return ('rg_short: the run\'s samples span %g s, long enough for RG to judge (%g s), whatever the '
                'window given (%g s): RG stays deciding' % (span_s, RG_SHORT_MAX_WINDOW_S, window_s))
    return None


class RgUntilRefused(ValueError):
    """--rg-until names no usable bound (exit 2)."""


RG_UNTIL_FROM_MANIFEST = "the generator's RG manifest (late_start_ns)"


def rg_until_parse(until):
    """--rg-until's value: 'late', or a positive time on the history's clock
    (mono_ns) as an int. Raises RgUntilRefused otherwise."""
    if until == 'late':
        return 'late'
    try:
        bound = int(until)
    except (TypeError, ValueError):
        raise RgUntilRefused("--rg-until %r: a time on the history's clock (mono_ns) or late" % (until,))
    if bound <= 0:
        raise RgUntilRefused("--rg-until %r: a positive time on the history's clock (mono_ns)" % (until,))
    return bound


def rg_until_bound(recs, until):
    """The bound --rg-until names on this history: (bound_ns, source). late:
    the late window's start from the generator's RG manifest (rg_late_receipt
    late_start_ns, one definition with the receipt and soak_verdict.py).
    Raises RgUntilRefused without one."""
    until = rg_until_parse(until)
    if until != 'late':
        return until, 'given (mono_ns)'
    rlr = _load_module('rg_late_receipt', os.path.dirname(os.path.abspath(__file__)))
    bound = rlr.late_start_ns(recs)
    if bound is None:
        raise RgUntilRefused("--rg-until late: the history holds no generator RG manifest naming the late window's start")
    return bound, RG_UNTIL_FROM_MANIFEST


def rg_until_note(v, bound, source, run_end):
    """RG's bounded verdict names the late window it did not judge."""
    gap = ('late window NOT judged by RG: mono_ns %d to the run end %d (%.2f h)'
           % (bound, run_end, max(0, run_end - bound) / 3.6e12))
    v['findings'] = list(v['findings']) + [Note('RG judged only before the bound (--rg-until, %s): %s' % (source, gap))]
    v['rg_until'] = {'bound_ns': bound, 'run_end_ns': run_end, 'from': source, 'not_judged': gap}
    return v


def rg_span_only(v, names, series):
    """The 1 h row's RG predicate, UNKNOWN for the span alone: (accepted,
    [why not]). v: RG's verdict (checks.json's RG); names, series: what the
    run owes (rg_run_series). Accepted only when RG answered UNKNOWN, not
    blocked, every coverage finding is a series name's 'no ... series with
    enough samples' and each name has at least one series, every
    not-judged series' note gives a span below RG_MIN_SPAN_H, nothing is
    capped or uncovered and no value went unread."""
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
        if float(m.group(4)) >= RG_MIN_SPAN_H:
            why.append('RG series %s %s not judged with a span of %s h, not below %g h: short on points, not on span'
                       % (m.group(1), m.group(2), m.group(4), RG_MIN_SPAN_H))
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
    unread = sum(_rg_unread_counts(cov.get('unread')))
    if unread:
        why.append('RG reports %d unread value(s)' % unread)
    return not why, why


def main(argv):
    p = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    p.add_argument('history')
    p.add_argument('--json')
    p.add_argument('--product', default=DEFAULT_PRODUCT,
                   help='the product description directory (holds checks.json); default: the block product')
    p.add_argument('--checkers',
                   help='comma-separated checkers whose verdicts decide the exit code (default: all but %s, '
                        'which decide only where named); every checker is still run and written to --json'
                        % ', '.join(NAMED_ONLY))
    p.add_argument('--only', action='store_true',
                   help='the --checkers set GATES the run (r2.527); every checker still runs, is written and printed; '
                        'a violation in a non-gating checker prints FAIL (non-gating) and fails the run unless that '
                        'checker is --blocked; a coverage-only result there does not')
    p.add_argument('--blocked', action='append', default=[], metavar='NAME=WHY',
                   help='a checker that cannot judge this run (a product defect it would only report again): it '
                        'still runs and is written, marked blocked with WHY, decides nothing, and the summary says '
                        'the run is NOT verified by it (repeatable)')
    p.add_argument('--not-applicable', action='append', default=[], metavar='NAME=WHY',
                   help='a checker whose precondition this history does not hold (WHY names it; a concurrent '
                        'history: one-at-a-time precondition): it still runs, is written with verdict '
                        'NOT_APPLICABLE and its own verdict beside, decides nothing, is never PASS, and is '
                        'listed first on stdout and stderr; it cannot gate the run (repeatable)')
    p.add_argument('--holder-logs', metavar='DIR',
                   help="RG's conservation rule: a directory of the holders' logs (every *.log below it), read for the "
                        'cut-phase lines of a volume whose maintenance pass is off; without it such a volume is not '
                        'judged (UNKNOWN)')
    p.add_argument('--rg-short', action='store_true',
                   help='the 1 h smoke row (soak_verdict.py --rg-short): an RG that is UNKNOWN for the span alone '
                        '(rg_span_only) does not fail the run and its line says so; any other RG answer fails it, '
                        'PASS and a blocked RG included; needs --window and RG in --checkers, and is refused on a '
                        'window, or a recorded run, RG can judge')
    p.add_argument('--window', type=float, help='with --rg-short: the declared window, seconds (soak_verdict.py --window)')
    p.add_argument('--rg-until', metavar='NS|late',
                   help="RG judged only on the records before this time (mono_ns), or 'late': the late window's start "
                        "from the generator's RG manifest. The whole history is still checked for its end record and "
                        'every other checker reads it whole; RG\'s verdict and the summary name the late window, from '
                        'the bound to the run\'s end, as NOT judged')
    a = p.parse_args(argv)
    if a.rg_short and a.window is None:
        p.error('--rg-short needs --window (the declared window, seconds)')
    load_product(a.product)
    global HOLDER_LOGS
    if a.holder_logs:
        if not os.path.isdir(a.holder_logs):
            p.error('--holder-logs %s: not a directory' % a.holder_logs)
        HOLDER_LOGS = sorted(os.path.join(d, n) for d, _, ns in os.walk(a.holder_logs) for n in ns if n.endswith('.log'))
    required = sorted(c for c in CHECKERS if c not in NAMED_ONLY)
    if a.checkers:
        required = [c.strip() for c in a.checkers.split(',') if c.strip()]
        bad = [c for c in required if c not in CHECKERS]
        if bad or not required:
            p.error('unknown checker(s) %s; known: %s' % (', '.join(bad) or '(none given)', ', '.join(sorted(CHECKERS))))
    if a.only and not a.checkers:
        p.error('--only needs --checkers')
    blocked = {}
    for b in a.blocked:
        name, _, why = b.partition('=')
        if name not in CHECKERS or not why.strip():
            p.error('--blocked %r: NAME=WHY with a known checker and a reason' % b)
        blocked[name] = why.strip()
    not_applicable = {}
    for b in a.not_applicable:
        name, _, why = b.partition('=')
        if name not in CHECKERS or not why.strip():
            p.error('--not-applicable %r: NAME=WHY with a known checker and the precondition it needs' % b)
        if name in required or name in blocked:
            p.error('--not-applicable %s: a checker not applicable cannot gate the run or be blocked; '
                    'name the gating set with --checkers' % name)
        not_applicable[name] = why.strip()
    with open(a.history, encoding='utf-8') as fh:
        lines = fh.read().splitlines()
    rg_short = None
    if a.rg_short:
        rg_names, rg_series, rg_span = rg_run_series(lines)
        refused = rg_short_refusal(a.window, rg_span)
        if 'RG' not in required:
            # The row's switch judges RG: RG must decide the run.
            refused = 'rg_short: RG is not in the deciding set (--checkers %s): the 1 h row judges RG' % ','.join(required)
        if refused:
            print('history check: refused: %s' % refused, file=sys.stderr)
            return 2
    try:
        result = check(lines, rg_until=a.rg_until)
    except RgUntilRefused as e:
        print('history check: refused: %s' % e, file=sys.stderr)
        return 2
    # r2.527: --only marks which checkers GATE the run; it never drops a
    # result. Every checker runs and is written and printed; a violation in a
    # non-gating checker prints "FAIL (non-gating)" and fails the run unless
    # that checker is blocked; a coverage-only result there does not.
    unlisted_violations = []
    if a.only:
        unlisted_violations = [name for name, v in sorted(result.items())
                               if name not in required and name not in blocked and name not in not_applicable and name not in NAMED_ONLY
                               and v['verdict'] == 'FAIL' and v.get('fail_kind') != 'coverage']
    for name, why in blocked.items():
        result[name] = dict(result[name], blocked=why)
    if a.rg_short:
        # (accepted, why not): the predicate soak_verdict.py's row uses, on
        # RG's verdict as written (a blocked RG carries 'blocked', which the
        # predicate rejects). The step passes on RG only when it accepts.
        rg_short = rg_span_only(result.get('RG'), rg_names, rg_series)
    # Never PASS: the verdict written is NOT_APPLICABLE, the checker's own
    # beside it, so no reader takes a precondition not held for a PASS.
    for name, why in not_applicable.items():
        result[name] = dict(result[name], verdict='NOT_APPLICABLE', own_verdict=result[name]['verdict'], not_applicable=why)
    text = json.dumps(result, indent=1, sort_keys=True)
    if a.json:
        with open(a.json, 'w', encoding='utf-8') as fh:
            fh.write(text + '\n')
    if not_applicable:
        # The run's header: what its verdict does not cover, on stdout and
        # stderr both.
        line = 'NOT APPLICABLE on this history: ' + ', '.join('%s (%s)' % (n, not_applicable[n]) for n in sorted(not_applicable))
        print(line)
        print(line, file=sys.stderr)
    for name, v in sorted(result.items()):
        if name in not_applicable:
            print('%s NOT_APPLICABLE: %s; its own verdict %s' % (name, not_applicable[name], v['own_verdict']))
            continue
        if name in blocked:
            print('%s BLOCKED: did not judge (%s); its own verdict %s' % (name, blocked[name], v['verdict']))
            continue
        shown = v['verdict'] + (' (coverage)' if v.get('fail_kind') == 'coverage' else '')
        if name == 'RG' and rg_short and rg_short[0]:
            shown += ' (the 1 h row: not judgeable at 1 h)'
        if name == 'RG' and v.get('rg_until'):
            shown += ' (' + v['rg_until']['not_judged'] + ')'
        unnamed = ' (not named)' if name in NAMED_ONLY else (' (non-gating)' if a.only else ' (not required)')
        print('%s %s%s%s' % (name, shown, '' if name in required else unnamed,
                             (': ' + '; '.join(v['findings'][:3])) if v['findings'] else ''))
    if blocked:
        # Said on stdout and stderr both: a green run is not verified by a
        # blocked checker, whatever the exit status.
        line = 'NOT VERIFIED by %s: %s' % (', '.join(sorted(blocked)), '; '.join('%s blocked (%s)' % (n, blocked[n]) for n in sorted(blocked)))
        print(line)
        print(line, file=sys.stderr)
    failed = ['%s %s' % (name, result[name]['verdict']) for name in required
              if name not in blocked and result[name]['verdict'] != 'PASS' and not (name == 'RG' and rg_short)]
    if rg_short and rg_short[0]:
        print(RG_SHORT_LINE)
    elif rg_short:
        # Every answer the predicate rejects fails the row: PASS and a
        # blocked RG included.
        failed.insert(0, 'RG %s (the 1 h row: not UNKNOWN for the span alone)'
                      % ('BLOCKED' if 'RG' in blocked else result['RG']['verdict']))
        print('RG on the 1 h row: not UNKNOWN for the span alone: ' + '; '.join(rg_short[1][:5]), file=sys.stderr)
    failed += ['%s FAIL (non-gating): a violation' % name for name in unlisted_violations]
    if failed:
        # On stderr too: a caller that shows only stderr (a scenario's exec
        # step) then names why the exit status is 1.
        print('required checker(s) not PASS: ' + ', '.join(failed), file=sys.stderr)
    return 0 if not failed else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
