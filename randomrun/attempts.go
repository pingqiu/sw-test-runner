package randomrun

// The driver's rerun: an action whose description declares one (an operator
// page tells the operator to run the same command again for an answer) is
// RE-ISSUED by the driver, never looped inside the action. Each attempt is
// its own handler call and its own operation in the history (an invoke and a
// complete with "attempt": n). Refused reruns and typed same-request replays
// have separate rules. A refusal is observed twice: right after it (the
// "after" of attempt n) and right before attempt n+1, after the pause (its
// "before"). The checkers judge every refused attempt as they judge any
// refusal, and the two observations are a baseline pair across the pause.
// The last attempt's outcome is the call's.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// VerbRerunGuard is the observe record the driver writes when the
// wall-clock guard (not the count) ended a request's attempts: {action,
// attempt, elapsed_ms}, on the subject. The checkers take the limit that
// request probed as not judged (C5 UNKNOWN).
const VerbRerunGuard = "rerun_guard"

// Attempts runs one call act of handler h on subject: one attempt, or, when
// rr declares a rerun of act.Action (RequestArg not ""), attempt 1 and,
// while rr says so, attempt n+1 after its pause, each with AttemptParam
// set. observe records an observation of the subject and returns its
// record's result. With nil observe, an unknown can only be re-issued on a
// declared same-request replay answer. The observations:
//   - a refused attempt that is re-issued: right after it, and again right
//     before the next attempt, after the pause (a baseline pair);
//   - an action whose unknown can be placed (rr.Placeable): one before the
//     first attempt, and one right after each unknown with a page-named
//     answer (Rerun's why "place"), which places that attempt (rr.Place):
//     did_not re-issues it after the pause, with that observation as the next
//     attempt's "before"; took_effect, third or not_placed (or names not
//     recorded) ends the attempts, the attempt's outcome staying unknown in
//     the history for the checkers to place by the same observation. The
//     output then carries "placement" (the outcome) and "placement_why".
//
// When the guard ends the attempts, a VerbRerunGuard record says so. It
// returns the last attempt's output and the number of attempts made (0 for
// an action with no declared rerun). A step that sets AttemptParam itself is
// a runner error: only the driver numbers attempts. A context ended during a
// pause returns the last attempt's output, as an attempt that was not made.
func Attempts(ctx context.Context, actx *tr.ActionContext, h tr.ActionHandlerFunc, act tr.Action, rr Rerunner, subject string, observe func() (map[string]any, error)) (map[string]string, int, error) {
	if _, set := act.Params[AttemptParam]; set {
		return nil, 0, fmt.Errorf("%s: %s is the driver's to set, not a step's", act.Action, AttemptParam)
	}
	if rr == nil || rr.RequestArg(act.Action) == "" {
		out, err := h(ctx, actx, act)
		return out, 0, err
	}
	// before is the latest observation of the subject the driver made: the
	// "before" a placement of the next attempt reads.
	var before map[string]any
	if observe != nil && rr.Placeable(act.Action) {
		b, err := observe()
		if err != nil {
			return nil, 0, err
		}
		before = b
	}
	start := time.Now()
	replay, _ := rr.(ReplayRerunner)
	var replaying bool
	for n := 1; ; n++ {
		p := make(map[string]string, len(act.Params)+1)
		for k, v := range act.Params {
			p[k] = v
		}
		p[AttemptParam] = fmt.Sprint(n)
		call := act
		call.Params = p
		out, err := h(ctx, actx, call)
		if err != nil {
			return nil, n, err
		}
		if replay != nil {
			budget, spacing := replay.Replay(act.Action, act.Params, out)
			if budget > 0 {
				if !replaying {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, budget)
					defer cancel()
					replaying = true
				}
				if !waitToReplay(ctx, spacing) {
					return out, n, nil
				}
				continue
			}
			if replaying {
				return out, n, nil // the original request answered or became ambiguous in another way
			}
		}
		elapsed := time.Since(start)
		again, pause, why := rr.Rerun(act.Action, act.Params, n, elapsed, out)
		if why == "place" {
			// An unknown with a page-named answer: never re-issued without
			// first observing and placing it.
			if observe == nil || before == nil {
				actx.Log("  %s attempt %d: unknown, and no observation to place it: not re-issued", act.Action, n)
				return out, n, nil
			}
			after, err := observe()
			if err != nil {
				return nil, n, err
			}
			placed, pwhy, ok := rr.Place(act.Action, act.Params, before, after)
			out = withPlacement(out, placed, pwhy)
			if !ok || placed != PlacedDidNot {
				actx.Log("  %s attempt %d: unknown, placed %s (%s): not re-issued", act.Action, n, placed, pwhy)
				return out, n, nil
			}
			actx.Log("  %s attempt %d: unknown, placed %s (%s): re-issued", act.Action, n, placed, pwhy)
			before = after
			select {
			case <-ctx.Done():
				return out, n, nil
			case <-time.After(pause):
			}
			continue
		}
		if !again {
			if why == "guard" {
				actx.Log("  %s: the wall-clock guard ended the reruns after attempt %d", act.Action, n)
				if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: VerbRerunGuard, Volume: subject,
					Result: map[string]any{"action": act.Action, "attempt": n, "elapsed_ms": elapsed.Milliseconds()}}); err != nil {
					return nil, n, err
				}
			}
			return out, n, nil
		}
		// A refused attempt is re-issued (Rerun). Observe right after it (its
		// "after") and again right before the next attempt, after the pause
		// (the next one's "before"): the two are a baseline pair, so work the
		// product does in the background during the pause shows as a
		// baseline difference, blamed on neither attempt.
		if observe != nil {
			if _, err := observe(); err != nil {
				return nil, n, err
			}
		}
		select {
		case <-ctx.Done():
			return out, n, nil
		case <-time.After(pause):
		}
		if observe != nil {
			b, err := observe()
			if err != nil {
				return nil, n, err
			}
			before = b
		}
	}
}

// waitToReplay will not dispatch at the deadline, even if the wait timer
// and the deadline both become ready together.
func waitToReplay(ctx context.Context, spacing time.Duration) bool {
	end, _ := ctx.Deadline()
	if time.Until(end) <= spacing {
		<-ctx.Done()
		return false
	}
	timer := time.NewTimer(spacing)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil && time.Now().Before(end)
	}
}

// The placement outcomes Rerunner.Place answers (one enumeration with the
// product's placement table).
const (
	PlacedTookEffect = "took_effect"
	PlacedDidNot     = "did_not"
	PlacedThird      = "third"
	PlacedNotPlaced  = "not_placed"
)

// withPlacement is out with the placement of its attempt.
func withPlacement(out map[string]string, placed, why string) map[string]string {
	o := make(map[string]string, len(out)+2)
	for k, v := range out {
		o[k] = v
	}
	o["placement"], o["placement_why"] = placed, why
	return o
}

// LastObservation is the result of the last observation of subject in the
// history (an observe record with verb VerbObserve on it): what the driver
// just observed, read back as the model reads observations (the record, not
// the handler's answer). nil when there is none.
func LastObservation(h *tr.History, subject string) (map[string]any, error) {
	return LastObserved(h, VerbObserve, subject)
}

// LastObserved is the result of the last observe record of verb about
// subject in the history (nil when there is none).
func LastObserved(h *tr.History, verb, subject string) (map[string]any, error) {
	r, err := LastObservedRecord(h, verb, subject)
	if r == nil || err != nil {
		return nil, err
	}
	if r.Result == nil {
		return map[string]any{}, nil
	}
	return r.Result, nil
}

// ObservedWithin are the observe records of verb about subject whose seq
// lies from fromSeq up to (not including) toSeq, in history order: the
// records appended while an observation ran (v3_op_await binds each try to
// its own record by the history's next seq read around it, History.NextSeq).
func ObservedWithin(h *tr.History, verb, subject string, fromSeq, toSeq uint64) ([]tr.HistoryRecord, error) {
	f, err := os.Open(h.Path())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []tr.HistoryRecord
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 1<<20), 64<<20)
	want, _ := json.Marshal(verb)
	field := append([]byte(`"verb":`), want...)
	for s.Scan() {
		if !bytes.Contains(s.Bytes(), field) {
			continue
		}
		var r tr.HistoryRecord
		if json.Unmarshal(s.Bytes(), &r) == nil && r.Kind == tr.HistoryObserve && r.Verb == verb && r.Volume == subject &&
			r.Seq >= fromSeq && r.Seq < toSeq {
			out = append(out, r)
		}
	}
	return out, s.Err()
}

// LastObservedRecord is the last observe record of verb about subject in
// the history, whole (its seq and clocks with its result), or nil when
// there is none.
func LastObservedRecord(h *tr.History, verb, subject string) (*tr.HistoryRecord, error) {
	f, err := os.Open(h.Path())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var last *tr.HistoryRecord
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 1<<20), 64<<20)
	// A line without the verb's JSON field cannot match: skipped before it
	// is decoded (a history of many writes is read at every try of an await).
	want, _ := json.Marshal(verb)
	field := append([]byte(`"verb":`), want...)
	for s.Scan() {
		if !bytes.Contains(s.Bytes(), field) {
			continue
		}
		var r tr.HistoryRecord
		if json.Unmarshal(s.Bytes(), &r) == nil && r.Kind == tr.HistoryObserve && r.Verb == verb && r.Volume == subject {
			last = &r
		}
	}
	return last, s.Err()
}
