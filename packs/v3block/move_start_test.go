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
			return GenConfig{Seed: seed, Ops: 1500, Pool: c.Pool, Blocks: 16, Negative: c.Negative, Weights: c.Weights, Spares: spareNames(117)}
		}},
	}
	for _, cf := range configs {
		moves := 0
		for seed := uint64(1); seed <= 40; seed++ {
			ops, _ := run(t, cf.conf(seed))
			for i, o := range ops {
				if o.Action != "v3_op_move" || o.Negative != "" || answer(o) != "ok" {
					continue
				}
				moves++
				v := o.Volume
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
		t.Logf("%s: %d ok moves over 40 seeds, each started at once", cf.name, moves)
		if moves == 0 {
			t.Fatalf("%s: no ok move over 40 seeds: nothing exercised", cf.name)
		}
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
