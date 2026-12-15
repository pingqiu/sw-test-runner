package v3block

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// judgeC0 is C0 as the checker (checkers/history_check.py) judges a history
// file: its verdict and findings.
func judgeC0(t *testing.T, history string) (string, []any) {
	t.Helper()
	return judgeC0With(t, history, "")
}

// judgeC0With is judgeC0 under the product description in product (its
// checks.json bounds); "" is the checker's default, the pack's own.
func judgeC0With(t *testing.T, history, product string) (string, []any) {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python: the checker cannot judge the fake run")
		}
	}
	out := filepath.Join(filepath.Dir(history), "c0.json")
	args := []string{"-I", filepath.Join("..", "..", "checkers", "history_check.py"), history, "--json", out, "--checkers", "C0"}
	if product != "" {
		args = append(args, "--product", product)
	}
	end, err := checkerEnd(t)
	if err != nil {
		t.Fatal(err)
	}
	b, err := runBounded(end, py, args...)
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("checker: killed at its bound\n%s", b)
	}
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatalf("checker: %v\n%s", err, b)
		}
	}
	if b, err = os.ReadFile(out); err != nil {
		t.Fatal(err)
	}
	var all map[string]struct {
		Verdict  string `json:"verdict"`
		Findings []any  `json:"findings"`
	}
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	return all["C0"].Verdict, all["C0"].Findings
}

// cutOp records one runner fault operation (invoke and completion) on h,
// failing the test on a history error; it returns the invocation's seq.
func cutOp(t *testing.T, h *tr.History, verb, outcome string, args map[string]any) uint64 {
	t.Helper()
	seq := cutInvoke(t, h, verb, args)
	if err := h.Complete(seq, outcome, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	return seq
}

func cutInvoke(t *testing.T, h *tr.History, verb string, args map[string]any) uint64 {
	t.Helper()
	op := "Env.NetCut"
	if verb == "fault_restore" {
		op = "Env.NetUncut"
	}
	seq, err := h.Invoke(tr.HistoryRecord{Client: "runner", Op: op, Verb: verb, Args: args})
	if err != nil {
		t.Fatal(err)
	}
	return seq
}

// probeInvokes is the history's probe invocations of vol, in order.
func probeInvokes(recs []tr.HistoryRecord, vol string) []tr.HistoryRecord {
	var out []tr.HistoryRecord
	for _, r := range recs {
		if r.Kind == tr.HistoryInvoke && r.Volume == vol && r.Args["probe"] == true {
			out = append(out, r)
		}
	}
	return out
}

// probeFixtureCtx is probeCtx with everything the series' workers use (the
// node and probe hooks, the clock's second, the history and its directory)
// owned by a testkit fixture: its teardown runs only after every worker the
// test registered has been cancelled and joined within its grace, and is
// skipped (the fixture marked stuck) when one is not.
func probeFixtureCtx(t *testing.T, f *probeFake) (*tr.ActionContext, string, *testkit.Fixture) {
	t.Helper()
	fx := testkit.NewFixture(t)
	oldN, oldH, oldS := opNode, probeHandler, probeSecond
	node := &fakeNode{}
	opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
	probeHandler, probeSecond = f.handler, 20*time.Millisecond
	p := filepath.Join(fx.Dir(), "history.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		opNode, probeHandler, probeSecond = oldN, oldH, oldS
		t.Fatal(err)
	}
	fx.Cleanup(func() {
		_ = h.Close()
		opNode, probeHandler, probeSecond = oldN, oldH, oldS
	})
	actx := &tr.ActionContext{History: h, Vars: eqBaseVars(), Log: func(string, ...interface{}) {}}
	vs := eqVolumes()
	vs[0].PID, vs[0].PIDStart = "4242", "999"
	for _, v := range vs {
		saveVolume(actx, v)
	}
	actx.Vars[specOrderVar] = "v1 tgt"
	return actx, p, fx
}

// scaledProduct is the pack's product description under dir with
// checks.json's net_cut bounds on the test's series second (probeSecond a
// second), so the judge reads the same bounds the series planned with.
func scaledProduct(t *testing.T, dir string) string {
	t.Helper()
	out := filepath.Join(dir, "product")
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatal(err)
	}
	es, err := os.ReadDir("product")
	if err != nil {
		t.Fatal(err)
	}
	scale := probeSecond.Seconds()
	for _, e := range es {
		b, err := os.ReadFile(filepath.Join("product", e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if e.Name() == "checks.json" {
			var checks map[string]any
			if err := json.Unmarshal(b, &checks); err != nil {
				t.Fatal(err)
			}
			nc, _ := checks["net_cut"].(map[string]any)
			for _, k := range []string{"serving_bound_seconds", "renewal_interval_seconds", "recovering_seconds"} {
				v, ok := nc[k].(float64)
				if !ok {
					t.Fatalf("checks.json net_cut %s: %v", k, nc[k])
				}
				nc[k] = v * scale
			}
			if b, err = json.Marshal(checks); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(out, e.Name()), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// cutRun is a cut test's two workers, each owned by the fixture before it
// starts: the series, and the restore worker that completes the heal (a
// heal handed to it on restore runs with the worker's context). stop, and
// the fixture's settlement on any other exit (a fatal wait included),
// cancels both and joins them within a bound.
type cutRun struct {
	done, restoreDone chan struct{}
	restore           chan func(context.Context)
	cancel, cancelR   context.CancelFunc
	err               error // the series' error, set before done closes
}

const cutRunGrace = 10 * time.Second

func startCutRun(fx *testkit.Fixture, actx *tr.ActionContext, params map[string]string) *cutRun {
	r := &cutRun{done: make(chan struct{}), restoreDone: make(chan struct{}), restore: make(chan func(context.Context), 1)}
	ctx, cancel := context.WithCancel(context.Background())
	rctx, cancelR := context.WithCancel(context.Background())
	r.cancel, r.cancelR = cancel, cancelR
	fx.OwnWorker(cancel, r.done, cutRunGrace)
	fx.OwnWorker(cancelR, r.restoreDone, cutRunGrace)
	go func() {
		defer close(r.restoreDone)
		select {
		case heal := <-r.restore:
			heal(rctx)
		case <-rctx.Done():
		}
	}()
	go func() {
		defer close(r.done)
		_, r.err = v3ProbeSeries(ctx, actx, tr.Action{Params: probeParams(params)})
	}()
	return r
}

// stop cancels both workers and joins each within cutRunGrace (a join that
// fails marks the fixture stuck); the series' error.
func (r *cutRun) stop(t *testing.T, fx *testkit.Fixture) error {
	t.Helper()
	r.cancel()
	r.cancelR()
	ctx, cancel := testkit.Deadline(t, context.Background(), cutRunGrace)
	defer cancel()
	if err := fx.Join(ctx, r.done); err != nil {
		return fmt.Errorf("the series did not end with its context: %w", err)
	}
	if err := fx.Join(ctx, r.restoreDone); err != nil {
		return fmt.Errorf("the restore worker did not end: %w", err)
	}
	return r.err
}

// waitSeriesOr bounds a wait in the series' own seconds (it scales with
// probeSecond); at its bound it calls fail (t.Fatalf, or t.Skipf in the
// early-timeout control), which ends the test goroutine.
func waitSeriesOr(t *testing.T, fail func(string, ...any), what string, seconds float64, cond func() bool) {
	t.Helper()
	ctx, cancel := testkit.Deadline(t, context.Background(), time.Duration(seconds*float64(probeSecond)))
	defer cancel()
	if err := testkit.Poll(ctx, 5*time.Millisecond, func(context.Context) (bool, error) { return cond(), nil }); err != nil {
		fail("timed out waiting for %s (%g series seconds): %v", what, seconds, err)
	}
}

// pauseSeries waits the given series seconds, or until ctx ends (a bounded
// poll that never succeeds); false when ctx ended first.
func pauseSeries(t *testing.T, ctx context.Context, seconds float64) bool {
	w, cancel := testkit.Deadline(t, ctx, time.Duration(seconds*float64(probeSecond)))
	defer cancel()
	_ = testkit.Poll(w, time.Millisecond, func(context.Context) (bool, error) { return false, nil })
	return ctx.Err() == nil
}

// Around host 0's cut, end to end at the scenario's ratios (every 10 s,
// bound 20 s, interval 8.7 s, recovering 60 s, on a shortened second), with
// the cut's proof taking 4 s and the heal's 2 s: the fake holder of the cut
// volume v1 answers nothing from the cut's invocation + 11.3 s (the
// earliest fence) until 3 s after the heal proven. The series must:
//
//   - plan no probe of v1 in [cut invocation + 11.3 s, cut proven + 20 s)
//     (control d, on each probe's planned_mono_ns, the invocation-anchored
//     part included);
//   - declare not_ok exactly on v1's probes invoked from the cut proven +
//     20 s until the heal's completion (a restore in flight still not_ok),
//     recovering exactly on those after it and before v1's first ok, and
//     nothing elsewhere (the bystander tgt never);
//   - keep every probe gap of each volume and verb within 2 x every
//     (COVERAGE's bound), the band's included, by its pre-band round;
//   - pass the real C0.
func TestProbeSeriesAroundTheCutEndToEnd(t *testing.T) {
	f := &probeFake{hosts: map[string]string{"v1": "host0", "tgt": "host1"}}
	actx, path, fx := probeFixtureCtx(t, f)
	// 100 ms a series second: a scheduler stall of a few hundred ms stays
	// inside COVERAGE's 2 x every (2 s here); at 40 ms one ~1 s stall broke
	// every gap.
	probeSecond = 100 * time.Millisecond
	h := actx.History
	sec := func(x float64) int64 { return int64(x * float64(probeSecond)) }
	// The heal comes about 42 series seconds after the cut.
	waitSeries := func(what string, seconds float64, cond func() bool) {
		t.Helper()
		waitSeriesOr(t, t.Fatalf, what, seconds, cond)
	}
	var run *cutRun // its restore worker completes the heal f.after starts
	bound, band, recover := sec(probeFence.boundSeconds), sec(probeFence.bandSeconds), sec(probeFence.recoverSeconds)
	var mu sync.Mutex
	fencedFrom, healedAt, fencedN, healing, lastRead := int64(-1), int64(-1), 0, false, int64(-1)
	f.during = func(_ *tr.ActionContext, name string, params map[string]string) {
		if name == "v3_op_read" && params["volume"] == "v1" {
			mu.Lock()
			lastRead = h.Now()
			mu.Unlock()
		}
	}
	f.answer = func(vol string) string {
		mu.Lock()
		defer mu.Unlock()
		now := h.Now()
		if vol == "v1" && fencedFrom >= 0 && now >= fencedFrom && (healedAt < 0 || now < healedAt+sec(3)) {
			fencedN++
			return tr.OutcomeUnknown
		}
		return tr.OutcomeOK
	}
	f.after = func(_ *tr.ActionContext, _ string, params map[string]string) {
		mu.Lock()
		start := params["volume"] == "v1" && fencedN >= 3 && !healing
		healing = healing || start
		mu.Unlock()
		if !start {
			return
		}
		seq, err := h.Invoke(tr.HistoryRecord{Client: "runner", Op: "Env.NetUncut", Verb: "fault_restore", Args: map[string]any{"fault_key": "net_cut:host0", "probe_ports": "20004"}})
		if err != nil {
			t.Error(err)
			return
		}
		run.restore <- func(ctx context.Context) {
			if !pauseSeries(t, ctx, 2) {
				return
			}
			mu.Lock()
			healedAt = h.Now()
			mu.Unlock()
			if err := h.Complete(seq, tr.OutcomeOK, map[string]any{"probe": "open"}); err != nil {
				t.Error(err)
			}
		}
	}
	run = startCutRun(fx, actx, map[string]string{"every_seconds": "10", "lbas": "1000"})
	waitSeries("probes before the cut", 50, func() bool { return f.minWrites("v1", "tgt") >= 2 })
	// The cut's phase is the worst for COVERAGE: invoked 8.2 s after a
	// round of v1 began, so the band starts 0.5 s before the round two
	// ticks later and that tick falls inside the band. Without the
	// pre-band round the read gap would be 10 + (proof - invocation) +
	// 8.7 - 0.5 = 22.2 s, above 2 x every.
	mu.Lock()
	r0 := lastRead
	mu.Unlock()
	waitSeries("the next read of v1", 30, func() bool { mu.Lock(); defer mu.Unlock(); return lastRead != r0 })
	mu.Lock()
	phase := lastRead + sec(8.2) - h.Now()
	mu.Unlock()
	time.Sleep(time.Duration(phase))
	cut := cutInvoke(t, h, "fault_apply", map[string]any{"fault_key": "net_cut:host0", "cut_set": "v1", "probe_ports": "20004"})
	mu.Lock()
	fencedFrom = h.Now() + bound - band
	mu.Unlock()
	time.Sleep(4 * probeSecond)
	if err := h.Complete(cut, tr.OutcomeOK, map[string]any{"probe": "timeout"}); err != nil {
		t.Fatal(err)
	}
	waitSeries("the heal", 120, func() bool { mu.Lock(); defer mu.Unlock(); return healedAt >= 0 })
	at := f.minWrites("v1")
	waitSeries("v1 serving after the heal", 120, func() bool { return f.minWrites("v1") >= at+4 })
	if err := run.stop(t, fx); err != nil {
		t.Fatal(err)
	}
	_ = h.Close()

	recs := historyRecords(t, path)
	var cutInv, proven, healDone int64 = -1, -1, -1
	var healSeq uint64
	restore := uint64(0)
	for _, r := range recs {
		switch {
		case r.Kind == tr.HistoryInvoke && r.Seq == cut:
			cutInv = r.MonoNs
		case r.Kind == tr.HistoryComplete && r.Of == cut:
			proven = r.MonoNs
		case r.Kind == tr.HistoryInvoke && r.Verb == "fault_restore":
			restore = r.Seq
		case r.Kind == tr.HistoryComplete && restore != 0 && r.Of == restore:
			healSeq, healDone = r.Seq, r.MonoNs
		}
	}
	if cutInv < 0 || proven < 0 || healSeq == 0 {
		t.Fatal("no cut, proof or heal in the history")
	}
	okAfter := func(seq uint64) bool { // an ok answer on v1 completed after the heal and before seq
		for _, r := range recs {
			if r.Kind == tr.HistoryComplete && r.Volume == "v1" && r.Outcome == tr.OutcomeOK && r.Seq > healSeq && r.Seq < seq {
				return true
			}
		}
		return false
	}
	counts := map[string]int{}
	for _, r := range probeInvokes(recs, "v1") {
		// Control d on the plan time: a stall between the plan and the
		// invoke may record the invoke inside the band (C0 judges that by
		// the operation's interval); the series must not decide there.
		planned, ok := r.Args["planned_mono_ns"].(float64)
		if !ok {
			t.Errorf("%s v1 seq %d: no planned_mono_ns (args %v)", r.Verb, r.Seq, r.Args)
			continue
		}
		if p := int64(planned); p >= cutInv+bound-band && p < proven+bound {
			t.Errorf("control d: %s v1 seq %d planned at the cut's invocation + %v, inside the band [+%v, proof + %v)", r.Verb, r.Seq,
				time.Duration(p-cutInv), time.Duration(bound-band), time.Duration(bound))
		}
		want := ""
		switch {
		case r.MonoNs >= proven+bound && r.Seq < healSeq:
			want = "not_ok"
		case r.Seq > healSeq && !okAfter(r.Seq) && r.MonoNs <= healDone+recover:
			want = "recovering"
		}
		if got, _ := r.Args["expect"].(string); got != want {
			t.Errorf("%s v1 seq %d: declared %q, want %q", r.Verb, r.Seq, got, want)
		}
		if want != "" {
			counts[want+" "+r.Verb]++
		}
	}
	if counts["not_ok write"] == 0 || counts["recovering read"]+counts["recovering write"] == 0 {
		t.Errorf("declared: %v; want not_ok writes and recovering probes", counts)
	}
	for _, r := range probeInvokes(recs, "tgt") {
		if r.Args["expect"] != nil {
			t.Errorf("bystander tgt seq %d declared %v", r.Seq, r.Args["expect"])
		}
	}
	limit := 2 * 10 * probeSecond
	for _, vol := range []string{"v1", "tgt"} {
		last := map[string]int64{}
		for _, r := range probeInvokes(recs, vol) {
			if l, ok := last[r.Verb]; ok && time.Duration(r.MonoNs-l) > limit {
				t.Errorf("COVERAGE: %s %s gap %v before seq %d, above 2 x every (%v)", vol, r.Verb, time.Duration(r.MonoNs-l), r.Seq, limit)
			}
			last[r.Verb] = r.MonoNs
		}
	}
	for _, r := range recs {
		if r.Verb == "probe_series_end" {
			pre, _ := r.Result["pre_band_rounds"].(map[string]any)
			if pre["v1"] == nil || pre["tgt"] != nil {
				t.Errorf("end record: pre-band rounds %v", pre)
			}
		}
	}
	// Judged under the bounds the series planned with (checks.json on the
	// test's second), not the pack's 20 s and 8.7 s.
	if v, findings := judgeC0With(t, path, scaledProduct(t, fx.Dir())); v != "PASS" {
		t.Errorf("C0 %s: %v", v, findings)
	}
}

// Review item 1: each probe lba is its own operation, planned right before
// it starts. Two lbas: (heal) the fake holds v1's not_ok write of lba 1000
// while the heal completes, so lba 1001 of the same round is declared
// recovering, not not_ok; (band) it holds a read of lba 1000 started before
// the band until the band has begun, so lba 1001 waits for the band's end.
func TestProbeSeriesPlansEachLBA(t *testing.T) {
	for _, tc := range []string{"heal", "band"} {
		t.Run(tc, func(t *testing.T) {
			f := &probeFake{hosts: map[string]string{"v1": "host0", "tgt": "host1"}}
			actx, path := probeCtx(t, f)
			h := actx.History
			sec := func(x float64) int64 { return int64(x * float64(probeSecond)) }
			bound, band := sec(probeFence.boundSeconds), sec(probeFence.bandSeconds)
			var mu sync.Mutex
			cutInv, held := int64(-1), false
			f.answer = func(vol string) string {
				if vol == "v1" && tc == "heal" {
					return tr.OutcomeUnknown
				}
				return tr.OutcomeOK
			}
			f.during = func(_ *tr.ActionContext, name string, params map[string]string) {
				mu.Lock()
				defer mu.Unlock()
				if held || params["volume"] != "v1" || strings.Fields(params["lbas"])[0] != "1000" || cutInv < 0 {
					return
				}
				switch {
				case tc == "heal" && name == "v3_op_write" && params["expect"] == "not_ok":
					held = true
					cutOp(t, h, "fault_restore", tr.OutcomeOK, map[string]any{"fault_key": "net_cut:host0"})
				case tc == "band" && name == "v3_op_read" && h.Now() < cutInv+bound-band:
					held = true
					for h.Now() < cutInv+bound-band+sec(0.5) {
						time.Sleep(probeSecond / 4)
					}
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				_, err := v3ProbeSeries(ctx, actx, tr.Action{Params: probeParams(map[string]string{"volumes": "v1", "every_seconds": "1"})})
				done <- err
			}()
			waitFor(t, "probes before the cut", func() bool { return f.minWrites("v1") >= 2 })
			mu.Lock()
			cutInv = h.Now()
			cutOp(t, h, "fault_apply", tr.OutcomeOK, map[string]any{"fault_key": "net_cut:host0", "cut_set": "v1"})
			mu.Unlock()
			waitFor(t, "the held lba", func() bool { mu.Lock(); defer mu.Unlock(); return held })
			at := f.minWrites("v1")
			waitFor(t, "rounds after it", func() bool { return f.minWrites("v1") >= at+2 })
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			_ = h.Close()
			recs := historyRecords(t, path)
			var proven int64
			for _, r := range recs {
				if r.Kind == tr.HistoryComplete && r.Verb == "fault_apply" {
					proven = r.MonoNs
				}
			}
			inv := probeInvokes(recs, "v1")
			for i, r := range inv {
				if tc == "heal" && r.Verb == "write" && r.Args["lba"] == float64(1000) && r.Args["expect"] == "not_ok" {
					if i+1 >= len(inv) || inv[i+1].Args["lba"] != float64(1001) || inv[i+1].Args["expect"] != "recovering" {
						t.Fatalf("the lba after the held one: %+v, want lba 1001 declared recovering", inv[i+1:min(i+2, len(inv))])
					}
					return
				}
				if tc == "band" && r.Verb == "read" && r.Args["lba"] == float64(1000) && r.MonoNs < cutInv+bound-band && i+1 < len(inv) &&
					inv[i+1].MonoNs >= cutInv+bound-band {
					if n := inv[i+1]; n.MonoNs < proven+bound {
						t.Fatalf("lba %v issued at the cut + %v, inside the band (it ends at the proof + %v)", n.Args["lba"], time.Duration(n.MonoNs-cutInv), time.Duration(bound))
					}
					return
				}
			}
			t.Fatalf("the held lba is not in the history")
		})
	}
}

// The plan alone, on the history's clock (the scenario's times in
// seconds): a pending cut, the band from the invocation to the proof's
// bound, not_ok to the heal's completion (a restore in flight included),
// recovering to the first ok or the recovering bound less the lead, a
// volume outside the cut set never; and a view opened after the records
// (the series started after the cut) plans the same.
func TestCutViewPlansFromTheHistory(t *testing.T) {
	actx, path := deadlineCtx(t, &fakeNode{})
	h := actx.History
	t.Cleanup(func() { _ = h.Close() })
	c, err := newCutView(path)
	if err != nil {
		t.Fatal(err)
	}
	s := time.Second
	tm := probeTimes{bound: 20 * s, band: 8700 * time.Millisecond, recover: 60 * s, lead: s}
	monoOf := func(seq uint64, kind string) int64 {
		for _, r := range historyRecords(t, path) {
			if (kind == tr.HistoryInvoke && r.Seq == seq) || (kind == tr.HistoryComplete && r.Of == seq && r.Kind == kind) {
				return r.MonoNs
			}
		}
		t.Fatalf("no %s of seq %d", kind, seq)
		return 0
	}
	type row struct {
		vol  string
		at   int64
		want probePlan
	}
	check := func(c *cutView, what string, rows []row) {
		t.Helper()
		for _, k := range rows {
			if p, _, err := c.plan(k.vol, func() int64 { return k.at }, tm); err != nil || p != k.want {
				t.Errorf("%s: %s at %v: plan %v (%v), want %v", what, k.vol, time.Duration(k.at), p, err, k.want)
			}
		}
	}
	bad := cutOp(t, h, "fault_apply", tr.OutcomeUnknown, map[string]any{"fault_key": "net_cut:host0", "cut_set": "v1"})
	check(c, "a cut not proven ok", []row{{"v1", monoOf(bad, tr.HistoryInvoke) + int64(30*s), probeAsUsual}})
	apply := cutInvoke(t, h, "fault_apply", map[string]any{"fault_key": "net_cut:host0", "cut_set": "v1 v2"})
	inv := monoOf(apply, tr.HistoryInvoke)
	check(c, "pending", []row{{"v1", inv + int64(11*s), probeAsUsual}, {"v1", inv + int64(11300*time.Millisecond), probeWait}})
	if err := h.Complete(apply, tr.OutcomeOK, nil); err != nil {
		t.Fatal(err)
	}
	proof := monoOf(apply, tr.HistoryComplete)
	rows := []row{
		{"v1", inv + int64(11*s), probeAsUsual},
		{"v1", inv + int64(11300*time.Millisecond), probeWait},
		{"v2", proof + int64(19*s), probeWait},
		{"v1", proof + int64(20*s), probeNotOK},
		{"v3", proof + int64(25*s), probeAsUsual},
	}
	check(c, "proven", rows)
	if _, w, _ := c.plan("v2", func() int64 { return proof + int64(19*s) }, tm); w != s {
		t.Errorf("the band's wait: %v, want 1s", w)
	}
	restore := cutInvoke(t, h, "fault_restore", map[string]any{"fault_key": "net_cut:host0"})
	check(c, "restore in flight", []row{{"v1", proof + int64(40*s), probeNotOK}})
	if err := h.Complete(restore, tr.OutcomeOK, nil); err != nil {
		t.Fatal(err)
	}
	heal := monoOf(restore, tr.HistoryComplete)
	healed := []row{{"v1", heal + int64(5*s), probeRecovering}, {"v2", heal + int64(58*s), probeRecovering},
		{"v2", heal + int64(59500*time.Millisecond), probeAsUsual}}
	check(c, "healed", healed)
	late, err := newCutView(path)
	if err != nil {
		t.Fatal(err)
	}
	check(late, "opened after the records", healed)
	seq, _ := h.Invoke(tr.HistoryRecord{Client: "c1", Op: "Guest.Read", Verb: "read", Volume: "v1", Args: map[string]any{"lba": 1}})
	_ = h.Complete(seq, tr.OutcomeOK, map[string]any{})
	check(c, "after v1's first ok", []row{{"v1", heal + int64(10*s), probeAsUsual}, {"v2", heal + int64(10*s), probeRecovering}})
}

// The fence facts come from checks.json net_cut, each cited: the serving
// bound 20 s, one renewal interval 8.7 s (20/3 + the 2 s renewal call) and
// the recovering bound 60 s (the judge's RECOVERY_S); uncited or
// inconsistent ones are refused.
func TestProbeFenceIsChecksJSONs(t *testing.T) {
	if !probeFenceOK || probeFence.boundSeconds != 20 || probeFence.bandSeconds != 8.7 || probeFence.recoverSeconds != 60 {
		t.Fatalf("probe fence %+v ok %v", probeFence, probeFenceOK)
	}
	for name, js := range map[string]string{
		"uncited interval":    `{"net_cut": {"serving_bound_seconds": 20, "serving_bound_cite": "x", "renewal_interval_seconds": 8.7, "recovering_seconds": 60, "recovering_cite": "z"}}`,
		"interval = bound":    `{"net_cut": {"serving_bound_seconds": 20, "serving_bound_cite": "x", "renewal_interval_seconds": 20, "renewal_interval_cite": "y", "recovering_seconds": 60, "recovering_cite": "z"}}`,
		"uncited recovering":  `{"net_cut": {"serving_bound_seconds": 20, "serving_bound_cite": "x", "renewal_interval_seconds": 8.7, "renewal_interval_cite": "y", "recovering_seconds": 60}}`,
		"no recovering bound": `{"net_cut": {"serving_bound_seconds": 20, "serving_bound_cite": "x", "renewal_interval_seconds": 8.7, "renewal_interval_cite": "y", "recovering_cite": "z"}}`,
	} {
		if _, ok := readProbeFence([]byte(js)); ok {
			t.Errorf("%s: accepted", name)
		}
	}
}

// Review item 2: a declared probe's io_seconds never exceeds the typed
// read's and write's own limit (actions.json io runner_deadline_seconds,
// 120: declared/device.go refuses more), whatever every_seconds (1..3600)
// and the probe lba count; below the limit it is a quarter of the period
// per lba. Boundary: one lba, every 480 -> 120, 484 -> 120 (121 capped).
func TestDeclaredIOSecondsStaysWithinTheActionsLimit(t *testing.T) {
	if probeIOCap != 120 {
		t.Fatalf("the actions' io_seconds limit: %d, want 120", probeIOCap)
	}
	for _, k := range [][3]int{{10, 1, 2}, {476, 1, 119}, {480, 1, 120}, {484, 1, 120}, {3600, 1, 120}, {10, 4, 1}, {3600, 2, 120}} {
		if got := declaredIOSeconds(k[0], k[1], probeIOCap); got != k[2] {
			t.Errorf("every %d, %d lbas: %d, want %d", k[0], k[1], got, k[2])
		}
	}
	for every := 1; every <= 3600; every++ {
		for n := 1; n <= 4; n++ {
			if got := declaredIOSeconds(every, n, probeIOCap); got < 1 || got > probeIOCap {
				t.Fatalf("every %d, %d lbas: %d outside 1..%d", every, n, got, probeIOCap)
			}
		}
	}
	if readProbeIOCap([]byte(`{"actions": [{"action": "v3_op_read", "io": {"runner_deadline_seconds": 120, "within_param": "io_seconds"}}]}`)) != 0 {
		t.Error("a limit read from the read alone was accepted")
	}
}

// Review (round 3): a cut whose fault_apply never completes leaves v1's
// probes waiting (the band from its invocation, its proof never seen). The
// series' stop still ends it, by cancellation and by its duration, within
// a bound: the waiting probe is settled unissued, the end record names why,
// and no probe of v1 is planned at or after the band's start.
func TestProbeSeriesStopsWithACutThatNeverCompletes(t *testing.T) {
	for _, how := range []string{"cancel", "duration"} {
		t.Run(how, func(t *testing.T) {
			f := &probeFake{hosts: map[string]string{"v1": "host0", "tgt": "host1"}}
			actx, path, fx := probeFixtureCtx(t, f)
			h := actx.History
			bandFrom := int64((probeFence.boundSeconds - probeFence.bandSeconds) * float64(probeSecond))
			params := map[string]string{"every_seconds": "1"}
			if how == "duration" {
				params["duration_seconds"] = "40" // 0.8 s on the test's second: past the band's start
			}
			// The series is the fixture's worker before it starts: on any
			// early exit (a fatal wait included) the fixture cancels and
			// joins it before the history closes and the hooks reset.
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			var serr error // set before done closes
			fx.OwnWorker(cancel, done, cutRunGrace)
			go func() {
				defer close(done)
				_, serr = v3ProbeSeries(ctx, actx, tr.Action{Params: probeParams(params)})
			}()
			waitFor(t, "probes before the cut", func() bool { return f.minWrites("v1", "tgt") >= 2 })
			inv := cutInvoke(t, h, "fault_apply", map[string]any{"fault_key": "net_cut:host0", "cut_set": "v1"})
			var cutAt int64
			for _, r := range historyRecords(t, path) {
				if r.Seq == inv {
					cutAt = r.MonoNs
				}
			}
			waitFor(t, "the band", func() bool { return h.Now() > cutAt+bandFrom+int64(5*probeSecond) })
			if how == "cancel" {
				cancel()
			}
			jctx, jcancel := testkit.Deadline(t, context.Background(), 3*time.Second)
			defer jcancel()
			if err := fx.Join(jctx, done); err != nil {
				t.Fatalf("the series did not end at its stop: a wait for the cut ignores it (%v)", err)
			}
			if serr != nil {
				t.Fatal(serr)
			}
			_ = h.Close()
			recs := historyRecords(t, path)
			// By the plan time, with no slack: a probe planned just before
			// the band's start may be invoked a moment after it (the
			// history's synced appends of the other volume's records); C0
			// judges that by the operation's interval.
			for _, r := range probeInvokes(recs, "v1") {
				planned, ok := r.Args["planned_mono_ns"].(float64)
				if !ok {
					t.Errorf("%s v1 seq %d: no planned_mono_ns (args %v)", r.Verb, r.Seq, r.Args)
				} else if int64(planned) >= cutAt+bandFrom {
					t.Errorf("%s v1 seq %d planned %v after the cut's invocation, inside its band", r.Verb, r.Seq, time.Duration(int64(planned)-cutAt))
				}
			}
			for _, r := range recs {
				if r.Verb == "probe_series_end" {
					set, _ := r.Result["settled_unprobed"].(map[string]any)
					why, _ := set["v1"].(string)
					if !strings.Contains(why, "proof pending") || set["tgt"] != nil || r.Result["errors"] != nil {
						t.Errorf("end record: settled %v errors %v", set, r.Result["errors"])
					}
					if want := map[string]string{"cancel": "context", "duration": "duration"}[how]; r.Result["stopped_by"] != want {
						t.Errorf("stopped by %v, want %s", r.Result["stopped_by"], want)
					}
				}
			}
		})
	}
}

// Review (P1): a wait that times out early still settles the cut test's
// workers before the fixture's teardown: the series and the restore worker
// (here holding a heal that waits for its context) are cancelled and joined
// within their grace, the fixture is not stuck, and the probe hooks are
// restored only after that. The early exit is a Skipf at the bound (it
// ends the subtest's goroutine as a Fatalf does, without failing it).
func TestCutRunSettlesItsWorkersOnAnEarlyTimeout(t *testing.T) {
	oldH := fmt.Sprintf("%p", probeHandler)
	var run *cutRun
	var fx *testkit.Fixture
	var healEnded bool
	joinedAtTeardown := map[string]bool{}
	t.Run("early", func(t *testing.T) {
		f := &probeFake{hosts: map[string]string{"v1": "host0", "tgt": "host1"}}
		actx, _, fx0 := probeFixtureCtx(t, f)
		fx = fx0
		run = startCutRun(fx, actx, map[string]string{"every_seconds": "1", "lbas": "1000"})
		// Registered after probeFixtureCtx's teardown, so it runs first:
		// what the teardown finds (a worker still running there would see
		// the history closed and the hooks reset under it).
		fx.Cleanup(func() {
			for name, done := range map[string]chan struct{}{"series": run.done, "restore worker": run.restoreDone} {
				select {
				case <-done:
					joinedAtTeardown[name] = true
				default:
				}
			}
		})
		// A heal that would wait far past the test (1000 series seconds)
		// unless its worker is cancelled.
		run.restore <- func(ctx context.Context) { healEnded = !pauseSeries(t, ctx, 1000) }
		waitSeriesOr(t, t.Skipf, "probes before the cut", 50, func() bool { return f.minWrites("v1", "tgt") >= 2 })
		waitSeriesOr(t, t.Skipf, "a condition that never holds", 5, func() bool { return false })
		t.Error("the wait did not end the subtest at its bound")
	})
	for _, name := range []string{"series", "restore worker"} {
		if !joinedAtTeardown[name] {
			t.Errorf("the %s was not joined before the fixture's teardown", name)
		}
	}
	if !healEnded {
		t.Error("the restore worker's heal was not cancelled")
	}
	if fx.Stuck() {
		t.Error("the fixture is stuck: a worker did not end within its grace")
	}
	if got := fmt.Sprintf("%p", probeHandler); got != oldH {
		t.Errorf("the probe handler was not restored by the teardown: %s, want %s", got, oldH)
	}
}

// Review (P2): the producer and the judge on the same bounds. A probe of v1
// planned before the band's start and stalled until inside it, whose fenced
// unknown answer comes in the band, is "in band, undeclared" under
// checks.json on the test's second, not a finding; under the pack's unscaled
// bounds (the band seconds later) the same history is C0's finding. The stall
// is a rendezvous, not a timing window: once armed, the fake holds the next
// probe of v1 between its plan and its invoke, invokes and proves the cut
// there (so the plan precedes the cut), and releases the probe only when the
// history's clock is half a series second past the band's start.
func TestProbeSeriesStalledPreBandPlanIsInBand(t *testing.T) {
	f := &probeFake{hosts: map[string]string{"v1": "host0", "tgt": "host1"}}
	actx, path, fx := probeFixtureCtx(t, f)
	h := actx.History
	sec := func(x float64) int64 { return int64(x * float64(probeSecond)) }
	bound, band := sec(probeFence.boundSeconds), sec(probeFence.bandSeconds)
	var mu sync.Mutex
	armed, held, heldDone, healArmed := false, false, false, false
	proven, bandStart, healedAt := int64(-1), int64(-1), int64(-1)
	f.before = func(_ *tr.ActionContext, _ string, params map[string]string) {
		mu.Lock()
		hold := params["volume"] == "v1" && armed && !held
		held = held || hold
		mu.Unlock()
		if !hold {
			return
		}
		planned, err := strconv.ParseInt(params["planned_mono_ns"], 10, 64)
		if err != nil {
			t.Errorf("the held probe's planned_mono_ns %q: %v", params["planned_mono_ns"], err)
		}
		cut := cutInvoke(t, h, "fault_apply", map[string]any{"fault_key": "net_cut:host0", "cut_set": "v1", "probe_ports": "20004"})
		var inv int64 = -1
		for _, r := range historyRecords(t, path) {
			if r.Kind == tr.HistoryInvoke && r.Seq == cut {
				inv = r.MonoNs
			}
		}
		if inv < 0 || planned > inv { // equal on a coarse clock: still planned with no cut in the history
			t.Errorf("the held probe planned at %d, the cut invoked at %d: want the plan first", planned, inv)
		}
		if err := h.Complete(cut, tr.OutcomeOK, map[string]any{"probe": "timeout"}); err != nil {
			t.Error(err)
		}
		mu.Lock()
		proven, bandStart = h.Now(), inv+bound-band
		until := bandStart + sec(0.5)
		mu.Unlock()
		ctx, cancel := testkit.Deadline(t, context.Background(), 5*time.Second)
		defer cancel()
		if err := testkit.Poll(ctx, time.Millisecond, func(context.Context) (bool, error) { return h.Now() >= until, nil }); err != nil {
			t.Error(err)
		}
	}
	f.during = func(_ *tr.ActionContext, _ string, params map[string]string) {
		mu.Lock()
		defer mu.Unlock()
		if params["volume"] == "v1" && held && !heldDone {
			heldDone = true
		}
	}
	f.answer = func(vol string) string {
		mu.Lock()
		defer mu.Unlock()
		now := h.Now()
		if vol == "v1" && bandStart >= 0 && now >= bandStart && (healedAt < 0 || now < healedAt+sec(1)) {
			return tr.OutcomeUnknown
		}
		return tr.OutcomeOK
	}
	// The heal, like the cut, at a rendezvous: after a probe of v1 completes
	// and before the series plans its next one, so no probe planned not_ok
	// is invoked after the heal's completion.
	f.after = func(_ *tr.ActionContext, _ string, params map[string]string) {
		mu.Lock()
		heal := params["volume"] == "v1" && healArmed && healedAt < 0
		mu.Unlock()
		if !heal {
			return
		}
		cutOp(t, h, "fault_restore", tr.OutcomeOK, map[string]any{"fault_key": "net_cut:host0", "probe_ports": "20004"})
		mu.Lock()
		healedAt = h.Now()
		mu.Unlock()
	}
	run := startCutRun(fx, actx, map[string]string{"every_seconds": "1", "lbas": "1000"})
	waitSeriesOr(t, t.Fatalf, "probes before the cut", 250, func() bool { return f.minWrites("v1", "tgt") >= 2 })
	mu.Lock()
	armed = true
	mu.Unlock()
	waitSeriesOr(t, t.Fatalf, "the stalled probe", 50, func() bool { mu.Lock(); defer mu.Unlock(); return heldDone })
	waitSeriesOr(t, t.Fatalf, "the band's end", 50, func() bool { return h.Now() > proven+bound+sec(2) })
	mu.Lock()
	healArmed = true
	mu.Unlock()
	waitSeriesOr(t, t.Fatalf, "the heal", 50, func() bool { mu.Lock(); defer mu.Unlock(); return healedAt >= 0 })
	at := f.minWrites("v1")
	waitSeriesOr(t, t.Fatalf, "v1 serving after the heal", 50, func() bool { return f.minWrites("v1") >= at+3 })
	if err := run.stop(t, fx); err != nil {
		t.Fatal(err)
	}
	_ = h.Close()
	var stalled []tr.HistoryRecord
	for _, r := range probeInvokes(historyRecords(t, path), "v1") {
		if p, _ := r.Args["planned_mono_ns"].(float64); int64(p) < bandStart && r.MonoNs >= bandStart {
			stalled = append(stalled, r)
		}
	}
	if len(stalled) != 1 {
		t.Fatalf("%d probes of v1 planned before the band's start and invoked inside it, want the one held", len(stalled))
	}
	finding := fmt.Sprintf("outcome unknown: %s v1 seq %d", stalled[0].Verb, stalled[0].Seq)
	v, findings := judgeC0With(t, path, scaledProduct(t, fx.Dir()))
	if v != "PASS" || !strings.Contains(fmt.Sprint(findings), "in band, undeclared: 1 ") {
		t.Errorf("C0 under the series' bounds: %s %v; want PASS listing one in band, undeclared", v, findings)
	}
	if v, findings := judgeC0(t, path); v != "FAIL" || !strings.Contains(fmt.Sprint(findings), finding) {
		t.Errorf("C0 under the unscaled bounds: %s %v; want the stalled probe's finding", v, findings)
	}
}
