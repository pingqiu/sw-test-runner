package v3block

import (
	"math/rand/v2"
	"testing"
)

// After a typed busy snapshot delete keeps its volume, the generator observes
// that volume before any further operation on it: C6 places the delete by the
// first readable observation after it with nothing changing the volume
// between, and a drawn stop (or move, delete, attach) first leaves it
// unplaceable for good (a 24 h soak: delete seq 187555 on v11, then a drawn
// stop at 187616 before any observation). Red control: with the observation
// learnt, ordinary operations on the volume are offered again.
func TestBusyDeleteIsObservedBeforeTheNextOperationOnItsVolume(t *testing.T) {
	g, o := freeDeleteStart(t)
	headSeen(g, o.Volume, 1)
	busy(g, "layout_busy")
	g.Learn(o, "unknown")
	if s := g.m.State(o.Volume); s != stServing {
		t.Fatalf("the busy delete's volume is %s, want serving (kept)", s)
	}
	n, ok := g.Next()
	if !ok || n.Action != "v3_op_observe" || n.Volume != o.Volume {
		t.Fatalf("the next operation after a busy delete on %s is %+v, want its observation", o.Volume, n)
	}
	for _, c := range g.m.Ordinary(rand.New(rand.NewPCG(1, 2)), 0) {
		if c.Volume == o.Volume {
			t.Fatalf("an ordinary %s on %s offered before its observation", c.Action, o.Volume)
		}
	}
	g.Learn(n, "ok")
	offered := false
	for _, c := range g.m.Ordinary(rand.New(rand.NewPCG(1, 2)), 0) {
		offered = offered || c.Volume == o.Volume
	}
	if !offered {
		t.Fatalf("after its observation no ordinary operation on %s is offered", o.Volume)
	}
}
