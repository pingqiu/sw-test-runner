package v3block

// v3_op_await (T5): an observation repeated until a named field of it
// changes, within a bound. Each try is the volume's ordinary observation
// (v3_op_observe, recorded as every observation is); the first one's value
// is the start, and the step ends at the first try whose value differs.
// One observe record "await" {volume, field, from, to, tries, outcome}
// says how it ended: ok when the field changed, unknown at the bound (the
// value stayed, or the field could not be read). It changes nothing and
// is no operation: an observation that waits (M1: the lease renewal of an
// old holder under the new master, the expiry moving later).
//
// The field is "<part>.<key>": the observation's result part, and in it the
// key of a map, or of a "key: value" line of its recorded text (the value
// up to the first ";"), as `ops workspace show` prints "lease expiry_ns:
// N; host validity_ns at query: M" (cmd/sw-block/workspace_show.go:60).
// Params: volume, field, within_seconds (60), every_seconds (2), and
// observe: the observation repeated, v3_op_observe (the default) or
// v3_op_maintenance (the holder's maintenance loop, T5 C1: field
// maintenance.passesOk, the count of completed passes); expect "later":
// the field must be a number that moved LATER (a lease expiry renewed), any
// other move answers unknown; hold: a field that must keep its first value
// at the try where the awaited one moved (the intended holder: a renewal by
// another holder is no renewal of this one). An observation whose part of
// field answers present: false ends the step at once, unknown, "field not
// present": waiting out the bound cannot make the product answer it.
//
// start "last" (V0: the cleaning pass a snapshot delete kicks): the start
// value is the field in the latest observation of the volume recorded
// BEFORE the step (the one before the operation awaited), not the first
// try's, so a change that lands before the first try still counts; no such
// observation, or no field in it, ends the step unknown. A param
// observe_<name> is passed to every try's observation as <name> (files:
// skipped, peaks: read).

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// awaitObserves are the observations v3_op_await may repeat, by action,
// with the verb each records.
var awaitObserves = map[string]string{"v3_op_observe": randomrun.VerbObserve, "v3_op_maintenance": "maintenance"}

// awaitObserve is the handler of the observation v3_op_await repeats (a
// test replaces it).
var awaitObserve = func(action string) tr.ActionHandlerFunc { return blockActions.Handler(action) }

// awaitField reads field ("<part>.<key>") of an observation's result.
func awaitField(res map[string]any, field string) (string, bool) {
	part, key, ok := strings.Cut(field, ".")
	if !ok || part == "" || key == "" {
		return "", false
	}
	v, ok := res[part].(map[string]any)
	if !ok {
		return "", false
	}
	if x, ok := v[key]; ok {
		return fmt.Sprint(x), true
	}
	var lines []string
	switch t := v["text"].(type) {
	case string:
		lines = strings.Split(t, "\n")
	case []any:
		for _, l := range t {
			lines = append(lines, fmt.Sprint(l))
		}
	}
	for _, l := range lines {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), key+": "); ok {
			val, _, _ := strings.Cut(rest, ";")
			return strings.TrimSpace(val), true
		}
	}
	return "", false
}

// awaitAbsent: the observation's part of field answers present: false, the
// product's own word that it has no such field (v3_op_maintenance records
// it when the status has no maintenance object, as before #737).
func awaitAbsent(res map[string]any, field string) bool {
	part, _, _ := strings.Cut(field, ".")
	v, ok := res[part].(map[string]any)
	if !ok {
		return false
	}
	present, ok := v["present"].(bool)
	return ok && !present
}

func v3OpAwait(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	vol, field := opParam(act, actx, "volume"), optionalParam(act, "field")
	if vol == "" || field == "" || !strings.Contains(field, ".") {
		return nil, fmt.Errorf("v3_op_await: volume and field (<part>.<key>) are required")
	}
	within := time.Duration(actions.ParseInt(optionalParam(act, "within_seconds"), 60)) * time.Second
	every := time.Duration(actions.ParseInt(optionalParam(act, "every_seconds"), 2)) * time.Second
	action := optionalParam(act, "observe")
	if action == "" {
		action = "v3_op_observe"
	}
	verb, ok := awaitObserves[action]
	if !ok {
		return nil, fmt.Errorf("v3_op_await: observe %q is not one of v3_op_observe, v3_op_maintenance", action)
	}
	expect, hold := optionalParam(act, "expect"), optionalParam(act, "hold")
	if expect != "" && expect != "later" {
		return nil, fmt.Errorf("v3_op_await: expect %q is not later", expect)
	}
	if hold != "" && !strings.Contains(hold, ".") {
		return nil, fmt.Errorf("v3_op_await: hold %q is not <part>.<key>", hold)
	}
	start := optionalParam(act, "start")
	if start != "" && start != "last" {
		return nil, fmt.Errorf("v3_op_await: start %q is not last", start)
	}
	tryParams := map[string]string{"volume": vol}
	for k, v := range act.Params {
		if name, ok := strings.CutPrefix(k, "observe_"); ok && name != "" && name != "volume" {
			tryParams[name] = v
		}
	}
	observe := awaitObserve(action)
	var from, to, holdFrom, holdTo, why, late string
	known, holdKnown, tries, outcome := false, false, 0, tr.OutcomeUnknown
	if start == "last" {
		res, err := randomrun.LastObserved(actx.History, verb, vol)
		if err != nil {
			return nil, fmt.Errorf("v3_op_await: %w", err)
		}
		if v, ok := awaitField(res, field); ok {
			from, known = v, true
			if hold != "" {
				holdFrom, holdKnown = awaitField(res, hold)
			}
		} else {
			why = fmt.Sprintf("start last: no %s in an observation of %s before the step", field, vol)
		}
	}
	end := nowFn().Add(within)
	for why == "" {
		// The bound holds the observation too: it runs with the time left,
		// and an answer that comes after the bound is not counted.
		left := end.Sub(nowFn())
		if left <= 0 && tries > 0 {
			break
		}
		octx, cancel := context.WithTimeout(ctx, max(left, time.Millisecond))
		params := map[string]string{}
		for k, v := range tryParams {
			params[k] = v
		}
		_, err := observe(octx, actx, tr.Action{Action: action, Node: act.Node, Params: params})
		cut := octx.Err() != nil && ctx.Err() == nil
		cancel()
		if err != nil && !cut {
			return nil, fmt.Errorf("v3_op_await: %w", err)
		}
		tries++
		if cut || nowFn().After(end) {
			late = fmt.Sprintf("the observation of try %d ended after the bound of %s: not counted", tries, within)
			break
		}
		res, err := randomrun.LastObserved(actx.History, verb, vol)
		if err != nil {
			return nil, fmt.Errorf("v3_op_await: %w", err)
		}
		if awaitAbsent(res, field) {
			// The product answered that it has no such field: no later try
			// can show it move, so the step ends now, unknown.
			why = fmt.Sprintf("%s: field not present (the observation answers present: false)", field)
			break
		}
		hv, hok := "", false
		if hold != "" {
			hv, hok = awaitField(res, hold)
		}
		if v, ok := awaitField(res, field); ok {
			if !known {
				from, known = v, true
				holdFrom, holdKnown = hv, hok
			} else if v != from {
				to, holdTo = v, hv
				switch {
				case expect == "later" && !awaitLater(from, to):
					why = fmt.Sprintf("%s moved from %s to %s: not a later number", field, from, to)
				case hold != "" && (!holdKnown || !hok || hv != holdFrom):
					why = fmt.Sprintf("%s was %q at the start and %q when %s moved: not the intended holder", hold, holdFrom, hv, field)
				default:
					outcome = tr.OutcomeOK
				}
				break
			}
		}
		left = end.Sub(nowFn())
		if left <= 0 || !declared.Pause(ctx, min(every, left)) {
			break
		}
	}
	rec := map[string]any{"volume": vol, "field": field, "from": from, "tries": tries, "outcome": outcome, "within_seconds": int(within.Seconds()), "observe": action}
	if start != "" {
		rec["start"] = start
	}
	if expect != "" {
		rec["expect"] = expect
	}
	if hold != "" {
		rec["hold"], rec["hold_from"] = hold, holdFrom
	}
	if to != "" {
		rec["to"] = to
		if hold != "" {
			rec["hold_to"] = holdTo
		}
	}
	switch {
	case why != "":
	case outcome == tr.OutcomeOK:
	case !known:
		why = "the field could not be read from any observation"
	default:
		why = fmt.Sprintf("%s stayed %s for %s", field, from, within)
	}
	if late != "" {
		why = strings.TrimPrefix(why+"; "+late, "; ")
	}
	if why != "" {
		rec["why"] = why
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "await", Volume: vol, Result: rec}); err != nil {
		return nil, err
	}
	return map[string]string{"value": outcome, "from": from, "to": to}, nil
}

// awaitLater: both are integers and to is the larger.
func awaitLater(from, to string) bool {
	a, err1 := strconv.ParseInt(from, 10, 64)
	b, err2 := strconv.ParseInt(to, 10, 64)
	return err1 == nil && err2 == nil && b > a
}
