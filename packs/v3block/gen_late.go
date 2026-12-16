package v3block

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"time"
)

// RG's late window, kept by the generator (checkers RG and RG-IDLE). RG
// judges a pool volume's objects series bounded only when its late window
// (its last rgLateWindow after the warm-up) either carried load comparable
// to its early hours (each late hour at least half the early hours' median,
// counted per volume) or held no operation at all on the volume (RG-IDLE,
// net zero growth). A late window between the two is not judged, and the
// run's RG stays UNKNOWN. With the run's clock and planned duration
// (gen_seconds: Clock), the generator keeps every volume in one of the two:
//
//   - the settle hour (the rgSettle before the late phase): only writes and
//     reads are drawn, and no negative, while the owed work drains: every
//     pending pair window is queued at once, then the kept set is chosen
//     (below), every other serving volume is read back and stopped, and the
//     coverage tail runs (its restore, stop and deletes, C2/C3/C7), so none
//     of it lands in the late window. Owed work is never dropped: what is
//     still owed when the late phase opens runs there, and a note names it;
//   - the kept set: the serving volumes whose early hours carried load (a
//     median above zero, from the generator's own hourly counts of its
//     operations on each volume, over the hours RG compares), most loaded
//     first, while their medians add up to at most rgQuotaShare of the run's
//     recent rate (its last two full hours). Each keeps its median as its
//     quota, twice what RG needs;
//   - the late phase (the last rgQuiet of the plan): only writes and reads,
//     drawn on the kept volume furthest behind its quota (its quota times
//     the late phase's elapsed time, less its operations since), and no
//     negative. Every other volume has no operation: stopped volumes are
//     only observed (a read). A late hour where a kept volume fell under
//     half its quota is named in a note;
//   - a delete (drawn, or the tail's) only while its volume is too young
//     for RG to judge its series (rgShortLife: RG judges 8 samples over 2 h
//     after a 1 h warm-up): RG excludes a series with a delete in its late
//     window ("excluded: late delete", RG UNKNOWN), so the generator never
//     deletes a volume whose series RG judges (the count stays 0).
//
// Without a planned duration (gen_ops alone, the seeded pins), or with one
// shorter than rgMinPlan, none of this applies: the run is the run as
// before.
const (
	rgLateWindow = 8 * time.Hour                // checkers RG_LATE_H
	rgQuiet      = rgLateWindow + time.Hour     // the late window, and a margin for the clocks' offset and the run's tail
	rgSettle     = time.Hour                    // the owed work's hour before the late phase
	rgShortLife  = 2*time.Hour + 30*time.Minute // under RG's 1 h warm-up and 2 h span
	rgMinPlan    = 2 * (rgQuiet + rgSettle)     // a plan with as long an early part as its late phase
	rgQuotaShare = 0.8                          // of the recent rate, the kept volumes' quotas together
	rgWarmup     = time.Hour                    // checkers RG_WARMUP_H
	rgQuotaFloor = 12.0                         // a kept volume's least quota, operations an hour
)

// The run's phases, by its clock.
const (
	phNone   = iota // no plan: none of this applies
	phEarly         // the early and middle hours: the run as before
	phSettle        // the settle hour
	phLate          // the late phase
)

// Clock is randomrun.Clocked: the run's elapsed time since its start and
// its planned duration (gen_seconds), given only when the run has one.
func (m *blockModel) Clock(elapsed func() time.Duration, plan time.Duration) {
	if plan < rgMinPlan {
		return // a plan shorter than rgMinPlan is kept as before: no late window
	}
	m.elapsed, m.plan = elapsed, plan
}

// phase is where the run stands; entering the settle hour (or the late
// phase, when one operation spanned the whole settle hour) chooses the kept
// set and queues the settle's work once.
func (m *blockModel) phase() int {
	if m.elapsed == nil || m.plan <= 0 {
		return phNone
	}
	now := m.elapsed()
	ph := phEarly
	switch {
	case now >= m.plan-rgQuiet:
		ph = phLate
	case now >= m.plan-rgQuiet-rgSettle:
		ph = phSettle
	}
	if ph >= phSettle && !m.late.settled {
		m.settleEnter(now)
	}
	if ph == phLate && !m.lateNoted {
		m.lateNoted = true
		m.late.lateStart = now
		m.notes = append(m.notes, fmt.Sprintf("RG late window: from %s of the planned %s, only writes and reads on the kept volumes are drawn, no negatives",
			now.Truncate(time.Second), m.plan))
	}
	return ph
}

// latePhase says the run is in the last rgQuiet of its planned duration.
func (m *blockModel) latePhase() bool { return m.phase() == phLate }

// lateHeld says the settle hour or the late phase withholds ordinary
// operation o: only writes and reads are drawn there.
func (m *blockModel) lateHeld(o GenOp) bool {
	if o.Action == "v3_op_write" || o.Action == "v3_op_read" || m.phase() < phSettle {
		return false
	}
	m.late.held++
	return true
}

// lateNegatives says the settle hour or the late phase draws no negative.
func (m *blockModel) lateNegatives() bool { return m.phase() >= phSettle }

// lateFocus narrows the late phase's ordinary candidates (writes and reads,
// lateHeld) to the kept volume furthest behind its quota that has one; with
// none on a kept volume, the candidates as they are (counted: a note names
// how often).
func (m *blockModel) lateFocus(cs []GenOp) []GenOp {
	if len(cs) == 0 || m.phase() != phLate || len(m.late.quota) == 0 {
		return cs
	}
	since := (m.elapsed() - m.late.lateStart).Hours()
	kept := slices.Clone(m.late.kept)
	behind := func(n string) float64 { q := m.late.quota[n]; return (q*since - float64(m.late.done[n])) / q }
	sort.SliceStable(kept, func(i, j int) bool { return behind(kept[i]) > behind(kept[j]) })
	for _, n := range kept {
		var on []GenOp
		for _, o := range cs {
			if o.Volume == n {
				on = append(on, o)
			}
		}
		if len(on) > 0 {
			return on
		}
	}
	m.late.offKept++
	return cs
}

// settleEnter starts the settle: every pending pair window queued now,
// the kept set chosen, every other serving volume's read-back and stop
// queued (settleNext runs them, then the coverage tail).
func (m *blockModel) settleEnter(now time.Duration) {
	m.late.settled = true
	m.settlePairs(true)
	hour := int(now / time.Hour)
	recent := float64(m.late.total[hour-1]+m.late.total[hour-2]) / 2
	type cand struct {
		n   string
		med float64
	}
	var cs []cand
	serving := 0
	for _, n := range m.order {
		if m.vols[n].state == stServing {
			serving++
		}
	}
	for _, n := range m.order {
		v := m.vols[n]
		if v.state != stServing {
			continue
		}
		if q, ok := m.keepQuota(n, now, rgQuotaShare*recent/float64(serving)); ok {
			cs = append(cs, cand{n, q})
		}
	}
	sort.SliceStable(cs, func(i, j int) bool { return cs[i].med > cs[j].med })
	m.late.quota, m.late.done = map[string]float64{}, map[string]int{}
	sum := 0.0
	for _, c := range cs {
		if len(m.late.kept) > 0 && sum+c.med > rgQuotaShare*recent {
			continue
		}
		sum += c.med
		m.late.kept = append(m.late.kept, c.n)
		m.late.quota[c.n] = c.med
	}
	m.settleStops()
	var q []string
	for _, n := range m.late.kept {
		q = append(q, fmt.Sprintf("%s %.0f/h", n, m.late.quota[n]))
	}
	m.notes = append(m.notes, fmt.Sprintf("RG settle at %s: kept %d volumes (%s), %.0f operations/h of the recent %.0f/h; stopping %d other serving volumes (%s)",
		now.Truncate(time.Second), len(m.late.kept), strings.Join(q, ", "), sum, recent, len(m.late.stopping), strings.Join(m.late.stopping, " ")))
}

// keepQuota is volume n's quota for the late phase, operations an hour,
// and whether it can be kept (its series then comparable): RG's early hours
// are its full hours after its warm-up before its series' midpoint (the
// series taken to end at the plan's end). Those already past count as the
// generator counted its operations; those to come (a young volume's) are
// the settle's and the late phase's, at the quota. The quota is the past
// hours' median, or with none past (its early hours all to come, any
// steady quota compares) share, at least rgQuotaFloor (an hour is never
// left to chance); it is kept when the median over all its early hours,
// past and to come, is above zero.
func (m *blockModel) keepQuota(n string, now time.Duration, share float64) (float64, bool) {
	born := m.late.born[n]
	lo := int(math.Ceil((born + rgWarmup).Hours()))
	hi := int(math.Floor(((born + m.plan) / 2).Hours()))
	past := min(hi, int(now/time.Hour))
	var c []float64
	for h := lo; h < past; h++ {
		c = append(c, float64(m.late.hours[n][h]))
	}
	q := medianOf(c)
	if len(c) == 0 {
		q = share
	}
	q = max(q, rgQuotaFloor)
	for h := max(lo, past); h < hi; h++ {
		c = append(c, q)
	}
	return q, medianOf(c) > 0
}

// medianOf is the median of c (0 for none).
func medianOf(c []float64) float64 {
	if len(c) == 0 {
		return 0
	}
	c = slices.Clone(c)
	slices.Sort(c)
	if len(c)%2 == 1 {
		return c[len(c)/2]
	}
	return (c[len(c)/2-1] + c[len(c)/2]) / 2
}

// settleStops queues, for every serving volume not kept and not yet
// stopping, its dirty blocks' read-back and its stop (as a drawn stop gets
// them: the end sweep reads only serving volumes). A volume that cannot be
// stopped now (fenced, killed, unknown writes, a pending pair) is named in
// a note: it serves on and the sweep reads it.
func (m *blockModel) settleStops() {
	for _, n := range m.order {
		v := m.vols[n]
		if v.state != stServing || m.late.quota[n] > 0 || slices.Contains(m.late.stopping, n) {
			continue
		}
		if !serves(v) || v.unresolved > 0 || m.held(v) {
			if !m.late.unstopped[n] {
				if m.late.unstopped == nil {
					m.late.unstopped = map[string]bool{}
				}
				m.late.unstopped[n] = true
				m.notes = append(m.notes, fmt.Sprintf("RG settle: %s serving, not kept, not stopped now (fenced %t, killed %t, unknown writes %d, pending pair %t)",
					n, v.fenced, v.killed, v.unresolved, m.held(v)))
			}
			continue
		}
		m.late.stopping = append(m.late.stopping, n)
		for _, r := range m.readsOf(v, sortedLBAs(v.dirty), "readback") {
			m.late.queue = append(m.late.queue, r)
		}
		o := op("v3_op_stop", n)
		o = m.row(o, m.ordinaryRow(o))
		o.Forced = "settle"
		m.late.queue = append(m.late.queue, o)
	}
}

// settleNext is the settle's next owed step (Due, after the owed
// operations and the pair windows): the queued read-backs and stops, then
// the coverage tail run early (its restore, stop, deletes and their
// observations), then the stops of any serving volume not kept that came
// since. Each step still valid when it comes; one that is not is named.
func (m *blockModel) settleNext() (GenOp, bool) {
	if m.phase() < phSettle {
		return GenOp{}, false
	}
	for {
		for len(m.late.queue) > 0 {
			o := m.late.queue[0]
			m.late.queue = m.late.queue[1:]
			if v := m.vols[o.Volume]; v != nil && serves(v) && (o.Action != "v3_op_stop" || (v.unresolved == 0 && !m.held(v))) {
				return o, true
			}
			m.notes = append(m.notes, fmt.Sprintf("RG settle: %s %s no longer runs (state %s)", o.Action, o.Volume, m.vols[o.Volume].state))
		}
		if m.late.earlyTail == 0 {
			m.late.inSettle = true
			o, ok := m.Tail()
			m.late.inSettle = false
			if ok {
				return o, true
			}
			m.late.earlyTail = 1
		}
		if m.settleStops(); len(m.late.queue) == 0 {
			break
		}
	}
	// Nothing to draw (no serving volume that is neither fenced nor
	// killed): an observation of the first volume kept, or else of the
	// pool's first, a read, so the run goes on to its planned end instead
	// of ending with its pool exhausted.
	for _, n := range m.order {
		if serves(m.vols[n]) {
			return GenOp{}, false
		}
	}
	n := m.order[0]
	if len(m.late.kept) > 0 {
		n = m.late.kept[0]
	}
	m.late.looks++
	return forced(m.Observe(n), "rg-wait"), true
}

// quiet says volume n may be deleted now: no run clock, or too young for
// RG to judge its series (a volume the generator never operated on has no
// series it made).
func (m *blockModel) quiet(n string) bool {
	if m.elapsed == nil || m.plan <= 0 {
		return true
	}
	born, ok := m.late.born[n]
	return !ok || m.elapsed()-born < rgShortLife
}

// lateLearn counts each operation on the volumes it names: its time (the
// last and the first, its birth as the run's clock saw it), its hour's
// count on its own volume (RG counts an invoke's load on the volume it
// names), and in the late phase its count against its volume's quota. An
// owed operation that is not a write, a read or an observation, run in
// the late phase, is named in a note. An observation is a read: not an
// operation on the volume's store, and not an invoke.
func (m *blockModel) lateLearn(o GenOp) {
	if m.elapsed == nil || m.plan <= 0 || o.Action == "v3_op_observe" {
		return
	}
	if m.late.lastOp == nil {
		m.late.lastOp, m.late.born = map[string]time.Duration{}, map[string]time.Duration{}
		m.late.hours, m.late.total = map[string]map[int]int{}, map[int]int{}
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
	h := int(now / time.Hour)
	if m.late.hours[o.Volume] == nil {
		m.late.hours[o.Volume] = map[int]int{}
	}
	m.late.hours[o.Volume][h]++
	m.late.total[h]++
	if m.phase() != phLate {
		return
	}
	if _, ok := m.late.quota[o.Volume]; ok {
		m.late.done[o.Volume]++
	}
	if o.Forced != "" && o.Action != "v3_op_write" && o.Action != "v3_op_read" {
		m.late.owed++
		if m.late.owed <= 5 {
			m.notes = append(m.notes, fmt.Sprintf("RG late window: owed %s %s (forced %s) ran in the late phase, at %s", o.Action, o.Volume, o.Forced, now.Truncate(time.Second)))
		}
	}
}

// lateState is the late window's bookkeeping.
type lateState struct {
	lastOp, born  map[string]time.Duration
	hours         map[string]map[int]int // operations on each volume, by the run's hour
	total         map[int]int            // operations, by the run's hour
	held          int                    // ordinary candidates the settle hour or the late phase withheld
	quietHeld     int                    // deletes withheld: their volume old enough for RG to judge
	settled       bool                   // the settle entered (settleEnter)
	kept          []string               // the kept set, most loaded first
	quota         map[string]float64     // each kept volume's quota, operations an hour
	done          map[string]int         // each kept volume's operations in the late phase
	lateStart     time.Duration
	stopping      []string        // serving volumes the settle stops
	unstopped     map[string]bool // serving volumes not kept the settle could not stop
	queue         []GenOp         // the settle's read-backs and stops
	earlyTail     int             // 0: the coverage tail not run yet; 1: run in the settle
	tailQuietHeld int             // tail deletes withheld: their volume old enough for RG to judge
	offKept       int             // late draws with no candidate on a kept volume
	looks         int             // settle and late draws with no candidate at all: an observation instead
	owed          int             // owed operations (not writes, reads, observations) run in the late phase
	outSeen       map[string]bool // volumes out of the run the tail already observed
	inSettle      bool            // the settle is running the coverage tail now
	endTail       bool            // the run's own tail began (after the settle's)
}

// tailQuiet is quiet for the coverage tail's deletes, counting the ones it
// withholds (a note names how many).
func (m *blockModel) tailQuiet(n string) bool {
	if m.quiet(n) {
		return true
	}
	m.late.tailQuietHeld++
	return false
}

// lateNotes are the late window's coverage notes, with each kept volume's
// late hours under half its quota.
func (m *blockModel) lateNotes() []string {
	if m.elapsed == nil || m.plan <= 0 {
		return nil
	}
	out := []string{fmt.Sprintf("RG late window: an ordinary candidate withheld %d times in the settle and late phase, a delete %d times (the tail's %d) while its volume was old enough for RG to judge (%s); %d late draws with no candidate on a kept volume, %d with none at all (an observation instead); %d owed operations in the late phase",
		m.late.held, m.late.quietHeld, m.late.tailQuietHeld, rgShortLife, m.late.offKept, m.late.looks, m.late.owed)}
	if !m.lateNoted {
		return out
	}
	end := m.elapsed()
	for _, n := range m.late.kept {
		q := m.late.quota[n]
		for h := int(math.Ceil(m.late.lateStart.Hours())); float64(h+1) <= end.Hours(); h++ {
			if c := m.late.hours[n][h]; float64(c) < q/2 {
				out = append(out, fmt.Sprintf("RG quota unmet: %s had %d operations in hour %d, under half its quota %.0f/h", n, c, h, q))
			}
		}
	}
	return out
}
