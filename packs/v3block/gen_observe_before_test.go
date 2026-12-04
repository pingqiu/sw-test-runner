package v3block

import (
	"context"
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
