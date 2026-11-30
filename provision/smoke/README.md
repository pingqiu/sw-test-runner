# Azure one-VM smoke controller

One Linux command: local dry-run -> Terraform init/plan/apply -> shared pack direct HTTP phases -> finally destroy -> independent resource-group list. No S0b admission, GO, materializer or authorization receipts on this cloud path. M01/M02 strict entry is unchanged.

Only run with the manager launch token, current price/cap check, an empty dedicated RG and one run at a time. This Draft has local/loopback evidence only; no account calls or launch qualification.

## Private controller configuration

Terraform 1.17.1, Azure CLI and credentials stay on the Linux controller. Use the existing `provision/terraform/azure-validation` tfvars: explicit subscription/RG, westus2 D2s_v5, pinned image, login **public** key and controller /32. Work/hard UTC deadlines include cloud cleanup reserve; hard end must be minute-aligned and <=75 minutes away (60 min work + 15 min cleanup reserve); cap <=$3. All paths below are absolute.

```json
{
  "source": "/private/repo",
  "module_sha256": "<pins result>",
  "variables": "/private/run.tfvars.json",
  "variables_sha256": "<pins result>",
  "output": "/private/new-run",
  "estimated_usd": 0.12,
  "cloud": {
    "ssh_key": "/private/client-key",
    "files": {
      "weed": {"path": "/private/artifacts/weed", "sha256": "<approved hash>"},
      "weed-volume": {"path": "/private/artifacts/weed-volume", "sha256": "<approved hash>"},
      "native.tar": {"path": "/private/artifacts/native.tar", "sha256": "<approved hash>"}
    }
  }
}
```

The released af8c native archive contains top-level `seaweedkv_native/`. Extract it unchanged into run_root and pass run_root as native_dir; do not repack it or add a native/ prefix. The cloud HTTP smoke uses the OS filesystem under the inventory run_root, with no disk formatting. The declared cache disk stays unformatted. This is an infrastructure smoke, not cache-disk performance or rotation qualification.

The controller generates a fresh **server** ed25519 key before Terraform plan/apply, writes it in mode-0600 `host.auto.tfvars.json`, and uses its public half through infra.Node FixedHostKey for the first SSH. Cloud-init installs the private half only on that VM; it is also present in private Terraform plan/state. The client authentication private key never goes to the VM. Keep config/output/state/plan private, never V:/shared evidence. Do not print them. Terraform command output is withheld from command logs.

## Commands

```sh
go build -o /private/bin/seaweed-cloud ./cmd/seaweed-cloud
seaweed-cloud pins --source /private/repo --variables /private/run.tfvars.json --json
seaweed-cloud plan --config /private/config.json --json # local checks, effects=[]
# Manager token required (the LAUNCH hub id; run refuses without it):
seaweed-cloud run --config /private/config.json --launch-token <24-hex hub id> --json
# Recovery, including after controller/session death (procedure: ../lifecycle/RECOVERY.md):
seaweed-cloud destroy --config /private/config.json --json
seaweed-cloud verify --config /private/config.json --json
```

Run requires a fresh private output directory. Init uses the committed provider version/lock, no repair. The locks retain every previous hash and add the Linux unpacked h1 obtained from the existing verified Linux zip (same azurerm 5.12.0). No credentials are transferred; no environment TF_VAR/TF_CLI_ARGS override is accepted.

The pack waits for cloud-init, uploads and checks the three artifact hashes, installs embedded #19 worker files, starts master/volume/filer/S3, waits for HTTP readiness, runs 16 x 1 MiB SET+immediate exact GET, and saves worker output and service logs. Every command has a deadline; nonzero/missing summary/wrong bytes fails. No workload retries or HTTP fallback. The VM is destroyed even if setup/workload fails. Normal teardown does not turn workload failure into PASS.

Expiry tags remain, but there is no native shutdown schedule or DevTestLab registration requirement. The run itself destroys resources and lists the full RG. If the controller/session dies, the next session must run the same destroy + verify before any new create; compute, disks and IPs can keep billing until cleanup. Hard-deadline teardown is best effort.

UNKNOWN apply stays sticky: destroy + an empty list cannot prove that an unresolved create will not finish later. `CREATE_UNRESOLVED` never becomes `COMPLETE` without resolving that pending create; remaining IDs and nonzero status must be reported to the owner. `verify` is locally bounded to 30 seconds. The RG/RBAC stay.

Transport retries are deliberately narrow: up to two more attempts after 10/30
seconds, inside the existing deadline, for apply/destroy/resource-list only.
The entire output must be a known standalone transport form or complete Error
blocks separated only by whitespace. Unknown text before, between or after
those blocks refuses retry; no prefix is discarded. The supported
provider envelope is the observed no-color Public I P Address update (PUT)
reset, with its exact optional Terraform source context; standalone reset/EOF/TLS
forms are explicit alternatives. Unknown provider wrappers, extra details or
mixed diagnostics refuse retry, even if they mention a reset. This is a complete
message allowlist, not a keyword blacklist. Apply retry first re-plans with
`-refresh=true` in the same state. Its synced `apply-transport-unknown` marker
is never removed automatically, including after success, destroy or verification;
explicit provider evidence and operator disposition are still required.

The classifier judges a failed tool's stderr, where Terraform writes its
diagnostics; its stdout refresh, plan and progress text is not part of the
failure and stays in the recorded output. Unknown stderr text still refuses
retry. A lost create PUT may have completed in Azure outside state, so before the retry each such block's
exact ARM ID is re-read. Absent: the retry proceeds as before. Present: it is
imported at the block's source-context address only if it is in this
subscription/RG, of that address's resource type, and carries this run's exact
`seaweed_run` tag; the following re-plan must not delete or replace it. Anything
else refuses, and the sticky apply marker stays. Generic forms that name no
resource keep the plain retry.
Lost create PUTs are recognized for every top-level type the module creates
(`moduleTypes` in `types.go`; run 7e lost a VM create), with the block's
address of the matching Terraform type. A test keeps `moduleTypes` equal to
the module's resource types, so the create re-read and the sweep cover any
new type.
No Delete form is allowlisted: every lost Delete response goes through
the re-read rule below, on destroy only. A Delete reset during apply refuses
(fail-safe; applies create into fresh state).

Deletes follow one generic rule instead of per-type forms. If a destroy's
stderr is only complete Terraform `deleting <Type> ...: performing Delete:
Delete "<ARM URL>": HTTP response was nil; connection may have been reset`
blocks, each with an exact ARM ID inside this subscription and RG, the
controller re-reads each ID with `az resource show`:
- One JSON object means present. The bounded same-state destroy retry
  deletes it again.
- az's exact `ResourceNotFound` for that same type, name and RG means
  absent, i.e. deleted.
- Anything else refuses the retry.

The orphan sweep treats an exact `ResourceNotFound` on its fresh show as
already deleted. A reset on its own delete re-reads that ID: absent means
done, present means a re-delete (at most two more). Create/PUT is unchanged
and keeps the form allowlist above. The controls are run5's NIC and run6's
Managed Disk lost Delete responses and run6's sweep `ResourceNotFound`.

## Verification limits

CPU tests drive the actual native command boundary with fake Terraform/az, including a late asynchronous create after recovery's empty list. Loopback SSH tests use a real handshake to prove pinned-key success/mismatch refusal and exercise transfers/phase calls. Their server simulates service/worker output: they do not execute weed/cloud-init/the native connector or prove Azure service compatibility. Existing M01/M02 strict tests remain unchanged. Cloud qualification still needs the manager token.

Offline resource regression control (mock provider only, no Azure account):

```sh
terraform -chdir=provision/terraform/azure-validation test -filter=tests/shutdown.tftest.hcl -json -verbose > /private/mock-plan.jsonl
python3 provision/terraform/azure-validation/tests/check_no_devtestlab.py < /private/mock-plan.jsonl
```

This checks the actual one-VM mock plan for absence of DevTestLab resources and preservation of expiry tags. Controller destroy/verify/UNKNOWN code is unchanged.

## Failed cloud-step evidence

Every remote command records its step name, exact command, stdout, stderr, exit code and transport error in mode-0600 `cloud-step-NNN.json` in the private local output directory. Upload attempts record their operation and error too. A failing step's name and command also appear in the controller's JSON error. Cloud-init status output is retained.

Before returning a pack failure to the controller's finally destroy, the pack makes one best-effort read-only capture over a fresh connection with the same pinned SSH key. It saves journal output for this run's services, cloud-init output, pinned worker source and worker log/JSONL files in `cloud-failure-fetch.json`, including stderr/exit/error if fetching fails. Missing remote files are marked MISSING. It never collects user-data, private keys or Terraform files. This JSON is private evidence; do not publish raw logs without inspection.

The capture is bounded to the lesser of 60 seconds and remaining work time, including connection/session I/O. It never extends the work/hard envelope or borrows cleanup reserve. A canceled/expired work context records the failed fetch without retrying. Fetch failure never blocks destroy; evidence write failure remains a pack error. Existing UNKNOWN, full-RG verify and verdict semantics are unchanged. Evidence capture is not a cloud workload retry.

## Mandatory local artifact preflight before another VM

Use the exact af8c weed, weed-volume and native.tar.gz together (the test pins all three SHA256s), on a Linux controller or with a cross-built Linux test binary:

```sh
# Requires Go1.25+ for compiling; never requires cloud credentials.
go test -c -o /private/cloud-pack-preflight.test ./packs/seaweed
SEAWEED_CLOUD_ARTIFACT_DIR=/private/af8c-artifacts /private/cloud-pack-preflight.test -test.run '^TestCloudPinnedArtifactsOffline$' -test.v
```

The opt-in preflight drives RunCloudHTTP over loopback pinned SSH, using the production command strings and upload path. It executes real local uploads, all artifact hash checks, unchanged tar extraction/configuration, and the production worker argv with --dry-run. Every remote command gets a real shell syntax check. Service startup argv is parsed by the pinned binaries with help, via a local systemd substitute that never starts a service. The worker native_dir must bind the actual extracted package parent. Discovery without the env flag skips the preflight and performs no artifact work or host contact.

Cloud-init status/ownership, actual systemd startup, HTTP readiness, service journals, native Python3.12 import and live KV are explicitly NOT_RUN offline. An older local glibc may also prevent the pinned volume CLI from loading (current WSL lacks GLIBC_2.38); that is NOT_RUN, not an argv/runtime PASS. The test deliberately returns from the production pack at the live-workload boundary with exit77; it never fabricates an ACK/exact PASS summary. These limitations still need the reviewed cloud smoke; the local setup preflight does not qualify service/native runtime compatibility.
# Ten-node HTTP execution (Draft; launch token required)

Set `cluster:true` in the pinned tfvars for one meta D4s_v5, six volume D2s_v5
and three client D2s_v5 hosts. `plan` describes ten VMs without cloud calls.
The wiring uses the existing module's `for_each`, inventory and per-role ports.
Per-node server keys are generated before apply and stay in private cloud-init
and state; the controller client key is never transferred. The default remains
the qualified one-VM layout. Ten-node execution uses the shared pack's bounded
fan-out/barriers: prepare, meta, six volumes, three clients, grow, baseline,
concurrent KV+S3 batches, storage snapshots and collection. Any node failure fails
the run and reaches same-state destroy. Client ACK/exact FID/owner joins prove
that every owner is exercised. Size/FileCount are storage deltas, not server
request/transfer counters; those counters are not measured. This is the narrowed
functional evidence contract, with no throughput or server-request-rate claim.
The default cluster command remains refused until review acceptance; injected
local pack controls can exercise it. This code is not cloud-qualified yet.

For a cluster run, choose a unique lowercase run ID (letters/digits/hyphens,
maximum 50 characters) and set output to
`~/.local/state/seaweed-cloud/runs/<id>` expanded to an absolute path. The output
basename becomes the generated Terraform run ID and `seaweed_run` tag. Caller
`host_keys`, `node_host_keys` and `run_id` variables are reserved and refused.
Every taggable resource is tagged explicitly; the ten VM-created OS disks are
tagged using exact Terraform-exported IDs before deploy. Untaggable subnets,
NIC IP configurations and associations/attachments are covered by full-RG absence.

The finally path always destroys through the saved private state, then checks
both the whole test RG and the subscription. From the subscription, every
resource tagged for this run (any RG) and every VM, managed disk and public IP
in the run's own RG count. Untagged VMs, disks and public IPs in OTHER resource
groups (another run's) neither block the pre-create check nor count as residue;
they are listed in `subscription_other_billable`, report-only, and never
deleted. A failed/malformed list or
any matching ID prevents clean completion. The JSON `billable_resources` field
includes the check time or UNKNOWN; an empty snapshot never settles UNKNOWN apply.
`estimated_usd` and `cumulative_estimated_usd` use the frozen per-run estimate
and `prior_estimated_usd` from config; the cumulative limit is $10 and per-run
limit $3. `actual_cost_usd:null` means billing has not settled, not zero cost.

If the controller dies after apply, use the same Linux user and saved directory:

```sh
seaweed-cloud cleanup --run <id> --dry-run --json
seaweed-cloud cleanup --run <id> --json
```

`run --dry-run` and `verify --dry-run` use the existing local `plan` path;
they issue no Terraform, Azure or SSH commands. Plan and run check that the output
parent already exists and permits directory creation by the actual controller
user. This uses a uniquely named empty local probe directory, removed immediately;
it creates neither the missing parent nor the run output. Missing, non-directory,
unwritable or uncleanable parents return nonzero with `OUTPUT_PARENT_REFUSED` and
a remedy. Create the intended `runs/` parent privately (0700) before preflight.
Standalone destroy/verify/recovery do not need this probe. Ordinary `run` has no dry-run
default and intentionally applies. Saved-state `cleanup --run` requires an
absolute, resolvable controller HOME; unset/relative HOME refuses before reading
any recovery file. It never searches the current directory for state.

## Resource-group claims (concurrent runs, #140)

A run claims its subscription + resource group before it creates its output
directory: `~/.local/state/seaweed-cloud/claims/<subscription>__<rg>.json`
(lower case, O_EXCL), recording run, output path, controller host, pid, process
start time and launch token. Runs on different RGs proceed concurrently; a run
on a claimed RG is refused `RG_CLAIMED` before any cloud call, wherever its
output directory is. The sibling-directory `RECOVERY_REQUIRED` gate stays, but
blocks only on an unfinished sibling that targeted the same subscription + RG (read
from its saved `run.auto.tfvars.json`; unreadable = still blocks), so one seat can run
in two RGs under one `runs/` parent. The claim is released only when the run, or a later `destroy`/`cleanup`
of it, records a clean outcome, or when the run never started an apply (it
cannot own anything in the RG). A failed cleanup, an UNKNOWN apply or a killed
controller keep the claim: recover with `cleanup --run <id>` (outputs under
`runs/`) or `destroy --config <output>/recovery.json` until the outcome is
clean. `seaweed-cloud claims` lists every claim with `live` (same host, pid
alive with the same start time) and `output_settled`; it never releases one.
A claim whose holder is dead on this host and whose output is settled is
replaced by the next run on that RG; any other held claim refuses.

This reads `recovery.json`, the exact module/vars snapshot and Terraform state;
the original checkout, input config, artifacts and guest client key are not
required. No re-apply occurs. Preserve the private run directory until absence
is confirmed; it includes sensitive host keys/state. Existing `destroy --config`
and one-VM behavior remain available. A killed local controller after settled
fake apply is covered by an actual CLI/subprocess recovery control. UNKNOWN
apply stays non-clean even if destroy/list are empty; notify the run owner.

## Cluster orphan cleanup contract

`rg-codex02-azure-test-20261029` is dedicated to the runner Azure lane. The manager issues serialized run tokens: one run at a time, with no external writer or retagging in this RG. After same-state destroy, cluster cleanup sweeps only supported resources in this RG carrying the current run tag, in VM -> NIC -> public IP -> disk -> VNet -> NSG order (a VM created outside state holds its NIC; run 7e). The VM's detached OS disk goes as a disk. It journals and waits for each deletion, then runs the full RG and subscription scans. Unsupported or untagged residuals are reported, never deleted by this sweep.

The fresh pre-delete tag read is a sanity check under that exclusive-writer contract; it is not atomic ownership proof and cannot protect against an external retag between show and delete. Show must return exactly one standalone JSON object; arrays, concatenated objects and trailing tokens refuse. No added read loop attempts to close that race. Sticky create uncertainty and any destroy failure remain non-clean even after the observed resources are gone.

## Opt-in read chaos on the ten-node cluster (Draft)

Set `"chaos": true` in the config's `cloud` object to run three read-only cases after the `after` phase and before collection, one after another. The cases are a volume restart on vol1, a filer restart on meta and a volume freeze on vol1. Without the field the run is unchanged, and the one-VM layout refuses it. The controller drives every step over the same pinned SSH sessions: no runner, key, policy or custody on any VM.

Each case seeds fresh keys on client1-3 and starts the unchanged 120 s HTTP-loader read load. After 30 s it stamps P on every client's own CLOCK_MONOTONIC and sends the fault only when all three stamps succeed. A restart is `kill -KILL` of the unit's MainPID, a wait until that generation is gone, and the same command started as unit `<role>-g2`, with a changed PID/start and readiness. A freeze is SIGSTOP, then S after every thread is `T`, a 20 s hold, C before SIGCONT, and R after no thread is `T`. Each client is judged against its own markers with the lab's `checkWindow`: each failed GET starts at or after P_c, and the first exact completion is at or before P_c+60. For a freeze, only GETs of keys whose seeded fid sits on a volume the frozen server reports (its `/status` read after the seed) count, because the filer serves every other key from vol2..vol6. A client with such keys needs C_c-S_c >= 20 s, one such GET spanning [S_c,C_c] and one starting after R_c. A client with none is recorded in `exposure.json`, not failed, and at least one client must be exposed. The restart cases claim only that every failed GET starts at or after P_c: a restart that no client read through still passes. The freeze targets the role's live unit, which is the `-g2` replacement after the volume restart. Named recovery GETs must be exact. Markers, fault witnesses and step logs go under `<output>/chaos/<case>/`.

Budget about 8 more minutes of all ten VMs (about +$0.15) and set the work deadline accordingly. This covers HTTP reads only: no DC/RDMA, S3 outage, write-under-fault or replication chaos.
## Read-only settlement observation

On the Linux controller:

```sh
seaweed-cloud settle --resource-group RG --vm VM --subscription UUID
```

This command performs only `az monitor activity-log list` (offset `1h`, at most
1000 events), `az resource list` and `az disk list`, scoped to the RG. Omit
`--subscription` to use the Azure CLI's current subscription. All three queries
share a 30-second deadline. It prints one JSON result:

- `SETTLED-CLEAN` (exit 0): both lists are empty, there is a successful delete of
  the named VM after every observed write to it, and every listed administrative
  mutation has a terminal event.
- `SETTLED-EXISTS` (exit 1): lists contain resources and no listed mutation is
  pending. `resources` contains sorted, deduplicated ARM IDs, including disk-only
  residue.
- `UNKNOWN` (exit 2): query failure, invalid/missing evidence, a pending operation,
  the event limit reached, or empty lists without the required delete evidence.

Operation events are matched by operation ID, resource ID and operation name;
their timestamps, not list order, determine the latest status. A request whose
latest status is non-terminal (Started, Accepted) is settled only by a completion
of its own. An asynchronous operation logs its completion as a chain of terminal
events under another operation ID, with the same correlation ID, resource ID and
operation name. A correlation ID names an umbrella action and can hold several
requests, so per correlation, resource and operation the requests and completions
must alternate in time: each completion after its request, before the next
request. Otherwise the pairing is ambiguous and the result is `UNKNOWN`. One
exception is observed, not documented by the provider: the OS disk a VM create
writes implicitly logs no completion of its own. That disk write is settled only
when the disk is the target VM's OS disk (the runner's modules name it
`<vm>-os`: `provision/standing/main.tf`, `provision/terraform/azure/main.tf`),
the target VM's write of the same correlation succeeded after the disk write's
last pending event, and the disk was deleted successfully after that success. No
other pending write is settled by a delete; a VM created outside these modules
stays `UNKNOWN` for an operator.
See the
[Azure activity schema](https://learn.microsoft.com/en-us/azure/azure-monitor/platform/activity-log-schema)
and [CLI query](https://learn.microsoft.com/en-us/cli/azure/monitor/activity-log#az-monitor-activity-log-list).

This is a bounded observation, not an authoritative resolution of an unknown
provider operation: activity delivery can lag and the three reads are not an
atomic snapshot. It never deletes cloud resources, updates run outcomes or
releases claims. `CREATE_UNRESOLVED` still requires operator resolution.
