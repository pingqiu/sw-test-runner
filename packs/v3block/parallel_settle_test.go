package v3block

import (
	"context"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The master restart at scale runs, in ONE parallel phase, guest writes on
// each live volume and the stop and restart of the master, whose unit
// supervision relaunches the holders that exited while it was down. The
// engine gives each step its own copy of the run's vars and fails the phase
// on a var two steps set to different values. A write records the lba it
// attempts in the volume's state (on_invoke_set volume.written) and a
// relaunch records the holder's new identity there: two different facts,
// each owned by one step, so they must settle without a conflict and both
// be there after the phase. Red control (the live run at 999 declared): one
// var per volume held both, and the phase failed with "conflicting parallel
// output v3op_vol_v1". The settle rule itself is unchanged: two steps that
// relaunch the same holder differently still conflict, and the same export
// from two steps still agrees.
func TestParallelWriteAndHolderRelaunchSettle(t *testing.T) {
	run := func(steps ...string) (*tr.ScenarioResult, *opVolume) {
		r := tr.NewRegistry()
		// A write: the declared device action's on_invoke_set (Set, then Save).
		r.RegisterFunc("write_lba", tr.TierBlock, func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			v, err := loadVolume(actx, "v1")
			if err != nil {
				return nil, err
			}
			s := &volumeSubject{actx: actx, v: v}
			if err := s.Set("written", act.Params["lba"]); err != nil {
				return nil, err
			}
			s.Save()
			return nil, nil
		})
		// A relaunch: the unit's (supervise: launchHolder, then saveVolume).
		r.RegisterFunc("relaunch", tr.TierBlock, func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			v, err := loadVolume(actx, "v1")
			if err != nil {
				return nil, err
			}
			v.PID, v.PIDStart = act.Params["pid"], "900"
			saveVolume(actx, v)
			return nil, nil
		})
		var acts []tr.Action
		for _, s := range steps {
			switch s {
			case "w7", "w8":
				acts = append(acts, tr.Action{Action: "write_lba", Params: map[string]string{"lba": s[1:]}})
			default:
				acts = append(acts, tr.Action{Action: "relaunch", Params: map[string]string{"pid": s}})
			}
		}
		sc := &tr.Scenario{Name: "settle", Phases: []tr.Phase{{Name: "restart", Parallel: true, Actions: acts}}}
		actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		vs := eqVolumes()
		vs[0].PID, vs[0].PIDStart = "4242", "100"
		vs[0].Written = map[string]bool{"0": true}
		for _, v := range vs {
			saveVolume(actx, v)
		}
		res := tr.NewEngine(r, nil).Run(context.Background(), sc, actx)
		v, err := loadVolume(actx, "v1")
		if err != nil {
			t.Fatal(err)
		}
		return res, v
	}
	res, v := run("w7", "5555")
	if res.Status != tr.StatusPass {
		t.Fatalf("a write and a relaunch in one parallel phase: %s %+v", res.Status, res.Phases)
	}
	if v.PID != "5555" || v.PIDStart != "900" || !v.Written["0"] || !v.Written["7"] || len(v.Written) != 2 {
		t.Fatalf("after the phase: pid %s start %s written %v", v.PID, v.PIDStart, v.Written)
	}
	// Two writes of different lbas on one volume do conflict (each step's
	// written set is its own whole value): the scenario never runs two
	// writes of one volume at once.
	if res, _ := run("w7", "w8"); res.Status != tr.StatusFail {
		t.Fatalf("two writes of one volume settled: %s", res.Status)
	}
	// The settle rule is unchanged: two different relaunches conflict.
	if res, _ := run("5555", "6666"); res.Status != tr.StatusFail {
		t.Fatalf("two different relaunches settled: %s", res.Status)
	}
	// And the same export from two steps agrees.
	if res, v := run("5555", "5555"); res.Status != tr.StatusPass || v.PID != "5555" {
		t.Fatalf("the same relaunch twice: %s %s", res.Status, v.PID)
	}
}
