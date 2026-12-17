package v3block

import (
	"testing"
	"time"
)

func TestReviewRGQuotaRespectsRecentRate(t *testing.T) {
	var at time.Duration
	g := settleGen(t, &at)
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"))
	for h := 1; h < 14; h++ {
		at = time.Duration(h)*time.Hour + time.Minute
		count := 100
		if h >= 12 {
			count = 10
		}
		for i := 0; i < count; i++ {
			drive(g, op("v3_op_write", "g1", "lbas", "1", "round", "r"))
		}
	}
	at = 14 * time.Hour
	g.m.phase()
	var sum float64
	for _, quota := range g.m.late.quota {
		sum += quota
	}
	if sum > 8 {
		t.Fatalf("assigned %.0f/h on a recent rate of 10/h, budget 8/h; %v", sum, g.m.Notes())
	}
}

func TestReviewRGLateDrawStaysOnKept(t *testing.T) {
	at := 15 * time.Hour
	g := settleGen(t, &at)
	g.m.late.settled = true
	g.m.late.kept = []string{"g1"}
	g.m.late.quota = map[string]float64{"g1": 20}
	cs := g.m.lateFocus([]GenOp{op("v3_op_write", "g2", "lbas", "1", "round", "r")})
	if len(cs) != 0 {
		t.Fatalf("late draw admits non-kept %s %s", cs[0].Action, cs[0].Volume)
	}
}

func TestReviewRGTailRechecksAgeAfterLeaseObservation(t *testing.T) {
	at := 14*time.Hour + time.Minute
	g := settleGen(t, &at)
	v := g.m.vols["g1"]
	v.state = stStopped
	g.m.late.born = map[string]time.Duration{"g1": at - rgShortLife + time.Second}
	g.m.tail.stage = 1
	o, ok := g.m.Tail()
	if !ok || o.Action != "v3_op_observe" || o.Volume != "g1" {
		t.Fatalf("expected observation for young stopped g1, got %+v, %v", o, ok)
	}
	at += 2 * time.Second
	v.leaseLapsed = true
	if o, ok := g.m.Tail(); ok && o.Action == "v3_op_delete" && o.Volume == "g1" {
		t.Fatal("deleted g1 after it aged out while waiting for lease observation")
	}
}
