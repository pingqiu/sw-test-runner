package v3block

// Review round 3 of the soak's capacity budgets: witnesses that each run
// boundary learns and keeps the store-capacity cause. Each witness pins
// where the sample arrives (a named callback, entered or the test fails),
// asserts the single gen_stop (its reason and the operation it follows),
// and counts what is dispatched after the sample by identity: only the
// event already underway may finish, no later fault starts, no later
// operation is proposed.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// dispatch is one fault or operation dispatched, by identity: a fault
// event's record (its verb, after_op and scheduled process), a fault
// action's invoke (its op and process), or a proposal (gen_step: its
// number and action).
type dispatch struct{ kind, id string }

// dispatchedAfterSample lists, in order, what the run dispatched after the
// first store sample: proposals, fault actions and fault-event records.
func dispatchedAfterSample(recs []tr.HistoryRecord) []dispatch {
	var out []dispatch
	seen := false
	for _, r := range recs {
		if r.Verb == "resource_sample" {
			seen = true
			continue
		}
		if !seen {
			continue
		}
		switch {
		case r.Verb == "gen_step":
			out = append(out, dispatch{"step", fmt.Sprint(r.Result["opno"], " ", r.Result["action"], " ", r.Result["forced"])})
		case r.Verb == "fault_kill" || r.Verb == "master_outage" || r.Verb == "fault_during" || r.Verb == "store_pause":
			out = append(out, dispatch{"event", fmt.Sprint(r.Verb, " after ", r.Result["after_op"], " ", r.Result["scheduled"], r.Result["process"])})
		case r.Kind == tr.HistoryInvoke && (strings.HasPrefix(r.Op, "Process.") || strings.HasPrefix(r.Op, "Env.")):
			out = append(out, dispatch{"fault action", fmt.Sprint(r.Op, " ", r.Args["process"])})
		}
	}
	return out
}

// gen_stops are the run's gen_stop records.
func genStops(recs []tr.HistoryRecord) []tr.HistoryRecord {
	var out []tr.HistoryRecord
	for _, r := range recs {
		if r.Verb == "gen_stop" {
			out = append(out, r)
		}
	}
	return out
}

// lastOpBeforeSample is the number of the last proposal before the first
// store sample.
func lastOpBeforeSample(recs []tr.HistoryRecord) float64 {
	last := -1.0
	for _, r := range recs {
		if r.Verb == "resource_sample" {
			break
		}
		if r.Verb == "gen_step" {
			last, _ = r.Result["opno"].(float64)
		}
	}
	return last
}

// assertCapacityCause: the run ended "store capacity", one gen_stop with
// that reason after the operation the sample came in, and nothing
// dispatched after the sample but what allowed admits.
func assertCapacityCause(t *testing.T, recs []tr.HistoryRecord, allowed func(dispatch) bool) {
	t.Helper()
	if cov := lastCoverage(t, recs).Result; cov["ended"] != "store capacity" {
		t.Fatalf("ended %v, want store capacity", cov["ended"])
	}
	stops := genStops(recs)
	if len(stops) != 1 || stops[0].Result["why"] != "store capacity" || stops[0].Result["after_op"] != lastOpBeforeSample(recs) {
		var got []any
		for _, s := range stops {
			got = append(got, s.Result)
		}
		t.Fatalf("gen_stop records %v; want one, store capacity, after operation %v", got, lastOpBeforeSample(recs))
	}
	for _, d := range dispatchedAfterSample(recs) {
		if allowed == nil || !allowed(d) {
			t.Fatalf("dispatched after the reason was learnt: %s %s (all: %v)", d.kind, d.id, dispatchedAfterSample(recs))
		}
	}
}

// boundaryRun runs a fault run whose healthy check at the chosen boundary
// brings a full store sample: arm(recs-so-far, handler) says, for each
// healthy call, whether the boundary has come (the test's own witness of
// the callback); there the sample is written and the healthy point answers
// as healthyOK says (false: this one and every later one), or the call
// fails with an execution error (callErr). It answers the records, the
// run's error, and whether the boundary was reached.
func boundaryRun(t *testing.T, act tr.Action, f *faultFake, arm func(name string, a *tr.ActionContext, x tr.Action) bool, healthyOK bool, callErr bool) ([]tr.HistoryRecord, error, bool) {
	t.Helper()
	f.install(t)
	actx, p := genRunCtx(t)
	act.Params["weed_master"], act.Params["store_dir"] = testStoreMaster, testStoreDir
	reached, armed := false, false
	for _, name := range []string{"v3_op_fault_restore_store", "v3_op_restart", "v3_op_kill"} {
		name, inner := name, genHandlers[name]
		genHandlers[name] = func(ctx context.Context, a *tr.ActionContext, x tr.Action) (map[string]string, error) {
			if !reached && arm(name, a, x) {
				armed = true
			}
			return inner(ctx, a, x)
		}
	}
	inner := genHandlers["v3_op_healthy"]
	genHandlers["v3_op_healthy"] = func(ctx context.Context, a *tr.ActionContext, x tr.Action) (map[string]string, error) {
		if armed && !reached && x.Params["look"] != "single" {
			reached, armed = true, false
			writeSample(a.History, fullStore())
			if callErr {
				return nil, errors.New("the healthy check could not run")
			}
			if !healthyOK {
				f.unhealthy, f.healthyCall = 1<<30, 0
			}
		}
		return inner(ctx, a, x)
	}
	_, err := v3GenRun(context.Background(), actx, act)
	_ = actx.History.Close()
	return records(t, p), err, reached
}

// The afterStep boundary (a store pause's healthy point, run after the
// paused operation was learnt) and the afterOp boundary (a scheduled
// restart's healthy point): the sample arrives in that callback, the
// healthy point then false. The cause is "store capacity", recorded once
// after the operation the callback followed, nothing dispatched after.
// Twins: the callback fails with an execution error (surfaced, not
// swallowed by the cause). A witness not reached fails.
func TestCapacityCauseAtTheFaultBoundaries(t *testing.T) {
	storePause := func() (tr.Action, *faultFake, func(string, *tr.ActionContext, tr.Action) bool) {
		return inOpAct("1"), &faultFake{opDelay: fakeOpDelay}, func(name string, _ *tr.ActionContext, _ tr.Action) bool { return name == "v3_op_fault_restore_store" }
	}
	restart := func() (tr.Action, *faultFake, func(string, *tr.ActionContext, tr.Action) bool) {
		return faultAct("300", "0.3"), &faultFake{}, func(name string, _ *tr.ActionContext, _ tr.Action) bool { return name == "v3_op_restart" }
	}
	for _, c := range []struct {
		name  string
		setup func() (tr.Action, *faultFake, func(string, *tr.ActionContext, tr.Action) bool)
	}{{"afterStep: a store pause's healthy point", storePause}, {"afterOp: a restart's healthy point", restart}} {
		t.Run(c.name, func(t *testing.T) {
			act, f, arm := c.setup()
			recs, err, reached := boundaryRun(t, act, f, arm, false, false)
			if !reached {
				t.Fatal("the boundary's healthy check was never reached")
			}
			if err != nil {
				t.Fatal(err)
			}
			assertCapacityCause(t, recs, nil)
		})
		t.Run(c.name+", the callback fails", func(t *testing.T) {
			act, f, arm := c.setup()
			_, err, reached := boundaryRun(t, act, f, arm, false, true)
			if !reached {
				t.Fatal("the boundary's healthy check was never reached")
			}
			if err == nil || !strings.Contains(err.Error(), "the healthy check could not run") {
				t.Fatalf("err %v: the callback's execution error must surface", err)
			}
		})
	}
}

// Two events at one boundary: the run's first scheduled restart, and a
// master outage placed after it at the same operation (ScheduleHook). The
// sample arrives in the restart's healthy point (healthy): the restart, the
// event underway, finishes; the outage, the next event at that boundary,
// does not start. Twin without the sample: the outage runs there.
func TestCapacityCauseStopsTheNextEventAtOneBoundary(t *testing.T) {
	var outageAt int
	randomrun.ScheduleHook = func(s randomrun.FaultSchedule) randomrun.FaultSchedule {
		var ev []randomrun.FaultEvent
		placed := false
		for _, e := range s.Events {
			ev = append(ev, e)
			// A restart late enough that its kill found a holder (an early
			// kill finds none and is skipped, and its restart with it).
			if !placed && e.Action == randomrun.FaultRestart && e.AfterOp >= 15 {
				placed, outageAt = true, e.AfterOp
				ev = append(ev, randomrun.FaultEvent{AfterOp: e.AfterOp, Action: randomrun.FaultMasterOutage, Process: "blockmaster"})
			}
		}
		s.Events = ev
		return s
	}
	defer func() { randomrun.ScheduleHook = nil }()
	for _, withSample := range []bool{false, true} {
		f := &faultFake{}
		act := outageAct("300")
		act.Params["faults"] = "0.3"
		act.Params["fault_processes"] = "blockvolume:0 blockvolume:1"
		// The restart after operation outageAt: the event underway at the
		// boundary the outage shares.
		arm := func(name string, a *tr.ActionContext, x tr.Action) bool {
			st := lastStep(t, a.History.Path())
			return withSample && name == "v3_op_restart" && strings.HasPrefix(x.Params["process"], "blockvolume:") && st != nil && st["opno"] == float64(outageAt)
		}
		recs, err, reached := boundaryRun(t, act, f, arm, true, false)
		if err != nil {
			t.Fatal(err)
		}
		// The outage placed after operation outageAt, after the sample (or
		// anywhere, without one).
		outage, sampled := false, !withSample
		for _, r := range recs {
			sampled = sampled || r.Verb == "resource_sample"
			outage = outage || (sampled && r.Verb == "master_outage" && r.Result["after_op"] == float64(outageAt))
		}
		if !withSample {
			if !outage {
				t.Fatalf("without the sample the outage placed after operation %d did not run", outageAt)
			}
			continue
		}
		if !reached {
			t.Fatal("the restart's healthy check was never reached")
		}
		if outage {
			t.Fatalf("the outage placed after operation %d ran after the reason was learnt", outageAt)
		}
		assertCapacityCause(t, recs, nil)
	}
}

// The end of a fault run: the sample arrives at its entry (FinishHook),
// in its restart of what is down (the restart variant: a pool too small
// for the run ends it "pool exhausted" while a process is down) or in its
// last healthy point (the healthy variant: the run ends on its count).
// The cause is "store capacity", recorded once; the required restart still
// runs; no coverage-tail operation follows; the read-only sweep runs.
func TestCapacityCauseAtTheFaultRunsEnd(t *testing.T) {
	for _, c := range []struct {
		name, handler string
		act           func() tr.Action
	}{
		{"its restart", "v3_op_restart", func() tr.Action {
			a := faultAct("300", "0.5")
			a.Params["pool"] = strings.Join(pool(8), " ")
			return a
		}},
		{"its last healthy point", "v3_op_healthy", func() tr.Action { return faultAct("40", "0.3") }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := &faultFake{}
			f.install(t)
			actx, p := genRunCtx(t)
			act := c.act()
			act.Params["weed_master"], act.Params["store_dir"] = testStoreMaster, testStoreDir
			atFinish, first, written := false, "", false
			randomrun.FinishHook = func() { atFinish = true }
			defer func() { randomrun.FinishHook = nil }()
			for _, name := range []string{"v3_op_restart", "v3_op_healthy"} {
				name, inner := name, genHandlers[name]
				genHandlers[name] = func(ctx context.Context, a *tr.ActionContext, x tr.Action) (map[string]string, error) {
					if atFinish && first == "" && x.Params["look"] != "single" {
						first = name
						if name == c.handler {
							written = true
							writeSample(a.History, fullStore())
						}
					}
					return inner(ctx, a, x)
				}
			}
			if _, err := v3GenRun(context.Background(), actx, act); err != nil {
				t.Fatal(err)
			}
			_ = actx.History.Close()
			if !written {
				t.Fatalf("the run's end began with %q, not %s: the variant was not reached", first, c.handler)
			}
			recs := records(t, p)
			// The restart of what is down is the end's required cleanup.
			assertCapacityCause(t, recs, func(d dispatch) bool { return d.kind == "fault action" && strings.HasPrefix(d.id, "Process.restart") })
			sweep := false
			for _, r := range recs {
				sweep = sweep || r.Verb == "gen_sweep"
			}
			if !sweep {
				t.Fatal("no sweep after the reason was learnt")
			}
		})
	}
}

// The tail: without the sample the run proposes at least two coverage-tail
// operations (the second, the sentinel, is really proposed); with the
// sample arriving in the first, the sentinel is not proposed, the cause is
// recorded once after the first, and the read-only sweep still runs.
func TestCapacityCauseStopsTheTail(t *testing.T) {
	tails := func(recs []tr.HistoryRecord) []string {
		var out []string
		for _, r := range recs {
			if r.Verb == "gen_step" && r.Result["forced"] == "tail" {
				out = append(out, fmt.Sprint(r.Result["opno"], " ", r.Result["action"]))
			}
		}
		return out
	}
	run := func(withSample bool) []tr.HistoryRecord {
		f := &fakeProduct{}
		f.install(t)
		actx, p := genRunCtx(t)
		act := genAct("300")
		act.Params["weed_master"], act.Params["store_dir"] = testStoreMaster, testStoreDir
		written := false
		for name, inner := range genHandlers {
			name, inner := name, inner
			genHandlers[name] = func(ctx context.Context, a *tr.ActionContext, x tr.Action) (map[string]string, error) {
				// In the first tail operation's own call: an observation
				// only when that operation is one (a tail may begin by
				// observing a volume taken out of the run), never the
				// observation made before another operation.
				if st := lastStep(t, a.History.Path()); withSample && !written && st != nil && st["forced"] == "tail" && (name != "v3_op_observe" || st["action"] == "v3_op_observe") {
					written = true
					writeSample(a.History, fullStore())
				}
				return inner(ctx, a, x)
			}
		}
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		if withSample && !written {
			t.Fatal("no tail operation to write the sample in")
		}
		return records(t, p)
	}
	plain := tails(run(false))
	if len(plain) < 2 {
		t.Fatalf("without the sample the tail proposes %v: no sentinel to suppress", plain)
	}
	recs := run(true)
	got := tails(recs)
	if len(got) != 1 || got[0] != plain[0] {
		t.Fatalf("with the sample in the first tail operation the tail proposes %v, want only %s (the sentinel %s suppressed)", got, plain[0], plain[1])
	}
	assertCapacityCause(t, recs, nil)
	sweep := false
	for _, r := range recs {
		sweep = sweep || r.Verb == "gen_sweep"
	}
	if !sweep {
		t.Fatal("no sweep after the reason was learnt")
	}
}
