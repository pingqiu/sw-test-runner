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
- The density run holds sixteen separate 4 MiB volumes open and records a
  census of all sixteen serving holder processes before it writes a block
  and snapshots each volume. Its bundle records every create, attach and
  snapshot latency in milliseconds and the per-operation p50, p95 and p99.
  The run reports how many operations completed. It applies no latency
  threshold.
- Both runs use the existing owner ledger and always-teardown phase. The
  top-level summary records the runner exit codes independently.

For a density-only rehearsal with the v1.1.3 faf420c1 checkout, provide
that checkout as the product input:

    /path/to/swblock run -results-dir /results/b4-density \
      -env runner_src=/src/sw-test-runner -env product_src_new=/src/v113 \
      -env weed=/path/to/weed /src/sw-test-runner/scenarios/v3block/release-b4-density.yaml

## Separate 24-hour gate and 72-hour #49 run

Use the same exact v1.1.4 RC on two independent hosts and start the runs
together with distinct effective seeds. The profile commands below write
their YAML inputs. B1 supplies the host lifecycle and ordinary product,
runner, Weed, repository mirror and cache inputs.

    python3 scenarios/v3block/release-b4-soak.py plan /results/gate-24h.yaml --hours 24
    python3 scenarios/v3block/release-b4-soak.py plan /results/evidence-72h.yaml --hours 72

- **Release gate.** The 24-hour profile is a byte-for-byte copy of
  `soak-24h.yaml`. It uses the existing 151-name profile and unchanged
  10-second MO bound. The run ends and tears down. The gate requires both
  the judge-of-record exit code 0 and terminal `soak_verdict` PASS with all
  deciding checks exercised, as in 4g.
- **#49 evidence.** The 72-hour profile keeps the same load mix and default
  fault settings. It raises limits to 482,760 draws, 783 spare names
  (817 declared names total), 2,900 GiB for Weed and 54 GiB for results.
  Default generator seeds are 1 for the gate and 2 for the evidence run.
  When supplying both seeds explicitly, keep them different. The 72-hour
  run gets its own terminal verdict after teardown. Its result has no
  effect on the v1.1.4 release gate.

At hour 24 of the 72-hour run, a read-only job seals the complete prefix
and its SHA-256 receipt as a non-gating health checkpoint. This reflects
the actual records and open operations at the cutoff. A failed checkpoint
is visible in the action result while the workload continues. Only the
terminal judge, after the run ends, produces a verdict.

Both runs use the same terminal judging policy, including MO's 10-second
bound. The 72-hour profile keeps all 817 declared names and the existing
fault settings. Before starting it, review the B6 scenario 13 restart
measurements from SIGTERM at 50 through 817 names. Raise a restart over
10 seconds at 817 names as a possible #13458 regression before launch.
