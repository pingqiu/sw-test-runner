package v3block

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// RG's late window, kept by the generator (checkers RG and RG-IDLE). RG
// judges a volume's objects series bounded only when its late window (its
// last rgLateWindow after the warm-up) either carried load comparable to its
// early hours (each late hour at least half the early hours' median, counted
// per volume) or held no operation at all on the volume (RG-IDLE, net zero
// growth). With the run's clock and planned duration (gen_seconds: Clock),
// the generator splits the run's volumes at the late window's start into
// three named sets (the manifest: a note, "RG manifest: {...}"):
//
//   - IDLE: every volume with a series then (any state but unborn, bound
//     or deleted) not in STEADY. No operation of any kind on it to the run's
//     end: RG-IDLE judges it. Only observations (reads of its state, never
//     an operation on it, as RG-IDLE counts them).
//   - STEADY: at least rgMinSteady volumes, chosen at the settle's start,
//     that only receive reads and writes, each at its own early rate
//     (computed once and printed): RG's slope rule judges them comparable,
//     the only place a per-volume objects leak per write is judged under
//     load. Their rates together are at most rgBudgetShare of the run's
//     recent rate (the budget, printed).
//   - POOL: every other late operation (topology, snapshot, delete,
//     including the coverage tail's, and every fault) targets only volumes
//     created in the late window from rgPoolLead before the planned end:
//     young to the run's end by construction (rgShortLife, under RG's 1 h
//     warm-up and 2 h span), so RG never judges them.
//
// Rates count generator operations: the gen_step records naming the volume
// (observations excluded), by the history's clock, in hours from the run's
// first such gen_step (the origin). A STEADY volume's early rate is the
// median of its counts over its full hours after its warm-up (rgWarmup
// after its first gen_step) before the settle hour, at least
// rgMinEarlyHours of them; in each late hour (anchored at the late window's start) it
// receives exactly its rate's share (floor(rate*(k+1)) - floor(rate*k)),
// only rgGuard inside the hour, so no operation lands across an hour.
//
// The run's phases, by its clock: the early hours as before; the settle
// hour (the rgSettle before the late window): writes and reads only, no
// negative, while the owed work drains (every pending pair window queued at
// once, every volume not STEADY read back and stopped, the coverage tail
// run early); its last rgClose only STEADY reads and writes, and faults
// confined to POOL (none yet), so nothing on an IDLE volume runs across the
// late window's start; the late window: STEADY paced, POOL from rgPoolLead
// before the end. With nothing to draw the run waits (randomrun.Pacer)
// instead of ending.
//
// A delete (drawn, or the tail's) runs only while its volume is too young
// for RG to judge its series, checked when the delete is chosen: RG
// excludes a judged series with a delete in its late window, so the count
// stays 0.
//
// Without a planned duration (gen_ops alone, the seeded pins), or with one
// shorter than rgMinPlan, none of this applies: the run is the run as
// before.
const (
	rgLateWindow = 8 * time.Hour                // checkers RG_LATE_H
	rgQuiet      = rgLateWindow + time.Hour     // the late window, and a margin for the clocks' offset
	rgSettle     = time.Hour                    // the owed work's hour before the late window
	rgShortLife  = 2*time.Hour + 30*time.Minute // under RG's 1 h warm-up and 2 h span
	rgPoolLead   = 2 * time.Hour                // POOL creates from this before the planned end (not in a quiet tail)
	// rgQuietTail: the late window is a quiet tail: only STEADY's paced
	// reads and writes, no POOL, and the run starts no fault from the
	// settle on (HoldFaults). A fault on the shared store backend reaches
	// every volume, so no late fault can be confined to POOL; the late
	// window's operations other than STEADY's are a later soak's.
	rgQuietTail     = true
	rgClose         = 5 * time.Minute          // the settle's last minutes: STEADY only, faults on POOL only
	rgGuard         = time.Minute              // STEADY operations only this far inside each late hour
	rgMinPlan       = 2 * (rgQuiet + rgSettle) // a plan with as long an early part as its late phase
	rgBudgetShare   = 0.8                      // of the recent rate, the STEADY rates together
	rgWarmup        = time.Hour                // checkers RG_WARMUP_H
	rgPaceMax       = time.Minute              // the longest wait with nothing to draw
	rgMinSteady     = 2                        // STEADY volumes
	rgKeepers       = 3                        // volumes kept serving before the settle: STEADY's candidates
	rgMinEarlyHours = 2                        // full early hours a STEADY volume's rate is a median of
)

// The run's phases, by its clock.
const (
	phNone   = iota // no plan: none of this applies
	phEarly         // the early and middle hours: the run as before
	phSettle        // the settle hour
	phLate          // the late window
)

// Clock is randomrun.Clocked: the run's elapsed time since its start and
// its planned duration (gen_seconds), given only when the run has one.
func (m *blockModel) Clock(elapsed func() time.Duration, plan time.Duration) {
	if plan < rgMinPlan {
		return // a plan shorter than rgMinPlan is kept as before: no late window
	}
	m.elapsed, m.plan = elapsed, plan
}

// phase is where the run stands; entering the settle hour chooses STEADY
// and queues the settle's work, entering the late window freezes the sets.
func (m *blockModel) phase() int {
	ph := m.phaseNow()
	if ph == phNone {
		return ph
	}
	now := m.elapsed()
	if ph >= phSettle && !m.late.settled {
		m.settleEnter(now)
	}
	if ph == phLate && !m.late.frozen {
		m.freeze(now)
	}
	return ph
}

// phaseNow is the run's phase on its clock, with no step: Learn asks it
// (lateKeep, lateLearn), between an operation's step and the feed of its
// gen_step, when the settle must not count yet; the draw (Due, Next, Pace,
// the faults' targets) steps through phase.
func (m *blockModel) phaseNow() int {
	if m.elapsed == nil || m.plan <= 0 {
		return phNone
	}
	switch now := m.elapsed(); {
	case now >= m.plan-rgQuiet:
		return phLate
	case now >= m.plan-rgQuiet-rgSettle:
		return phSettle
	}
	return phEarly
}

// latePhase says the run is in its late window.
func (m *blockModel) latePhase() bool { return m.phase() == phLate }

// scoped says the late window's scope holds now: the late window, or the
// settle's last rgClose (STEADY only; faults on POOL only).
func (m *blockModel) scoped() bool {
	ph := m.phase()
	return ph == phLate || (ph == phSettle && m.elapsed() >= m.plan-rgQuiet-rgClose)
}

// lateOrigin notes the run's clock at its first operation (Due is asked
// just before it; a gen_step fed with no Due before, a test's, at once): the
// origin's elapsed time, e0, which maps the run's clock to the history's
// (the first gen_step's mono_ns).
func (m *blockModel) lateOrigin() {
	if m.elapsed != nil && m.plan > 0 && !m.late.e0Set {
		m.late.e0, m.late.e0Set = m.elapsed(), true
	}
}

// lateHeld says ordinary operation o is not drawn now: in the settle hour
// only writes and reads; in its last rgClose and the late window only what
// lateDrawable allows. A held one is counted.
func (m *blockModel) lateHeld(o GenOp) bool {
	ph := m.phase()
	if ph < phSettle {
		if slices.Contains(m.late.keepers, o.Volume) {
			switch o.Action {
			case "v3_op_stop", "v3_op_move", "v3_op_delete", "v3_op_release":
				m.late.keeperHeld++
				return true
			}
			// A negative answered unknown takes its volume out of the run.
			if o.Negative != "" {
				m.late.keeperHeld++
				return true
			}
		}
		return false
	}
	if m.scoped() {
		if m.lateDrawable(o) {
			return false
		}
	} else if o.Action == "v3_op_write" || o.Action == "v3_op_read" {
		return false
	}
	m.late.held++
	return true
}

// lateDrawable: in scope, a write or read on a STEADY volume (paced by
// lateFocus), or, in the late window from rgPoolLead before the end, a
// create of a fresh name (a POOL birth) or an operation on POOL volumes only
// (never a restore or release: they name a second volume).
func (m *blockModel) lateDrawable(o GenOp) bool {
	if _, ok := m.late.quota[o.Volume]; ok {
		return o.Action == "v3_op_write" || o.Action == "v3_op_read"
	}
	if rgQuietTail || !m.late.frozen || m.elapsed() < m.poolFrom() {
		return false
	}
	if o.Action == "v3_op_create" {
		return m.fresh(o.Volume)
	}
	return m.inPool(o)
}

// poolFrom is the run's clock from which POOL volumes are created.
func (m *blockModel) poolFrom() time.Duration { return m.plan - rgPoolLead }

// HoldFaults (randomrun.FaultHolder): in a quiet tail the run starts no
// fault from the settle on, so a holder killed before it is restarted
// before the late window and nothing of a fault reaches the late window.
func (m *blockModel) HoldFaults() bool { return rgQuietTail && m.phaseNow() >= phSettle }

// fresh says n can be born into POOL: unborn, in no set.
func (m *blockModel) fresh(n string) bool {
	v := m.vols[n]
	_, kept := m.late.quota[n]
	return v != nil && v.state == stUnborn && !m.late.idle[n] && !kept && m.late.pool[n] == 0
}

// inPool says o acts on POOL volumes only (its volume and any target it
// names), and names no second volume a restore or a release would.
func (m *blockModel) inPool(o GenOp) bool {
	if o.Action == "v3_op_restore" || o.Action == "v3_op_release" {
		return false
	}
	for _, n := range []string{o.Volume, o.Params["target_volume"], o.Params["target"]} {
		if n != "" && m.late.pool[n] == 0 {
			return false
		}
	}
	return o.Volume != ""
}

// observation says o is an observation (no operation on a volume's store).
func observation(o GenOp) bool {
	return o.Action == "v3_op_observe" || o.Action == "v3_op_healthy" || o.Action == "v3_op_cut_look"
}

// lateOut says forced operation o (due, a pair window's, the tail's) is
// out of the late window's scope now: not an observation, and not on POOL
// volumes only. It is withheld and counted (a note names the first ones).
func (m *blockModel) lateOut(o GenOp) bool {
	if !m.scoped() || observation(o) || (m.late.frozen && m.inPool(o)) {
		return false
	}
	m.late.outHeld++
	if m.late.outHeld <= 5 {
		m.notes = append(m.notes, fmt.Sprintf("RG late window: %s %s (forced %s) withheld: out of scope at %s", o.Action, o.Volume, o.Forced, m.elapsed().Truncate(time.Second)))
	}
	return true
}

// lateNegatives says the settle hour or the late window draws no negative.
func (m *blockModel) lateNegatives() bool { return m.phase() >= phSettle }

// lateFocus narrows the ordinary candidates in scope: a STEADY volume
// owed operations in this late hour first (the first such with a read or
// write to offer, in order; one without is counted), then POOL's; in the
// settle's last rgClose, STEADY's. None: nothing is drawn and the run waits
// (Pace).
func (m *blockModel) lateFocus(cs []GenOp) []GenOp {
	if len(cs) == 0 || !m.scoped() {
		return cs
	}
	var steady, pool []GenOp
	for _, o := range cs {
		if _, ok := m.late.quota[o.Volume]; ok {
			steady = append(steady, o)
		} else if m.lateDrawable(o) {
			pool = append(pool, o)
		}
	}
	if !m.late.frozen {
		return steady // the settle's last minutes: STEADY reads and writes, uncounted
	}
	for _, n := range m.steadyDue() {
		var on []GenOp
		for _, o := range steady {
			if o.Volume == n {
				on = append(on, o)
			}
		}
		if len(on) > 0 {
			return on
		}
		m.late.steadyNoCand++
	}
	return pool
}

// lateHour is the late window's hour now (0 at its start) and the time
// into it, on the run's clock.
func (m *blockModel) lateHour() (int, time.Duration) {
	off := m.elapsed() - (m.plan - rgQuiet)
	return int(off / time.Hour), off % time.Hour
}

// steadyTarget is STEADY volume n's operations in late hour k: its rate's
// share of that hour (floor(rate*(k+1)) - floor(rate*k)).
func (m *blockModel) steadyTarget(n string, k int) int {
	q := m.late.quota[n]
	return int(math.Floor(q*float64(k+1))) - int(math.Floor(q*float64(k)))
}

// steadyDue are the STEADY volumes (in order) owed an operation in this
// late hour, only rgGuard inside the hour.
func (m *blockModel) steadyDue() []string {
	k, in := m.lateHour()
	if in < rgGuard || in >= time.Hour-rgGuard {
		return nil
	}
	var due []string
	for _, n := range m.late.kept {
		if m.late.done[n][k] < m.steadyTarget(n, k) {
			due = append(due, n)
		}
	}
	return due
}

// Pace is randomrun.Pacer: in the settle hour or the late window, with
// nothing to draw, the wait before something can be: the next STEADY
// instant (rgGuard into the next late hour), POOL's start, at most
// rgPaceMax, never past the planned end. Before the settle, none: the run
// ends as before.
func (m *blockModel) Pace() (time.Duration, bool) {
	if m.phase() < phSettle {
		return 0, false
	}
	now := m.elapsed()
	if now >= m.plan {
		return 0, false
	}
	d := rgPaceMax
	if m.late.frozen {
		k, in := m.lateHour()
		next := time.Duration(k+1)*time.Hour + rgGuard - (now - (m.plan - rgQuiet))
		if in < rgGuard {
			next = rgGuard - in
		}
		d = min(d, next)
		if now < m.poolFrom() {
			d = min(d, m.poolFrom()-now)
		}
	}
	d = max(min(d, m.plan-now), time.Second)
	m.late.waits++
	m.late.waited += d
	return d, true
}

// settleEnter starts the settle: every pending pair window queued now,
// STEADY chosen, every other serving volume's read-back and stop queued
// (settleNext runs them, then the coverage tail).
func (m *blockModel) settleEnter(now time.Duration) {
	m.late.settled = true
	m.late.quota, m.late.done, m.late.early = map[string]float64{}, map[string]map[int]int{}, map[string][]int{}
	m.settlePairs(true)
	hs := m.settleHour()
	m.late.recent = float64(m.late.total[hs-1]+m.late.total[hs-2]) / 2
	// The budget exactly, in tenths: 0.8 of the mean of two counts is
	// 0.4 of their sum.
	m.late.budgetTenths = 4 * (m.late.total[hs-1] + m.late.total[hs-2])
	m.late.budget = float64(m.late.budgetTenths) / 10
	type cand struct {
		n    string
		rate float64
	}
	var cs []cand
	for _, n := range m.order {
		v := m.vols[n]
		if !(serves(v) || m.restartable(v)) || v.unresolved > 0 || m.held(v) {
			continue
		}
		first, ok := m.late.first[n]
		if !ok {
			continue
		}
		lo := int(math.Ceil((first + rgWarmup).Hours()))
		if hs-lo < rgMinEarlyHours {
			continue
		}
		var c []float64
		var raw []int
		for h := lo; h < hs; h++ {
			c = append(c, float64(m.late.hours[n][h]))
			raw = append(raw, m.late.hours[n][h])
		}
		if r := medianOf(c); r > 0 {
			cs = append(cs, cand{n, r})
			m.late.early[n] = append([]int{lo, hs}, raw...)
		}
	}
	pick := func(desc bool) []cand {
		s := slices.Clone(cs)
		sort.SliceStable(s, func(i, j int) bool {
			if desc {
				return s[i].rate > s[j].rate
			}
			return s[i].rate < s[j].rate
		})
		var out []cand
		sum := 0.0
		for _, c := range s {
			if int(math.Round((sum+c.rate)*10)) <= m.late.budgetTenths {
				sum += c.rate
				out = append(out, c)
			}
		}
		return out
	}
	kept := pick(true)
	if len(kept) < rgMinSteady {
		if alt := pick(false); len(alt) > len(kept) {
			kept = alt
		}
	}
	sum := 0.0
	var starts []GenOp
	for _, c := range kept {
		if v := m.vols[c.n]; m.restartable(v) {
			o := op("v3_op_attach", c.n, "host", strconv.Itoa(v.host))
			o = m.row(o, m.ordinaryRow(o))
			o.Forced = "settle"
			starts = append(starts, o)
		}
		m.late.kept = append(m.late.kept, c.n)
		m.late.quota[c.n] = c.rate
		m.late.done[c.n] = map[int]int{}
		sum += c.rate
	}
	for n := range m.late.early {
		if _, ok := m.late.quota[n]; !ok {
			delete(m.late.early, n)
		}
	}
	m.late.queue = append(starts, m.late.queue...)
	m.settleStops()
	var q []string
	for _, n := range m.late.kept {
		q = append(q, fmt.Sprintf("%s %g/h", n, m.late.quota[n]))
	}
	m.notes = append(m.notes, fmt.Sprintf("RG settle at %s: STEADY %d volumes (%s), %g operations/h of the budget %g/h (%g x the recent %g/h, %d candidates); stopping %d other serving volumes (%s)",
		now.Truncate(time.Second), len(m.late.kept), strings.Join(q, ", "), sum, m.late.budget, rgBudgetShare, m.late.recent, len(cs), len(m.late.stopping), strings.Join(m.late.stopping, " ")))
	m.notes = append(m.notes, fmt.Sprintf("RG settle: kept serving before it %v (a stop, move, delete, release or negative held off them %d times)", m.late.keepers, m.late.keeperHeld))
	if len(m.late.kept) < rgMinSteady {
		m.notes = append(m.notes, fmt.Sprintf("RG STEADY unmet: %d volumes fit the budget %g/h, under %d: RG judges no comparable series under load", len(m.late.kept), m.late.budget, rgMinSteady))
	}
}

// settleHour is the settle hour's index in the history's hours (from the
// origin): the early hours are the full ones before it.
func (m *blockModel) settleHour() int {
	return int((m.plan - rgQuiet - rgSettle - m.late.e0) / time.Hour)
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

// restartable says a moved volume can be started on its new host (an
// attach there): one that served early, out of service at the settle, can be
// STEADY, started in the settle.
func (m *blockModel) restartable(v *genVol) bool {
	return v.state == stMoved && !v.held[v.host] && !v.noStart && !v.killed
}

// settleStops queues, for every serving volume not STEADY and not yet
// stopping, its dirty blocks' read-back and its stop (as a drawn stop gets
// them). A volume that cannot be stopped now (fenced, killed, unknown
// writes, a pending pair) is named in a note.
func (m *blockModel) settleStops() {
	for _, n := range m.order {
		v := m.vols[n]
		if _, kept := m.late.quota[n]; v.state != stServing || kept || slices.Contains(m.late.stopping, n) {
			continue
		}
		if !serves(v) || v.unresolved > 0 || m.held(v) {
			if !m.late.unstopped[n] {
				if m.late.unstopped == nil {
					m.late.unstopped = map[string]bool{}
				}
				m.late.unstopped[n] = true
				m.notes = append(m.notes, fmt.Sprintf("RG settle: %s serving, not STEADY, not stopped now (fenced %t, killed %t, unknown writes %d, pending pair %t)",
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
// operations and the pair windows), before its last rgClose: the queued
// read-backs and stops, then the coverage tail run early, then the stops of
// any serving volume not STEADY that came since.
func (m *blockModel) settleNext() (GenOp, bool) {
	if m.phase() != phSettle || m.scoped() {
		return GenOp{}, false
	}
	for {
		for len(m.late.queue) > 0 {
			o := m.late.queue[0]
			m.late.queue = m.late.queue[1:]
			if v := m.vols[o.Volume]; v != nil && (serves(v) || o.Action == "v3_op_attach" && m.restartable(v)) && (o.Action != "v3_op_stop" || (v.unresolved == 0 && !m.held(v))) {
				return o, true
			}
			m.notes = append(m.notes, fmt.Sprintf("RG settle: %s %s no longer runs (state %s)", o.Action, o.Volume, m.vols[o.Volume].state))
		}
		if m.late.earlyTail == 0 {
			m.late.inSettle = true
			o, ok := m.tailOps()
			m.late.inSettle = false
			if ok {
				return o, true
			}
			m.late.earlyTail = 1
		}
		if m.settleStops(); len(m.late.queue) == 0 {
			return GenOp{}, false
		}
	}
}

// freeze starts the late window: IDLE is every volume with a series (any
// state but unborn, bound by a refused restore, or deleted) not STEADY; what
// the settle left queued is named and dropped (it would act on IDLE).
func (m *blockModel) freeze(now time.Duration) {
	m.late.frozen = true
	m.late.idle, m.late.pool = map[string]bool{}, map[string]time.Duration{}
	for _, n := range m.order {
		v := m.vols[n]
		if _, kept := m.late.quota[n]; !kept && v.state != stUnborn && v.state != stBound && v.state != stDeleted {
			m.late.idle[n] = true
		}
	}
	for _, o := range m.late.queue {
		m.notes = append(m.notes, fmt.Sprintf("RG freeze: the settle's %s %s not run (IDLE from the late window)", o.Action, o.Volume))
	}
	m.late.queue = nil
	m.notes = append(m.notes, fmt.Sprintf("RG late window: from %s of the planned %s: IDLE %d volumes, STEADY %d paced, POOL from %s",
		(m.plan-rgQuiet).Truncate(time.Second), m.plan, len(m.late.idle), len(m.late.kept), m.poolFrom()))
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

// lateLearn notes each operation's volumes (their first and last operation
// on the run's clock: a delete's age), a POOL birth (a create answered ok in
// the late window), and an owed operation that is not a write, a read or an
// observation, run in scope, in a note.
func (m *blockModel) lateLearn(o GenOp, outcome string) {
	if m.elapsed == nil || m.plan <= 0 || observation(o) {
		return
	}
	if m.late.lastOp == nil {
		m.late.lastOp, m.late.born = map[string]time.Duration{}, map[string]time.Duration{}
	}
	now := m.elapsed()
	m.keeperLearn(o, outcome)
	for _, n := range []string{o.Volume, o.Params["target_volume"]} {
		if n == "" {
			continue
		}
		m.late.lastOp[n] = now
		if _, ok := m.late.born[n]; !ok {
			m.late.born[n] = now
		}
	}
	if m.late.frozen && o.Action == "v3_op_create" && outcome == tr.OutcomeOK && m.late.pool[o.Volume] == 0 && !m.late.idle[o.Volume] {
		m.late.pool[o.Volume] = now
		m.late.poolOrder = append(m.late.poolOrder, o.Volume)
	}
	if ph := m.phaseNow(); (ph == phLate || ph == phSettle && now >= m.plan-rgQuiet-rgClose) && o.Forced != "" && o.Action != "v3_op_write" && o.Action != "v3_op_read" && !m.inPool(o) {
		m.late.owed++
		if m.late.owed <= 5 {
			m.notes = append(m.notes, fmt.Sprintf("RG late window: owed %s %s (forced %s) ran in scope, at %s", o.Action, o.Volume, o.Forced, now.Truncate(time.Second)))
		}
	}
}

// keeperNext keeps rgKeepers volumes serving before the settle, so that
// STEADY has candidates with early hours under the soak's mix (a create is
// rare there): from the run's start, the first unborn names are created
// and attached (forced "keeper"), and no stop, move, delete, release or
// negative is drawn on them (lateHeld); other volumes take every
// operation. A keeper out of the run all the same (an unknown answer, a
// refused create or attach) is replaced while a new one would still have
// its warm-up and rgMinEarlyHours before the settle.
func (m *blockModel) keeperNext() (GenOp, bool) {
	if m.phaseNow() != phEarly {
		return GenOp{}, false
	}
	if m.late.keeperTried == nil {
		m.late.keeperTried = map[string]bool{}
	}
	m.late.keepers = slices.DeleteFunc(m.late.keepers, func(n string) bool {
		st := m.vols[n].state
		return st != stServing && st != stCreated && st != stUnborn
	})
	room := m.elapsed()+rgWarmup+time.Duration(rgMinEarlyHours+1)*time.Hour < m.plan-rgQuiet-rgSettle
	for len(m.late.keepers) < rgKeepers && room {
		n := m.firstName(func(v *genVol) bool {
			return v.state == stUnborn && !m.late.keeperTried[v.name] && !slices.Contains(m.late.keepers, v.name)
		})
		if n == "" {
			break
		}
		m.late.keepers = append(m.late.keepers, n)
	}
	for _, n := range m.late.keepers {
		v := m.vols[n]
		var o GenOp
		switch {
		case v.state == stUnborn && !m.late.keeperTried[n]:
			o = op("v3_op_create", n)
		case v.state == stCreated && !v.held[v.host] && !m.late.keeperTried[n]:
			o = op("v3_op_attach", n, "host", strconv.Itoa(v.host))
		default:
			continue
		}
		o = m.row(o, m.ordinaryRow(o))
		o.Forced = "keeper"
		return o, true
	}
	return GenOp{}, false
}

// keeperLearn: a keeper's create or attach not answered ok is not proposed
// again; the keeper leaves (keeperNext) unless it serves.
func (m *blockModel) keeperLearn(o GenOp, outcome string) {
	if o.Forced == "keeper" && outcome != tr.OutcomeOK {
		m.late.keeperTried[o.Volume] = true
		m.late.keepers = slices.DeleteFunc(m.late.keepers, func(n string) bool { return n == o.Volume && m.vols[n].state != stServing })
	}
}

// lateStep counts a gen_step record (the history's operation, as the
// run's checkers and the late window's receipt see it): on its volume, in
// its hour from the origin (the first gen_step), and on a STEADY volume in
// its late hour. Observations are not counted.
func (m *blockModel) lateStep(r tr.HistoryRecord) {
	if m.elapsed == nil || m.plan <= 0 {
		return
	}
	if a, _ := r.Result["action"].(string); a == "v3_op_observe" || a == "v3_op_healthy" || a == "v3_op_cut_look" {
		return
	}
	if !m.late.originSet {
		m.lateOrigin()
		m.late.origin, m.late.originSet = r.MonoNs, true
	}
	if m.late.hours == nil {
		m.late.hours, m.late.total = map[string]map[int]int{}, map[int]int{}
	}
	t := time.Duration(r.MonoNs - m.late.origin)
	h := int(t / time.Hour)
	if r.Volume != "" {
		if m.late.hours[r.Volume] == nil {
			m.late.hours[r.Volume] = map[int]int{}
			if m.late.first == nil {
				m.late.first = map[string]time.Duration{}
			}
			m.late.first[r.Volume] = t
		}
		m.late.hours[r.Volume][h]++
	}
	m.late.total[h]++
	if !m.late.frozen {
		return
	}
	if late := t - (m.plan - rgQuiet - m.late.e0); late >= 0 {
		if done, ok := m.late.done[r.Volume]; ok {
			done[int(late/time.Hour)]++
		}
	}
}

// lateState is the late window's bookkeeping.
type lateState struct {
	lastOp, born  map[string]time.Duration
	hours         map[string]map[int]int   // gen_steps on each volume, by the history's hour from the origin
	first         map[string]time.Duration // each volume's first gen_step, from the origin
	total         map[int]int              // gen_steps, by the history's hour from the origin
	origin        int64                    // the first gen_step's mono_ns
	originSet     bool
	e0            time.Duration // the run's clock at its first operation (the origin)
	e0Set         bool
	held          int  // ordinary candidates the settle or the late window withheld
	outHeld       int  // forced operations withheld: out of scope
	quietHeld     int  // deletes withheld: their volume old enough for RG to judge
	settled       bool // the settle entered (settleEnter)
	frozen        bool // the late window entered (freeze)
	kept          []string
	quota         map[string]float64     // STEADY: each volume's rate, operations an hour
	early         map[string][]int       // STEADY: [first hour, settle hour, counts...] of its early rate
	done          map[string]map[int]int // STEADY: gen_steps in each late hour
	recent        float64                // the run's operations an hour, its two full hours before the settle
	budget        float64
	budgetTenths  int             // the budget exactly, in tenths of an operation an hour
	keepers       []string        // volumes kept serving before the settle (keeperNext)
	keeperTried   map[string]bool // a keeper's create or attach not answered ok
	keeperHeld    int             // draws held off a keeper
	faultHeld     int             // a store pause's follow-ups held off a volume out of scope
	idle          map[string]bool
	pool          map[string]time.Duration // POOL: each volume's birth on the run's clock
	poolOrder     []string
	stopping      []string        // serving volumes the settle stops
	unstopped     map[string]bool // serving volumes not STEADY the settle could not stop
	queue         []GenOp         // the settle's read-backs and stops
	earlyTail     int             // 0: the coverage tail not run yet; 1: run in the settle
	tailQuietHeld int             // tail deletes withheld: their volume old enough for RG to judge
	tailHeld      int             // tail operations withheld: out of scope
	steadyNoCand  int             // STEADY owed an operation with no read or write to offer
	waits         int             // waits with nothing to draw (Pace)
	waited        time.Duration
	owed          int             // owed operations run in scope off POOL
	outageSkipped int             // master outages skipped in scope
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

// tailScope says the coverage tail may act on volume n: out of scope, or a
// POOL volume.
func (m *blockModel) tailScope(n string) bool { return !m.scoped() || m.late.pool[n] != 0 }

// Tail is the coverage tail (tailOps); in scope, each operation off POOL
// (not an observation) is withheld and counted, and the next asked for.
func (m *blockModel) Tail() (GenOp, bool) {
	for range 1000 {
		o, ok := m.tailOps()
		if !ok || !m.scoped() || observation(o) || (m.late.frozen && m.inPool(o)) {
			return o, ok
		}
		m.late.tailHeld++
		if m.late.tailHeld <= 5 {
			m.notes = append(m.notes, fmt.Sprintf("RG late window: the tail's %s %s withheld: out of scope", o.Action, o.Volume))
		}
	}
	return GenOp{}, false
}

// lateManifest is the late window's manifest (a note, JSON): the sets,
// STEADY's rates and their early evidence, the budget, and the clock's
// anchors as offsets from the origin (the first gen_step's mono_ns).
func (m *blockModel) lateManifest() string {
	steady := map[string]any{}
	for _, n := range m.late.kept {
		e := m.late.early[n]
		steady[n] = map[string]any{"rate": fmt.Sprintf("%g", m.late.quota[n]), "early_hours": e[:2], "early_counts": e[2:]}
	}
	idle := []string{}
	for _, n := range m.order {
		if m.late.idle[n] {
			idle = append(idle, n)
		}
	}
	at := func(d time.Duration) int64 { return int64(d - m.late.e0) }
	b, _ := json.Marshal(map[string]any{
		"unit":                "gen_step records naming the volume, observations excluded",
		"origin":              "the run's first gen_step (mono_ns)",
		"settle_start_ns":     at(m.plan - rgQuiet - rgSettle),
		"late_start_ns":       at(m.plan - rgQuiet),
		"pool_from_ns":        at(m.poolFrom()),
		"tail":                map[bool]string{true: "quiet", false: "pool"}[rgQuietTail],
		"planned_end_ns":      at(m.plan),
		"recent_per_h":        fmt.Sprintf("%g", m.late.recent),
		"budget_per_h":        fmt.Sprintf("%d.%d", m.late.budgetTenths/10, m.late.budgetTenths%10),
		"idle":                idle,
		"steady":              steady,
		"pool":                append([]string{}, m.late.poolOrder...),
		"short_life_ns":       int64(rgShortLife),
		"guard_ns":            int64(rgGuard),
		"early_hours_meaning": "[first, settle): full hours from the origin, first = ceil(first operation + 1 h)",
	})
	return "RG manifest: " + string(b)
}

// lateNotes are the late window's coverage notes: its counts, the manifest,
// and each STEADY volume's full late hour off its rate.
func (m *blockModel) lateNotes() []string {
	if m.elapsed == nil || m.plan <= 0 {
		return nil
	}
	out := []string{fmt.Sprintf("RG late window: an ordinary candidate withheld %d times in the settle and late window, a forced operation %d times and a tail operation %d times out of scope, a delete %d times (the tail's %d) while its volume was old enough for RG to judge (%s); %d waits (%s) with nothing to draw; STEADY owed with no read or write %d times; %d owed operations ran in scope off POOL; %d master outages skipped; a store pause's follow-ups held %d times",
		m.late.held, m.late.outHeld, m.late.tailHeld, m.late.quietHeld, m.late.tailQuietHeld, rgShortLife, m.late.waits, m.late.waited.Truncate(time.Second), m.late.steadyNoCand, m.late.owed, m.late.outageSkipped, m.late.faultHeld)}
	if !m.late.frozen {
		return out
	}
	out = append(out, m.lateManifest())
	k, _ := m.lateHour()
	for _, n := range m.late.kept {
		for h := 0; h < k; h++ {
			if got, want := m.late.done[n][h], m.steadyTarget(n, h); got != want {
				out = append(out, fmt.Sprintf("RG STEADY off rate: %s had %d operations in late hour %d, its rate's share %d", n, got, h, want))
			}
		}
	}
	return out
}
