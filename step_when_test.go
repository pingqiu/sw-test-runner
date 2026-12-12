package testrunner

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func registerReceiptTestAgent(t *testing.T, coord *Coordinator, addr string, capabilities []string) {
	t.Helper()
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(RegisterRequest{
		AgentID: "agent", Nodes: []string{"agent"}, IP: host, Port: port, Capabilities: capabilities,
	})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	coord.handleRegister(w, httptest.NewRequest(http.MethodPost, "/register", bytes.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("register: %d %s", w.Code, w.Body.String())
	}
}

func TestCoordinatorRefusesReceiptGatedScenarioOnLegacyAgent(t *testing.T) {
	var dispatched atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatched.Add(1)
		// The old agent would execute any action it receives, even one with When.
		writeJSON(w, http.StatusOK, PhaseResponse{Results: []ActionResult{{Status: StatusPass}}})
	}))
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	coord := NewCoordinator(CoordinatorConfig{Expected: map[string]string{"agent": addr}})
	registerReceiptTestAgent(t, coord, addr, nil)
	s := &Scenario{
		Name: "receipt", Env: map[string]string{"__run_claim": "claimed"},
		Topology: Topology{Nodes: map[string]NodeSpec{"node": {Agent: "agent"}}},
		Phases: []Phase{
			{Name: "startup", Actions: []Action{{Action: "startup", Node: "node"}}},
			{Name: "teardown", Always: true, Actions: []Action{{
				Action: "cleanup", Node: "node", When: &StepWhen{Var: "__run_claim", Equals: "claimed"},
			}}},
		},
	}
	got := coord.RunScenario(t.Context(), s, NewRegistry())
	if got.Status != StatusFail || !strings.Contains(got.Error, "receipt-gate-v1") || dispatched.Load() != 0 {
		t.Fatalf("want named refusal before any dispatch; sent=%d status=%s error=%s", dispatched.Load(), got.Status, got.Error)
	}
	for _, phase := range got.Phases {
		if len(phase.Actions) != 1 || phase.Actions[0].Status != StatusFail ||
			!strings.Contains(phase.Actions[0].Error, runReceiptGateCapability) {
			t.Fatalf("want a named step failure: %+v", phase)
		}
	}
}

func TestRunReceiptConsumerCannotUseStartupValue(t *testing.T) {
	const key = "__run_claim"
	registry := NewRegistry()
	registry.RegisterFunc("claim", TierCore, func(context.Context, *ActionContext, Action) (map[string]string, error) {
		return map[string]string{"value": "claimed"}, nil
	})
	registry.RegisterFunc("cleanup", TierCore, func(context.Context, *ActionContext, Action) (map[string]string, error) {
		return nil, nil
	})
	agent := NewAgent(AgentConfig{Registry: registry})
	server := httptest.NewServer(http.HandlerFunc(agent.handlePhase))
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	for _, tc := range []struct {
		name     string
		producer bool
		expected string
		want     ResultStatus
	}{
		{"consumer-only", false, "claimed", StatusSkip},
		{"missing-receipt-is-not-an-empty-receipt", false, "", StatusSkip},
		{"successful-claim-in-earlier-phase", true, "claimed", StatusPass},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Scenario{
				Name: "receipt",
				Env:  map[string]string{key: "claimed"},
				Topology: Topology{
					Agents: map[string]string{"agent": addr},
					Nodes:  map[string]NodeSpec{"node": {Host: "127.0.0.1", Agent: "agent"}},
				},
			}
			if tc.producer {
				s.Phases = append(s.Phases, Phase{Name: "claim", Actions: []Action{{Action: "claim", Node: "node", SaveAs: key}}})
			}
			s.Phases = append(s.Phases, Phase{Name: "cleanup", Always: true, Actions: []Action{{
				Action: "cleanup", Node: "node", When: &StepWhen{Var: key, Equals: tc.expected},
			}}})
			local := NewEngine(registry, nil).Run(t.Context(), s, &ActionContext{
				Vars: map[string]string{key: "claimed"}, Log: func(string, ...interface{}) {},
			})
			coord := NewCoordinator(CoordinatorConfig{Expected: map[string]string{"agent": addr}})
			registerReceiptTestAgent(t, coord, addr, agent.buildRegisterRequest().Capabilities)
			dispatched := coord.RunScenario(t.Context(), s, registry)
			for kind, got := range map[string]*ScenarioResult{"local": local, "dispatched": dispatched} {
				if got.Status != StatusPass || got.Phases[len(got.Phases)-1].Actions[0].Status != tc.want {
					t.Errorf("%s: want cleanup %s: %+v", kind, tc.want, got)
				}
			}
			if !tc.producer {
				phase := agent.executePhase(t.Context(), &PhaseRequest{
					Actions: s.Phases[0].Actions, GlobalVars: map[string]string{key: "claimed"},
				})
				if len(phase.Results) != 1 || phase.Results[0].Status != StatusSkip {
					t.Errorf("agent ordinary inputs supplied a receipt: %+v", phase)
				}
			}
		})
	}
}

const whenScenario = `name: when
env:
  path: in_place
topology:
  nodes:
    host:
      is_local: true
phases:
  - name: p
    actions:
      - {action: a, node: host, when: {var: path, equals: in_place}}
      - {action: b, node: host, when: {var: path, equals: seal_return}}
      - {action: c, node: host}
`

// A step's when runs it only while a run var holds a value (a variant chosen
// by a run var), and a step it skips is recorded as skipped. Red controls:
// the other variant's step does not run; a when naming a var env does not
// declare does not load.
func TestStepWhenRunsOneVariantAndRecordsTheSkip(t *testing.T) {
	s, err := Parse([]byte(whenScenario))
	if err != nil {
		t.Fatal(err)
	}
	var ran []string
	r := NewRegistry()
	for _, n := range []string{"a", "b", "c"} {
		r.RegisterFunc(n, TierCore, func(_ context.Context, _ *ActionContext, a Action) (map[string]string, error) {
			ran = append(ran, a.Action)
			return map[string]string{"value": "ok"}, nil
		})
	}
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &ActionContext{Scenario: s, Vars: map[string]string{}, History: h, Log: func(string, ...interface{}) {}}
	res := NewEngine(r, nil).Run(context.Background(), s, actx)
	h.Close()
	if res.Status != StatusPass || strings.Join(ran, " ") != "a c" {
		t.Fatalf("status %s ran %v (%s)", res.Status, ran, res.Error)
	}
	recs := readRecords(t, p)
	skipped := 0
	for _, r := range recs {
		if r.Verb == "step_skipped" && r.Result["action"] == "b" && r.Result["when_var"] == "path" && r.Result["value"] == "in_place" {
			skipped++
		}
	}
	if skipped != 1 {
		t.Fatalf("skip records %d: %+v", skipped, recs)
	}
	if _, err := Parse([]byte(strings.Replace(whenScenario, "{var: path, equals: seal_return}", "{var: nope, equals: seal_return}", 1))); err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("an undeclared var loaded: %v", err)
	}
}

const whenInScenario = `name: when-in
env:
  cell: clean
topology:
  nodes:
    host:
      is_local: true
phases:
  - name: p
    actions:
      - {action: a, node: host, when: {var: cell, in: [clean, unclean]}}
      - {action: b, node: host, when: {var: cell, in: [rolling, finalize]}}
      - {action: c, node: host, when: {var: cell, equals: clean}}
`

// A when may list the values it holds for (in): the step runs while the run
// var is any of them, and is skipped (and recorded so) otherwise. Red
// controls: a step whose list does not hold the value does not run; a when
// that gives both equals and in, or an empty in, does not load.
func TestStepWhenInRunsForAnyListedValue(t *testing.T) {
	s, err := Parse([]byte(whenInScenario))
	if err != nil {
		t.Fatal(err)
	}
	var ran []string
	r := NewRegistry()
	for _, n := range []string{"a", "b", "c"} {
		r.RegisterFunc(n, TierCore, func(_ context.Context, _ *ActionContext, a Action) (map[string]string, error) {
			ran = append(ran, a.Action)
			return map[string]string{"value": "ok"}, nil
		})
	}
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &ActionContext{Scenario: s, Vars: map[string]string{}, History: h, Log: func(string, ...interface{}) {}}
	res := NewEngine(r, nil).Run(context.Background(), s, actx)
	h.Close()
	if res.Status != StatusPass || strings.Join(ran, " ") != "a c" {
		t.Fatalf("status %s ran %v (%s)", res.Status, ran, res.Error)
	}
	skipped := 0
	for _, r := range readRecords(t, p) {
		if r.Verb == "step_skipped" && r.Result["action"] == "b" && r.Result["when_var"] == "cell" && r.Result["value"] == "clean" {
			if in, ok := r.Result["when_in"].([]any); !ok || len(in) != 2 || in[0] != "rolling" {
				t.Fatalf("skip record when_in %v", r.Result["when_in"])
			}
			skipped++
		}
	}
	if skipped != 1 {
		t.Fatalf("skip records %d", skipped)
	}
	for _, bad := range []string{"{var: cell, equals: clean, in: [clean]}", "{var: cell, in: []}"} {
		if _, err := Parse([]byte(strings.Replace(whenInScenario, "{var: cell, in: [clean, unclean]}", bad, 1))); err == nil {
			t.Fatalf("when %s loaded", bad)
		}
	}
}
