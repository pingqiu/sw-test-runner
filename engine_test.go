package testrunner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// mockHandler records calls and returns configured outputs.
type mockHandler struct {
	calls   []Action
	outputs map[string]string
	err     error
}

func (m *mockHandler) Execute(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
	m.calls = append(m.calls, act)
	if m.err != nil {
		return nil, m.err
	}
	return m.outputs, nil
}

func TestEngine_BasicFlow(t *testing.T) {
	registry := NewRegistry()

	step1 := &mockHandler{outputs: map[string]string{"value": "hello"}}
	step2 := &mockHandler{outputs: map[string]string{"value": "world"}}

	registry.Register("step1", TierCore, step1)
	registry.Register("step2", TierCore, step2)

	scenario := &Scenario{
		Name:    "basic-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name: "phase1",
				Actions: []Action{
					{Action: "step1", SaveAs: "v1"},
					{Action: "step2", SaveAs: "v2"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusPass {
		t.Errorf("status = %s, want PASS", result.Status)
	}
	if len(result.Phases) != 1 {
		t.Fatalf("phases = %d, want 1", len(result.Phases))
	}
	if len(result.Phases[0].Actions) != 2 {
		t.Fatalf("actions = %d, want 2", len(result.Phases[0].Actions))
	}
	if actx.Vars["v1"] != "hello" {
		t.Errorf("v1 = %q, want %q", actx.Vars["v1"], "hello")
	}
	if actx.Vars["v2"] != "world" {
		t.Errorf("v2 = %q, want %q", actx.Vars["v2"], "world")
	}
}

func TestEngine_FailureStopsPhase(t *testing.T) {
	registry := NewRegistry()

	step1 := &mockHandler{err: fmt.Errorf("boom")}
	step2 := &mockHandler{outputs: map[string]string{"value": "ok"}}

	registry.Register("step1", TierCore, step1)
	registry.Register("step2", TierCore, step2)

	scenario := &Scenario{
		Name:    "fail-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name: "phase1",
				Actions: []Action{
					{Action: "step1"},
					{Action: "step2"}, // should not run
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusFail {
		t.Errorf("status = %s, want FAIL", result.Status)
	}
	if len(result.Phases[0].Actions) != 1 {
		t.Errorf("actions = %d, want 1 (should stop after failure)", len(result.Phases[0].Actions))
	}
	if len(step2.calls) != 0 {
		t.Error("step2 should not have been called")
	}
}

func TestEngine_IgnoreError(t *testing.T) {
	registry := NewRegistry()

	step1 := &mockHandler{err: fmt.Errorf("expected error")}
	step2 := &mockHandler{outputs: map[string]string{"value": "ok"}}

	registry.Register("step1", TierCore, step1)
	registry.Register("step2", TierCore, step2)

	scenario := &Scenario{
		Name:    "ignore-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name: "phase1",
				Actions: []Action{
					{Action: "step1", IgnoreError: true},
					{Action: "step2"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusPass {
		t.Errorf("status = %s, want PASS (error was ignored)", result.Status)
	}
	if len(step2.calls) != 1 {
		t.Error("step2 should have been called despite step1 error")
	}
}

func TestEngine_AlwaysPhaseRunsAfterFailure(t *testing.T) {
	registry := NewRegistry()

	failStep := &mockHandler{err: fmt.Errorf("fail")}
	cleanStep := &mockHandler{}

	registry.Register("fail_step", TierCore, failStep)
	registry.Register("clean_step", TierCore, cleanStep)

	scenario := &Scenario{
		Name:    "always-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name: "main",
				Actions: []Action{
					{Action: "fail_step"},
				},
			},
			{
				Name:   "cleanup",
				Always: true,
				Actions: []Action{
					{Action: "clean_step"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusFail {
		t.Errorf("status = %s, want FAIL", result.Status)
	}
	if len(result.Phases) != 2 {
		t.Fatalf("phases = %d, want 2 (cleanup should still run)", len(result.Phases))
	}
	if len(cleanStep.calls) != 1 {
		t.Error("cleanup step should have been called")
	}
}

func TestEngine_CancelBeforePhaseKeepsTypedStateAndRunsAlwaysPhase(t *testing.T) {
	registry := NewRegistry()

	mainStep := &mockHandler{}
	skippedStep := &mockHandler{}
	cleanStep := &mockHandler{}

	registry.Register("main_step", TierCore, mainStep)
	registry.Register("skipped_step", TierCore, skippedStep)
	registry.Register("clean_step", TierCore, cleanStep)

	scenario := &Scenario{
		Name:    "cancel-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name: "main",
				Actions: []Action{
					{Action: "main_step"},
				},
			},
			{
				Name: "skipped",
				Actions: []Action{
					{Action: "skipped_step"},
				},
			},
			{
				Name:   "cleanup",
				Always: true,
				Actions: []Action{
					{Action: "clean_step"},
				},
			},
		},
	}

	cancelChecks := 0
	engine := NewEngine(registry, nil)
	engine.CancelCheck = func() bool {
		cancelChecks++
		return cancelChecks > 1
	}
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusFail {
		t.Errorf("status = %s, want FAIL", result.Status)
	}
	if !result.Cancelled {
		t.Error("cancelled flag should be true")
	}
	if !strings.Contains(result.Error, "cancelled before phase skipped") {
		t.Errorf("error = %q, want cancel phase", result.Error)
	}
	if len(mainStep.calls) != 1 {
		t.Error("main step should have run before cancellation")
	}
	if len(skippedStep.calls) != 0 {
		t.Error("skipped step should not run after cancellation")
	}
	if len(cleanStep.calls) != 1 {
		t.Error("always cleanup should run after cancellation")
	}
	if len(result.Phases) != 2 {
		t.Fatalf("phases = %d, want main + cleanup", len(result.Phases))
	}
	if result.Phases[0].Name != "main" || result.Phases[1].Name != "cleanup" {
		t.Errorf("phases = %v, want main then cleanup", []string{result.Phases[0].Name, result.Phases[1].Name})
	}
}

func TestEngine_VarSubstitution(t *testing.T) {
	registry := NewRegistry()

	step1 := &mockHandler{outputs: map[string]string{"value": "/dev/sda"}}
	step2 := &mockHandler{}

	registry.Register("step1", TierCore, step1)
	registry.Register("step2", TierCore, step2)

	scenario := &Scenario{
		Name:    "var-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name: "phase1",
				Actions: []Action{
					{Action: "step1", SaveAs: "device"},
					{Action: "step2", Params: map[string]string{"device": "{{ device }}"}},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	engine.Run(context.Background(), scenario, actx)

	if len(step2.calls) != 1 {
		t.Fatalf("step2 not called")
	}
	if step2.calls[0].Params["device"] != "/dev/sda" {
		t.Errorf("device = %q, want /dev/sda", step2.calls[0].Params["device"])
	}
}

func TestEngine_EnvVars(t *testing.T) {
	registry := NewRegistry()

	step := &mockHandler{}
	registry.Register("step", TierCore, step)

	scenario := &Scenario{
		Name:    "env-test",
		Timeout: Duration{5 * time.Second},
		Env:     map[string]string{"repo_dir": "/tmp/repo"},
		Phases: []Phase{
			{
				Name: "phase1",
				Actions: []Action{
					{Action: "step", Params: map[string]string{"dir": "{{ repo_dir }}"}},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	engine.Run(context.Background(), scenario, actx)

	if len(step.calls) != 1 {
		t.Fatalf("step not called")
	}
	if step.calls[0].Params["dir"] != "/tmp/repo" {
		t.Errorf("dir = %q, want /tmp/repo", step.calls[0].Params["dir"])
	}
}

func TestEngine_Timeout(t *testing.T) {
	registry := NewRegistry()

	slowStep := ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			return nil, nil
		}
	})
	registry.Register("slow", TierCore, slowStep)

	scenario := &Scenario{
		Name:    "timeout-test",
		Timeout: Duration{100 * time.Millisecond},
		Phases: []Phase{
			{
				Name: "phase1",
				Actions: []Action{
					{Action: "slow"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}

	start := time.Now()
	result := engine.Run(context.Background(), scenario, actx)
	elapsed := time.Since(start)

	if result.Status != StatusFail {
		t.Errorf("status = %s, want FAIL", result.Status)
	}
	if elapsed > 2*time.Second {
		t.Errorf("took %v, expected timeout at ~100ms", elapsed)
	}
}

func TestEngine_UnknownAction(t *testing.T) {
	registry := NewRegistry()
	scenario := &Scenario{
		Name:    "unknown-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name: "phase1",
				Actions: []Action{
					{Action: "nonexistent"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusFail {
		t.Errorf("status = %s, want FAIL for unknown action", result.Status)
	}
}

func TestEngine_ParallelPhase(t *testing.T) {
	registry := NewRegistry()

	callCount := 0
	step := ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		callCount++
		time.Sleep(50 * time.Millisecond)
		return nil, nil
	})
	registry.Register("step", TierCore, step)

	scenario := &Scenario{
		Name:    "parallel-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name:     "phase1",
				Parallel: true,
				Actions: []Action{
					{Action: "step"},
					{Action: "step"},
					{Action: "step"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}

	start := time.Now()
	result := engine.Run(context.Background(), scenario, actx)
	elapsed := time.Since(start)

	if result.Status != StatusPass {
		t.Errorf("status = %s, want PASS", result.Status)
	}
	// Parallel: should take ~50ms, not 150ms.
	if elapsed > 200*time.Millisecond {
		t.Errorf("took %v, parallel should be faster", elapsed)
	}
}

func TestResolveVars(t *testing.T) {
	vars := map[string]string{
		"device": "/dev/sda",
		"md5":    "abc123",
	}

	tests := []struct {
		input string
		want  string
	}{
		{"{{ device }}", "/dev/sda"},
		{"{{md5}}", "abc123"},
		{"dev={{ device }}, hash={{ md5 }}", "dev=/dev/sda, hash=abc123"},
		{"no vars", "no vars"},
		{"{{ unknown }}", "{{ unknown }}"}, // unresolved stays
	}

	for _, tt := range tests {
		got := resolveVars(tt.input, vars)
		if got != tt.want {
			t.Errorf("resolveVars(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestEngine_VarsInResult(t *testing.T) {
	registry := NewRegistry()
	step := &mockHandler{outputs: map[string]string{"value": "saved-data"}}
	registry.Register("step", TierCore, step)

	scenario := &Scenario{
		Name:    "vars-result-test",
		Timeout: Duration{5 * time.Second},
		Env:     map[string]string{"env_key": "env_val"},
		Phases: []Phase{
			{
				Name: "phase1",
				Actions: []Action{
					{Action: "step", SaveAs: "my_var"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusPass {
		t.Fatalf("status = %s: %s", result.Status, result.Error)
	}

	// Verify vars are copied into result.
	if result.Vars == nil {
		t.Fatal("result.Vars is nil")
	}
	if result.Vars["my_var"] != "saved-data" {
		t.Errorf("result.Vars[my_var] = %q, want saved-data", result.Vars["my_var"])
	}
	if result.Vars["env_key"] != "env_val" {
		t.Errorf("result.Vars[env_key] = %q, want env_val", result.Vars["env_key"])
	}
}

func TestEngine_Repeat3Pass(t *testing.T) {
	registry := NewRegistry()

	callCount := 0
	step := ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		callCount++
		return map[string]string{"value": fmt.Sprintf("iter%d", callCount)}, nil
	})
	registry.Register("step", TierCore, step)

	scenario := &Scenario{
		Name:    "repeat-3-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name:   "repeating",
				Repeat: 3,
				Actions: []Action{
					{Action: "step"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusPass {
		t.Fatalf("status = %s, want PASS: %s", result.Status, result.Error)
	}
	if callCount != 3 {
		t.Errorf("step called %d times, want 3", callCount)
	}
	if len(result.Phases) != 3 {
		t.Fatalf("phases = %d, want 3", len(result.Phases))
	}
	// Check decorated names.
	for i, pr := range result.Phases {
		expected := fmt.Sprintf("repeating[%d/3]", i+1)
		if pr.Name != expected {
			t.Errorf("phase[%d].Name = %q, want %q", i, pr.Name, expected)
		}
	}
}

func TestEngine_RepeatFailStopsEarly(t *testing.T) {
	registry := NewRegistry()

	callCount := 0
	step := ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		callCount++
		if callCount == 2 {
			return nil, fmt.Errorf("fail on iter 2")
		}
		return nil, nil
	})
	registry.Register("step", TierCore, step)

	scenario := &Scenario{
		Name:    "repeat-fail-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name:   "repeating",
				Repeat: 5,
				Actions: []Action{
					{Action: "step"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusFail {
		t.Errorf("status = %s, want FAIL", result.Status)
	}
	if callCount != 2 {
		t.Errorf("step called %d times, want 2 (should stop on first failure)", callCount)
	}
	if len(result.Phases) != 2 {
		t.Errorf("phases = %d, want 2", len(result.Phases))
	}
}

func TestEngine_RepeatAggregateMedian(t *testing.T) {
	registry := NewRegistry()

	iter := 0
	values := []string{"100", "200", "150", "180", "170"}
	step := ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		v := values[iter]
		iter++
		return map[string]string{"value": v}, nil
	})
	registry.Register("step", TierCore, step)

	scenario := &Scenario{
		Name:    "aggregate-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name:      "bench",
				Repeat:    5,
				Aggregate: "median",
				TrimPct:   20,
				Actions: []Action{
					{Action: "step", SaveAs: "iops"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusPass {
		t.Fatalf("status = %s: %s", result.Status, result.Error)
	}
	if iter != 5 {
		t.Fatalf("step called %d times, want 5", iter)
	}

	// Verify aggregated vars exist.
	if v := actx.Vars["iops_median"]; v == "" {
		t.Fatal("iops_median not set")
	}
	if v := actx.Vars["iops_mean"]; v == "" {
		t.Fatal("iops_mean not set")
	}
	if v := actx.Vars["iops_all"]; v == "" {
		t.Fatal("iops_all not set")
	}
	if v := actx.Vars["iops_n"]; v == "" {
		t.Fatal("iops_n not set")
	}

	// The primary var should be overwritten with the median.
	// Values: [100, 200, 150, 180, 170], trim 20% = remove 1 from each end
	// Sorted: [100, 150, 170, 180, 200], trimmed: [150, 170, 180]
	// Median of [150, 170, 180] = 170
	if actx.Vars["iops"] != "170.00" {
		t.Errorf("iops = %q, want 170.00 (median after trim)", actx.Vars["iops"])
	}
}

func TestEngine_RepeatAggregateMean(t *testing.T) {
	registry := NewRegistry()

	iter := 0
	values := []string{"100", "200", "150", "180", "170"}
	step := ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		v := values[iter]
		iter++
		return map[string]string{"value": v}, nil
	})
	registry.Register("step", TierCore, step)

	scenario := &Scenario{
		Name:    "aggregate-mean-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name:      "bench",
				Repeat:    5,
				Aggregate: "mean",
				TrimPct:   20,
				Actions: []Action{
					{Action: "step", SaveAs: "iops"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusPass {
		t.Fatalf("status = %s: %s", result.Status, result.Error)
	}

	// Trimmed: [150, 170, 180], mean = 166.67
	if actx.Vars["iops"] != "166.67" {
		t.Errorf("iops = %q, want 166.67 (mean after trim)", actx.Vars["iops"])
	}
}

func TestEngine_RepeatAggregateNone(t *testing.T) {
	registry := NewRegistry()

	iter := 0
	step := ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		iter++
		return map[string]string{"value": fmt.Sprintf("%d", iter*100)}, nil
	})
	registry.Register("step", TierCore, step)

	scenario := &Scenario{
		Name:    "aggregate-none-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name:      "bench",
				Repeat:    3,
				Aggregate: "none",
				Actions: []Action{
					{Action: "step", SaveAs: "iops"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusPass {
		t.Fatalf("status = %s: %s", result.Status, result.Error)
	}

	// With aggregate: none, the var should hold the last iteration's value.
	if actx.Vars["iops"] != "300" {
		t.Errorf("iops = %q, want 300 (last iteration, no aggregation)", actx.Vars["iops"])
	}
	// And no aggregate vars should be set.
	if _, ok := actx.Vars["iops_median"]; ok {
		t.Error("iops_median should not be set with aggregate: none")
	}
}

func TestTrimOutliers(t *testing.T) {
	tests := []struct {
		name   string
		values []float64
		pct    int
		want   int // expected length after trim
	}{
		{"5 values trim 20%", []float64{1, 2, 3, 4, 5}, 20, 3},
		{"10 values trim 10%", []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, 10, 8},
		{"3 values trim 20%", []float64{1, 2, 3}, 20, 1},
		{"2 values no trim", []float64{1, 2}, 20, 2},
		{"empty no trim", []float64{}, 20, 0},
		{"no trim pct 0", []float64{1, 2, 3, 4, 5}, 0, 5},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := trimOutliers(tt.values, tt.pct)
			if len(got) != tt.want {
				t.Errorf("trimOutliers(%v, %d) len = %d, want %d", tt.values, tt.pct, len(got), tt.want)
			}
		})
	}
}

// TestParse_InlineParams verifies that YAML fields not in the Action struct
// are captured into Params via the inline tag. This is a regression test for
// the snapshot-stress failure where `id: "1"` was not captured.
func TestParse_InlineParams(t *testing.T) {
	yaml := `
name: inline-test
timeout: 5m
topology:
  nodes:
    node1:
      host: "127.0.0.1"
      is_local: true
targets:
  primary:
    node: node1
    iscsi_port: 3260
    admin_port: 8080
    iqn_suffix: test-primary
phases:
  - name: test_phase
    actions:
      - action: snapshot_create
        target: primary
        id: "42"
      - action: dd_write
        node: node1
        device: "/dev/sda"
        bs: 4k
        count: "10"
      - action: kubectl_apply
        node: node1
        file: "/tmp/cr.yaml"
        namespace: "sw-block"
`

	s, err := Parse([]byte(yaml))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}

	// Verify inline params are captured for each action type.
	phase := s.Phases[0]

	// snapshot_create: id should be in Params
	snapAct := phase.Actions[0]
	if snapAct.Params["id"] != "42" {
		t.Errorf("snapshot_create: id = %q, want %q (inline param not captured)",
			snapAct.Params["id"], "42")
	}

	// dd_write: device, bs, count should be in Params
	ddAct := phase.Actions[1]
	if ddAct.Params["device"] != "/dev/sda" {
		t.Errorf("dd_write: device = %q, want /dev/sda", ddAct.Params["device"])
	}
	if ddAct.Params["bs"] != "4k" {
		t.Errorf("dd_write: bs = %q, want 4k", ddAct.Params["bs"])
	}
	if ddAct.Params["count"] != "10" {
		t.Errorf("dd_write: count = %q, want 10", ddAct.Params["count"])
	}

	// kubectl_apply: file, namespace should be in Params
	k8sAct := phase.Actions[2]
	if k8sAct.Params["file"] != "/tmp/cr.yaml" {
		t.Errorf("kubectl_apply: file = %q, want /tmp/cr.yaml", k8sAct.Params["file"])
	}
	if k8sAct.Params["namespace"] != "sw-block" {
		t.Errorf("kubectl_apply: namespace = %q, want sw-block", k8sAct.Params["namespace"])
	}
}

// TestResolveAction_PreservesInlineParams verifies that resolveAction doesn't
// lose inline params when copying the action.
func TestResolveAction_PreservesInlineParams(t *testing.T) {
	act := Action{
		Action: "snapshot_create",
		Target: "primary",
		Params: map[string]string{
			"id":     "5",
			"device": "{{ dev }}",
		},
	}

	vars := map[string]string{"dev": "/dev/sdb"}
	resolved := resolveAction(act, vars)

	if resolved.Params["id"] != "5" {
		t.Errorf("id = %q, want 5", resolved.Params["id"])
	}
	if resolved.Params["device"] != "/dev/sdb" {
		t.Errorf("device = %q, want /dev/sdb (should resolve var)", resolved.Params["device"])
	}
}

func TestEngine_CleanupVars(t *testing.T) {
	registry := NewRegistry()

	inject := &mockHandler{outputs: map[string]string{
		"__cleanup_netem": "tc qdisc del dev eth0 root",
	}}
	clear := ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		cmd := actx.Vars["__cleanup_netem"]
		if cmd == "" {
			return nil, fmt.Errorf("cleanup var not found")
		}
		return map[string]string{"value": cmd}, nil
	})

	registry.Register("inject", TierCore, inject)
	registry.Register("clear", TierCore, clear)

	scenario := &Scenario{
		Name:    "cleanup-var-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name: "inject",
				Actions: []Action{
					{Action: "inject"},
				},
			},
			{
				Name: "clear",
				Actions: []Action{
					{Action: "clear", SaveAs: "result"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusPass {
		t.Errorf("status = %s, want PASS: %s", result.Status, result.Error)
	}
	if actx.Vars["result"] != "tc qdisc del dev eth0 root" {
		t.Errorf("result = %q", actx.Vars["result"])
	}
}

func TestEngine_ActionTimeout_Enforced(t *testing.T) {
	registry := NewRegistry()

	// Action that sleeps forever, should be killed by action-level timeout.
	slowStep := ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(30 * time.Second):
			return nil, nil
		}
	})
	registry.Register("slow", TierCore, slowStep)

	scenario := &Scenario{
		Name:    "action-timeout-test",
		Timeout: Duration{10 * time.Second}, // scenario timeout is generous
		Phases: []Phase{
			{
				Name: "phase1",
				Actions: []Action{
					{Action: "slow", Timeout: "150ms"},
				},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}

	start := time.Now()
	result := engine.Run(context.Background(), scenario, actx)
	elapsed := time.Since(start)

	if result.Status != StatusFail {
		t.Errorf("status = %s, want FAIL", result.Status)
	}
	// Should timeout at ~150ms, not 10s.
	if elapsed > 2*time.Second {
		t.Errorf("took %v, action timeout should have fired at ~150ms", elapsed)
	}
	// Error message should mention the action name and timeout.
	if len(result.Phases) > 0 && len(result.Phases[0].Actions) > 0 {
		errMsg := result.Phases[0].Actions[0].Error
		if !strings.Contains(errMsg, "slow") || !strings.Contains(errMsg, "timed out") {
			t.Errorf("error = %q, should mention action name and timeout", errMsg)
		}
	}
}

func TestEngine_TempRoot_UniquePerRun(t *testing.T) {
	registry := NewRegistry()
	step := &mockHandler{}
	registry.Register("step", TierCore, step)

	scenario := &Scenario{
		Name:    "tempdir-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name:    "phase1",
				Actions: []Action{{Action: "step"}},
			},
		},
	}

	engine := NewEngine(registry, nil)

	// Run 1
	actx1 := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	engine.Run(context.Background(), scenario, actx1)

	// Small delay so timestamp differs.
	time.Sleep(2 * time.Millisecond)

	// Run 2
	actx2 := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
	}
	engine.Run(context.Background(), scenario, actx2)

	// Both should have TempRoot set and they should differ.
	if actx1.TempRoot == "" {
		t.Fatal("run 1: TempRoot is empty")
	}
	if actx2.TempRoot == "" {
		t.Fatal("run 2: TempRoot is empty")
	}
	if actx1.TempRoot == actx2.TempRoot {
		t.Errorf("TempRoot should be unique per run: both = %q", actx1.TempRoot)
	}

	// __temp_dir var should be set.
	if actx1.Vars["__temp_dir"] != actx1.TempRoot {
		t.Errorf("__temp_dir = %q, want %q", actx1.Vars["__temp_dir"], actx1.TempRoot)
	}

	// Should contain scenario name.
	if !strings.Contains(actx1.TempRoot, "tempdir-test") {
		t.Errorf("TempRoot %q should contain scenario name", actx1.TempRoot)
	}
}

func TestEngine_TempRoot_PreservedIfSet(t *testing.T) {
	registry := NewRegistry()
	step := &mockHandler{}
	registry.Register("step", TierCore, step)

	scenario := &Scenario{
		Name:    "tempdir-preset-test",
		Timeout: Duration{5 * time.Second},
		Phases: []Phase{
			{
				Name:    "phase1",
				Actions: []Action{{Action: "step"}},
			},
		},
	}

	engine := NewEngine(registry, nil)
	actx := &ActionContext{
		Scenario: scenario,
		Vars:     make(map[string]string),
		Log:      func(string, ...interface{}) {},
		TempRoot: "/custom/temp/path",
	}
	engine.Run(context.Background(), scenario, actx)

	if actx.TempRoot != "/custom/temp/path" {
		t.Errorf("TempRoot = %q, want /custom/temp/path (should preserve caller-set value)", actx.TempRoot)
	}
}

func TestParse_AggregateValidation(t *testing.T) {
	base := `
name: validate-test
timeout: 5m
topology:
  nodes:
    node1:
      host: "127.0.0.1"
      is_local: true
targets:
  primary:
    node: node1
    iscsi_port: 3260
    admin_port: 8080
    iqn_suffix: test
phases:
  - name: bench
    repeat: 5
    aggregate: "%s"
    trim_pct: %d
    actions:
      - action: exec
        node: node1
        cmd: "echo 1"
`

	tests := []struct {
		name      string
		aggregate string
		trimPct   int
		wantErr   bool
	}{
		{"valid median", "median", 20, false},
		{"valid mean", "mean", 10, false},
		{"valid none", "none", 0, false},
		{"valid empty", "", 0, false},
		{"invalid aggregate", "invalid", 0, true},
		{"trim_pct too high", "median", 50, true},
		{"trim_pct negative", "median", -1, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			yaml := fmt.Sprintf(base, tt.aggregate, tt.trimPct)
			_, err := Parse([]byte(yaml))
			if tt.wantErr && err == nil {
				t.Error("expected error")
			}
			if !tt.wantErr && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
}

// TestEngine_EnvMerge_ExistingVarsWin verifies that existing actx.Vars
// survive engine.Run's env seeding (merge, not overwrite).
// This is critical for cluster manager: it sets master_url before Run,
// and Run must not overwrite it from scenario.Env.
func TestEngine_EnvMerge_ExistingVarsWin(t *testing.T) {
	registry := NewRegistry()
	registry.RegisterFunc("print", TierCore, func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		return map[string]string{"value": actx.Vars["master_url"]}, nil
	})

	scenario := &Scenario{
		Name:    "merge-test",
		Timeout: Duration{30 * time.Second},
		Env:     map[string]string{"master_url": "http://env-value:9333", "other": "from-env"},
		Phases: []Phase{
			{Name: "check", Actions: []Action{
				{Action: "print", SaveAs: "result"},
			}},
		},
	}

	actx := &ActionContext{
		Scenario: scenario,
		Vars:     map[string]string{"master_url": "http://cluster-manager:9520"},
		Nodes:    map[string]NodeRunner{},
		Targets:  map[string]TargetRunner{},
		Log:      t.Logf,
	}

	engine := NewEngine(registry, t.Logf)
	result := engine.Run(context.Background(), scenario, actx)

	if result.Status != StatusPass {
		t.Fatalf("status=%s, error=%s", result.Status, result.Error)
	}

	// master_url should be the cluster manager's value, NOT the env value.
	if actx.Vars["master_url"] != "http://cluster-manager:9520" {
		t.Fatalf("master_url overwritten: got %q, want http://cluster-manager:9520", actx.Vars["master_url"])
	}
	// other should come from env (no pre-existing value).
	if actx.Vars["other"] != "from-env" {
		t.Fatalf("other: got %q, want from-env", actx.Vars["other"])
	}
}

// A run whose scenario timeout fires is capped: it says so ("capped" in
// its error, Capped set) and never PASSes, also when the action running
// at the cap swallows the deadline and returns without an error.
func TestEngine_ScenarioTimeoutIsCapped(t *testing.T) {
	for name, swallow := range map[string]bool{"an action that answers the deadline": false, "an action that swallows it": true} {
		registry := NewRegistry()
		registry.Register("slow", TierCore, ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
			select {
			case <-ctx.Done():
				if swallow {
					return map[string]string{"value": "stopped"}, nil
				}
				return nil, ctx.Err()
			case <-time.After(10 * time.Second):
				return nil, nil
			}
		}))
		scenario := &Scenario{Name: "capped", Timeout: Duration{100 * time.Millisecond}, Phases: []Phase{{Name: "work", Actions: []Action{{Action: "slow"}}}}}
		result := NewEngine(registry, nil).Run(context.Background(), scenario, &ActionContext{Scenario: scenario, Vars: map[string]string{}, Log: func(string, ...interface{}) {}})
		if result.Status != StatusFail || !result.Capped || !strings.Contains(result.Error, "capped") {
			t.Errorf("%s: status %s capped %v error %q: a capped run says so and never PASSes", name, result.Status, result.Capped, result.Error)
		}
	}
	// A run that ends within its timeout is not capped.
	registry := NewRegistry()
	registry.Register("quick", TierCore, ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) { return nil, nil }))
	scenario := &Scenario{Name: "in time", Timeout: Duration{5 * time.Second}, Phases: []Phase{{Name: "work", Actions: []Action{{Action: "quick"}}}}}
	if result := NewEngine(registry, nil).Run(context.Background(), scenario, &ActionContext{Scenario: scenario, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}); result.Status != StatusPass || result.Capped {
		t.Errorf("in time: status %s capped %v", result.Status, result.Capped)
	}
}

// A step whose own timeout fires is capped: the step FAILs and says so,
// also when its action swallows the deadline and returns without an
// error; the run is FAIL and Capped.
func TestEngine_StepTimeoutSwallowedIsCapped(t *testing.T) {
	registry := NewRegistry()
	registry.Register("swallow", TierCore, ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		select {
		case <-ctx.Done():
			return map[string]string{"value": "stopped at its bound"}, nil
		case <-time.After(10 * time.Second):
			return nil, nil
		}
	}))
	scenario := &Scenario{Name: "step cap", Timeout: Duration{10 * time.Second}, Phases: []Phase{{Name: "work", Actions: []Action{{Action: "swallow", Timeout: "150ms"}}}}}
	result := NewEngine(registry, nil).Run(context.Background(), scenario, &ActionContext{Scenario: scenario, Vars: map[string]string{}, Log: func(string, ...interface{}) {}})
	if result.Status != StatusFail || !result.Capped || !strings.Contains(result.Error, "capped") {
		t.Fatalf("status %s capped %v error %q: a step past its timeout says so and never PASSes", result.Status, result.Capped, result.Error)
	}
	if a := result.Phases[0].Actions[0]; a.Status != StatusFail || !strings.Contains(a.Error, "capped: timed out after 150ms") {
		t.Fatalf("the step: %s %q", a.Status, a.Error)
	}
}

// capRegistry: "swallow" returns no error at its deadline; "mark" counts
// its runs (execution went on past a capped step).
func capRegistry(marks *int32) *Registry {
	registry := NewRegistry()
	registry.Register("swallow", TierCore, ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		select {
		case <-ctx.Done():
			return map[string]string{"value": "stopped at its bound"}, nil
		case <-time.After(10 * time.Second):
			return nil, nil
		}
	}))
	registry.Register("mark", TierCore, ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		atomic.AddInt32(marks, 1)
		return nil, nil
	}))
	return registry
}

// A step capped by its own timeout under ignore_error lets the run go on,
// but the run is Capped and never PASSes: sequential and parallel phases
// alike. An always-phase step's own cap makes the run Capped too.
func TestEngine_IgnoredOrCleanupCapIsCapped(t *testing.T) {
	capped := Action{Action: "swallow", Timeout: "100ms", IgnoreError: true}
	for name, phases := range map[string][]Phase{
		"sequential, ignore_error": {{Name: "work", Actions: []Action{capped, {Action: "mark"}}}, {Name: "after", Actions: []Action{{Action: "mark"}}}},
		"parallel, ignore_error":   {{Name: "work", Parallel: true, Actions: []Action{capped, {Action: "mark"}}}, {Name: "after", Actions: []Action{{Action: "mark"}}}},
		"always phase, own cap":    {{Name: "work", Actions: []Action{{Action: "mark"}, {Action: "mark"}}}, {Name: "cleanup", Always: true, Actions: []Action{{Action: "swallow", Timeout: "100ms"}}}},
	} {
		var marks int32
		scenario := &Scenario{Name: "ignored cap", Timeout: Duration{10 * time.Second}, Phases: phases}
		result := NewEngine(capRegistry(&marks), nil).Run(context.Background(), scenario, &ActionContext{Scenario: scenario, Vars: map[string]string{}, Log: func(string, ...interface{}) {}})
		if marks != 2 {
			t.Errorf("%s: %d mark step(s) ran, want 2: the run goes on past an ignored cap", name, marks)
		}
		if result.Status != StatusFail || !result.Capped || !strings.Contains(result.Error, "capped") {
			t.Errorf("%s: status %s capped %v error %q: a capped step makes the run Capped, never PASS", name, result.Status, result.Capped, result.Error)
		}
	}
	// No cap, no ignore: PASS, not capped.
	var marks int32
	scenario := &Scenario{Name: "clean", Timeout: Duration{10 * time.Second}, Phases: []Phase{{Name: "work", Actions: []Action{{Action: "mark", IgnoreError: true, Timeout: "5s"}}}, {Name: "cleanup", Always: true, Actions: []Action{{Action: "mark", Timeout: "5s"}}}}}
	if result := NewEngine(capRegistry(&marks), nil).Run(context.Background(), scenario, &ActionContext{Scenario: scenario, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}); result.Status != StatusPass || result.Capped {
		t.Errorf("clean: status %s capped %v error %q", result.Status, result.Capped, result.Error)
	}
}

// The cause that ends a bound first decides whether it is the run's own
// cap, never the parent's state when the step returns: an own cap stays
// one when the caller cancels afterwards, and a caller's bound that ends
// first (its deadline, or its own cause) is never labelled the step's or
// the scenario's cap; such a run is not PASS either.
func TestEngine_CapCauseIsTheWinningBound(t *testing.T) {
	errBudget := errors.New("the caller's budget ran out")
	quiet := func(string, ...interface{}) {}
	type parentFn func() (context.Context, context.CancelCauseFunc)
	withCancel := func() (context.Context, context.CancelCauseFunc) {
		return context.WithCancelCause(context.Background())
	}
	withDeadline := func(cause error) parentFn {
		return func() (context.Context, context.CancelCauseFunc) {
			ctx, cancel := context.WithTimeoutCause(context.Background(), 100*time.Millisecond, cause)
			return ctx, func(error) { cancel() }
		}
	}
	cases := []struct {
		name          string
		scenarioCap   time.Duration
		stepCap       string
		parent        parentFn
		cancelAfter   error // the handler cancels the caller with this cause after its own bound fired
		capped        bool
		errorContains string
	}{
		{"own step cap, then the caller cancels", 0, "150ms", withCancel, context.Canceled, true, "capped: timed out after 150ms"},
		{"own step cap, then the caller cancels with its cause", 0, "150ms", withCancel, errBudget, true, "capped: timed out after 150ms"},
		{"own scenario cap, then the caller cancels", 150 * time.Millisecond, "", withCancel, context.Canceled, true, "capped: the scenario's timeout"},
		{"the caller's deadline before the step's and the scenario's", 10 * time.Second, "5s", withDeadline(nil), nil, false, "deadline exceeded"},
		{"the caller's deadline with its cause before the own caps", 10 * time.Second, "5s", withDeadline(errBudget), nil, false, "the caller's budget ran out"},
	}
	for _, c := range cases {
		parent, cancel := c.parent()
		registry := NewRegistry()
		registry.Register("swallow", TierCore, ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
			select {
			case <-ctx.Done():
				if c.cancelAfter != nil {
					cancel(c.cancelAfter)
					<-parent.Done()
				}
				return map[string]string{"value": "stopped"}, nil
			case <-time.After(10 * time.Second):
				return nil, nil
			}
		}))
		scenario := &Scenario{Name: "cause", Timeout: Duration{c.scenarioCap}, Phases: []Phase{{Name: "work", Actions: []Action{{Action: "swallow", Timeout: c.stepCap}}}}}
		result := NewEngine(registry, nil).Run(parent, scenario, &ActionContext{Scenario: scenario, Vars: map[string]string{}, Log: quiet})
		cancel(nil)
		if result.Status == StatusPass || result.Capped != c.capped || !strings.Contains(result.Error, c.errorContains) {
			t.Errorf("%s: status %s capped %v (want %v) error %q (want it to name %q)", c.name, result.Status, result.Capped, c.capped, result.Error, c.errorContains)
		}
		if !c.capped && strings.Contains(result.Error, "capped") {
			t.Errorf("%s: a caller's bound labelled as the run's own cap: %q", c.name, result.Error)
		}
	}
}

// A bound that fires at the classification boundary (after the work ended,
// while the run or the step reads how its context ended) is classified
// from one snapshot: Err first, then its immutable Cause. The own bound
// that fired there is the own cap, never "interrupted (<nil>)" nor an
// outer bound.
func TestEngine_CapSnapshotAtTheBoundary(t *testing.T) {
	defer func(f func(string, context.Context)) { settleSeam = f }(settleSeam)
	quiet := func(string, ...interface{}) {}
	registry := NewRegistry()
	registry.Register("quick", TierCore, ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		return nil, nil
	}))
	registry.Register("refused", TierCore, ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		return nil, errors.New("refused")
	}))
	at := func(which string) func(string, context.Context) {
		return func(what string, ctx context.Context) {
			if what == which {
				<-ctx.Done()
			}
		}
	}
	// The run: its own timeout fires at the boundary.
	settleSeam = at("run")
	s := &Scenario{Name: "run boundary", Timeout: Duration{150 * time.Millisecond}, Phases: []Phase{{Name: "work", Actions: []Action{{Action: "quick"}}}}}
	r := NewEngine(registry, nil).Run(context.Background(), s, &ActionContext{Scenario: s, Vars: map[string]string{}, Log: quiet})
	if !r.Capped || r.Status != StatusFail || !strings.Contains(r.Error, "capped: the scenario's timeout") || strings.Contains(r.Error, "interrupted") {
		t.Errorf("the run's boundary: status %s capped %v error %q: its own timeout fired, read from one snapshot", r.Status, r.Capped, r.Error)
	}
	// A step: its own timeout fires at the boundary.
	settleSeam = at("step")
	s = &Scenario{Name: "step boundary", Phases: []Phase{{Name: "work", Actions: []Action{{Action: "refused", Timeout: "150ms"}}}}}
	r = NewEngine(registry, nil).Run(context.Background(), s, &ActionContext{Scenario: s, Vars: map[string]string{}, Log: quiet})
	a := r.Phases[0].Actions[0]
	if !a.Capped || !r.Capped || !strings.Contains(a.Error, "capped: timed out after 150ms") || strings.Contains(a.Error, "outer bound") {
		t.Errorf("the step's boundary: capped %v/%v error %q: its own timeout fired, read from one snapshot", a.Capped, r.Capped, a.Error)
	}
}

// flipCtx is a context whose bound fires at an exact point of a read: once
// armed, the first Value lookup (context.Cause looks its cause up by Value)
// ends it with DeadlineExceeded; Err reads never fire it. A classification
// that reads Err first sees a live context and never looks the cause up; one
// that reads Cause first fires the bound between its two reads.
type flipCtx struct {
	context.Context
	armed, fired atomic.Bool
	done         chan struct{}
}

func newFlipCtx() *flipCtx { return &flipCtx{Context: context.Background(), done: make(chan struct{})} }

func (c *flipCtx) Done() <-chan struct{} { return c.done }

func (c *flipCtx) Err() error {
	if c.fired.Load() {
		return context.DeadlineExceeded
	}
	return nil
}

func (c *flipCtx) Value(key any) any {
	if c.armed.Load() && c.fired.CompareAndSwap(false, true) {
		close(c.done)
	}
	return nil
}

// The run's classification reads one snapshot, Err first: with the bound
// firing between the old ordered reads (Cause, then Err), a run whose work
// ended while its context was live is classified from that live snapshot
// (PASS), never as "interrupted ... (<nil>)" nor by a cause read before
// its context ended. The Cause-before-Err mutant fails this control.
func TestEngine_CapSnapshotReadsErrBeforeCause(t *testing.T) {
	defer func(f func(string, context.Context)) { settleSeam = f }(settleSeam)
	registry := NewRegistry()
	registry.Register("quick", TierCore, ActionHandlerFunc(func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		return nil, nil
	}))
	ctx := newFlipCtx()
	settleSeam = func(what string, _ context.Context) {
		if what == "run" {
			ctx.armed.Store(true)
		}
	}
	s := &Scenario{Name: "read order", Phases: []Phase{{Name: "work", Actions: []Action{{Action: "quick"}}}}}
	r := NewEngine(registry, nil).Run(ctx, s, &ActionContext{Scenario: s, Vars: map[string]string{}, Log: func(string, ...interface{}) {}})
	if r.Status != StatusPass || r.Capped || strings.Contains(r.Error, "interrupted") {
		t.Fatalf("status %s capped %v error %q: the snapshot is read Err first, its context live at that read", r.Status, r.Capped, r.Error)
	}
}

// A RunStopError fails its step whatever its ignore_error and stops the
// run: no later step or normal phase runs, the always phases do.
func TestEngine_RunStopIsNotIgnorable(t *testing.T) {
	var marks atomic.Int32
	registry := NewRegistry()
	registry.Register("stop", TierCore, ActionHandlerFunc(func(context.Context, *ActionContext, Action) (map[string]string, error) {
		return nil, fmt.Errorf("probe: %w", &RunStopError{Err: errors.New("not joined")})
	}))
	registry.Register("mark", TierCore, ActionHandlerFunc(func(context.Context, *ActionContext, Action) (map[string]string, error) {
		marks.Add(1)
		return nil, nil
	}))
	s := &Scenario{Name: "stop", Phases: []Phase{
		{Name: "work", Actions: []Action{{Action: "stop", IgnoreError: true}, {Action: "mark"}}},
		{Name: "later", Actions: []Action{{Action: "mark"}}},
		{Name: "cleanup", Always: true, Actions: []Action{{Action: "mark"}}},
	}}
	r := NewEngine(registry, nil).Run(context.Background(), s, &ActionContext{Scenario: s, Vars: map[string]string{}, Log: func(string, ...interface{}) {}})
	a := r.Phases[0].Actions[0]
	if r.Status != StatusFail || a.Status != StatusFail || !a.Stopped || !strings.Contains(r.Error, "run stop: not joined") {
		t.Fatalf("run %s, step %s stopped %v, error %q: a run stop is never ignorable", r.Status, a.Status, a.Stopped, r.Error)
	}
	if marks.Load() != 1 {
		t.Fatalf("%d mark(s) ran, want 1 (the always phase only)", marks.Load())
	}
}
