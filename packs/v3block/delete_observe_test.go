package v3block

import (
	"context"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

func TestDeleteObservesAfterUnknownOnPoolVolume(t *testing.T) {
	for _, tc := range []struct {
		name, prior, target           string
		generated, fresh, wantObserve bool
		overlapping                   bool
	}{
		{"generated snapshot delete after unknown snapshot", "snapshot", "snapshot_delete", true, false, true, false},
		{"scripted snapshot delete after unknown delete", "delete", "snapshot_delete", false, false, true, false},
		{"generated volume delete after unknown snapshot delete", "snapshot_delete", "delete", true, false, true, false},
		{"scripted volume delete after unknown delete", "delete", "delete", false, false, true, false},
		{"fresh observation already recorded", "snapshot", "delete", false, true, false, false},
		{"unknown on another volume", "snapshot", "delete", false, false, false, false},
		{"observation started before unknown completed", "snapshot", "delete", false, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			vols, err := specVolumes([]string{"v07", "v08"}, 20000, "nqn.2026-11.io.seaweedfs:op-")
			if err != nil {
				t.Fatal(err)
			}
			vols[0].LayoutID = eqLayout
			params := map[string]string{"volume": "v07"}
			if tc.target == "snapshot_delete" {
				params["name"] = "s1"
			}
			priorVolume := "v07"
			if tc.name == "unknown on another volume" {
				priorVolume = "v08"
			}
			recordObserve := func(h *tr.History) {
				t.Helper()
				if err := h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "observe", Volume: "v07"}); err != nil {
					t.Fatal(err)
				}
			}
			result := runEq(t, func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
				recordObserve(actx.History) // pre-unknown evidence cannot settle the unknown
				seq, err := actx.History.Invoke(tr.HistoryRecord{Op: "prior", Verb: tc.prior, Volume: priorVolume})
				if err != nil {
					t.Fatal(err)
				}
				started, _ := actx.History.InvocationStamp(seq)
				if err := actx.History.Complete(seq, tr.OutcomeUnknown, nil); err != nil {
					t.Fatal(err)
				}
				if tc.overlapping {
					if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "observe", Volume: "v07", FromNs: started}); err != nil {
						t.Fatal(err)
					}
				}
				if tc.fresh {
					recordObserve(actx.History)
				}
				name := "v3_op_" + tc.target
				if tc.generated {
					outcome, err := genExec(ctx, actx, act.Node, GenOp{Action: name, Volume: "v07", Params: params})
					return map[string]string{"outcome": outcome}, err
				}
				return driven(name)(ctx, actx, act)
			}, eqCase{params: params, vols: vols, rules: []eqRule{
				{"ops chunk show", []eqAnswer{{out: `{"head":{"Gen":9,"Snapshots":{"s1":{}}}}`}}},
				{"snapshot-delete", []eqAnswer{{}}},
				{"volume-delete", []eqAnswer{{out: `{"volume":"v07","state":"deleted"}`}}},
			}}, true)
			if result.err != nil {
				t.Fatal(result.err)
			}
			var unknown, invocation uint64
			var observations int
			for _, r := range result.records {
				switch {
				case r.Kind == tr.HistoryComplete && r.Outcome == tr.OutcomeUnknown && r.Op == "prior":
					unknown = r.Seq
				case r.Kind == tr.HistoryInvoke && r.Verb == tc.target && r.Op != "prior":
					invocation = r.Seq
				case r.Kind == tr.HistoryObserve && r.Verb == "observe" && r.Volume == "v07" && unknown != 0 && invocation == 0:
					if tc.overlapping && r.Result == nil {
						continue // this read began before the unknown
					}
					observations++
					if tc.wantObserve && r.Result["head"] == nil {
						t.Fatalf("pre-delete observation did not read HEAD: %v", r.Result)
					}
				}
			}
			want := 0
			if tc.wantObserve || tc.fresh {
				want = 1
			}
			if unknown == 0 || invocation <= unknown || observations != want {
				t.Fatalf("unknown seq=%d, delete seq=%d, observations between=%d want %d; calls: %v", unknown, invocation, observations, want, result.calls)
			}
		})
	}
}
