# L-1 hot volume

SOAK-CHAOS Part C L-1 exercises one RF1 volume. Each plateau runs bounded client writes and cuts alongside snapshot create/delete churn. An independent read/write probe uses LBA 1000, outside the load's LBAs 0–7. CAP C11, C4 and C7 identify the WAL ring, snapshot count and pending list slot under pressure. The shared overload judge applies L1–L4, including typed refusals from the product answer table, 2× p99 latency against the rated run's baseline, and recovery after the stop edge. Each window declares no fault. The post-stop drain is real snapshot work, so a stuck delete counts against recovery. Report other capacity observations without adding product bounds.

L-1 runs the shared snapshot-mode judge through `l1_judge.py`. It uses the shared L3 exact-detail BUSY matcher. A completed untyped answer whose detail is exactly `workspace lease: authority writer busy; retry` is counted with its history sequence and can yield KNOWN_ISSUE. Other untyped errors, missing completions and latency violations still fail. Runner shed slots are unstarted calls and remain a separate counter. The adapter retains the original L3 line in the artifact when the exception applies.

## Box and time

One exclusive Linux Standard_L16s_v3, 16 vCPU, 128 GiB RAM, local NVMe. Put the run work, filer data and logs on the owned NVMe mount, with at least 300 GiB free. The weed store is bounded at 256 × 1 GiB volumes. The one-volume loop uses short writes to one hot range; disk occupancy is an observation. Unexpected store exhaustion changes which bottleneck was tested and must be called out with the store samples. Use Go 1.25.14, Python 3, iproute2, curl, nvme-cli, and NVMe/TCP target and initiator kernel modules. HTTPS during staging for the product source, pinned weed and Go assets, and Go module resolution. Ship the private runner archive and matching binary from the workstation.

Book 14:00–20:00 UTC on December 9. Three 15-minute calibration plateaus and a rated run with three 75-minute plateaus leave 90 minutes for staging, four setups, recovery, judging and teardown. Reserve cleanup time before the grant expires. Use the build-of-record product commit recorded by the lead and the reviewed runner commit. The smoke and soak runner pin remains a4f2eb3.

## Start and stop

1. Verify the product is a clean checkout at the recorded full SHA. Verify the staged runner archive and binary SHA-256, and verify the weed 4.56 release asset SHA-256. The scenario checks product stamps and records the weed version. Confirm ownership and the grant in the run log. Preflight verifies local NVMe, the kernel modules, Go, and unused listener ranges 21000–21017 and 31000–31002. Use fresh alphanumeric tags for every invocation and an absolute owned work prefix.
2. Calibrate on the same box, with the same product, weed and runner builds. Each calibration invokes the same two workloads concurrently in single-inflight closed loops. Use `steps=baseline` and `step_duration=15m`. Retain each history and baseline verdict. A setup failure or a non-PASS baseline must be reported before progressing. A product FAIL is a product result.
3. Run `python3 -I scenarios/v3block/l1-rates.py BASE1/history.jsonl BASE2/history.jsonl BASE3/history.jsonl`. Record the three rates, median and spread for each workload. A spread above 20% in either workload makes L-1 UNKNOWN and ends rating. No silent fourth calibration. The write load rate counts writes and cuts and the snapshot load rate counts creates and deletes. Each rated loop scales its own median; blocked starts are recorded as shed.
4. Run one full scenario with the two recorded medians. Archive its history, all three overload verdicts, C0S, build stamps, status, daemon logs and calibration bundles. Require both load summaries per rated plateau, `rate_source=recorded`, the correct factors, and actual completed traffic from both workloads. Report any missing evidence as UNKNOWN when no product FAIL has already been established. The shared judge covers data safety on the independent probe stream and classifies concurrent load responses under L2/L3. Record verdict and recovery time per plateau. Any product FAIL goes to the lead immediately.
5. Stop and verify ownership cleanup, including daemon PIDs, listener ports, NVMe controllers, network namespaces and nft tables. Write END and release the box inside the booking. Transfer evidence before destroying the box.

Example invocation after staging and authorization:

```bash
# R, NVME, PRODUCT_SHA and RUNNER_SHA come from the grant and preflight.
common=(
  -results-dir "$R/results"
  -env "product_src=$R/src/seaweedfs/seaweed-block" -env "product_sha=$PRODUCT_SHA"
  -env "runner_src=$R/src/sw-test-runner" -env "weed=$R/bin/weed"
  -env "work_prefix=$NVME/l1-run-" -env port_base=21000
  -meta test_id=L-1 -meta "product_sha=$PRODUCT_SHA" -meta "runner_sha=$RUNNER_SHA"
)
scenario=scenarios/v3block/l1-hot-volume.yaml
cd "$R/src/sw-test-runner"
# Run and inspect calibration results individually, with distinct tags.
"$R/bin/swblock" run "${common[@]}" -env run_tag=l1b1 -env steps=baseline -env step_duration=15m "$scenario"
# Repeat with l1b2, l1b3. Extract both medians from the three histories.
"$R/bin/swblock" run "${common[@]}" -env run_tag=l1rated -env "write_rate=$WRITE_MEDIAN" -env "snapshot_rate=$SNAPSHOT_MEDIAN" "$scenario"
```
