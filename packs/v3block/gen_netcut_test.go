package v3block

import (
	"testing"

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
		RestartWithin: 3, NetCut: 0.2, NetCutHost: "host0"})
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
