package randomrun

import (
	"context"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// startDriver is the toy driver with a product timing rule for a start: after
// an ok "move" of a subject, its next "attach" is dispatched within 30 s of
// the move's completion, or not before 65 s after it.
type startDriver struct{ toyDriver }

func (startDriver) StartTiming() (after, then string, within, notBefore time.Duration, ok bool) {
	return "move", "attach", 30 * time.Second, 65 * time.Second, true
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
		actx, _ := rerunHistory(t)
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
	}
}
