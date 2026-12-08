package v3block

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// capFake stands in for the typed write and cut: each call records one
// invoke and one complete, as the declared actions do (verb, op, client,
// volume; a write's args lba and round, a cut's timeout_seconds), after a
// latency of its own (by verb), and answers what answer says for the nth
// call of that verb on that volume (n from 1).
type capFake struct {
	latency map[string]time.Duration
	answer  func(verb, volume string, n int) (outcome, code string)
	fail    string // an action that answers a runner error

	mu      sync.Mutex
	calls   map[string]int  // verb+" "+volume -> calls
	cutting map[string]bool // volume -> a cut in flight
	overlap []string        // two cuts of one volume in flight at once
}

func (f *capFake) handler(name string) tr.ActionHandlerFunc {
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		if f.fail == name {
			return nil, errors.New("injected runner error")
		}
		vol := act.Params["volume"]
		var verb, op string
		args := map[string]any{}
		switch name {
		case "v3_op_write":
			verb, op = "write", "HolderInterface.Write"
			lba, err := strconv.Atoi(act.Params["lbas"])
			if err != nil {
				return nil, fmt.Errorf("fake write: lbas %q is not one lba", act.Params["lbas"])
			}
			args["lba"], args["round"] = lba, act.Params["round"]
		case "v3_op_cut":
			verb, op = "cut", "HolderInterface.Commit"
			if ts := act.Params["timeout_seconds"]; ts != "" {
				n, _ := strconv.Atoi(ts)
				args["timeout_seconds"] = n
			}
		default:
			return nil, fmt.Errorf("fake: the load called %s", name)
		}
		f.mu.Lock()
		if f.calls == nil {
			f.calls, f.cutting = map[string]int{}, map[string]bool{}
		}
		f.calls[verb+" "+vol]++
		n := f.calls[verb+" "+vol]
		if verb == "cut" {
			if f.cutting[vol] {
				f.overlap = append(f.overlap, vol)
			}
			f.cutting[vol] = true
		}
		f.mu.Unlock()
		seq, err := actx.History.Invoke(tr.HistoryRecord{Client: "c1", Op: op, Verb: verb, Volume: vol, Args: args})
		if err != nil {
			return nil, err
		}
		time.Sleep(f.latency[verb])
		outcome, code := tr.OutcomeOK, ""
		if f.answer != nil {
			outcome, code = f.answer(verb, vol, n)
		}
		res := map[string]any{}
		if code != "" {
			res["code"] = code
		}
		if verb == "cut" {
			f.mu.Lock()
			f.cutting[vol] = false
			f.mu.Unlock()
		}
		if err := actx.History.Complete(seq, outcome, res); err != nil {
			return nil, err
		}
		return map[string]string{"value": outcome}, nil
	}
}

// capCtx is a history and the two volumes of deadlineCtx (v1, tgt), with
// the load's typed operations replaced by f.
func capCtx(t *testing.T, f *capFake) (*tr.ActionContext, string) {
	t.Helper()
	actx, p := deadlineCtx(t, &fakeNode{})
	actx.Vars["run_tag"] = "t1"
	old := churnHandler
	churnHandler = f.handler
	t.Cleanup(func() { churnHandler = old })
	return actx, p
}

// capRun runs v3_capacity_load as the scenario does: through the pack's
// registry.
func capRun(t *testing.T, actx *tr.ActionContext, params map[string]string) (map[string]string, error) {
	t.Helper()
	r := tr.NewRegistry()
	RegisterPack(r)
	h, err := r.Get("v3_capacity_load")
	if err != nil {
		t.Fatalf("v3_capacity_load: %v", err)
	}
	return h.Execute(context.Background(), actx, tr.Action{Action: "v3_capacity_load", Node: "n", Params: params})
}

func capParams(over map[string]string) map[string]string {
	p := map[string]string{"step": "1x", "volumes": "v1 tgt", "lbas": "0 1024", "load_blocks": "2048", "cut_every": "2"}
	for k, v := range over {
		if v == "-" {
			delete(p, k)
		} else {
			p[k] = v
		}
	}
	return p
}

// capRec is one write or cut of the history: its invoke and its complete
// (nil when none).
type capRec struct {
	inv  tr.HistoryRecord
	comp *tr.HistoryRecord
}

func capOps(t *testing.T, p string) []capRec {
	t.Helper()
	var out []capRec
	idx := map[uint64]int{}
	for _, r := range historyRecords(t, p) {
		switch {
		case r.Kind == tr.HistoryInvoke && (r.Verb == "write" || r.Verb == "cut"):
			idx[r.Seq] = len(out)
			out = append(out, capRec{inv: r})
		case r.Kind == tr.HistoryComplete:
			if i, ok := idx[r.Of]; ok {
				c := r
				out[i].comp = &c
			}
		}
	}
	return out
}

func capSummaries(t *testing.T, p string) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryObserve && r.Verb == "load_summary" && r.Result["load"] == "capacity" {
			out = append(out, r.Result)
		}
	}
	return out
}

// storeSample records the sampler's store sample (kind store) with the
// given writable volumes, as v3_sample_resources does.
func storeSample(t *testing.T, actx *tr.ActionContext, writable int) {
	t.Helper()
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "sampler", Verb: "resource_sample",
		Result: map[string]any{"kind": "store", "tick": 1, "max_volumes": 2, "free_volumes": 0, "writable_volumes": writable, "state": "active"}}); err != nil {
		t.Fatal(err)
	}
}

// writeRound is the declared write's round pattern (product/actions.json
// v3_op_write: round): the load's rounds must pass it.
var writeRound = regexp.MustCompile(`^[A-Za-z0-9_-]{1,16}$`)

// Per volume the load writes the load's lbas in turn, one lba per write,
// and cuts after cut_every writes: write 0, write 1024, cut, write 0, ...
// Each write's round is unique, carries the load's prefix and passes the
// declared write's round pattern. The closed loop at inflight 1 issues
// them back to back, volumes in turn. One load_summary (load capacity)
// with churn's fields, by_outcome per verb; the value is the achieved
// rate.
func TestCapacityLoadWritesThenCutsPerVolume(t *testing.T) {
	f := &capFake{latency: map[string]time.Duration{"write": 2 * time.Millisecond, "cut": 4 * time.Millisecond}}
	actx, p := capCtx(t, f)
	out, err := capRun(t, actx, capParams(map[string]string{"step": "baseline", "duration": "300ms", "inflight": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	ops := capOps(t, p)
	if len(ops) < 20 {
		t.Fatalf("%d operations in 300 ms back to back", len(ops))
	}
	per := map[string][]string{}
	rounds := map[string]bool{}
	prefix := ""
	for _, o := range ops {
		if o.comp == nil {
			t.Fatalf("seq %d never completed", o.inv.Seq)
		}
		if o.inv.Volume != "v1" && o.inv.Volume != "tgt" {
			t.Fatalf("an operation on %q", o.inv.Volume)
		}
		step := o.inv.Verb
		if o.inv.Verb == "write" {
			step = fmt.Sprintf("w%v", o.inv.Args["lba"])
			r, _ := o.inv.Args["round"].(string)
			if !writeRound.MatchString(r) || rounds[r] {
				t.Fatalf("write round %q: not the declared pattern, or repeated", r)
			}
			rounds[r] = true
			if prefix == "" {
				prefix = r[:strings.LastIndexByte(r, '-')+1]
			}
			if prefix == "" || !strings.HasPrefix(r, prefix) {
				t.Fatalf("write round %q: no load prefix (%q)", r, prefix)
			}
		}
		per[o.inv.Volume] = append(per[o.inv.Volume], step)
	}
	want := []string{"w0", "w1024", "cut"}
	for vol, seq := range per {
		for i, s := range seq {
			if s != want[i%3] {
				t.Fatalf("%s: operation %d is %s, want %s (sequence %v)", vol, i, s, want[i%3], seq)
			}
		}
	}
	if len(per["v1"]) == 0 || len(per["tgt"]) == 0 {
		t.Fatalf("volumes not in turn: %v", per)
	}
	sums := capSummaries(t, p)
	if len(sums) != 1 {
		t.Fatalf("%d capacity load_summary records, want 1", len(sums))
	}
	s := sums[0]
	if s["step"] != "baseline" || s["mode"] != "inflight" || churnNum(t, s, "started") != float64(len(ops)) || churnNum(t, s, "cut_every") != 2 {
		t.Errorf("summary %v", s)
	}
	by, _ := s["by_outcome"].(map[string]any)
	w, _ := by["write"].(map[string]any)
	c, _ := by["cut"].(map[string]any)
	if w["ok"] == nil || c["ok"] == nil {
		t.Errorf("by_outcome %v: want write ok and cut ok", by)
	}
	if s["full"] != nil {
		t.Errorf("full %v in a run with no until", s["full"])
	}
	ach := churnNum(t, s, "achieved_rate")
	if v, err := strconv.ParseFloat(out["value"], 64); err != nil || v-ach > 1e-3 || ach-v > 1e-3 {
		t.Errorf("value %q, want the achieved rate %v", out["value"], ach)
	}
}

// One cut in flight per volume; the writes go on while it runs (the WAL
// serves them): with slow cuts, never two cuts of one volume at once, and
// writes of a volume are invoked between its cut's invoke and complete.
// cut_timeout_seconds is the cut's timeout_seconds.
func TestCapacityLoadOneCutInFlightPerVolume(t *testing.T) {
	f := &capFake{latency: map[string]time.Duration{"write": 2 * time.Millisecond, "cut": 120 * time.Millisecond}}
	actx, p := capCtx(t, f)
	if _, err := capRun(t, actx, capParams(map[string]string{"duration": "600ms", "rate": "80", "max_inflight": "32", "cut_timeout_seconds": "45"})); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	if len(f.overlap) > 0 {
		t.Fatalf("two cuts of one volume in flight at once: %v", f.overlap)
	}
	ops := capOps(t, p)
	during := 0
	cuts := 0
	for _, c := range ops {
		if c.inv.Verb != "cut" || c.comp == nil {
			continue
		}
		cuts++
		if c.inv.Args["timeout_seconds"] != float64(45) {
			t.Errorf("cut seq %d: timeout_seconds %v, want cut_timeout_seconds 45", c.inv.Seq, c.inv.Args["timeout_seconds"])
		}
		for _, w := range ops {
			if w.inv.Verb == "write" && w.inv.Volume == c.inv.Volume && w.inv.Seq > c.inv.Seq && w.inv.Seq < c.comp.Seq {
				during++
			}
		}
	}
	if cuts == 0 || during == 0 {
		t.Fatalf("%d cuts, %d writes during a cut of the same volume: the writes must go on during a cut", cuts, during)
	}
}

// min_ok N (the baseline): the window ends once every verb of the load
// (write and cut) has N ok completions, duration its cap: the baseline
// gives the judge's 2x latency bound its reference (MIN_BASELINE ok
// completions per verb) and uploads no more than it needs. The summary
// records min_ok and the achieved rate is over the window actually run.
func TestCapacityLoadMinOkEndsTheWindow(t *testing.T) {
	f := &capFake{latency: map[string]time.Duration{"write": time.Millisecond, "cut": 2 * time.Millisecond}}
	actx, p := capCtx(t, f)
	t0 := time.Now()
	if _, err := capRun(t, actx, capParams(map[string]string{"step": "baseline", "duration": "20s", "inflight": "1", "min_ok": "30"})); err != nil {
		t.Fatal(err)
	}
	wall := time.Since(t0)
	_ = actx.History.Close()
	ok := map[string]int{}
	for _, o := range capOps(t, p) {
		if o.comp != nil && o.comp.Outcome == tr.OutcomeOK {
			ok[o.inv.Verb]++
		}
	}
	if ok["write"] < 30 || ok["cut"] < 30 {
		t.Fatalf("ok completions %v, want at least 30 of each verb", ok)
	}
	if wall > 5*time.Second {
		t.Fatalf("ran %v: min_ok reached, the window did not end", wall)
	}
	s := capSummaries(t, p)[0]
	if churnNum(t, s, "min_ok") != 30 {
		t.Errorf("summary min_ok %v", s["min_ok"])
	}
	if d := churnNum(t, s, "duration_seconds"); d > wall.Seconds()+0.1 {
		t.Errorf("duration_seconds %v, want the window run (%v), not the cap", d, wall)
	}
}

// cut_first true (the load after the capacity add): each volume's first
// operation is a cut, so the judge's L4 sees every volume's next load cut
// right after the add; then the usual cycle. Without it the first
// operations are writes.
func TestCapacityLoadCutFirst(t *testing.T) {
	for _, first := range []string{"true", ""} {
		f := &capFake{latency: map[string]time.Duration{"write": time.Millisecond, "cut": 2 * time.Millisecond}}
		actx, p := capCtx(t, f)
		if _, err := capRun(t, actx, capParams(map[string]string{"duration": "300ms", "rate": "40", "max_inflight": "8", "cut_first": first})); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		seen := map[string]string{}
		for _, o := range capOps(t, p) {
			if _, ok := seen[o.inv.Volume]; !ok {
				seen[o.inv.Volume] = o.inv.Verb
			}
		}
		want := "write"
		if first == "true" {
			want = "cut"
		}
		if seen["v1"] != want || seen["tgt"] != want {
			t.Errorf("cut_first %q: first operations %v, want %s on each volume", first, seen, want)
		}
		if s := capSummaries(t, p)[0]; first == "true" && s["cut_first"] != true {
			t.Errorf("cut_first %q: summary cut_first %v", first, s["cut_first"])
		}
	}
}

// until full: the load runs until a cut of the load answers remote_full,
// then hold longer, then ends. load_summary full names the record (by cut,
// its complete's seq); operations go on after it for about hold. The
// value is "full".
func TestCapacityLoadUntilFullByARemoteFullCut(t *testing.T) {
	f := &capFake{latency: map[string]time.Duration{"write": time.Millisecond, "cut": 2 * time.Millisecond},
		answer: func(verb, vol string, n int) (string, string) {
			if verb == "cut" && vol == "tgt" && n >= 3 {
				return tr.OutcomeUnknown, "remote_full"
			}
			return tr.OutcomeOK, ""
		}}
	actx, p := capCtx(t, f)
	t0 := time.Now()
	out, err := capRun(t, actx, capParams(map[string]string{"until": "full", "hold": "1500ms", "fill_max": "20s", "rate": "60", "max_inflight": "8"}))
	if err != nil {
		t.Fatal(err)
	}
	wall := time.Since(t0)
	_ = actx.History.Close()
	if out["value"] != "full" {
		t.Errorf("value %q, want full", out["value"])
	}
	s := capSummaries(t, p)[0]
	full, _ := s["full"].(map[string]any)
	if full == nil || full["by"] != "cut" {
		t.Fatalf("full %v, want by cut", s["full"])
	}
	var first *tr.HistoryRecord
	ops := capOps(t, p)
	for _, o := range ops {
		if o.inv.Verb == "cut" && codeOfRec(o.comp) == "remote_full" && (first == nil || o.comp.Seq < first.Seq) {
			first = o.comp
		}
	}
	if first == nil || full["seq"] != float64(first.Seq) {
		t.Fatalf("full seq %v, want the first remote_full complete %+v", full["seq"], first)
	}
	last := ops[len(ops)-1].inv
	if held := float64(last.MonoNs-first.MonoNs) / 1e9; held < 1.2 {
		t.Errorf("the last operation %.2f s after the full answer, want the hold (1.5 s)", held)
	}
	if wall > 6*time.Second {
		t.Errorf("the load ran %v: past full + hold + the poll", wall)
	}
	if s["until"] != "full" || churnNum(t, s, "hold_seconds") != 1.5 {
		t.Errorf("summary until %v hold_seconds %v", s["until"], s["hold_seconds"])
	}
}

// until full by the sampler: a store sample recorded after the load's
// start with writable_volumes 0 is full; one recorded before the start,
// or one with writable volumes, is not.
func TestCapacityLoadUntilFullByAStoreSample(t *testing.T) {
	f := &capFake{latency: map[string]time.Duration{"write": time.Millisecond, "cut": time.Millisecond}}
	actx, p := capCtx(t, f)
	storeSample(t, actx, 0) // before the start: not this load's
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(300 * time.Millisecond)
		storeSample(t, actx, 3)
		time.Sleep(300 * time.Millisecond)
		storeSample(t, actx, 0)
	}()
	t0 := time.Now()
	out, err := capRun(t, actx, capParams(map[string]string{"until": "full", "hold": "500ms", "fill_max": "20s", "inflight": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	<-done
	_ = actx.History.Close()
	var want uint64 // the last store sample with no writable volume: the one after the start
	for _, r := range historyRecords(t, p) {
		if r.Kind == tr.HistoryObserve && r.Verb == "resource_sample" && r.Result["writable_volumes"] == float64(0) {
			want = r.Seq
		}
	}
	s := capSummaries(t, p)[0]
	full, _ := s["full"].(map[string]any)
	if out["value"] != "full" || full == nil || full["by"] != "store_sample" || full["seq"] != float64(want) {
		t.Fatalf("value %q full %v, want the store sample seq %d", out["value"], s["full"], want)
	}
	if fs := churnNum(t, s, "fill_seconds"); fs < 0.5 || fs > 3 {
		t.Errorf("fill_seconds %v, want about 0.6 s (the sample) plus the poll", fs)
	}
	if time.Since(t0) > 6*time.Second {
		t.Errorf("ran %v", time.Since(t0))
	}
}

// Not full by fill_max: the window ends there, no hold; full null and the
// value "not_full" (the scenario's add and after-load are skipped on it).
func TestCapacityLoadNotFullByFillMax(t *testing.T) {
	f := &capFake{latency: map[string]time.Duration{"write": time.Millisecond, "cut": time.Millisecond}}
	actx, p := capCtx(t, f)
	t0 := time.Now()
	out, err := capRun(t, actx, capParams(map[string]string{"until": "full", "hold": "30s", "fill_max": "400ms", "inflight": "1"}))
	if err != nil {
		t.Fatal(err)
	}
	wall := time.Since(t0)
	_ = actx.History.Close()
	s := capSummaries(t, p)[0]
	if out["value"] != "not_full" || s["full"] != nil || s["fill_seconds"] != nil {
		t.Fatalf("value %q full %v fill_seconds %v", out["value"], s["full"], s["fill_seconds"])
	}
	if wall > 3*time.Second {
		t.Errorf("ran %v: the hold ran without a full store", wall)
	}
}

// The rate rule is churn's: rate (recorded) wins, else measured_rate
// (this_run); rate_factor multiplies; the summary says which.
func TestCapacityLoadRateSource(t *testing.T) {
	for _, c := range []struct {
		rate, measured, factor, source string
		target                         float64
	}{
		{"20", "5", "1", "recorded", 20},
		{"", "20", "2", "this_run", 40},
	} {
		f := &capFake{latency: map[string]time.Duration{"write": time.Millisecond, "cut": time.Millisecond}}
		actx, p := capCtx(t, f)
		if _, err := capRun(t, actx, capParams(map[string]string{"duration": "200ms", "rate": c.rate, "measured_rate": c.measured, "rate_factor": c.factor, "max_inflight": "4"})); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		s := capSummaries(t, p)[0]
		if s["rate_source"] != c.source || churnNum(t, s, "target_rate") != c.target {
			t.Errorf("rate %q measured %q factor %q: rate_source %v target %v", c.rate, c.measured, c.factor, s["rate_source"], s["target_rate"])
		}
	}
}

// A runner error stops new starts; the summary is still written, then the
// error answered.
func TestCapacityLoadStopsAtARunnerError(t *testing.T) {
	f := &capFake{fail: "v3_op_cut"}
	actx, p := capCtx(t, f)
	if _, err := capRun(t, actx, capParams(map[string]string{"duration": "5s", "inflight": "1"})); err == nil {
		t.Fatal("a runner error was not answered")
	}
	_ = actx.History.Close()
	if n := len(capSummaries(t, p)); n != 1 {
		t.Fatalf("%d load_summary records after a runner error, want 1", n)
	}
}

// Red controls: every malformed parameter set is refused and records
// nothing; without a history there is nothing to record into.
func TestCapacityLoadRefusesBadParams(t *testing.T) {
	f := &capFake{}
	actx, p := capCtx(t, f)
	base := map[string]string{"duration": "1s", "rate": "5", "max_inflight": "4"}
	for name, over := range map[string]map[string]string{
		"unknown step":             {"step": "3x"},
		"no volumes":               {"volumes": ""},
		"unknown volume":           {"volumes": "v1 nosuch"},
		"repeated volume":          {"volumes": "v1 v1"},
		"no lbas":                  {"lbas": "-"},
		"lba not a number":         {"lbas": "0 x"},
		"repeated lba":             {"lbas": "0 0"},
		"lba in the probe range":   {"lbas": "0 2048"},
		"no load_blocks":           {"load_blocks": "-"},
		"no cut_every":             {"cut_every": "-"},
		"cut_every zero":           {"cut_every": "0"},
		"cut timeout not a number": {"cut_timeout_seconds": "soon"},
		"cut timeout zero":         {"cut_timeout_seconds": "0"},
		"cut_first not a bool":     {"cut_first": "yes"},
		"min_ok zero":              {"min_ok": "0"},
		"min_ok not a number":      {"min_ok": "many"},
		"min_ok with until":        {"duration": "-", "until": "full", "hold": "1s", "fill_max": "1s", "min_ok": "5"},
		"no window":                {"duration": "-"},
		"duration and until":       {"until": "full", "hold": "1s", "fill_max": "1s"},
		"until other than full":    {"duration": "-", "until": "empty", "hold": "1s", "fill_max": "1s"},
		"until without hold":       {"duration": "-", "until": "full", "fill_max": "1s"},
		"until without fill_max":   {"duration": "-", "until": "full", "hold": "1s"},
		"hold past the cap":        {"duration": "-", "until": "full", "hold": "200h", "fill_max": "1s"},
		"hold without until":       {"hold": "1s"},
		"fill_max without until":   {"fill_max": "1s"},
		"both loops":               {"inflight": "1"},
		"neither loop":             {"rate": "-", "max_inflight": "-"},
		"rate without its cap":     {"max_inflight": "-"},
	} {
		if _, err := capRun(t, actx, capParams(func() map[string]string {
			m := map[string]string{}
			for k, v := range base {
				m[k] = v
			}
			for k, v := range over {
				m[k] = v
			}
			return m
		}())); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_ = actx.History.Close()
	for _, r := range historyRecords(t, p) {
		if r.Kind != tr.HistoryEnd {
			t.Fatalf("a refused load recorded %+v", r)
		}
	}
	r := tr.NewRegistry()
	RegisterPack(r)
	h, err := r.Get("v3_capacity_load")
	if err != nil {
		t.Fatal(err)
	}
	bare := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if _, err := h.Execute(context.Background(), bare, tr.Action{Params: capParams(base)}); err == nil {
		t.Fatal("no history: accepted")
	}
}

// superviseWorker starts l.superviseLoop as a fixture-owned worker,
// registered before it starts: the fixture cancels it (and releases h, if
// given) and joins it within grace even when the test fails early.
func superviseWorker(t *testing.T, l *capLoad, node runner, e opEnv, h *heldNode) (context.CancelFunc, chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	fx := testkit.NewFixture(t)
	fx.OwnWorker(func() {
		cancel()
		if h != nil {
			h.free()
		}
	}, done, 5*time.Second)
	go func() {
		defer close(done)
		l.superviseLoop(ctx, node, e)
	}()
	return cancel, done
}

func newSuperviseLoad(actx *tr.ActionContext) *capLoad {
	l := &capLoad{actx: actx}
	l.fail = make(chan struct{})
	return l
}

// waitClosed waits, up to 5 s, for ch to close.
func waitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	ctx, stop := testkit.Deadline(t, context.Background(), 5*time.Second)
	defer stop()
	select {
	case <-ch:
	case <-ctx.Done():
		t.Fatalf("%s: not within 5 s", what)
	}
}

// supervise true: a pass of the load's unit relaunches a holder that exited
// 75 and writes the new holder back to the run's vars (the steps after the
// load see it); a holder that exited 78 is left alone. The loop runs until
// the first pass has read the exit, then is cancelled and settles at once.
func TestCapacityLoadSuperviseRelaunchesBackIntoTheRun(t *testing.T) {
	for name, c := range map[string]struct {
		status   int
		wantPID  string
		relaunch bool
	}{
		"exit 75 (fenced) is relaunched": {75, "5555", true},
		"exit 78 is not":                 {78, "4242", false},
	} {
		t.Run(name, func(t *testing.T) {
			actx, p, e := faultSetup(t)
			exited(t, actx)
			f := unitNode(exitAnswer(c.status, 10*time.Second))
			l := newSuperviseLoad(actx)
			cancel, done := superviseWorker(t, l, f, e, nil)
			wctx, stop := testkit.Deadline(t, context.Background(), 5*time.Second)
			defer stop()
			if err := testkit.Poll(wctx, 20*time.Millisecond, func(context.Context) (bool, error) {
				l.mu.Lock()
				defer l.mu.Unlock()
				return c.relaunch && vol1(t, actx).PID == "5555" || !c.relaunch && f.issued(oldExit), nil
			}); err != nil {
				t.Fatalf("the first pass did not get there: %v", err)
			}
			cancel()
			if !l.settleSupervise(done, 2*time.Second) {
				t.Fatal("the loop did not settle after its cancel")
			}
			if l.failed() {
				t.Fatalf("runner error %v", l.errs)
			}
			if v := vol1(t, actx); v.PID != c.wantPID {
				t.Errorf("the run's vars hold pid %s, want %s", v.PID, c.wantPID)
			}
			if f.issued("setsid") != c.relaunch {
				t.Errorf("relaunched %v, want %v: %v", f.issued("setsid"), c.relaunch, f.calls)
			}
			us := unitRecords(closeRecords(t, actx, p))
			if c.relaunch && (len(us) != 1 || us[0].Result["exit_status"] != float64(75)) || !c.relaunch && len(us) != 0 {
				t.Errorf("unit records %+v", us)
			}
		})
	}
}

// heldNode holds the first command containing match until it is freed, or,
// with honor, until that command's context ends: a remote command that
// hangs. life (the test's deadline) ends a hold that ignores its context.
type heldNode struct {
	runner
	match   string
	honor   bool
	life    context.Context
	release chan struct{}
	entered chan struct{}
	once    sync.Once
	freed   sync.Once
}

func newHeldNode(life context.Context, inner runner, match string, honor bool) *heldNode {
	return &heldNode{runner: inner, match: match, honor: honor, life: life, release: make(chan struct{}), entered: make(chan struct{})}
}

func (h *heldNode) free() { h.freed.Do(func() { close(h.release) }) }

func (h *heldNode) hold(ctx context.Context, cmd string) error {
	if !strings.Contains(cmd, h.match) {
		return nil
	}
	h.once.Do(func() { close(h.entered) })
	if !h.honor {
		select {
		case <-h.release:
		case <-h.life.Done():
		}
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-h.release:
		return nil
	}
}

func (h *heldNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	if err := h.hold(ctx, cmd); err != nil {
		return "", "", -1, err
	}
	return h.runner.Run(ctx, cmd)
}

func (h *heldNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	if err := h.hold(ctx, cmd); err != nil {
		return "", "", -1, err
	}
	return h.runner.RunRoot(ctx, cmd)
}

// No pass starts once the load's window has ended.
func TestCapacityLoadSuperviseStartsNoPassAfterTheWindow(t *testing.T) {
	actx, _, e := faultSetup(t)
	exited(t, actx)
	f := unitNode(exitAnswer(75, 10*time.Second))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	newSuperviseLoad(actx).superviseLoop(ctx, f, e)
	if len(f.calls) != 0 || vol1(t, actx).PID != "4242" {
		t.Errorf("a pass ran after the cancel: %v", f.calls)
	}
}

// Admission is cancellable: a pass held in a look before any launch (a
// command that honors its context) ends with the window, settled at once,
// with no launch and no runner error.
func TestCapacityLoadSuperviseHeldAdmissionEndsOnTheWindow(t *testing.T) {
	actx, _, e := faultSetup(t)
	exited(t, actx)
	life, stop := testkit.Deadline(t, context.Background(), 10*time.Second)
	defer stop()
	f := unitNode(exitAnswer(75, 10*time.Second))
	h := newHeldNode(life, f, "/proc/4242", true)
	l := newSuperviseLoad(actx)
	cancel, done := superviseWorker(t, l, h, e, h)
	waitClosed(t, h.entered, "the pass reaching the held look")
	start := time.Now()
	cancel()
	if !l.settleSupervise(done, 2*time.Second) {
		t.Fatal("a cancelled admission did not settle")
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("settled %s after the cancel", took)
	}
	if l.failed() || vol1(t, actx).PID != "4242" || f.issued("setsid") {
		t.Errorf("errors %v, pid %s, launched %v", l.errs, vol1(t, actx).PID, f.issued("setsid"))
	}
}

// The launch boundary: the window ends while the relaunch's start command
// is in flight (it honors its own context). The launch is not cut short: it
// completes, its holder is written back into the run's vars and recorded
// as unit_restart, and the pass is no runner error.
func TestCapacityLoadSuperviseLaunchInFlightSettlesPastTheWindow(t *testing.T) {
	actx, p, e := faultSetup(t)
	exited(t, actx)
	life, stop := testkit.Deadline(t, context.Background(), 10*time.Second)
	defer stop()
	f := unitNode(exitAnswer(75, 10*time.Second))
	h := newHeldNode(life, f, "setsid", true)
	l := newSuperviseLoad(actx)
	cancel, done := superviseWorker(t, l, h, e, h)
	waitClosed(t, h.entered, "the launch reaching its start command")
	cancel()
	h.free()
	if !l.settleSupervise(done, 5*time.Second) {
		t.Fatal("the launch did not settle")
	}
	if l.failed() {
		t.Fatalf("runner error %v", l.errs)
	}
	if v := vol1(t, actx); v.PID != "5555" || v.PIDStart != "200" {
		t.Errorf("the launched holder is not in the run's vars: %+v", v)
	}
	if !f.issued("/own.sh record") {
		t.Error("the launched holder's ownership was not recorded")
	}
	if us := unitRecords(closeRecords(t, actx, p)); len(us) != 1 || us[0].Result["new_pid"] != "5555" {
		t.Errorf("unit records %+v", us)
	}
}

// A launch that does not settle within superviseLaunchBound is a runner
// error even though the window has ended: its ownership is unproven.
func TestCapacityLoadSuperviseUnsettledLaunchIsARunnerError(t *testing.T) {
	old := superviseLaunchBound
	superviseLaunchBound = 200 * time.Millisecond
	defer func() { superviseLaunchBound = old }()
	actx, _, e := faultSetup(t)
	exited(t, actx)
	life, stop := testkit.Deadline(t, context.Background(), 10*time.Second)
	defer stop()
	h := newHeldNode(life, unitNode(exitAnswer(75, 10*time.Second)), "setsid", true)
	l := newSuperviseLoad(actx)
	cancel, done := superviseWorker(t, l, h, e, h)
	waitClosed(t, h.entered, "the launch reaching its start command")
	cancel()
	if !l.settleSupervise(done, 5*time.Second) {
		t.Fatal("the pass did not end after its launch bound")
	}
	if !l.failed() || !strings.Contains(strings.Join(l.errs, " "), "did not settle") {
		t.Errorf("errors %v, want the unsettled launch as a runner error", l.errs)
	}
}

// A pass held in a command that ignores its context is stuck: the settle
// answers false on its bound with a runner error, the history is latched
// (a later record is refused, so nothing judges the run), and the relaunch
// the pass makes once freed is not written back into the run's vars.
func TestCapacityLoadSuperviseStuckPassLatchesTheHistory(t *testing.T) {
	actx, _, e := faultSetup(t)
	exited(t, actx)
	life, stop := testkit.Deadline(t, context.Background(), 10*time.Second)
	defer stop()
	h := newHeldNode(life, unitNode(exitAnswer(75, 10*time.Second)), "/proc/4242", false)
	l := newSuperviseLoad(actx)
	cancel, done := superviseWorker(t, l, h, e, h)
	waitClosed(t, h.entered, "the pass reaching the held look")
	cancel()
	start := time.Now()
	if l.settleSupervise(done, 200*time.Millisecond) {
		t.Fatal("a held pass settled")
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("the settle took %s, its bound is 200ms", took)
	}
	if !l.failed() || !strings.Contains(strings.Join(l.errs, " "), "stuck") {
		t.Errorf("errors %v, want a stuck runner error", l.errs)
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "late"}); err == nil || !strings.Contains(err.Error(), "latched") {
		t.Errorf("a record after the stuck settle: %v, want the latched history's refusal", err)
	}
	h.free()
	waitClosed(t, done, "the freed pass ending")
	if pid := vol1(t, actx).PID; pid != "4242" {
		t.Errorf("a stuck pass wrote pid %s back", pid)
	}
}

func TestCapacityLoadSuperviseParam(t *testing.T) {
	base := map[string]string{"step": "1x", "volumes": "v1", "lbas": "0", "load_blocks": "8", "cut_every": "4", "duration": "10s", "inflight": "1"}
	for raw, want := range map[string]any{"": false, "false": false, "true": true, "yes": "supervise \"yes\": true or false"} {
		p := maps.Clone(base)
		if raw != "" {
			p["supervise"] = raw
		}
		c, err := capacityParse(tr.Action{Action: "v3_capacity_load", Params: p})
		switch w := want.(type) {
		case bool:
			if err != nil || c.supervise != w {
				t.Errorf("supervise %q: %v %v, want %v", raw, c.supervise, err, w)
			}
		case string:
			if err == nil || !strings.Contains(err.Error(), w) {
				t.Errorf("supervise %q: %v, want %q", raw, err, w)
			}
		}
	}
}
