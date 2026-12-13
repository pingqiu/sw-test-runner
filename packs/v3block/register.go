// Package v3block is the V3 SeaweedFS block storage product pack for sw-test-runner.
//
// It registers V3-specific actions (start_blockmaster/blockvolume/blockcsi,
// cluster-spec apply, primary wait, status read, anti-authority-leak assert)
// on top of the product-agnostic runner core.
//
// V3 daemons live in the seaweed_block module (github.com/seaweedfs/seaweed-block).
// This pack does NOT import V3 daemon types — actions take binary paths from
// scenario YAML, spawn processes, and parse stdout/HTTP/log output. This keeps
// the V2 testrunner module dependency surface minimal.
//
// Action prefix: every V3 action is named v3_* to avoid name collision with
// V2 packs/block/ actions. Per the audit at
// sw-block/design/test/v3-phase-15-v2-testrunner-plugin-audit.md §4,
// V3 must NOT register actions with V2-shaped authority semantics
// (no promote, no demote, no set_lease, no role assignment).
package v3block

import (
	"os"

	tr "github.com/pingqiu/sw-test-runner"
)

// RegisterPack registers all V3-specific actions on the registry.
// Core actions (exec, sleep, assert_*, bench, k8s, iscsi client, fault) are
// NOT registered here — they are registered by actions.RegisterCore() and
// other tier-agnostic packs.
func RegisterPack(r *tr.Registry) {
	// A daemon leaf named in the runner's own environment (a shell under
	// another run, a stale export) is never trusted: only this run's start
	// check names one (cgroup.go).
	os.Unsetenv(cgroupDaemonEnv)
	// TierDevOps — daemon lifecycle (analogous to V2 start_weed_master)
	r.RegisterFunc("v3_start_blockmaster", tr.TierDevOps, v3StartBlockmaster)
	r.RegisterFunc("v3_start_blockvolume", tr.TierDevOps, v3StartBlockvolume)
	r.RegisterFunc("v3_start_blockcsi", tr.TierDevOps, v3StartBlockcsi)
	r.RegisterFunc("v3_apply_cluster_spec", tr.TierDevOps, v3ApplyClusterSpec)

	// TierBlock — V3-shaped status / wait / structural assertions
	r.RegisterFunc("v3_status", tr.TierBlock, v3Status)
	r.RegisterFunc("v3_wait_primary", tr.TierBlock, v3WaitPrimary)
	r.RegisterFunc("v3_assert_no_authority_leak", tr.TierBlock, v3AssertNoAuthorityLeak)

	// TierBlock — typed operations over a volume set (volset.go), each
	// through the operator surface, outcome ok / refused / unknown.
	r.RegisterFunc("v3_vs_spec", tr.TierDevOps, v3VsSpec)
	r.RegisterFunc("v3_vs_create", tr.TierBlock, v3VsCreate)
	r.RegisterFunc("v3_vs_attach", tr.TierBlock, v3VsAttach)
	r.RegisterFunc("v3_vs_write", tr.TierBlock, v3VsWrite)
	r.RegisterFunc("v3_vs_verify", tr.TierBlock, v3VsVerify)
	r.RegisterFunc("v3_vs_snapshot", tr.TierBlock, v3VsSnapshot)
	r.RegisterFunc("v3_vs_snapshot_delete", tr.TierBlock, v3VsSnapshotDelete)
	r.RegisterFunc("v3_vs_objects", tr.TierBlock, v3VsObjects)
	r.RegisterFunc("v3_vs_restart", tr.TierBlock, v3VsRestart)
	r.RegisterFunc("v3_vs_serving", tr.TierBlock, v3VsServing)
	r.RegisterFunc("v3_vs_move", tr.TierBlock, v3VsMove)
	r.RegisterFunc("v3_vs_host", tr.TierBlock, v3VsHost)
	r.RegisterFunc("v3_vs_stop", tr.TierBlock, v3VsStop)
	r.RegisterFunc("v3_vs_mount", tr.TierBlock, v3VsMount)
	r.RegisterFunc("v3_vs_umount", tr.TierBlock, v3VsUmount)
	r.RegisterFunc("v3_vs_guest", tr.TierBlock, v3VsGuest)
	r.RegisterFunc("v3_vs_storm", tr.TierBlock, v3VsStorm)
	r.RegisterFunc("v3_vs_sample", tr.TierBlock, v3VsSample)
	r.RegisterFunc("v3_vs_snapattach", tr.TierBlock, v3VsSnapattach)
	// Typed operations (ops.go): one operator operation on one volume, each
	// recording invoke and complete in the run's history; they decide nothing.
	r.RegisterFunc("v3_op_spec", tr.TierDevOps, v3OpSpec)
	r.RegisterFunc("v3_renew_volumes", tr.TierDevOps, v3RenewVolumes)
	r.RegisterFunc("v3_history_end", tr.TierBlock, v3HistoryEnd)
	// The M1 random run (gen.go, genrun.go): proposals through the same typed operations.
	r.RegisterFunc("v3_gen_run", tr.TierBlock, notOnSlotNodes("v3_gen_run", v3GenRun))
	r.RegisterFunc("v3_gen_replay", tr.TierBlock, notOnSlotNodes("v3_gen_replay", v3GenReplay)) // genreplay.go: re-execute a recorded run, compare outcomes
	// The tier-1 declared workload loop (looprun.go, product/loops.json): no model.
	r.RegisterFunc("v3_loop_run", tr.TierBlock, notOnSlotNodes("v3_loop_run", v3LoopRun))
	r.RegisterFunc("v3_loop_replay", tr.TierBlock, notOnSlotNodes("v3_loop_replay", v3LoopReplay))
	// One run's ports, work directory and NQN prefix (runplan.go), for concurrent runs.
	r.RegisterFunc("v3_run_plan", tr.TierDevOps, v3RunPlan)
	r.RegisterFunc("v3_op_kill_cut", tr.TierBlock, notOnSlotNodes("v3_op_kill_cut", v3OpKillCut))
	// The run's settings a checker reads (runheader.go): one run_header record.
	r.RegisterFunc("v3_run_header", tr.TierBlock, v3RunHeader)
	// FM's HEAD-write cause lists against the census of the product under test (census.go).
	r.RegisterFunc("v3_census_check", tr.TierDevOps, v3CensusCheck)
	// Named product tests, each run count times in its own process, read from
	// the toolchain's test2json events (gotest.go): one go_test record GT judges.
	r.RegisterFunc("v3_go_test", tr.TierDevOps, v3GoTest)
	// The always-run teardown of the groups v3_go_test steps recorded (gotest.go).
	r.RegisterFunc("v3_go_test_teardown", tr.TierDevOps, v3GoTestTeardown)
	// The soak's resource sampler (sample_resources.go): an observation only, beside the soak's other actions.
	r.RegisterFunc("v3_sample_resources", tr.TierBlock, v3SampleResources)
	// The run's cgroup v2 subtree for its guest commands (cgroup_actions.go): the typed start
	// check first, and the always-run end of the guest leaves first in the teardown.
	r.RegisterFunc("v3_cgroup_start", tr.TierDevOps, v3CgroupStart)
	r.RegisterFunc("v3_cgroup_end", tr.TierDevOps, v3CgroupEnd)
	r.RegisterFunc("v3_cgroup_daemons_end", tr.TierDevOps, v3CgroupDaemonsEnd)
	// The soak's capacity preflight (capacity.go): refuses a run whose capacities are below its declared budgets.
	r.RegisterFunc("v3_capacity_preflight", tr.TierDevOps, v3CapacityPreflight)
	// The overload judge's producers: the step window (loadstep.go), the probe
	// series (probeseries.go), and a long observer run beside the phases that
	// follow, stopped by name (background.go).
	r.RegisterFunc("v3_load_step", tr.TierBlock, v3LoadStep)
	r.RegisterFunc("v3_probe_series", tr.TierBlock, v3ProbeSeries)
	r.RegisterFunc("v3_background", tr.TierBlock, v3Background)
	// The L-8 load: stepped-rate snapshot create and delete churn through the
	// typed handlers, one load_summary at its end (churn.go).
	r.RegisterFunc("v3_snapshot_churn", tr.TierBlock, v3SnapshotChurn)
	// The L-7 capacity storm's write load (capacity_load.go).
	r.RegisterFunc("v3_capacity_load", tr.TierBlock, v3CapacityLoad)
	r.AddScenarioCheck(netCutNeedsCensus)
	r.AddScenarioCheck(cgroupRunPlacesEveryChild)
	r.AddScenarioCheck(cgroupRunUsesHostLockDirs)
	// A v3_op_session step pins its workspace at a full commit id and lists its steps space separated,
	// refused at load otherwise (session.go).
	r.AddScenarioCheck(sessionCommitCheck)
	r.SetRequiredParams("v3_run_header", runHeaderFields)
	for name, f := range map[string]tr.ActionHandlerFunc{
		"v3_op_create": driven("v3_op_create"), "v3_op_attach": driven("v3_op_attach"), "v3_op_write": probeSerial(driven("v3_op_write")), "v3_op_read": probeSerial(driven("v3_op_read")),
		"v3_op_snapshot": driven("v3_op_snapshot"), "v3_op_snapshot_delete": driven("v3_op_snapshot_delete"), "v3_op_restore": driven("v3_op_restore"),
		"v3_op_release": driven("v3_op_release"), "v3_op_retain": driven("v3_op_retain"), "v3_op_retain_policy": driven("v3_op_retain_policy"), "v3_op_stop": driven("v3_op_stop"), "v3_op_move": driven("v3_op_move"), "v3_op_move_same": driven("v3_op_move_same"), "v3_op_delete": driven("v3_op_delete"),
		"v3_op_observe": driven("v3_op_observe"), "v3_op_cut": driven("v3_op_cut"), "v3_op_verify": driven("v3_op_verify"), "v3_op_verify_orphans": driven("v3_op_verify_orphans"), "v3_op_flush": driven("v3_op_flush"), "v3_op_fill": driven("v3_op_fill"), "v3_op_maintenance": driven("v3_op_maintenance"), "v3_op_ready": driven("v3_op_ready"), "v3_op_chunk_usage": driven("v3_op_chunk_usage"), "v3_op_format_level": driven("v3_op_format_level"),
		// Process faults (faults.go): kill and restart by recorded identity, and the healthy observation.
		"v3_op_kill": driven("v3_op_kill"), "v3_op_restart": v3OpRestart, "v3_op_swap": v3OpSwap, "v3_op_stop_master": v3OpStopMaster, "v3_op_install": v3OpInstall, "v3_op_await": v3OpAwait, "v3_op_await_maintenance": v3OpAwaitMaintenance, "v3_op_restart_holder": driven("v3_op_restart_holder"), "v3_op_kill_term": driven("v3_op_kill_term"), "v3_op_healthy": v3OpHealthy, "v3_op_cut_look": v3OpCutLook, "v3_op_kill_starting": v3OpKillStarting, "v3_op_force_move": v3OpForceMove, "v3_op_host_return": v3OpHostReturn, "v3_op_identity_probe": v3OpIdentityProbe, "v3_op_guest_disconnect": v3OpGuestDisconnect,
		// The exit of a volume's current holder after a start: its code and the product's reason (holderexit.go).
		"v3_op_holder_exit":     v3OpHolderExit,
		"v3_op_holder_liveness": v3OpHolderLiveness,
		// The restarts of holders run as systemd units (units.go): read, never made.
		"v3_unit_restarts": v3UnitRestarts,
		"v3_judgeable":     v3Judgeable,
		// The format gate's operator commands (formatgate.go): finalize-format and retire-host.
		"v3_op_finalize_format": v3OpFinalizeFormat, "v3_op_retire_host": v3OpRetireHost,
		// A CPU profile of a volume's holder (cpuprofile.go): SIGUSR1 to its recorded identity.
		"v3_op_cpu_profile": v3OpCpuProfile,
		// A heap profile of a volume's holder (heapprofile.go): a GET of its lab route on the status listener.
		"v3_op_heap_profile": v3OpHeapProfile,
		// A second weed volume server through the run's ledger (weedadd.go): the capacity return of L-7.
		"v3_op_weed_volume_add": v3OpWeedVolumeAdd,
		// The store's version as its weed binary reports it (weedversion.go): the capacity cell's VERSION line.
		"v3_weed_version": v3WeedVersion,
		// Benchmark 1's scripted guest session with its checkpoint driver (session.go).
		"v3_op_session": v3OpSession,
		// Store faults (actions.json): a pause of the store process and its continue.
		"v3_op_fault_apply_store": driven("v3_op_fault_apply_store"), "v3_op_fault_restore_store": driven("v3_op_fault_restore_store"),
		// T8's network cut of host 0 and its uncut (actions.json, m0-own.sh cut and uncut).
		"v3_op_fault_apply_net": driven("v3_op_fault_apply_net"), "v3_op_fault_restore_net": driven("v3_op_fault_restore_net"),
	} {
		if stepNodeHolderReaders[name] {
			f = notOnSlotNodes(name, f)
		}
		r.RegisterFunc(name, tr.TierBlock, f)
	}
	// The holder's unit (unit.go) is read by these on every call: from the
	// one product checkout (product_src), or, in a run of two builds, from
	// the checkout of the build the unit would start (builds, build_srcs).
	// A run that sets neither is refused at load.
	for _, name := range []string{"v3_op_restart", "v3_op_swap", "v3_op_healthy"} {
		r.SetRequiredVars(name, unitVars)
	}
}
