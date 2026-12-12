package v3block

import (
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The upgrade run is judged only after its teardown certified the cleanup
// with this run's token, and its block judge is followed by the mismatch
// control on the same history; each judge exits 3 without the proof.
func TestReleaseB4UpgradeJudgesOnlyACertifiedTeardownAndRunsItsControl(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/release-b4-upgrade.yaml")
	if err != nil {
		t.Fatal(err)
	}
	idx := map[string]int{}
	for i, ph := range s.Phases {
		idx[ph.Name] = i
	}
	judge, ok := idx["judge-blocks"]
	if !ok {
		t.Fatal("no judge-blocks phase")
	}
	if teardown, ok := idx["teardown"]; !ok || teardown > judge {
		t.Fatalf("the teardown (phase %d, present %v) must come before the judge (phase %d)", teardown, ok, judge)
	}
	ph := s.Phases[judge]
	if !ph.Always || len(ph.Actions) != 4 {
		t.Fatalf("judge-blocks: always=%v with %d actions, want an always phase of 4", ph.Always, len(ph.Actions))
	}
	proof := ph.Actions[0]
	if proof.Params["env.TOK"] != "{{ owner }}" || !strings.Contains(proof.Params["cmd"], `"$WORK/teardown.certified"`) ||
		!strings.Contains(proof.Params["cmd"], "exit 3") || !strings.HasSuffix(proof.Params["env.OUT"], "/teardown.json") {
		t.Fatalf("the first judge step must prove the teardown with this run's token: %v", proof.Params)
	}
	wants := []string{"history_check.py", "release_b4.py\" upgrade ", "release_b4.py\" upgrade-control "}
	for i, want := range wants {
		a := ph.Actions[i+1]
		cmd := a.Params["cmd"]
		if a.Params["env.PROOF"] != proof.Params["env.OUT"] || !strings.HasPrefix(cmd, `test -e "$PROOF" || {`) || !strings.Contains(cmd, "exit 3") {
			t.Errorf("judge step %d is not gated on the teardown proof: %v", i+1, a.Params)
		}
		if !strings.Contains(cmd, want) {
			t.Errorf("judge step %d runs %q, want %q", i+1, cmd, want)
		}
	}
}
