package v3block

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// The block product's net_cut event: the cut and the uncut drive the same
// typed actions a scenario drives (v3_op_fault_apply_net and
// v3_op_fault_restore_net), the cut's bounds from the product's facts: the
// span bound is the documented guest connect's ctrl_loss_tmo (180 s)
// minus the heal's wait (checks.json recovery regrant 65 + start_wait 30),
// the barrier the regrant, the fail-safe above both (m0-own.sh cut).
func TestBlockNetCutDrivesTheCutActions(t *testing.T) {
	m := &blockModel{}
	span, ok := m.NetCutSpan()
	if !ok || span != 85 {
		t.Fatalf("span bound %d %v, want 85", span, ok)
	}
	cut := m.Fault(randomrun.FaultEvent{AfterOp: 3, Action: randomrun.FaultNetCut, Target: "host0", Variant: randomrun.NetCutHeal})
	if cut.Action != "v3_op_fault_apply_net" || cut.Params["max_cut_seconds"] != "85" || cut.Params["barrier_seconds"] != "65" || cut.Params["failsafe_seconds"] != "210" {
		t.Fatalf("cut %+v", cut)
	}
	if uncut := m.Fault(randomrun.FaultEvent{AfterOp: 5, Action: randomrun.FaultNetUncut, Target: "host0"}); uncut.Action != "v3_op_fault_restore_net" {
		t.Fatalf("uncut %+v", uncut)
	}
	r := tr.NewRegistry()
	actions.RegisterSystemActions(r)
	RegisterPack(r)
	if !r.Has(cut.Action) || !r.Has("v3_op_fault_restore_net") {
		t.Fatal("the cut actions are not registered")
	}
	// A kill is unchanged.
	if k := m.Fault(randomrun.FaultEvent{AfterOp: 1, Action: FaultKill, Process: "blockvolume:0"}); k.Action != "v3_op_kill" || k.Params["process"] != "blockvolume:0" {
		t.Fatalf("kill %+v", k)
	}
}

// A block run's config turns net cuts on (fault_net_cut, fault_net_cut_host);
// the generated schedule holds heal cuts of that host and keeps
// CheckFaultSchedule's rules beside the kills; the header records both.
func TestBlockScheduleWithNetCuts(t *testing.T) {
	get := map[string]string{"seed": "4", "ops": "80", "pool": "g1 g2 g3", "blocks": "8", "faults": "0.1",
		"fault_processes": "blockvolume:0 blockvolume:1", "fault_restart_within": "3", "fault_net_cut": "0.2", "fault_net_cut_host": "host0"}
	c, err := randomrun.ParseConfig("t", func(k string) string { return get[k] })
	if err != nil || c.NetCut != 0.2 || c.NetCutHost != "host0" {
		t.Fatalf("config %+v %v", c, err)
	}
	g, err := NewGenerator(GenConfig{Seed: 4, Ops: 80, Pool: pool(3), Blocks: 8, Faults: 0.1, FaultProcesses: []string{"blockvolume:0", "blockvolume:1"},
		RestartWithin: 3, NetCut: 0.2, NetCutHost: "host0", NetCutVolumes: []string{"g1"}})
	if err != nil {
		t.Fatal(err)
	}
	s := g.Schedule()
	if err := randomrun.CheckFaultSchedule(s.Events, 80, 3, ValidFaultProcess); err != nil {
		t.Fatal(err)
	}
	cuts := 0
	for _, e := range s.Events {
		if e.Action == randomrun.FaultNetCut {
			cuts++
		}
	}
	if cuts == 0 {
		t.Fatalf("no cut in %+v", s.Events)
	}
	h := g.Header()
	if h["fault_net_cut"] != 0.2 || h["fault_net_cut_host"] != "host0" {
		t.Fatalf("header %v", h)
	}
}

// runWithCuts drives a generator with net cuts the way the run does: each
// scheduled cut and uncut is told to the model (FaultRan) after its
// operation, and returns, per proposal, whether a cut was open at it.
func runWithCuts(t *testing.T, cfg GenConfig) ([]GenOp, []bool) {
	t.Helper()
	g, err := NewGenerator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	events := g.Schedule().Events
	var ops []GenOp
	var during []bool
	open, next := false, 0
	for {
		o, ok := g.Next()
		if !ok {
			break
		}
		ops, during = append(ops, o), append(during, open)
		g.Learn(o, answer(o))
		if o.Action == "v3_op_observe" {
			g.m.Observed(leaseRec(o.Volume, "expired"))
		}
		for next < len(events) && events[next].AfterOp <= o.No {
			e := events[next]
			switch e.Action {
			case randomrun.FaultNetCut:
				open = true
				g.m.FaultRan(e.Action, e.Target, tr.OutcomeOK)
			case randomrun.FaultNetUncut:
				open = false
				g.m.FaultRan(e.Action, e.Target, tr.OutcomeOK)
			}
			next++
		}
	}
	return ops, during
}

// While a cut is open the cut host's volumes (cut_volumes) are fenced to
// the generator: no read and no other non-write operation is proposed on
// them (a read past the fence has nothing to resolve it, and not_ok is
// never generated); writes are still proposed as fence probes; the other
// host's volumes are unaffected; reads of the cut volumes resume after.
func TestCutVolumesTakeOnlyWritesDuringACut(t *testing.T) {
	cutVol := map[string]bool{"g1": true}
	writes, otherReads, cutReadsAfter, cuts := 0, 0, 0, 0
	for seed := uint64(1); seed <= 25; seed++ {
		ops, during := runWithCuts(t, GenConfig{Seed: seed, Ops: 150, Pool: pool(4), Blocks: 8, Negative: 0.1,
			RestartWithin: 6, NetCut: 0.08, NetCutHost: "host0", NetCutVolumes: []string{"g1"}})
		for i, o := range ops {
			involves := cutVol[o.Volume] || cutVol[o.Params["target_volume"]]
			switch {
			case during[i] && involves && (o.Action != "v3_op_write" || o.Negative != ""):
				t.Fatalf("seed %d op %d: %s %v (forced %q) proposed on a cut volume during the cut", seed, o.No, o.Action, o.Params, o.Forced)
			case during[i] && involves:
				if o.Params["io_seconds"] != strconv.Itoa(cutProbeIOSeconds) {
					t.Fatalf("seed %d op %d: a fence probe without the short I/O bound: %v", seed, o.No, o.Params)
				}
				writes++
			case during[i] && o.Action == "v3_op_read":
				otherReads++
			case !during[i] && involves && o.Action == "v3_op_read" && i > 0 && slices.Contains(during[:i], true):
				cutReadsAfter++
			}
			if i > 0 && during[i] && !during[i-1] {
				cuts++
			}
		}
	}
	if cuts == 0 || writes == 0 || otherReads == 0 || cutReadsAfter == 0 {
		t.Fatalf("cuts %d, writes on cut volumes during cuts %d, reads of other volumes during cuts %d, reads of cut volumes after a cut %d",
			cuts, writes, otherReads, cutReadsAfter)
	}
	// Net cuts need the cut volumes, each in the pool.
	for _, vs := range [][]string{nil, {"g9"}} {
		if _, err := NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(2), Blocks: 8, NetCut: 0.1, NetCutHost: "host0", NetCutVolumes: vs}); err == nil {
			t.Errorf("net cuts with cut volumes %v accepted", vs)
		}
	}
}

// The model ends a cut only on a proven uncut: an uncut answered unknown
// or refused keeps the cut volumes fenced (only writes proposed).
func TestModelKeepsTheCutOnAnUnprovenUncut(t *testing.T) {
	for _, out := range []string{tr.OutcomeUnknown, tr.OutcomeRefused} {
		m := &blockModel{cutVols: map[string]bool{"g1": true}}
		m.FaultRan(randomrun.FaultNetCut, "host0", tr.OutcomeOK)
		m.FaultRan(randomrun.FaultNetUncut, "host0", out)
		if !m.cutOpen || !m.cutBlocks(op("v3_op_read", "g1", "lbas", "1")) {
			t.Errorf("an uncut answered %s ended the cut for the model", out)
		}
		m.FaultRan(randomrun.FaultNetUncut, "host0", tr.OutcomeOK)
		if m.cutOpen {
			t.Errorf("a proven uncut after %s did not end it", out)
		}
	}
}

// OpBound, from the description: a fence probe (one lba, io_seconds 10)
// is bounded at 40 s (the write's 150 s less the 110 s the I/O is
// shortened), so with the uncut's 10 s it fits a cut up to 35 s in; a
// write per lba adds up; a read's each list multiplies; a healthy point's
// wait adds to its deadline; an alias list or an unknown action states no
// bound.
func TestBlockOpBound(t *testing.T) {
	m := &blockModel{}
	for _, c := range []struct {
		o    GenOp
		want time.Duration
		ok   bool
	}{
		{op("v3_op_write", "g1", "lbas", "3", "round", "r", "io_seconds", "10"), 40 * time.Second, true},
		{op("v3_op_write", "g1", "lbas", "1 2 3", "round", "r"), 450 * time.Second, true},
		{op("v3_op_read", "g1", "lbas", "1 2"), 300 * time.Second, true},
		{GenOp{Action: "v3_op_fault_restore_net", Params: map[string]string{}}, 10 * time.Second, true},
		{GenOp{Action: "v3_op_healthy", Params: map[string]string{"wait_seconds": "95"}}, 155 * time.Second, true},
		{op("v3_op_read", "g1", "lbas", "written"), 0, false},
		{GenOp{Action: "v3_op_nothing", Params: map[string]string{}}, 0, false},
	} {
		if d, ok := m.OpBound(c.o); d != c.want || ok != c.ok {
			t.Errorf("%s %v: %v %v, want %v %v", c.o.Action, c.o.Params, d, ok, c.want, c.ok)
		}
	}
	if !m.NeverRefused("v3_op_write") || m.NeverRefused("v3_op_create") || m.MaxAttempts("v3_op_write") != 1 || m.MaxAttempts("v3_op_delete") < 2 {
		t.Fatalf("never refused: write %v create %v; attempts: write %d delete %d", m.NeverRefused("v3_op_write"), m.NeverRefused("v3_op_create"),
			m.MaxAttempts("v3_op_write"), m.MaxAttempts("v3_op_delete"))
	}
	span, _ := m.NetCutSpan()
	probe, _ := m.OpBound(op("v3_op_write", "g1", "lbas", "3", "round", "r", "io_seconds", strconv.Itoa(cutProbeIOSeconds)))
	reserve, _ := m.OpBound(m.Fault(randomrun.FaultEvent{Action: randomrun.FaultNetUncut, Target: "host0"}))
	// Past the fence (checks.json partition serve bound 20 s) a probe must
	// still fit.
	if room := time.Duration(span)*time.Second - probe - reserve; room <= 20*time.Second {
		t.Fatalf("a fence probe fits only %v into a cut: none past the 20 s fence", room)
	}
}

// The random run's fault path reaches the real registered actions: every
// operation the block driver returns for a fault event (a kill, a restart,
// a cut, an uncut, a store pause and its continue) and for its healthy
// point, look and observation has a handler in the run's own table
// (genHandlers), and executing a cut and an uncut through the run's real
// Runner (no fake handler) never answers "no handler".
func TestGenRunFaultPathHasEveryHandler(t *testing.T) {
	m := &blockModel{}
	ops := []GenOp{
		m.Fault(randomrun.FaultEvent{Action: FaultKill, Process: "blockvolume:0"}),
		m.Fault(randomrun.FaultEvent{Action: FaultRestart, Process: "blockvolume:0"}),
		m.Fault(randomrun.FaultEvent{Action: randomrun.FaultNetCut, Target: "host0", Variant: randomrun.NetCutHeal}),
		m.Fault(randomrun.FaultEvent{Action: randomrun.FaultNetUncut, Target: "host0"}),
		m.Healthy("95"), m.Look(), m.Observe("v1"),
	}
	for _, o := range ops {
		if genHandlers[o.Action] == nil {
			t.Errorf("the random run has no handler for %s", o.Action)
		}
	}
	r := genRunner("v3_gen_run", "host", m)
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	for _, o := range ops[2:4] {
		if _, err := r.Exec(t.Context(), actx, o); err != nil && strings.Contains(err.Error(), "no handler") {
			t.Errorf("%s through the real runner: %v", o.Action, err)
		}
	}
}
