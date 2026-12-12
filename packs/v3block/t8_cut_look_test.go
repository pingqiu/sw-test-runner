package v3block

import (
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// NH V3 needs an answer from another host inside the cut for each volume
// whose holder is cut off; with none it is coverage and NH fails the run.
// The written T8 scenario asks through the cut look, inside the cut: after
// the proven cut, before the uncut, of the cut host.
func TestT8ScenarioLooksInsideTheCut(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/t8-netcut.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cut, looks, uncut := -1, []int{}, -1
	i := 0
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			switch a.Action {
			case "v3_op_fault_apply_net":
				cut = i
			case "v3_op_fault_restore_net":
				uncut = i
			case "v3_op_cut_look":
				if a.Params["cut_host"] != "host0" {
					t.Errorf("the cut look asks of cut_host %q, want host0", a.Params["cut_host"])
				}
				looks = append(looks, i)
			}
			i++
		}
	}
	if cut < 0 || uncut < 0 {
		t.Fatalf("no cut (%d) or no uncut (%d) in the scenario", cut, uncut)
	}
	inside := 0
	for _, l := range looks {
		if l > cut && l < uncut {
			inside++
		}
	}
	if inside == 0 {
		t.Fatalf("no v3_op_cut_look between the cut (step %d) and the uncut (step %d): NH V3 would be coverage", cut, uncut)
	}
}
