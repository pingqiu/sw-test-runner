package v3block

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// RG's late window (gen_late.go): at its start the generator splits the
// volumes into IDLE (no operation to the end), STEADY (reads and writes at
// each one's printed early rate, exactly, in every late hour) and POOL
// (every other late operation, on volumes created in the late window).

// settleGen is a generator on a 24 h plan at the clock *at.
func settleGen(t *testing.T, at *time.Duration) *Generator {
	t.Helper()
	g, err := NewGenerator(GenConfig{Seed: 1, Ops: 50000, Pool: pool(6), Blocks: 8})
	if err != nil {
		t.Fatal(err)
	}
	g.m.Clock(func() time.Duration { return *at }, 24*time.Hour)
	return g
}

// stepAt learns o as the run does: its outcome, then its gen_step record
// (the history's operation, stamped at its start, at) fed back.
func stepAt(g *Generator, at time.Duration, ops ...GenOp) {
	for _, o := range ops {
		g.Learn(o, answer(o))
		g.m.Observed(tr.HistoryRecord{Kind: tr.HistoryObserve, Client: "gen", Verb: "gen_step", Volume: o.Volume, MonoNs: int64(at),
			Result: map[string]any{"action": o.Action}})
	}
}

// restorePair drives g1 serving with a snapshot restored into g2.
func restorePair(g *Generator, at time.Duration) {
	stepAt(g, at, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"),
		op("v3_op_write", "g1", "lbas", "2 6", "round", "r"),
		op("v3_op_snapshot", "g1", "name", "g1-s1"),
		op("v3_op_restore", "g1", "snapshot", "g1-s1", "target_volume", "g2"))
}

// nextAt proposes g's next operation and learns it ok at *at, advancing
// the clock by step; with nothing to draw it waits the model's pause
// (false). The run must not end.
func nextAt(t *testing.T, g *Generator, at *time.Duration, step time.Duration) (GenOp, bool) {
	t.Helper()
	o, ok := g.Next()
	if !ok {
		d := g.Pause()
		if d <= 0 {
			t.Fatalf("generator stopped at %s: %s", *at, g.Ended())
		}
		*at += d
		return GenOp{}, false
	}
	stepAt(g, *at, o)
	*at += step
	return o, true
}

// inScope says late operation o is allowed: an observation, a read or
// write on a STEADY volume, or an operation on POOL volumes only.
func inScope(g *Generator, o GenOp) bool {
	if observation(o) {
		return true
	}
	if _, ok := g.m.late.quota[o.Volume]; ok {
		return o.Action == "v3_op_write" || o.Action == "v3_op_read"
	}
	return o.Action == "v3_op_create" && g.m.late.pool[o.Volume] == 0 && !g.m.late.idle[o.Volume] || g.m.inPool(o)
}

// A restore before the settle hour: its forced attach and pair windows run
// in the settle; in the late window the pair's volumes (IDLE: no early
// hours for STEADY) get no operation, only waits.
func TestSettleDrainsAPairBeforeTheLateWindow(t *testing.T) {
	at := 13*time.Hour + 59*time.Minute
	g := settleGen(t, &at)
	restorePair(g, at)
	at = 14 * time.Hour
	for i := 0; i < 400 && at < 14*time.Hour+50*time.Minute; i++ {
		nextAt(t, g, &at, time.Second)
	}
	at = 15*time.Hour + 2*time.Minute
	for i := 0; i < 50; i++ {
		if o, ok := nextAt(t, g, &at, time.Second); ok && !observation(o) {
			t.Fatalf("late operation %d on an IDLE volume: %s %s (forced %q)", i, o.Action, o.Volume, o.Forced)
		}
	}
	if !g.m.late.idle["g1"] || !g.m.late.idle["g2"] {
		t.Fatalf("IDLE %v, want g1 and g2", g.m.late.idle)
	}
	for _, n := range g.m.Notes() {
		if strings.Contains(n, "withheld: out of scope") || strings.HasPrefix(n, "RG late window: owed") {
			t.Errorf("owed work left for the late window: %s", n)
		}
	}
}

// A restore in the settle's last minutes: its owed attach would act on an
// IDLE volume across the late window's start: withheld and named, never
// run.
func TestOwedWorkAtTheLateWindowIsWithheldAndNamed(t *testing.T) {
	at := 14*time.Hour + 58*time.Minute
	g := settleGen(t, &at)
	restorePair(g, at)
	for i := 0; i < 20; i++ {
		if o, ok := nextAt(t, g, &at, time.Second); ok && !observation(o) {
			t.Fatalf("operation %d in scope: %s %s (forced %q)", i, o.Action, o.Volume, o.Forced)
		}
	}
	found := false
	for _, n := range g.m.Notes() {
		found = found || strings.Contains(n, "v3_op_attach g2 (forced pair-attach) withheld: out of scope")
	}
	if !found {
		t.Errorf("no note names the withheld attach: %q", g.m.Notes())
	}
}

// steadyGen drives three volumes serving from hour 0: g1 10 and g2 12
// operations an hour, g3 40; the budget is 0.8 of the recent 62/h, 49.6:
// g3 first leaves no second volume room, so STEADY is the two smaller,
// g1 10/h and g2 12/h (22/h), and g3 is IDLE.
func steadyGen(t *testing.T, at *time.Duration) *Generator {
	t.Helper()
	g := settleGen(t, at)
	for _, n := range []string{"g1", "g2", "g3"} {
		stepAt(g, 0, op("v3_op_create", n), op("v3_op_attach", n, "host", "0"))
	}
	for h := 0; h < 14; h++ {
		for n, c := range map[string]int{"g1": 10, "g2": 12, "g3": 40} {
			for i := 0; i < c; i++ {
				stepAt(g, time.Duration(h)*time.Hour+time.Duration(i)*time.Minute, op("v3_op_write", n, "lbas", "1", "round", "r"))
			}
		}
	}
	*at = 14 * time.Hour
	g.m.phase()
	return g
}

// STEADY is chosen within the budget from the volumes' early rates (their
// gen_step counts), and in each late hour each STEADY volume receives
// exactly its rate, only reads and writes, the rest of the hour waits; the
// manifest prints the sets, the rates and their evidence.
func TestSteadyRunsAtItsEarlyRateExactly(t *testing.T) {
	var at time.Duration
	g := steadyGen(t, &at)
	if q := g.m.late.quota; len(q) != 2 || q["g1"] != 10 || q["g2"] != 12 {
		t.Fatalf("STEADY %v, want g1 10/h and g2 12/h within the budget %g", q, g.m.late.budget)
	}
	at = 15 * time.Hour
	counts := map[int]map[string]int{}
	for at < 17*time.Hour {
		h := int((at - 15*time.Hour) / time.Hour)
		o, ok := nextAt(t, g, &at, 10*time.Second)
		if !ok || observation(o) {
			continue
		}
		if o.Volume != "g1" && o.Volume != "g2" || (o.Action != "v3_op_write" && o.Action != "v3_op_read") {
			t.Fatalf("late hour %d: %s %s, only STEADY reads and writes before POOL", h, o.Action, o.Volume)
		}
		if counts[h] == nil {
			counts[h] = map[string]int{}
		}
		counts[h][o.Volume]++
	}
	for h := 0; h < 2; h++ {
		if counts[h]["g1"] != 10 || counts[h]["g2"] != 12 {
			t.Errorf("late hour %d: %v, want g1 10 and g2 12", h, counts[h])
		}
	}
	var man map[string]any
	for _, n := range g.m.Notes() {
		if s, ok := strings.CutPrefix(n, "RG manifest: "); ok {
			if err := json.Unmarshal([]byte(s), &man); err != nil {
				t.Fatal(err)
			}
		}
	}
	if man == nil {
		t.Fatalf("no manifest: %q", g.m.Notes())
	}
	steady, _ := man["steady"].(map[string]any)
	g1, _ := steady["g1"].(map[string]any)
	if g1["rate"] != "10" || len(steady) != 2 || len(man["idle"].([]any)) != 1 || man["budget_per_h"] != "49.6" {
		t.Errorf("manifest %v", man)
	}
}

// The early 100/h and the recent 10/h (a budget of 8/h): no volume's early
// rate fits, so no STEADY rate is above the budget, and a note says STEADY
// is unmet.
func TestSteadyNeverExceedsTheBudget(t *testing.T) {
	var at time.Duration
	g := settleGen(t, &at)
	stepAt(g, 0, op("v3_op_create", "g1"), op("v3_op_attach", "g1", "host", "0"))
	for h := 1; h < 14; h++ {
		c := 100
		if h >= 12 {
			c = 10
		}
		for i := 0; i < c; i++ {
			stepAt(g, time.Duration(h)*time.Hour+time.Duration(i)*time.Second, op("v3_op_write", "g1", "lbas", "1", "round", "r"))
		}
	}
	at = 14 * time.Hour
	g.m.phase()
	if g.m.late.budget != 8 || len(g.m.late.quota) != 0 {
		t.Fatalf("budget %g, STEADY %v; want 8 and none", g.m.late.budget, g.m.late.quota)
	}
	unmet := false
	for _, n := range g.m.Notes() {
		unmet = unmet || strings.HasPrefix(n, "RG STEADY unmet: 0 volumes fit the budget 8/h")
	}
	if !unmet {
		t.Errorf("no STEADY unmet note: %q", g.m.Notes())
	}
}

// A STEADY volume that cannot take its operations for a late hour (fenced
// the whole hour) is named: the hour, its count and its rate's share. The
// hours it took them are not.
func TestASteadyHourOffItsRateIsNamed(t *testing.T) {
	var at time.Duration
	g := steadyGen(t, &at)
	at = 15 * time.Hour
	for at < 16*time.Hour {
		nextAt(t, g, &at, 10*time.Second)
	}
	g.m.vols["g1"].fenced = true
	for at < 17*time.Hour {
		nextAt(t, g, &at, 10*time.Second)
	}
	g.m.vols["g1"].fenced = false
	for at < 18*time.Hour {
		nextAt(t, g, &at, 10*time.Second)
	}
	var off []string
	for _, n := range g.m.Notes() {
		if strings.HasPrefix(n, "RG STEADY off rate") {
			off = append(off, n)
		}
	}
	if want := "RG STEADY off rate: g1 had 0 operations in late hour 1, its rate's share 10"; len(off) != 1 || off[0] != want {
		t.Errorf("off-rate notes %q, want [%q]", off, want)
	}
}

// The quiet tail: through the late window and the run's end every
// operation is a STEADY volume's read or write; no POOL is born; the run
// holds faults from the settle on (HoldFaults), and no fault path names a
// target anyway: no holder to kill or kill during an operation, no
// in-operation fault's own operation, no store pause's follow-ups, no
// master outage write. The tail and the sweep add none either.
func TestTheQuietTailHasOnlySteady(t *testing.T) {
	var at time.Duration
	g := steadyGen(t, &at)
	at = 13*time.Hour + 59*time.Minute
	if g.m.HoldFaults() {
		t.Fatalf("faults held before the settle")
	}
	at = 14 * time.Hour
	if !g.m.HoldFaults() {
		t.Fatalf("faults not held in the settle")
	}
	at = 15 * time.Hour
	g.m.phase()
	for at < 24*time.Hour {
		o, ok := nextAt(t, g, &at, 5*time.Second)
		if !ok || observation(o) {
			continue
		}
		if _, steady := g.m.late.quota[o.Volume]; !steady || (o.Action != "v3_op_write" && o.Action != "v3_op_read") {
			t.Fatalf("late operation at %s: %s %s (forced %q), only STEADY's reads and writes", at, o.Action, o.Volume, o.Forced)
		}
	}
	if len(g.m.late.pool) != 0 {
		t.Fatalf("POOL %v in a quiet tail", g.m.late.pool)
	}
	if !g.m.HoldFaults() {
		t.Errorf("faults not held at the end")
	}
	if ws := g.m.OutageWrites(1); len(ws) != 0 {
		t.Errorf("outage writes in the late window: %v", ws)
	}
	for k := 0; k < 4; k++ {
		if p, ok := g.m.KillTarget(fmt.Sprintf("blockvolume:%d", k)); ok {
			t.Errorf("a kill in the late window: %s", p)
		}
	}
	for _, n := range []string{"g1", "g2", "g3"} {
		if _, ok := g.m.HolderOf(op("v3_op_write", n, "lbas", "1")); ok {
			t.Errorf("a kill during an operation on %s", n)
		}
		if f := g.m.AfterStorePause(op("v3_op_snapshot", n, "name", n+"-s1")); len(f) != 0 {
			t.Errorf("a store pause's follow-ups on %s: %v", n, f)
		}
	}
	for _, a := range []string{"v3_op_write", "v3_op_snapshot"} {
		if o, ok := g.m.TargetOp(a); ok {
			t.Errorf("an in-operation fault's %s on %s", a, o.Volume)
		}
	}
	for {
		o, ok := g.Tail()
		if !ok {
			break
		}
		if !observation(o) {
			t.Fatalf("a tail operation in a quiet tail: %s %s (forced %q)", o.Action, o.Volume, o.Forced)
		}
		stepAt(g, at, o)
	}
	for _, o := range g.m.Sweep() {
		if _, steady := g.m.late.quota[o.Volume]; !observation(o) && !(steady && o.Action == "v3_op_read") {
			t.Errorf("a sweep operation in a quiet tail: %s %s", o.Action, o.Volume)
		}
	}
}
