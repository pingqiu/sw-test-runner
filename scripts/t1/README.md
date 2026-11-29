# T1 / G4 overhead harness

The rc.1 lab comparison is not run during development. Raw reads and writes
are **NOT RUN** this round: M01 has no writable raw device, and reading never-written blocks is not a measurement. The write baseline is always labelled
**file on ext4, O_DIRECT, not raw** in each JSON/report row. True raw writes are
NOT RUN; ublk is unsupported. No provisioning, attach, format, mount, service
management or global cache clearing is hidden in this harness.

## Components

- `overhead.py`: validates one prepared participant manifest, emits an argv
  plan without opening targets, executes bounded fio jobs, runs pinned README
  workloads, enforces a final syncfs, and writes raw results even on failure.
- `workload.py`: preparation and operation/verification for the six README
  rows; preparation/asset hashing is outside the operation timing. Input archives
  are pinned and reject links, devices and escaping paths. The npm archive
  contains `project/` plus an offline `cache/`; its lock contains 617 packages.
  Tar inputs contain exactly 5,000 or 100,000 regular files. The local Git bundle
  and expected cloned revision are pinned in the asset manifest.
- `report.py`: per-label, per-metric median/min/max/sample count. A suite is
  counted only with the three file/product comparator labels, matching source revisions,
  the exact job/metric matrix and repeat IDs {1,2,3}, and individually counted participant results. The mixed job has one sample, not three.
- `rehearse.py`: a 16 MiB ext4-file rehearsal (ordinary jobs 1 s, mixed job 3 s), with the actual
  fio binary and a 2,000 create/write/fsync workload. Its raw plan emits no jobs and prints NOT RUN;
  it never opens a raw device. No root, ports, mounts or services. Results are
  explicitly `counted=false`; it does not stand in for either release frontend.
- `scenarios/v3block/t1-participant.yaml`: ordinary runner exec plus always
  collection for one already-prepared local participant. The booked fixture
  owns setup/teardown of guest, product, connections and filesystem. Execute
  inside each participant guest or host as appropriate, then collect results
  to the controller and summarize them. Do not compare a host-file workload
  with guest workload timings as if they were identical environments.

## Manifest

`schema: t1/v1`; `mode: rehearsal|counted|diagnostic`; full 40-hex `product_revision` and
`runner_revision`; `kind: raw-readonly|file-ext4-direct|nvme-tcp|iscsi`;
absolute `target`, aligned `offset_bytes`/`size_bytes`, absolute `fio` binary;
`repetitions`, `runtime_seconds`, `ramp_seconds`; `pins` containing absolute
regular-file paths and SHA256 values. Counted inputs require repetitions=3,
runtime=60 s, ramp=10 s, rc.1-series product tag and pinned fio. Release cases
also require a pinned `product_binary`. Record the product process/binary match
in the booked fixture's provenance; a pin is not proof which daemon is running.

The baseline must already exist, be fully preallocated, and be a regular file
on ext4. Release fio targets must be unmounted block devices identifying as
SeaweedFS V3 BlockVol (NVMe/TCP) or BlockVol (iSCSI). The harness never creates a
baseline or chooses a device during a counted run. For raw, planning emits no jobs and execution returns NOT RUN before any target lookup or subprocess. Both raw reads and writes move to a separately booked scratch partition, filled before reads; no physical mapping or M01 repartition is used.

Every non-raw counted manifest contains exactly these six workloads:
`npm-ci`, `git-clone`, `untar-5000`, `untar-100000`, `cold-find-stat`,
`create-fsync-2000`. Each specifies `cwd` (existing participant filesystem),
`prepare_argv` and `argv` as vectors, and a bounded timeout. The interpreter, supplied workload.py bytes and asset JSON/archive inputs must all be pinned; this is checked, not only requested. Duplicate pins and mismatched prepare/run name, root, assets or expanded repeat are refused. Use the supplied
workload.py with prepare/run and the same --name/--root/--assets/--repeat
arguments. `{repeat}` expands to 1,2,3. Each preparation gets an absent subdir
under ROOT/t1-workloads/REPEAT/NAME; retain it until evidence is collected.
The driver returns positive work count, verified content/count and timing.

Assets JSON keys: `npm_tar`, `git_bundle`, `tar5000`, `tar100000` each have
`path` and `sha256`; `git_revision` is the full expected clone revision. The
same bytes, guest resources, filesystem and mount policy must be used on
file-backed, NVMe/TCP and iSCSI comparators. Cold find/stat requires a private
Firecracker guest: only that guest's caches are dropped during preparation.
It refuses on a host instead of presenting a warm scan as cold.

## Measurements

The planned matrix is QD1 4 KiB random writes with fsync after each write;
QD32 4 KiB random reads/writes; 1 MiB sequential reads/writes. QD1 uses psync;
QD32 uses libaio. direct=1 and allow_file_create=0 apply everywhere. Fsync p50
, p99 and p99.9 come from fio's sync.lat_ns percentiles, not write completion latency.
All fio errors, nonzero subprocess exits, absent/nonpositive throughput,
missing sync percentiles, workload verification errors and final-flush errors
fail the participant. Each child has a deadline and its own process group;
timeout kills that group and waits at most five more seconds. An unreapable worker is recorded with its PID as OUTCOME_UNKNOWN; cleanup is never certified for it. No shell interprets workload/fio argv.

A workload's operation_seconds excludes driver preparation and verification;
verification_seconds and driver_seconds are separately available. The harness persists a progress receipt, then measures syncfs after the verified operation in a separate worker with a 30-second deadline. total_seconds = operation_seconds
+ final_flush_seconds. A syncfs error is a failure, never a timing sample.
All three repetitions remain available; no best-only selection or performance
threshold is invented here.

## Commands

Plan only (portable, no device/subprocess access):

```sh
python3 scripts/t1/overhead.py --manifest participant.json --plan-only
```

On the booked participant, through the runner:

```sh
swblock run --allow-mutating \
  -env harness=/absolute/runner/scripts/t1/overhead.py \
  -env manifest=/absolute/participant.json -env output=/absolute/absent-results \
  scenarios/v3block/t1-participant.yaml
python3 scripts/t1/report.py local/result.json nvme/result.json iscsi/result.json
```

Small native-ext4 rehearsal in a granted WSL slot:

```sh
python3 scripts/t1/rehearse.py --root /root/OWN-ABSENT-ROOT \
  --product FULL_PRODUCT_SHA --runner FULL_RUNNER_SHA
```

No binaries are downloaded or services touched. If fio is missing, rehearsal
refuses without installing it. Keep raw JSON, manifests, pins, exact argv and
both failed/successful runs. The operator audits only their own process/root,
collects evidence and removes finished ext4 run roots before END. Actual rc.1
M01 execution needs its separate packet, CI pause and lab token. It has not run.

## Measurement qualification

Before any timed read or write, the owned file or released frontend range is
filled in full with fio sequential writes, refreshed random nonzero buffers
and a final flush. The fill JSON must report exactly size_bytes written without
an error; it is retained separately and is not a timing result. Raw reads and writes are NOT RUN in this round, with the explicit reason
"no writable raw device on M01; reads of never-written blocks are not a measurement".
The raw plan has no jobs; a raw invocation returns NOT RUN without preflight,
lsblk, fio or opening the requested device. The three complete file/product
participants qualify G4 independently. Raw read and write measurements move to
a separately booked scratch partition: fill first, then read and write, in a
separate non-gating table. No physical-mapping trick or M01 repartition.


Every fio direction, including QD32, reports completion p50/p99/p99.9 in ms.
The fsync job additionally reports sync latency at all three percentiles. One
extra mixed-70r30w job per non-raw participant runs 600 s, 4 KiB, QD32, 70% reads
and 30% writes, with 1 s IOPS and latency logs using Unix epoch timestamps.
Rehearsals shorten only this job via mixed_runtime_seconds and never count.
For release participants, status_url is a loopback /status/durable?volume=NAME
URL and volume is the same name. A separate 1 s sampler retains the product's
CutsOK, LastCutNs and LastCut measurements in JOB-cut-status.jsonl and JOB-cut-status-times.json
beside fio's per-second logs. The times are the product's completion timestamp
and completion minus TotalNs, not the observer's poll time. A counted mixed
window needs an installed cut; missing/error observations, a restarted counter
or more than one cut between observations refuse qualification.

Record execution_scope as host or private-guest for every participant; the
report refuses mixing them. Host counted manifests provide durable_root. The
harness reads its ext4 UUID and physical disk model/serial with findmnt/lsblk.
The baseline file must be on that same filesystem; the summary also compares
all participants' disk model/serial and filesystem UUID. Product virtual-device
model/serial does not substitute for the physical device below its durable root.
For a private guest, the booked host fixture supplies a pinned
host_backing_receipt file: schema t1-host-backing/v1, product_revision,
participant (kind), guest_id (matching the manifest), durable_root,
baseline_path, same_filesystem=true, physical={model,serial,filesystem_uuid}.
The fixture must collect that mapping from the host and bind the named guest to
its backing disk; this harness validates the pinned receipt but does not discover
or prove a hypervisor mapping itself. An absent mapping refuses qualification.
The raw_rows table is empty this round; raw_read and raw_write both print
NOT RUN with the reason. Every measured row includes physical_medium and
execution_scope. The write baseline remains file on ext4, O_DIRECT, not raw.
This is the like-for-like write baseline: the product also stores per-volume
files under durable_root and syncs those files. Both sides therefore use the
same ext4 filesystem and journal. Raw results, when later collected on a
prepared scratch partition, answer a separate device-overhead question.


Every command streams complete stdout/stderr to commands/ID/ before checking
its result. command.json records argv, cwd, PID, deadline, exit status and
kill/reap disposition, including failed fio JSON and partial timed-out output.
Nested workload commands relay their complete results into that audited stderr.
result.json exists before preflight and before each final flush. A failure or
unknown outcome is retained; it is never promoted into a performance sample.
Workload inputs are hashed without machine-specific paths for cross-participant
comparison. Preparation and full-range fill are outside measured job intervals.

Snapshot cost and restore time are **not measured here**. These need separate
product-operation rows. The suite covers baseline flush latency, random IOPS,
sequential throughput, mixed load across cuts and the six filesystem workloads;
it does not claim a measured snapshot/restore result or a true raw-write result.

After a release participant's fill, the harness waits up to
postfill_idle_timeout_seconds (default/maximum 1800 s) for DirtyChunks=0,
Reconciling=false, PendingUnresolved=false and no CurrentCut. It records every
observation and elapsed wait in postfill-status.jsonl/postfill-wait.json. It does
not force a cut or change the schedule. If the configured volume never becomes
idle within that bound, the participant fails with NO_IDLE_WITHIN_BOUND as a
finding, rather than measuring the initial backlog as the short-job baseline.
This requires the typed CurrentCut status surface of the candidate release.

Every release fio job, including each short repetition, is bracketed with status
reads and sampled once per second. cut_windows and each report row's
cut_overlap_by_repeat identify whether any cut attempt overlapped that window.
An active CurrentCut or a change in successful/no-op/failed/refused attempt
counters marks overlap, conservatively including attempts at the bracket edges.
Thus an attempt finishing between polls is not silently called idle. Product
completion timestamps describe successful cuts; status/attempt evidence also
exposes failed attempts. Do not present a median of mixed populations without
its per-repeat overlap flags.

Before any counted release fill, product_source names a Git checkout containing
the exact tested product_revision. The harness reads committed chunk stats and
durable-provider source at that revision and requires the typed CurrentCut
field and its status wiring. It then reads the same holder's loopback /status
and requires Version to be exactly REVISION modified=false. Unknown, different
or modified builds and source without typed cut status refuse qualification.
The source hashes, holder status and capability receipt are retained. A private
guest needs that read-only source checkout as well as its host backing receipt.
Only after this proof may an omitted CurrentCut mean idle, as the wire contract
intends; omission on its own is never a capability signal.

Cut-attribution counters are checked monotonically at every adjacent observation,
including each refusal-reason counter. A visible restart/reset makes attribution
unavailable and refuses that measurement even if the final total recovers. Raw
metadata is partitioned before comparing source revisions: failed or unknown raw
provenance is retained separately and cannot change a valid G4 comparator verdict.
Measured raw cells are still refused because this round omits raw reads/writes.
