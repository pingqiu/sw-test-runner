package v3block

// v3_gen_run: the M1 random run (M2 with param faults). The generic run loop
// (randomrun.Runner.Run) drives the generator over the block model; the SAME
// typed operation handlers as M0 execute and record, and the outcome is fed
// back. The history's shape (gen_header, fault_schedule, gen_step, the
// observations around negatives and refusals, fault events with healthy
// points and resolutions, gen_coverage) is documented in randomrun/run.go.
// Params: seed, ops, gen_seconds (a planned duration: no new operation
// after it, the run then ends "planned duration"; whichever of it and ops
// comes first ends the run), blocks, pool, spares, negative, weights,
// nightly_seed, and for faults: faults (a rate above 0), fault_processes,
// fault_restart_within, fault_healthy_wait (v3_op_healthy's wait_seconds),
// fault_master_outage (the rate of short master outages).
//
// spares (GenConfig.Spares): fresh names, taken in order whenever a name
// leaves the run for good; the cluster spec must list the pool, then the
// spares, in that order (a holder fault "blockvolume:<k>" names the k-th
// volume of the spec, and the model's order is the pool, then the spares
// taken), else the run is refused before any operation.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

var genHandlers = map[string]tr.ActionHandlerFunc{
	"v3_op_create": blockActions.Handler("v3_op_create"), "v3_op_attach": blockActions.Handler("v3_op_attach"), "v3_op_write": probeSerial(blockActions.Handler("v3_op_write")), "v3_op_read": probeSerial(blockActions.Handler("v3_op_read")),
	"v3_op_snapshot": blockActions.Handler("v3_op_snapshot"), "v3_op_snapshot_delete": blockOperationHandler("v3_op_snapshot_delete"), "v3_op_restore": blockActions.Handler("v3_op_restore"),
	"v3_op_stop": blockActions.Handler("v3_op_stop"), "v3_op_move": blockActions.Handler("v3_op_move"), "v3_op_delete": blockOperationHandler("v3_op_delete"), "v3_op_observe": blockActions.Handler("v3_op_observe"),
	"v3_op_kill": blockActions.Handler("v3_op_kill"), "v3_op_restart": v3OpRestart, "v3_op_healthy": v3OpHealthy,
	"v3_op_fault_apply_store": blockActions.Handler("v3_op_fault_apply_store"), "v3_op_fault_restore_store": blockActions.Handler("v3_op_fault_restore_store"),
	// T8's network cut and uncut (the net_cut event kind).
	"v3_op_fault_apply_net": blockActions.Handler("v3_op_fault_apply_net"), "v3_op_fault_restore_net": blockActions.Handler("v3_op_fault_restore_net"),
	"v3_op_flush":   blockActions.Handler("v3_op_flush"),
	"v3_op_release": blockActions.Handler("v3_op_release"),
	// The look inside a cut's fence hold (CutLook): an observation only.
	"v3_op_cut_look": v3OpCutLook,
}

// genNow and genSleep are the random run's clock (nil: the wall clock); a
// test replaces them.
var (
	genNow   func() time.Time
	genSleep func(ctx context.Context, d time.Duration) error
)

// The block Driver's rerun is the declaration's (product/actions.json,
// "retry"): the driver re-issues the action, the action never loops.
func (m *blockModel) RequestArg(action string) string { return blockActions.RequestArg(action) }

func (m *blockModel) Rerun(action string, params map[string]string, n int, since time.Duration, out map[string]string) (bool, time.Duration, string) {
	return blockActions.Rerun(action, params, n, since, out)
}

func (m *blockModel) Replay(action string, params, out map[string]string) (time.Duration, time.Duration) {
	return blockActions.Replay(action, params, out)
}

func (m *blockModel) Placeable(action string) bool { return blockActions.Placeable(action) }

func (m *blockModel) Place(action string, params map[string]string, before, after map[string]any) (string, string, bool) {
	return blockActions.Place(action, params, before, after)
}

var _ randomrun.Rerunner = (*blockModel)(nil)

var volumeBaselineUnchanged = func() []string {
	var checks struct {
		Baseline struct {
			Unchanged []string `json:"nonchanging_verbs"`
		} `json:"volume_baseline"`
	}
	if err := json.Unmarshal(checksJSON, &checks); err != nil {
		panic(fmt.Sprintf("v3block: invalid checks.json: %v", err))
	}
	if len(checks.Baseline.Unchanged) == 0 {
		panic("v3block: missing volume_baseline.nonchanging_verbs in checks.json")
	}
	return checks.Baseline.Unchanged
}()

func deleteBaselineProblem(h *tr.History, volume string) string {
	_, problem := deleteBaseline(h, volume)
	return problem
}

func deleteBaseline(h *tr.History, volume string) ([]string, string) {
	r, ok := h.BaselineObservation(volume, "observe", volumeBaselineUnchanged)
	if !ok {
		return nil, "no current observation of the volume"
	}
	if problem := r.Result["snapshots_error"]; problem != nil {
		return nil, fmt.Sprint("snapshot listing is unreadable: ", problem)
	}
	switch names := r.Result["snapshots"].(type) {
	case []string:
		return names, ""
	case []any:
		if list, ok := sessionNames(names); ok {
			return list, ""
		}
	}
	return nil, "observation has no readable snapshot listing"
}

func blockOperationHandler(name string) tr.ActionHandlerFunc {
	handle := blockActions.Handler(name)
	if name != "v3_op_delete" && name != "v3_op_snapshot_delete" {
		return handle
	}
	observe := blockActions.Handler("v3_op_observe")
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		volume := opParam(act, actx, "volume")
		if h := actx.History; h != nil && volume != "" && deleteBaselineProblem(h, volume) != "" {
			observation := tr.Action{Action: "v3_op_observe", Node: act.Node, Params: map[string]string{"volume": volume}}
			out, err := observe(ctx, actx, observation)
			var why string
			switch {
			case err != nil:
				why = err.Error()
			case out["value"] != "observed":
				why = fmt.Sprintf("observation answered %q", out["value"])
			default:
				why = deleteBaselineProblem(h, volume)
			}
			if why != "" {
				err := h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "delete_preflight", Volume: volume,
					Result: map[string]any{"action": name, "name": opParam(act, actx, "name"), "outcome": "not_sent", "reason": why}})
				return map[string]string{"value": tr.OutcomeUnknown, "outcome": "not_sent", "reason": why}, err
			}
		}
		return handle(ctx, actx, act)
	}
}

// driven is the handler a SCRIPTED step runs (register.go): an action with a
// declared rerun is re-issued by the same driver function as a random run
// (randomrun.Attempts), its subject observed after each refused attempt
// that is re-issued; any other action is its declared handler. The set is
// the declarations', not a list. The random run's handlers (genHandlers) are
// the bare ones: its Runner re-issues.
func driven(name string) tr.ActionHandlerFunc {
	return onSlotNode(name, drivenHere(name))
}

// onSlotNode runs h on the scenario node of the host the action addresses,
// when v3_op_spec put the volume's hosts on nodes (vsHost.Node): an attach
// on the host its host param names, a holder process (blockvolume:<i>) on
// its volume's current host, any other action on a volume on the volume's
// current host. Without slot nodes the action runs where its step says.
func onSlotNode(name string, h tr.ActionHandlerFunc) tr.ActionHandlerFunc {
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		if n := slotNode(actx, act, name); n != "" {
			act.Node = n
		}
		return h(ctx, actx, act)
	}
}

// stepNodeHolderReaders are the Go-side actions that read a holder (its
// pid, its status listener, its guest controllers) on the step's node, not
// routed to a slot node: with slot_nodes they refuse (notOnSlotNodes)
// rather than read another host.
var stepNodeHolderReaders = map[string]bool{
	"v3_op_heap_profile": true, "v3_op_cpu_profile": true, "v3_op_kill_starting": true,
	"v3_op_holder_liveness": true, "v3_op_identity_probe": true, "v3_op_guest_disconnect": true,
}

// notOnSlotNodes refuses h when v3_op_spec put a volume's hosts on slot
// nodes: h (a Go-side holder reader, or a random or loop run, whose
// handlers are not routed) would run on the step's node.
func notOnSlotNodes(name string, h tr.ActionHandlerFunc) tr.ActionHandlerFunc {
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		if n := slotNodesOf(actx); n != "" {
			return nil, fmt.Errorf("%s does not run with slot_nodes (it reads holders on the step's node; %s)", name, n)
		}
		return h(ctx, actx, act)
	}
}

// slotNodesOf names a volume host that is on a slot node, "" when none is.
func slotNodesOf(actx *tr.ActionContext) string {
	for _, n := range strings.Fields(actx.Vars[specOrderVar]) {
		v, err := loadVolume(actx, n)
		if err != nil {
			continue
		}
		for _, h := range v.Hosts {
			if h.Node != "" {
				return fmt.Sprintf("volume %s host %s is on node %s", v.Name, h.Server, h.Node)
			}
		}
	}
	return ""
}

// slotNode is the node of the host action name addresses, "" when that
// host has none (or the action addresses no volume's host).
func slotNode(actx *tr.ActionContext, act tr.Action, name string) string {
	// A param is read as the action itself reads it: a declared action's
	// by its declaration only (the run's var only for a vars param; a key
	// it does not declare is no param of it), any other action's by
	// opParam, as its Go handler reads it.
	declares := blockActions.Declares(name)
	param := func(k string) string {
		if declares {
			v, _ := blockActions.ParamValue(actx, act, name, k)
			return v
		}
		return opParam(act, actx, k)
	}
	var v *opVolume
	if vol := param("volume"); vol != "" {
		v, _ = loadVolume(actx, vol)
	} else if rest, ok := strings.CutPrefix(param("process"), "blockvolume:"); ok {
		names := strings.Fields(actx.Vars[specOrderVar])
		if i, err := strconv.Atoi(rest); err == nil && digits.MatchString(rest) && i < len(names) {
			v, _ = loadVolume(actx, names[i])
		}
	}
	if v == nil {
		return ""
	}
	i := v.Cur
	if name == "v3_op_attach" {
		if hp := param("host"); hp != "" {
			n, err := strconv.Atoi(hp)
			if err != nil {
				return ""
			}
			i = n
		}
	}
	if i < 0 || i >= len(v.Hosts) {
		return ""
	}
	return v.Hosts[i].Node
}

// drivenHere is driven on the step's own node.
func drivenHere(name string) tr.ActionHandlerFunc {
	h := blockOperationHandler(name)
	if blockActions.RequestArg(name) == "" {
		return h
	}
	m := &blockModel{}
	observe := blockActions.Handler("v3_op_observe")
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		act.Action = name
		o := GenOp{Action: name, Volume: opParam(act, actx, "volume"), Params: act.Params}
		out, _, err := randomrun.Attempts(ctx, actx, h, act, m, o.Volume, func() (map[string]any, error) {
			for _, s := range m.ObserveSubjects(o) {
				obs := m.Observe(s)
				if _, err := observe(ctx, actx, tr.Action{Action: obs.Action, Node: act.Node, Params: obs.Params}); err != nil {
					return nil, err
				}
			}
			return randomrun.LastObservation(actx.History, o.Volume)
		})
		return out, err
	}
}

// genRunner executes through the block handlers (read when called, so a
// test's installed handlers count).
func genRunner(name, node string, m *blockModel) randomrun.Runner {
	return randomrun.Runner{Name: name, Node: node, Driver: m, Handlers: genHandlers, Header: guestHeader, Now: genNow, Sleep: genSleep}
}

// genExec runs one proposal through its handler (a write one lba per call);
// the worst outcome is returned.
func genExec(ctx context.Context, actx *tr.ActionContext, node string, o GenOp) (string, error) {
	return genRunner("v3_gen_run", node, &blockModel{}).Exec(ctx, actx, o)
}

// genConfig reads the run's parameters: the generic ones and blocks.
func genConfig(act tr.Action, actx *tr.ActionContext) (GenConfig, error) {
	c, err := randomrun.ParseConfig("v3_gen_run", func(k string) string { return opParam(act, actx, k) })
	cfg := GenConfig{Seed: c.Seed, Ops: c.Ops, Pool: c.Pool, Negative: c.Negative, Weights: c.Weights, PlanSeconds: c.PlanSeconds,
		Faults: c.Faults, FaultProcesses: c.FaultProcesses, RestartWithin: c.RestartWithin, MasterOutage: c.MasterOutage,
		NetCut: c.NetCut, NetCutHost: c.NetCutHost,
		InOp: c.InOp, StoreBound: c.StoreBound}
	if err != nil {
		return cfg, err
	}
	if cfg.Blocks, err = strconv.Atoi(opParam(act, actx, "blocks")); err != nil {
		return cfg, fmt.Errorf("v3_gen_run: blocks: %w", err)
	}
	// The cut host's volumes: the run plan's cut_volumes (the topology's).
	cfg.NetCutVolumes = strings.Fields(opParam(act, actx, "cut_volumes"))
	cfg.Spares = strings.Fields(opParam(act, actx, "spares"))
	if v := strings.TrimSpace(opParam(act, actx, "store_floor_disk_gib")); v != "" {
		f, perr := strconv.ParseFloat(v, 64)
		if perr != nil || f < 0 || math.IsNaN(f) || math.IsInf(f, 0) {
			return cfg, fmt.Errorf("v3_gen_run: store_floor_disk_gib %q is not a finite number of 0 or more", v)
		}
		cfg.StoreFloorDiskGiB = f
	}
	// The run's store: its samples, and only its, stop the run.
	cfg.StoreMaster = strings.TrimSpace(opParam(act, actx, "weed_master"))
	cfg.StoreDir = strings.TrimSpace(opParam(act, actx, "store_dir"))
	// The lease-lapse margin (leaseSettle): the scenario's skew, as the
	// master was started with it.
	if v := strings.TrimSpace(opParam(act, actx, "workspace_max_clock_skew")); v != "" && !strings.Contains(v, "{{") {
		d, perr := time.ParseDuration(v)
		if perr != nil || d < 0 {
			return cfg, fmt.Errorf("v3_gen_run: workspace_max_clock_skew %q is not a duration of 0 or more", v)
		}
		cfg.WorkspaceMaxClockSkew = d
	}
	if v := strings.TrimSpace(opParam(act, actx, "store_unread_stop")); v != "" {
		k, perr := strconv.Atoi(v)
		if perr != nil || k < 0 {
			return cfg, fmt.Errorf("v3_gen_run: store_unread_stop %q", v)
		}
		cfg.StoreUnreadStop = k
	}
	return cfg, nil
}

// specOrderHolds: the cluster spec (when this run wrote one) lists the
// pool, then the spares, in that order, before any other volume.
func specOrderHolds(actx *tr.ActionContext, cfg GenConfig) error {
	order := strings.Fields(actx.Vars[specOrderVar])
	if len(order) == 0 {
		return nil
	}
	want := append(slices.Clone(cfg.Pool), cfg.Spares...)
	if len(order) < len(want) || !slices.Equal(order[:len(want)], want) {
		return fmt.Errorf("v3_gen_run: the cluster spec's volumes must begin with the pool, then the spares, in order (a holder fault names a volume by its place in the spec): spec %d volumes, pool %d, spares %d",
			len(order), len(cfg.Pool), len(cfg.Spares))
	}
	return nil
}

func v3GenRun(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, fmt.Errorf("v3_gen_run: no history (typed operations run only with a run bundle)")
	}
	cfg, err := genConfig(act, actx)
	if err != nil {
		return nil, err
	}
	if err := specOrderHolds(actx, cfg); err != nil {
		return nil, err
	}
	if cfg.NetCut != 0 {
		// A net cut needs the T8 topology: host 0 placed in its namespace by
		// v3_op_spec, and the cut host's volumes.
		if actx.Vars[cutSpecVar] == "" {
			return nil, fmt.Errorf("v3_gen_run: fault_net_cut without the T8 topology (v3_op_spec placed no host in a namespace)")
		}
		if cfg.NetCutHost != "host0" {
			return nil, fmt.Errorf("v3_gen_run: fault_net_cut_host %q: the topology's cut host is host0", cfg.NetCutHost)
		}
	}
	g, err := NewGenerator(cfg)
	if err != nil {
		return nil, err
	}
	g.m.answerCode = func(opno int, verb, volume string) string { return lastAnswerCode(actx.History, opno, verb, volume) }
	r := genRunner("v3_gen_run", act.Node, g.m)
	if g.Faulty() {
		// A fault run plays the holder's unit (faults.go supervise) with the
		// policy read from the product's unit file; the header says so.
		pol, err := unitForRun(ctx, actx, act)
		if err != nil {
			return nil, fmt.Errorf("v3_gen_run: %w", err)
		}
		r.Header = withUnit(r.Header, pol)
	}
	return r.Run(ctx, actx, g.Generator, func(k string) string { return opParam(act, actx, k) })
}

// guestHeader names a declared guest connect variant in the run's header,
// "guest connect variant: <values>": its results never stand in for the
// plain connect's. The plain connect (the product's, the only release
// evidence) adds nothing, so a plain run's header is unchanged; every
// attach records the connect in effect either way.
func guestHeader(get func(string) string) (map[string]any, error) {
	c, err := selectConnect(get(guest.Connect.SelectVar))
	if err != nil || c.Evidence {
		return nil, err
	}
	return map[string]any{"guest_connect": c.Label}, nil
}

// In-operation faults (randomrun inop.go).

// HolderOf: the holder serving o's volume now ("blockvolume:<i>", i the
// volume's place in the model's order, the pool then the spares taken, as
// KillTarget names holders), none when it is
// not serving, fenced or killed.
func (m *blockModel) HolderOf(o GenOp) (string, bool) {
	for k, n := range m.order {
		if n != o.Volume {
			continue
		}
		v := m.vols[n]
		// RG's late window (gen_late.go): a kill during an operation only on
		// POOL's.
		if v.state != stServing || v.fenced || v.killed || !m.tailScope(n) {
			return "", false
		}
		return "blockvolume:" + strconv.Itoa(k), true
	}
	return "", false
}

// StorePause: the declared fault actions v3_op_fault_apply_store (a
// fault_apply: the store process paused, with its bounded detached continue)
// and v3_op_fault_restore_store (its fault_restore).
func (m *blockModel) StorePause(e randomrun.FaultEvent, boundSeconds int) (GenOp, GenOp) {
	return GenOp{Action: "v3_op_fault_apply_store", Params: map[string]string{"store": e.Process, "bound_seconds": strconv.Itoa(boundSeconds)}},
		GenOp{Action: "v3_op_fault_restore_store", Params: map[string]string{"store": e.Process}}
}

// AfterStorePause: the requests that follow a store pause around a snapshot
// of a serving volume, which must succeed: a later snapshot (a new name,
// while the volume has room for one) and a detach (the dirty lbas read back
// first, as before any stop). No detach of a side of a pending restore
// pair: it would end the pair's C3 directions (pairs.go); the snapshot is
// its follow-up then.
func (m *blockModel) AfterStorePause(o GenOp) []GenOp {
	v := m.vols[o.Volume]
	if v == nil || v.awaitObs { // a kept busy delete's volume: observed first (observeAfterBusy)
		return nil
	}
	if !m.tailScope(o.Volume) { // RG's late window (gen_late.go): POOL's only
		m.late.faultHeld++
		return nil
	}
	var out []GenOp
	if len(v.snaps) < MaxSnapshots-1 {
		out = append(out, op("v3_op_snapshot", o.Volume, "name", fmt.Sprintf("%s-after%d", o.Volume, o.No)))
	}
	if !m.held(v) || oldPairs {
		out = append(out, m.readsOf(v, sortedLBAs(v.dirty), "readback")...)
		out = append(out, op("v3_op_stop", o.Volume))
	} else {
		m.hold.faults++ // the store pause's detach, deflected
	}
	for i := range out {
		out[i] = withRow(out[i], "fault.after_store_pause")
	}
	return out
}

var (
	_ randomrun.HolderNamer   = (*blockModel)(nil)
	_ randomrun.StoreFaulter  = (*blockModel)(nil)
	_ randomrun.StoreFollower = (*blockModel)(nil)
)

// TargetOp: an operation of action on the first serving volume that allows
// it now (a write of lba 0, a snapshot while there is room), for an armed
// in-operation fault.
func (m *blockModel) TargetOp(action string) (GenOp, bool) {
	for _, n := range m.order {
		v := m.vols[n]
		if v.state != stServing || v.fenced || v.killed || v.awaitObs {
			continue
		}
		if !m.tailScope(n) { // RG's late window (gen_late.go): POOL's only
			continue
		}
		if m.held(v) {
			m.hold.targets++ // an in-operation fault's target, deflected
			continue
		}
		switch action {
		case "v3_op_write":
			return withRow(op("v3_op_write", n, "lbas", "0", "round", fmt.Sprintf("f%d", m.drawn)), "fault.inop_write"), true
		case "v3_op_snapshot":
			if len(v.snaps) < MaxSnapshots-1 {
				return withRow(op("v3_op_snapshot", n, "name", fmt.Sprintf("%s-s%d", n, v.snapSeq+1)), "fault.inop_write"), true
			}
		}
	}
	return GenOp{}, false
}

var _ randomrun.Targeter = (*blockModel)(nil)

// lastAnswerCode is the typed code (result.code, the declared decode's
// error-body code) of operation opno's own answer in h: the completion
// (Of) of the one invoke of verb on volume after the run's gen_step record
// of opno (the latest such record: a later run's numbers start again), so a
// concurrent operation of the same verb on the same volume is never read
// for it; "" when there is none, when it carries no code, or when the
// op's window holds more than one such invoke (which one is the op's is
// not in the record; the snapshot delete declares no rerun, so a correct
// run has one). Each call reads the whole history once, and the model
// makes one call per pending-intent snapshot delete answered unknown
// (busyAnswer).
func lastAnswerCode(h *tr.History, opno int, verb, volume string) string {
	if h == nil {
		return ""
	}
	f, err := os.Open(h.Path())
	if err != nil {
		return ""
	}
	defer f.Close()
	code, in, inv, invokes := "", false, uint64(0), 0
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 1<<20), 64<<20)
	for s.Scan() {
		var r tr.HistoryRecord
		if json.Unmarshal(s.Bytes(), &r) != nil {
			continue
		}
		switch {
		case r.Kind == tr.HistoryObserve && r.Client == "gen" && r.Verb == "gen_step":
			no, ok := r.Result["opno"].(float64)
			in = ok && int(no) == opno
			if in {
				code, inv, invokes = "", 0, 0
			}
		case r.Kind == tr.HistoryInvoke && in && r.Verb == verb && r.Volume == volume:
			inv = r.Seq
			invokes++
		case r.Kind == tr.HistoryComplete && inv != 0 && r.Of == inv:
			code, _ = r.Result["code"].(string)
		}
	}
	if invokes != 1 {
		// More than one invoke of the verb on the volume in the op's own
		// window: which one is the op's is not in the record, so no code.
		return ""
	}
	return code
}
