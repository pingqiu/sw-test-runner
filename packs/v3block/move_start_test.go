package v3block

import (
	"strconv"
	"testing"

	"github.com/pingqiu/sw-test-runner/declared"
)

// TM (checks.json start_after): the start after a clean move is due within
// 30 s of the move, or not before 65 s. The generator keeps no clock, so in
// generated runs (the default config and the soak's) every ok move is
// followed at once by its volume's start: the attach on its new host,
// forced "move-start", under the attach.moved row, before any drawn
// operation and any lease observation. A move never started, and a start
// past 65 s, are a targeted scenario's (scenarios/v3block/tm-start-after-move.yaml).
func TestAMovedVolumeIsAlwaysStartedAtOnce(t *testing.T) {
	c := soakGenRunConfig(t)
	configs := []struct {
		name string
		conf func(seed uint64) GenConfig
	}{
		{"default", func(seed uint64) GenConfig { return GenConfig{Seed: seed, Ops: 400, Pool: pool(6), Blocks: 8} }},
		{"soak", func(seed uint64) GenConfig {
			return GenConfig{Seed: seed, Ops: 1500, Pool: c.Pool, Blocks: 16, Negative: c.Negative, Weights: c.Weights, Spares: spareNames(soakSpares(t))}
		}},
	}
	for _, cf := range configs {
		moves, back := 0, 0
		for seed := uint64(1); seed <= 40; seed++ {
			ops, _ := run(t, cf.conf(seed))
			for i, o := range ops {
				if o.Action != "v3_op_move" || o.Negative != "" || answer(o) != "ok" {
					continue
				}
				v := o.Volume
				if heldBefore(ops[:i+1], v, moveTarget(ops[:i+1], v)) {
					// Moved back to a host that served it once: an attach
					// there is against the operator rule (VL:190-192), so
					// it is never started (no start, nothing for TM).
					back++
					continue
				}
				moves++
				if i+1 >= len(ops) {
					t.Fatalf("%s seed %d: the run ends at the move of %s (op %d) without its start", cf.name, seed, v, o.No)
				}
				n := ops[i+1]
				if n.Forced != "move-start" || n.Action != "v3_op_attach" || n.Volume != v || n.Params[declared.ExpectRowParam] != "attach.moved" {
					t.Fatalf("%s seed %d: the move of %s (op %d) is followed by op %d %s %s forced=%q %v, not its forced move-start",
						cf.name, seed, v, o.No, n.No, n.Action, n.Volume, n.Forced, n.Params)
				}
				if h, _ := strconv.Atoi(n.Params["host"]); h != moveTarget(ops[:i+1], v) {
					t.Fatalf("%s seed %d op %d: the move-start of %s is on host %d, the move went to host %d", cf.name, seed, n.No, v, h, moveTarget(ops[:i+1], v))
				}
			}
		}
		t.Logf("%s: %d ok moves over 40 seeds, each started at once (%d more back to a host that served the volume)", cf.name, moves, back)
		if moves == 0 {
			t.Fatalf("%s: no ok move over 40 seeds: nothing exercised", cf.name)
		}
	}
}

// heldBefore says an ok attach of v on host h is in ops.
func heldBefore(ops []GenOp, v string, h int) bool {
	for _, o := range ops {
		if o.Action == "v3_op_attach" && o.Volume == v && o.Negative == "" && answer(o) == "ok" && o.Params["host"] == strconv.Itoa(h) {
			return true
		}
	}
	return false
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

// With the explicit opt-in MoveNeverStart (a test's, off in generated
// runs), a moved volume is never started: no attach on its new host is
// offered or owed, the moved row's situation no longer holds, and its delete
// is offered once its lease is seen expired.
func TestANeverStartedMovedVolumeIsDeletedNotAttached(t *testing.T) {
	g, err := NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(4), Blocks: 8, MoveNeverStart: true})
	if err != nil {
		t.Fatal(err)
	}
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_move", "g1"))
	for _, d := range g.m.Due() {
		if d.Action == "v3_op_attach" {
			t.Fatalf("a start owed for a never-started moved volume: %v", d)
		}
	}
	if has(g.ordinary(), "v3_op_attach", "g1", "") {
		t.Fatal("a never-started moved volume is offered an attach")
	}
	if rowSituation["attach.moved"](g.m, g.vols["g1"], op("v3_op_attach", "g1", "host", "1")) {
		t.Fatal("attach.moved still holds for a never-started moved volume")
	}
	if has(g.ordinary(), "v3_op_delete", "g1", "") {
		t.Fatal("a never-started moved volume is offered for delete with its lease never seen expired")
	}
	g.m.Observed(leaseRec("g1", "expired"))
	if !has(g.ordinary(), "v3_op_delete", "g1", "") {
		t.Fatal("a never-started moved volume with its lease seen expired is not deleted")
	}
	h := map[string]any{}
	g.m.Header(h)
	if h["move_never_start"] != true {
		t.Fatalf("the opt-in is not recorded in the header: %v", h)
	}
	h = map[string]any{}
	(&blockModel{blocks: 8}).Header(h)
	if _, ok := h["move_never_start"]; ok {
		t.Fatal("a run without the opt-in records move_never_start")
	}
}
