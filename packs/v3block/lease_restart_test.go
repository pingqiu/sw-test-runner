package v3block

import (
	"slices"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// A master restart re-arms a stopped volume's workspace lease (the product
// refuses its delete "live until <expiry>: workspace forced move lease
// expiry plus clock-skew margin has not elapsed", not_admitted, before
// persistence), so a lapse the generator saw before the restart is stale:
// on the master's first answer after a restart (the runner's
// master_answering record) it forgets every volume's lapse, and a delete
// after a stop waits again for an observation that shows the lease expired.
// A 24 h soak met it: the generator proposed delete.free on v23 from a lapse
// seen before a master kill and restart, and the product refused it (the
// safe answer) three times, each a V2 FAIL (outside its row). Red control:
// without the restart record the stale lapse still allows the delete.
func TestMasterRestartForgetsTheLeaseLapse(t *testing.T) {
	tail := func(restart bool) []string {
		g, _ := NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(1), Blocks: 8})
		drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_stop", "g1"))
		g.m.Observed(leaseRec("g1", "expired"))
		if restart {
			g.m.Observed(tr.HistoryRecord{Kind: tr.HistoryObserve, Client: "runner", Verb: "master_answering",
				Result: map[string]any{"process": "blockmaster", "witness": "v3ctl resolve"}})
		}
		var got []string
		for {
			o, ok := g.Tail()
			if !ok {
				break
			}
			got = append(got, o.Action+" "+o.Volume)
			g.Learn(o, answer(o))
			if o.Action == "v3_op_observe" {
				g.m.Observed(leaseRec(o.Volume, "granted"))
			}
		}
		return got
	}
	if got := tail(false); len(got) == 0 || got[0] != "v3_op_delete g1" {
		t.Fatalf("red control: with the lapse seen and no restart, the tail is %q, want the delete first", got)
	}
	got := tail(true)
	if slices.Contains(got, "v3_op_delete g1") {
		t.Fatalf("after a master restart, a delete from the stale lapse: %q", got)
	}
	if len(got) == 0 || got[0] != "v3_op_observe g1" {
		t.Fatalf("after a master restart the tail is %q, want the lease observed first", got)
	}
}
