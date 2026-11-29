package v3block

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// awaitRun runs v3_op_await over a fake observation that records the
// workspace text with the expiry expiries[i] at its i-th try.
func awaitRun(t *testing.T, expiries []int64, within string) (map[string]string, []tr.HistoryRecord) {
	t.Helper()
	defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
	i := 0
	awaitObserve = func(string) tr.ActionHandlerFunc {
		return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			e := expiries[min(i, len(expiries)-1)]
			i++
			text := []any{"lease state: granted", "lease expiry_ns: " + strconv.FormatInt(e, 10) + "; host validity_ns at query: 5"}
			return map[string]string{"value": "observed"}, actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "observe", Volume: act.Params["volume"],
				Result: map[string]any{"workspace": map[string]any{"exit": 0, "text": text}}})
		}
	}
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	out, err := v3OpAwait(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "field": "workspace.lease expiry_ns", "within_seconds": within, "every_seconds": "0"}})
	if err != nil {
		t.Fatal(err)
	}
	h.Close()
	return out, records(t, p)
}

// v3_op_await repeats the observation until the named field changes: ok
// with the first and the changed value, every try recorded as the
// observation it is. Red controls: a value that never changes answers
// unknown at the bound, never ok; a field that is not in the observation
// answers unknown.
func TestAwaitEndsWhenTheFieldChanges(t *testing.T) {
	out, recs := awaitRun(t, []int64{100, 100, 100, 250}, "30")
	n := 0
	var last tr.HistoryRecord
	for _, r := range recs {
		if r.Verb == "observe" {
			n++
		}
		if r.Verb == "await" {
			last = r
		}
	}
	if out["value"] != tr.OutcomeOK || out["from"] != "100" || out["to"] != "250" || n != 4 || last.Result["outcome"] != tr.OutcomeOK || last.Result["tries"] != float64(4) {
		t.Fatalf("%v %d observations %+v", out, n, last.Result)
	}
	start := time.Now()
	out, recs = awaitRun(t, []int64{100}, "1")
	if out["value"] != tr.OutcomeUnknown || time.Since(start) < time.Second {
		t.Fatalf("never changed: %v after %v", out, time.Since(start))
	}
	if got := recs[len(recs)-2]; got.Verb != "await" || got.Result["outcome"] != tr.OutcomeUnknown {
		t.Fatalf("record %+v", got)
	}
	if _, ok := awaitField(map[string]any{"workspace": map[string]any{"text": []any{"lease state: expired"}}}, "workspace.lease expiry_ns"); ok {
		t.Fatal("a missing key was read")
	}
	if v, ok := awaitField(map[string]any{"head": map[string]any{"gen": 7}}, "head.gen"); !ok || v != "7" {
		t.Fatalf("a map key: %q %v", v, ok)
	}
}

// v3_op_await with observe v3_op_maintenance (T5 C1) repeats the holder's
// maintenance observation and reads its own records (verb maintenance):
// ok when maintenance.passesOk moves, a completed pass. Red controls: an
// observation without the field (product main before the maintenance
// status) answers unknown, and an observe action outside the two is refused.
func TestAwaitAMaintenancePass(t *testing.T) {
	run := func(passes []any, observe string) (map[string]string, error) {
		defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
		i := 0
		var asked string
		awaitObserve = func(action string) tr.ActionHandlerFunc {
			asked = action
			return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
				m := map[string]any{"present": false}
				if p := passes[min(i, len(passes)-1)]; p != nil {
					m = map[string]any{"present": true, "passesOk": p}
				}
				i++
				// An ordinary observation in between, which the await must not read.
				_ = actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "observe", Volume: act.Params["volume"], Result: map[string]any{"maintenance": map[string]any{"passesOk": 99}}})
				return map[string]string{"value": "observed"}, actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "maintenance", Volume: act.Params["volume"],
					Result: map[string]any{"maintenance": m}})
			}
		}
		p := filepath.Join(t.TempDir(), "h.jsonl")
		h, err := tr.OpenHistory(p)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		out, err := v3OpAwait(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "field": "maintenance.passesOk", "within_seconds": "1", "every_seconds": "0", "observe": observe}})
		if err == nil && asked != observe {
			t.Fatalf("repeated %q, not %q", asked, observe)
		}
		return out, err
	}
	if out, err := run([]any{0, 0, 1}, "v3_op_maintenance"); err != nil || out["value"] != tr.OutcomeOK || out["from"] != "0" || out["to"] != "1" {
		t.Fatalf("a completed pass: %v %v", out, err)
	}
	if out, err := run([]any{nil}, "v3_op_maintenance"); err != nil || out["value"] != tr.OutcomeUnknown {
		t.Fatalf("no field: %v %v", out, err)
	}
	if _, err := run([]any{0}, "v3_op_verify"); err == nil {
		t.Fatal("an observe action outside the two was accepted")
	}
}
