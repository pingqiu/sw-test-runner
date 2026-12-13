package v3block

import (
	"fmt"
	"strconv"
	"testing"

	"github.com/pingqiu/sw-test-runner/declared"
)

// TM (checks.json start_after): the start after a clean move is due within
// 30 s of the move, or not before 65 s. The generator keeps no clock, so the
// start is decided at the move: an ok move either owes its volume's start
// at once (forced "move-start", first in the owed queue, so it is the very
// next proposal) or never starts it (no attach on the new host is proposed
// again; the volume is still deleted once its lease lapses).
func TestAMovedVolumeIsStartedAtOnceOrNever(t *testing.T) {
	soon, never, neverDeleted := 0, 0, 0
	for seed := uint64(1); seed <= 40; seed++ {
		ops, _ := run(t, GenConfig{Seed: seed, Ops: 400, Pool: pool(6), Blocks: 8})
		for i, o := range ops {
			if o.Action != "v3_op_move" || o.Negative != "" || answer(o) != "ok" {
				continue
			}
			v := o.Volume
			if i+1 < len(ops) && ops[i+1].Forced == "move-start" {
				// (a) start soon: the next proposal, before any drawn one and
				// before a lease observation, is the moved volume's attach on
				// its new host, under the moved row.
				n := ops[i+1]
				if n.Action != "v3_op_attach" || n.Volume != v || n.Params[declared.ExpectRowParam] != "attach.moved" {
					t.Fatalf("seed %d op %d: the move-start after the move of %s is %s %s %v", seed, n.No, v, n.Action, n.Volume, n.Params)
				}
				if h, _ := strconv.Atoi(n.Params["host"]); h != moveTarget(ops[:i+1], v) {
					t.Fatalf("seed %d op %d: the move-start of %s is on host %d, the move went to host %d", seed, n.No, v, h, moveTarget(ops[:i+1], v))
				}
				soon++
				continue
			}
			// (b) never start: no attach of v is generated after its move,
			// and its delete still can be.
			never++
			next := "end of run"
			if i+1 < len(ops) {
				next = fmt.Sprintf("op %d %s %s forced=%q", ops[i+1].No, ops[i+1].Action, ops[i+1].Volume, ops[i+1].Forced)
			}
			for _, a := range ops[i+1:] {
				if a.Action == "v3_op_attach" && a.Volume == v {
					t.Fatalf("seed %d: %s moved at op %d without its forced start (next: %s), then attached at op %d (forced=%q): a start after a move is either at once or never",
						seed, v, o.No, next, a.No, a.Forced)
				}
				if a.Action == "v3_op_delete" && a.Volume == v && a.Negative == "" {
					neverDeleted++
					break
				}
			}
		}
	}
	// (c) both outcomes occur across the seeds.
	t.Logf("moves started at once %d, never started %d (deleted %d)", soon, never, neverDeleted)
	if soon == 0 || never == 0 {
		t.Fatalf("moves started at once %d, never started %d: both outcomes must occur across 40 seeds", soon, never)
	}
	if neverDeleted == 0 {
		t.Fatal("no never-started moved volume was ever deleted: its delete must stay possible")
	}
}

// moveTarget is the host v's last move in ops took it to: the host of its
// latest ok attach, flipped (every volume starts on the placement host).
func moveTarget(ops []GenOp, v string) int {
	h := placementHost
	for _, o := range ops {
		if o.Volume != v || o.Negative != "" || answer(o) != "ok" {
			continue
		}
		switch o.Action {
		case "v3_op_attach":
			h, _ = strconv.Atoi(o.Params["host"])
		case "v3_op_move":
			h = 1 - h
		}
	}
	return h
}

// A never-started moved volume (by hand, on the model): no attach on its
// new host is offered, the moved row's situation no longer holds, and its
// delete is offered once its lease is seen expired.
func TestANeverStartedMovedVolumeIsDeletedNotAttached(t *testing.T) {
	for seed := uint64(1); seed <= 40; seed++ {
		g, err := NewGenerator(GenConfig{Seed: seed, Ops: 10, Pool: pool(4), Blocks: 8})
		if err != nil {
			t.Fatal(err)
		}
		drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_move", "g1"))
		due := g.m.Due()
		if len(due) > 0 && due[0].Forced == "move-start" {
			if due[0].Action != "v3_op_attach" || due[0].Volume != "g1" || due[0].Params["host"] != "1" || due[0].Params[declared.ExpectRowParam] != "attach.moved" {
				t.Fatalf("seed %d: move-start %v", seed, due[0])
			}
			continue
		}
		if has(g.ordinary(), "v3_op_attach", "g1", "") {
			t.Fatalf("seed %d: a moved volume with no forced start is offered an attach (due %v)", seed, due)
		}
		if rowSituation["attach.moved"](g.m, g.vols["g1"], op("v3_op_attach", "g1", "host", "1")) {
			t.Fatalf("seed %d: attach.moved still holds for a never-started moved volume", seed)
		}
		g.m.Observed(leaseRec("g1", "expired"))
		if !has(g.ordinary(), "v3_op_delete", "g1", "") {
			t.Fatalf("seed %d: a never-started moved volume with its lease seen expired is not deleted", seed)
		}
		return
	}
	t.Fatal("no seed in 1..40 drew never-start for the first move")
}

// neverStartSeed is the first seed whose first ok move draws never-start.
func neverStartSeed(t *testing.T) uint64 {
	t.Helper()
	for seed := uint64(1); seed <= 100; seed++ {
		if newMoveRng(seed).IntN(moveNeverOneIn) == 0 {
			return seed
		}
	}
	t.Fatal("no seed in 1..100 draws never-start for its first move")
	return 0
}
