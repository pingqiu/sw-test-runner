package randomrun

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

func cutEv(after int, host, variant string) FaultEvent {
	return FaultEvent{AfterOp: after, Action: FaultNetCut, Target: host, Variant: variant}
}

func uncutEv(after int, host string) FaultEvent {
	return FaultEvent{AfterOp: after, Action: FaultNetUncut, Target: host}
}

// The net_cut event kind under CheckFaultSchedule's rules: a cut of a host
// with a known variant, never while a process is down and never with
// another fault inside it, its uncut 1..within operations later; one cut
// at a time; none left uncut.
func TestCheckFaultScheduleNetCutRules(t *testing.T) {
	kill := func(after int, p string) FaultEvent { return FaultEvent{AfterOp: after, Action: FaultKill, Process: p} }
	restart := func(after int, p string) FaultEvent {
		return FaultEvent{AfterOp: after, Action: FaultRestart, Process: p}
	}
	for name, c := range map[string]struct {
		events []FaultEvent
		want   string
	}{
		"a heal cut and its uncut":       {[]FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(3, "host0")}, ""},
		"after a kill's restart":         {[]FaultEvent{kill(1, "p1"), restart(2, "p1"), cutEv(3, "host0", NetCutHeal), uncutEv(4, "host0")}, ""},
		"an unknown variant":             {[]FaultEvent{cutEv(1, "host0", "loss_x"), uncutEv(3, "host0")}, "variant"},
		"no variant":                     {[]FaultEvent{cutEv(1, "host0", ""), uncutEv(3, "host0")}, "variant"},
		"no host":                        {[]FaultEvent{cutEv(1, "", NetCutHeal), uncutEv(3, "")}, "host"},
		"a cut while a process is down":  {[]FaultEvent{kill(1, "p1"), cutEv(2, "host0", NetCutHeal), uncutEv(3, "host0"), restart(4, "p1")}, "while p1 is down"},
		"a kill inside the cut":          {[]FaultEvent{cutEv(1, "host0", NetCutHeal), kill(2, "p1"), uncutEv(3, "host0"), restart(4, "p1")}, "while host0 is cut"},
		"a master outage inside it":      {[]FaultEvent{cutEv(1, "host0", NetCutHeal), {AfterOp: 2, Action: FaultMasterOutage, Process: "p0"}, uncutEv(3, "host0")}, "while host0 is cut"},
		"a store pause inside it":        {[]FaultEvent{cutEv(1, "host0", NetCutHeal), {AfterOp: 2, Action: FaultStorePause, Process: "store", Target: "write"}, uncutEv(3, "host0")}, "while host0 is cut"},
		"the uncut past the bound":       {[]FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(8, "host0")}, "uncut 7 operations after its cut"},
		"the uncut at the cut's op":      {[]FaultEvent{cutEv(2, "host0", NetCutHeal), uncutEv(2, "host0")}, "uncut 0 operations after its cut"},
		"an uncut with nothing cut":      {[]FaultEvent{uncutEv(2, "host0")}, "not cut"},
		"an uncut of another host":       {[]FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(2, "host1")}, "not cut"},
		"a second cut while one is open": {[]FaultEvent{cutEv(1, "host0", NetCutHeal), cutEv(2, "host0", NetCutHeal), uncutEv(3, "host0")}, "already cut"},
		"a cut never uncut":              {[]FaultEvent{cutEv(1, "host0", NetCutHeal)}, "never uncut"},
	} {
		err := CheckFaultSchedule(c.events, 10, 5, testProcess)
		switch {
		case c.want == "" && err != nil:
			t.Errorf("%s: %v", name, err)
		case c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)):
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// The recorded schedule carries the variant and the host; a replay reads
// back the same events.
func TestFaultScheduleRecordsTheNetCut(t *testing.T) {
	s := FaultSchedule{Seed: 7, Events: []FaultEvent{cutEv(2, "host0", NetCutHeal), uncutEv(4, "host0")}}
	rec := s.Record()
	// as JSON numbers come back
	ev := rec["events"].([]any)
	for _, e := range ev {
		m := e.(map[string]any)
		m["after_op"] = float64(m["after_op"].(int))
	}
	got, err := parseFaultEvents(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, s.Events) {
		t.Fatalf("read back %+v, want %+v", got, s.Events)
	}
}

// AddNetCuts places heal cuts of the host, by its own seeded stream, only
// where nothing else is scheduled (outside every kill-to-restart interval,
// outage and in-operation window), each uncut 1..within operations later:
// every schedule passes CheckFaultSchedule; the same seed gives the same
// schedule; a rate of 0 changes nothing.
func TestAddNetCutsKeepsTheRules(t *testing.T) {
	cuts := 0
	for seed := uint64(1); seed <= 30; seed++ {
		base, err := NewFaultSchedule(seed, 60, []string{"p1", "p2"}, 0.15, 3, testProcess)
		if err != nil {
			t.Fatal(err)
		}
		s, err := AddNetCuts(base, 60, "host0", 0.1, 3, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckFaultSchedule(s.Events, 60, 3, testProcess); err != nil {
			t.Fatalf("seed %d: %v\n%+v", seed, err, s.Events)
		}
		again, _ := AddNetCuts(base, 60, "host0", 0.1, 3, 0)
		if !reflect.DeepEqual(s, again) {
			t.Fatalf("seed %d: not deterministic", seed)
		}
		for _, e := range s.Events {
			if e.Action == FaultNetCut {
				cuts++
				if e.Variant != NetCutHeal || e.Target != "host0" {
					t.Fatalf("seed %d: cut %+v", seed, e)
				}
			}
		}
		if same, _ := AddNetCuts(base, 60, "host0", 0, 3, 0); !reflect.DeepEqual(same, base) {
			t.Fatalf("seed %d: a rate of 0 changed the schedule", seed)
		}
	}
	if cuts == 0 {
		t.Fatal("no cut over 30 seeds")
	}
	if _, err := AddNetCuts(FaultSchedule{}, 60, "", 0.1, 3, 0); err == nil {
		t.Fatal("cuts with no host accepted")
	}
}

// No cut is placed after an operation before the model's opening (from);
// without one, some seed places a cut that early.
func TestAddNetCutsWaitsForTheOpening(t *testing.T) {
	early := 0
	for seed := uint64(1); seed <= 30; seed++ {
		base := FaultSchedule{Seed: seed, Events: []FaultEvent{}}
		for _, from := range []int{0, 12} {
			s, err := AddNetCuts(base, 60, "host0", 0.2, 3, from)
			if err != nil {
				t.Fatal(err)
			}
			if err := CheckFaultSchedule(s.Events, 60, 3, testProcess); err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
			for _, e := range s.Events {
				if e.Action == FaultNetCut && e.AfterOp < 12 {
					if from == 12 {
						t.Fatalf("seed %d: a cut after operation %d, the opening takes 12", seed, e.AfterOp)
					}
					early++
				}
			}
		}
	}
	if early == 0 {
		t.Fatal("no early cut over 30 seeds without an opening: the control proves nothing")
	}
}

// spanDriver is the toy product with a cut-span bound.
type spanDriver struct {
	toyDriver
	span   int
	bounds map[string]time.Duration // the operations' deadlines by action; unlisted: none stated
}

func (d spanDriver) NetCutSpan() (int, bool) { return d.span, d.span > 0 }

func (d spanDriver) OpBound(o Op) (time.Duration, bool) {
	b, ok := d.bounds[o.Action]
	return b, ok
}

// netCutRun is a fault run over the given events whose handlers record the
// order of the fault, healthy and observe calls, on a fake clock.
func netCutRun(t *testing.T, d Driver, events []FaultEvent) (*faultRun, *tr.ActionContext, *[]string, *time.Time) {
	t.Helper()
	return netCutRunAnswering(t, d, events, nil)
}

// netCutRunAnswering is netCutRun whose handlers answer outcome[name]
// (default ok).
func netCutRunAnswering(t *testing.T, d Driver, events []FaultEvent, outcome map[string]string) (*faultRun, *tr.ActionContext, *[]string, *time.Time) {
	t.Helper()
	var calls []string
	h := map[string]tr.ActionHandlerFunc{}
	for _, name := range []string{FaultNetCut, FaultNetUncut, "healthy", "observe", "write", "slow"} {
		name := name
		h[name] = func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			calls = append(calls, name)
			if name == "healthy" {
				return map[string]string{"value": tr.OutcomeOK, HealthyKey: HealthyTrue}, nil
			}
			out := tr.OutcomeOK
			if o := outcome[name]; o != "" {
				out = o
			}
			seq, _ := actx.History.Invoke(tr.HistoryRecord{Op: "X." + name, Verb: name})
			_ = actx.History.Complete(seq, out, nil)
			return map[string]string{"value": out}, nil
		}
	}
	p := filepath.Join(t.TempDir(), "history.jsonl")
	hist, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hist.Close() })
	clock := time.Unix(1000, 0)
	f := newFaultRun(Runner{Name: "toy", Node: "n", Driver: d, Handlers: h}, events, nil, map[string]any{}, nil)
	f.now = func() time.Time { return clock }
	return f, &tr.ActionContext{History: hist, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}, &calls, &clock
}

// A cut and its uncut run through the product's fault operations (the
// driver's Fault, the same actions a scenario drives), and the uncut is
// followed by a healthy point (the heal).
func TestNetCutRunsThroughTheDriverAndHeals(t *testing.T) {
	f, actx, calls, _ := netCutRun(t, bounded85(), []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(3, "host0")})
	for op := 1; op <= 4; op++ {
		if err := f.afterOp(context.Background(), actx, op); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy" {
		t.Fatalf("calls %q", got)
	}
}

// The cut-span bound (the driver's NetCutSpan: the guest's ctrl_loss_tmo
// minus the heal's wait) is held by the operations' own deadlines (the
// driver's OpBound), never by the durations measured so far: an operation
// whose deadline, added to the time since the cut and the uncut's own
// deadline (the reserve), would reach the bound is not run inside the cut
// (the run uncuts first, recorded, then runs it); one that fits runs inside
// it; after an operation, the time alone reaching the bound less the
// reserve uncuts. The scheduled uncut then runs nothing. An operation
// with no stated deadline is never run inside a cut. Without a bound
// nothing is forced. A cut still open at the end is uncut, then healed.
func TestNetCutSpanBoundForcesTheUncut(t *testing.T) {
	events := []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(5, "host0")}
	d := spanDriver{span: 85, bounds: map[string]time.Duration{"write": 20 * time.Second, "slow": 70 * time.Second, "observe": time.Second, FaultNetUncut: 10 * time.Second}}
	ctx := context.Background()
	step := func(f *faultRun, actx *tr.ActionContext, no int, action string) {
		t.Helper()
		if _, err := f.stepOp(ctx, actx, f.r, Op{No: no, Action: action, Volume: "v1", Params: map[string]string{"volume": "v1"}}); err != nil {
			t.Fatal(err)
		}
	}
	// A first, slow operation, no long one measured before it: its own
	// deadline (70 s) at 10 s into the cut, with the 10 s reserve, crosses
	// 85 s: the uncut runs first, then the operation.
	f, actx, calls, clock := netCutRun(t, d, events)
	_ = f.afterOp(ctx, actx, 1)
	*clock = clock.Add(10 * time.Second)
	step(f, actx, 2, "slow")
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy slow" {
		t.Fatalf("a slow first operation: calls %q", got)
	}
	for op := 2; op <= 6; op++ {
		_ = f.afterOp(ctx, actx, op)
	}
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy slow" {
		t.Fatalf("the scheduled uncut ran again: %q", got)
	}
	_ = actx.History.Close()
	forced := 0
	for _, r := range readRecs(t, actx.History.Path()) {
		if r.Verb == "net_cut_forced_uncut" {
			forced++
			if r.Result["bound_seconds"] != float64(85) || r.Result["host"] != "host0" || r.Result["after_op"] != float64(1) ||
				r.Result["next_op"] != "slow" || r.Result["next_op_seconds"] != float64(71) || r.Result["reserve_seconds"] != float64(10) {
				t.Fatalf("forced record %+v", r.Result)
			}
		}
	}
	if forced != 1 {
		t.Fatalf("%d forced uncut records", forced)
	}
	// One that fits (10 + 20 + its observation 1 + 10 < 85) runs inside the
	// cut; at 60 s the next write (60 + 21 + 10) does not.
	f, actx, calls, clock = netCutRun(t, d, events)
	_ = f.afterOp(ctx, actx, 1)
	*clock = clock.Add(10 * time.Second)
	step(f, actx, 2, "write")
	*clock = clock.Add(50 * time.Second)
	step(f, actx, 3, "write")
	if got := strings.Join(*calls, " "); got != "net_cut write net_uncut healthy write" {
		t.Fatalf("writes: calls %q", got)
	}
	// An operation with no stated deadline never runs inside a cut.
	f, actx, calls, _ = netCutRun(t, d, events)
	_ = f.afterOp(ctx, actx, 1)
	step(f, actx, 2, "healthy")
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy healthy" {
		t.Fatalf("no deadline: calls %q", got)
	}
	// After an operation: the time alone reaching the bound less the
	// reserve (75 s) uncuts.
	f, actx, calls, clock = netCutRun(t, d, events)
	_ = f.afterOp(ctx, actx, 1)
	*clock = clock.Add(74 * time.Second)
	_ = f.afterOp(ctx, actx, 2)
	if got := strings.Join(*calls, " "); got != "net_cut" {
		t.Fatalf("forced too early: %q", got)
	}
	*clock = clock.Add(time.Second)
	_ = f.afterOp(ctx, actx, 3)
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy" {
		t.Fatalf("by the time: %q", got)
	}

	// No bound: nothing forced; the scheduled uncut runs.
	f, actx, calls, clock = netCutRun(t, toyDriver{}, events)
	_ = f.afterOp(ctx, actx, 1)
	*clock = clock.Add(time.Hour)
	for op := 2; op <= 5; op++ {
		_ = f.afterOp(ctx, actx, op)
	}
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy" {
		t.Fatalf("no bound: calls %q", got)
	}

	// Still cut at the end: finish uncuts, then heals.
	f, actx, calls, _ = netCutRun(t, bounded85(), events)
	_ = f.afterOp(ctx, actx, 1)
	if err := f.finish(ctx, actx); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy" {
		t.Fatalf("finish: calls %q", got)
	}
}

// A replay follows the night's forced uncuts by after_op: the recorded op
// forces the uncut though the replay's clock shows no time gone, and an
// earlier op with time to spare does not (a replay whose own time reaches
// the bound first: TestReplayKeepsTheElapsedTimeProtection); ReadScript
// reads the record back.
func TestReplayFollowsTheRecordedForcedUncut(t *testing.T) {
	events := []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(5, "host0")}
	ctx := context.Background()
	f, actx, calls, clock := netCutRun(t, bounded85(), events)
	f.forcedUncuts = map[int]bool{3: true}
	_ = f.afterOp(ctx, actx, 1)
	*clock = clock.Add(30 * time.Second) // time to spare: 30 + 10 < 85
	if err := f.afterOp(ctx, actx, 2); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(*calls, " "); got != "net_cut" {
		t.Fatalf("forced before the recorded op with time to spare: %q", got)
	}
	*clock = clock.Add(-30 * time.Second)
	for op := 3; op <= 6; op++ {
		if err := f.afterOp(ctx, actx, op); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy" {
		t.Fatalf("calls %q", got)
	}
	// A driver without a bound still follows the record.
	f, actx, calls, _ = netCutRun(t, toyDriver{}, events)
	f.forcedUncuts = map[int]bool{2: true}
	for op := 1; op <= 6; op++ {
		if err := f.afterOp(ctx, actx, op); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy" {
		t.Fatalf("no bound: calls %q", got)
	}
	// A recorded forced uncut with nothing cut is an error, not a skip.
	f, actx, _, _ = netCutRun(t, toyDriver{}, nil)
	f.forcedUncuts = map[int]bool{2: true}
	if err := f.afterOp(ctx, actx, 2); err == nil {
		t.Fatal("a forced uncut with nothing cut accepted")
	}

	// ReadScript reads the record.
	p := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	obs := func(verb string, res map[string]any) {
		_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: verb, Result: res})
	}
	op := func(verb, outcome string) {
		seq, _ := h.Invoke(tr.HistoryRecord{Op: "X." + verb, Verb: verb})
		_ = h.Complete(seq, outcome, nil)
	}
	obs("gen_header", map[string]any{"generator": "toy-f/1", "seed": "1", "ops": 4, "fault_restart_within": 3})
	obs("fault_schedule", FaultSchedule{Seed: 1, Events: []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(3, "host0")}}.Record())
	obs("gen_step", map[string]any{"opno": 1, "action": "write", "params": map[string]any{}})
	op("write", tr.OutcomeOK)
	op(VerbFaultApply, tr.OutcomeOK)
	obs("gen_step", map[string]any{"opno": 2, "action": "write", "params": map[string]any{}})
	op("write", tr.OutcomeOK)
	obs("net_cut_forced_uncut", map[string]any{"after_op": 2, "host": "host0", "bound_seconds": 85})
	op(VerbFaultRestore, tr.OutcomeOK)
	_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: VerbHealthy, Result: map[string]any{"healthy": true}})
	_ = h.Close()
	sc, err := ReadScript("toy", p, toyDriver{})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sc.ForcedUncuts, map[int]bool{2: true}) || sc.Steps[1].Recorded != tr.OutcomeOK {
		t.Fatalf("forced %v, steps %+v", sc.ForcedUncuts, sc.Steps)
	}
}

// Only a PROVEN uncut (ok) ends a cut. An uncut answered unknown or refused
// is retried by the same action (bounded: uncutAttempts); still not ok, the
// cut stays open for every purpose (custody kept, no healthy point, no next
// fault: the run ends, the cut left to its fail-safe, recorded as
// net_cut_uncut_unproven), on the scheduled path, the forced one and at
// the finish. The run-level stop (nothing runs after it: no operation, no
// sweep, no coverage) is the block pack's TestUnprovenUncutStopsTheRun.
func TestUnprovenUncutKeepsTheCut(t *testing.T) {
	ctx := context.Background()
	for _, out := range []string{tr.OutcomeUnknown, tr.OutcomeRefused} {
		events := []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(3, "host0"), {AfterOp: 4, Action: FaultKill, Process: "p1"}, {AfterOp: 5, Action: FaultRestart, Process: "p1"}}
		f, actx, calls, _ := netCutRunAnswering(t, bounded85(), events, map[string]string{FaultNetUncut: out})
		_ = f.afterOp(ctx, actx, 1)
		_ = f.afterOp(ctx, actx, 2)
		err := f.afterOp(ctx, actx, 3)
		if err == nil || !errors.Is(err, errCutUnresolved) || f.cut != "host0" {
			t.Fatalf("%s uncut: err %v, cut %q", out, err, f.cut)
		}
		want := "net_cut " + strings.TrimSpace(strings.Repeat("net_uncut ", uncutAttempts))
		if got := strings.Join(*calls, " "); got != want {
			t.Fatalf("%s uncut: calls %q, want %q (no healthy point, no next fault)", out, got, want)
		}
		_ = actx.History.Close()
		recorded := false
		for _, r := range readRecs(t, actx.History.Path()) {
			if r.Verb == "net_cut_uncut_unproven" && r.Result["outcome"] == out && r.Result["host"] == "host0" {
				recorded = true
			}
		}
		if !recorded {
			t.Fatalf("%s uncut: no net_cut_uncut_unproven record", out)
		}
	}
	// The forced path and the finish keep it too.
	f, actx, _, clock := netCutRunAnswering(t, bounded85(), []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(5, "host0")}, map[string]string{FaultNetUncut: tr.OutcomeUnknown})
	_ = f.afterOp(ctx, actx, 1)
	*clock = clock.Add(time.Hour)
	if err := f.afterOp(ctx, actx, 2); !errors.Is(err, errCutUnresolved) || f.cut == "" {
		t.Fatalf("forced: %v, cut %q", err, f.cut)
	}
	f, actx, _, _ = netCutRunAnswering(t, bounded85(), []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(5, "host0")}, map[string]string{FaultNetUncut: tr.OutcomeUnknown})
	_ = f.afterOp(ctx, actx, 1)
	if err := f.finish(ctx, actx); !errors.Is(err, errCutUnresolved) || f.cut == "" {
		t.Fatalf("finish: %v, cut %q", err, f.cut)
	}
	// A retry that answers ok ends it as proven.
	n := 0
	f, actx, calls, _ := netCutRunAnswering(t, bounded85(), []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(2, "host0")}, nil)
	f.r.Handlers[FaultNetUncut] = func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		n++
		*calls = append(*calls, FaultNetUncut)
		out := tr.OutcomeUnknown
		if n == 2 {
			out = tr.OutcomeOK
		}
		return map[string]string{"value": out}, nil
	}
	_ = f.afterOp(ctx, actx, 1)
	if err := f.afterOp(ctx, actx, 2); err != nil || f.cut != "" || strings.Join(*calls, " ") != "net_cut net_uncut net_uncut healthy" {
		t.Fatalf("a retry answering ok: %v, cut %q, calls %q", err, f.cut, *calls)
	}
}

// bounded85 is the toy product with an 85 s span bound whose uncut states
// its own deadline (10 s).
func bounded85() spanDriver {
	return spanDriver{span: 85, bounds: map[string]time.Duration{FaultNetUncut: 10 * time.Second}}
}

// stepDriver is spanDriver with a declared rerun's attempts.
type stepDriver struct {
	spanDriver
	attempts map[string]int
}

func (d stepDriver) MaxAttempts(action string) int { return max(d.attempts[action], 1) }

func (d stepDriver) NeverRefused(action string) bool { return action == "probe" }

// The bound covers the whole step inside a cut, not the action alone: a
// negative's two observations before and one after, a refusal's
// observation after, and a rerun's observations between its attempts;
// an observation with no stated deadline bounds nothing. The uncut's
// reserve is its stated deadline, never zero when it states none (then no
// operation runs inside a cut); its retries run only while one more
// attempt still fits the bound.
func TestNetCutBoundCoversTheWholeStepAndTheUncutPolicy(t *testing.T) {
	ctx := context.Background()
	events := []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(5, "host0")}
	d := stepDriver{spanDriver: spanDriver{span: 85, bounds: map[string]time.Duration{"write": 20 * time.Second, "slow": 10 * time.Second,
		"observe": 30 * time.Second, FaultNetUncut: 10 * time.Second}}, attempts: map[string]int{"slow": 3}}
	run := func(o Op) string {
		t.Helper()
		f, actx, calls, clock := netCutRun(t, d, events)
		_ = f.afterOp(ctx, actx, 1)
		*clock = clock.Add(5 * time.Second)
		if _, err := f.stepOp(ctx, actx, f.r, o); err != nil {
			t.Fatal(err)
		}
		return strings.Join(*calls, " ")
	}
	w := Op{No: 2, Action: "write", Volume: "v1", Params: map[string]string{"volume": "v1"}}
	// An ordinary write: 20 s + one observation (30 s) after a refusal: 5 +
	// 50 + 10 < 85, inside the cut.
	if got := run(w); got != "net_cut write" {
		t.Fatalf("an ordinary write: %q", got)
	}
	// A negative write: 20 + three observations (90): not inside.
	neg := w
	neg.Negative = "a limit"
	if got := run(neg); !strings.HasPrefix(got, "net_cut net_uncut healthy") {
		t.Fatalf("a negative write with its observations: %q", got)
	}
	// A rerun of three attempts: 10 s each counted by OpBound, plus one
	// observation after and two between each re-issue (5 x 30): not inside.
	if got := run(Op{No: 2, Action: "slow", Volume: "v1", Params: map[string]string{"volume": "v1"}}); !strings.HasPrefix(got, "net_cut net_uncut healthy") {
		t.Fatalf("a rerun with its observations: %q", got)
	}
	// An action that never answers refused has no observation after it:
	// 20 s alone, even from 50 s in (50 + 20 + 10 < 85).
	d.bounds["probe"] = 20 * time.Second
	f, actx, calls, clock := netCutRun(t, d, events)
	_ = f.afterOp(ctx, actx, 1)
	*clock = clock.Add(50 * time.Second)
	f.r.Handlers["probe"] = f.r.Handlers["write"]
	if _, err := f.stepOp(ctx, actx, f.r, Op{No: 2, Action: "probe", Volume: "v1", Params: map[string]string{"volume": "v1"}}); err != nil || strings.Join(*calls, " ") != "net_cut write" {
		t.Fatalf("an unrefusable action: %v %q", err, *calls)
	}
	// An observation with no stated deadline: nothing runs inside the cut.
	d2 := d
	d2.bounds = map[string]time.Duration{"write": 20 * time.Second, FaultNetUncut: 10 * time.Second}
	f, actx, calls, _ = netCutRun(t, d2, events)
	_ = f.afterOp(ctx, actx, 1)
	_, _ = f.stepOp(ctx, actx, f.r, w)
	if got := strings.Join(*calls, " "); !strings.HasPrefix(got, "net_cut net_uncut") {
		t.Fatalf("an unbounded observation: %q", got)
	}
	// An uncut that states no deadline: no zero reserve; nothing runs inside.
	f, actx, calls, _ = netCutRun(t, spanDriver{span: 85, bounds: map[string]time.Duration{"write": 1 * time.Second, "observe": time.Second}}, events)
	_ = f.afterOp(ctx, actx, 1)
	_, _ = f.stepOp(ctx, actx, f.r, w)
	if got := strings.Join(*calls, " "); !strings.HasPrefix(got, "net_cut net_uncut") {
		t.Fatalf("an unbounded uncut: %q", got)
	}

	// The uncut's retries: each attempt takes its whole 10 s; the first two
	// answer unknown, the third ok. From 40 s in, all three fit: the cut ends.
	retry := func(at time.Duration) (*faultRun, error, []string) {
		f, actx, calls, clock := netCutRun(t, bounded85(), events)
		_ = f.afterOp(ctx, actx, 1)
		*clock = clock.Add(at)
		n := 0
		f.r.Handlers[FaultNetUncut] = func(context.Context, *tr.ActionContext, tr.Action) (map[string]string, error) {
			n++
			*calls = append(*calls, FaultNetUncut)
			*clock = clock.Add(10 * time.Second)
			if n == 3 {
				return map[string]string{"value": tr.OutcomeOK}, nil
			}
			return map[string]string{"value": tr.OutcomeUnknown}, nil
		}
		err := f.netUncut(ctx, actx, uncutEv(3, "host0"))
		return f, err, *calls
	}
	if f, err, calls := retry(40 * time.Second); err != nil || f.cut != "" || strings.Join(calls, " ") != "net_cut net_uncut net_uncut net_uncut healthy" {
		t.Fatalf("three attempts that fit: %v, cut %q, calls %q", err, f.cut, calls)
	}
	// From 66 s in, only the first fits (76 + 10 >= 85): no retry past the
	// bound; the cut stays, left to its fail-safe.
	if f, err, calls := retry(66 * time.Second); !errors.Is(err, errCutUnresolved) || f.cut == "" || strings.Join(calls, " ") != "net_cut net_uncut" {
		t.Fatalf("a retry past the bound: %v, cut %q, calls %q", err, f.cut, calls)
	}
}

// A replay keeps the physical protection: it follows the recorded forced
// uncut, AND still uncuts early when its own elapsed time reaches the
// bound, recording the divergence; the recorded uncut then finds the cut
// already ended and says so instead of failing.
func TestReplayKeepsTheElapsedTimeProtection(t *testing.T) {
	ctx := context.Background()
	f, actx, calls, clock := netCutRun(t, bounded85(), []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(6, "host0")})
	f.forcedUncuts = map[int]bool{4: true}
	_ = f.afterOp(ctx, actx, 1)
	*clock = clock.Add(80 * time.Second) // a slower replay: 80 + 10 >= 85 before op 4
	if err := f.afterOp(ctx, actx, 2); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy" {
		t.Fatalf("the slower replay did not uncut by its own time: %q", got)
	}
	for op := 3; op <= 7; op++ {
		if err := f.afterOp(ctx, actx, op); err != nil {
			t.Fatalf("after op %d: %v", op, err)
		}
	}
	if got := strings.Join(*calls, " "); got != "net_cut net_uncut healthy" {
		t.Fatalf("calls %q", got)
	}
	_ = actx.History.Close()
	var diverged, recordedLate bool
	for _, r := range readRecs(t, actx.History.Path()) {
		if r.Verb == "net_cut_forced_uncut" && r.Result["replay_divergence"] == true && r.Result["after_op"] == float64(2) {
			diverged = true
		}
		if r.Verb == "net_cut_replay_divergence" && r.Result["recorded_after_op"] == float64(4) {
			recordedLate = true
		}
	}
	if !diverged || !recordedLate {
		t.Fatalf("divergence records: forced early %v, the recorded one noted %v", diverged, recordedLate)
	}
}

// A replay skips the cuts the night skipped for nothing to probe
// (net_cut_skipped by after_op), runs nothing for their uncut, and
// ReadScript reads the record back.
func TestReplaySkipsTheRecordedSkippedCut(t *testing.T) {
	ctx := context.Background()
	f, actx, calls, _ := netCutRun(t, bounded85(), []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(3, "host0")})
	f.skippedCuts = map[int]bool{1: true}
	for op := 1; op <= 4; op++ {
		if err := f.afterOp(ctx, actx, op); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(*calls, " "); got != "" {
		t.Fatalf("a skipped cut ran: %q", got)
	}
	p := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_header", Result: map[string]any{"generator": "toy-f/1", "seed": "1", "ops": 4, "fault_restart_within": 3}})
	_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "fault_schedule", Result: FaultSchedule{Seed: 1, Events: []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(3, "host0")}}.Record()})
	_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_step", Result: map[string]any{"opno": 1, "action": "write", "params": map[string]any{}}})
	seq, _ := h.Invoke(tr.HistoryRecord{Op: "X.write", Verb: "write"})
	_ = h.Complete(seq, tr.OutcomeOK, nil)
	_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "net_cut_skipped", Result: map[string]any{"after_op": 1, "host": "host0"}})
	_ = h.Close()
	sc, err := ReadScript("toy", p, toyDriver{})
	if err != nil || !reflect.DeepEqual(sc.SkippedCuts, map[int]bool{1: true}) {
		t.Fatalf("%v %v", sc.SkippedCuts, err)
	}
}

// lookDriver is the toy product with a fence (FenceProber: a write of v1
// probes it, 20 s) and a cut look (CutLooker) bounded by look.
type lookDriver struct {
	spanDriver
	look time.Duration
}

func (lookDriver) FenceProbe(o Op) bool { return o.Action == "write" && o.Volume == "v1" }
func (lookDriver) FenceSeconds() int    { return 20 }
func (d lookDriver) CutLook(host string) (Op, time.Duration) {
	return Op{Action: "look", Params: map[string]string{"cut_host": host}}, d.look
}

// The CutLooker hook, driven by a toy driver: the look runs once per cut
// that runs, inside the fence hold (after the cut, before the cut's first
// fence probe), never again in the same cut (a second probe), and again in
// the next cut; the hold's wait is recomputed after it, so the first probe
// is invoked exactly at the cut + the fence (not later by the look's
// time, never earlier), and the hold's record says what the look took and
// what was left. A look whose bound does not fit the wait left is not run;
// the probe still waits for the fence.
func TestCutLookerRunsOncePerCutInsideTheHold(t *testing.T) {
	ctx := context.Background()
	fence := 20 * time.Second
	type call struct {
		name string
		at   time.Duration // since the open cut
		cut  string
	}
	run := func(lookBound, before time.Duration) ([]call, []tr.HistoryRecord) {
		t.Helper()
		d := lookDriver{spanDriver: spanDriver{span: 85, bounds: map[string]time.Duration{"write": 20 * time.Second, "observe": time.Second, FaultNetUncut: 10 * time.Second}}, look: lookBound}
		events := []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(3, "host0"), cutEv(4, "host0", NetCutHeal), uncutEv(6, "host0")}
		f, actx, _, clock := netCutRun(t, d, events)
		f.sleep = func(_ context.Context, d time.Duration) error { *clock = clock.Add(d); return nil }
		var calls []call
		var cutAt time.Time
		rec := func(name string) {
			calls = append(calls, call{name: name, at: clock.Sub(cutAt), cut: f.cut})
		}
		inner := f.r.Handlers
		h := map[string]tr.ActionHandlerFunc{}
		for name, fn := range inner {
			name, fn := name, fn
			h[name] = func(c context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
				if name == FaultNetCut {
					cutAt = *clock
				}
				rec(name)
				return fn(c, actx, act)
			}
		}
		h["look"] = func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			if act.Params["cut_host"] != "host0" {
				t.Errorf("the look of %q", act.Params["cut_host"])
			}
			rec("look")
			*clock = clock.Add(3 * time.Second) // the look takes 3 s
			return map[string]string{"value": "observed"}, nil
		}
		f.r.Handlers = h
		w := func(no int) Op {
			return Op{No: no, Action: "write", Volume: "v1", Params: map[string]string{"volume": "v1"}}
		}
		for _, cut := range []int{1, 4} {
			if err := f.afterOp(ctx, actx, cut); err != nil {
				t.Fatal(err)
			}
			*clock = clock.Add(before)
			for no := cut + 1; no <= cut+2; no++ { // two probes in the cut
				if _, err := f.stepOp(ctx, actx, f.r, w(no)); err != nil {
					t.Fatal(err)
				}
				if err := f.afterOp(ctx, actx, no); err != nil {
					t.Fatal(err)
				}
			}
		}
		_ = actx.History.Close()
		return calls, readRecs(t, actx.History.Path())
	}
	calls, recs := run(10*time.Second, 2*time.Second)
	var names []string
	for _, c := range calls {
		names = append(names, c.name)
	}
	if got := strings.Join(names, " "); got != "net_cut look write write net_uncut healthy net_cut look write write net_uncut healthy" {
		t.Fatalf("calls %q", got)
	}
	probes := 0
	for i, c := range calls {
		switch c.name {
		case "look":
			if c.cut != "host0" || c.at != 2*time.Second {
				t.Fatalf("the look at %v into the cut (cut %q), want 2 s, inside it", c.at, c.cut)
			}
		case "write":
			if calls[i-1].name == "look" { // the cut's first probe
				probes++
				if c.at != fence {
					t.Fatalf("the first probe at %v into the cut, want the fence %v (the wait recomputed after the 3 s look)", c.at, fence)
				}
			}
		}
	}
	if probes != 2 {
		t.Fatalf("%d first probes after a look, want one per cut", probes)
	}
	waits := 0
	for _, r := range recs {
		if r.Verb == "net_cut_fence_wait" {
			waits++
			if r.Result["looked_seconds"] != float64(3) || r.Result["waited_seconds"] != float64(15) || r.Result["host"] != "host0" {
				t.Fatalf("the hold's record %+v: want the look's 3 s and 20 - 2 - 3 = 15 s waited", r.Result)
			}
		}
	}
	if waits != 2 {
		t.Fatalf("%d fence waits, want one per cut", waits)
	}
	// A look whose bound does not fit what is left of the wait (12 s in:
	// 8 s left, the bound 10 s) is not run; the probe still waits.
	calls, recs = run(10*time.Second, 12*time.Second)
	for _, c := range calls {
		if c.name == "look" {
			t.Fatalf("a look past its fit ran: %+v", calls)
		}
		if c.name == "write" && c.at < fence {
			t.Fatalf("a probe at %v into the cut, before the fence", c.at)
		}
	}
	for _, r := range recs {
		if r.Verb == "net_cut_fence_wait" && (r.Result["looked_seconds"] != nil || r.Result["waited_seconds"] != float64(8)) {
			t.Fatalf("the hold's record without a look %+v", r.Result)
		}
	}
}

// beforeDriver observes the subject of a "write" right before it (BeforeObserver).
type beforeDriver struct{ stepDriver }

func (beforeDriver) ObserveBefore(o Op) bool { return o.Action == "write" }

// An operation the driver asks to be observed right before (BeforeObserver) gets one observation of each
// subject right before it, outside or inside a cut, and the cut's bound counts it.
func TestObservationBeforeAnOperationIsTakenAndBounded(t *testing.T) {
	ctx := context.Background()
	events := []FaultEvent{cutEv(1, "host0", NetCutHeal), uncutEv(5, "host0")}
	bounds := map[string]time.Duration{"write": 20 * time.Second, "observe": 30 * time.Second, FaultNetUncut: 10 * time.Second}
	w := Op{No: 2, Action: "write", Volume: "v1", Params: map[string]string{"volume": "v1"}}
	run := func(d Driver) string {
		t.Helper()
		f, actx, calls, clock := netCutRun(t, d, events)
		_ = f.afterOp(ctx, actx, 1)
		*clock = clock.Add(5 * time.Second)
		if _, err := f.stepOp(ctx, actx, f.r, w); err != nil {
			t.Fatal(err)
		}
		return strings.Join(*calls, " ")
	}
	// Without it: the write and the observation after a refusal (5 + 20 + 30 + 10 < 85), inside the cut.
	if got := run(stepDriver{spanDriver: spanDriver{span: 85, bounds: bounds}}); got != "net_cut write" {
		t.Fatalf("without an observation before: %q", got)
	}
	// With it: one more observation (5 + 20 + 60 + 10 >= 85): the run uncuts first, then observes, then writes.
	if got := run(beforeDriver{stepDriver{spanDriver: spanDriver{span: 85, bounds: bounds}}}); got != "net_cut net_uncut healthy observe write" {
		t.Fatalf("with an observation before: %q", got)
	}
	// Outside any cut: observe, then write.
	f, actx, calls, _ := netCutRun(t, beforeDriver{stepDriver{spanDriver: spanDriver{span: 85, bounds: bounds}}}, nil)
	if _, err := f.stepOp(ctx, actx, f.r, w); err != nil || strings.Join(*calls, " ") != "observe write" {
		t.Fatalf("outside a cut: %v %q", err, *calls)
	}
	// A negative already has its two observations before: none is added.
	neg := w
	neg.Negative = "a limit"
	f, actx, calls, _ = netCutRun(t, beforeDriver{stepDriver{spanDriver: spanDriver{span: 85, bounds: bounds}}}, nil)
	if _, err := f.stepOp(ctx, actx, f.r, neg); err != nil || strings.Join(*calls, " ") != "observe observe write observe" {
		t.Fatalf("a negative: %v %q", err, *calls)
	}
}
