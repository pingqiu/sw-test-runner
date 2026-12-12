package v3block

import (
	"context"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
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
// awaitPassWithin is the bound of TestAwaitAMaintenancePass's completed
// pass. That await ends at the third try, when the field moves, so a wide
// bound costs nothing on a quiet host and leaves room for slow probes on a
// loaded one (a 1 s bound failed under the full pack). The no-field case
// keeps its 1 s bound: it waits the bound out by design.
const awaitPassWithin = "30"

func TestAwaitAMaintenancePass(t *testing.T) {
	run := func(passes []any, observe string) (map[string]string, error) {
		return awaitPassRun(t, passes, observe, awaitPassWithin, 0)
	}
	if out, err := run([]any{0, 0, 1}, "v3_op_maintenance"); err != nil || out["value"] != tr.OutcomeOK || out["from"] != "0" || out["to"] != "1" {
		t.Fatalf("a completed pass: %v %v", out, err)
	}
	if out, err := awaitPassRun(t, []any{nil}, "v3_op_maintenance", "1", 0); err != nil || out["value"] != tr.OutcomeUnknown {
		t.Fatalf("no field: %v %v", out, err)
	}
	if _, err := run([]any{0}, "v3_op_verify"); err == nil {
		t.Fatal("an observe action outside the two was accepted")
	}
}

// The completed pass of TestAwaitAMaintenancePass on a loaded host: each
// observation (a history append) takes 300 ms, as under the full pack. The
// await does not dispatch a probe when less than twice the last probe's time
// is left, so at a 1 s bound it stops after two tries and answers unknown
// with from 0 and no to: the full-pack failure at e48cf885
// (map[from:0 to: value:unknown]). The pass is the same; only the bound
// assumed fast probes.
func TestAwaitAMaintenancePassOnALoadedHost(t *testing.T) {
	out, err := awaitPassRun(t, []any{0, 0, 1}, "v3_op_maintenance", awaitPassWithin, 300*time.Millisecond)
	if err != nil || out["value"] != tr.OutcomeOK || out["from"] != "0" || out["to"] != "1" {
		t.Fatalf("a completed pass with 300 ms probes at bound %ss: %v %v", awaitPassWithin, out, err)
	}
}

// awaitPassRun runs v3_op_await over a fake maintenance observation that
// reads passes[i] at its i-th try, each try taking delay on the await's
// clock: nowFn is moved forward by the fake probe, nothing sleeps.
func awaitPassRun(t *testing.T, passes []any, observe, within string, delay time.Duration) (map[string]string, error) {
	t.Helper()
	spent := time.Duration(0)
	if delay > 0 {
		defer func(f func() time.Time) { nowFn = f }(nowFn)
		nowFn = func() time.Time { return time.Now().Add(spent) }
	}
	defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
	i := 0
	var asked string
	awaitObserve = func(action string) tr.ActionHandlerFunc {
		asked = action
		return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			spent += delay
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
	out, err := v3OpAwait(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "field": "maintenance.passesOk", "within_seconds": within, "every_seconds": "0", "observe": observe}})
	if err == nil && asked != observe {
		t.Fatalf("repeated %q, not %q", asked, observe)
	}
	return out, err
}

// A field the product says it does not answer (present: false, the
// maintenance status before #737) ends the await at its first try, unknown,
// "field not present", not at the bound: the 30 s bound here would show as
// tries > 1. Red control: present: true without the key, and an observation
// without a present word, still wait out the bound (one second here).
func TestAwaitEndsAtOnceOnAFieldNotPresent(t *testing.T) {
	run := func(m map[string]any, within string) (map[string]string, map[string]any) {
		defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
		awaitObserve = func(string) tr.ActionHandlerFunc {
			return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
				return map[string]string{"value": "observed"}, actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "maintenance", Volume: act.Params["volume"],
					Result: map[string]any{"maintenance": m}})
			}
		}
		p := filepath.Join(t.TempDir(), "h.jsonl")
		h, err := tr.OpenHistory(p)
		if err != nil {
			t.Fatal(err)
		}
		actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		out, err := v3OpAwait(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "field": "maintenance.passesOk", "within_seconds": within, "every_seconds": "0", "observe": "v3_op_maintenance"}})
		if err != nil {
			t.Fatal(err)
		}
		h.Close()
		var last map[string]any
		for _, r := range records(t, p) {
			if r.Verb == "await" {
				last = r.Result
			}
		}
		return out, last
	}
	out, rec := run(map[string]any{"present": false}, "30")
	if out["value"] != tr.OutcomeUnknown || rec["tries"] != float64(1) || !strings.Contains(fmt.Sprint(rec["why"]), "field not present") {
		t.Fatalf("absent field: %v %+v", out, rec)
	}
	for _, m := range []map[string]any{{"present": true}, {"passesOk": nil, "other": 1}} {
		delete(m, "passesOk")
		out, rec := run(m, "1")
		if out["value"] != tr.OutcomeUnknown || rec["tries"] == float64(1) || strings.Contains(fmt.Sprint(rec["why"]), "field not present") {
			t.Fatalf("%v ended as absent: %v %+v", m, out, rec)
		}
	}
}

// Review P1 (M1): the renewal is required, not hoped for. expect later:
// the expiry must be a number that moved LATER; hold: the holder line must
// be the same at the start and at the move. Red controls: a timeout, an
// unreadable expiry, an expiry that moved earlier, and a move under another
// holder each answer unknown with the reason (AW fails them).
func TestAwaitARequiredRenewal(t *testing.T) {
	type try struct {
		expiry string // "" leaves the expiry line out
		holder string
	}
	run := func(tries []try, within string) (map[string]string, tr.HistoryRecord) {
		defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
		i := 0
		awaitObserve = func(string) tr.ActionHandlerFunc {
			return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
				x := tries[min(i, len(tries)-1)]
				i++
				text := []any{"lease state: granted", "holder: " + x.holder + " (logical replica)"}
				if x.expiry != "" {
					text = append(text, "lease expiry_ns: "+x.expiry+"; host validity_ns at query: 5")
				}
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
		out, err := v3OpAwait(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "field": "workspace.lease expiry_ns",
			"within_seconds": within, "every_seconds": "0", "expect": "later", "hold": "workspace.holder"}})
		if err != nil {
			t.Fatal(err)
		}
		h.Close()
		var rec tr.HistoryRecord
		for _, r := range records(t, p) {
			if r.Verb == "await" {
				rec = r
			}
		}
		return out, rec
	}
	out, rec := run([]try{{"100", "r1@1"}, {"100", "r1@1"}, {"250", "r1@1"}}, "30")
	if out["value"] != tr.OutcomeOK || rec.Result["expect"] != "later" || rec.Result["hold_from"] != "r1@1 (logical replica)" || rec.Result["hold_to"] != "r1@1 (logical replica)" {
		t.Fatalf("a renewal: %v %+v", out, rec.Result)
	}
	for name, c := range map[string]struct {
		tries  []try
		within string
		why    string
	}{
		"timeout":           {[]try{{"100", "r1@1"}}, "1", "stayed 100"},
		"unreadable expiry": {[]try{{"", "r1@1"}}, "1", "could not be read"},
		"moved earlier":     {[]try{{"100", "r1@1"}, {"90", "r1@1"}}, "30", "not a later number"},
		"another holder":    {[]try{{"100", "r1@1"}, {"250", "r2@2"}}, "30", "not the intended holder"},
	} {
		out, rec := run(c.tries, c.within)
		if out["value"] != tr.OutcomeUnknown || !strings.Contains(fmt.Sprint(rec.Result["why"]), c.why) {
			t.Errorf("%s: %v %+v", name, out, rec.Result)
		}
	}
}

// Review P2 (await bound): the bound holds. within=1s, every=2s: the sleep
// is cut to the time left and no try starts after the bound (one try,
// about a second, unknown). A change first seen in an observation that
// ended after the bound is not counted (unknown, named).
func TestAwaitHoldsItsBound(t *testing.T) {
	run := func(values []int64, slow time.Duration, within, every string) (map[string]string, tr.HistoryRecord, time.Duration) {
		defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
		i := 0
		awaitObserve = func(string) tr.ActionHandlerFunc {
			return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
				e := values[min(i, len(values)-1)]
				if i > 0 {
					time.Sleep(slow)
				}
				i++
				text := []any{"lease expiry_ns: " + strconv.FormatInt(e, 10) + "; host validity_ns at query: 5"}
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
		start := time.Now()
		out, err := v3OpAwait(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "field": "workspace.lease expiry_ns", "within_seconds": within, "every_seconds": every}})
		took := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		h.Close()
		var rec tr.HistoryRecord
		for _, r := range records(t, p) {
			if r.Verb == "await" {
				rec = r
			}
		}
		return out, rec, took
	}
	out, rec, took := run([]int64{100, 250}, 0, "1", "2")
	if out["value"] != tr.OutcomeUnknown || rec.Result["tries"] != float64(1) || took < 900*time.Millisecond || took > 1600*time.Millisecond {
		t.Fatalf("within 1s, every 2s: %v %+v after %v", out, rec.Result, took)
	}
	out, rec, _ = run([]int64{100, 250}, 1300*time.Millisecond, "1", "0")
	if out["value"] != tr.OutcomeUnknown || !strings.Contains(fmt.Sprint(rec.Result["why"]), "ended after the bound") {
		t.Fatalf("a change seen after the bound: %v %+v", out, rec.Result)
	}
}

// start last (V0's cleaning): the start value is the field in the
// observation recorded before the step, so a pass that completed before the
// first try still counts; observe_<name> params reach every try. Red
// controls: without start last the same history waits out the bound
// (unknown); no observation before the step answers unknown at once; an
// unknown start value is the runner's error.
func TestAwaitStartLast(t *testing.T) {
	run := func(before []int, tries []int, params map[string]string) (map[string]string, error, []map[string]string, []tr.HistoryRecord) {
		t.Helper()
		defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
		var seen []map[string]string
		i := 0
		obs := func(actx *tr.ActionContext, n int) error {
			return actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "observe", Volume: "v1",
				Result: map[string]any{"holder": map[string]any{"passes_ok": n}}})
		}
		awaitObserve = func(string) tr.ActionHandlerFunc {
			return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
				seen = append(seen, act.Params)
				n := tries[min(i, len(tries)-1)]
				i++
				return map[string]string{"value": "observed"}, obs(actx, n)
			}
		}
		p := filepath.Join(t.TempDir(), "h.jsonl")
		h, err := tr.OpenHistory(p)
		if err != nil {
			t.Fatal(err)
		}
		actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		for _, n := range before {
			if err := obs(actx, n); err != nil {
				t.Fatal(err)
			}
		}
		ps := map[string]string{"volume": "v1", "field": "holder.passes_ok", "within_seconds": "1", "every_seconds": "0"}
		for k, v := range params {
			ps[k] = v
		}
		out, rerr := v3OpAwait(context.Background(), actx, tr.Action{Params: ps})
		h.Close()
		return out, rerr, seen, records(t, p)
	}
	// The pass completed before the first try: 2 before, 3 at every try.
	out, err, seen, recs := run([]int{1, 2}, []int{3}, map[string]string{"start": "last", "observe_files": "skipped", "observe_peaks": "read"})
	if err != nil || out["value"] != tr.OutcomeOK || out["from"] != "2" || out["to"] != "3" || len(seen) != 1 {
		t.Fatalf("start last: %v %v %d tries", out, err, len(seen))
	}
	if seen[0]["files"] != "skipped" || seen[0]["peaks"] != "read" || seen[0]["volume"] != "v1" || len(seen[0]) != 3 {
		t.Fatalf("the try's params %v", seen[0])
	}
	if last := recs[len(recs)-2]; last.Verb != "await" || last.Result["start"] != "last" || last.Result["tries"] != float64(1) {
		t.Fatalf("record %+v", last.Result)
	}
	// Red: from the first try, the same history never sees the change.
	if out, err, _, _ := run([]int{1, 2}, []int{3}, nil); err != nil || out["value"] != tr.OutcomeUnknown {
		t.Fatalf("without start last: %v %v", out, err)
	}
	// Red: nothing observed before the step.
	out, err, seen, _ = run(nil, []int{3}, map[string]string{"start": "last"})
	if err != nil || out["value"] != tr.OutcomeUnknown || len(seen) != 0 {
		t.Fatalf("no observation before: %v %v %d tries", out, err, len(seen))
	}
	if _, err, _, _ := run([]int{1}, []int{2}, map[string]string{"start": "first"}); err == nil {
		t.Fatal("start first was taken")
	}
}
