package randomrun

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// startDriver is the toy driver with a product timing rule for a start: after
// an ok "move" of a subject, its next "attach" is dispatched within 30 s of
// the move's completion, or not before 65 s after it.
type startDriver struct{ toyDriver }

func (startDriver) StartRule() (StartRule, bool) {
	return StartRule{AfterAction: "move", ThenAction: "attach", AfterVerb: "move", ThenVerb: "attach", Within: 30 * time.Second, NotBefore: 65 * time.Second}, true
}

// startRunner is a Runner over toy handlers on a fake runner clock: "move"
// and "attach" record their invoke and complete (attach notes the clock at
// its dispatch), "kill" and "restart" likewise, the healthy handler answers
// healthy and its first look costs recover of the clock (a fault's healthy
// wait), "observe" records an observation. Sleep advances the clock.
type startRunner struct {
	clock    time.Time
	recover  time.Duration
	healthy  int
	moveDone time.Time
	attachAt []time.Time
}

func (x *startRunner) runner(d Driver) Runner {
	rec := func(verb string) tr.ActionHandlerFunc {
		return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			if verb == "attach" {
				x.attachAt = append(x.attachAt, x.clock)
			}
			seq, err := actx.History.Invoke(tr.HistoryRecord{Op: "T." + verb, Verb: verb, Volume: act.Params["volume"]})
			if err != nil {
				return nil, err
			}
			if verb == "move" {
				x.moveDone = x.clock
			}
			return map[string]string{"value": tr.OutcomeOK}, actx.History.Complete(seq, tr.OutcomeOK, nil)
		}
	}
	return Runner{Name: "t", Node: "n", Driver: d,
		Now: func() time.Time { return x.clock },
		Sleep: func(_ context.Context, dur time.Duration) error {
			x.clock = x.clock.Add(dur)
			return nil
		},
		Handlers: map[string]tr.ActionHandlerFunc{
			"move": rec("move"), "attach": rec("attach"), "kill": rec(VerbKill), "restart": rec(VerbRestart),
			"healthy": func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
				if act.Params["look"] != "" {
					return map[string]string{"value": "ok", DownKey: ""}, nil
				}
				x.healthy++
				if x.healthy == 1 {
					x.clock = x.clock.Add(x.recover)
				}
				return map[string]string{"value": "ok", HealthyKey: HealthyTrue}, actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: VerbHealthy, Result: map[string]any{"healthy": true}})
			},
			"observe": func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
				return map[string]string{"value": "observed"}, actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: VerbObserve, Volume: act.Params["volume"]})
			},
		}}
}

// A start after a clean move never lands 30-65 s after it on the runner's
// clock. The model owes the start right after the move, but a scheduled
// fault runs first (a kill and its restart after operation 1), and the
// restart's healthy point takes the clock past 30 s: dispatched then, the start would fall in the interval
// the product's rule forbids (the TM row). The start is dispatched within
// 30 s of the move's completion or not before 65 s after it, whatever ran
// between. Each recovery time is tried: short (the start goes at once,
// within 30 s), inside the interval (the start waits), long (past 65 s,
// at once).
func TestAStartAfterACleanMoveNeverLandsInTheForbiddenInterval(t *testing.T) {
	for _, recover := range []time.Duration{5 * time.Second, 40 * time.Second, 50 * time.Second, 80 * time.Second} {
		x := &startRunner{clock: time.Unix(1000, 0), recover: recover}
		r := x.runner(startDriver{})
		actx, p := rerunHistory(t)
		fr := newFaultRun(r, []FaultEvent{{AfterOp: 1, Action: FaultKill, Process: "p1"}, {AfterOp: 1, Action: FaultRestart, Process: "p1"}}, nil,
			map[string]any{"fault_restart_within": 20}, nil)
		ctx := context.Background()
		move := Op{No: 1, Action: "move", Volume: "v1", Params: map[string]string{"volume": "v1"}}
		got, err := fr.stepOp(ctx, actx, r, move)
		if err != nil || got != tr.OutcomeOK {
			t.Fatalf("recover %v: move %q %v", recover, got, err)
		}
		fr.note(move, got)
		if err := fr.afterStep(ctx, actx); err != nil {
			t.Fatal(err)
		}
		if err := fr.afterOp(ctx, actx, 1); err != nil {
			t.Fatal(err)
		}
		start := Op{No: 2, Action: "attach", Volume: "v1", Params: map[string]string{"volume": "v1", "host": "1"}, Forced: "move-start"}
		if got, err := fr.stepOp(ctx, actx, r, start); err != nil || got != tr.OutcomeOK {
			t.Fatalf("recover %v: attach %q %v", recover, got, err)
		}
		actx.History.Close()
		if len(x.attachAt) != 1 {
			t.Fatalf("recover %v: %d attaches", recover, len(x.attachAt))
		}
		gap := x.attachAt[0].Sub(x.moveDone)
		t.Logf("recover %v: healthy %d, gap %v", recover, x.healthy, gap)
		if gap > 30*time.Second && gap < 65*time.Second {
			t.Fatalf("recover %v: the start after the clean move was dispatched %v after its completion, inside (30 s, 65 s)", recover, gap)
		}
		if recover < 30*time.Second && gap > 30*time.Second {
			t.Fatalf("recover %v: the start waited (%v) though it could go within 30 s", recover, gap)
		}
		// A held start is recorded (start_wait) before its gen_step, with
		// the time it waited; a start let go at once has no such record.
		_, recs := inOpShape(t, p)
		var waits []tr.HistoryRecord
		step := -1
		for i, r := range recs {
			if r.Verb == VerbStartWait {
				waits = append(waits, r)
				if step >= 0 {
					t.Fatalf("recover %v: start_wait after the start's gen_step", recover)
				}
			}
			if r.Verb == "gen_step" && r.Result["opno"] == float64(2) {
				step = i
			}
		}
		held := recover > 29*time.Second && recover < 66*time.Second
		if held != (len(waits) == 1) || len(waits) > 1 {
			t.Fatalf("recover %v: %d start_wait records, held %v", recover, len(waits), held)
		}
		if held {
			w := waits[0]
			if w.Volume != "v1" || w.Client != "gen" || w.Result["waited_seconds"] != (66*time.Second-recover).Seconds() || w.Result["opno"] != float64(2) {
				t.Fatalf("recover %v: start_wait %+v", recover, w)
			}
		}
	}
}

// The guard's margin, on each side: a start 29.5 s after the move is held
// (its gen_step and invocation records come just after the guard reads the
// clock), to 66 s; one at 29 s goes at once; one at 65.5 s is held to 66 s;
// one at 66 s goes. Only the next start after a move is guarded, and a move
// answered other than ok starts no rule.
func TestTheStartGuardsMarginAndScope(t *testing.T) {
	for _, c := range []struct {
		elapsed, want time.Duration
	}{{29 * time.Second, 29 * time.Second}, {29500 * time.Millisecond, 66 * time.Second}, {65500 * time.Millisecond, 66 * time.Second}, {66 * time.Second, 66 * time.Second}} {
		clock := time.Unix(1000, 0)
		g := newStartGuard(startDriver{}, func() time.Time { return clock }, func(_ context.Context, d time.Duration) error { clock = clock.Add(d); return nil })
		actx, _ := rerunHistory(t)
		t0 := clock
		g.learnt(Op{Action: "move", Volume: "v1"}, tr.OutcomeOK)
		clock = clock.Add(c.elapsed)
		start := Op{No: 2, Action: "attach", Volume: "v1"}
		if err := g.before(context.Background(), actx, start); err != nil {
			t.Fatal(err)
		}
		if got := clock.Sub(t0); got != c.want {
			t.Errorf("start %v after the move dispatched at %v, want %v", c.elapsed, got, c.want)
		}
		// The rule is spent: a second attach of v1 is not held.
		clock = t0.Add(40 * time.Second)
		if err := g.before(context.Background(), actx, start); err != nil || clock.Sub(t0) != 40*time.Second {
			t.Errorf("a second start after one move was held: %v %v", clock.Sub(t0), err)
		}
		actx.History.Close()
	}
	clock := time.Unix(1000, 0)
	g := newStartGuard(startDriver{}, func() time.Time { return clock }, func(_ context.Context, d time.Duration) error { clock = clock.Add(d); return nil })
	actx, _ := rerunHistory(t)
	defer actx.History.Close()
	g.learnt(Op{Action: "move", Volume: "v1"}, tr.OutcomeUnknown)
	clock = clock.Add(40 * time.Second)
	if err := g.before(context.Background(), actx, Op{Action: "attach", Volume: "v1"}); err != nil || clock.Sub(time.Unix(1000, 0)) != 40*time.Second {
		t.Errorf("a move answered unknown held the start: %v", err)
	}
	if newStartGuard(toyDriver{}, time.Now, nil) != nil {
		t.Error("a driver with no rule has a guard")
	}
}

// fastStartDriver states the start rule scaled down (within 1.3 s, not
// before 2.6 s) so a control can run it on the real history clock.
type fastStartDriver struct{ toyDriver }

func (fastStartDriver) StartRule() (StartRule, bool) {
	return StartRule{AfterAction: "move", ThenAction: "attach", AfterVerb: "move", ThenVerb: "attach", Within: 1300 * time.Millisecond, NotBefore: 2600 * time.Millisecond}, true
}

// The rule is judged on the recorded stamps: the move's completion record
// and the start's invocation record. A handler may spend time after the
// runner let the start go and before it records the invocation (the
// declared executor's watcher check runs before History.Invoke and can take
// up to 20 s with a watched abandoned child). Here the attach handler
// spends 1.5 s there, on the real clock, with the rule scaled to 1.3 s /
// 2.6 s: let go at once after the move, its invocation would be stamped
// 1.5 s after the move's completion, inside the forbidden interval. The
// recorded gap must be within 1.3 s or not before 2.6 s.
func TestAStartIsGatedAtItsRecordedInvocation(t *testing.T) {
	const preInvoke = 1500 * time.Millisecond
	rec := func(verb string, delay time.Duration) tr.ActionHandlerFunc {
		return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			time.Sleep(delay) // the handler's own checks before its invocation record
			seq, err := actx.History.Invoke(tr.HistoryRecord{Op: "T." + verb, Verb: verb, Volume: act.Params["volume"]})
			if err != nil {
				return nil, err
			}
			return map[string]string{"value": tr.OutcomeOK}, actx.History.Complete(seq, tr.OutcomeOK, nil)
		}
	}
	r := Runner{Name: "t", Node: "n", Driver: fastStartDriver{}, Handlers: map[string]tr.ActionHandlerFunc{
		"move": rec("move", 0), "attach": rec("attach", preInvoke),
		"observe": func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			return map[string]string{"value": "observed"}, actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: VerbObserve, Volume: act.Params["volume"]})
		},
	}}
	actx, p := rerunHistory(t)
	fr := newFaultRun(r, nil, nil, map[string]any{}, nil)
	ctx := context.Background()
	if got, err := fr.stepOp(ctx, actx, r, Op{No: 1, Action: "move", Volume: "v1", Params: map[string]string{"volume": "v1"}}); err != nil || got != tr.OutcomeOK {
		t.Fatalf("move %q %v", got, err)
	}
	if got, err := fr.stepOp(ctx, actx, r, Op{No: 2, Action: "attach", Volume: "v1", Params: map[string]string{"volume": "v1"}, Forced: "move-start"}); err != nil || got != tr.OutcomeOK {
		t.Fatalf("attach %q %v", got, err)
	}
	actx.History.Close()
	_, recs := inOpShape(t, p)
	var moved, invoked int64 = -1, -1
	for _, r := range recs {
		switch {
		case r.Kind == tr.HistoryComplete && r.Verb == "move" && r.Outcome == tr.OutcomeOK:
			moved = r.MonoNs
		case r.Kind == tr.HistoryInvoke && r.Verb == "attach" && invoked < 0:
			invoked = r.MonoNs
		}
	}
	if moved < 0 || invoked < 0 {
		t.Fatalf("no move completion (%d) or attach invocation (%d) recorded", moved, invoked)
	}
	gap := time.Duration(invoked - moved)
	t.Logf("recorded gap from the move's completion to the start's invocation: %v", gap)
	// The hold is recorded before the invocation (start_wait, gate invocation).
	held := false
	for _, r := range recs {
		if r.Kind == tr.HistoryInvoke && r.Verb == "attach" {
			break
		}
		held = held || (r.Verb == VerbStartWait && r.Result["gate"] == "invocation" && r.Volume == "v1")
	}
	if gap >= 2600*time.Millisecond && !held {
		t.Errorf("the start was held to %v with no start_wait (gate invocation) before its invocation", gap)
	}
	if gap > 1300*time.Millisecond && gap < 2600*time.Millisecond {
		t.Fatalf("the start's invocation is recorded %v after the move's completion, inside (1.3 s, 2.6 s)", gap)
	}
}

// A fault replay's start guard installs its gate on the history through its
// steps (stepOpN); the gate is the replay's: once the replay returns, an
// attach invocation on the same history, 1.5 s after an ok move (inside the
// scaled rule's forbidden interval), is recorded at once, no start_wait.
func TestAReplayClearsItsInvocationGate(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src.jsonl")
	h, err := tr.OpenHistory(src)
	if err != nil {
		t.Fatal(err)
	}
	obs := func(verb, vol string, res map[string]any) {
		_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: verb, Volume: vol, Result: res})
	}
	op := func(verb, outcome string) {
		seq, _ := h.Invoke(tr.HistoryRecord{Op: "X." + verb, Verb: verb, Volume: "v1"})
		_ = h.Complete(seq, outcome, nil)
	}
	obs("gen_header", "", map[string]any{"generator": "toy-f/1", "seed": "1", "ops": 2, "fault_restart_within": 20})
	obs("fault_schedule", "", FaultSchedule{Seed: 1, Events: []FaultEvent{{AfterOp: 1, Action: FaultKill, Process: "p1"}, {AfterOp: 2, Action: FaultRestart, Process: "p1"}}}.Record())
	obs("gen_step", "v1", map[string]any{"opno": 1, "action": "move", "params": map[string]any{"volume": "v1"}})
	op("move", tr.OutcomeOK)
	op(VerbKill, tr.OutcomeOK)
	obs("gen_step", "v1", map[string]any{"opno": 2, "action": "attach", "params": map[string]any{"volume": "v1"}, "forced": "move-start"})
	op("attach", tr.OutcomeOK)
	_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: VerbHealthy, Result: map[string]any{"healthy": true}})
	op(VerbRestart, tr.OutcomeOK)
	_ = h.Close()

	rec := func(verb string) tr.ActionHandlerFunc {
		return func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			seq, err := actx.History.Invoke(tr.HistoryRecord{Op: "T." + verb, Verb: verb, Volume: act.Params["volume"]})
			if err != nil {
				return nil, err
			}
			return map[string]string{"value": tr.OutcomeOK}, actx.History.Complete(seq, tr.OutcomeOK, nil)
		}
	}
	r := Runner{Name: "t", Node: "n", Driver: fastStartDriver{}, Handlers: map[string]tr.ActionHandlerFunc{
		"move": rec("move"), "attach": rec("attach"), "kill": rec(VerbKill), "restart": rec(VerbRestart),
		"healthy": func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			if act.Params["look"] != "" {
				return map[string]string{"value": "ok", DownKey: ""}, nil
			}
			return map[string]string{"value": "ok", HealthyKey: HealthyTrue}, actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: VerbHealthy, Result: map[string]any{"healthy": true}})
		},
		"observe": func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			return map[string]string{"value": "observed"}, actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: VerbObserve, Volume: act.Params["volume"]})
		},
	}}
	actx, p := rerunHistory(t)
	if _, err := r.Replay(context.Background(), actx, src); err != nil {
		t.Fatalf("replay: %v", err)
	}
	// After the replay, on the same history: an ok move, 1.5 s, an attach.
	m, _ := actx.History.Invoke(tr.HistoryRecord{Op: "T.move", Verb: "move", Volume: "v1"})
	_ = actx.History.Complete(m, tr.OutcomeOK, nil)
	time.Sleep(1500 * time.Millisecond)
	t0 := time.Now()
	a, err := actx.History.Invoke(tr.HistoryRecord{Op: "T.attach", Verb: "attach", Volume: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	held := time.Since(t0)
	_ = actx.History.Complete(a, tr.OutcomeOK, nil)
	actx.History.Close()
	_, recs := inOpShape(t, p)
	waits := 0
	for _, x := range recs {
		if x.Verb == VerbStartWait {
			waits++
		}
	}
	if held > 500*time.Millisecond || waits != 0 {
		t.Fatalf("after the replay returned, an attach was held %v (%d start_wait records): the replay left its gate on the history", held, waits)
	}
}
