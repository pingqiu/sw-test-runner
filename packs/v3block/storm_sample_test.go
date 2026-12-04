package v3block

import "testing"

// The sampler reads every holder of the set that has a recorded pid, at its
// current host's status address; a volume never started is not sampled.
func TestStormSampleHoldersAreTheStartedOnes(t *testing.T) {
	s := &vsSet{}
	for i, pid := range []string{"101", "", "103"} {
		name := []string{"v001", "v002", "v003"}[i]
		v := vsVolume{Name: name, PID: pid, Hosts: vsSpecHosts(20000, i+1, name)}
		if i == 2 {
			v.Cur = 1 // moved: its second host serves
		}
		s.Volumes = append(s.Volumes, v)
	}
	got := stormSampleHolders(s)
	if len(got) != 2 || got[0].Volume != "v001" || got[0].PID != "101" || got[1].Volume != "v003" || got[1].Status != s.Volumes[2].Hosts[1].Status {
		t.Fatalf("holders %+v", got)
	}
}
