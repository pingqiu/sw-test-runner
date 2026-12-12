package v3block

import (
	"context"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// Every snapshot_delete the generator runs is observed right before it: the history holds an observation of
// its volume after its gen_step and before its first invoke, with nothing between, so the checkers have a
// clean observation before it (C6 places an unknown delete by the snapshot names before and after it).
func TestGenObservesBeforeEverySnapshotDelete(t *testing.T) {
	check := func(t *testing.T, p string) {
		t.Helper()
		recs := records(t, p)
		n := 0
		for i, r := range recs {
			if r.Kind != tr.HistoryInvoke || r.Verb != "snapshot_delete" {
				continue
			}
			if a, _ := r.Args["attempt"].(float64); a > 1 {
				continue // a re-issued attempt: the driver's own observations precede it
			}
			n++
			j := i - 1
			if j < 0 || recs[j].Kind != tr.HistoryObserve || recs[j].Verb != "observe" || recs[j].Volume != r.Volume {
				t.Fatalf("snapshot_delete of %s (record %d): the record before it is %s %s %s, not an observation of %s",
					r.Volume, i, recs[max(j, 0)].Kind, recs[max(j, 0)].Verb, recs[max(j, 0)].Volume, r.Volume)
			}
		}
		if n == 0 {
			t.Fatal("no snapshot_delete in the run: the control proves nothing")
		}
	}
	t.Run("m1", func(t *testing.T) {
		f := &fakeProduct{}
		f.install(t)
		actx, p := genRunCtx(t)
		act := genAct("300")
		act.Params["seed"] = "1"
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		check(t, p)
	})
	t.Run("faults", func(t *testing.T) {
		f := &faultFake{}
		f.install(t)
		actx, p := genRunCtx(t)
		act := faultAct("300", "0.05")
		act.Params["seed"] = "1"
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		check(t, p)
	})
}

// The observation before a snapshot_delete adds records only: for the pinned seed and one seed of a fault
// night, the run with it and the run without it have the same records once the volume observations are
// left out (every operation with its verb, volume, args and outcome, every gen_step, the gen_header and the
// fault_schedule), so a rerun of the same seeds replays the same operations and faults.
func TestObserveBeforeDeleteConsumesNoDraw(t *testing.T) {
	run := func(t *testing.T, on bool, fault bool, seed string) ([]string, int) {
		t.Helper()
		old := observeBeforeDelete
		observeBeforeDelete = on
		defer func() { observeBeforeDelete = old }()
		var act tr.Action
		if fault {
			f := &faultFake{}
			f.install(t)
			act = faultAct("300", "0.05")
		} else {
			f := &fakeProduct{}
			f.install(t)
			act = genAct("300")
		}
		actx, p := genRunCtx(t)
		act.Params["seed"] = seed
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		var out []string
		obs := 0
		for _, l := range strings.Split(pinLines(t, p), "\n") {
			if strings.HasPrefix(l, tr.HistoryObserve+"  observe ") { // a volume observation (client empty, verb observe)
				obs++
			} else {
				out = append(out, l)
			}
		}
		return out, obs
	}
	for _, c := range []struct {
		name  string
		fault bool
		seed  string
	}{{"m1 seed 1", false, "1"}, {"faults seed 1", true, "1"}, {"faults night seed", true, "8430855883818764598"}} {
		t.Run(c.name, func(t *testing.T) {
			with, nWith := run(t, true, c.fault, c.seed)
			without, nWithout := run(t, false, c.fault, c.seed)
			if nWith <= nWithout {
				t.Fatalf("%d volume observations with the switch on, %d off: no snapshot_delete observed, the control proves nothing", nWith, nWithout)
			}
			if strings.Join(with, "\n") != strings.Join(without, "\n") {
				for i := 0; i < len(with) && i < len(without); i++ {
					if with[i] != without[i] {
						t.Fatalf("record %d differs once volume observations are left out:\nwith    %s\nwithout %s", i, with[i], without[i])
					}
				}
				t.Fatalf("%d records with, %d without", len(with), len(without))
			}
			if c.fault && !strings.Contains(strings.Join(with, "\n"), " fault_schedule ") {
				t.Fatal("no fault_schedule record: the control proves nothing about the schedule")
			}
		})
	}
}
