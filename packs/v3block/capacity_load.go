package v3block

// v3_capacity_load: the write load of the L-7 capacity storm (C3), judged
// per step by the overload judge (checkers/overload_judge.py --cell
// capacity). On the volumes given (volumes, each in the run's cluster
// spec) it issues writes and cuts through the typed handlers of every
// scripted step (v3_op_write, v3_op_cut): each operation is an invoke and
// complete in the history with the product's typed outcome. Nothing is
// decided from a log.
//
// Which operation: volumes in turn; on a volume with no cut in flight whose
// writes started since its last cut reach cut_every, a cut (timeout_seconds
// cut_timeout_seconds when given); otherwise a write of one lba, the
// volume's next of lbas in turn (each below load_blocks: the probe series'
// lbas lie at or above it), round <prefix><n> (prefix k<step><seq>-: the
// step's initial, the history's next seq at the start in base 36; n a
// counter in base 36). Writes go on while a cut runs (the WAL serves
// them); one cut per volume is in flight at a time. cut_first true makes
// each volume's first operation a cut (the load after the capacity add: L4
// reads each volume's next cut after it).
//
// The loop and its rate are v3_snapshot_churn's (churn.go): inflight N, the
// closed loop; or the open loop at the base rate (rate, rate_source
// recorded; else measured_rate, rate_source this_run) x rate_factor under
// max_inflight, a slot the cap blocks shed and counted.
//
// The window:
//   duration       its length; with min_ok N it ends earlier, once write
//                  and cut each have N ok completions (the baseline: the
//                  judge's 2x latency bound needs MIN_BASELINE of each).
//   until full     until the store is full, then hold longer: full is the
//                  first, in the history after the load's start, of a cut
//                  of the load answering remote_full and a store sample
//                  (resource_sample kind store) with writable_volumes 0,
//                  read from the history every capacityPoll. Not full by
//                  fill_max: the window ends there, no hold.
// The load's operations are its writes (by round prefix) and every cut of
// its volumes invoked after its start: the scenario runs no other cut
// beside the load.
//
// At the end (every operation started answered), one observe record
// load_summary: churn's fields (step, mode, the rate fields, volumes,
// name_prefix, started, completed, by_outcome, achieved_rate,
// busy_clear_s_max, shed; duration_seconds the window run when min_ok or
// until ended it) and load "capacity", lbas, load_blocks, cut_every,
// cut_first, cut_timeout_seconds, min_ok, until, hold_seconds,
// fill_max_seconds, full ({by: cut | store_sample, seq} or null),
// fill_seconds (start to the full answer's reading, or null), stopped
// (below; duration_seconds then the window run). The action
// answers, until full: "full" or "not_full" (the scenario's add and the
// load after it run on full only); otherwise the achieved rate (the
// baseline's save_as).
//
// A runner error of an operation stops new starts; the summary is still
// written, then the error answered.
//
// settled_as (a run var name) makes the load settle each operation before
// the next. An unknown answer (the operation's runner deadline, or the
// product's own unknown) then stops new starts, for the rest of the
// window: the slot is
// free, but the operation is not settled. Its command may still run (a
// child that survived the deadline's kill is abandoned, not joined) and a
// cut may still commit at the holder after its client is gone, so a next
// operation, or the final readback, could overlap it physically while the
// records show one at a time. No runner-side wait observes a holder-side
// commit, so the load does not reconcile: it stops, names the operation in
// load_summary (stopped: by unknown, action, volume, round for a write; null
// when none) and sets the settled_as var to "unresolved"
// ("settled" when every operation it started answered something other than
// unknown and no runner error came): the final readback runs on settled
// only. With max_inflight above 1 an operation already in flight still
// runs to its answer; one at a time (the soak's) none is.
//
// The declared fault windows (with settled_as; load_window.go): a window is
// learned from the history's typed fault_apply / fault_restore records of a
// declared fault_key (checks.json unknown_windows, as the checkers read
// it: the store pause; a row's volumes as its scope says), open from the
// apply's ok completion to the restore's. While one is open the load starts
// nothing: each open-loop slot is a typed load_shed record (reason
// fault_window), never counted in shed. An unknown answer of an operation
// that overlaps a window (invoked before its restore completed, answered
// after it opened) does not stop the load: the load holds (its slots shed
// the same way) until no window is open, then resolves the operation by a
// typed action: a write by v3_op_read of its lba (placed: new, its own
// pattern; old, the lba's last known one, a fresh lba's zeros; anything
// else neither), a cut by v3_op_observe of its volume (files skipped; the
// HEAD read: observed). It records load_resolve (of: the operation's
// invoke seq, fault_key, window: the apply's seq, restore: the restore's
// completion seq, by: the read's invoke or the observation's seq, placed,
// resolved, why when not; a cut's adds head_gen and position, the HEAD
// read, and write_lsn / write_lsn_of, the load's last acknowledged write
// before the cut's invoke: its lsn_after and invoke seq, by which a checker
// places the cut). Resolved, the load resumes (one at a time, the
// next operation starts only after the resolution); not resolved (neither,
// a read not ok, the HEAD not read, a window still open at the window's
// end), it stops as above, stopped naming the resolution. load_summary
// adds shed_fault_window, unknowns_resolved and windows_waited (null
// without settled_as). An unknown answer outside any window stops the load
// as above. The checkers judge the resolution's records as any other. Without
// settled_as an unknown answer stops nothing: the capacity storm's loads
// overlap by design (max_inflight 8, the overload judge), and its until
// full holds on past a cut's remote_full, an unknown answer.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

const (
	// capacityPoll is how often the until-full load reads the history for
	// the first full answer: the hold starts at most this late.
	capacityPoll = time.Second
	// capacityFullCode is the cut's answer on a full store (the overload
	// judge's FULL_CODE).
	capacityFullCode = "remote_full"
	// capacityMaxCount caps the count params (cut_every, min_ok,
	// load_blocks): a guard on the params, not a product bound.
	capacityMaxCount = 1 << 30
	// capacityCutTimeoutMax caps cut_timeout_seconds (the cut's own
	// timeout, its runner deadline added on top).
	capacityCutTimeoutMax = 3600
)

// runVarName is the form of a run var settled_as names.
var runVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type capConfig struct {
	churnConfig
	lbas       []string
	loadBlocks int
	cutEvery   int
	cutTimeout int // 0: the cut's default
	cutFirst   bool
	minOK      int // 0: none
	until      bool
	hold       time.Duration
	fillMax    time.Duration
	settledAs  string // the run var told settled or unresolved ("": none)
}

func capacityParse(act tr.Action) (capConfig, error) {
	get := func(k string) string { return optionalParam(act, k) }
	var c capConfig
	var err error
	if c.step, c.vols, err = loadStepVolumes(get); err != nil {
		return c, err
	}
	count := func(k string, min int) (int, error) {
		n, err := strconv.Atoi(get(k))
		if err != nil || n < min || n > capacityMaxCount {
			return 0, fmt.Errorf("%s %q: %d..%d", k, get(k), min, capacityMaxCount)
		}
		return n, nil
	}
	if c.loadBlocks, err = count("load_blocks", 1); err != nil {
		return c, err
	}
	c.lbas = strings.Fields(get("lbas"))
	if len(c.lbas) == 0 {
		return c, errors.New("no lbas")
	}
	for i, l := range c.lbas {
		n, err := strconv.Atoi(l)
		if err != nil || n < 0 || strconv.Itoa(n) != l {
			return c, fmt.Errorf("lba %q: a whole number", l)
		}
		if n >= c.loadBlocks {
			return c, fmt.Errorf("lba %d: not below load_blocks %d (the probe lbas lie there)", n, c.loadBlocks)
		}
		if slices.Contains(c.lbas[:i], l) {
			return c, fmt.Errorf("lba %s is repeated", l)
		}
	}
	if c.cutEvery, err = count("cut_every", 1); err != nil {
		return c, err
	}
	if raw := get("cut_timeout_seconds"); raw != "" {
		if c.cutTimeout, err = strconv.Atoi(raw); err != nil || c.cutTimeout < 1 || c.cutTimeout > capacityCutTimeoutMax {
			return c, fmt.Errorf("cut_timeout_seconds %q: 1..%d", raw, capacityCutTimeoutMax)
		}
	}
	switch raw := get("cut_first"); raw {
	case "", "false":
	case "true":
		c.cutFirst = true
	default:
		return c, fmt.Errorf("cut_first %q: true or false", raw)
	}
	if raw := get("min_ok"); raw != "" {
		if c.minOK, err = count("min_ok", 1); err != nil {
			return c, err
		}
	}
	if c.settledAs = get("settled_as"); c.settledAs != "" && !runVarName.MatchString(c.settledAs) {
		return c, fmt.Errorf("settled_as %q: a run var name", c.settledAs)
	}
	switch u := get("until"); u {
	case "":
		for _, k := range []string{"hold", "fill_max"} {
			if get(k) != "" {
				return c, fmt.Errorf("%s belongs to until full", k)
			}
		}
		if c.duration, err = loadDuration(get, "duration"); err != nil {
			return c, err
		}
	case "full":
		c.until = true
		for _, k := range []string{"duration", "min_ok"} {
			if get(k) != "" {
				return c, fmt.Errorf("until full and %s: the window is the fill, then the hold", k)
			}
		}
		if c.hold, err = loadDuration(get, "hold"); err != nil {
			return c, err
		}
		if c.fillMax, err = loadDuration(get, "fill_max"); err != nil {
			return c, err
		}
	default:
		return c, fmt.Errorf("until %q: full, or none (duration)", u)
	}
	return c, loadLoopParse(get, &c.churnConfig)
}

func v3CapacityLoad(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, errors.New("v3_capacity_load: no history (typed operations run only with a run bundle)")
	}
	cfg, err := capacityParse(act)
	if err != nil {
		return nil, fmt.Errorf("v3_capacity_load: %w", err)
	}
	for _, v := range cfg.vols {
		if _, err := loadVolume(actx, v); err != nil {
			return nil, fmt.Errorf("v3_capacity_load: %w", err)
		}
	}
	write, cut := churnHandler("v3_op_write"), churnHandler("v3_op_cut")
	if write == nil || cut == nil {
		return nil, errors.New("v3_capacity_load: no handler for v3_op_write or v3_op_cut")
	}
	prefix := fmt.Sprintf("k%c%s-", cfg.step[0], strconv.FormatUint(actx.History.NextSeq(), 36))
	log, err := newCapLog(actx.History.Path(), prefix, cfg.vols)
	if err != nil {
		return nil, fmt.Errorf("v3_capacity_load: %w", err)
	}
	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	c := &capLoad{actx: actx, node: act.Node, write: write, cut: cut, cfg: cfg, prefix: prefix, cancel: cancel, ok: map[string]int{}, wctx: wctx}
	c.fail = make(chan struct{})
	if cfg.settledAs != "" {
		c.read, c.observe = churnHandler("v3_op_read"), churnHandler("v3_op_observe")
		if c.read == nil || c.observe == nil {
			return nil, errors.New("v3_capacity_load: no handler for v3_op_read or v3_op_observe (an unknown answer's resolution)")
		}
		rows, err := readLoadWindowRows(checksJSON)
		if err != nil {
			return nil, fmt.Errorf("v3_capacity_load: %w", err)
		}
		if c.view, err = newLoadWindowView(actx.History.Path(), cfg.vols, actx.History.NextSeq(), rows); err != nil {
			return nil, fmt.Errorf("v3_capacity_load: %w", err)
		}
		c.waited = map[uint64]bool{}
		c.hold = c.holdFor
	}
	for _, v := range cfg.vols {
		cv := &capVol{name: v}
		if cfg.cutFirst {
			cv.since = cfg.cutEvery
		}
		c.vols = append(c.vols, cv)
	}

	start := time.Now()
	window := cfg.duration
	var full *capFull
	var fillAfter time.Duration
	watched := make(chan struct{})
	if cfg.until {
		window = cfg.fillMax + cfg.hold
		go func() {
			defer close(watched)
			full, fillAfter = c.watchFull(wctx, log, start)
		}()
	} else {
		close(watched)
	}
	c.end = start.Add(window)
	c.run(wctx, cfg.churnConfig, window, c.next)
	cancel()
	<-watched
	elapsed := time.Since(start)

	ops, lerr := log.ops()
	sc := cfg.churnConfig
	c.mu.Lock()
	stopped, resolved, waited := c.stopped, c.resolved, len(c.waited)
	c.mu.Unlock()
	if cfg.until || cfg.minOK > 0 || stopped != nil {
		sc.duration = elapsed
	}
	res := churnSummary(sc, prefix, ops)
	res["load"], res["shed"] = "capacity", c.shed.Load()
	res["lbas"], res["load_blocks"], res["cut_every"], res["cut_first"] = cfg.lbas, cfg.loadBlocks, cfg.cutEvery, cfg.cutFirst
	res["cut_timeout_seconds"], res["min_ok"], res["until"], res["stopped"] = nil, nil, nil, nil
	if stopped != nil {
		res["stopped"] = stopped
	}
	res["shed_fault_window"], res["unknowns_resolved"], res["windows_waited"] = nil, nil, nil
	if c.view != nil {
		res["shed_fault_window"], res["unknowns_resolved"], res["windows_waited"] = c.fwShed.Load(), resolved, waited
	}
	res["hold_seconds"], res["fill_max_seconds"], res["full"], res["fill_seconds"] = nil, nil, nil, nil
	if cfg.cutTimeout > 0 {
		res["cut_timeout_seconds"] = cfg.cutTimeout
	}
	if cfg.minOK > 0 {
		res["min_ok"] = cfg.minOK
	}
	if cfg.until {
		res["until"], res["hold_seconds"], res["fill_max_seconds"] = "full", cfg.hold.Seconds(), cfg.fillMax.Seconds()
		if full != nil {
			res["full"] = map[string]any{"by": full.by, "seq": full.seq}
			res["fill_seconds"] = fillAfter.Seconds()
		}
	}
	c.errMu.Lock()
	errs := slices.Clone(c.errs)
	c.errMu.Unlock()
	if lerr != nil {
		errs = append(errs, "history read: "+lerr.Error())
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		res["errors"] = errs
	}
	if cfg.settledAs != "" {
		actx.Vars[cfg.settledAs] = "settled"
		if stopped != nil || len(errs) > 0 {
			actx.Vars[cfg.settledAs] = "unresolved"
		}
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "load_summary", Result: res}); err != nil {
		return nil, fmt.Errorf("v3_capacity_load: %w", err)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("v3_capacity_load: %s", strings.Join(errs, "; "))
	}
	achieved := strconv.FormatFloat(res["achieved_rate"].(float64), 'f', 6, 64)
	actx.Log("  v3_capacity_load: %s %v started, %v completed, achieved %s/s, shed %v, full %v", cfg.step, res["started"], res["completed"], achieved, res["shed"], res["full"])
	if cfg.until {
		if full != nil {
			return map[string]string{"value": "full"}, nil
		}
		return map[string]string{"value": "not_full"}, nil
	}
	return map[string]string{"value": achieved}, nil
}

// watchFull reads the history every capacityPoll until the first full
// answer, then holds for hold and ends the window; not full by fill_max,
// it ends the window there. It answers the full answer (nil when none) and
// when it was read, after start.
func (c *capLoad) watchFull(ctx context.Context, log *capLog, start time.Time) (*capFull, time.Duration) {
	tick := time.NewTicker(capacityPoll)
	defer tick.Stop()
	deadline := time.NewTimer(time.Until(start.Add(c.cfg.fillMax)))
	defer deadline.Stop()
	for {
		f, err := log.full()
		if err != nil {
			c.runnerError("history read: " + err.Error())
			return nil, 0
		}
		if f != nil {
			at := time.Since(start)
			hold := time.NewTimer(c.cfg.hold)
			defer hold.Stop()
			select {
			case <-hold.C:
			case <-ctx.Done():
			}
			c.cancel()
			return f, at
		}
		select {
		case <-ctx.Done():
			return nil, 0
		case <-deadline.C:
			c.cancel()
			return nil, 0
		case <-tick.C:
		}
	}
}

// capLoad is one capacity load's state shared by its operations.
type capLoad struct {
	actx   *tr.ActionContext
	node   string
	write  tr.ActionHandlerFunc
	cut    tr.ActionHandlerFunc
	cfg    capConfig
	prefix string
	cancel context.CancelFunc // ends the window
	loadRun

	mu      sync.Mutex
	vols    []*capVol
	turn    int
	n       int
	ok      map[string]int // action -> ok answers
	stopped map[string]any // the first unknown answer, which stopped new starts (nil: none)

	// With settled_as: the declared fault windows (load_window.go) and the
	// resolution of an unknown answer after one.
	wctx      context.Context // the window: a resolution waits no longer
	end       time.Time       // the window's planned end: nor past it
	view      *loadWindowView
	read      tr.ActionHandlerFunc
	observe   tr.ActionHandlerFunc
	resolving *loadWindow     // the window an unknown answer is being resolved after (nil: none)
	waited    map[uint64]bool // apply seqs of the windows the load held for
	resolved  int             // unknown answers resolved
	fwShed    atomic.Int64    // open-loop slots shed for a fault window
}

type capVol struct {
	name    string
	cutting bool // a cut in flight: one per volume
	since   int  // writes started since its last cut
	lba     int  // its next of lbas, in turn
}

// next is the next operation: the next volume in turn, its cut when none is
// in flight and cut_every writes started since its last one, else its next
// write.
func (c *capLoad) next() func(context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.vols[c.turn%len(c.vols)]
	c.turn++
	if !v.cutting && v.since >= c.cfg.cutEvery {
		v.cutting, v.since = true, 0
		p := map[string]string{"volume": v.name}
		if c.cfg.cutTimeout > 0 {
			p["timeout_seconds"] = strconv.Itoa(c.cfg.cutTimeout)
		}
		return func(ctx context.Context) { c.do(ctx, v, "v3_op_cut", p) }
	}
	lba := c.cfg.lbas[v.lba%len(c.cfg.lbas)]
	v.lba++
	v.since++
	c.n++
	p := map[string]string{"volume": v.name, "lbas": lba, "round": c.prefix + strconv.FormatInt(int64(c.n), 36)}
	return func(ctx context.Context) { c.do(ctx, v, "v3_op_write", p) }
}

// do runs one operation with its own copy of the run's vars and books its
// answer: a cut frees its volume; ok answers count toward min_ok.
func (c *capLoad) do(ctx context.Context, v *capVol, action string, params map[string]string) {
	local := *c.actx
	c.mu.Lock()
	local.Vars = make(map[string]string, len(c.actx.Vars))
	for k, val := range c.actx.Vars {
		local.Vars[k] = val
	}
	c.mu.Unlock()
	h := c.write
	if action == "v3_op_cut" {
		h = c.cut
	}
	var from uint64
	if c.view != nil {
		from = c.actx.History.NextSeq()
	}
	out, err := h(ctx, &local, tr.Action{Action: action, Node: c.node, Params: params})
	var resolution map[string]any
	if err == nil && out["value"] == tr.OutcomeUnknown && c.view != nil {
		var rerr error
		if resolution, rerr = c.resolveUnknown(ctx, v, action, params, from, c.actx.History.NextSeq()); rerr != nil {
			err = rerr
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if action == "v3_op_cut" {
		v.cutting = false
	}
	if err != nil {
		c.runnerError(fmt.Sprintf("%s %s: %v", action, v.name, err))
		return
	}
	if out["value"] == tr.OutcomeUnknown && c.cfg.settledAs != "" && resolution != nil && resolution["resolved"] == true {
		c.resolved++
	} else if out["value"] == tr.OutcomeUnknown && c.cfg.settledAs != "" && c.stopped == nil {
		// Not settled: no new start until the window's end (the header).
		c.stopped = map[string]any{"by": tr.OutcomeUnknown, "action": action, "volume": v.name}
		if r := params["round"]; r != "" {
			c.stopped["round"] = r
		}
		if resolution != nil {
			c.stopped["resolution"] = resolution
		}
		c.cancel()
	}
	if out["value"] == tr.OutcomeOK {
		c.ok[action]++
		if c.cfg.minOK > 0 && c.ok["v3_op_write"] >= c.cfg.minOK && c.ok["v3_op_cut"] >= c.cfg.minOK {
			c.cancel()
		}
	}
}

// capFull is the first full answer: by cut (a load cut's complete with
// code remote_full) or store_sample (a store sample with no writable
// volume), its record's seq.
type capFull struct {
	by  string
	seq uint64
}

// capLog reads the load's operations and the first full answer from the
// history as it grows, from the load's start.
type capLog struct {
	mu sync.Mutex
	historyTail
	prefix string
	vols   map[string]bool
	recs   map[uint64]*churnOpRec
	order  []uint64
	first  *capFull
}

func newCapLog(path, prefix string, vols []string) (*capLog, error) {
	t, err := newHistoryTail(path)
	if err != nil {
		return nil, err
	}
	l := &capLog{historyTail: t, prefix: prefix, vols: map[string]bool{}, recs: map[uint64]*churnOpRec{}}
	for _, v := range vols {
		l.vols[v] = true
	}
	return l, nil
}

func (l *capLog) catchUp() error {
	lines, err := l.lines()
	if err != nil {
		return err
	}
	for _, line := range lines {
		var r tr.HistoryRecord
		if err := json.Unmarshal(line, &r); err != nil {
			return fmt.Errorf("history line before %d: %w", l.off, err)
		}
		switch r.Kind {
		case tr.HistoryInvoke:
			name := ""
			switch r.Verb {
			case "write":
				round, _ := r.Args["round"].(string)
				if !strings.HasPrefix(round, l.prefix) {
					continue
				}
				name = round
			case "cut":
				if !l.vols[r.Volume] {
					continue
				}
			default:
				continue
			}
			l.recs[r.Seq] = &churnOpRec{verb: r.Verb, volume: r.Volume, name: name, invNs: r.MonoNs}
			l.order = append(l.order, r.Seq)
		case tr.HistoryComplete:
			if o, ok := l.recs[r.Of]; ok {
				o.done, o.compNs, o.outcome = true, r.MonoNs, r.Outcome
				o.code, _ = r.Result["code"].(string)
				if o.verb == "cut" && o.code == capacityFullCode && l.first == nil {
					l.first = &capFull{by: "cut", seq: r.Seq}
				}
			}
		case tr.HistoryObserve:
			if r.Verb != "resource_sample" || r.Result["kind"] != "store" || l.first != nil {
				continue
			}
			if w, ok := r.Result["writable_volumes"].(float64); ok && w == 0 {
				l.first = &capFull{by: "store_sample", seq: r.Seq}
			}
		}
	}
	return nil
}

// full is the first full answer read so far (nil when none).
func (l *capLog) full() (*capFull, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.catchUp()
	return l.first, err
}

// ops is every operation of the load, in invoke order.
func (l *capLog) ops() ([]churnOpRec, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.catchUp()
	out := make([]churnOpRec, 0, len(l.order))
	for _, s := range l.order {
		out = append(out, *l.recs[s])
	}
	return out, err
}
