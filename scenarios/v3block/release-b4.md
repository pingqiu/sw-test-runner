# v1.1.4 release automation (B4)

## Data upgrade and rollback, then density

Run from a native Linux runner host with the same loopback NVMe fixture and
owned-process tooling used by the v3block release scenarios. Supply clean
product checkouts of v1.1.3 and the exact v1.1.4 RC with their full commits.
One invocation builds both product pins, runs the two fixtures in sequence,
and writes independent bundles. The output directory is created by the script.

    bash scenarios/v3block/release-b4.sh \
      /path/to/swblock /src/v113 V113_FULL_SHA /src/v114-rc RC_FULL_SHA \
      /path/to/weed /results/v114-b4

- The upgrade run writes all 1,024 blocks of a 4 MiB volume, cuts, and reads
  them on v1.1.3. It switches the master, holder and CLI to the RC while
  keeping the stores, checks every old block on the RC, writes and cuts a new
  pattern, then checks all blocks on the RC and after rolling back to the old
  binaries. Digest comparisons are against that run's acknowledged writes.
  The bundle contains the runner checks, the full history and the per-stage
  block-verification receipt.
- The density run holds sixteen separate 4 MiB volumes open, writes a block
  and snapshots each volume. Its bundle records every create, attach and
  snapshot latency in milliseconds and the per-operation p50, p95 and p99.
  The run reports how many operations completed. It applies no latency
  threshold.
- Both runs use the existing owner ledger and always-teardown phase. The
  top-level summary records the runner exit codes independently.

## Extended B1 soak

Render from the current B1 soak scenario rather than copy the 24-hour
scenario. The render prints the requested capacity envelope for provisioning.

    python3 scenarios/v3block/release-b4-soak.py plan /results/soak-72h.yaml

B1 launches the rendered file once with its ordinary product, source, runner,
Weed, repository mirror and cache inputs. The unchanged load mix, steady
load, session and sampler run against the same stores for the full 72 hours.
The generated plan adjusts duration and end bounds together, raises the
operation and name budgets and retains the existing preflight and teardown
conditions. The default envelope is 482,760 draws, 783 spare names, 2,900 GiB
for Weed, and 54 GiB for results. Qualify startup and capacity on the RC.
In particular, measure a master restart with all 817 names declared. The
canonical scenario records about 34 ms per name, which would put this larger
plan beyond the 10-second MO short-outage bound. Keep the rule unchanged
and demonstrate its coverage on the selected host before the rated soak.

During that run a parallel read-only job freezes the first 24 hours on the
same history clock, writes the prefix and its SHA-256 receipt, then exits
while the workloads continue. The prefix is evidence for B1's live 24-hour
judge. It contains the actual open operations at the cutoff and does not
fabricate the generator, session, or ownership teardown's end records. The
scenario's ordinary terminal verdict and exit status are produced after the
72-hour run finishes.

The final RC acceptance needs the B1 live-window ruling and runner entry
point, the exact v1.1.4 RC, and a host that passes the extended preflight.
