package v3block

import (
	"context"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

func TestDeleteRequiresFreshReadableObservation(t *testing.T) {
	for _, tc := range []struct {
		name, prior, outcome, subject, target, latest string
		generated, observe, blocked                   bool
	}{
		{"generated after unknown snapshot", "snapshot", "unknown", "v07", "snapshot_delete", "", true, true, false},
		{"scripted after unknown delete", "delete", "unknown", "v07", "snapshot_delete", "", false, true, false},
		{"generated after unknown snapshot delete", "snapshot_delete", "unknown", "v07", "delete", "", true, true, false},
		{"scripted after unknown retain", "retain", "unknown", "v07", "delete", "", false, true, false},
		{"ok snapshot before an unknown delete", "snapshot", "ok", "v07", "snapshot_delete", "", true, true, false},
		{"fresh observation", "snapshot", "unknown", "v07", "delete", "fresh", false, false, false},
		{"other volume", "snapshot", "unknown", "v08", "delete", "", false, false, false},
		{"refusal", "snapshot", "refused", "v07", "delete", "", false, false, false},
		{"read-only operation", "read", "ok", "v07", "delete", "", false, false, false},
		{"overlapping observation", "snapshot", "unknown", "v07", "delete", "overlap", false, true, false},
		{"open operation", "retain", "", "v07", "delete", "", false, true, true},
		{"unreadable observation", "snapshot", "unknown", "v07", "snapshot_delete", "unreadable", false, true, true},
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
			show := eqAnswer{out: `{"head":{"Gen":9,"Snapshots":{"s1":{}}}}`}
			if tc.latest == "unreadable" {
				show = eqAnswer{code: 75}
			}
			result := runEq(t, func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
				h := actx.History
				read := tr.HistoryRecord{Verb: "observe", Volume: "v07",
					Result: map[string]any{"snapshots": []any{"s0"}}}
				if err := h.Observe(tr.HistoryObserve, read); err != nil {
					t.Fatal(err)
				}
				seq, err := h.Invoke(tr.HistoryRecord{Op: "prior", Verb: tc.prior, Volume: tc.subject})
				if err != nil {
					t.Fatal(err)
				}
				started, _ := h.InvocationStamp(seq)
				if tc.outcome != "" {
					if err := h.Complete(seq, tc.outcome, nil); err != nil {
						t.Fatal(err)
					}
				}
				switch tc.latest {
				case "overlap":
					read.FromNs = started
				case "unreadable":
					read.Result = map[string]any{"snapshots_error": "filer unavailable"}
				}
				if tc.latest != "" {
					if err := h.Observe(tr.HistoryObserve, read); err != nil {
						t.Fatal(err)
					}
				}
				name := "v3_op_" + tc.target
				if tc.generated {
					outcome, err := genExec(ctx, actx, act.Node, GenOp{Action: name, Volume: "v07", Params: params})
					return map[string]string{"value": outcome}, err
				}
				return driven(name)(ctx, actx, act)
			}, eqCase{params: params, vols: vols, rules: []eqRule{
				{"ops chunk show", []eqAnswer{show}},
				{"snapshot-delete", []eqAnswer{chunkErr("internal", "reply lost")}},
				{"volume-delete", []eqAnswer{{out: `{"volume":"v07","state":"deleted"}`}}},
			}}, true)
			if result.err != nil {
				t.Fatal(result.err)
			}
			var observedSeq, deleteSeq uint64
			var blocked bool
			for _, r := range result.records {
				switch {
				case r.Kind == tr.HistoryInvoke && r.Verb == tc.target && r.Op != "prior":
					deleteSeq = r.Seq
				case r.Kind == tr.HistoryObserve && r.Verb == "observe" && (r.Result["head"] != nil || r.Result["show_error"] != nil):
					observedSeq = r.Seq
					if !tc.blocked {
						names, ok := sessionNames(r.Result["snapshots"])
						if !ok || len(names) != 1 || names[0] != "s1" {
							t.Fatalf("preflight did not record the current snapshot listing: %v", r.Result)
						}
					}
				case r.Kind == tr.HistoryObserve && r.Result["outcome"] == "not_sent":
					reason, _ := r.Result["reason"].(string)
					blocked = r.Volume == "v07" && strings.TrimSpace(reason) != ""
				}
			}
			if (observedSeq != 0) != tc.observe || blocked != tc.blocked ||
				(tc.blocked && deleteSeq != 0) || (!tc.blocked && (deleteSeq == 0 || deleteSeq <= observedSeq)) {
				t.Fatalf("observe seq %d, delete seq %d, not sent with reason %v", observedSeq, deleteSeq, blocked)
			}
			if tc.name == "ok snapshot before an unknown delete" && result.ret["value"] != tr.OutcomeUnknown {
				t.Fatalf("delete must answer unknown in the planted history: %v", result.ret)
			}
		})
	}
}
