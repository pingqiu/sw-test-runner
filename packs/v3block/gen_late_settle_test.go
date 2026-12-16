package v3block

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// RG's settle (gen_late.go): owed work drains before the late phase, and
// what is still owed when it opens runs there, named in a note; never
// dropped.

// settleGen is a generator on a 24 h plan at the clock *at.
func settleGen(t *testing.T, at *time.Duration) *Generator {
	t.Helper()
	g, err := NewGenerator(GenConfig{Seed: 1, Ops: 5000, Pool: pool(6), Blocks: 8})
	if err != nil {
		t.Fatal(err)
	}
	g.m.Clock(func() time.Duration { return *at }, 24*time.Hour)
	return g
}

// restorePair drives g1 serving with a snapshot restored into g2.
func restorePair(g *Generator) {
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"),
		op("v3_op_write", "g1", "lbas", "2 6", "round", "r"),
		op("v3_op_snapshot", "g1", "name", "g1-s1"),
		op("v3_op_restore", "g1", "snapshot", "g1-s1", "target_volume", "g2"))
}

// nextLearnt proposes g's next operation and learns it ok.
func nextLearnt(t *testing.T, g *Generator) GenOp {
	t.Helper()
	o, ok := g.Next()
	if !ok {
		t.Fatalf("generator stopped: %s", g.Ended())
	}
	g.Learn(o, answer(o))
	return o
}

// A restore before the settle hour: its forced attach and pair windows run
// in the settle, and the late phase's first operations are writes and reads.
func TestSettleDrainsAPairBeforeTheLatePhase(t *testing.T) {
	at := 13*time.Hour + 59*time.Minute
	g := settleGen(t, &at)
	restorePair(g)
	at = 14 * time.Hour
	for i := 0; i < 400; i++ {
		nextLearnt(t, g)
	}
	at = 15 * time.Hour
	for i := 0; i < 50; i++ {
		if o := nextLearnt(t, g); o.Action != "v3_op_write" && o.Action != "v3_op_read" && o.Action != "v3_op_observe" {
			t.Fatalf("late operation %d: %s %s (forced %q)", i, o.Action, o.Volume, o.Forced)
		}
	}
	for _, n := range g.m.Notes() {
		if strings.Contains(n, "owed") && strings.Contains(n, "ran in the late phase") {
			t.Errorf("owed work left for the late phase: %s", n)
		}
	}
}

// A restore at the late phase's last minute before it (no settle left):
// its forced attach is still owed, runs in the late phase, and a note
// names it.
func TestOwedWorkInTheLatePhaseRunsAndIsNamed(t *testing.T) {
	at := 14*time.Hour + 59*time.Minute
	g := settleGen(t, &at)
	restorePair(g)
	at = 15 * time.Hour
	o := nextLearnt(t, g)
	if o.Action != "v3_op_attach" || o.Forced != "pair-attach" {
		t.Fatalf("first late operation %s %s (forced %q), want the owed pair attach", o.Action, o.Volume, o.Forced)
	}
	found := false
	for _, n := range g.m.Notes() {
		found = found || strings.Contains(n, "owed v3_op_attach g2 (forced pair-attach) ran in the late phase")
	}
	if !found {
		t.Errorf("no note names the owed attach: %q", g.m.Notes())
	}
}

// A kept volume that cannot take its quota for a late hour (fenced the
// whole hour) is named: the hour, its count and its quota. The hours it
// took its quota are not.
func TestAnUnmetQuotaIsNamed(t *testing.T) {
	var at time.Duration
	g := settleGen(t, &at)
	drive(g, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"))
	for h := 1; h < 14; h++ {
		at = time.Duration(h)*time.Hour + time.Minute
		for i := 0; i < 20; i++ {
			drive(g, op("v3_op_write", "g1", "lbas", "1", "round", "r"))
		}
	}
	at = 14 * time.Hour
	for i := 0; i < 20; i++ {
		nextLearnt(t, g)
	}
	kept := false
	for _, n := range g.m.Notes() {
		kept = kept || (strings.HasPrefix(n, "RG settle at") && strings.Contains(n, "(g1 20/h)"))
	}
	if !kept {
		t.Fatalf("no settle note keeps g1 at its early median 20/h: %q", g.m.Notes())
	}
	at = 15*time.Hour + time.Minute
	for i := 0; i < 30; i++ {
		nextLearnt(t, g)
	}
	at = 16*time.Hour + time.Minute
	g.m.vols["g1"].fenced = true
	for i := 0; i < 30; i++ {
		if o := nextLearnt(t, g); o.Action != "v3_op_observe" {
			t.Fatalf("fenced kept volume: drew %s %s", o.Action, o.Volume)
		}
	}
	g.m.vols["g1"].fenced = false
	at = 17*time.Hour + time.Minute
	for i := 0; i < 30; i++ {
		nextLearnt(t, g)
	}
	at = 18 * time.Hour
	var unmet []string
	for _, n := range g.m.Notes() {
		if strings.HasPrefix(n, "RG quota unmet") {
			unmet = append(unmet, n)
		}
	}
	if want := []string{"RG quota unmet: g1 had 0 operations in hour 16, under half its quota 20/h"}; !slices.Equal(unmet, want) {
		t.Errorf("unmet quota notes %q, want %q", unmet, want)
	}
}
