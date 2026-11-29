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
// maintenance.passesOk, the count of completed passes).

import (
	"context"
	"fmt"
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
	observe := awaitObserve(action)
	var from, to string
	known, tries, outcome := false, 0, tr.OutcomeUnknown
	end := nowFn().Add(within)
	for {
		if _, err := observe(ctx, actx, tr.Action{Action: action, Node: act.Node, Params: map[string]string{"volume": vol}}); err != nil {
			return nil, fmt.Errorf("v3_op_await: %w", err)
		}
		tries++
		res, err := randomrun.LastObserved(actx.History, verb, vol)
		if err != nil {
			return nil, fmt.Errorf("v3_op_await: %w", err)
		}
		if v, ok := awaitField(res, field); ok {
			if !known {
				from, known = v, true
			} else if v != from {
				to, outcome = v, tr.OutcomeOK
				break
			}
		}
		if !nowFn().Before(end) || !declared.Pause(ctx, every) {
			break
		}
	}
	rec := map[string]any{"volume": vol, "field": field, "from": from, "tries": tries, "outcome": outcome, "within_seconds": int(within.Seconds()), "observe": action}
	if outcome == tr.OutcomeOK {
		rec["to"] = to
	} else if !known {
		rec["why"] = "the field could not be read from any observation"
	} else {
		rec["why"] = fmt.Sprintf("%s stayed %s for %s", field, from, within)
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "await", Volume: vol, Result: rec}); err != nil {
		return nil, err
	}
	return map[string]string{"value": outcome, "from": from, "to": to}, nil
}
