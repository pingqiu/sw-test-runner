package v3block

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// Controls of review round 3: a probe dispatched inside the window that did
// not finish readable (it stalled to its deadline) is incomplete evidence,
// never erased from the coverage; an ambiguous try in either wait keeps the
// row from a whole-window answer. Each runs the await, then the table on
// the same history; the completed-window twins are in
// master_restart_review2_test.go.

// stallAwait is coverageAwait with tries that see the try's own context.
func stallAwait(t *testing.T, tries []func(context.Context, *tr.ActionContext) error, params map[string]string) coverageRun {
	t.Helper()
	defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
	i := 0
	awaitObserve = func(string) tr.ActionHandlerFunc {
		return func(ctx context.Context, actx *tr.ActionContext, _ tr.Action) (map[string]string, error) {
			f := tries[min(i, len(tries)-1)]
			i++
			return map[string]string{"value": "observed"}, f(ctx, actx)
		}
	}
	p := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	seq, _ := h.Invoke(tr.HistoryRecord{Client: "c1", Op: "Env.Kill", Verb: "kill", Args: map[string]any{"process": "blockmaster"}})
	_ = h.Complete(seq, tr.OutcomeOK, nil)
	if err := readyObs(actx, "true"); err != nil {
		t.Fatal(err)
	}
	ps := map[string]string{"volume": "v1", "observe": "v3_op_ready", "field": "status.ready", "start": "last", "within_seconds": "1", "every_seconds": "0"}
	for k, v := range params {
		ps[k] = v
	}
	out, rerr := v3OpAwait(context.Background(), actx, tr.Action{Params: ps})
	if rerr != nil {
		t.Fatal(rerr)
	}
	h.Close()
	return coverageRun{out: out, rec: awaitRecord(t, records(t, p)), hist: p}
}

func ctxTry(v string) func(context.Context, *tr.ActionContext) error {
	return func(_ context.Context, actx *tr.ActionContext) error { return readyObs(actx, v) }
}

// stall is a probe that records nothing and holds until its own deadline.
func stall(ctx context.Context, _ *tr.ActionContext) error {
	<-ctx.Done()
	return nil
}

// ambiguousTry records its own reading and a concurrent observer's.
func ambiguousTry(v string) func(context.Context, *tr.ActionContext) error {
	return func(_ context.Context, actx *tr.ActionContext) error {
		if err := readyObs(actx, v); err != nil {
			return err
		}
		return readyObs(actx, v)
	}
}

// One readable true, then a probe that stalls until its deadline: the
// window is not covered (the stalled probe counts as a try that read
// nothing), never "stayed true"; the table: not kept.
func TestAwaitStalledFinalProbeIsNotCoverage(t *testing.T) {
	r := stallAwait(t, []func(context.Context, *tr.ActionContext) error{ctxTry("true"), stall}, nil)
	why := fmt.Sprint(r.rec["why"])
	if r.out["value"] != tr.OutcomeUnknown || r.rec["coverage"] == "complete" || strings.Contains(why, "stayed") ||
		r.rec["readable"] == r.rec["tries"] {
		t.Fatalf("stalled probe: coverage %v readable %v tries %v late %v why %q", r.rec["coverage"], r.rec["readable"], r.rec["tries"], r.rec["late_tries"], why)
	}
	if row := tableRow(t, r.hist); row["readiness"] == "kept" {
		t.Fatalf("table: %v", row)
	}
}

// The return wait: the move, one readable false, then a probe that stalls
// until the return window's end: not "did not come back"; the table:
// unknown, never "no within".
func TestAwaitBackStalledFinalProbeIsNotCoverage(t *testing.T) {
	r := stallAwait(t, []func(context.Context, *tr.ActionContext) error{ctxTry("false"), ctxTry("false"), stall},
		map[string]string{"back": "true", "back_within_seconds": "1"})
	b, _ := r.rec["back"].(map[string]any)
	if r.out["back"] != tr.OutcomeUnknown || b["coverage"] == "complete" || strings.Contains(fmt.Sprint(b["why"]), "did not come back") {
		t.Fatalf("back stalled probe: %v", b)
	}
	// Two return tries: one readable false, then the stalled one, read nothing.
	if b["tries"] != float64(2) || b["readable"] != float64(1) || b["late_tries"] != float64(1) {
		t.Fatalf("back tries %v readable %v late_tries %v, want 2, 1, 1", b["tries"], b["readable"], b["late_tries"])
	}
	if row := tableRow(t, r.hist); !strings.HasPrefix(fmt.Sprint(row["back"]), "unknown") {
		t.Fatalf("table: %v", row["back"])
	}
}

// An ambiguous try in the initial wait, and in the return wait: neither
// row has a whole-window answer.
func TestAwaitAmbiguousTryKeepsTheTableFromAWholeWindow(t *testing.T) {
	r := stallAwait(t, []func(context.Context, *tr.ActionContext) error{ctxTry("true"), ambiguousTry("true"), ctxTry("true")}, nil)
	if row := tableRow(t, r.hist); row["readiness"] == "kept" || r.rec["ambiguous"] != float64(1) {
		t.Fatalf("initial wait: ambiguous %v, table %v", r.rec["ambiguous"], row["readiness"])
	}
	r = stallAwait(t, []func(context.Context, *tr.ActionContext) error{ctxTry("false"), ambiguousTry("false"), ctxTry("false")},
		map[string]string{"back": "true", "back_within_seconds": "1"})
	b, _ := r.rec["back"].(map[string]any)
	if row := tableRow(t, r.hist); !strings.HasPrefix(fmt.Sprint(row["back"]), "unknown") || b["ambiguous"] != float64(1) {
		t.Fatalf("return wait: ambiguous %v, table %v", b["ambiguous"], row["back"])
	}
}
