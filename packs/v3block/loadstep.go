package v3block

// v3_load_step: the step window of an overload cell, a runner observation
// (not a product operation). One observe record load_step {step, edge}:
// step baseline, 1x or 2x, edge start or stop. The overload judge
// (checkers/overload_judge.py) reads one start and one stop per step; the
// step is the invocations between them. Any other step or edge is refused
// and nothing is recorded.

import (
	"context"
	"errors"
	"fmt"
	"slices"

	tr "github.com/pingqiu/sw-test-runner"
)

var (
	loadStepNames = []string{"baseline", "1x", "2x"}
	loadStepEdges = []string{"start", "stop"}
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
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "load_step", Result: map[string]any{"step": step, "edge": edge}}); err != nil {
		return nil, fmt.Errorf("v3_load_step: %w", err)
	}
	actx.Log("  v3_load_step: %s %s", step, edge)
	return map[string]string{"value": step + " " + edge}, nil
}
