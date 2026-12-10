package v3block

import (
	"slices"
	"testing"

	"github.com/pingqiu/sw-test-runner/declared"
)

// freeDeleteStart drives a run up to its first ordinary snapshot delete
// (not the pending-intent row, not a negative).
func freeDeleteStart(t *testing.T) (*Generator, GenOp) {
	t.Helper()
	g, err := NewGenerator(GenConfig{Seed: 1, Ops: 400, Pool: pool(4), Blocks: 8, Weights: map[string]int{"v3_op_create": 1,
		"v3_op_attach": 1, "v3_op_snapshot": 20, "v3_op_snapshot_delete": 20}})
	if err != nil {
		t.Fatal(err)
	}
	for {
		o, ok := g.Next()
		if !ok {
			t.Fatal("no ordinary snapshot delete proposal")
		}
		if o.Action == "v3_op_snapshot_delete" && o.Negative == "" && o.Forced == "" && o.Params[declared.ExpectRowParam] != intentRow {
			return g, o
		}
		g.Learn(o, answer(o))
	}
}

// An ordinary snapshot delete answered with a typed busy code whose outcome
// rows declare placement first_observation (layout_busy, on both paths) on
// the operation path (a version-1 HEAD seen) keeps its
// volume in the run, the name still live in the shadow: the answer took no
// effect (its operation id is fresh and never sent again; outcomes.json's
// first_observation rows, which C6 places 'did not'), and after a holder
// restart the product keeps deletes busy for up to one maintenance
// interval, retryable, no loss (provider_chunk.go:1196-1198, :1422-1437 at
// faf420c1). Taking the volume out left it never deleted again: V2's
// stuck-intent UNKNOWN in a 24 h soak (11 such deletes in its first 2.6 h).
// The pending-intent row's bound keeps the volume as well. Controls, the
// volume still leaves the run: off the operation path (version 0, or no
// version seen), an unknown with no typed busy code, and queue_full (busy,
// but its rows declare no placement).
func TestBusySnapshotDeleteKeepsTheVolume(t *testing.T) {
	for _, code := range []string{"layout_busy"} {
		g, o := freeDeleteStart(t)
		headSeen(g, o.Volume, 1)
		busy(g, code)
		g.Learn(o, "unknown")
		if s := g.m.State(o.Volume); s != stServing {
			t.Fatalf("%s: after a typed busy delete %s is %s, want serving", code, o.Volume, s)
		}
		if !slices.Contains(g.m.vols[o.Volume].snaps, o.Params["name"]) {
			t.Fatalf("%s: %s no longer live in the shadow after a busy delete", code, o.Params["name"])
		}
	}
	for name, seen := range map[string]func(*Generator, string){
		"version 0":  func(g *Generator, v string) { headSeen(g, v, 0) },
		"no version": func(*Generator, string) {},
	} {
		g, o := freeDeleteStart(t)
		seen(g, o.Volume)
		busy(g, "layout_busy")
		g.Learn(o, "unknown")
		if s := g.m.State(o.Volume); s != stUnknown {
			t.Fatalf("%s: a busy answer off the operation path: %s is %s, want unknown", name, o.Volume, s)
		}
	}
	g, o := freeDeleteStart(t)
	headSeen(g, o.Volume, 1)
	g.Learn(o, "unknown")
	if s := g.m.State(o.Volume); s != stUnknown {
		t.Fatalf("an unknown with no busy code: %s is %s, want unknown", o.Volume, s)
	}
	// queue_full is busy but its outcome rows declare no placement: no
	// row holds that it took no effect, so the volume leaves the run.
	g, o = freeDeleteStart(t)
	headSeen(g, o.Volume, 1)
	busy(g, "queue_full")
	g.Learn(o, "unknown")
	if s := g.m.State(o.Volume); s != stUnknown {
		t.Fatalf("queue_full (no declared placement): %s is %s, want unknown", o.Volume, s)
	}
}
