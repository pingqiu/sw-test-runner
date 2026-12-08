package v3block

// v3_background: a long action of the overload cells (the resource sampler,
// the probe series) run beside the phases that follow it, and stopped by
// name in a later step. The engine runs phases one after another and a
// parallel phase waits for all its actions; the overload cell's series must
// span its steps (before, during and after the load), each step a sequence
// of phases, so they start here and stop later.
//
//   mode start: name, run (the action: v3_sample_resources or
//     v3_probe_series, the only ones allowed; a step's own key "action"
//     names v3_background), and the action's own params (every param but
//     mode, name and run). The action runs at once in its own goroutine with a
//     copy of the run's vars (as a parallel phase's step: what it sets is
//     not published) under a context of its own, which only the stop ends;
//     the action's own hard cap (its duration_seconds) and until verbs still
//     end it. Start answers "started" at once; a name already running is
//     refused.
//   mode stop: name; cancels that context (the sampler records its end
//     stopped by context; the probe series finishes the round in flight and
//     reads every probe lba once more) and waits for the action's end, up to
//     wait_seconds (default 300). It answers the action's value, or its
//     error. A name not started is an error, except with if_started true (a
//     teardown's stop, after a run that may have failed before the start):
//     then it answers "not started".
//   mode check_settled: names (space separated). Checks the history's
//     private worker entries after stop. An entry remains until its stop
//     actually joins, so a failed join cannot authorize cleanup.
//
//   mode join: names (space separated), wait_seconds per worker. Attempt
//     every stop, then return "joined" only after all workers settle without
//     error. A caller can gate teardown and history sealing on that token.
//
// A name is one per history: two runs never share a series.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// backgroundActions are the actions v3_background may run (set in init: the
// probe series reads genHandlers, which reads blockActions).
var backgroundActions map[string]tr.ActionHandlerFunc

func init() {
	backgroundActions = map[string]tr.ActionHandlerFunc{
		"v3_sample_resources": v3SampleResources,
		"v3_probe_series":     v3ProbeSeries,
	}
}

var backgroundName = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

type bgKey struct {
	h    *tr.History
	name string
}

type bgRun struct {
	action string
	cancel context.CancelFunc
	done   chan struct{}
	out    map[string]string
	err    error
}

var (
	bgMu   sync.Mutex
	bgRuns = map[bgKey]*bgRun{}
)

func v3Background(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if optionalParam(act, "mode") == "check_settled" {
		return checkBackgroundSettled(actx.History, strings.Fields(optionalParam(act, "names")))
	}
	if actx.History == nil {
		return nil, errors.New("v3_background: no history (typed operations run only with a run bundle)")
	}
	if optionalParam(act, "mode") == "join" {
		return joinBackground(ctx, actx, act)
	}
	name := optionalParam(act, "name")
	if !backgroundName.MatchString(name) {
		return nil, fmt.Errorf("v3_background: name %q: ^[a-z][a-z0-9_-]{0,31}$", name)
	}
	key := bgKey{actx.History, name}
	switch mode := optionalParam(act, "mode"); mode {
	case "start":
		action := optionalParam(act, "run")
		h, ok := backgroundActions[action]
		if !ok {
			return nil, fmt.Errorf("v3_background: run %q may not run in the background (only v3_sample_resources and v3_probe_series)", action)
		}
		params := map[string]string{}
		for k, v := range act.Params {
			if k != "mode" && k != "name" && k != "run" {
				params[k] = v
			}
		}
		bgMu.Lock()
		defer bgMu.Unlock()
		if _, running := bgRuns[key]; running {
			return nil, fmt.Errorf("v3_background: %s is already running", name)
		}
		local := *actx
		local.Vars = make(map[string]string, len(actx.Vars))
		for k, v := range actx.Vars {
			local.Vars[k] = v
		}
		bctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		run := &bgRun{action: action, cancel: cancel, done: make(chan struct{})}
		inner := tr.Action{Action: action, Node: act.Node, Params: params}
		go func() {
			defer close(run.done)
			run.out, run.err = h(bctx, &local, inner)
		}()
		bgRuns[key] = run
		actx.Log("  v3_background: %s started (%s)", name, action)
		return map[string]string{"value": "started"}, nil
	case "stop":
		bgMu.Lock()
		run, ok := bgRuns[key]
		bgMu.Unlock()
		if !ok {
			if optionalParam(act, "if_started") == "true" {
				return map[string]string{"value": "not started"}, nil
			}
			return nil, fmt.Errorf("v3_background: %s is not running", name)
		}
		wait := 300
		if raw := optionalParam(act, "wait_seconds"); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 1 || n > 3600 {
				return nil, fmt.Errorf("v3_background: wait_seconds %q: 1..3600", raw)
			}
			wait = n
		}
		run.cancel()
		select {
		case <-run.done:
		case <-time.After(time.Duration(wait) * time.Second):
			return nil, fmt.Errorf("v3_background: %s (%s) did not end within %d s of its stop", name, run.action, wait)
		case <-ctx.Done():
			return nil, fmt.Errorf("v3_background: %s (%s): the stop step ended before it did: %w", name, run.action, ctx.Err())
		}
		bgMu.Lock()
		delete(bgRuns, key)
		bgMu.Unlock()
		if run.err != nil {
			return nil, fmt.Errorf("v3_background: %s: %w", name, run.err)
		}
		actx.Log("  v3_background: %s stopped (%s): %s", name, run.action, run.out["value"])
		return map[string]string{"value": run.out["value"]}, nil
	default:
		return nil, fmt.Errorf("v3_background: mode %q: start, stop, check_settled or join", mode)
	}
}

// joinBackground stops every named series, even if an earlier stop fails.
// Its success token is the teardown and history-seal precondition.
func joinBackground(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	names := strings.Fields(optionalParam(act, "names"))
	if len(names) == 0 {
		return nil, errors.New("v3_background: join needs names")
	}
	var errs []error
	for _, name := range names {
		stop := tr.Action{Node: act.Node, Params: map[string]string{
			"mode": "stop", "name": name, "if_started": "true",
			"wait_seconds": optionalParam(act, "wait_seconds"),
		}}
		if _, err := v3Background(ctx, actx, stop); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return map[string]string{"value": "stuck"}, fmt.Errorf("v3_background: join did not settle cleanly, preserving the fixture: %w", err)
	}
	return map[string]string{"value": "joined"}, nil
}

func checkBackgroundSettled(history *tr.History, names []string) (map[string]string, error) {
	// Even on failure, replace any initial save_as value with this result.
	stuck := map[string]string{"value": "stuck"}
	if history == nil || len(names) == 0 {
		return stuck, errors.New("v3_background: settlement requires a history and worker names")
	}
	bgMu.Lock()
	defer bgMu.Unlock()
	for _, name := range names {
		if !backgroundName.MatchString(name) {
			return stuck, fmt.Errorf("v3_background: invalid worker name %q", name)
		}
		if _, pending := bgRuns[bgKey{history, name}]; pending {
			return stuck, fmt.Errorf("v3_background: fixture stuck: worker %s did not join, preserving the work directory", name)
		}
	}
	return map[string]string{"value": "settled"}, nil
}
