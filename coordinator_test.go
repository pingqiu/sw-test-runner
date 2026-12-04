package testrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// newTestCoordinator creates a coordinator on a random port for testing.
func newTestCoordinator(t *testing.T, expected map[string]string) *Coordinator {
	t.Helper()
	c := NewCoordinator(CoordinatorConfig{
		Port:     0, // random
		Token:    "test-token",
		Expected: expected,
	})
	if err := c.Start(); err != nil {
		t.Fatalf("start coordinator: %v", err)
	}
	t.Cleanup(func() { c.Stop() })
	return c
}

func TestCoordinator_RegisterAgent(t *testing.T) {
	c := newTestCoordinator(t, map[string]string{"agent1": "127.0.0.1:9100"})

	c.RegisterAgent("agent1", "127.0.0.1:9100")

	if !c.IsAgentRegistered("agent1") {
		t.Error("agent1 should be registered")
	}
	if c.IsAgentRegistered("agent2") {
		t.Error("agent2 should not be registered")
	}
	if c.RegisteredAgentCount() != 1 {
		t.Errorf("count = %d, want 1", c.RegisteredAgentCount())
	}
}

func TestCoordinator_WaitForAgents_AlreadyRegistered(t *testing.T) {
	c := newTestCoordinator(t, map[string]string{"a1": "host:9100"})
	c.RegisterAgent("a1", "host:9100")

	ctx := context.Background()
	if err := c.WaitForAgents(ctx, 1*time.Second); err != nil {
		t.Fatalf("WaitForAgents: %v", err)
	}
}

func TestCoordinator_WaitForAgents_Timeout(t *testing.T) {
	c := newTestCoordinator(t, map[string]string{"a1": "host:9100", "a2": "host:9200"})
	c.RegisterAgent("a1", "host:9100")
	// a2 never registers

	ctx := context.Background()
	err := c.WaitForAgents(ctx, 100*time.Millisecond)
	if err == nil {
		t.Fatal("expected timeout error")
	}
}

func TestCoordinator_WaitForAgents_NoExpected(t *testing.T) {
	c := newTestCoordinator(t, map[string]string{})
	ctx := context.Background()
	if err := c.WaitForAgents(ctx, 100*time.Millisecond); err != nil {
		t.Fatalf("WaitForAgents with empty expected: %v", err)
	}
}

func TestCoordinator_BuildNodeAgentMap(t *testing.T) {
	c := newTestCoordinator(t, map[string]string{"tp01": "host:9100"})
	c.RegisterAgent("tp01", "host:9100")

	s := &Scenario{
		Topology: Topology{
			Agents: map[string]string{"tp01": "host:9100"},
			Nodes: map[string]NodeSpec{
				"node1": {Host: "host", Agent: "tp01"},
				"node2": {Host: "host2"},
			},
		},
	}

	m := c.buildNodeAgentMap(s)
	if m["node1"] != "tp01" {
		t.Errorf("node1 → %q, want tp01", m["node1"])
	}
}

func TestCoordinator_ResolveActionAgent(t *testing.T) {
	c := newTestCoordinator(t, map[string]string{"tp01": "h:9100", "m01": "h:9200"})
	c.RegisterAgent("tp01", "h:9100")
	c.RegisterAgent("m01", "h:9200")

	s := &Scenario{
		Targets: map[string]TargetSpec{
			"primary": {Node: "node_tp01"},
		},
		Topology: Topology{
			Nodes: map[string]NodeSpec{
				"node_tp01": {Agent: "tp01"},
				"node_m01":  {Agent: "m01"},
			},
		},
	}
	nodeToAgent := map[string]string{"node_tp01": "tp01", "node_m01": "m01"}

	// By node.
	agent := c.resolveActionAgent(s, Action{Node: "node_tp01"}, nodeToAgent)
	if agent != "tp01" {
		t.Errorf("by node: got %q, want tp01", agent)
	}

	// By target.
	agent = c.resolveActionAgent(s, Action{Target: "primary"}, nodeToAgent)
	if agent != "tp01" {
		t.Errorf("by target: got %q, want tp01", agent)
	}

	// Fallback.
	agent = c.resolveActionAgent(s, Action{}, nodeToAgent)
	if agent == "" {
		t.Error("fallback should return some agent")
	}
}

// --- Integration: Coordinator + Agent ---

func TestCoordinatorAgent_PhaseDispatch(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}

	// Create a test action that returns a value.
	registry := NewRegistry()
	registry.RegisterFunc("echo_test", TierCore, func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		msg := act.Params["msg"]
		if msg == "" {
			msg = "default"
		}
		return map[string]string{"value": msg}, nil
	})
	registry.RegisterFunc("fail_test", TierCore, func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		return nil, fmt.Errorf("intentional failure")
	})

	// Start agent.
	agent := NewAgent(AgentConfig{
		Port:     0,
		Token:    "tok",
		Nodes:    []string{"test_node"},
		Registry: registry,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	go agent.Start(ctx)
	// Wait for listener.
	for i := 0; i < 50; i++ {
		if agent.ListenAddr() != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if agent.ListenAddr() == "" {
		t.Fatal("agent didn't start")
	}

	// Start coordinator.
	coord := NewCoordinator(CoordinatorConfig{
		Port:     0,
		Token:    "tok",
		Expected: map[string]string{"test_node": agent.ListenAddr()},
	})
	if err := coord.Start(); err != nil {
		t.Fatalf("start coordinator: %v", err)
	}
	defer coord.Stop()

	// Register agent.
	coord.RegisterAgent("test_node", agent.ListenAddr())

	// Define scenario.
	s := &Scenario{
		Name:    "test-dispatch",
		Timeout: Duration{30 * time.Second},
		Env:     map[string]string{"greeting": "hello"},
		Topology: Topology{
			Agents: map[string]string{"test_node": agent.ListenAddr()},
			Nodes:  map[string]NodeSpec{"test_node": {Host: "127.0.0.1", Agent: "test_node"}},
		},
		Phases: []Phase{
			{
				Name: "echo_phase",
				Actions: []Action{
					{Action: "echo_test", Node: "test_node", SaveAs: "echo_result", Params: map[string]string{"msg": "world"}},
				},
			},
		},
	}

	result := coord.RunScenario(ctx, s, registry)
	if result.Status != StatusPass {
		t.Fatalf("scenario failed: %s", result.Error)
	}
	if len(result.Phases) != 1 {
		t.Fatalf("expected 1 phase, got %d", len(result.Phases))
	}
	if len(result.Phases[0].Actions) != 1 {
		t.Fatalf("expected 1 action result, got %d", len(result.Phases[0].Actions))
	}
	if result.Phases[0].Actions[0].Status != StatusPass {
		t.Errorf("action status = %s", result.Phases[0].Actions[0].Status)
	}
}

func TestCoordinatorAgent_VarMerge(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}

	// Two actions: first produces a var, second uses it.
	registry := NewRegistry()
	callCount := 0
	registry.RegisterFunc("produce_var", TierCore, func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		callCount++
		return map[string]string{"value": fmt.Sprintf("produced-%d", callCount)}, nil
	})
	registry.RegisterFunc("check_var", TierCore, func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		expected := act.Params["expected"]
		got := act.Params["actual"]
		if got != expected {
			return nil, fmt.Errorf("var mismatch: got %q, want %q", got, expected)
		}
		return map[string]string{"value": "ok"}, nil
	})

	agent := NewAgent(AgentConfig{Port: 0, Token: "tok", Nodes: []string{"n1"}, Registry: registry})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go agent.Start(ctx)
	for i := 0; i < 50; i++ {
		if agent.ListenAddr() != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	coord := NewCoordinator(CoordinatorConfig{Port: 0, Token: "tok", Expected: map[string]string{"n1": agent.ListenAddr()}})
	coord.Start()
	defer coord.Stop()
	coord.RegisterAgent("n1", agent.ListenAddr())

	s := &Scenario{
		Name:    "var-merge",
		Timeout: Duration{30 * time.Second},
		Topology: Topology{
			Agents: map[string]string{"n1": agent.ListenAddr()},
			Nodes:  map[string]NodeSpec{"n1": {Host: "127.0.0.1", Agent: "n1"}},
		},
		Phases: []Phase{
			{
				Name: "produce",
				Actions: []Action{
					{Action: "produce_var", Node: "n1", SaveAs: "my_var"},
				},
			},
			{
				Name: "consume",
				Actions: []Action{
					{Action: "check_var", Node: "n1", Params: map[string]string{"expected": "produced-1", "actual": "{{ my_var }}"}},
				},
			},
		},
	}

	result := coord.RunScenario(ctx, s, registry)
	if result.Status != StatusPass {
		t.Fatalf("scenario failed: %s", result.Error)
	}
}

func TestCoordinatorAgent_FailureStopsNormalPhases(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}

	registry := NewRegistry()
	registry.RegisterFunc("pass_action", TierCore, func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		return nil, nil
	})
	registry.RegisterFunc("fail_action", TierCore, func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		return nil, fmt.Errorf("boom")
	})

	agent := NewAgent(AgentConfig{Port: 0, Token: "tok", Nodes: []string{"n1"}, Registry: registry})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go agent.Start(ctx)
	for i := 0; i < 50; i++ {
		if agent.ListenAddr() != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	coord := NewCoordinator(CoordinatorConfig{Port: 0, Token: "tok", Expected: map[string]string{"n1": agent.ListenAddr()}})
	coord.Start()
	defer coord.Stop()
	coord.RegisterAgent("n1", agent.ListenAddr())

	s := &Scenario{
		Name:    "fail-test",
		Timeout: Duration{30 * time.Second},
		Topology: Topology{
			Agents: map[string]string{"n1": agent.ListenAddr()},
			Nodes:  map[string]NodeSpec{"n1": {Host: "127.0.0.1", Agent: "n1"}},
		},
		Phases: []Phase{
			{Name: "p1", Actions: []Action{{Action: "fail_action", Node: "n1"}}},
			{Name: "p2", Actions: []Action{{Action: "pass_action", Node: "n1"}}}, // should be skipped
			{Name: "cleanup", Always: true, Actions: []Action{{Action: "pass_action", Node: "n1"}}},
		},
	}

	result := coord.RunScenario(ctx, s, registry)
	if result.Status != StatusFail {
		t.Fatal("expected FAIL")
	}
	// p1 (failed) + cleanup (always) = 2 phases, p2 skipped.
	if len(result.Phases) != 2 {
		t.Errorf("expected 2 phases (p1+cleanup), got %d", len(result.Phases))
	}
}

func TestCoordinatorAgent_RetryOnFailure(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}

	registry := NewRegistry()
	callCount := 0
	registry.RegisterFunc("flaky_action", TierCore, func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		callCount++
		if callCount < 3 {
			return nil, fmt.Errorf("flaky error %d", callCount)
		}
		return map[string]string{"value": "success"}, nil
	})

	agent := NewAgent(AgentConfig{Port: 0, Token: "tok", Nodes: []string{"n1"}, Registry: registry})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	go agent.Start(ctx)
	for i := 0; i < 50; i++ {
		if agent.ListenAddr() != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	coord := NewCoordinator(CoordinatorConfig{Port: 0, Token: "tok", Expected: map[string]string{"n1": agent.ListenAddr()}})
	coord.Start()
	defer coord.Stop()
	coord.RegisterAgent("n1", agent.ListenAddr())

	s := &Scenario{
		Name:    "retry-test",
		Timeout: Duration{30 * time.Second},
		Topology: Topology{
			Agents: map[string]string{"n1": agent.ListenAddr()},
			Nodes:  map[string]NodeSpec{"n1": {Host: "127.0.0.1", Agent: "n1"}},
		},
		Phases: []Phase{
			{Name: "p1", Actions: []Action{{Action: "flaky_action", Node: "n1", Retry: 3}}},
		},
	}

	result := coord.RunScenario(ctx, s, registry)
	if result.Status != StatusPass {
		t.Fatalf("expected PASS after retries, got %s: %s", result.Status, result.Error)
	}
}

func TestCoordinatorAgent_VarsInResult(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}

	registry := NewRegistry()
	registry.RegisterFunc("produce", TierCore, func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		return map[string]string{"value": "produced-value"}, nil
	})

	agent := NewAgent(AgentConfig{Port: 0, Token: "tok", Nodes: []string{"n1"}, Registry: registry})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go agent.Start(ctx)
	for i := 0; i < 50; i++ {
		if agent.ListenAddr() != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	coord := NewCoordinator(CoordinatorConfig{Port: 0, Token: "tok", Expected: map[string]string{"n1": agent.ListenAddr()}})
	coord.Start()
	defer coord.Stop()
	coord.RegisterAgent("n1", agent.ListenAddr())

	s := &Scenario{
		Name:    "vars-result",
		Timeout: Duration{30 * time.Second},
		Env:     map[string]string{"env_key": "env_val"},
		Topology: Topology{
			Agents: map[string]string{"n1": agent.ListenAddr()},
			Nodes:  map[string]NodeSpec{"n1": {Host: "127.0.0.1", Agent: "n1"}},
		},
		Phases: []Phase{
			{Name: "p1", Actions: []Action{{Action: "produce", Node: "n1", SaveAs: "out_var"}}},
		},
	}

	result := coord.RunScenario(ctx, s, registry)
	if result.Status != StatusPass {
		t.Fatalf("expected PASS, got %s: %s", result.Status, result.Error)
	}

	// Verify vars are in the result.
	if result.Vars == nil {
		t.Fatal("result.Vars is nil")
	}
	if result.Vars["out_var"] != "produced-value" {
		t.Errorf("result.Vars[out_var] = %q, want produced-value", result.Vars["out_var"])
	}
	if result.Vars["env_key"] != "env_val" {
		t.Errorf("result.Vars[env_key] = %q, want env_val", result.Vars["env_key"])
	}
}

func TestCoordinatorAgent_DryRun(t *testing.T) {
	coord := NewCoordinator(CoordinatorConfig{
		Port:     0,
		DryRun:   true,
		Expected: map[string]string{"n1": "h:9100"},
	})
	coord.Start()
	defer coord.Stop()
	coord.RegisterAgent("n1", "h:9100")

	s := &Scenario{
		Name: "dry-run-test",
		Topology: Topology{
			Agents: map[string]string{"n1": "h:9100"},
			Nodes:  map[string]NodeSpec{"n1": {Host: "h", Agent: "n1"}},
		},
		Phases: []Phase{
			{Name: "p1", Actions: []Action{{Action: "echo", Node: "n1"}}},
		},
	}

	result := coord.RunScenario(context.Background(), s, NewRegistry())
	// Dry run should always pass (no execution).
	if result.Status != StatusPass {
		t.Errorf("dry run status = %s", result.Status)
	}
}

func TestCoordinator_RegisterTokenValidation(t *testing.T) {
	// Coordinator with token should reject unauthenticated /register.
	c := NewCoordinator(CoordinatorConfig{
		Port:     0,
		Token:    "secret",
		Expected: map[string]string{"n1": "h:9100"},
	})
	if err := c.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer c.Stop()

	regReq := RegisterRequest{
		AgentID:  "a1",
		Hostname: "h",
		IP:       "127.0.0.1",
		Port:     9100,
		Nodes:    []string{"n1"},
	}
	body, _ := json.Marshal(regReq)

	// No token → 401.
	resp, err := http.Post("http://"+c.ListenAddr()+"/register", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /register: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no token: expected 401, got %d", resp.StatusCode)
	}

	// Wrong token → 401.
	req, _ := http.NewRequest("POST", "http://"+c.ListenAddr()+"/register", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(AuthTokenHeader, "wrong")
	resp2, _ := http.DefaultClient.Do(req)
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Errorf("wrong token: expected 401, got %d", resp2.StatusCode)
	}

	// Correct token → 200.
	req3, _ := http.NewRequest("POST", "http://"+c.ListenAddr()+"/register", bytes.NewReader(body))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set(AuthTokenHeader, "secret")
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatalf("register with correct token: %v", err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusOK {
		t.Errorf("correct token: expected 200, got %d", resp3.StatusCode)
	}
	var rr RegisterResponse
	json.NewDecoder(resp3.Body).Decode(&rr)
	if !rr.OK {
		t.Errorf("registration should succeed with correct token, error: %s", rr.Error)
	}
}

func TestCoordinator_RegisterNoToken(t *testing.T) {
	// Coordinator without token should accept any /register.
	c := NewCoordinator(CoordinatorConfig{
		Port:     0,
		Token:    "", // no token
		Expected: map[string]string{"n1": "h:9100"},
	})
	if err := c.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer c.Stop()

	regReq := RegisterRequest{
		AgentID:  "a1",
		Hostname: "h",
		IP:       "127.0.0.1",
		Port:     9100,
		Nodes:    []string{"n1"},
	}
	body, _ := json.Marshal(regReq)

	resp, err := http.Post("http://"+c.ListenAddr()+"/register", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /register: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected 200 without token requirement, got %d", resp.StatusCode)
	}
}

func TestAgent_PersistentReRegistration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}

	registry := NewRegistry()
	registry.RegisterFunc("noop", TierCore, func(ctx context.Context, actx *ActionContext, act Action) (map[string]string, error) {
		return nil, nil
	})

	// Start persistent agent.
	agent := NewAgent(AgentConfig{
		Port:       0,
		Token:      "tok",
		Persistent: true,
		Nodes:      []string{"n1"},
		Registry:   registry,
	})

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	go agent.Start(ctx)
	for i := 0; i < 50; i++ {
		if agent.ListenAddr() != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if agent.ListenAddr() == "" {
		t.Fatal("agent didn't start")
	}

	// Start first coordinator — agent should register.
	coord1 := NewCoordinator(CoordinatorConfig{
		Port:     0,
		Token:    "tok",
		Expected: map[string]string{"n1": agent.ListenAddr()},
	})
	// Update agent's coordinator URL to point at coord1.
	agent.CoordinatorURL = "http://" + coord1.ListenAddr()
	// Since agent is already running with persistent loop pointing to original URL,
	// we need a different approach: start coordinator first, then the agent connects.

	// Actually, let's restart: stop agent, start coord, then start agent pointing at it.
	cancel()
	time.Sleep(100 * time.Millisecond)

	// Start coordinator 1.
	coord1 = NewCoordinator(CoordinatorConfig{
		Port:     0,
		Token:    "tok",
		Expected: map[string]string{"n1": "will-be-set"},
	})
	if err := coord1.Start(); err != nil {
		t.Fatalf("start coord1: %v", err)
	}

	// Start persistent agent pointing at coord1.
	ctx2, cancel2 := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel2()

	agent2 := NewAgent(AgentConfig{
		Port:           0,
		CoordinatorURL: "http://" + coord1.ListenAddr(),
		Token:          "tok",
		Persistent:     true,
		Nodes:          []string{"n1"},
		Registry:       registry,
	})
	go agent2.Start(ctx2)
	for i := 0; i < 50; i++ {
		if agent2.ListenAddr() != "" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	// Wait for registration.
	if err := coord1.WaitForAgents(ctx2, 10*time.Second); err != nil {
		t.Fatalf("agent didn't register with coord1: %v", err)
	}
	if !coord1.IsAgentRegistered("n1") {
		t.Fatal("n1 not registered on coord1")
	}

	// Stop coord1, start coord2 on the SAME port.
	addr := coord1.ListenAddr()
	coord1.Stop()
	time.Sleep(200 * time.Millisecond)

	// Extract port from addr.
	var port int
	fmt.Sscanf(addr, "[::]:%d", &port)
	if port == 0 {
		fmt.Sscanf(addr, "0.0.0.0:%d", &port)
	}
	if port == 0 {
		fmt.Sscanf(addr, "127.0.0.1:%d", &port)
	}

	coord2 := NewCoordinator(CoordinatorConfig{
		Port:     port,
		Token:    "tok",
		Expected: map[string]string{"n1": agent2.ListenAddr()},
	})
	if err := coord2.Start(); err != nil {
		t.Fatalf("start coord2: %v", err)
	}
	defer coord2.Stop()

	// Agent should re-register with coord2 within ~10s.
	if err := coord2.WaitForAgents(ctx2, 12*time.Second); err != nil {
		t.Fatalf("agent didn't re-register with coord2: %v", err)
	}
	if !coord2.IsAgentRegistered("n1") {
		t.Fatal("n1 not registered on coord2 after re-registration")
	}
}

// startJoinedAgent starts an agent for an integration control and owns it:
// its Start's completion is captured, its readiness required (an agent
// that ends or is not listening in 3 s fails the test), and at the test's
// end it is cancelled and joined, bounded: an agent whose Start has not
// returned 5 s after its cancel stops the test process (a panic) before any
// sibling goes on beside it.
func startJoinedAgent(t *testing.T, registry *Registry) *Agent {
	t.Helper()
	agent := NewAgent(AgentConfig{Port: 0, Token: "tok", Nodes: []string{"n1"}, Registry: registry})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- agent.Start(ctx) }()
	join := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			panic(t.Name() + ": the agent's Start did not return 5 s after its cancel: not joined")
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	for agent.ListenAddr() == "" {
		select {
		case err := <-done:
			cancel()
			t.Fatalf("the agent ended before it was ready: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			join()
			t.Fatal("the agent was not listening 3 s after its start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(join)
	return agent
}

// runStopScenario runs phases through a real coordinator and a joined agent.
func runStopScenario(t *testing.T, registry *Registry, phases []Phase) *ScenarioResult {
	t.Helper()
	return runCoordScenario(t, registry, nil, phases)
}

// runCoordScenario is runStopScenario with the scenario's env.
func runCoordScenario(t *testing.T, registry *Registry, env map[string]string, phases []Phase) *ScenarioResult {
	t.Helper()
	agent := startJoinedAgent(t, registry)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	coord := NewCoordinator(CoordinatorConfig{Port: 0, Token: "tok", Expected: map[string]string{"n1": agent.ListenAddr()}})
	coord.Start()
	defer coord.Stop()
	coord.RegisterAgent("n1", agent.ListenAddr())
	s := &Scenario{
		Name:    "run-stop",
		Env:     env,
		Timeout: Duration{30 * time.Second},
		Topology: Topology{
			Agents: map[string]string{"n1": agent.ListenAddr()},
			Nodes:  map[string]NodeSpec{"n1": {Host: "127.0.0.1", Agent: "n1"}},
		},
		Phases: phases,
	}
	return coord.RunScenario(ctx, s, registry)
}

// markers counts each marker step's runs by name.
type markers struct{ n sync.Map }

func (m *markers) register(registry *Registry, names ...string) {
	for _, name := range names {
		c := new(atomic.Int32)
		m.n.Store(name, c)
		registry.RegisterFunc(name, TierCore, func(context.Context, *ActionContext, Action) (map[string]string, error) {
			c.Add(1)
			return nil, nil
		})
	}
}

func (m *markers) get(name string) int32 {
	c, _ := m.n.Load(name)
	return c.(*atomic.Int32).Load()
}

func stopHandler(calls *atomic.Int32) func(context.Context, *ActionContext, Action) (map[string]string, error) {
	return func(context.Context, *ActionContext, Action) (map[string]string, error) {
		calls.Add(1)
		return nil, fmt.Errorf("probe: %w", &RunStopError{Err: errors.New("not joined")})
	}
}

// A run stop behaves in coordinator/agent mode as in the engine: an
// action's RunStopError is never ignored (ignore_error) nor retried
// (retry), its phase stops, no later normal phase runs, the always phases
// do, and the run FAILs. Both paths: an action dispatched to an agent (with
// a retry, so dispatched alone) and a coordinator-local action.
func TestCoordinatorAgent_RunStopIsNeverIgnoredOrRetried(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	for name, stopAction := range map[string]string{"agent action": "stop_action", "coordinator-local action": "build_deploy"} {
		t.Run(name, func(t *testing.T) {
			var stops atomic.Int32
			registry := NewRegistry()
			registry.RegisterFunc(stopAction, TierCore, stopHandler(&stops))
			var m markers
			m.register(registry, "after_stop", "later_phase", "cleanup")
			r := runStopScenario(t, registry, []Phase{
				{Name: "p1", Actions: []Action{{Action: stopAction, Node: "n1", IgnoreError: true, Retry: 2}, {Action: "after_stop", Node: "n1"}}},
				{Name: "p2", Actions: []Action{{Action: "later_phase", Node: "n1"}}},
				{Name: "cleanup", Always: true, Actions: []Action{{Action: "cleanup", Node: "n1"}}},
			})
			if r.Status != StatusFail || !strings.Contains(r.Error, "run stop: not joined") {
				t.Errorf("status %s error %q: a run stop FAILs the run, whatever ignore_error", r.Status, r.Error)
			}
			if n := stops.Load(); n != 1 {
				t.Errorf("the stopping action ran %d time(s), want 1: a run stop is never retried", n)
			}
			if m.get("after_stop") != 0 || m.get("later_phase") != 0 || m.get("cleanup") != 1 {
				t.Errorf("after the stop: its phase's next step %d, the later phase %d, cleanup %d; want 0, 0, 1",
					m.get("after_stop"), m.get("later_phase"), m.get("cleanup"))
			}
		})
	}
}

// A run stop or a failure that first arises in an always phase FAILs the
// distributed run, as in the engine (an always phase's failure fails the
// run), while the rest of the always phases still run: the steps after it
// in its own phase and the later always phases. Local and agent paths.
func TestCoordinatorAgent_CleanupStopOrFailureFailsTheRun(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	cases := map[string]struct {
		action string
		stop   bool
		ignore bool
	}{
		"agent action, run stop under ignore_error":             {"stop_action", true, true},
		"coordinator-local action, run stop under ignore_error": {"build_deploy", true, true},
		"agent action, plain failure":                           {"fail_action", false, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			registry := NewRegistry()
			if c.stop {
				registry.RegisterFunc(c.action, TierCore, stopHandler(&calls))
			} else {
				registry.RegisterFunc(c.action, TierCore, func(context.Context, *ActionContext, Action) (map[string]string, error) {
					calls.Add(1)
					return nil, errors.New("cleanup boom")
				})
			}
			var m markers
			m.register(registry, "normal", "cleanup_after", "cleanup_later")
			r := runStopScenario(t, registry, []Phase{
				{Name: "work", Actions: []Action{{Action: "normal", Node: "n1"}}},
				{Name: "cleanup1", Always: true, Actions: []Action{{Action: c.action, Node: "n1", IgnoreError: c.ignore}, {Action: "cleanup_after", Node: "n1"}}},
				{Name: "cleanup2", Always: true, Actions: []Action{{Action: "cleanup_later", Node: "n1"}}},
			})
			want := "cleanup boom"
			if c.stop {
				want = "run stop: not joined"
			}
			if r.Status != StatusFail || !strings.Contains(r.Error, "cleanup1") || !strings.Contains(r.Error, want) {
				t.Errorf("status %s error %q: a cleanup %s FAILs the run, named", r.Status, r.Error, want)
			}
			if calls.Load() != 1 || m.get("normal") != 1 || m.get("cleanup_after") != 1 || m.get("cleanup_later") != 1 {
				t.Errorf("runs: the failing step %d, normal %d, the next cleanup step %d, the later cleanup phase %d; want 1 each",
					calls.Load(), m.get("normal"), m.get("cleanup_after"), m.get("cleanup_later"))
			}
		})
	}
}

// As the engine, coordinator mode disregards ignore_error in an always
// phase: an ignored cleanup failure cannot qualify a run (agent-dispatched
// and coordinator-local), and the phase goes on with its next step.
func TestCoordinatorAgent_CleanupIgnoreErrorDoesNotQualifyTheRun(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	for name, action := range map[string]string{"agent action": "fail_action", "coordinator-local action": "build_deploy"} {
		t.Run(name, func(t *testing.T) {
			registry := NewRegistry()
			registry.RegisterFunc(action, TierCore, func(context.Context, *ActionContext, Action) (map[string]string, error) {
				return nil, errors.New("cleanup boom")
			})
			var m markers
			m.register(registry, "normal", "cleanup_after")
			r := runStopScenario(t, registry, []Phase{
				{Name: "work", Actions: []Action{{Action: "normal", Node: "n1"}}},
				{Name: "cleanup", Always: true, Actions: []Action{{Action: action, Node: "n1", IgnoreError: true}, {Action: "cleanup_after", Node: "n1"}}},
			})
			if r.Status != StatusFail || !strings.Contains(r.Error, "cleanup boom") {
				t.Errorf("status %s error %q: an ignored cleanup failure still FAILs the run", r.Status, r.Error)
			}
			if m.get("normal") != 1 || m.get("cleanup_after") != 1 {
				t.Errorf("normal %d, the next cleanup step %d: want 1, 1", m.get("normal"), m.get("cleanup_after"))
			}
		})
	}
}

// A parallel always phase is settle-all on every agent: a failing step
// does not keep its agent's other steps of the phase from running, and the
// run FAILs.
func TestCoordinatorAgent_ParallelCleanupIsSettleAll(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	registry := NewRegistry()
	registry.RegisterFunc("fail_action", TierCore, func(context.Context, *ActionContext, Action) (map[string]string, error) {
		return nil, errors.New("cleanup boom")
	})
	var m markers
	m.register(registry, "normal", "cleanup_a", "cleanup_b")
	r := runStopScenario(t, registry, []Phase{
		{Name: "work", Actions: []Action{{Action: "normal", Node: "n1"}}},
		{Name: "cleanup", Always: true, Parallel: true, Actions: []Action{{Action: "fail_action", Node: "n1"}, {Action: "cleanup_a", Node: "n1"}, {Action: "cleanup_b", Node: "n1"}}},
	})
	if r.Status != StatusFail || !strings.Contains(r.Error, "cleanup boom") {
		t.Errorf("status %s error %q: a parallel cleanup failure FAILs the run", r.Status, r.Error)
	}
	if m.get("normal") != 1 || m.get("cleanup_a") != 1 || m.get("cleanup_b") != 1 {
		t.Errorf("normal %d, cleanup_a %d, cleanup_b %d: every step of the parallel cleanup runs once", m.get("normal"), m.get("cleanup_a"), m.get("cleanup_b"))
	}
}

// A parallel phase's requests carry the vars as they stood when the phase
// began: an output a sibling exported during the phase is never in a later
// request, and it is published only once the phase settles. The reader's
// request is built only after the collector has acknowledged taking the
// exporter's response in; a missed acknowledgement fails the control, it
// never releases the reader as if the boundary had been crossed.
func TestCoordinatorAgent_ParallelRequestsCarryThePhasesInputs(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	const wait = 10 * time.Second
	registry := NewRegistry()
	var exports, reads atomic.Int32
	registry.RegisterFunc("export", TierCore, func(context.Context, *ActionContext, Action) (map[string]string, error) {
		exports.Add(1)
		return map[string]string{"value": "during the phase"}, nil
	})
	seen := make(chan string, 2)
	registry.RegisterFunc("read", TierCore, func(_ context.Context, _ *ActionContext, act Action) (map[string]string, error) {
		reads.Add(1)
		seen <- act.Params["seen"]
		return nil, nil
	})
	var (
		mu                sync.Mutex
		order             []string
		publishedAtExport = "(exporter never taken in)"
		missed            bool
	)
	exporterIn := make(chan struct{})
	defer func(s func([]Action), m func([]Action, map[string]string)) {
		parallelSendSeam, parallelMergeSeam = s, m
	}(parallelSendSeam, parallelMergeSeam)
	parallelMergeSeam = func(acts []Action, published map[string]string) {
		mu.Lock()
		defer mu.Unlock()
		for _, a := range acts {
			order = append(order, a.Action)
		}
		if len(acts) == 1 && acts[0].Action == "export" {
			publishedAtExport = published["probe"]
			close(exporterIn)
		}
	}
	parallelSendSeam = func(acts []Action) {
		if len(acts) == 1 && acts[0].Action == "read" {
			select {
			case <-exporterIn:
			case <-time.After(wait):
				mu.Lock()
				missed = true
				mu.Unlock()
			}
		}
	}
	r := runCoordScenario(t, registry, map[string]string{"probe": "before the phase"}, []Phase{
		{Name: "work", Actions: []Action{{Action: "read", Node: "n1", Params: map[string]string{"seen": "{{ probe }}"}}}},
		{Name: "cleanup", Always: true, Parallel: true, Actions: []Action{
			{Action: "export", Node: "n1", SaveAs: "probe"},
			{Action: "read", Node: "n1", Params: map[string]string{"seen": "{{ probe }}"}},
		}},
	})
	if r.Status != StatusPass {
		t.Fatalf("status %s error %q", r.Status, r.Error)
	}
	mu.Lock()
	defer mu.Unlock()
	if missed {
		t.Fatalf("no acknowledgement within %s that the exporter's response was taken in before the reader's request: the boundary was not witnessed", wait)
	}
	if got := strings.Join(order, ","); got != "export,read" {
		t.Fatalf("responses taken in as %q: want export,read", got)
	}
	if publishedAtExport != "before the phase" {
		t.Fatalf("published probe = %q when the exporter's response was taken in: nothing is published before the phase settles", publishedAtExport)
	}
	if exports.Load() != 1 || reads.Load() != 2 {
		t.Fatalf("export ran %d, read %d: want 1, 2", exports.Load(), reads.Load())
	}
	for i, phase := range []string{"the normal phase's read", "the sibling's request"} {
		select {
		case got := <-seen:
			if got != "before the phase" {
				t.Fatalf("%s carried probe = %q: a request carries the phase's inputs, not an output of the phase", phase, got)
			}
		case <-time.After(wait):
			t.Fatalf("read %d of 2 (%s) reported nothing within %s", i+1, phase, wait)
		}
	}
	if r.Vars["probe"] != "during the phase" {
		t.Fatalf("final probe = %q: the export is published once the phase settles", r.Vars["probe"])
	}
}

// A parallel phase settles every output before publishing any: identical
// exports of a key are published, conflicting ones FAIL the phase naming
// the key and are never published, whichever response is taken in first.
// The second action's request is built only after the collector has
// acknowledged taking the first one's response in, so each twin pins its
// order; a missed acknowledgement fails the control.
func TestCoordinatorAgent_ParallelExportsSettle(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	const wait = 10 * time.Second
	for _, c := range []struct {
		name          string
		a, b          string
		first, second string // the collector takes first's response in before second's request is built
		passes        bool
	}{
		{"conflict, a answers first", "x", "y", "export_a", "export_b", false},
		{"conflict, b answers first", "x", "y", "export_b", "export_a", false},
		{"identical", "same", "same", "export_a", "export_b", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			registry := NewRegistry()
			var runs atomic.Int32
			for name, v := range map[string]string{"export_a": c.a, "export_b": c.b} {
				v := v
				registry.RegisterFunc(name, TierCore, func(context.Context, *ActionContext, Action) (map[string]string, error) {
					runs.Add(1)
					return map[string]string{"value": v}, nil
				})
			}
			var (
				mu        sync.Mutex
				order     []string
				published []string
				missed    bool
			)
			firstIn := make(chan struct{})
			defer func(s func([]Action), m func([]Action, map[string]string)) {
				parallelSendSeam, parallelMergeSeam = s, m
			}(parallelSendSeam, parallelMergeSeam)
			parallelMergeSeam = func(acts []Action, vars map[string]string) {
				mu.Lock()
				defer mu.Unlock()
				for _, a := range acts {
					order = append(order, a.Action)
				}
				published = append(published, vars["out"])
				if len(acts) == 1 && acts[0].Action == c.first {
					close(firstIn)
				}
			}
			parallelSendSeam = func(acts []Action) {
				if len(acts) == 1 && acts[0].Action == c.second {
					select {
					case <-firstIn:
					case <-time.After(wait):
						mu.Lock()
						missed = true
						mu.Unlock()
					}
				}
			}
			r := runCoordScenario(t, registry, map[string]string{"out": "input"}, []Phase{
				{Name: "cleanup", Always: true, Parallel: true, Actions: []Action{
					{Action: "export_a", Node: "n1", SaveAs: "out"},
					{Action: "export_b", Node: "n1", SaveAs: "out"},
				}},
			})
			mu.Lock()
			defer mu.Unlock()
			if missed {
				t.Fatalf("no acknowledgement within %s that %s's response was taken in before %s's request: the order was not pinned", wait, c.first, c.second)
			}
			if got, want := strings.Join(order, ","), c.first+","+c.second; got != want {
				t.Fatalf("responses taken in as %q: want %q", got, want)
			}
			if got := strings.Join(published, ","); got != "input,input" {
				t.Fatalf("published out at each response taken in: %q, want input,input: nothing is published before the phase settles", got)
			}
			if runs.Load() != 2 {
				t.Fatalf("the exports ran %d times: want 2", runs.Load())
			}
			if c.passes {
				if r.Status != StatusPass || r.Vars["out"] != c.a {
					t.Fatalf("status %s error %q out %q: identical exports are published once the phase settles", r.Status, r.Error, r.Vars["out"])
				}
				return
			}
			if r.Status != StatusFail || !strings.Contains(r.Error, `conflicting parallel output "out"`) {
				t.Fatalf("status %s error %q: conflicting exports FAIL, named, whatever is taken in first", r.Status, r.Error)
			}
			if r.Vars["out"] != "input" {
				t.Fatalf("out = %q after a conflicting phase: a conflicting output is never published, the input stays", r.Vars["out"])
			}
		})
	}
}
