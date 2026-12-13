package v3block

import (
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// A move issues the new holder's workspace lease (core/authority/
// workspace.go:504), and the master refuses the volume's delete "live until
// <deadline + skew>" (not_admitted, workspace.go:485-498) until it lapses,
// as after a stop. Soak 4f proposed delete.free on f010 and f012 within a
// minute of their moves, and on v29, v27, v09 and v22 (moved hours before)
// within a minute of a master restart, which re-arms every lease: nine
// refusals, each a V2 FAIL. A moved volume's delete now waits for the same
// lapse rule as a stopped one's: an observation, after the move and after
// the latest master restart, showing the lease expired, and the run's
// skew margin passed since it.
func TestMovedVolumeDeleteWaitsForTheLeaseLapse(t *testing.T) {
	deletable := func(g *Generator) bool { return has(g.ordinary(), "v3_op_delete", "g1", "") }
	// A moved volume is started at once or never (moveStart): the lease
	// wait is the never-started one's, so the run's seed draws never-start
	// for its first move.
	seed := neverStartSeed(t)
	moved := func() *Generator {
		g, _ := NewGenerator(GenConfig{Seed: seed, Ops: 10, Pool: pool(1), Blocks: 8})
		drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_move", "g1"))
		return g
	}
	g := moved()
	if deletable(g) {
		t.Fatal("a moved volume is offered for delete with its new lease never seen expired")
	}
	// Its lease is observed, as a stopped volume's is.
	g.m.drawn += leaseObserveEvery
	if due := g.m.Due(); len(due) != 1 || due[0].Action != "v3_op_observe" || due[0].Volume != "g1" || due[0].Forced != "lease" {
		t.Fatalf("a moved volume's lease is not observed: due %+v", due)
	}
	g.m.Observed(leaseRec("g1", "granted"))
	if deletable(g) {
		t.Fatal("a moved volume is offered for delete with its lease seen granted")
	}
	g.m.Observed(leaseRec("g1", "expired"))
	if !deletable(g) {
		t.Fatal("a moved volume with its lease seen expired (no skew configured) is not offered for delete")
	}

	// A master restart re-arms the moved volume's lease: a lapse seen before
	// it is stale.
	g.m.Observed(tr.HistoryRecord{Kind: tr.HistoryObserve, Client: "runner", Verb: "master_answering",
		Result: map[string]any{"process": "blockmaster", "witness": "v3ctl resolve"}})
	if deletable(g) {
		t.Fatal("after a master restart, a moved volume is offered for delete from the stale lapse")
	}

	// A lapse seen before the move belongs to the old lease.
	g, _ = NewGenerator(GenConfig{Seed: seed, Ops: 10, Pool: pool(1), Blocks: 8})
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"))
	g.m.Observed(leaseRec("g1", "expired"))
	drive(g, op("v3_op_move", "g1"))
	if deletable(g) {
		t.Fatal("a moved volume is offered for delete from a lapse seen before its move")
	}

	// A created volume never attached held no lease: free with no sighting,
	// after a master restart too.
	g, _ = NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(1), Blocks: 8})
	drive(g, op("v3_op_create", "g1"))
	g.m.Observed(tr.HistoryRecord{Kind: tr.HistoryObserve, Client: "runner", Verb: "master_answering",
		Result: map[string]any{"process": "blockmaster", "witness": "v3ctl resolve"}})
	if !deletable(g) {
		t.Fatal("a volume that never held a lease is not offered for delete")
	}
}
