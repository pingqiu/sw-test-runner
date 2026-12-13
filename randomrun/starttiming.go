package randomrun

import (
	"context"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// StartTimer is a Driver whose product states a timing rule for a start:
// after an ok completion of action after on a subject, the subject's next
// invocation of action then comes within within of that completion, or not
// before notBefore after it (ok false: no rule). The model may owe the start
// at once, but what the run does between two proposals (a scheduled fault
// and its healthy wait, a net cut's guard, the end of a fault run) takes
// time the model does not see: the runner guards the dispatch itself
// (startGuard), on its own clock.
type StartTimer interface {
	StartTiming() (after, then string, within, notBefore time.Duration, ok bool)
}

// startMargin is the guard's slack on each side of the rule, for the time
// between the guard's reading of the clock and the records the rule is
// judged on: the after action's completion is recorded just before the
// guard reads it done, and the start's gen_step and invocation are recorded
// just after the guard lets it go (no observation comes between for a
// start: it is no negative). Both are milliseconds; one second covers a
// slow history write (each record is synced) many times over.
const startMargin = time.Second

// VerbStartWait is the record of a start the guard held: the gap since its
// after action's completion was past within (less the margin) and before
// notBefore, so the start waits until notBefore (plus the margin) after it.
const VerbStartWait = "start_wait"

// startGuard holds a start whose dispatch now would land inside its rule's
// forbidden interval until that interval has passed.
type startGuard struct {
	after, then       string
	within, notBefore time.Duration
	done              map[string]time.Time // subject -> its after action's ok completion, until its next start
	now               func() time.Time
	sleep             func(ctx context.Context, d time.Duration) error
}

// newStartGuard is the guard of d's rule (nil when d states none).
func newStartGuard(d Driver, now func() time.Time, sleep func(ctx context.Context, d time.Duration) error) *startGuard {
	st, ok := d.(StartTimer)
	if !ok {
		return nil
	}
	after, then, within, notBefore, ok := st.StartTiming()
	if !ok || after == "" || then == "" || within <= 0 || notBefore <= within {
		return nil
	}
	return &startGuard{after: after, then: then, within: within, notBefore: notBefore, done: map[string]time.Time{}, now: now, sleep: sleep}
}

// before runs right before o is dispatched: a start of a subject whose after
// action completed ok is let go at once while within (less the margin) of
// that completion or at notBefore after it and later; between, it waits
// until notBefore plus the margin after the completion, recorded first
// (start_wait). Any start, whatever it answers, is the subject's next one:
// the rule is spent.
func (g *startGuard) before(ctx context.Context, actx *tr.ActionContext, o Op) error {
	if g == nil || o.Action != g.then {
		return nil
	}
	at, ok := g.done[o.Volume]
	if !ok {
		return nil
	}
	delete(g.done, o.Volume)
	elapsed := g.now().Sub(at)
	if elapsed+startMargin <= g.within || elapsed >= g.notBefore+startMargin {
		return nil
	}
	wait := g.notBefore + startMargin - elapsed
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: VerbStartWait, Volume: o.Volume, Result: map[string]any{
		"opno": o.No, "after": g.after, "then": g.then, "elapsed_seconds": elapsed.Seconds(), "waited_seconds": wait.Seconds(),
		"within_seconds": g.within.Seconds(), "not_before_seconds": g.notBefore.Seconds(), "margin_seconds": startMargin.Seconds()}}); err != nil {
		return err
	}
	return g.sleep(ctx, wait)
}

// learnt takes o's outcome: an ok completion of the after action starts its
// subject's rule, on the clock now.
func (g *startGuard) learnt(o Op, outcome string) {
	if g == nil || o.Action != g.after || outcome != tr.OutcomeOK {
		return
	}
	g.done[o.Volume] = g.now()
}
