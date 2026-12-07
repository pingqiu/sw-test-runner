package v3block

// v3_load_step: the step window of an overload cell, a runner observation
// (not a product operation). One observe record load_step {step, edge}:
// step baseline, 1x or 2x, edge start or stop. The overload judge
// (checkers/overload_judge.py) reads one start and one stop per step; the
// step is the invocations between them. A start record may declare the
// step's crash (param crash): "none" (the judge then reports DUR's "not
// exercised" as N/A, when no kill is in the window) or the declared kill
// "kill <process>..." (the processes the scenario kills in the step, as
// v3_op_kill names them: blockvolume:0); recorded as result.crash, absent
// when not given. Any other step, edge or crash, or a crash on a stop
// record, is refused and nothing is recorded.

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"

	tr "github.com/pingqiu/sw-test-runner"
)

var (
	loadStepNames = []string{"baseline", "1x", "2x"}
	loadStepEdges = []string{"start", "stop"}
	// loadStepKill is a declared crash: the kill of one or more processes.
	loadStepKill = regexp.MustCompile(`^kill( [a-z][a-z0-9-]*:[0-9]+)+$`)
)

func v3LoadStep(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, errors.New("v3_load_step: no history (typed operations run only with a run bundle)")
	}
	step, edge := optionalParam(act, "step"), optionalParam(act, "edge")
	if !slices.Contains(loadStepNames, step) {
		return nil, fmt.Errorf("v3_load_step: step %q: one of %v", step, loadStepNames)
	}
	if !slices.Contains(loadStepEdges, edge) {
		return nil, fmt.Errorf("v3_load_step: edge %q: one of %v", edge, loadStepEdges)
	}
	res := map[string]any{"step": step, "edge": edge}
	if crash := optionalParam(act, "crash"); crash != "" {
		if edge != "start" {
			return nil, fmt.Errorf("v3_load_step: crash %q on a stop record: the start declares the step's crash", crash)
		}
		if crash != "none" && !loadStepKill.MatchString(crash) {
			return nil, fmt.Errorf("v3_load_step: crash %q: none, or kill <process>... (blockvolume:0)", crash)
		}
		res["crash"] = crash
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "load_step", Result: res}); err != nil {
		return nil, fmt.Errorf("v3_load_step: %w", err)
	}
	actx.Log("  v3_load_step: %s %s", step, edge)
	return map[string]string{"value": step + " " + edge}, nil
}
