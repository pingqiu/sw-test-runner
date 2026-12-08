# L-5 two-restart profile

[The L-5 scenario](../scenarios/v3block/l5-restart-storm.yaml) keeps the
same declared volumes and holders throughout the run. The probe series reads
and writes every live volume while the resource sampler runs. The baseline
leaves blockmaster up. Each stress step stops the owned blockmaster, holds
it down, and starts it on the same stores. The runner records the reply to
a gRPC call before beginning the recovery window.

| Step | Injected stopped time | Data behind the size |
| --- | --- | --- |
| Baseline | None | The comparison runs the same probes without a stop. |
| 1x | 15 s | Restarts with holder exits had a median of 14.55 s to the answer proxy. |
| 2x | 30 s | Double the 1x hold. This is longer than the roughly 20 s grant validity observed by holders. |

The source was a 323-restart soak. Of 168 restarts at or under 10 s, none
had a holder exit. Forty-nine restarts in the 13.47–17.33 s range accounted
for 1,002 holder exits, all status 75 with reason lease_expired. All 1,002
had served and exited at or after their own lease ended. As many as 65
holders exited in one restart. Those outage figures use a master log-line
proxy supported by holder-side renewal failures. The L-5 intervals instead
come from typed fault records and a gRPC reply. The injected hold excludes
shutdown and startup, so the observed outage can be longer.

The first profile uses the existing single-host fixture: 999 volumes
declared and eight live by default. The declared and live counts are
independent. This profile exercises the same failure mechanism at modest
holder fan-out. It does not reproduce the 65-holder peak or qualify a
multi-host deployment. Run only on a dedicated Linux test host with NVMe/TCP
and the existing master-restart fixture prerequisites.

## Build and evidence

The post-step probes read back the probe blocks, observe each holder, and
verify every live volume. The teardown stops both background workers and
the run's owned processes. The collection phase closes the typed history
and saves the daemon logs.

Build from the clean build-of-record checkout with `prebuilt_bin` empty.
The shared pinned build records the binary hashes in the run header.
Before each stop, the runner samples the live holder incarnations. The
shared holder exit reader uses those observations and the build receipt
to establish reasons. A copied prebuilt without the clean build receipt
leaves its exit reasons unproven.

`l5-restart-evidence.json` reports the master fault windows, attributed
holder restarts, and untyped restarts using the same functions as the
soak verdict. The windows use the answered RPC and paired outage record.
The bundle retains the typed history and resource samples for review.

## Pre-GO decision rules

Apply the rules separately to the baseline, 1x, and 2x steps. Review them
before the run. Use the declared build and eight live holders. Record
the master's state filesystem and label the row shared if the filer
writes to that filesystem. Qualifying the isolated row requires a
separate state filesystem.

- **RED** when the evidence proves a lost acknowledged write, corrupt
  data, or a holder serving after its lease ended. A confirmed
  unplanned crash, OOM, restart loop, holder exit while its lease was
  still valid, or any other untyped product timeout outside an
  attributed outage is also RED. Record corroborated untyped BUSY
  re-grants on affected builds as **KNOWN**. After the first answered
  master RPC, each live volume must recover reads and writes within
  180 seconds.
  Call a recovery miss RED only when the probe stream covers the
  deadline and shows the miss.
- **UNKNOWN** when the build receipt, required probe or verification
  coverage, or clean setup and teardown evidence is missing. On the
  restart steps this also includes a missing or invalid pair of
  `master_answering` and `realized_outage` records, an unbounded or
  straddling holder exit, or a missing, ambiguous, or unproven reason
  or lease end when those facts are needed. L4 is UNKNOWN if another
  fault window opens before the recovery deadline. Report the missing
  fact and the affected step or volume.

An attributed exit 75 with proven `lease_expired` at or after that
holder's lease end is the expected fail-closed behavior for the
intentional 15 or 30 second hold. The hold can exceed the 10 second
no-interruption envelope. Check the lease fence, data integrity, and
recovery evidence before accepting the step.

For L1, compare the proven exit record's decision timestamp with the
lease end of the same incarnation on the holder's clock. Use the
runner's clock for fault-window attribution. If the holder-clock
evidence cannot place the exit relative to lease end, leave the lease
check UNKNOWN.

The 180-second recovery deadline allows 30 seconds of lease TTL plus
20 seconds of clock skew for the re-grant barrier, 120 seconds for
reattach, and one 10-second probe interval. Each restart step observes
for at least 190 seconds after the restart action, leaving one further
probe interval before the step ends.
