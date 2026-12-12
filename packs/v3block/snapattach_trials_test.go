package v3block

import (
	"reflect"
	"testing"
)

func TestSnapattachTrialCounts(t *testing.T) {
	for raw, want := range map[string][]int{
		"":               {10, 10, 10, 10, 10, 10},
		"5":              {5, 5, 5, 5, 5, 5},
		"7,4,4,7,4,4":    {7, 4, 4, 7, 4, 4},
		" 7, 4,4,7 ,4,4": {7, 4, 4, 7, 4, 4},
	} {
		got, err := trialCounts(raw, 6)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("trials %q over 6 windows: %v %v, want %v", raw, got, err, want)
		}
	}
	for _, raw := range []string{"7,4,4", "7,4,4,7,4,4,4", "7,,4,7,4,4", "7,x,4,7,4,4", "0", "51", "7,0,4,7,4,4", "7,51,4,7,4,4", "-1"} {
		if got, err := trialCounts(raw, 6); err == nil {
			t.Errorf("trials %q over 6 windows: %v, want an error", raw, got)
		}
	}
}

func TestSnapattachSparesForUnevenCounts(t *testing.T) {
	// 30 (d) + samples: 7 has trials 5 and 7 sampled (i%5==4, the last), 4 has its last
	if got := sparesFor([]int{7, 4, 4, 7, 4, 4}); got != 30+2+1+1+2+1+1 {
		t.Errorf("7,4,4,7,4,4: %d, want 38", got)
	}
	if got := sparesFor([]int{10, 10, 10, 10, 10}); got != sparesNeeded(10, 5) {
		t.Errorf("an even list: %d, want the scalar's %d", got, sparesNeeded(10, 5))
	}
}

func TestSnapattachTrialPlanPerWindow(t *testing.T) {
	plan := trialPlan([]int{1, 4, 6}, []int{3, 1, 6})
	var got []sdPlanned
	got = append(got, plan...)
	want := []sdPlanned{
		{1, false}, {1, false}, {1, true},
		{4, true},
		{6, false}, {6, false}, {6, false}, {6, false}, {6, true}, {6, true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("plan %v\nwant %v", got, want)
	}
	n := 0
	for _, p := range plan {
		if p.Sampled {
			n++
		}
	}
	if spares := sparesFor([]int{3, 1, 6}); spares != len(plan)+n {
		t.Errorf("spares %d, want the plan's %d trials + %d samples", spares, len(plan), n)
	}
}
