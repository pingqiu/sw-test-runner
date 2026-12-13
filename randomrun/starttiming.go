package randomrun

import (
	"context"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// StartRule is a product's timing rule for a start: after an ok completion
// of the after action (recorded as AfterVerb) on a subject, the subject's
// next invocation of the then action (recorded as ThenVerb) comes within
// Within of that completion, or not before NotBefore after it.
type StartRule struct {
	AfterAction, ThenAction string
	AfterVerb, ThenVerb     string
	Within, NotBefore       time.Duration
}

// StartTimer is a Driver whose product states a StartRule (ok false: none).
// The model may owe the start at once, but what the run does between two
// proposals (a scheduled fault and its healthy wait, a net cut's guard, the
// end of a fault run) and what a handler does before it records the
// invocation (the declared executor's watcher check) take time the model
// does not see: the runner guards the start twice (startGuard), at its
// dispatch on the runner's clock and, exactly, at its recorded invocation.
type StartTimer interface {
	StartRule() (StartRule, bool)
}

// startMargin is the dispatch guard's slack on each side of the rule: it
// reads the runner's clock, and the records the rule is judged on lie just
// before (the after action's completion) and just after (the start's
// gen_step) its readings. The invocation gate needs none: it decides on the
// stamp the invocation record takes, against the completion record's own
// stamp.
const startMargin = time.Second

// VerbStartWait is the record of a start held by the rule: at its dispatch
// (gate "dispatch") or at its invocation (gate "invocation"), the gap since
// its after action's completion was past within and before not-before, so
// the start waits until not-before after it.
const VerbStartWait = "start_wait"

// startGuard holds a start whose dispatch or invocation now would land
// inside its rule's forbidden interval until that interval has passed.
type startGuard struct {
	rule  StartRule
	done  map[string]time.Time // subject -> its after action's ok completion (runner clock), until its next start's dispatch
	spent map[string]int64     // subject -> the completion stamp whose start was invoked (invocation gate, under the history's lock)
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
}

// newStartGuard is the guard of d's rule (nil when d states none).
func newStartGuard(d Driver, now func() time.Time, sleep func(ctx context.Context, d time.Duration) error) *startGuard {
	st, ok := d.(StartTimer)
	if !ok {
		return nil
	}
	r, ok := st.StartRule()
	if !ok || r.AfterAction == "" || r.ThenAction == "" || r.AfterVerb == "" || r.ThenVerb == "" || r.Within <= 0 || r.NotBefore <= r.Within {
		return nil
	}
	return &startGuard{rule: r, done: map[string]time.Time{}, spent: map[string]int64{}, now: now, sleep: sleep}
}

// before runs right before o is dispatched. It sets the invocation gate on
// the run's history (the exact guard). Then a start of a subject whose
// after action completed ok is let go at once while within (less the
// margin) of that completion or at not-before (plus the margin) and later;
// between, it waits until not-before plus the margin after the completion,
// recorded first (start_wait, gate dispatch). Any start dispatched spends
// this guard's rule.
func (g *startGuard) before(ctx context.Context, actx *tr.ActionContext, o Op) error {
	if g == nil {
		return nil
	}
	if actx.History != nil {
		actx.History.SetInvokeGate(g.gate)
	}
	if o.Action != g.rule.ThenAction {
		return nil
	}
	at, ok := g.done[o.Volume]
	if !ok {
		return nil
	}
	delete(g.done, o.Volume)
	elapsed := g.now().Sub(at)
	if elapsed+startMargin <= g.rule.Within || elapsed >= g.rule.NotBefore+startMargin {
		return nil
	}
	wait := g.rule.NotBefore + startMargin - elapsed
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: VerbStartWait, Volume: o.Volume, Result: map[string]any{
		"gate": "dispatch", "opno": o.No, "after": g.rule.AfterVerb, "then": g.rule.ThenVerb, "elapsed_seconds": elapsed.Seconds(), "waited_seconds": wait.Seconds(),
		"within_seconds": g.rule.Within.Seconds(), "not_before_seconds": g.rule.NotBefore.Seconds(), "margin_seconds": startMargin.Seconds()}}); err != nil {
		return err
	}
	return g.sleep(ctx, wait)
}

// gate is the history's invocation gate: an invocation of the start verb on
// a subject whose after verb last completed ok at stamp t, its first since
// then, is recorded at once while its own stamp is within Within of t or at
// NotBefore and later; between, it waits until t + NotBefore, an
// observation start_wait (gate invocation) recorded first. Decided on the
// invocation's own stamp, against the completion record's: no margin. Any
// invocation of the start verb spends the rule for that completion.
func (g *startGuard) gate(r tr.HistoryRecord, stamp int64, lastOK func(volume, verb string) (int64, bool)) (time.Duration, *tr.HistoryRecord) {
	if r.Verb != g.rule.ThenVerb || r.Volume == "" {
		return 0, nil
	}
	t, ok := lastOK(r.Volume, g.rule.AfterVerb)
	if !ok {
		return 0, nil
	}
	if s, ok := g.spent[r.Volume]; ok && s == t {
		return 0, nil
	}
	elapsed := time.Duration(stamp - t)
	if elapsed <= g.rule.Within || elapsed >= g.rule.NotBefore {
		g.spent[r.Volume] = t
		return 0, nil
	}
	wait := g.rule.NotBefore - elapsed
	return wait, &tr.HistoryRecord{Client: "gen", Verb: VerbStartWait, Volume: r.Volume, Result: map[string]any{
		"gate": "invocation", "op": r.Op, "after": g.rule.AfterVerb, "then": g.rule.ThenVerb, "elapsed_seconds": elapsed.Seconds(), "waited_seconds": wait.Seconds(),
		"within_seconds": g.rule.Within.Seconds(), "not_before_seconds": g.rule.NotBefore.Seconds()}}
}

// learnt takes o's outcome: an ok completion of the after action starts its
// subject's rule for the dispatch guard, on the runner's clock now.
func (g *startGuard) learnt(o Op, outcome string) {
	if g == nil || o.Action != g.rule.AfterAction || outcome != tr.OutcomeOK {
		return
	}
	g.done[o.Volume] = g.now()
}
