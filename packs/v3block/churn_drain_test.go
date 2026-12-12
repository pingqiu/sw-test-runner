package v3block

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// The open loop's base rate: rate (the recorded baseline) when it is
// given, rate_source "recorded"; else measured_rate (this run's baseline),
// rate_source "this_run". load_summary carries the source and the base
// rate used; rate_factor multiplies either.
func TestSnapshotChurnRateSource(t *testing.T) {
	for _, c := range []struct {
		name           string
		rate, measured string
		factor         string
		source         string
		base, target   float64
	}{
		{"recorded wins over measured", "20", "5", "1", "recorded", 20, 20},
		{"recorded alone", "20", "", "2", "recorded", 20, 40},
		{"measured when nothing recorded", "", "20", "2", "this_run", 20, 40},
	} {
		f := &churnFake{latency: 2 * time.Millisecond}
		actx, p := churnCtx(t, f)
		params := map[string]string{"step": "1x", "volumes": "v1", "duration": "200ms", "rate": c.rate, "measured_rate": c.measured, "rate_factor": c.factor, "max_inflight": "4"}
		if _, err := churnRun(t, actx, params); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		_ = actx.History.Close()
		s := churnSummaries(t, p)[0]
		if s["rate_source"] != c.source || churnNum(t, s, "base_rate") != c.base || churnNum(t, s, "target_rate") != c.target {
			t.Errorf("%s: summary rate_source %v base_rate %v target_rate %v, want %s %v %v", c.name, s["rate_source"], s["base_rate"], s["target_rate"], c.source, c.base, c.target)
		}
	}
}

// Red controls of the base rate: both empty, an unparsable recorded rate
// (never a silent fall back to the measured one), an unparsable measured
// rate, and a measured rate in the closed loop are refused.
func TestSnapshotChurnRateSourceRefusals(t *testing.T) {
	f := &churnFake{}
	actx, p := churnCtx(t, f)
	for name, params := range map[string]map[string]string{
		"both empty":              {"rate": "", "measured_rate": "", "max_inflight": "4"},
		"recorded unparsable":     {"rate": "fast", "measured_rate": "5", "max_inflight": "4"},
		"measured unparsable":     {"rate": "", "measured_rate": "abc", "max_inflight": "4"},
		"measured zero":           {"rate": "", "measured_rate": "0", "max_inflight": "4"},
		"measured in closed loop": {"inflight": "1", "measured_rate": "5"},
	} {
		params["step"], params["volumes"], params["duration"] = "1x", "v1", "1s"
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
}

func drainSummaries(t *testing.T, p string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryObserve && r.Verb == "drain_summary" {
			out = append(out, r.Result)
		}
	}
	return out
}

// intentLikeTheJudge walks a volume's snapshot deletes invoked after seq
// from as the overload judge's L4 "no intent left" does: the first delete,
// re-issued under the same name while it answers busy; "ok", "spent"
// (BUSY_BUDGET busy answers) or "unknown: <why>".
func intentLikeTheJudge(ops []churnRec, vol string, from uint64) string {
	var dels []churnRec
	for _, o := range ops {
		if o.inv.Verb == "snapshot_delete" && o.inv.Volume == vol && o.inv.Seq > from {
			dels = append(dels, o)
		}
	}
	if len(dels) == 0 {
		return "unknown: no delete"
	}
	name, busy := nameOf(dels[0].inv), 0
	for k, d := range dels {
		if k > 0 && nameOf(d.inv) != name {
			return "unknown: a busy delete not re-issued"
		}
		if d.comp != nil && d.comp.Outcome == tr.OutcomeOK {
			return "ok"
		}
		if c := codeOfRec(d.comp); c == "layout_busy" || c == "queue_full" {
			busy++
			if busy >= churnBusyBudget {
				return "spent"
			}
			continue
		}
		return "unknown: neither ok nor busy"
	}
	return "unknown: busy and no retry"
}

// mode drain, after a step's stop record: per volume, every snapshot that
// step's churn created ok and did not delete ok is deleted, one delete in
// flight per volume, a busy delete re-issued under the same name within
// BUSY_BUDGET (then counted and the next one taken). One drain_summary.
// Each volume's first delete after the anchor resolves as the judge's L4
// reads it.
func TestSnapshotChurnDrainWithholdsDeleteWhenListingIsUnreadable(t *testing.T) {
	const prefix = "churn-t1-2x-1"
	const name = prefix + "-1"
	result := runEq(t, func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		history := actx.History
		seq, err := history.Invoke(tr.HistoryRecord{Op: "SnapshotRemoval.Commit", Verb: "snapshot", Volume: "v1", Args: map[string]any{"name": name}})
		if err != nil {
			return nil, err
		}
		if err := history.Complete(seq, tr.OutcomeOK, nil); err != nil {
			return nil, err
		}
		if err := history.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "load_summary",
			Result: map[string]any{"step": "2x", "load": "snapshot", "name_prefix": prefix}}); err != nil {
			return nil, err
		}
		return v3SnapshotChurn(ctx, actx, act)
	}, eqCase{
		params: map[string]string{"mode": "drain", "step": "2x", "volumes": "v1", "source": "snapshot"},
		rules: []eqRule{
			{"ops chunk show", []eqAnswer{{code: 75}}},
			{"ops chunk snapshot-delete ", []eqAnswer{{}}},
		},
	}, true)
	if result.err != nil {
		t.Fatal(result.err)
	}
	for _, cmd := range result.calls {
		if strings.Contains(cmd, "ops chunk snapshot-delete ") {
			t.Fatal("drain sent a delete without a readable listing")
		}
	}
	for _, record := range result.records {
		if record.Kind == tr.HistoryObserve && record.Verb == "delete_preflight" && record.Volume == "v1" &&
			record.Result["name"] == name && record.Result["outcome"] == "not_sent" {
			reason, _ := record.Result["reason"].(string)
			if strings.Contains(reason, "snapshot listing is unreadable") {
				return
			}
		}
	}
	t.Fatal("drain did not record that the unreadable listing withheld the delete")
}

func TestSnapshotChurnDrainSettlesAbsentNamesFromListing(t *testing.T) {
	const prefix = "churn-t1-2x-1"
	live := prefix + "-live"
	gone := prefix + "-gone"
	shown := eqAnswer{out: `{"head":{"Gen":1,"Snapshots":{"` + gone + `":{}}}}`}
	absent := eqAnswer{out: `{"head":{"Gen":2,"Snapshots":{}}}`}
	for _, tc := range []struct {
		name, createCode       string
		shows                  []eqAnswer
		wantSends              int
		wantSettled, wantSpent float64
		priorNotFound          bool
	}{
		{"typed limit excluded from candidates", "snapshot_limit", []eqAnswer{absent}, 0, 0, 0, false},
		{"unknown not found followed by absence", "", []eqAnswer{shown, absent}, 1, 1, 0, false},
		{"unknown not found but still listed", "", []eqAnswer{shown}, churnBusyBudget, 0, 1, false},
		{"unknown not found with unreadable listing", "", []eqAnswer{shown, shown, {code: 75}}, 1, 0, 0, false},
		{"earlier not found followed by absence", "", []eqAnswer{absent}, 0, 1, 0, true},
		{"earlier not found but still listed", "", []eqAnswer{shown}, churnBusyBudget, 0, 1, true},
	} {
		t.Run(tc.name, func(realTest *testing.T) {
			synctest.Test(realTest, func(t *testing.T) {
				original := churnHandler
				churnHandler = func(name string) tr.ActionHandlerFunc {
					handler := original(name)
					return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
						// Commands in this fixture are sequential. Keep the next
						// read's start strictly after the prior mutation's answer.
						// The fake clock advances without waiting on the host.
						elapsed, cancel := testkit.Deadline(realTest, ctx, time.Nanosecond)
						defer cancel()
						select {
						case <-elapsed.Done():
							if err := ctx.Err(); err != nil {
								return nil, err
							}
						}
						return handler(ctx, actx, act)
					}
				}
				defer func() { churnHandler = original }()
				result := runEq(t, func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
					h := actx.History
					for _, name := range []string{live, gone} {
						seq, err := h.Invoke(tr.HistoryRecord{Op: "SnapshotRemoval.Commit", Verb: "snapshot", Volume: "v1",
							Args: map[string]any{"name": name}})
						if err != nil {
							return nil, err
						}
						outcome, evidence := tr.OutcomeOK, map[string]any(nil)
						if name == gone {
							outcome = tr.OutcomeUnknown
							if tc.createCode != "" {
								evidence = map[string]any{"code": tc.createCode}
							}
						}
						if err := h.Complete(seq, outcome, evidence); err != nil {
							return nil, err
						}
					}
					// Keep an acknowledged leftover so the drain exercises its
					// normal ordering before handling the absent target.
					if err := h.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "load_summary",
						Result: map[string]any{"step": "2x", "load": "snapshot", "name_prefix": prefix}}); err != nil {
						return nil, err
					}
					if tc.priorNotFound {
						seq, err := h.Invoke(tr.HistoryRecord{Op: "SnapshotRemoval.DeleteSnap", Verb: "snapshot_delete", Volume: "v1",
							Args: map[string]any{"name": gone}})
						if err != nil {
							return nil, err
						}
						if err := h.Complete(seq, tr.OutcomeUnknown, map[string]any{"code": "not_found"}); err != nil {
							return nil, err
						}
					}
					return v3SnapshotChurn(ctx, actx, act)
				}, eqCase{
					params: map[string]string{"mode": "drain", "step": "2x", "volumes": "v1", "source": "snapshot"},
					rules: []eqRule{
						{"ops chunk show", tc.shows},
						{"snapshot-delete --volume v1 --name " + gone, []eqAnswer{chunkErr("not_found", "missing snapshot")}},
						{"snapshot-delete --volume v1 --name " + live, []eqAnswer{{}}},
					},
				}, true)
				if result.err != nil {
					t.Fatal(result.err)
				}
				sent := 0
				var settled, spent float64
				draining := false
				for _, r := range result.records {
					switch {
					case r.Kind == tr.HistoryObserve && r.Verb == "drain_start":
						draining = true
					case draining && r.Kind == tr.HistoryInvoke && r.Verb == "snapshot_delete" && nameOf(r) == gone:
						sent++
					case r.Kind == tr.HistoryObserve && r.Verb == "drain_summary":
						volumes := r.Result["per_volume"].(map[string]any)
						deletes := volumes["v1"].(map[string]any)["deletes"].(map[string]any)
						settled, _ = deletes["settled_absent"].(float64)
						spent, _ = r.Result["budget_spent"].(float64)
					}
				}
				if sent != tc.wantSends || settled != tc.wantSettled || spent != tc.wantSpent {
					t.Fatalf("delete requests %d, settlements %g, spent budgets %g, want %d/%g/%g",
						sent, settled, spent, tc.wantSends, tc.wantSettled, tc.wantSpent)
				}
			})
		})
	}
}

func TestSnapshotChurnDrainDeletesTheLeftovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var draining atomic.Bool
		var firstV1, firstTgt atomic.Value
		firstV1.Store("")
		firstTgt.Store("")
		f := &churnFake{latency: time.Millisecond, answer: func(verb, name string, n int) (string, string) {
			if verb != "snapshot_delete" {
				return tr.OutcomeOK, ""
			}
			if !draining.Load() {
				return tr.OutcomeUnknown, "" // the load leaves every snapshot behind
			}
			switch name {
			case firstV1.Load().(string): // the load's call was n 1: busy twice in the drain, then ok
				if n <= 3 {
					return tr.OutcomeUnknown, "layout_busy"
				}
			case firstTgt.Load().(string): // busy forever: the budget spends
				return tr.OutcomeUnknown, "queue_full"
			}
			return tr.OutcomeOK, ""
		}}
		actx, p := churnCtx(t, f)
		defer actx.History.Close()
		if _, err := churnRun(t, actx, map[string]string{"step": "1x", "volumes": "v1 tgt", "duration": "20ms", "inflight": "1"}); err != nil {
			t.Fatal(err)
		}
		// The load's leftovers per volume, in creation order.
		left := map[string][]string{}
		for _, o := range churnOpsLive(t, actx, p) {
			if o.inv.Verb == "snapshot" && o.comp != nil && o.comp.Outcome == tr.OutcomeOK {
				left[o.inv.Volume] = append(left[o.inv.Volume], nameOf(o.inv))
			}
		}
		if len(left["v1"]) < 2 || len(left["tgt"]) < 2 {
			t.Fatalf("leftovers %v: the load made too few", left)
		}
		firstV1.Store(left["v1"][0])
		firstTgt.Store(left["tgt"][0])
		draining.Store(true)
		anchor := actx.History.NextSeq()
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "load_step", Result: map[string]any{"step": "1x", "edge": "stop"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := churnRun(t, actx, map[string]string{"mode": "drain", "step": "1x", "volumes": "v1 tgt"}); err != nil {
			t.Fatal(err)
		}
		if err := actx.History.Close(); err != nil {
			t.Fatal(err)
		}
		ops := churnOps(t, p)
		okDeleted := map[string][]string{}
		var tgtFirst []string
		for _, o := range ops {
			if o.inv.Seq <= anchor {
				continue
			}
			if o.inv.Verb == "snapshot" {
				t.Fatalf("a create in the drain of volumes with leftovers: %+v", o.inv)
			}
			if o.comp != nil && o.comp.Outcome == tr.OutcomeOK {
				okDeleted[o.inv.Volume] = append(okDeleted[o.inv.Volume], nameOf(o.inv))
			}
			if nameOf(o.inv) == left["tgt"][0] {
				tgtFirst = append(tgtFirst, codeOfRec(o.comp))
			}
		}
		if strings.Join(okDeleted["v1"], " ") != strings.Join(left["v1"], " ") {
			t.Errorf("v1: deleted ok %v, leftovers %v", okDeleted["v1"], left["v1"])
		}
		if strings.Join(okDeleted["tgt"], " ") != strings.Join(left["tgt"][1:], " ") {
			t.Errorf("tgt: deleted ok %v, leftovers but the spent one %v", okDeleted["tgt"], left["tgt"][1:])
		}
		if len(tgtFirst) != churnBusyBudget {
			t.Errorf("tgt's always-busy leftover: %d deletes, want the budget %d", len(tgtFirst), churnBusyBudget)
		}
		if got := intentLikeTheJudge(ops, "v1", anchor); got != "ok" {
			t.Errorf("v1 as the judge reads it: %s", got)
		}
		if got := intentLikeTheJudge(ops, "tgt", anchor); got != "spent" {
			t.Errorf("tgt as the judge reads it: %s", got)
		}
		ds := drainSummaries(t, p)
		if len(ds) != 1 {
			t.Fatalf("%d drain_summary records, want 1", len(ds))
		}
		s := ds[0]
		if s["step"] != "1x" || churnNum(t, s, "budget_spent") != 1 {
			t.Errorf("drain_summary %v", s)
		}
		if cf, _ := s["created_for_check"].([]any); len(cf) != 0 {
			t.Errorf("created_for_check %v, want none", s["created_for_check"])
		}
		pv, _ := s["per_volume"].(map[string]any)
		v1, _ := pv["v1"].(map[string]any)
		dv1, _ := v1["deletes"].(map[string]any)
		if dv1["ok"] != float64(len(left["v1"])) || dv1["unknown/layout_busy"] != 2.0 || churnNum(t, v1, "leftovers") != float64(len(left["v1"])) {
			t.Errorf("per_volume v1 %v", v1)
		}
		tg, _ := pv["tgt"].(map[string]any)
		if dt, _ := tg["deletes"].(map[string]any); dt["unknown/queue_full"] != float64(churnBusyBudget) || churnNum(t, tg, "budget_spent") != 1 {
			t.Errorf("per_volume tgt %v", tg)
		}
	})
}

// churnOpsLive reads the history while it is still open.
func churnOpsLive(t *testing.T, actx *tr.ActionContext, p string) []churnRec {
	t.Helper()
	return churnOps(t, p)
}

// A volume with nothing left gets one create and then that snapshot's
// delete, so every volume has a delete after the anchor: here tgt (no
// churn ran on it) in the first drain, and both volumes in a second drain
// of the same step (the first cleared v1).
func TestSnapshotChurnDrainCreatesThenDeletesWhenNothingIsLeft(t *testing.T) {
	var draining atomic.Bool
	f := &churnFake{latency: time.Millisecond, answer: func(verb, name string, n int) (string, string) {
		if verb == "snapshot_delete" && !draining.Load() {
			return tr.OutcomeUnknown, "" // the load leaves v1 a leftover for sure
		}
		return tr.OutcomeOK, ""
	}}
	actx, p := churnCtx(t, f)
	if _, err := churnRun(t, actx, map[string]string{"step": "2x", "volumes": "v1", "duration": "100ms", "inflight": "1"}); err != nil {
		t.Fatal(err)
	}
	draining.Store(true)
	var anchors []uint64
	for i := 0; i < 2; i++ {
		anchors = append(anchors, actx.History.NextSeq())
		if _, err := churnRun(t, actx, map[string]string{"mode": "drain", "step": "2x", "volumes": "v1 tgt"}); err != nil {
			t.Fatal(err)
		}
	}
	end := actx.History.NextSeq()
	_ = actx.History.Close()
	ops := churnOps(t, p)
	ds := drainSummaries(t, p)
	if len(ds) != 2 {
		t.Fatalf("%d drain_summary records", len(ds))
	}
	for i, want := range [][]string{{"tgt"}, {"v1", "tgt"}} {
		cf, _ := ds[i]["created_for_check"].([]any)
		var got []string
		for _, v := range cf {
			got = append(got, v.(string))
		}
		if strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("drain %d: created_for_check %v, want %v", i+1, got, want)
		}
		hi := end
		if i == 0 {
			hi = anchors[1]
		}
		for _, vol := range want {
			var seq []string
			for _, o := range ops {
				if o.inv.Volume == vol && o.inv.Seq >= anchors[i] && o.inv.Seq < hi {
					seq = append(seq, o.inv.Verb+" "+nameOf(o.inv)+" "+o.comp.Outcome)
				}
			}
			if i == 0 && vol == "v1" {
				continue // v1 had leftovers in the first drain
			}
			if len(seq) != 2 || !strings.HasPrefix(seq[0], "snapshot ") || !strings.HasPrefix(seq[1], "snapshot_delete ") ||
				strings.Fields(seq[0])[1] != strings.Fields(seq[1])[1] {
				t.Errorf("drain %d, %s: %v, want one create then its delete", i+1, vol, seq)
			}
			if got := intentLikeTheJudge(ops, vol, anchors[i]); got != "ok" {
				t.Errorf("drain %d, %s as the judge reads it: %s", i+1, vol, got)
			}
		}
	}
	// Names stay unique across the load and both drains.
	seen := map[string]bool{}
	for _, o := range ops {
		if o.inv.Verb == "snapshot" {
			if seen[nameOf(o.inv)] {
				t.Fatalf("name %q created twice", nameOf(o.inv))
			}
			seen[nameOf(o.inv)] = true
		}
	}
}

// Red controls of the drain: no churn of that step in the history, a load
// parameter on a drain, no volumes, an unknown mode.
func TestSnapshotChurnDrainRefusals(t *testing.T) {
	f := &churnFake{}
	actx, p := churnCtx(t, f)
	for name, params := range map[string]map[string]string{
		"no churn of the step": {"mode": "drain", "step": "baseline", "volumes": "v1"},
		"a load param":         {"mode": "drain", "step": "baseline", "volumes": "v1", "inflight": "1"},
		"a duration":           {"mode": "drain", "step": "baseline", "volumes": "v1", "duration": "1s"},
		"no volumes":           {"mode": "drain", "step": "baseline", "volumes": ""},
		"unknown mode":         {"mode": "flush", "step": "baseline", "volumes": "v1", "duration": "1s", "inflight": "1"},
	} {
		if _, err := churnRun(t, actx, params); err == nil {
			t.Errorf("%s: accepted %v", name, params)
		}
	}
	_ = actx.History.Close()
	for _, r := range historyRecords(t, p) {
		if r.Kind != tr.HistoryEnd {
			t.Fatalf("a refused drain recorded %+v", r)
		}
	}
}

// A holder that answers a delete busy until its cleaning has run (here:
// for 500 ms after the first delete of that name), then ok. The drain
// waits retry_interval (at least 1 s) between re-issues, so the re-issue
// lands after the clean and answers ok; re-issued back to back, its three
// busy answers arrive within milliseconds and the budget is spent. The
// interval is recorded in drain_summary.
func TestSnapshotChurnDrainWaitsBetweenBusyReissues(t *testing.T) {
	var draining atomic.Bool
	var mu sync.Mutex
	first := map[string]time.Time{}
	f := &churnFake{latency: time.Millisecond, answer: func(verb, name string, n int) (string, string) {
		if verb != "snapshot_delete" {
			return tr.OutcomeOK, ""
		}
		if !draining.Load() {
			return tr.OutcomeUnknown, "" // the load leaves its snapshots behind
		}
		mu.Lock()
		defer mu.Unlock()
		t0, ok := first[name]
		if !ok {
			t0 = time.Now()
			first[name] = t0
		}
		if time.Since(t0) < 500*time.Millisecond {
			return tr.OutcomeUnknown, "layout_busy"
		}
		return tr.OutcomeOK, ""
	}}
	actx, p := churnCtx(t, f)
	if _, err := churnRun(t, actx, map[string]string{"step": "baseline", "volumes": "v1", "duration": "20ms", "inflight": "1"}); err != nil {
		t.Fatal(err)
	}
	draining.Store(true)
	anchor := actx.History.NextSeq() // the stop record's seq: the judge's anchor
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "load_step", Result: map[string]any{"step": "baseline", "edge": "stop"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := churnRun(t, actx, map[string]string{"mode": "drain", "step": "baseline", "volumes": "v1"}); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	ops := churnOps(t, p)
	if got := intentLikeTheJudge(ops, "v1", anchor); got != "ok" {
		t.Errorf("v1 as the judge reads it: %s (a busy delete re-issued before the holder cleaned)", got)
	}
	var prev int64
	for _, o := range ops {
		if o.inv.Seq < anchor || o.inv.Verb != "snapshot_delete" {
			continue
		}
		if prev != 0 && codeOfRec(o.comp) != "" && o.inv.MonoNs-prev < int64(time.Second) {
			t.Errorf("a busy delete re-issued %v after the last answer, under the 1 s interval", time.Duration(o.inv.MonoNs-prev))
		}
		prev = o.comp.MonoNs
		if o.comp.Outcome == tr.OutcomeOK {
			prev = 0
		}
	}
	s := drainSummaries(t, p)[0]
	if churnNum(t, s, "retry_interval_seconds") != 1 || churnNum(t, s, "budget_spent") != 0 {
		t.Errorf("drain_summary %v", s)
	}
}

// retry_interval belongs to the drain, at least 1 s, at most the cap:
// below, malformed, above, or on a load is refused, recording nothing.
func TestSnapshotChurnDrainRetryIntervalRefusals(t *testing.T) {
	f := &churnFake{latency: time.Millisecond}
	actx, p := churnCtx(t, f)
	if _, err := churnRun(t, actx, map[string]string{"step": "1x", "volumes": "v1", "duration": "20ms", "inflight": "1"}); err != nil {
		t.Fatal(err)
	}
	from := actx.History.NextSeq()
	for name, params := range map[string]map[string]string{
		"below 1 s":   {"mode": "drain", "step": "1x", "volumes": "v1", "retry_interval": "500ms"},
		"malformed":   {"mode": "drain", "step": "1x", "volumes": "v1", "retry_interval": "soon"},
		"above cap":   {"mode": "drain", "step": "1x", "volumes": "v1", "retry_interval": "10m"},
		"on the load": {"step": "1x", "volumes": "v1", "duration": "20ms", "inflight": "1", "retry_interval": "2s"},
	} {
		if _, err := churnRun(t, actx, params); err == nil {
			t.Errorf("%s: accepted %v", name, params)
		}
	}
	_ = actx.History.Close()
	for _, r := range historyRecords(t, p) {
		if r.Seq >= from && r.Kind != tr.HistoryEnd {
			t.Fatalf("a refused drain recorded %+v", r)
		}
	}
}

// A create that answered unknown may exist on the holder: the drain
// deletes it by name too. A delete answering not_found settles the name
// (counted under its code, never re-issued). Each volume's first delete
// after the anchor is a snapshot known to exist (a leftover whose create
// answered ok, or the check create when there is none), so a not_found
// never stands as the judge's L4 evidence ("neither ok nor busy" there is
// UNKNOWN).
func TestSnapshotChurnDrainDeletesUnknownCreatesKnownOkFirst(t *testing.T) {
	for _, c := range []struct {
		name    string
		okEvery int // a create answers ok when its count on its volume is a multiple; 0: never
	}{{"mixed leftovers", 2}, {"only unknown creates", 0}} {
		var draining atomic.Bool
		var mu sync.Mutex
		createAns := map[string]string{}
		landed := map[string]bool{} // of the unknown creates, every other one landed
		creates := map[string]int{} // per volume: each volume's first create answers unknown
		unknowns := 0
		f := &churnFake{latency: time.Millisecond, answerOn: func(verb, vol, name string, n int) (string, string) {
			mu.Lock()
			defer mu.Unlock()
			if verb == "snapshot" {
				if draining.Load() {
					createAns[name] = tr.OutcomeOK
					return tr.OutcomeOK, ""
				}
				creates[vol]++
				if c.okEvery > 0 && creates[vol]%c.okEvery == 0 {
					createAns[name] = tr.OutcomeOK
					return tr.OutcomeOK, ""
				}
				createAns[name] = tr.OutcomeUnknown
				unknowns++
				landed[name] = unknowns%2 == 0
				return tr.OutcomeUnknown, ""
			}
			if !draining.Load() {
				return tr.OutcomeUnknown, ""
			}
			if createAns[name] == tr.OutcomeUnknown && !landed[name] {
				return tr.OutcomeRefused, "not_found"
			}
			return tr.OutcomeOK, ""
		}}
		// The premise: every volume made two creates (its first answered
		// unknown, its second ok when okEvery is 2). A 60 ms load on a slow
		// host can end before a volume's second turn, and the drain reads
		// only the last load's leftovers, so the setup starts over on a fresh
		// history with a twice longer load until the premise holds (bounded).
		var actx *tr.ActionContext
		var p string
		for dur := 60 * time.Millisecond; ; dur *= 2 {
			mu.Lock()
			createAns, landed, creates, unknowns = map[string]string{}, map[string]bool{}, map[string]int{}, 0
			mu.Unlock()
			f.mu.Lock()
			f.calls = nil
			f.mu.Unlock()
			actx, p = churnCtx(t, f)
			if _, err := churnRun(t, actx, map[string]string{"step": "1x", "volumes": "v1 tgt", "duration": dur.String(), "inflight": "1"}); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			built := creates["v1"] >= 2 && creates["tgt"] >= 2
			mu.Unlock()
			if built {
				break
			}
			_ = actx.History.Close()
			t.Logf("%s: setup: a %v load made creates %v; again on a fresh history", c.name, dur, creates)
			if dur >= 8*time.Second {
				t.Fatalf("%s: setup: a %v load made creates %v, want 2 on each volume", c.name, dur, creates)
			}
		}
		draining.Store(true)
		anchor := actx.History.NextSeq() // the stop record's seq: the judge's anchor
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "load_step", Result: map[string]any{"step": "1x", "edge": "stop"}}); err != nil {
			t.Fatal(err)
		}
		if _, err := churnRun(t, actx, map[string]string{"mode": "drain", "step": "1x", "volumes": "v1 tgt"}); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		ops := churnOps(t, p)
		unknownLeft := map[string]map[string]bool{}
		for _, o := range ops {
			if o.inv.Seq < anchor && o.inv.Verb == "snapshot" && o.comp.Outcome == tr.OutcomeUnknown {
				if unknownLeft[o.inv.Volume] == nil {
					unknownLeft[o.inv.Volume] = map[string]bool{}
				}
				unknownLeft[o.inv.Volume][nameOf(o.inv)] = true
			}
		}
		notFound := 0
		for _, vol := range []string{"v1", "tgt"} {
			if len(unknownLeft[vol]) == 0 {
				t.Fatalf("%s: %s made no unknown create", c.name, vol)
			}
			firstDel := ""
			deleted := map[string]int{}
			for _, o := range ops {
				if o.inv.Seq < anchor || o.inv.Volume != vol || o.inv.Verb != "snapshot_delete" {
					continue
				}
				n := nameOf(o.inv)
				if firstDel == "" {
					firstDel = n
				}
				deleted[n]++
				if codeOfRec(o.comp) == "not_found" {
					notFound++
				}
			}
			mu.Lock()
			firstAns := createAns[firstDel]
			mu.Unlock()
			if firstAns != tr.OutcomeOK {
				t.Errorf("%s, %s: the first delete after the anchor names %q, whose create answered %q", c.name, vol, firstDel, firstAns)
			}
			for n := range unknownLeft[vol] {
				if deleted[n] != 1 {
					t.Errorf("%s, %s: unknown create %q deleted %d times, want once", c.name, vol, n, deleted[n])
				}
			}
			if got := intentLikeTheJudge(ops, vol, anchor); got != "ok" {
				t.Errorf("%s, %s as the judge reads it: %s", c.name, vol, got)
			}
		}
		if notFound == 0 {
			t.Fatalf("%s: no not_found answer seeded", c.name)
		}
		s := drainSummaries(t, p)[0]
		sum := 0.0
		pv, _ := s["per_volume"].(map[string]any)
		for _, vol := range []string{"v1", "tgt"} {
			v, _ := pv[vol].(map[string]any)
			d, _ := v["deletes"].(map[string]any)
			n, _ := d["refused/not_found"].(float64)
			sum += n
			if churnNum(t, v, "unknown_creates") != float64(len(unknownLeft[vol])) {
				t.Errorf("%s, %s: unknown_creates %v, want %d", c.name, vol, v["unknown_creates"], len(unknownLeft[vol]))
			}
		}
		if sum != float64(notFound) || churnNum(t, s, "budget_spent") != 0 {
			t.Errorf("%s: drain_summary not_found %v (history %d), budget_spent %v", c.name, sum, notFound, s["budget_spent"])
		}
		cf, _ := s["created_for_check"].([]any)
		if c.okEvery == 0 && len(cf) != 2 || c.okEvery != 0 && len(cf) != 0 {
			t.Errorf("%s: created_for_check %v", c.name, cf)
		}
	}
}

func TestL1DrainSelectsSnapshotLeftoverInEitherSummaryOrder(t *testing.T) {
	for _, capacityLast := range []bool{false, true} {
		name := "capacity first"
		if capacityLast {
			name = "capacity last"
		}
		t.Run(name, func(t *testing.T) {
			f := &churnFake{}
			actx, path := churnCtx(t, f)
			defer actx.History.Close()
			const snapshot = "real-churn-v1"
			seq, err := actx.History.Invoke(tr.HistoryRecord{Client: "c1", Op: "SnapshotCreation.CreateSnap", Verb: "snapshot", Volume: "v1", Args: map[string]any{"name": snapshot}})
			if err != nil {
				t.Fatal(err)
			}
			if err := actx.History.Complete(seq, tr.OutcomeOK, nil); err != nil {
				t.Fatal(err)
			}
			churn := map[string]any{"step": "baseline", "name_prefix": "real-churn", "load": "snapshot"}
			cap := map[string]any{"step": "baseline", "name_prefix": "capacity", "load": "capacity"}
			summaries := []map[string]any{cap, churn}
			if capacityLast {
				summaries = []map[string]any{churn, cap}
			}
			for _, row := range summaries {
				if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "load_summary", Result: row}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := churnRun(t, actx, map[string]string{"mode": "drain", "step": "baseline", "volumes": "v1", "source": "snapshot"}); err != nil {
				t.Fatal(err)
			}
			_ = actx.History.Close()
			for _, op := range churnOps(t, path) {
				if op.inv.Verb == "snapshot_delete" && nameOf(op.inv) == snapshot && op.comp != nil && op.comp.Outcome == tr.OutcomeOK {
					return
				}
			}
			t.Fatalf("drain did not delete the existing snapshot %q", snapshot)
		})
	}
}
