package testrunner

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gopkg.in/yaml.v3"
)

var varPattern = regexp.MustCompile(`\{\{\s*(\w+)\s*\}\}`)

// The entire __run_ namespace is reserved for successful current-run
// save_as receipts, including names a scenario consumes but never produces.
func clearRunReceipts(vars map[string]string) {
	for name := range vars {
		if isRunReceipt(name) {
			delete(vars, name)
		}
	}
}

func isRunReceipt(name string) bool { return strings.HasPrefix(name, "__run_") }

func skipForRunReceipt(act Action, vars map[string]string) bool {
	if act.When == nil || !isRunReceipt(act.When.Var) {
		return false
	}
	value, present := vars[act.When.Var]
	return !present || !act.When.Holds(value)
}

// Engine executes a Scenario using the given Registry.
type Engine struct {
	registry *Registry
	log      func(format string, args ...interface{})

	// PhaseHook fires at phase boundaries when set. Shape:
	// PhaseHook("before", name, "", "") at phase start;
	// PhaseHook("after", name, state, errMsg) at phase end.
	// Used by the run-control schema (status.json) to keep the
	// mutable state up-to-date during the run. Errors from the
	// hook are non-fatal — engine logs and proceeds — so a
	// flaky shared-drive write never kills the run itself.
	PhaseHook func(when, phase, state, errMsg string)

	// CancelCheck, when set, is polled before each phase. If it
	// returns true, the engine stops dispatching new phases and
	// returns a Cancelled-shaped result. Always-phases still run
	// for cleanup. Used by the control/cancel signal pattern.
	CancelCheck func() bool
}

// NewEngine creates an engine with the given registry and logger.
func NewEngine(registry *Registry, log func(format string, args ...interface{})) *Engine {
	if log == nil {
		log = func(string, ...interface{}) {}
	}
	return &Engine{registry: registry, log: log}
}

// callPhaseHook invokes PhaseHook if set, swallowing errors so the
// run never dies because a status write hiccupped.
func (e *Engine) callPhaseHook(when, phase, state, errMsg string) {
	if e.PhaseHook == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			e.log("phase-hook panic: %v", r)
		}
	}()
	e.PhaseHook(when, phase, state, errMsg)
}

// Run executes the scenario end-to-end and returns the result.
func (e *Engine) Run(ctx context.Context, s *Scenario, actx *ActionContext) *ScenarioResult {
	start := time.Now()
	result := &ScenarioResult{
		Name:   s.Name,
		Status: StatusPass,
	}

	// Apply scenario timeout, with its own cause: the run's cap is the
	// scenario's only when that cause ended its context first.
	var scenarioBound *ownBound
	if s.Timeout.Duration > 0 {
		var cancel context.CancelFunc
		scenarioBound = &ownBound{what: "the scenario's timeout", d: s.Timeout.Duration}
		ctx, cancel = context.WithTimeoutCause(ctx, s.Timeout.Duration, scenarioBound)
		defer cancel()
	}

	// Seed vars from env (merge: env provides defaults, existing vars win).
	if actx.Vars == nil {
		actx.Vars = make(map[string]string)
	}
	for k, v := range s.Env {
		if _, exists := actx.Vars[k]; !exists {
			actx.Vars[k] = v
		}
	}
	clearRunReceipts(actx.Vars)

	// Allocate a unique per-run temp directory (T6).
	if actx.TempRoot == "" {
		actx.TempRoot = fmt.Sprintf("/tmp/sw-run-%s-%d", s.Name, start.UnixMilli())
	}
	actx.Vars["__temp_dir"] = actx.TempRoot

	// Separate always-phases for deferred cleanup.
	var normalPhases, alwaysPhases []Phase
	for _, p := range s.Phases {
		if p.Always {
			alwaysPhases = append(alwaysPhases, p)
		} else {
			normalPhases = append(normalPhases, p)
		}
	}

	// Execute normal phases sequentially, expanding repeat. cappedAt names
	// every step its own timeout capped, in any phase, ignored or not.
	failed := false
	var cappedAt []string
	for _, phase := range normalPhases {
		count := phase.Repeat
		if count <= 0 {
			count = 1
		}

		// Collect save_as values across iterations for aggregation.
		var iterValues map[string][]float64
		if count > 1 && phase.Aggregate != "none" {
			iterValues = make(map[string][]float64)
		}

		for iter := 1; iter <= count; iter++ {
			if e.CancelCheck != nil && e.CancelCheck() {
				failed = true
				result.Status = StatusFail
				result.Cancelled = true
				result.Error = "cancelled before phase " + phase.Name
				break
			}
			iterPhase := phase
			if phase.Repeat > 1 {
				iterPhase.Name = fmt.Sprintf("%s[%d/%d]", phase.Name, iter, count)
			}
			e.callPhaseHook("before", iterPhase.Name, "", "")
			pr := e.runPhase(ctx, actx, iterPhase)
			result.Phases = append(result.Phases, pr)
			e.callPhaseHook("after", iterPhase.Name, string(pr.Status), pr.Error)
			cappedAt = append(cappedAt, cappedSteps(pr)...)

			// Collect numeric save_as values for aggregation.
			if iterValues != nil {
				for _, act := range phase.Actions {
					if act.SaveAs != "" && !isRunReceipt(act.SaveAs) {
						if v, ok := actx.Vars[act.SaveAs]; ok {
							if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
								iterValues[act.SaveAs] = append(iterValues[act.SaveAs], f)
							}
						}
					}
				}
			}

			if pr.Status == StatusFail {
				failed = true
				result.Status = StatusFail
				result.Error = fmt.Sprintf("phase %q failed: %s", iterPhase.Name, pr.Error)
				break
			}
		}

		// Aggregate collected values across iterations.
		if iterValues != nil && !failed {
			trimPct := phase.TrimPct
			// 0 means no trimming (explicit or default). Only auto-default
			// when repeat >= 5 and trim_pct was not set.
			if trimPct == 0 && count >= 5 {
				trimPct = 20
			}
			agg := phase.Aggregate
			if agg == "" {
				agg = "median" // default aggregation method
			}
			for varName, values := range iterValues {
				if len(values) < 2 {
					continue
				}
				trimmed := trimOutliers(values, trimPct)
				stats := ComputeStats(trimmed)

				// Store aggregate results as vars.
				switch agg {
				case "median":
					actx.Vars[varName] = strconv.FormatFloat(stats.P50, 'f', 2, 64)
				case "mean":
					actx.Vars[varName] = strconv.FormatFloat(stats.Mean, 'f', 2, 64)
				}
				actx.Vars[varName+"_median"] = strconv.FormatFloat(stats.P50, 'f', 2, 64)
				actx.Vars[varName+"_mean"] = strconv.FormatFloat(stats.Mean, 'f', 2, 64)
				actx.Vars[varName+"_stddev"] = strconv.FormatFloat(stats.StdDev, 'f', 2, 64)
				actx.Vars[varName+"_min"] = strconv.FormatFloat(stats.Min, 'f', 2, 64)
				actx.Vars[varName+"_max"] = strconv.FormatFloat(stats.Max, 'f', 2, 64)
				actx.Vars[varName+"_n"] = strconv.Itoa(stats.Count)

				// Store all raw values as comma-separated string.
				parts := make([]string, len(values))
				for i, v := range values {
					parts[i] = strconv.FormatFloat(v, 'f', 2, 64)
				}
				actx.Vars[varName+"_all"] = strings.Join(parts, ",")

				e.log("  [aggregate] %s: n=%d median=%.2f mean=%.2f stddev=%.2f (trimmed %d%% from %d samples)",
					varName, stats.Count, stats.P50, stats.Mean, stats.StdDev, trimPct, len(values))
			}
		}

		if failed {
			break
		}
	}

	// A run whose scenario timeout fired is capped: it says so and never
	// PASSes, whatever the action running at the cap answered (one that
	// swallows the deadline returns no error). The cause that ended the
	// context first decides: a caller's bound that ended it first (its
	// deadline, its cancel, its own cause) is not the run's cap, and the
	// run, its work cut short, does not PASS either.
	if settleSeam != nil {
		settleSeam("run", ctx)
	}
	// One snapshot: Err first, then (once it is set) the immutable Cause.
	ended, cause := ctxEnd(ctx)
	if ended && scenarioBound != nil && errors.Is(cause, scenarioBound) {
		failed, result.Status, result.Capped = true, StatusFail, true
		result.Error = strings.TrimSpace(fmt.Sprintf("capped: the scenario's timeout (%s) fired before its work ended; %s", s.Timeout.Duration, result.Error))
	} else if ended {
		failed, result.Status = true, StatusFail
		result.Error = strings.TrimSpace(fmt.Sprintf("interrupted: the caller's context ended before the run's work did (%v); %s", cause, result.Error))
	}

	// Always-phases run regardless of failure, with a fresh bounded context
	// so they can complete even if the main context was canceled.
	cleanupCtx := context.Background()
	cleanupTimeout := s.AlwaysTimeout.Duration
	if cleanupTimeout <= 0 {
		cleanupTimeout = 60 * time.Second
	}
	cleanupCtx, cleanupCancel := context.WithTimeout(cleanupCtx, cleanupTimeout)
	defer cleanupCancel()
	// Admitted runs retain their original cleanup envelope. Always phases may
	// assess evidence, but cannot reopen ordinary execution after settlement.
	if actx.Safety != nil && actx.Safety.authority != nil {
		if ctx.Err() != nil {
			failed, result.Status = true, StatusFail
			result.Error = strings.TrimSpace(result.Error + " work envelope: " + ctx.Err().Error())
		}
		if err := actx.Safety.Close(); err != nil {
			failed, result.Status = true, StatusFail
			result.Error = strings.TrimSpace(result.Error + " owned cleanup: " + err.Error())
		}
		cleanupCancel()
		cleanupCtx, cleanupCancel = actx.Safety.cleanupContext(context.Background())
		defer cleanupCancel()
	}
	for _, phase := range alwaysPhases {
		e.callPhaseHook("before", phase.Name, "", "")
		pr := e.runPhase(cleanupCtx, actx, phase)
		result.Phases = append(result.Phases, pr)
		e.callPhaseHook("after", phase.Name, string(pr.Status), pr.Error)
		cappedAt = append(cappedAt, cappedSteps(pr)...)
		if pr.Status == StatusFail {
			failed = true
			result.Status = StatusFail
			result.Error = strings.TrimSpace(result.Error + " cleanup " + phase.Name + ": " + pr.Error)
		}
	}
	if actx.Safety != nil {
		if err := actx.Safety.Close(); err != nil {
			failed = true
			result.Status = StatusFail
			result.Error = strings.TrimSpace(result.Error + " owned cleanup: " + err.Error())
		}
	}

	// A step its own timeout capped makes the run Capped and never PASS,
	// whatever its phase did next: an ignore_error step lets the run go
	// on, and a cleanup step's cap is the run's too.
	if len(cappedAt) > 0 {
		failed, result.Status, result.Capped = true, StatusFail, true
		result.Error = strings.TrimSpace(fmt.Sprintf("capped: a step's own timeout fired (%s); %s", strings.Join(cappedAt, ", "), result.Error))
	}

	result.Duration = time.Since(start)
	if !failed {
		result.Status = StatusPass
	}

	// Preserve all final vars in the result for downstream reporting.
	if len(actx.Vars) > 0 {
		result.Vars = make(map[string]string, len(actx.Vars))
		for k, v := range actx.Vars {
			result.Vars[k] = v
		}
	}

	return result
}

// ctxEnd is one snapshot of how a context ended: Err first, and once it is
// set the Cause, which never changes after (nil, false while it runs).
func ctxEnd(ctx context.Context) (bool, error) {
	if ctx.Err() == nil {
		return false, nil
	}
	return true, context.Cause(ctx)
}

// settleSeam, nil but in tests, runs at the boundary where the run ("run")
// or a step ("step") classifies how its context ended: a test fires a bound
// there to witness that the classification reads one snapshot.
var settleSeam func(what string, ctx context.Context)

// ownBound is the cause of a bound the run owns (the scenario's or a
// step's timeout): each bound its own value, so a cause names the bound
// that ended a context first and no other.
type ownBound struct {
	what string
	d    time.Duration
}

func (b *ownBound) Error() string { return fmt.Sprintf("%s (%s) fired", b.what, b.d) }

// cappedSteps names the steps of a phase that their own timeout capped
// ("phase/action"), whatever their status after ignore_error.
func cappedSteps(pr PhaseResult) []string {
	var out []string
	for _, a := range pr.Actions {
		if a.Capped {
			out = append(out, pr.Name+"/"+a.Action)
		}
	}
	return out
}

// runPhase executes a single phase (sequential or parallel).
func (e *Engine) runPhase(ctx context.Context, actx *ActionContext, phase Phase) PhaseResult {
	start := time.Now()
	pr := PhaseResult{
		Name:   phase.Name,
		Status: StatusPass,
	}

	e.log("[phase] %s", phase.Name)

	if phase.Parallel {
		pr = e.runPhaseParallel(ctx, actx, phase)
	} else {
		pr = e.runPhaseSequential(ctx, actx, phase)
	}

	pr.Duration = time.Since(start)
	return pr
}

func (e *Engine) runPhaseSequential(ctx context.Context, actx *ActionContext, phase Phase) PhaseResult {
	pr := PhaseResult{
		Name:   phase.Name,
		Status: StatusPass,
	}

	for i, act := range phase.Actions {
		// Cleanup is settle-all, and an ignored cleanup error cannot qualify a run.
		if phase.Always {
			act.IgnoreError = false
		}
		ar := e.runAction(ctx, actx, act)
		pr.Actions = append(pr.Actions, ar)
		if ar.Status == StatusFail && (!act.IgnoreError || ar.Stopped) {
			pr.Status = StatusFail
			pr.Error += fmt.Sprintf("action %d (%s) failed: %s; ", i, act.Action, ar.Error)
			if !phase.Always {
				return pr
			}
		}
	}
	return pr
}

func (e *Engine) runPhaseParallel(ctx context.Context, actx *ActionContext, phase Phase) PhaseResult {
	pr := PhaseResult{
		Name:   phase.Name,
		Status: StatusPass,
	}

	results := make([]ActionResult, len(phase.Actions))
	contexts := make([]ActionContext, len(phase.Actions))
	var wg sync.WaitGroup
	for i, act := range phase.Actions {
		contexts[i] = *actx
		contexts[i].Vars = copyVars(actx.Vars)
		if phase.Always {
			act.IgnoreError = false
		}
		wg.Add(1)
		go func(idx int, a Action) {
			defer wg.Done()
			results[idx] = e.runAction(ctx, &contexts[idx], a)
		}(i, act)
	}
	wg.Wait()

	var errors []string
	for i, ar := range results {
		pr.Actions = append(pr.Actions, ar)
		if ar.Status == StatusFail && (phase.Always || !phase.Actions[i].IgnoreError || ar.Stopped) {
			pr.Status = StatusFail
			errors = append(errors, fmt.Sprintf("action %d (%s): %s", i, phase.Actions[i].Action, ar.Error))
		}
	}
	// Publish only after settlement. Conflicting writes never depend on goroutine order.
	outputs := make(map[string]string)
	conflicts := make(map[string]bool)
	for _, local := range contexts {
		for k, v := range local.Vars {
			if old, ok := actx.Vars[k]; ok && old == v {
				continue
			}
			if old, ok := outputs[k]; ok && old != v {
				errors = append(errors, fmt.Sprintf("conflicting parallel output %q", k))
				conflicts[k] = true
			}
			outputs[k] = v
		}
	}
	// Preserve non-conflicting partial outputs for always-cleanup after an error.
	for k, v := range outputs {
		if !conflicts[k] {
			actx.Vars[k] = v
		}
	}
	if len(errors) != 0 {
		pr.Status = StatusFail
	}
	sort.Strings(errors)
	if len(errors) == 1 {
		pr.Error = errors[0]
	} else if len(errors) > 1 {
		pr.Error = fmt.Sprintf("%d actions failed: [1] %s", len(errors), strings.Join(errors, "; "))
	}
	return pr
}

// runAction resolves variables and executes a single action.
func (e *Engine) runAction(ctx context.Context, actx *ActionContext, act Action) (ar ActionResult) {
	start := time.Now()
	defer func() {
		if p := recover(); p != nil {
			ar = ActionResult{Action: act.Action, Status: StatusFail, Duration: time.Since(start), Error: fmt.Sprintf("action panic: %v", p)}
		}
	}()
	if err := ctx.Err(); err != nil {
		return ActionResult{Action: act.Action, Status: StatusFail, Error: err.Error()}
	}

	// A step whose condition does not hold is skipped, and recorded so.
	if w := act.When; w != nil {
		got := resolveAction(Action{Params: map[string]string{"v": "{{ " + w.Var + " }}"}}, actx.Vars).Params["v"]
		if skipForRunReceipt(act, actx.Vars) || !w.Holds(got) {
			if actx.History != nil {
				res := map[string]any{"action": act.Action, "when_var": w.Var, "when_equals": w.Equals, "value": got}
				if w.In != nil {
					delete(res, "when_equals")
					res["when_in"] = w.In
				}
				if err := actx.History.Observe(HistoryObserve, HistoryRecord{Client: "runner", Verb: "step_skipped", Result: res}); err != nil {
					return ActionResult{Action: act.Action, Status: StatusFail, Error: err.Error()}
				}
			}
			if actx.Log != nil {
				actx.Log("  %s: skipped (%s is %q; the step needs %s)", act.Action, w.Var, got, w.String())
			}
			return ActionResult{Action: act.Action, Status: StatusSkip, Output: "skipped: " + w.Var + " is " + got}
		}
	}

	// Resolve variables in the action.
	resolved := resolveAction(act, actx.Vars)

	// The step's declared actor is its context's for the step's duration:
	// everything it records carries it. A step with none has none.
	defer func(prev string) { actx.Actor = prev }(actx.Actor)
	actx.Actor = resolved.Params["actor"]

	// The step's timeout is the engine's cap alone: a step that carries it
	// as a param (one built in code; a scenario's timeout key is always the
	// cap) is refused, so no handler waits by the same bound it is capped by.
	if _, ok := resolved.Params["timeout"]; ok {
		return ActionResult{Action: resolved.Action, Status: StatusFail, Duration: time.Since(start),
			Error: fmt.Sprintf("action %q: timeout is the step's cap, never a handler param; a handler's own wait is within", resolved.Action)}
	}

	// Serialize resolved action to YAML for report display.
	yamlDef := marshalActionYAML(resolved)

	handler, err := e.registry.Get(resolved.Action)
	if err != nil {
		return ActionResult{
			Action:   resolved.Action,
			Status:   StatusFail,
			Duration: time.Since(start),
			Error:    err.Error(),
		}
	}

	// Handle delay param.
	if d, ok := resolved.Params["delay"]; ok {
		dur, err := time.ParseDuration(d)
		if err == nil {
			e.log("  [delay] %s", d)
			select {
			case <-time.After(dur):
			case <-ctx.Done():
				return ActionResult{
					Action:   resolved.Action,
					Status:   StatusFail,
					Duration: time.Since(start),
					Error:    ctx.Err().Error(),
				}
			}
		}
	}

	// Enforce action-level timeout if specified.
	// The step's own bound carries its own cause.
	var actionTimeout time.Duration
	var stepBound *ownBound
	if resolved.Timeout != "" {
		if dur, err := time.ParseDuration(resolved.Timeout); err == nil && dur > 0 {
			actionTimeout = dur
			stepBound = &ownBound{what: "the step's timeout", d: dur}
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeoutCause(ctx, dur, stepBound)
			defer cancel()
		}
	}

	// Log action start with context (node/target if available).
	actionLabel := resolved.Action
	if resolved.Node != "" {
		actionLabel += " @" + resolved.Node
	} else if resolved.Target != "" {
		actionLabel += " >" + resolved.Target
	}
	e.log("  [action] %s", actionLabel)

	output, err := handler.Execute(ctx, actx, resolved)
	elapsed := time.Since(start)

	// A step past its own timeout is capped: it FAILs and says so, also
	// when its action swallowed the deadline and returned no error (the
	// scenario's own timeout is the run's cap, said by Run). The cause that
	// ended the step's context first decides, whatever its parent did
	// after: a parent's bound that ended it first is not the step's cap.
	if settleSeam != nil {
		settleSeam("step", ctx)
	}
	ended, cause := ctxEnd(ctx)
	stepCapped := ended && stepBound != nil && errors.Is(cause, stepBound)
	switch {
	case stepCapped && err != nil:
		err = fmt.Errorf("capped: timed out after %s: action %q: %w", actionTimeout, resolved.Action, err)
	case stepCapped:
		err = fmt.Errorf("capped: timed out after %s: action %q answered after its deadline", actionTimeout, resolved.Action)
	case err != nil && ended && actionTimeout > 0:
		err = fmt.Errorf("action %q ended by an outer bound before its own timeout (%s) fired (%v): %w", resolved.Action, actionTimeout, cause, err)
	}

	ar = ActionResult{
		Action:   resolved.Action,
		Duration: elapsed,
		YAML:     yamlDef,
	}

	ar.Capped = stepCapped
	var stop *RunStopError
	ar.Stopped = errors.As(err, &stop)
	if err != nil {
		ar.Status = StatusFail
		ar.Error = err.Error()
		if act.IgnoreError && !ar.Stopped {
			ar.Status = StatusPass
			e.log("  [done] %s (ignored error, %s): %v", actionLabel, fmtDuration(elapsed), err)
		} else {
			e.log("  [FAIL] %s (%s): %v", actionLabel, fmtDuration(elapsed), err)
		}
	} else {
		ar.Status = StatusPass
		// Only log completion for slow actions (>1s) to avoid noise on quick ones.
		if elapsed >= time.Second {
			e.log("  [done] %s (%s)", actionLabel, fmtDuration(elapsed))
		}
	}

	// Store output as var if save_as is set.
	if resolved.SaveAs != "" && output != nil && (err == nil || !isRunReceipt(resolved.SaveAs)) {
		if v, ok := output["value"]; ok {
			actx.Vars[resolved.SaveAs] = v
			e.log("  [var] %s = %s", resolved.SaveAs, truncate(v, 60))
		}
	}

	// Store all output keys with double-underscore prefix for cleanup vars.
	if output != nil {
		for k, v := range output {
			if strings.HasPrefix(k, "__") && !isRunReceipt(k) {
				actx.Vars[k] = v
			}
		}
	}

	if output != nil {
		if v, ok := output["value"]; ok {
			ar.Output = truncate(v, 65536)
		}
	}

	return ar
}

func copyVars(vars map[string]string) map[string]string {
	out := make(map[string]string, len(vars))
	for k, v := range vars {
		out[k] = v
	}
	return out
}

// resolveAction substitutes {{ var }} references in the action's fields.
func resolveAction(act Action, vars map[string]string) Action {
	resolved := Action{
		Action:      act.Action,
		Target:      act.Target,
		Replica:     act.Replica,
		Node:        act.Node,
		SaveAs:      act.SaveAs,
		IgnoreError: act.IgnoreError,
		Retry:       act.Retry,
		Timeout:     act.Timeout,
		Params:      make(map[string]string),
	}

	// Copy and resolve params.
	for k, v := range act.Params {
		resolved.Params[k] = resolveVars(v, vars)
	}

	return resolved
}

// resolveVars replaces {{ name }} with the value from vars.
func resolveVars(s string, vars map[string]string) string {
	return varPattern.ReplaceAllStringFunc(s, func(match string) string {
		sub := varPattern.FindStringSubmatch(match)
		if len(sub) < 2 {
			return match
		}
		name := sub[1]
		if v, ok := vars[name]; ok {
			return v
		}
		return match // leave unresolved
	})
}

func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + fmt.Sprintf("...[truncated, %d/%d bytes]", max, len(s))
}

// fmtDuration formats a duration as a human-readable string.
func fmtDuration(d time.Duration) string {
	if d < time.Second {
		return fmt.Sprintf("%dms", d.Milliseconds())
	}
	if d < time.Minute {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dm%ds", int(d.Minutes()), int(d.Seconds())%60)
}

// marshalActionYAML serializes a resolved action to YAML for report
// display. Secret-named params are redacted before marshaling so the
// run bundle's result.json never carries live credentials.
func marshalActionYAML(act Action) string {
	data, err := yaml.Marshal(RedactAction(act))
	if err != nil {
		return ""
	}
	return string(data)
}

// trimOutliers removes the top and bottom pct% of values.
// E.g. pct=20 on 10 values removes the 2 lowest and 2 highest, returning 6.
// Returns a copy; does not modify the input.
func trimOutliers(values []float64, pct int) []float64 {
	if len(values) <= 2 || pct <= 0 {
		return values
	}
	sorted := make([]float64, len(values))
	copy(sorted, values)
	sort.Float64s(sorted)

	trim := int(math.Round(float64(len(sorted)) * float64(pct) / 100.0))
	if trim*2 >= len(sorted) {
		// Can't trim more than half from each end; keep at least 1.
		trim = (len(sorted) - 1) / 2
	}
	return sorted[trim : len(sorted)-trim]
}
