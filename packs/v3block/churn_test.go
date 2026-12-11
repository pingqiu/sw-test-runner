package v3block

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// churnFake stands in for the typed snapshot create and delete: each call
// records one invoke and one complete, as the declared actions do (verb,
// op, client, volume, args name), after a latency of its own, and answers
// what answer says for the nth call of that verb and name (n from 1).
type churnFake struct {
	latency time.Duration
	answer  func(verb, name string, n int) (outcome, code string)
	// answerOn, when set, answers in place of answer and also gets the
	// volume: a test that needs a per-volume premise (a volume's create
	// answering unknown) builds it here instead of waiting for it.
	answerOn func(verb, volume, name string, n int) (outcome, code string)
	fail     string // an action that answers a runner error

	mu       sync.Mutex
	calls    map[string]int // verb+" "+name -> calls
	inflight atomic.Int32
	peak     atomic.Int32
}

func (f *churnFake) handler(name string) tr.ActionHandlerFunc {
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		if f.fail == name {
			return nil, errors.New("injected runner error")
		}
		verb, op := "snapshot", "SnapshotRemoval.Commit"
		if name == "v3_op_snapshot_delete" {
			verb, op = "snapshot_delete", "SnapshotRemoval.DeleteSnap"
		}
		snap := act.Params["name"]
		f.mu.Lock()
		if f.calls == nil {
			f.calls = map[string]int{}
		}
		f.calls[verb+" "+snap]++
		n := f.calls[verb+" "+snap]
		f.mu.Unlock()
		now := f.inflight.Add(1)
		for {
			p := f.peak.Load()
			if now <= p || f.peak.CompareAndSwap(p, now) {
				break
			}
		}
		defer f.inflight.Add(-1)
		seq, err := actx.History.Invoke(tr.HistoryRecord{Client: "c1", Op: op, Verb: verb, Volume: act.Params["volume"], Args: map[string]any{"name": snap}})
		if err != nil {
			return nil, err
		}
		time.Sleep(f.latency)
		outcome, code := tr.OutcomeOK, ""
		switch {
		case f.answerOn != nil:
			outcome, code = f.answerOn(verb, act.Params["volume"], snap, n)
		case f.answer != nil:
			outcome, code = f.answer(verb, snap, n)
		}
		res := map[string]any{}
		if code != "" {
			res["code"] = code
		}
		if err := actx.History.Complete(seq, outcome, res); err != nil {
			return nil, err
		}
		return map[string]string{"value": outcome}, nil
	}
}

// churnCtx is a history and the two volumes of deadlineCtx (v1, tgt), with
// the churn's handlers replaced by f.
func churnCtx(t *testing.T, f *churnFake) (*tr.ActionContext, string) {
	t.Helper()
	actx, p := deadlineCtx(t, &fakeNode{})
	actx.Vars["run_tag"] = "t1"
	old := churnHandler
	oldDelete := churnLoadDelete
	churnHandler = f.handler
	churnLoadDelete = f.handler("v3_op_snapshot_delete")
	t.Cleanup(func() {
		churnHandler, churnLoadDelete = old, oldDelete
	})
	return actx, p
}

func churnRun(t *testing.T, actx *tr.ActionContext, params map[string]string) (map[string]string, error) {
	t.Helper()
	return v3SnapshotChurn(context.Background(), actx, tr.Action{Action: "v3_snapshot_churn", Node: "n", Params: params})
}

// churnOp is one snapshot operation of the history: its invoke and its
// complete (nil when none).
type churnRec struct {
	inv  tr.HistoryRecord
	comp *tr.HistoryRecord
}

func churnOps(t *testing.T, p string) []churnRec {
	t.Helper()
	var out []churnRec
	idx := map[uint64]int{}
	for _, r := range historyRecords(t, p) {
		switch {
		case r.Kind == tr.HistoryInvoke && (r.Verb == "snapshot" || r.Verb == "snapshot_delete"):
			idx[r.Seq] = len(out)
			out = append(out, churnRec{inv: r})
		case r.Kind == tr.HistoryComplete:
			if i, ok := idx[r.Of]; ok {
				c := r
				out[i].comp = &c
			}
		}
	}
	return out
}

func churnSummaries(t *testing.T, p string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryObserve && r.Verb == "load_summary" {
			out = append(out, r.Result)
		}
	}
	return out
}

func churnNum(t *testing.T, m map[string]any, k string) float64 {
	t.Helper()
	v, ok := m[k].(float64)
	if !ok {
		t.Fatalf("load_summary %s = %#v, not a number (summary %v)", k, m[k], m)
	}
	return v
}

func nameOf(r tr.HistoryRecord) string { s, _ := r.Args["name"].(string); return s }

func codeOfRec(r *tr.HistoryRecord) string {
	if r == nil {
		return ""
	}
	s, _ := r.Result["code"].(string)
	return s
}

func TestL1SnapshotChurnSendsOverlappingDeletesAndDrainObserves(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		creates := &churnFake{latency: 12 * time.Millisecond}
		result := runEq(t, func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			old := churnHandler
			churnHandler = func(name string) tr.ActionHandlerFunc {
				if name == "v3_op_snapshot" {
					return creates.handler(name)
				}
				return old(name)
			}
			defer func() { churnHandler = old }()
			if _, err := v3SnapshotChurn(ctx, actx, act); err != nil {
				return nil, err
			}
			drain := tr.Action{Node: act.Node, Params: map[string]string{
				"mode": "drain", "step": "2x", "volumes": "v1", "source": "snapshot",
			}}
			return v3SnapshotChurn(ctx, actx, drain)
		}, eqCase{
			params: map[string]string{"step": "2x", "volumes": "v1", "source": "snapshot",
				"duration": "25ms", "rate": "50", "rate_factor": "2", "max_inflight": "8"},
			rules: []eqRule{
				{"ops chunk show", []eqAnswer{{out: `{"head":{"Gen":1,"Snapshots":{"s1":{}}}}`}}},
				{"ops chunk snapshot-delete ", []eqAnswer{{}}},
			},
		}, true)
		if result.err != nil {
			t.Fatal(result.err)
		}
		openCreates := 0
		var loadDeletes, drainDeletes int
		var drained, observed bool
		for _, r := range result.records {
			switch {
			case r.Verb == "delete_preflight":
				t.Fatalf("delete withheld: %v", r.Result)
			case r.Kind == tr.HistoryObserve && r.Verb == "drain_start":
				drained = true
			case r.Kind == tr.HistoryObserve && r.Verb == "observe":
				if !drained {
					t.Fatal("the concurrent load ran a delete preflight")
				}
				_, observed = sessionNames(r.Result["snapshots"])
			case r.Kind == tr.HistoryInvoke && r.Verb == "snapshot":
				openCreates++
			case r.Kind == tr.HistoryComplete && r.Verb == "snapshot":
				openCreates--
			case r.Kind == tr.HistoryInvoke && r.Verb == "snapshot_delete":
				if drained {
					drainDeletes++
					if !observed || openCreates != 0 {
						t.Fatal("drain sent a delete without a clean listing")
					}
				} else {
					loadDeletes++
					if openCreates == 0 {
						t.Fatal("the load serialized the delete and creates")
					}
				}
			}
		}
		if loadDeletes != 1 || drainDeletes != 1 || result.ret["value"] != "1" {
			t.Fatalf("want one deletion in load and one in drain, got %d, %d, %v", loadDeletes, drainDeletes, result.ret)
		}
	})
}

// The open loop starts operations at the target rate across all volumes,
// paced by the clock, whatever their latency: over 1 s at 40/s, 40 starts
// (within a tolerance), none shed while the cap is not reached, and the
// achieved rate (completions / duration) near the target. The value is the
// achieved rate, as the load_summary records it.
func TestSnapshotChurnOpenLoopHitsItsRate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &churnFake{latency: 30 * time.Millisecond}
		actx, p := churnCtx(t, f)
		out, err := churnRun(t, actx, map[string]string{"step": "1x", "volumes": "v1 tgt", "duration": "1s", "rate": "40", "max_inflight": "8"})
		if err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		sums := churnSummaries(t, p)
		if len(sums) != 1 {
			t.Fatalf("%d load_summary records, want 1", len(sums))
		}
		s := sums[0]
		if s["mode"] != "rate" || churnNum(t, s, "target_rate") != 40 {
			t.Fatalf("summary %v", s)
		}
		started := churnNum(t, s, "started")
		if got := started + churnNum(t, s, "shed"); got < 39 || got > 41 {
			t.Errorf("started %v + shed %v, want the window's 40 slots", started, s["shed"])
		}
		if churnNum(t, s, "shed") != 0 {
			t.Errorf("shed %v below the cap", s["shed"])
		}
		if started < 38 || started > 42 {
			t.Errorf("started %v in 1 s at 40/s", started)
		}
		if ops := churnOps(t, p); float64(len(ops)) != started {
			t.Errorf("summary started %v, history has %d operations", started, len(ops))
		}
		ach := churnNum(t, s, "achieved_rate")
		if math.Abs(ach-40)/40 > 0.15 {
			t.Errorf("achieved rate %v, want 40 within 15%%", ach)
		}
		if v, err := strconv.ParseFloat(out["value"], 64); err != nil || math.Abs(v-ach) > 1e-3 {
			t.Errorf("value %q, want the achieved rate %v", out["value"], ach)
		}
		if peak := f.peak.Load(); peak > 8 {
			t.Errorf("peak in flight %d above max_inflight 8", peak)
		}
	})
}

// stalled says the host stalled the test process (the action took over
// 1.5 x its window): the slots are still all accounted for (started or
// shed, checked by the caller), but the pacing tolerance is not judged.
func stalled(t *testing.T, wall, window time.Duration) bool {
	t.Helper()
	if wall > window*3/2 {
		t.Logf("the host stalled the process: %v for a %v window; pacing not judged", wall, window)
		return true
	}
	return false
}

func TestSnapshotChurnSettlesNoProgressUsingTheWireRequest(t *testing.T) {
	noProgress := eqAnswer{out: `{"code":"no_progress","message":"snapshot stalled; repeat with the same request id","retryable":true}`, code: 1}
	otherUnknown := chunkErr("outcome_unknown", "lost")
	for _, tc := range []struct {
		name    string
		answers []eqAnswer
		want    string
	}{
		{"settled", append(slices.Repeat([]eqAnswer{noProgress}, 7), eqAnswer{out: `{}`}), tr.OutcomeOK},
		{"exhausted", slices.Repeat([]eqAnswer{noProgress}, 30), "unknown/no_progress"},
		{"different_unknown", []eqAnswer{noProgress, otherUnknown}, "unknown/outcome_unknown"},
		{"generic_unknown", []eqAnswer{otherUnknown}, "unknown/outcome_unknown"},
		{"text_only", []eqAnswer{{out: "no_progress: snapshot stalled", code: 1}}, tr.OutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				run := runEq(t, v3SnapshotChurn, eqCase{
					params: map[string]string{"step": "2x", "volumes": "v1", "source": "snapshot",
						"duration": "10ms", "rate": "1", "max_inflight": "1"},
					rules: []eqRule{{match: "ops chunk snapshot ", answers: tc.answers}},
				}, true)
				if run.err != nil {
					t.Fatal(run.err)
				}
				var calls []string
				for _, cmd := range run.calls {
					if strings.Contains(cmd, "ops chunk snapshot ") {
						calls = append(calls, cmd)
					}
				}
				if len(calls) != len(tc.answers) || !strings.Contains(calls[0], "--request-id v1-churn-") {
					t.Fatalf("want %d calls with a wire request ID, got %q", len(tc.answers), calls)
				}
				for _, command := range calls[1:] {
					if command != calls[0] {
						t.Fatalf("replay changed the wire request: %q", calls)
					}
				}
				var request any
				attempts := 0
				for _, rec := range run.records {
					if rec.Kind == tr.HistoryInvoke && rec.Verb == "snapshot" {
						attempts++
						if attempts == 1 {
							request = rec.Args["request"]
						}
						if request == nil || rec.Args["request"] != request || rec.Args["attempt"] != float64(attempts) {
							t.Fatalf("unbound snapshot attempt %d: %+v", attempts, rec)
						}
					}
					if rec.Verb == "load_summary" && rec.Kind == tr.HistoryObserve {
						if rec.Result["started"] != float64(1) || rec.Result["completed"] != float64(1) {
							t.Fatalf("replays must not inflate the load: %v", rec.Result)
						}

						snapshot := rec.Result["by_outcome"].(map[string]any)["snapshot"].(map[string]any)
						if snapshot[tc.want] != float64(1) || len(snapshot) != 1 {
							t.Fatalf("wanted settled summary %s, got %v", tc.want, snapshot)
						}
					}
				}
				if attempts != len(tc.answers) {
					t.Fatalf("want %d attempts in history, got %d", len(tc.answers), attempts)
				}
				if elapsed := time.Since(start); tc.name == "exhausted" && elapsed != 5*time.Minute {
					t.Fatalf("replay stopped after %v, want 5m", elapsed)
				}
			})
		})
	}
}

// rate_factor scales the given rate inside the action (the 2x step passes
// the baseline's rate and factor 2: no arithmetic in the scenario).
func TestSnapshotChurnRateFactorDoublesTheRate(t *testing.T) {
	f := &churnFake{latency: 10 * time.Millisecond}
	actx, p := churnCtx(t, f)
	t0 := time.Now()
	if _, err := churnRun(t, actx, map[string]string{"step": "2x", "volumes": "v1 tgt", "duration": "1s", "rate": "15", "rate_factor": "2", "max_inflight": "8"}); err != nil {
		t.Fatal(err)
	}
	wall := time.Since(t0)
	_ = actx.History.Close()
	s := churnSummaries(t, p)[0]
	if churnNum(t, s, "target_rate") != 30 || churnNum(t, s, "rate") != 15 || churnNum(t, s, "rate_factor") != 2 {
		t.Fatalf("summary %v", s)
	}
	if got := churnNum(t, s, "started") + churnNum(t, s, "shed"); got < 29 || got > 31 {
		t.Errorf("started + shed %v, want the window's 30 slots", got)
	}
	if stalled(t, wall, time.Second) {
		return
	}
	if st := churnNum(t, s, "started"); st < 28 || st > 32 {
		t.Errorf("started %v in 1 s at 2 x 15/s", st)
	}
}

// The closed loop keeps at most inflight operations in flight, issued back
// to back: the peak is exactly inflight (reached, never exceeded), and
// nothing is shed.
func TestSnapshotChurnClosedLoopNeverExceedsInflight(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, n := range []int{1, 3} {
			f := &churnFake{latency: 10 * time.Millisecond}
			actx, p := churnCtx(t, f)
			if _, err := churnRun(t, actx, map[string]string{"step": "baseline", "volumes": "v1 tgt", "duration": "180ms", "inflight": strconv.Itoa(n)}); err != nil {
				t.Fatal(err)
			}
			_ = actx.History.Close()
			if peak := f.peak.Load(); int(peak) != n {
				t.Errorf("inflight %d: peak in flight %d", n, peak)
			}
			s := churnSummaries(t, p)[0]
			if s["mode"] != "inflight" || churnNum(t, s, "inflight") != float64(n) || churnNum(t, s, "shed") != 0 || s["target_rate"] != nil {
				t.Errorf("inflight %d: summary %v", n, s)
			}
			// Back to back: about duration / latency operations per slot.
			if st := churnNum(t, s, "started"); st < float64(n)*15 {
				t.Errorf("inflight %d: only %v operations in 180 ms at 10 ms each", n, st)
			}
		}
	})
}

// When the in-flight cap blocks an operation's start at its time, it is
// shed (counted), never started late: the peak stays at max_inflight, and
// every slot of the window is either started or shed.
func TestSnapshotChurnShedsWhatTheCapBlocks(t *testing.T) {
	f := &churnFake{latency: 150 * time.Millisecond}
	actx, p := churnCtx(t, f)
	if _, err := churnRun(t, actx, map[string]string{"step": "1x", "volumes": "v1 tgt", "duration": "600ms", "rate": "100", "max_inflight": "2"}); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	if peak := f.peak.Load(); peak > 2 {
		t.Errorf("peak in flight %d above max_inflight 2", peak)
	}
	s := churnSummaries(t, p)[0]
	started, shed := churnNum(t, s, "started"), churnNum(t, s, "shed")
	if shed < 30 {
		t.Errorf("shed %v: the cap blocked most of 60 slots", shed)
	}
	if started+shed < 59 || started+shed > 61 {
		t.Errorf("started %v + shed %v, want the window's 60 slots", started, shed)
	}
	if ops := churnOps(t, p); float64(len(ops)) != started {
		t.Errorf("summary started %v, history has %d operations", started, len(ops))
	}
}

// A delete names only a snapshot this action created and that answered
// ok; snapshot names are unique within the run, also across two steps in
// one history, and carry the step.
func TestSnapshotChurnDeletesOnlyOkCreates(t *testing.T) {
	var creates atomic.Int32
	f := &churnFake{latency: 2 * time.Millisecond, answer: func(verb, name string, n int) (string, string) {
		if verb != "snapshot" {
			return tr.OutcomeOK, ""
		}
		switch c := creates.Add(1); {
		case c%3 == 0:
			return tr.OutcomeRefused, "snapshot_limit"
		case c%5 == 0:
			return tr.OutcomeUnknown, ""
		}
		return tr.OutcomeOK, ""
	}}
	actx, p := churnCtx(t, f)
	for _, step := range []string{"baseline", "1x"} {
		if _, err := churnRun(t, actx, map[string]string{"step": step, "volumes": "v1 tgt", "duration": "300ms", "inflight": "2"}); err != nil {
			t.Fatal(err)
		}
	}
	_ = actx.History.Close()
	okCreate := map[string]tr.HistoryRecord{} // name -> its ok completion
	seen := map[string]bool{}
	deletes := 0
	for _, o := range churnOps(t, p) {
		name := nameOf(o.inv)
		switch o.inv.Verb {
		case "snapshot":
			if seen[name] {
				t.Fatalf("snapshot name %q created twice", name)
			}
			seen[name] = true
			if !strings.Contains(name, "-baseline-") && !strings.Contains(name, "-1x-") {
				t.Errorf("name %q does not carry its step", name)
			}
			if o.comp != nil && o.comp.Outcome == tr.OutcomeOK {
				okCreate[name] = *o.comp
			}
		case "snapshot_delete":
			deletes++
			c, ok := okCreate[name]
			if !ok {
				t.Fatalf("delete of %q, which no ok create made", name)
			}
			if c.Seq >= o.inv.Seq {
				t.Fatalf("delete of %q invoked before its create answered ok", name)
			}
			if c.Volume != o.inv.Volume {
				t.Fatalf("delete of %q on %s, created on %s", name, o.inv.Volume, c.Volume)
			}
		}
	}
	if deletes == 0 || len(okCreate) == 0 {
		t.Fatalf("deletes %d, ok creates %d: nothing churned", deletes, len(okCreate))
	}
}

// A delete answering busy (layout_busy or queue_full) is re-issued, the
// same name, as the volume's next delete, until it answers ok or it has
// answered busy BUSY_BUDGET (3) times; then it is left and counted as
// delete_budget_spent. Any other answer is not re-issued.
func TestSnapshotChurnReissuesABusyDeleteWithinTheBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &churnFake{latency: time.Millisecond, answer: func(verb, name string, n int) (string, string) {
			if verb != "snapshot_delete" {
				return tr.OutcomeOK, ""
			}
			switch {
			case strings.HasSuffix(name, "-1"): // two busy, then ok
				if n <= 2 {
					return tr.OutcomeUnknown, []string{"layout_busy", "queue_full"}[n-1]
				}
			case strings.HasSuffix(name, "-2"): // busy forever: the budget spends
				return tr.OutcomeUnknown, "layout_busy"
			case strings.HasSuffix(name, "-3"): // untyped: never re-issued
				return tr.OutcomeUnknown, ""
			}
			return tr.OutcomeOK, ""
		}}
		actx, p := churnCtx(t, f)
		if _, err := churnRun(t, actx, map[string]string{"step": "baseline", "volumes": "v1", "duration": "22ms", "inflight": "1"}); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		per := map[string][]string{}
		var delOrder []string
		for _, o := range churnOps(t, p) {
			if o.inv.Verb == "snapshot_delete" {
				n := nameOf(o.inv)
				suffix := n[strings.LastIndex(n, "-"):]
				per[suffix] = append(per[suffix], codeOfRec(o.comp)+"|"+o.comp.Outcome)
				delOrder = append(delOrder, suffix)
			}
		}
		if got := strings.Join(per["-1"], " "); got != "layout_busy|unknown queue_full|unknown |ok" {
			t.Errorf("deletes of #1: %s", got)
		}
		if got := len(per["-2"]); got != churnBusyBudget {
			t.Errorf("deletes of #2 (always busy): %d, want the budget %d", got, churnBusyBudget)
		}
		if got := len(per["-3"]); got != 1 {
			t.Errorf("deletes of #3 (untyped unknown): %d, want 1", got)
		}
		// The judge's rule: after a busy answer the volume's next delete names the same snapshot.
		if len(delOrder) < 7 || strings.Join(delOrder[:7], " ") != "-1 -1 -1 -2 -2 -2 -3" {
			t.Fatalf("delete order %v: a busy delete not re-issued next", delOrder)
		}
		s := churnSummaries(t, p)[0]
		if churnNum(t, s, "delete_budget_spent") != 1 {
			t.Errorf("delete_budget_spent %v, want 1", s["delete_budget_spent"])
		}
	})
}

// busy_clear_s_max is the storm's REFUSALS measure on the typed codes: per
// volume, operations in invoke order, a run of busy answers (layout_busy,
// queue_full) from the first one's invoke to the last one's completion,
// any other answer ending the run; the longest run, in seconds, computed
// from the history's own records. With no busy answer it is 0.
func TestSnapshotChurnBusyClearFromTheHistory(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		script := func(verb, name string, n int) (string, string) {
			if verb == "snapshot_delete" && strings.HasSuffix(name, "-1") && n <= 2 {
				return tr.OutcomeUnknown, "layout_busy"
			}
			if verb == "snapshot_delete" && strings.HasSuffix(name, "-3") && n == 1 {
				return tr.OutcomeUnknown, "queue_full"
			}
			return tr.OutcomeOK, ""
		}
		for _, c := range []struct {
			name   string
			answer func(string, string, int) (string, string)
		}{{"scripted", script}, {"no busy", nil}} {
			f := &churnFake{latency: 15 * time.Millisecond, answer: c.answer}
			actx, p := churnCtx(t, f)
			if _, err := churnRun(t, actx, map[string]string{"step": "baseline", "volumes": "v1", "duration": "250ms", "inflight": "1"}); err != nil {
				t.Fatal(err)
			}
			_ = actx.History.Close()
			ops := churnOps(t, p)
			sort.Slice(ops, func(i, j int) bool { return ops[i].inv.MonoNs < ops[j].inv.MonoNs })
			var want, start int64
			in := false
			for _, o := range ops {
				if o.comp != nil && (codeOfRec(o.comp) == "layout_busy" || codeOfRec(o.comp) == "queue_full") {
					if !in {
						start, in = o.inv.MonoNs, true
					}
					if d := o.comp.MonoNs - start; d > want {
						want = d
					}
				} else {
					in = false
				}
			}
			got := churnNum(t, churnSummaries(t, p)[0], "busy_clear_s_max")
			if math.Abs(got-float64(want)/1e9) > 1e-6 {
				t.Errorf("%s: busy_clear_s_max %v, the history's %v", c.name, got, float64(want)/1e9)
			}
			if c.answer == nil && got != 0 {
				t.Errorf("no busy answer: busy_clear_s_max %v", got)
			}
			if c.answer != nil && got < 0.025 {
				t.Errorf("two busy answers of 15 ms each: busy_clear_s_max %v", got)
			}
		}
	})
}

// One load_summary per run with every field the scenario and the judge's
// readers need; by_outcome counts each completion by verb and outcome (and
// code), and they add up to completed.
func TestSnapshotChurnSummaryFields(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const duration = 70 * time.Millisecond
		f := &churnFake{latency: 3 * time.Millisecond, answer: func(verb, name string, n int) (string, string) {
			if verb == "snapshot" && strings.HasSuffix(name, "0") {
				return tr.OutcomeRefused, "snapshot_limit"
			}
			return tr.OutcomeOK, ""
		}}
		actx, p := churnCtx(t, f)
		if _, err := churnRun(t, actx, map[string]string{"step": "baseline", "volumes": "v1 tgt", "duration": duration.String(), "inflight": "1"}); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		s := churnSummaries(t, p)[0]
		for _, k := range []string{"step", "mode", "target_rate", "achieved_rate", "started", "completed", "by_outcome", "shed", "busy_clear_s_max",
			"delete_budget_spent", "volumes", "duration_seconds", "name_prefix"} {
			if _, ok := s[k]; !ok {
				t.Errorf("load_summary has no %s: %v", k, s)
			}
		}
		if s["step"] != "baseline" {
			t.Errorf("step %v", s["step"])
		}
		if vs, _ := s["volumes"].([]any); len(vs) != 2 {
			t.Errorf("volumes %v", s["volumes"])
		}
		by, ok := s["by_outcome"].(map[string]any)
		if !ok {
			t.Fatalf("by_outcome %#v", s["by_outcome"])
		}
		want := map[string]map[string]float64{}
		completed := 0.0
		for _, o := range churnOps(t, p) {
			if o.comp == nil {
				continue
			}
			k := o.comp.Outcome
			if c := codeOfRec(o.comp); c != "" {
				k += "/" + c
			}
			if want[o.inv.Verb] == nil {
				want[o.inv.Verb] = map[string]float64{}
			}
			want[o.inv.Verb][k]++
			completed++
		}
		if want["snapshot"]["refused/snapshot_limit"] == 0 {
			t.Fatal("the seeded snapshot_limit answers did not happen")
		}
		if fmt.Sprint(by) != fmt.Sprint(map[string]any{"snapshot": churnAny(want["snapshot"]), "snapshot_delete": churnAny(want["snapshot_delete"])}) {
			t.Errorf("by_outcome %v, the history's %v", by, want)
		}
		if churnNum(t, s, "completed") != completed {
			t.Errorf("completed %v, the history's %v", s["completed"], completed)
		}
		if d := churnNum(t, s, "duration_seconds"); d != duration.Seconds() {
			t.Errorf("duration_seconds %v", d)
		}
		if a := churnNum(t, s, "achieved_rate"); math.Abs(a-completed/duration.Seconds()) > 1e-3 {
			t.Errorf("achieved_rate %v, want completed / duration %v", a, completed/duration.Seconds())
		}
	})
}

func churnAny(m map[string]float64) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// A runner error of an operation (never a product answer) stops the churn;
// the summary is still written, and the action answers the error.
func TestSnapshotChurnStopsAtARunnerError(t *testing.T) {
	f := &churnFake{latency: time.Millisecond, fail: "v3_op_snapshot"}
	actx, p := churnCtx(t, f)
	if _, err := churnRun(t, actx, map[string]string{"step": "baseline", "volumes": "v1", "duration": "5s", "inflight": "1"}); err == nil {
		t.Fatal("a runner error was not answered")
	}
	_ = actx.History.Close()
	if n := len(churnSummaries(t, p)); n != 1 {
		t.Fatalf("%d load_summary records after a runner error, want 1", n)
	}
}

// Red controls: every malformed parameter set is refused and records
// nothing; without a history there is nothing to record into.
func TestSnapshotChurnRefusesBadParams(t *testing.T) {
	f := &churnFake{}
	actx, p := churnCtx(t, f)
	base := map[string]string{"step": "1x", "volumes": "v1", "duration": "1s", "rate": "5", "max_inflight": "4"}
	for name, over := range map[string]map[string]string{
		"both modes":            {"inflight": "1"},
		"neither mode":          {"rate": "-", "max_inflight": "-"},
		"rate zero":             {"rate": "0"},
		"rate not a number":     {"rate": "fast"},
		"rate infinite":         {"rate": "Inf"},
		"rate without its cap":  {"max_inflight": "-"},
		"cap zero":              {"max_inflight": "0"},
		"factor zero":           {"rate_factor": "0"},
		"factor in closed loop": {"rate": "-", "max_inflight": "-", "inflight": "1", "rate_factor": "2"},
		"cap in closed loop":    {"rate": "-", "inflight": "1"},
		"inflight zero":         {"rate": "-", "max_inflight": "-", "inflight": "0"},
		"unknown step":          {"step": "10x"},
		"no volumes":            {"volumes": ""},
		"unknown volume":        {"volumes": "v1 nosuch"},
		"repeated volume":       {"volumes": "v1 v1"},
		"no duration":           {"duration": "-"},
		"bad duration":          {"duration": "soon"},
		"duration past the cap": {"duration": "200h"},
	} {
		params := map[string]string{}
		for k, v := range base {
			params[k] = v
		}
		for k, v := range over {
			if v == "-" {
				delete(params, k)
			} else {
				params[k] = v
			}
		}
		if _, err := churnRun(t, actx, params); err == nil {
			t.Errorf("%s: accepted %v", name, params)
		}
	}
	_ = actx.History.Close()
	for _, r := range historyRecords(t, p) {
		if r.Kind != tr.HistoryEnd {
			t.Fatalf("a refused churn recorded %+v", r)
		}
	}
	bare := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if _, err := v3SnapshotChurn(context.Background(), bare, tr.Action{Params: base}); err == nil {
		t.Fatal("no history: accepted")
	}
}

// The churn's busy codes and retry budget are the overload judge's
// (BUSY_CODES, BUSY_BUDGET): what it re-issues is what the judge counts.
func TestSnapshotChurnBusyRuleIsTheJudges(t *testing.T) {
	b, err := os.ReadFile("../../checkers/overload_judge.py")
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	m := regexp.MustCompile(`(?m)^BUSY_CODES = \(([^)]*)\)`).FindStringSubmatch(src)
	if m == nil {
		t.Fatal("overload_judge.py: no BUSY_CODES")
	}
	var codes []string
	for _, q := range regexp.MustCompile(`'([a-z_]+)'`).FindAllStringSubmatch(m[1], -1) {
		codes = append(codes, q[1])
	}
	if strings.Join(codes, " ") != strings.Join(churnBusyCodes, " ") {
		t.Errorf("churn busy codes %v, the judge's %v", churnBusyCodes, codes)
	}
	bb := regexp.MustCompile(`(?m)^BUSY_BUDGET = (\d+)`).FindStringSubmatch(src)
	if bb == nil || bb[1] != strconv.Itoa(churnBusyBudget) {
		t.Errorf("churn busy budget %d, the judge's %v", churnBusyBudget, bb)
	}
}

// v3_snapshot_churn is registered.
func TestSnapshotChurnIsRegistered(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	if !r.Has("v3_snapshot_churn") {
		t.Fatal("v3_snapshot_churn is not registered")
	}
}
