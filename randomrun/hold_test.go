package randomrun

import (
	"context"
	"strings"
	"testing"
)

// holdModel is a Model that holds faults (FaultHolder) while hold is set.
type holdModel struct {
	*paceModel
	hold bool
}

func (m *holdModel) HoldFaults() bool { return m.hold }

// While its model holds faults, a run starts no fault event: a kill, a
// store pause, a master outage and a kill during an operation due now are
// each recorded held (fault_held) and none runs or arms; one armed before
// is dropped, recorded held. Nothing of a store pause is recorded (no
// store_pause record: C6 would ask for its follow-ups).
func TestAModelHoldingFaultsStartsNone(t *testing.T) {
	m := &holdModel{paceModel: &paceModel{}, hold: true}
	g := paceGen(t, m)
	actx, p := rerunHistory(t)
	events := []FaultEvent{
		{AfterOp: 1, Action: FaultKill, Process: "p0"},
		{AfterOp: 1, Action: FaultStorePause, Process: "store", Target: "snapshot"},
		{AfterOp: 1, Action: FaultMasterOutage, Process: "master"},
		{AfterOp: 1, Action: FaultKillDuring, Process: "p1", Target: "write", Permille: 500},
		{AfterOp: 2, Action: FaultRestart, Process: "p0"},
		{AfterOp: 2, Action: FaultRestart, Process: "p1"},
	}
	f := newFaultRun(Runner{}, events, g, map[string]any{}, nil)
	f.arm(FaultEvent{AfterOp: 0, Action: FaultStorePause, Process: "store", Target: "snapshot"})
	for opno := 1; opno <= 2; opno++ {
		if err := f.afterOp(context.Background(), actx, opno); err != nil {
			t.Fatal(err)
		}
	}
	actx.History.Close()
	if len(f.armed) != 0 || f.down != "" || f.next != len(events) {
		t.Fatalf("armed %v, down %q, next %d of %d", f.armed, f.down, f.next, len(events))
	}
	held := 0
	for _, l := range shape(t, p) {
		switch {
		case strings.HasPrefix(l, "observe fault_held"):
			held++
		case strings.HasPrefix(l, "invoke"), strings.HasPrefix(l, "observe store_pause"), strings.HasPrefix(l, "observe fault_during"):
			t.Errorf("a held fault ran or was recorded as its own: %s", l)
		}
	}
	if held != 7 {
		t.Errorf("%d fault_held records, want 7 (the armed pause, 4 events due, 2 restarts of nothing down)\n%v", held, shape(t, p))
	}
}
