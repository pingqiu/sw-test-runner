# Standing test box (Azure spot)

One standing Linux box for smoke work (root, dm-flakey, NVMe/TCP loopback, swap smoke) that would otherwise contend on
WSL. Later, optionally, a self-hosted CI runner for trusted branches only (separate approval; the registration token is
handed over by the owner, never fetched here).

## Shape
- `Standard_D32ads_v5` (32 vCPU, 128 GiB, local NVMe temp disk = scratch, wiped on every deallocate), `westus2`.
- Spot, `eviction_policy = Deallocate` (OS disk kept), `max_bid_price = -1` (evicted for capacity only, never price).
- Own RG `rg-<seat>-standing-<yyyymmdd>` (created here unless `create_resource_group = false`), own VNet/subnet, NSG
  with exactly one inbound allow: SSH from the operator's `/32`.
- No Azure identity on the VM, no credentials, no lab or share access; the SSH key pair is made for this box only and
  its private key stays on the workstation.
- Premium SSD OS disk 256 GiB.

## Two test groups (optional)
`groups-setup.sh GO_VERSION GO_SHA256` (with `az1-disks.sh` copied next to it), run once over SSH as root after apply, makes the box hold two parallel test
groups, a and b, each with:
- its own user (`swa`, `swb`) and its own `/mnt/a` or `/mnt/b` (run root, TMPDIR, GOCACHE, GOPATH): its own local
  NVMe disk on a box with exactly two (an L-series box such as `Standard_L16as_v3`), else a directory on the temp disk;
- its own network namespace (`ns-a`, `ns-b`, loopback only), so two all-package or -race runs never collide on a port.

Local disks come back blank after every deallocate, so a boot unit (`az1-groups.service`) formats and mounts them
and recreates the directories and namespaces.
`az1-disks.sh` makes the disk decision (two local NVMe disks, one, or the temporary disk mounted on `/mnt`) and
refuses when `lsblk` fails, when there are more than two local NVMe disks, or when `/mnt` is not a mounted disk
separate from the OS disk; the unit then fails and `az1-run` refuses while it is not active, so a test store never
lands on the OS disk. Go goes to `/opt/GO_VERSION` (OS disk) from the official tarball, checked against `GO_SHA256`.
`az1-run a|b CMD...` runs a command in one group and holds the idle guard's job marker while it runs. Without the
marker an SSH-less run would look idle.

For a shared, existing RG set `create_resource_group = false` and tag the box with `extra_tags` (for example
`{ owner = "claude04", purpose = "az1-standing" }`); teardown removes only this module's resources.

## Idle guard
A systemd timer (every 5 min; the idle clock lives in `/run`, so it restarts at each boot; any inspection failure means "do not stop") treats the box as active while an SSH connection is established or a job marker
`/run/standing/job-*` exists (a CI job must write one while it runs). After `idle_minutes` (default 60) of neither, it
powers the OS off.

**Billing caveat:** an OS power-off leaves the VM `stopped` (still allocated) and **compute keeps billing**; only a
deallocate stops it. Without an identity on the box, deallocate comes from the controller:
`seaweed-cloud standing stop` (and `status` reports `compute_billing: yes` for `stopped`).

## Controller commands (Linux controller)
```
seaweed-cloud standing plan    --name N --resource-group RG --module provision/standing --vars box.tfvars.json
seaweed-cloud standing apply   --name N --resource-group RG --launch-token ID   # applies exactly the reviewed plan
seaweed-cloud standing start|stop|status --name N --resource-group RG          # stop = deallocate
seaweed-cloud standing destroy --name N --resource-group RG --launch-token ID   # then RG listed empty / gone
```
A box in an existing, shared RG (`create_resource_group = false`) is planned with `--shared-rg`, and every later
command repeats it: `standing apply|start|stop|status|destroy --name N --resource-group RG --shared-rg [...]`.
Its destroy verifies only the resources tagged `standing_box=N`; the RG and its other resources are never touched.
A box that joins another box's subnet (`existing_subnet_id`) inherits that subnet's NSG: its own
`allow_subnet_traffic` does not change the existing subnet's rules (set it on the box that owns the subnet).
State lives under `~/.local/state/seaweed-cloud/standing/<name>/` in plan generations `gNNNN/` (module copy, pinned
`box.tfvars.json`, `identity.json` with subscription/RG/name, `standing.tfplan`, Terraform state, `READY`, `ATTEMPT`,
`apply.json`). The tfvars must carry `subscription_id` and name the same RG and box as the command.
- Every plan removes `CURRENT` first, then writes a NEW generation; `CURRENT` names it only after the plan completed.
  Apply runs only the `CURRENT` generation's saved plan, so a failed re-plan leaves nothing apply-eligible.
- Apply writes `ATTEMPT` before Terraform runs; that generation is never "new" again. The live generation (an attempt
  not verified destroyed) binds start/stop/status/destroy: its pinned inputs (sha256-checked) and its subscription/RG.
- A failed, killed or receipt-less attempt stays `UNRESOLVED` across restarts: apply and plan refuse, and destroy + an
  empty RG reports `UNRESOLVED`, never clean. A plan is refused while any generation is applied or unresolved.
- Any read error on generation evidence other than "does not exist" is `UNKNOWN` (fail closed), never "absent".
- A request rejected by input validation (vars, target, token) is not a re-plan: `CURRENT` and the eligible plan stay.

**Crash scope:** the files are written atomically (temp, fsync, rename) and survive a controller **process** restart.
A **machine** crash is out of scope (no directory fsync): afterwards run `seaweed-cloud standing status`, and if
anything is unclear:
- **Own RG** (`rg-<seat>-standing-<date>`, which holds only this box): tear down at the RG level as the backstop.
- **Shared RG** (`--shared-rg`): **never delete the RG**, which holds resources this box does not own. Use
  `standing destroy ... --shared-rg` while the generation state is readable. If it is not, delete only the
  resources tagged with this box, by id, and **always in the box's own subscription** `SUB`: the
  `subscription_id` of its `identity.json` (or of its launch notice's tfvars), never the ambient `az` default.
  First check that `az account show --subscription SUB --query id -o tsv` prints exactly `SUB` and stop if not;
  then `az resource list --subscription SUB --tag standing_box=N --query "[?resourceGroup=='RG'].id"`,
  `az resource delete --subscription SUB --ids <those ids>` (each id must contain `/subscriptions/SUB/`; the VM
  first, then NIC, public IP, NSG, subnet, VNet), and list again (same `--subscription SUB`) until nothing tagged
  `standing_box=N` is left in RG.

## Tests (no account calls)
```
terraform init -backend=false && terraform test        # mock provider: shape, no identity, SSH /32 only, refusals
go test ./cmd/seaweed-cloud/ -run 'Standing|ClassifyPower|PlanAddresses'
```

## On-demand and the reaper
- `priority = "Regular"` runs the same box on demand (e.g. while spot quota is pending): no eviction settings, same
  hardening (no identity, SSH /32 + deny-all). Default stays `Spot`.
- `reaper.sh SEAWEED_CLOUD NAME:RG...` runs on the controller and deallocates any box the idle guard powered off
  (`stopped` = still billing); `REAP_INTERVAL` (default 300 s), `REAP_ONCE=1` for one pass. Anything not `stopped` is
  left alone.
- **Silent failure:** a box whose status stays UNKNOWN, or whose deallocate fails, for `REAP_ALERT_AFTER` passes in a
  row (default 3) gets an `ALERT` line; a single pass then exits 3. `REAP_STATE/last` stamps the last completed pass.
- **Who runs it:** on the workstation, the Windows scheduled task `c04-standing-reaper` runs one pass every 5 min
  (`wsl -d Ubuntu -u root -- env REAP_ONCE=1 bash .../reaper.sh /root/c04-standing/bin/seaweed-cloud NAME:RG...`,
  log appended under the state dir). Every 6-hourly cost line reports `reaper last pass at T` from `REAP_STATE/last`
  and any ALERT; a stamp older than 15 min means the reaper is not running.
- **Switching priority replaces the VM:** `priority` is force-new; flipping an existing box between Spot and Regular
  destroys and recreates it (the OS disk and everything on it are lost). Destroy and re-plan deliberately instead.
- **No server-side backstop for Regular (decision B, Claude01 2026-11-21):** there is no Azure-side shutdown
  schedule (Microsoft.DevTestLab is not registered and was removed on purpose). A **dead controller means a stopped
  Regular box keeps billing** at the full on-demand rate (about USD 0.8/h per D16ads_v5) until the reaper runs again.
  Therefore Regular boxes run only while the reaper runs; every launch notice states a planned end date (at most 48 h,
  renewed explicitly) and the box is destroyed (`standing destroy`) at that date; if the reaper's last pass is more
  than 15 min old, deallocate by hand (`standing stop`) at once.
