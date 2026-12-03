# Shared checker leaves

`facts.py` owns `read_ledger`, `lease_bound`, `ack_window` and `resources_absent`. Packet adapters
call these entries; they do not retain a second structural or timing predicate.
The library uses only Python's standard library. Pure fact functions perform
no host actions; the separate authenticated absence CLI observes local
inventories read-only and performs no cleanup, SSH or ownership operation.

`read_ledger(bytes, mode)` returns records keyed by sequence, the exact judged
snapshot bytes, the last ACK and a metrics dictionary with `acked`, `exact`,
`chainbreaks`. LIVE ignores only an incomplete final line; FINAL requires
termination. Complete malformed rows, duplicate blocks and unmatched terminal
records raise `ValueError`. Intents start at zero and advance by one; each resolves before the next
intent. Blocks advance from the first block as `first_block + seq`, rejecting
gaps, reversals and duplicate blocks. Monotonic timestamps never decrease. One final unresolved intent
remains valid evidence in either mode.
Metrics are not a PASS verdict. Classification and image verification stay in
the calling packet in this extraction; they consume the shared records.

`block = first_block + seq` is a property of the current sequential load
generator, not of every well-formed ledger. A load that wraps or restarts at
another base must declare that behavior as sealed policy. This reader currently
supports only the sequential policy above; a different policy needs a reviewed
implementation. Any change to an accepted fact definition requires
fact-semantics review before merge.

`lease_bound(journal)` preserves the logged lease-bound interpretation and
returns `(bound_ns, cause, error)`. Missing evidence returns an error, never an
invented bound. The last renewal-failure bound is a fallback only for a
failed-renewal expiry fence; revocation and other causes return an error. `ack_window(record, bound_ns, drain_ns)` returns `inside` only for
an intent strictly before the bound and completion no later than bound + drain;
otherwise it returns `requested_after_U` or `completed_after_drain`. Callers must not treat missing
lease evidence or guest-kernel success as a target durability proof.

`resources_absent(leftovers, errors)` returns a named `verdict` and `details`:
UNKNOWN if any inventory failed, otherwise FAIL for observed leftovers, else
PASS. Producer errors precede leftover details, preserving their order. Its
inputs must be the complete observations from the authenticated collector.

`resources_absent_cli(packet_file, arguments)` runs the shared read-only local
collector in `resource_inventory.py`, using the caller's run.env as data and
its packet location for the existing scope rules. It checks systemd units,
listening TCP ports, mounts, NVMe, loops, declared devices, processes and owned
roots. Each producer's own status is checked; failed reads stay UNKNOWN.
It preserves the absence CLI's exit codes and output. The loader binds the
single pure deciding function; packet adapters cannot supply another one.
The collector supports the existing synthetic inventory-root/systemctl seams;
loading the library alone performs no observation.

`loader.load_library(root, manifest_sha256)` requires the exact manifest pin,
checks every declared code file, then loads the verified facts and inventory
modules. The closure includes facts.py, loader.py, resource_inventory.py,
ops_rmguard.py, unit_properties.py, completion.py and power_loss.py. There
is no ambient import fallback. The loader itself must be authenticated by the
calling packet before it is executed; its hash is also part of `library.json`.
A packet's own seal must cover its bootstrap, configuration and library digest.
`library.sha256` is the repository's current manifest digest. Any code update
requires new file hashes, a new manifest digest and a new packet seal. Old
packets and evidence keep their previous versions.

Run `python -m unittest discover -s checkers -p 'test_*.py'`. Synthetic controls
exercise duplicate-block and orphan-ACK rejection, FINAL/LIVE tails, ACK
boundaries, missing lease evidence and modified/missing pins. Eight isolated
source mutants demonstrate the parser ordering and lease/ACK controls
are sensitive to their deciding conditions. No packet contents, captured
artifacts, host addresses or credentials belong in this directory.

Absence controls cover complete empty inventories, leftovers, failed producers,
unreadable inventories, self-unit exclusion and usage. A targeted source mutant
ignores inventory errors and falsely returns PASS; the ordinary control returns
UNKNOWN. Loader controls reject every missing/modified closure member and a
stale published manifest pin.

Operational removal is separate from facts: `loader.load_rmguard(root, pin)`
verifies the same complete manifest and returns `run(packet_file, arguments)`
from `ops_rmguard.py`. Loading performs no deletion. `facts.py` never imports
this module. The packet location selects its existing run.env bindings;
canonical roots, directory-fd ancestry and identity, complete mount inventory,
and final identity checks retain their existing refusal and exit protocols.
The remover deletes the contents and the root itself only after all admission
checks pass. A mount at the root or beneath it refuses without deleting either.

Ownership-ledger and lock-holder helpers remain identical per packet. Their
stdin-before-staging and controller event-parser consumers must be addressed
with the launcher rework before those helpers can be shared.

Removal controls require POSIX directory-fd operations. Skipping them on another
platform is not qualification evidence; run them on a supported POSIX host.

## Fact boundaries

- Guest acknowledgement window reads a guest write record and lease/drain bounds;
  proves its timing classification; does not prove a revoke event or detached authority.
- Revoke-event completion reads the stop's revoke event and its outcome/timestamps;
  proves that event completed as recorded; does not prove the detached generation or guest acknowledgement window.
- Detached-authority proof reads the detach/revoke proof, authority and probe;
  proves the expected generation/epoch and probe evidence match; does not prove revoke-event timing or guest write durability.
- Unit inactivity reads current unit properties with checked producer status;
  proves the unit is not active now; does not prove the unit succeeded.
- Invocation outcome reads properties and manager records bound to a recorded invocation;
  proves this invocation ended with this result; does not prove the unit is gone.

Only an identical unit-property observation is shared here. Each packet retains
its inactivity/completion verdict and expected-exit policy. An expected exit in
one policy does not authorize accepting a failed unit in another packet.

`show_unit_properties(unit, timeout, systemctl)` reads one property set within
its caller's remaining producer budget. A failed process, timeout, missing
required property or empty load/active state raises `ValueError`; packet
adapters translate this to their existing UNKNOWN path. It returns properties,
never a PASS or completion decision. The existing reader represents an absent
ExecMainStatus as `-`, including for services; that marker is not a successful
exit status. Loading the pinned module does not invoke systemctl.

T1 repetition completion reads the parsed phase receipts, check outcomes,
readiness and host-clean observations of one repetition; proves that repetition's
verdict under T1's completion policy; does not prove the repetition complete
under another packet's policy. The online and maintained offline T1 callers
share this policy. The other packet's completion policy remains separate.

Known discrepancy: phase parsing keeps the last receipt for each phase, while
the prose says every phase failure fails; this verdict follows the parsed
last-write-wins mapping. This extraction preserves that behavior explicitly.

`rep_complete(phase_receipts, required_phases, check_rows, required_checks,
failed_checks, ready, state, host_states)` consumes the callers' parsed mappings
and preserves their missing/failed lists. It returns the verdict, only the
receipts that decided that verdict, and failed/missing/clean fields used by the
existing reports. Required phase obligations must be supplied; an absent
receipt never satisfies one. Readiness, failed checks, missing requirements and
host state all use the one total order in completion.py. Parsing and artifact
writes stay in the callers. Both reports include the deciding receipts as
additional evidence. This policy is not adopted by the other packet.

Corrected input-consistency weakness: the original verdict block trusted a
separate failed-name list while treating any present required row as satisfying
presence. The shared API now raises when that list disagrees with the rows'
FAIL statuses, including omitted failures and passing/absent named rows.
Consistent inputs retain their previous verdict; contradictory evidence cannot
produce PASS. This correction is separate from the explicitly preserved phase
last-write-wins behavior.

Check-row vocabulary: current producers emit PASS/FAIL verdict rows and INFO
reporting rows. Only PASS satisfies a required check; FAIL remains a failure,
and a present required row with INFO, UNKNOWN, SKIP, INCONCLUSIVE or any other
non-PASS/non-FAIL status yields INCONCLUSIVE. Optional INFO is not a verdict
input. Reporting-only rows belong outside the required PASS obligations;
merely observing a measurement is not evidence that a required check passed.

## Recovered and published image comparison

`power_loss_image_exact(case, workload, local, published)` reads complete,
bound observations of a recovered local view and its subsequent published
snapshot. It proves their whole-volume content agreement and the local
image's declared block-history obligations. It does not prove that a crash
image was built correctly, that a campaign contains a non-prefix subset, or
that a repetition is counted under a packet's policy. Those observations and
decisions stay with the packet, with authenticated artifact joins.

The result has `image_verdict`, `campaign_verdict`, an overall `verdict`,
three named `rows`, coverage `counts` and `deciding_evidence` identities.
Each verdict is PASS, FAIL or UNKNOWN. Overall FAIL takes precedence over
UNKNOWN; an independently established image failure is retained when the
tick proof is absent. Missing or contradictory image evidence gives UNKNOWN,
never inferred zeros or successful comparisons.

- `LOCAL_HISTORY`: a flushed replacement and every previously flushed baseline
  block must hold its flushed value (ACKED-LOST otherwise). An unflushed block
  permits OLD or NEW, never a third/torn value. Across unflushed writes in
  guest issue order, NEW values must form a prefix: an earlier OLD followed by
  a later NEW is NON_PREFIX (FAIL: replay beyond a gap). Equal OLD/NEW bytes
  do not prove a gap or survival. Illegal values or bytes outside the declared
  history are UNEXPECTED. This does not impose all-or-nothing multi-block group
  atomicity; the checked window has one proposed replacement per block.
- `PUBLISHED_EQUALS_LOCAL`: compares full SHA256 values of every declared
  chunk, including quiet and zero chunks. A difference is DIVERGED even when
  both views independently contain legal OLD/NEW choices. No certification
  bitmap is derived or consumed.
- `CAMPAIGN_TICK`: on a revision without the write-ahead fix, requires a
  logged extent write of the unflushed block strictly between the write ACK
  and cut/crash marks. On a fixed revision, requires at least 250 ms of host
  time (two 100 ms periods plus 50 ms), with a successful status response
  strictly between those marks. A bound positive unsynced-extent count on a
  fixed revision is WRITE-AHEAD-VIOLATION, a campaign FAIL independent of the
  image verdict. Unknown proof is not a product-content failure.

### Producer interface

The entry takes parsed Python values, not paths. Adapters authenticate and
parse their input files, check the producer's status, bound reads, and decode
required raw evidence to `bytes`. The manifest pin authenticates the function;
the packet seal binds its revision policy and expected workload. The function
does not execute a producer or trust an ambient library import.

`case` carries `run_id`, `image_id`, `volume_id`, `revision`, distinct
`local_view_id`/`published_view_id`, and positive `volume_bytes`, `block_bytes`,
`chunk_bytes`. Chunks and volume lengths must be whole blocks. The reader's
per-chunk working-memory ceiling is 64 MiB; larger chunks return UNKNOWN.
The last chunk may be partial. `snapshot` contains an `attempt`, positive
`head_gen`, and nonnegative `cut_lsn`. `window` contains monotonically ordered
harness event ordinals `recovery_complete < local_complete < snapshot_complete`
and `guest_writes: 0`; these are order receipts, not cross-host clock readings.

`workload.baseline` is a sparse block-index to full block-bytes map of the
last flushed image; every declared baseline block is FLUSHED before the
window, and undeclared baseline blocks are zero. This is an explicit
sequential-generator policy for a fresh volume per case, not a fallback for
missing observations. Reused volumes require a complete declared baseline;
undeclared nonzero history is not supported.
`writes` holds unique `{block, new: bytes, flushed: bool}` replacements, in
guest issue order, at most one per block in this crash window. Never sort this
list by block address, hash or a device replay selection.
`workload.unflushed_sequential` must be exactly boolean true: the producer
issues one unflushed write at a time and waits for its return before issuing
the next. Only then is guest issue order a log-order oracle. Missing, false
or non-boolean declarations yield UNKNOWN before judging even an apparent
NON_PREFIX. Concurrent guest writes are unsupported by this prefix oracle.
A list's order alone is not a declaration. Producers must enforce the policy;
adapters may not default existing receipts or captured artifacts to true. `operations` permits write/flush/fua;
discard, write-zeroes and repeated writes are unsupported and yield UNKNOWN.
Replacements may overlap baseline blocks. The complete observed block set is
the union of baseline keys and replacement blocks, protecting earlier flushed
neighbors as well as the last unflushed writes.

Each view has a `source` (local or published), integer `producer_exit: 0`,
`binding`, `chunks`, `blocks`, and a coverage trailer. Bindings contain the
case's run/image/volume/revision and the appropriate `view_id`; each chunk
repeats that binding and source. The published view also repeats the exact
`snapshot`. One chunk record has `{chunk_index, offset, length, sha256}`:
ranges must cover the geometry exactly once; SHA256 is 64 lowercase hex
characters. The trailer is `{chunks, count, bytes, first, last}`, with both
counts equal to the number of chunks, bytes equal to volume length, and
inclusive byte bounds zero through volume length minus one. Short, extra,
duplicate, out-of-range or truncated-hash records yield UNKNOWN.

Every observed written block has `{block, sha256, data: bytes}`. A validated
full-SHA mismatch alone proves DIVERGED, even without raw chunk diagnostics.
Producers should supply differing chunk bytes for diagnosis; those bytes are
not a precondition for FAIL. Missing chunk diagnostics add `RAW-MISSING` and
`raw_missing_chunks` to the DIVERGED row while keeping FAIL. Optional raw
chunk evidence is validated too.
All raw evidence must agree with its full hash and any overlapping raw block.
Equal chunk hashes with conflicting raw block observations are rejected.
Sparse expected bytes plus the observed written blocks reconstruct expected
changed-chunk hashes; zero-only chunk hashes are cached. Whole-volume raw
streams are not required. An abbreviated legacy hash/tag scan is not a
substitute for this interface.

`case.write_ahead_fixed` is the packet's sealed boolean revision policy.
`proof` carries the matching run/image/volume/revision `binding`, `revision`,
host `clock_id`, integer `write_ack_ns`, `cut_mark_ns`, and nonnegative
`extent_writes`. Here `cut_mark_ns` means the crash point in the device log,
not a product snapshot cut. The unfixed proof also carries `extent_write_ns`. A fixed
proof with zero extent writes carries `status_poll_ns` and `status_exit: 0`.
The harness owns the evidence for those values and the replay log/subset join.
Changing the random seed or labeling an image random does not prove a
non-prefix selection; campaign completeness remains a separate packet fact.
A non-prefix DEVICE injection must be witnessed by authenticated replay log
bytes/full hash and kept/dropped writes (an earlier dropped record and later
kept record). A device-prefix seed does not count; try the next seed. The
producer must put at least two unflushed guest writes in distinct log pages.
Guest content is not the injection witness: recovery must restore a PREFIX,
with every flushed write NEW and LOCAL equal to PUBLISHED on all chunks.

The synthetic boundary controls use tiny literal images, complete full hashes
and raw written/differing evidence. Source mutants demonstrate sensitivity to
missing comparisons, quiet-chunk skipping, acceptance of non-prefix guest recovery,
lost flush obligations, missing coverage, ignored producer failures/bindings,
and fixed-revision extent writes. Existing frozen packets retain their old pin;
adoption requires the complete packet oracle and a new seal.


For reviewed legacy-corpus parity ONLY, the case must declare
`observation_purpose: legacy_parity`; pattern-tag observations may then use
`encoding: pattern-tags/v1` on both views,
`tag_blocks: [{block, tag, data?}]`, and `nonzero_blocks` in each chunk record.
The same identity, range, coverage and producer-status obligations apply.
This adapter supports 4096-byte blocks: `zero` reconstructs zeros; a tag of at
most 50 UTF-8 bytes reconstructs a 64-byte `WALFS<tag>` line padded with dots
through byte 63, followed by newline, repeated 64 times. Every block is rebuilt
and judged against the declared workload bytes by the existing content judge;
equal tag strings across views are never equality evidence on their own.
An `other:` tag requires all 4096 raw bytes and a matching 16-byte hex prefix;
without raw bytes the image is UNKNOWN. A reconstructed third value fails the
same OLD-or-NEW/history rule, including corruption in quiet chunks.

Every emitted block is unique and within the declared geometry. Reconstructed
nonzero blocks must equal each chunk's `nonzero_blocks` count; missing chunk
records, short coverage or contradictory raw bytes are UNKNOWN. Only raw bytes
of differing chunks are retained, plus the complete workload block set.
Optional `scan_sha256` is a 16-hex legacy prefix or 64-hex full independent hash.
A mismatch against reconstructed bytes makes the `TAG_SCAN` row FAIL with
`HARNESS-HASH-MISMATCH`; it does not relabel the separate image/campaign facts.
The adapter computes full hashes itself even with legacy prefix observations.
New qualification runs never use this adapter: they require the full-SHA/raw
producer interface above. Missing or other purpose declarations yield UNKNOWN.
Producer provenance and captured-artifact bindings remain pack obligations;
this interface does not authenticate a free-standing tag scan.


Prefix guard enumeration: workload input validation owns unique block obligations
and complete recovered block bytes; _compare_images is the sole content/prefix
decider and power_loss_image_exact its sole runtime reader. A source inventory
control detects a new named decider/caller or sequential-declaration reader; the loader continues exporting the
same image entry. Controls enumerate all eight three-write subsets, guest issue
order versus block order, indistinguishable values and the mutant that skips
prefix rejection. Frozen packets and captured evidence are unchanged; device
receipt admission and its producer joins require a separate reviewed adoption.

Sequentiality guard writers in the synthetic controls are the literal and
legacy-tag fixture constructors; both explicitly declare the known one-at-a-time
policy. Runtime validation has one reader in _validate_inputs. Actual packet
producer/adapter writers remain unwired here and must prove sequential issuance
before writing this declaration; a synthetic fixture declaration does not
qualify a real run. Missing/false/truthy-impostor controls and a guard-removal
mutant verify UNKNOWN for both apparently valid and non-prefix guest images.

## cut_attempts.py

`cut_attempts.py SAMPLES CLI HOLDER VOLUME [--pace-log LOG] [--stop HISTORY] [--write-pause [--tail-bound] [--write-pause-out PAUSE.json [--history HISTORY] [--build BUILD.txt]]] [--table OUT.md] [--json OUT.json]` judges one chunk
volume's cut attempt by attempt, inside the cut's own window. Its inputs:
- the samples `v3_sample_cut` writes (Chunk.CurrentCut and the Chunk.Stats counters of `/status/durable`, with
  `CutSeq` and four numbers of the last successful cut's own record `LastCut`: `BarrierPauseNs`, `SyncNs`,
  `PauseCandidateOps`, `CandidateVisits`, each left out when the status has none);
- the cut command's bracket (`progress` of `v3_op_snapshot` or a stop's detach: `BEGIN`, the timestamped stderr,
  `END exit=N`);
- the holder's `storage: cut phases` lines;
- when a guest load ran during the cut, its pace log;
- for a stop (`--stop`), the run's history: the volume's one stop and the HEAD read on each side of it.

**Validation.** Every input is validated whole; what does not parse makes all checks UNKNOWN:
- the bracket needs exactly one BEGIN and one later END;
- StagedChunks and DirtyChunks must be present and never decrease;
- CLI lines need timestamps, and request numbers have no gap;
- every cut-phases line of the volume needs its time, candidates and a terminated `err="..."`;
- pace lines must have their five fields.

**Matching.** Only lines and samples inside [BEGIN, END] count: another cut's evidence is never borrowed. Attempts and
lines match one to one by interval. A second line in an interval, or one before the first sampled attempt, is its own
unsampled row and still counts.

**Checks.**
- **CA1:** no commit is refused for naming an object "not written yet". It is FAIL on any such line; UNKNOWN while a
  sampled attempt has no line; otherwise PASS.
- **CA2:** no chunk is staged twice. StagedChunks from the baseline (the last sample at or before BEGIN, no cut in
  progress) to the terminal sample (the first at or after END, no cut in progress) stays within the baseline's dirty
  set plus the guest load's acknowledged writes from the baseline to END. It is UNKNOWN without either sample.
  A stop's holder fences and exits after its commit, so a stop has no terminal sample: with `--stop` the staged count
  is the holder's own (the sum of `staged=N` over its cut-phases lines in the window). It needs positive evidence: at
  least one line, the last one the publication. It is UNKNOWN with no line, when a sampled attempt has no line, or
  when a line has no count.
- **CA3:** the cut completed. PASS needs END exit=0 and a publication line in the window, or no line and no attempt at
  all (a no-op cut). It is FAIL on a non-zero END, and UNKNOWN when exit 0 has no line but an attempt ran.
  With `--stop`, PASS is the typed, independent fact read after the stop, the product's own detached proof
  (`DetachedBy`): the first HEAD read after the stop's completion is detached and idle, at the stop's sealed
  generation (which the CLI's `sealed HEAD generation: N` line must name), with the epoch, holder and claim id of the
  live HEAD read just before the stop. Every generation and epoch involved must be a positive integer: absent, zero or
  a boolean is no evidence (UNKNOWN). The stop's record must name this bracket (`bracket_begin`, the BEGIN time
  v3_op_stop read from its own progress file), and exactly one `sealed HEAD generation` line must lie inside
  [BEGIN, END]. A HEAD read that contradicts the proof is FAIL. With no HEAD read on either side the verdict is
  UNKNOWN and says "stop judged without HEAD". The holder's own `head_write=commit` line is detail only.
- **CA4** (with `--pace-log`): the guest load acknowledged at least one write inside [BEGIN, END].
- **CA5** (with `--write-pause`): every cut is judged on its own record. Each rise of `CutSeq` from one sample to the
  next, between the baseline and the terminal sample, is one cut; its record is that sample's `LastCut` (the product
  sets both when a cut succeeds, a no-op cut included). The window is `loaded` when the pace log has an acknowledged
  write inside [BEGIN, END], else `idle`. Per cut:
  - (a) `PauseCandidateOps` (per-candidate operations done while the guest was paused) is 0. More is FAIL: work in the
    pause that grows with the candidates.
  - (b) `BarrierPauseNs - SyncNs` (the guest pause less the device sync inside it) is at most `PAUSE_BUDGET_NS`,
    4,000,000 ns (the v1.1 cost table's write-pause budget; a constant of the checker, no scenario or flag changes it).
    More is FAIL, idle and loaded.
  - (c) `SyncNs` is reported per cut and as the class max. A total pause over the budget whose excess is all `SyncNs`
    is not a FAIL: it is the finding "total over W by the in-pause sync only: pause X, sync Y, pause-sync Z".
  - (d) with `--tail-bound`: the pre-barrier tail. The product's pre-barrier sync repeats until a pass dirties at most
    its `preSyncTailBound` (1 MiB); `LastCut.TailBytes` is what the pause's own sync then flushes and
    `LastCut.TailOverBound` its own over-bound flag. `TailBytes > TAIL_BOUND_BYTES` (1,048,576, a constant) or
    `TailOverBound` true is FAIL; a cut without either field (a build without the bounded pre-barrier sync) is UNKNOWN,
    never PASS. `PreSyncRounds` and `TailBytes` are reported per cut and as the class max, and written to the summary
    (`max_tail_bytes`, `any_tail_over_bound`, `max_pre_sync_rounds`). An unread tail leaves the window complete for
    flatness. `chunk-lifecycle` passes the flag on both first windows.

  A FAIL names the cut's CutSeq, its attempt (the one last sampled in progress before it) and the class, and wins over
  any unknown. (a) and (b) are judged apart on their own fields: a cut without `PauseCandidateOps` still FAILs on a
  proven timing, and one without `SyncNs` still FAILs on `PauseCandidateOps > 0`; the absent field is an unknown
  finding. Otherwise it is UNKNOWN, never PASS, when a cut cannot be read: no baseline or terminal sample, `CutSeq`
  absent or falling, a rise whose sample lacks `BarrierPauseNs`, `SyncNs` or `PauseCandidateOps` (or has a `SyncNs`
  above its pause), a rise of more than one between two samples (cuts the samples never read), or no rise at all. PASS
  reports the maxima per class (pause minus sync, sync, pause, `CandidateVisits`) and each cut's line. With `--stop` it
  is UNKNOWN: the stop's holder exits after its commit. `--write-pause-out PAUSE.json` writes the window's summary
  (its class, whether every cut was read, those maxima and each cut's record): the input of `pause_flatness.py`. With
  `--history HISTORY --build BUILD.txt` the summary also records the run (`run`): the size its volume was created at
  (the one create with outcome ok in the history; a restore target's is its source's) and the product commit of its
  build receipt (`io/build.txt`: `product <sha> dirty=<n>`); `chunk-lifecycle` passes both.
  `chunk-lifecycle` judges it on both first snapshots: the source's (under load, the first cut after the fill) and the
  target's (idle).

**Controls.** `python -m unittest discover -s checkers -p 'test_cut_attempts.py'` runs on:
- a real 1 TiB restore target's first cut after a restart (`testdata/cut-attempts`; its bracket lines were added from
  that run's own detach timing);
- small synthetic cuts, one defect each;
- a real stop on product main at 64 MiB (`testdata/cut-attempts-stop`: its holder's lines and its stop record, trimmed
  from the run). That run read no HEAD around the stop, so its CA3 is UNKNOWN by design.
- `chunk-lifecycle`'s own judge step, its `cmd` read from the scenario file and run with bash (skipped where no POSIX
  bash exists) over seeded windows: both first snapshots carry `--write-pause`, the stops do not, and a CA5 FAIL or
  UNKNOWN makes the step exit non-zero.

**Limits.**
- Candidates are sampled DirtyChunks, not a census of the set the cut captured.
- A stop has no terminal sample: an attempt that neither a sample nor a holder line saw is not detectable there.
- CA5's class is the window's: a write acknowledged somewhere in [BEGIN, END] makes it `loaded`, not a write proven to
  wait at the barrier itself. A stop's own cut has no write-pause reading.
- Phase times, attempt boundaries and stage times are sampled (every `interval_seconds`).
- A request's "time left" comes from the CLI's line; the actual per-request invocation and deadline are not recorded.
- The identity check before a signal (`killOwned`) shares one shell command with the signal. That narrows the gap; it
  does not close it (it is not a pidfd operation).
- The paced range's read-back checks the source's final image (its own journal), not which paced writes the
  restored snapshot holds: the snapshot's position inside the guest load is not verified at size.
- At a full 256 GiB volume, stage2io's verify holds the journal in memory: about 67 million entries, several GB on the
  host. The runner-side count of a load's LBAs needs no per-LBA memory.

## pause_flatness.py

`pause_flatness.py --run SIZE_BYTES PAUSE.json [PAUSE.json ...] --run SIZE_BYTES PAUSE.json [...] [--json OUT.json]`
or `pause_flatness.py --row1-gate RUN_DIR RUN_DIR RUN_DIR [--json OUT.json]` judges, across runs, that a cut's guest write pause is flat in the volume's size and candidates, idle and loaded: the
primary of the write-pause rule (CA5 judges each run's cuts against the absolute budget). It judges across runs, so no
scenario runs it; it is run on the bundles of two or more runs at different sizes (the 64 and 256 GiB rows, or more).

Each `--run` is one run: its `size_bytes` and the CA5 summaries of its windows, from
`cut_attempts.py ... --write-pause --write-pause-out PAUSE.json` (in `chunk-lifecycle`, the source's and the target's
first snapshot: one `loaded`, one `idle`). For example:

```
python3 -I checkers/pause_flatness.py \
  --run 68719476736  run64/src.first.pause.json  run64/tgt.first.pause.json \
  --run 274877906944 run256/src.first.pause.json run256/tgt.first.pause.json
```

A run's value of a class is the largest `max_pause_minus_sync_ns` (`BarrierPauseNs - SyncNs`) of its windows of that
class; only a window whose every cut was read (`complete`) has a value. Per class:
- FAIL when the value at the largest size exceeds the value at the smallest size by more than `FLAT_TOLERANCE_NS`,
  500,000 ns: the allowed growth once per-candidate work is out of the pause (a constant, not an input). On one product
  build from before the pause did O(1) work, the idle pause was 1.0 / 1.4 / 2.85 ms at 64 GiB / 256 GiB / 1 TiB, its
  in-pause sync 0.9 to 1.05 ms; the band is set from those numbers and the run-to-run spread of that sync at one size.
  A FAIL needs every run at the smallest size measured with no incomplete window of the class (an unread window there
  may hold a larger value, which would shrink the growth; one at a larger size can only raise it);
- UNKNOWN when any run has no complete window of the class, any run has an incomplete window of it (not every cut
  read: it may hold the largest pause; a window whose class is not known counts for every class), or the runs span
  fewer than two sizes;
- PASS otherwise.

With `--sync-flat` (the rerun after the product bounds the pre-barrier tail, so the in-pause sync must not grow with
the size) a check `<class>-sync` judges each class's in-pause sync max the same way, instead of the growing-sync
finding. A tail anywhere between 0 and 1 MiB is legal at any size, so the sync may grow by the device's flush of 1 MiB
plus the idle sync's own spread, and the flush is measured, not assumed:
- with every run carrying a valid flush calibration bound to its WAL's filesystem (below), the tolerance is the
  cohort's largest p99 + `IDLE_SYNC_SPREAD_NS` (110,000 ns: the measured idle sync, 0.71 to 0.82 ms at every size):
  FAIL above it (proven as for the pause);
- with any run uncalibrated (none, or not counted: blocks other than `CALIBRATION_BLOCK_BYTES` (1 MiB), fewer than 50
  samples, a count or recorded p99 its samples do not give, or not bound: the run identified no durable root, a
  durable root on another filesystem (st_dev or device), or a calibrated directory that is not one of the run's durable
  roots), a growth above `SYNC_FLAT_TOLERANCE_NS` (1,000,000 ns) is UNKNOWN, never FAIL (a slower device flushes a legal
  1 MiB tail in about 5 ms); a smaller one PASSes;
- UNKNOWN on the same unread or missing windows; PASS otherwise.

For reference, before the bound the loaded first cut's sync grew from 0.12 ms at 64 GiB to 4.75 ms at 256 GiB, and a
build with the bound measured 0.14 ms at 64 GiB. In `--run` mode a run's calibration is a file among its summaries
(`check: "flush-calibration"`); `--row1-gate` reads each run's `artifacts/flush-calibration.json`.

**The flush calibration.** `scenarios/v3block/flush-calibration.sh DIR OUT [N]` times N runs (50 in `chunk-lifecycle`)
of `dd if=/dev/zero of=DIR/flushcal bs=1M count=1 oflag=direct conv=fdatasync` and writes OUT: `n`, `block_bytes`,
`dir`, `path`, the directory's filesystem identity (`st_dev` from `stat`, `device` from `df`), `p50_ns`, `p99_ns`,
`max_ns` (nearest rank), the samples (`samples_ns`, `samples_from`), the runner's timing around each dd (`wall_ns`) and
dd's own seconds (`dd_seconds`). The samples are dd's own report of each run (`samples_from: "dd"`); where dd reported
none for a run, every sample is the runner's timing instead (`"runner"`, which also holds starting dd); the runner's
timing is always kept as the cross-check. `--identify-only DIR OUT` records a directory's identity only
(`check: "durable-root"`, path, st_dev, device), for a directory that exists. No product is involved; a failed write
fails the step.

`chunk-lifecycle` runs it through `v3_flush_calibration`, in the directory the holder's `--durable-root` names (the
scenario's `root` and the holder's server directory, by the one derivation the start uses, `opEnv.durableRoot`):
`mode: calibrate` for the source after the master starts and before any volume is created (the directory made as the
start makes it), into `artifacts/flush-calibration.json`; `mode: identify` right after the source's and the target's
attach, into `artifacts/durable-root.<volume>.json`. A root overridden to another filesystem, or a separately mounted
holder directory, then shows as a durable root off the calibrated filesystem, and the calibration does not count. Its
controls (`test_flush_calibration.py`, skipped where no POSIX bash exists) run the script with a recording dd and
check the steps' places in the scenario; `flush_calibration_test.go` checks the action's directory is the holder's
`--durable-root`.

A summary that records its run (`run.size_bytes`) and contradicts the `--run SIZE_BYTES` it is given is a relabelled
run: the `cohort` check FAILs.

**The row-1 gate.** `--row1-gate RUN_DIR...` binds the cohort to the runs' own records instead of the command line:
each RUN_DIR is a run's results directory (or its `artifacts`), holding its `*.pause.json` summaries, and each
summary's `run` block gives the run's size and product (`chunk-lifecycle` writes it from the history and
`io/build.txt`). The `cohort` check is
- FAIL when the records prove the cohort is not the row's: two product commits (mixed builds), a size outside
  `ROW1_SIZES_GIB` (64, 256, 1024 GiB), or one size in two runs (a relabelled run shows up this way);
- UNKNOWN when they cannot bind it: a run with no summary, a summary without its `run` block, a size or product not
  established by the records, a dirty product build (no identity), one run's summaries disagreeing, or a row size with
  no run;
- PASS for exactly 64, 256 and 1024 GiB, one run each, of one clean product commit.

The flatness of each class is then judged on the recorded sizes (64 against 1024 GiB; 256 printed).

Several runs at one size count with their largest value; sizes between the end rows are printed, not compared. Each
run's numbers are printed: pause minus sync, sync, pause and `CandidateVisits` (also per GiB). When a class's in-pause sync
max grows from the smallest size to the largest, the finding "sync grows with size in <class>: X ns at <size> -> Y ns
at <size>" is printed; the sync is the device's, so it is never a FAIL. An input that does not
read (absent, not JSON, not a CA5 summary, a number that is not a non-negative integer) makes every class UNKNOWN.

**Controls.** `python -m unittest discover -s checkers -p 'test_pause_flatness.py'`: growth 1.0 -> 2.85 ms is FAIL,
1.0 -> 1.3 ms PASS, the 0.5 ms boundary, a missing or incomplete class UNKNOWN, one size UNKNOWN, malformed summaries
UNKNOWN, the growing-sync finding (present when the sync grows, absent when it is flat or falls), the printed numbers
and the command line; an incomplete twin of a measured class UNKNOWN, an unread window at the smallest size leaving a
growth unproven, one at the largest size not hiding a FAIL; the row-1 gate on one build at 64/256/1024 GiB PASS, mixed
builds FAIL, a relabelled size FAIL, a missing 256 GiB run UNKNOWN, a size outside the row FAIL, a run without its
records UNKNOWN, and the generic mode refusing a label its records contradict; `--sync-flat` with calibrations (p99
0.9 ms and a 1.0 ms growth PASS, p99 0.8 or 0.5 ms FAIL, the largest p99 of the cohort counting, the measured 0.12 ->
4.75 ms growth FAIL) and without (a growth over 1 ms UNKNOWN, one run missing or holding an invalid calibration
uncalibrated), a flat sync PASS, the default mode keeping the finding, an unread window leaving the sync check
UNKNOWN, and the gate reading each run's calibration.

## format_level.py

`format_level.py HISTORY.jsonl [--json OUT.json]` judges the cluster's store format level over one run, from the run's
history. The run reads it with `v3_op_format_level` (the product's `sw-block cluster format-level --master ADDR`,
which prints `format level N` and exits 0, or exits non-zero when the master does not answer) at its start and at its
end. Each reading is an observation of the model's state `FormatGate.level` (the master's durable, raise-only cluster
level), not an action: verb `format_level`, no volume and no op, `observes: FormatGate.level` in its result, with its
point (`at`: `start` or `end`), its answer (`ok` only on exit 0 with exactly that line, else `unknown`), the level (ok
only), the exit code and the output.

- **FL1:** every reading at the start and at the end is level 1 (`EXPECTED_FORMAT_LEVEL`: a new cluster starts at
  level 1; a constant of the checker, no scenario or flag changes it). It is FAIL when an ok reading names another
  level, and FAIL wins. Otherwise it is UNKNOWN, never PASS, when a point has no reading, a reading is unknown or has no
  integer level, a reading names another point, or the history does not read (a line that is not JSON, or no end
  record).

`chunk-lifecycle` reads the level as soon as the master listens and before any volume is created (the level the
stores are created at; a reading after a create or attach would also pass a finalize in between), and again after its
last operation before the teardown; its judge step runs FL1 and fails unless it passes.

**Controls.** `python -m unittest discover -s checkers -p 'test_format_level.py'`: level 1 at both points PASS, level 0
or 2 at either point FAIL, unknown, missing or malformed readings UNKNOWN, FAIL over UNKNOWN, the command line; and on
`chunk-lifecycle` itself, the two readings in place (the start one after the master starts and before the source's
create, no volume operation before it) and its judge step, run with bash (skipped where no POSIX bash
exists) over seeded histories, failing unless both are level 1.
