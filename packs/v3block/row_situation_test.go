package v3block

// Each row's situation is a predicate over the generator's model, checked
// when a proposal takes its row (blockModel.row): a proposal outside its
// row's situation is a generator defect and panics, so the seed corpus
// (TestExpectRowOnEveryProposal) catches it in tests instead of the
// verdict reading it as a product FAIL. The red controls: proposals routed
// to a row whose situation does not hold.

import (
	"fmt"
	"testing"
)

// situationModel is a small model: g1 serving with MaxSnapshots snapshots,
// the first with a live restore target g2 (created); g3 serving with one
// free snapshot; g4 created; g5 unborn.
func situationModel(t *testing.T) *blockModel {
	t.Helper()
	m := &blockModel{blocks: 8}
	if err := m.Begin(pool(5), false); err != nil {
		t.Fatal(err)
	}
	g1, g2, g3, g4 := m.vols["g1"], m.vols["g2"], m.vols["g3"], m.vols["g4"]
	g1.state, g3.state, g4.state = stServing, stServing, stCreated
	for i := 1; i <= MaxSnapshots; i++ {
		g1.snaps = append(g1.snaps, fmt.Sprintf("g1-s%d", i))
	}
	g1.snapSeq = MaxSnapshots
	g1.targets["g1-s1"] = "g2"
	g2.state, g2.source, g2.fromSnap = stCreated, "g1", "g1-s1"
	g3.snaps, g3.snapSeq = []string{"g3-s1"}, 1
	m.drawn = 5
	return m
}

func panics(f func()) (p any) {
	defer func() { p = recover() }()
	f()
	return nil
}

func TestRowSituationRedControls(t *testing.T) {
	cases := []struct {
		row string
		o   GenOp
		ok  bool // the situation holds: no panic
	}{
		// Mis-mapped: each must panic.
		{"delete.free", op("v3_op_delete", "g1"), false},
		{"snapshot.under_cap", op("v3_op_snapshot", "g1", "name", "g1-s11"), false},
		{"snapdel.free", op("v3_op_snapshot_delete", "g1", "name", "g1-s1"), false},
		{"move.free", op("v3_op_move", "g1"), false},
		{"restore.fresh", op("v3_op_restore", "g3", "snapshot", "g3-s1", "target_volume", "g4"), false},
		{"neg.eleventh_snapshot", op("v3_op_snapshot", "g3", "name", "g3-s2"), false},
		{"neg.delete_attached", op("v3_op_delete", "g4"), false},
		{"snapdel.intent_pending", op("v3_op_snapshot_delete", "g3", "name", "g3-s1"), false},
		{"attach.created", op("v3_op_attach", "g1", "host", "0"), false},
		{"neg.snapdel_dependent", op("v3_op_snapshot_delete", "g3", "name", "g3-s1"), false},
		// Within the situation: no panic.
		{"delete.free", op("v3_op_delete", "g4"), true},
		{"snapshot.under_cap", op("v3_op_snapshot", "g3", "name", "g3-s2"), true},
		{"snapdel.free", op("v3_op_snapshot_delete", "g3", "name", "g3-s1"), true},
		{"move.free", op("v3_op_move", "g3"), true},
		{"restore.fresh", op("v3_op_restore", "g3", "snapshot", "g3-s1", "target_volume", "g5"), true},
		{"neg.eleventh_snapshot", op("v3_op_snapshot", "g1", "name", "g1-s11"), true},
		{"neg.delete_attached", op("v3_op_delete", "g1"), true},
		{"neg.snapdel_dependent", op("v3_op_snapshot_delete", "g1", "name", "g1-s1"), true},
		{"attach.created", op("v3_op_attach", "g4", "host", "0"), true},
	}
	for _, c := range cases {
		m := situationModel(t)
		p := panics(func() { m.row(c.o, c.row) })
		if c.ok && p != nil {
			t.Errorf("%s %v under %s: panicked inside its situation: %v", c.o.Action, c.o.Params, c.row, p)
		}
		if !c.ok && p == nil {
			t.Errorf("%s %v under %s: outside its situation, no panic", c.o.Action, c.o.Params, c.row)
		}
	}
	// The pending-intent row holds right after an ok snapshot delete on the
	// volume (no drawn operation since), and not after a drawn one.
	m := situationModel(t)
	m.vols["g3"].snaps = append(m.vols["g3"].snaps, "g3-s2")
	m.Learn(withRow(op("v3_op_snapshot_delete", "g3", "name", "g3-s2"), "snapdel.free"), "ok")
	if p := panics(func() { m.row(op("v3_op_snapshot_delete", "g3", "name", "g3-s1"), "snapdel.intent_pending") }); p != nil {
		t.Errorf("pending-intent delete right after an ok delete: %v", p)
	}
	if p := panics(func() { m.row(op("v3_op_snapshot_delete", "g3", "name", "g3-s1"), "snapdel.free") }); p == nil {
		t.Error("a delete inside the pending-intent window routed to snapdel.free: no panic")
	}
	// A moved, free volume is delete.free only once the lease the move
	// issued is seen lapsed (TestMovedVolumeDeleteWaitsForTheLeaseLapse).
	m = situationModel(t)
	v := m.vols["g4"]
	v.state, v.leaseLapsed = stMoved, false
	if p := panics(func() { m.row(op("v3_op_delete", "g4"), "delete.free") }); p == nil {
		t.Error("a moved volume with its lease not seen lapsed routed to delete.free: no panic")
	}
	v.leaseLapsed = true
	if p := panics(func() { m.row(op("v3_op_delete", "g4"), "delete.free") }); p != nil {
		t.Errorf("a moved volume with its lease seen lapsed under delete.free: %v", p)
	}
}
