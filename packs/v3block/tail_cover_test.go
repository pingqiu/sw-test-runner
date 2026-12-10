package v3block

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// The coverage tail owes C2/C3 a restore and C7 a stop and a delete when the
// run's draws gave none: one restore from a kept snapshot into an unborn
// name (its pair windows then run), one stop of a free serving volume, and
// the tail's delete of the stopped volume once its lease lapse counts. With
// the run's skew margin (run header), the tail observes the stopped volume
// again until its expired sighting counts, then deletes it (before, it
// observed once and gave up: no delete). A 24 h soak drew no stop, no
// restore and no ok delete in its first 3 h. Red control: a run that
// already answered a restore and a stop ok gets no coverage steps.
func TestTailCoversRestoreStopAndDelete(t *testing.T) {
	// The skew comes from the generator's config (the run's own feed reads
	// past run_header); g1's snapshot holds a block (a snapshot with none
	// gives C2 nothing to read, so the tail does not restore from it).
	g, _ := NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(3), Blocks: 8, WorkspaceMaxClockSkew: 20 * time.Second})
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"), op("v3_op_write", "g1", "lbas", "1"),
		op("v3_op_snapshot", "g1", "name", "g1-s1"),
		op("v3_op_create", "g3"), op("v3_op_attach", "g3", "host", "0"))
	mono := int64(10e9)
	var got []string
	stopped := ""
	for i := 0; i < 200; i++ {
		o, ok := g.Tail()
		if !ok {
			break
		}
		got = append(got, o.Action+" "+o.Volume)
		g.Learn(o, answer(o))
		mono += 5e9 // each tail operation takes some seconds
		if o.Action == "v3_op_stop" {
			stopped = o.Volume
		}
		if o.Action == "v3_op_observe" {
			state := "granted"
			if o.Volume == stopped {
				state = "expired"
			}
			r := leaseRec(o.Volume, state)
			r.MonoNs = mono
			g.m.Observed(r)
		}
	}
	has := func(prefix string) bool {
		return slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, prefix) })
	}
	if !has("v3_op_restore g1") {
		t.Fatalf("no restore in the tail: %q", got)
	}
	if stopped == "" || !slices.Contains(got, "v3_op_delete "+stopped) {
		t.Fatalf("no stop, or the stopped volume %q not deleted after its lapse counted: %q", stopped, got)
	}

	// A run that already answered a restore and a stop ok: no coverage steps.
	g2, _ := NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(3), Blocks: 8})
	drive(g2, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"))
	g2.m.coverRestored, g2.m.coverStopped = true, true
	for {
		o, ok := g2.Tail()
		if !ok {
			break
		}
		if o.Action == "v3_op_restore" || o.Action == "v3_op_stop" || (o.Action == "v3_op_snapshot" && o.Forced == "tail") {
			t.Fatalf("a coverage step in a run already covered: %+v", o)
		}
		g2.Learn(o, answer(o))
	}
}
