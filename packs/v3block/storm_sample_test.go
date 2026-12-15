package v3block

import (
	"os"
	"os/exec"
	"testing"
)

// The sampler reads every holder of the set that has a recorded pid, at its
// current host's status address; a volume never started is not sampled.
func TestStormSampleHoldersAreTheStartedOnes(t *testing.T) {
	s := &vsSet{}
	for i, pid := range []string{"101", "", "103"} {
		name := []string{"v001", "v002", "v003"}[i]
		v := vsVolume{Name: name, PID: pid, PIDStart: "7" + pid, Hosts: vsSpecHosts(20000, i+1, name)}
		if i == 2 {
			v.Cur = 1 // moved: its second host serves
		}
		s.Volumes = append(s.Volumes, v)
	}
	got := stormSampleHolders(s)
	if len(got) != 2 || got[0].Volume != "v001" || got[0].PID != "101" || got[0].Start != "7101" || got[1].Volume != "v003" || got[1].Status != s.Volumes[2].Hosts[1].Status {
		t.Fatalf("holders %+v", got)
	}
}

// The sampler script's own tests (stormscripts/tests) pass.
func TestStormSampleScript(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python: stormscripts/tests not run")
		}
	}
	cmd := exec.Command(py, "-m", "unittest", "discover", "-s", "stormscripts/tests")
	cmd.Env = os.Environ()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("stormscripts/tests: %v\n%s", err, out)
	}
}
