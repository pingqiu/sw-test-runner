package v3block

import (
	"testing"
	"time"
)

// The m2 observation takes its HEAD read stable (declared stable_read): the holder's counters read before
// HEAD (holder_pre), HEAD, and the counters read again right after it (holder_check), re-run up to 3 times
// until the two counter reads agree on process_id, head_writes and unknown_outcome; the observation's
// runner deadline counts every attempt (the cut's step bound reads it).
func TestObserveTakesAStableHeadRead(t *testing.T) {
	var a = -1
	for i := range blockActions.File.Actions {
		if blockActions.File.Actions[i].Action == "v3_op_observe" {
			a = i
		}
	}
	if a < 0 {
		t.Fatal("no v3_op_observe")
	}
	act := &blockActions.File.Actions[a]
	s := act.StableRead
	if s == nil || s.Before != "holder_pre" || len(s.Read) != 1 || s.Read[0] != "head" || s.After != "holder_check" ||
		s.BeforeField != "holder_pre" || s.AfterField != "holder_check" || s.MaxAttempts != 3 || s.Into != "head_read" {
		t.Fatalf("stable_read %+v", s)
	}
	want := map[string]bool{"process_id": true, "head_writes": true, "unknown_outcome": true}
	if len(s.Compare) != len(want) {
		t.Fatalf("compare %v", s.Compare)
	}
	for _, c := range s.Compare {
		if !want[c] {
			t.Fatalf("compare %v", s.Compare)
		}
	}
	params := map[string]string{"volume": "v1"}
	var sum, bracket time.Duration
	for _, st := range act.Steps {
		d := st.Deadline(params)
		sum += d
		if st.Name == "holder_pre" || st.Name == "head" || st.Name == "holder_check" {
			bracket += d
		}
	}
	got, err := runnerDeadline("v3_op_observe", params)
	if err != nil || got != sum+2*bracket {
		t.Fatalf("runner deadline %v %v, want %v (every step once, the stable bracket twice more)", got, err, sum+2*bracket)
	}
}
