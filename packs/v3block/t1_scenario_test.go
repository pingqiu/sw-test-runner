package v3block

import (
	tr "github.com/pingqiu/sw-test-runner"
	"testing"
)

func TestT1ScenarioCollectsEveryOutcome(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/t1-participant.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !s.Topology.Nodes["participant"].IsLocal || len(s.Phases) != 2 {
		t.Fatalf("wrong participant/phases: %+v", s)
	}
	run, collect := s.Phases[0], s.Phases[1]
	if len(run.Actions) != 1 || run.Actions[0].Action != "exec" {
		t.Fatal("benchmark action absent")
	}
	if !collect.Always || len(collect.Actions) != 1 || collect.Actions[0].Action != "collect_path" {
		t.Fatal("evidence must collect after failure too")
	}
}
