# L-5 master restart storm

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

## Reading the result

The overload judge writes a separate JSON verdict for baseline, 1x and 2x.
It retains its safety, resource, response and coverage checks. L4 times
each volume's probe recovery from the master reply. The reported outage
duration runs from the kill invocation to that reply.

The runner reads the terminal JSON printed by the exiting holder from that
launch's own log before relaunch. It accepts the reason only when the
record's version, PID, volume and status match the exited holder. The judge
pairs a status-75 exit with the declared master fault window, from kill
invocation through five seconds after the restart reply. A master-related
reason inside the window is attributed to the fault. An absent reason inside
the window is counted as `window, no record`. An exit outside the window or
an incompatible reason yields UNKNOWN. The five-second tail comes from the
soak's measured attribution window. No whole-run latency or lease-end
contract follows from this diagnostic tail.

The post-step probes settle writes by reading their blocks, and the scenario
observes and verifies each live volume. The scenario does not deliberately
kill a holder or create a snapshot-delete intent. These operations have
their own fault cells. The Draft has synthetic and fixture coverage only.
