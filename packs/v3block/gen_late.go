package v3block

import (
	"fmt"
	"time"
)

// RG's late window, kept by the generator (checkers RG and RG-IDLE). RG
// judges a pool volume's objects series bounded only when its late window
// (its last rgLateWindow after the warm-up) either carried load comparable
// to its early hours or held no operation at all on the volume (RG-IDLE,
// net zero growth). A late window between the two (the load moved away part
// of the way through) is not judged, and the run's RG stays UNKNOWN. With
// the run's clock and planned duration (gen_seconds: Clock), the generator
// keeps every volume in one of the two:
//   - the run's late phase (its last rgQuiet of the plan): only writes and
//     reads are drawn, on serving volumes, and no negative. A serving volume
//     keeps its load to the end; every other volume has none. Nothing that
//     ends or moves a volume (stop, move, delete, restore, create, attach,
//     a snapshot or snapshot delete, whose unknown answer takes a volume out),
//     so the random moves stay in the early and middle hours;
//   - a delete before it (the end of the volume's series, whose late window
//     is the rgLateWindow before it) only once the volume has had no
//     operation for rgQuiet, or while it is too young for RG to judge
//     (rgShortLife: RG judges 8 samples over 2 h after a 1 h warm-up).
//
// Without a planned duration (gen_ops alone, the seeded pins), or with one
// shorter than rgMinPlan (no early hours left before the late phase for a
// late window to be compared with), none of this applies: the run is the
// run as before.
const (
	rgLateWindow = 8 * time.Hour                // checkers RG_LATE_H
	rgQuiet      = rgLateWindow + time.Hour     // the late window, and a margin for the clocks' offset and the run's tail
	rgShortLife  = 2*time.Hour + 30*time.Minute // under RG's 1 h warm-up and 2 h span
	rgMinPlan    = 2 * rgQuiet                  // a plan with as long an early part as its late phase
)

// Clock is randomrun.Clocked: the run's elapsed time since its start and
// its planned duration (gen_seconds), given only when the run has one.
func (m *blockModel) Clock(elapsed func() time.Duration, plan time.Duration) {
	if plan < rgMinPlan {
		return // a plan shorter than rgMinPlan is kept as before: no late window
	}
	m.elapsed, m.plan = elapsed, plan
}

// latePhase says the run is in the last rgQuiet of its planned duration.
func (m *blockModel) latePhase() bool {
	if m.elapsed == nil || m.plan <= 0 {
		return false
	}
	late := m.elapsed() >= m.plan-rgQuiet
	if late && !m.lateNoted {
		m.lateNoted = true
		m.notes = append(m.notes, fmt.Sprintf("RG late window: from %s of the planned %s, only writes and reads on serving volumes are drawn, no negatives",
			m.elapsed().Truncate(time.Second), m.plan))
	}
	return late
}

// lateHeld says the late phase withholds ordinary operation o.
func (m *blockModel) lateHeld(o GenOp) bool {
	if o.Action == "v3_op_write" || o.Action == "v3_op_read" || !m.latePhase() {
		return false
	}
	m.late.held++
	return true
}

// quiet says volume n may be deleted now: no run clock, or no operation on
// it for rgQuiet, or too young for RG to judge its series.
func (m *blockModel) quiet(n string) bool {
	if m.elapsed == nil || m.plan <= 0 {
		return true
	}
	now := m.elapsed()
	if born, ok := m.late.born[n]; ok && now-born < rgShortLife {
		return true
	}
	return now-m.late.lastOp[n] >= rgQuiet
}

// lateLearn notes each operation's time on the volumes it names (an
// observation is a read: it is not an operation on the volume's store).
func (m *blockModel) lateLearn(o GenOp) {
	if m.elapsed == nil || m.plan <= 0 || o.Action == "v3_op_observe" {
		return
	}
	if m.late.lastOp == nil {
		m.late.lastOp, m.late.born = map[string]time.Duration{}, map[string]time.Duration{}
	}
	now := m.elapsed()
	for _, n := range []string{o.Volume, o.Params["target_volume"]} {
		if n == "" {
			continue
		}
		m.late.lastOp[n] = now
		if _, ok := m.late.born[n]; !ok {
			m.late.born[n] = now
		}
	}
}

// lateState is the late window's bookkeeping: each volume's last operation
// and first one (its birth, as the run's clock saw it), and the operations
// withheld for it (coverage notes).
type lateState struct {
	lastOp, born map[string]time.Duration
	held         int // ordinary candidates the late phase withheld
	quietHeld    int // deletes withheld until their volume was quiet
}

// lateNotes are the late window's coverage notes.
func (m *blockModel) lateNotes() []string {
	if m.elapsed == nil || m.plan <= 0 {
		return nil
	}
	return []string{fmt.Sprintf("RG late window: an ordinary candidate withheld %d times in the late phase, a delete %d times until its volume was quiet for %s",
		m.late.held, m.late.quietHeld, rgQuiet)}
}
