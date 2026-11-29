# T1 / G4 overhead harness

The rc.1 lab comparison is not run during development. Its physical raw NVMe
cells are **read-only**. The write baseline is always labelled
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
  counted only with all four comparator labels, matching source revisions,
  three samples per metric and individually counted participant results.
- `rehearse.py`: a 16 MiB ext4-file, 1-second-window rehearsal, with the actual
  fio binary and a 2,000 create/write/fsync workload. It only plans raw reads;
  it never opens a raw device. No root, ports, mounts or services. Results are
  explicitly `counted=false`; it does not stand in for either release frontend.
- `scenarios/v3block/t1-participant.yaml`: ordinary runner exec plus always
  collection for one already-prepared local participant. The booked fixture
  owns setup/teardown of guest, product, connections and filesystem. Execute
  inside each participant guest or host as appropriate, then collect results
  to the controller and summarize them. Do not compare a host-file workload
  with guest workload timings as if they were identical environments.

## Manifest

`schema: t1/v1`; `mode: rehearsal|counted`; full 40-hex `product_revision` and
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
baseline or chooses a device during a counted run. For raw, fio has --readonly
and only read jobs; raw writes/fsync/agent-filesystem rows stay NOT RUN.

Every non-raw counted manifest contains exactly these six workloads:
`npm-ci`, `git-clone`, `untar-5000`, `untar-100000`, `cold-find-stat`,
`create-fsync-2000`. Each specifies `cwd` (existing participant filesystem),
`prepare_argv` and `argv` as vectors, and a bounded timeout. The executable is
pinned; also pin workload.py and the asset JSON/archive inputs. Use the supplied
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
and p99 come from fio's sync.lat_ns percentiles, not write completion latency.
All fio errors, nonzero subprocess exits, absent/nonpositive throughput,
missing sync percentiles, workload verification errors and final-flush errors
fail the participant. Each child has a deadline and its own process group;
timeout kills and reaps that group. No shell interprets workload/fio argv.

A workload's operation_seconds excludes driver preparation and verification;
verification_seconds and driver_seconds are separately available. The harness
measures syncfs after the verified operation. total_seconds = operation_seconds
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
python3 scripts/t1/report.py raw/result.json local/result.json nvme/result.json iscsi/result.json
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
