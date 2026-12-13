package v3block

// v3_snapshot_churn: the stepped-rate snapshot churn load of the L-8
// overload cell (checkers/overload_judge.py judges the step around it).
// For duration (a Go duration, at most sampleMaxSeconds), on the volumes
// given (volumes, space separated, each in the run's cluster spec), it
// issues snapshot create then delete through the typed handlers of every
// scripted step (v3_op_snapshot and v3_op_snapshot_delete): each operation
// is an invoke and complete in the history with the product's typed
// outcome. Nothing is decided from a log.
//
// mode load (the default) runs the load below; mode drain deletes what a
// step's load left (churn_drain.go). The load is one of two loops:
//   inflight N   closed loop: N workers, each issuing its next operation as
//                soon as its last one answered (the baseline: inflight 1).
//   open loop    operations started at base x rate_factor (default 1) per
//                second across all volumes, slot k due at k / target from
//                the start, paced by the clock. The base rate is rate (the
//                recorded baseline), rate_source "recorded", when it is
//                not empty, else measured_rate (this run's baseline),
//                rate_source "this_run"; both empty, or the one used
//                malformed, is refused. max_inflight (required) caps the
//                operations in flight: a slot due while the cap is reached
//                is shed (counted, never started late).
// rate, measured_rate, rate_factor and max_inflight belong to the open
// loop only.
//
// Which operation: volumes in turn; on a volume with no delete in flight
// and a snapshot to delete, the delete of the oldest one; otherwise the
// create of a new snapshot. A snapshot is to delete only once its create
// answered ok. Names are churn-<tag>-<step>-<seq>-<n>: the run's tag
// (run_tag, else the run id), the step, the history's next seq at the
// action's start (two churns of one history never share a name), and a
// counter. A delete answering busy (churnBusyCodes, the overload judge's
// BUSY_CODES) is re-issued as that volume's next delete, the same name,
// until it answers ok or has answered busy churnBusyBudget times (the
// judge's BUSY_BUDGET): then it is left, counted as delete_budget_spent.
// A snapshot answering no_progress is replayed with the same request ID.
// Its final answer counts once towards the load, while all attempts remain
// in the history. An operation's code is read from its complete record.
//
// At the end (the window over and every operation in flight answered: each
// runs to its own runner deadline), one observe record load_summary, from
// the history's records of this churn's operations:
//   step, mode (inflight | rate), inflight or (rate_source, base_rate,
//   rate (the same base), rate_factor, max_inflight), target_rate (base x
//   rate_factor; null in the closed loop), duration_seconds, volumes,
//   name_prefix,
//   started / completed (operations invoked / completed, snapshot replays counted once),
//   achieved_rate (completed / duration_seconds),
//   by_outcome {verb: {outcome[/code]: count}}, shed,
//   delete_budget_spent, busy_clear_s_max.
// busy_clear_s_max is the storm's REFUSALS measure (checkers/storm_check.py
// check_refusals, busy_clear_s) on the typed codes: per volume, operations
// in invoke order, a run of busy answers lasts from the first one's invoke
// to the last one's completion, any other answer (or no completion) ends
// it; the longest run, in seconds. The action answers achieved_rate (a
// step's save_as: the 1x and 2x steps' rate).
//
// A runner error of an operation (a handler error, never a product answer)
// stops new starts; the summary is still written, then the error answered.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

const churnSnapshotNoProgress = "no_progress"

const (
	// churnBusyBudget is the overload judge's BUSY_BUDGET: busy answers of
	// one delete before it is left (a test holds the two equal).
	churnBusyBudget = 3
	// churnMaxInflight caps inflight and max_inflight: a guard on the
	// runner's own goroutines, not a product bound.
	churnMaxInflight = 4096
	// churnMinPeriod is the open loop's shortest clock tick; slots due
	// faster are started in the same tick.
	churnMinPeriod = time.Millisecond
)

var (
	// churnBusyCodes are the overload judge's BUSY_CODES (a test holds the
	// two equal).
	churnBusyCodes = []string{"layout_busy", "queue_full"}
	// churnHandler is the typed operation the churn runs: a scripted step's
	// handler (read when called, so a test's installed handlers count).
	churnHandler = func(name string) tr.ActionHandlerFunc { return driven(name) }
	// Only the concurrent churn load uses the plain delete handler: C6 does
	// not place overlapping operations, and the overload judge reads the
	// product's typed answers instead.
	churnLoadDelete = blockActions.Handler("v3_op_snapshot_delete")
)

type churnConfig struct {
	drain        bool
	snapshotOnly bool
	step         string
	vols         []string
	duration     time.Duration
	inflight     int     // closed loop; 0 in the open loop
	rate         float64 // open loop: the base rate used
	source       string  // open loop: recorded (rate) or this_run (measured_rate)
	factor       float64
	maxInflight  int
	retry        time.Duration // drain: the wait before a busy delete's re-issue
}

func (c churnConfig) target() float64 { return c.rate * c.factor }

// churnLoadParams are the load's own params, refused on a drain.
var churnLoadParams = []string{"duration", "inflight", "rate", "measured_rate", "rate_factor", "max_inflight"}

// loadStepVolumes reads a load's step and volumes (v3_snapshot_churn and
// v3_capacity_load): a load step name, and volumes, none repeated.
func loadStepVolumes(get func(string) string) (string, []string, error) {
	step := get("step")
	if !slices.Contains(loadStepNames, step) {
		return "", nil, fmt.Errorf("step %q: one of %v", step, loadStepNames)
	}
	vols := strings.Fields(get("volumes"))
	if len(vols) == 0 {
		return "", nil, errors.New("no volumes")
	}
	for i, v := range vols {
		if slices.Contains(vols[:i], v) {
			return "", nil, fmt.Errorf("volume %s is repeated", v)
		}
	}
	return step, vols, nil
}

func churnParse(act tr.Action) (churnConfig, error) {
	get := func(k string) string { return optionalParam(act, k) }
	var c churnConfig
	switch m := get("mode"); m {
	case "", "load":
	case "drain":
		c.drain = true
	default:
		return c, fmt.Errorf("mode %q: load (the default) or drain", m)
	}
	var err error
	if c.step, c.vols, err = loadStepVolumes(get); err != nil {
		return c, err
	}
	switch source := get("source"); source {
	case "":
	case "snapshot":
		c.snapshotOnly = true
	default:
		return c, fmt.Errorf("source %q: snapshot or empty", source)
	}
	if c.drain {
		for _, k := range churnLoadParams {
			if get(k) != "" {
				return c, fmt.Errorf("%s belongs to the load, not the drain", k)
			}
		}
		c.retry = churnRetryDefault
		if raw := get("retry_interval"); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil || d < churnRetryMin || d > churnRetryMax {
				return c, fmt.Errorf("retry_interval %q: a Go duration from %v to %v", raw, churnRetryMin, churnRetryMax)
			}
			c.retry = d
		}
		return c, nil
	}
	if get("retry_interval") != "" {
		return c, errors.New("retry_interval belongs to the drain, not the load")
	}
	if c.duration, err = loadDuration(get, "duration"); err != nil {
		return c, err
	}
	return c, loadLoopParse(get, &c)
}

// loadDuration is the Go duration param k: above 0, at most
// sampleMaxSeconds.
func loadDuration(get func(string) string, k string) (time.Duration, error) {
	d, err := time.ParseDuration(get(k))
	if err != nil || d <= 0 || d > sampleMaxSeconds*time.Second {
		return 0, fmt.Errorf("%s %q: a Go duration above 0, at most %d s", k, get(k), sampleMaxSeconds)
	}
	return d, nil
}

// loadLoopParse reads a load's loop (v3_snapshot_churn and
// v3_capacity_load): inflight (the closed loop), or the open loop's base
// rate (rate, else measured_rate), rate_factor and max_inflight.
func loadLoopParse(get func(string) string, c *churnConfig) error {
	var err error
	count := func(k string) (int, error) {
		n, err := strconv.Atoi(get(k))
		if err != nil || n < 1 || n > churnMaxInflight {
			return 0, fmt.Errorf("%s %q: 1..%d", k, get(k), churnMaxInflight)
		}
		return n, nil
	}
	pos := func(k, raw string) (float64, error) {
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil || !(f > 0) || math.IsInf(f, 0) {
			return 0, fmt.Errorf("%s %q: a number above 0", k, raw)
		}
		return f, nil
	}
	if in := get("inflight"); in != "" {
		for _, k := range []string{"rate", "measured_rate", "rate_factor", "max_inflight"} {
			if get(k) != "" {
				return fmt.Errorf("inflight and %s: %s belongs to the open loop", k, k)
			}
		}
		c.inflight, err = count("inflight")
		return err
	}
	// The open loop's base rate: the recorded baseline when given (never a
	// fall back past a malformed one), else this run's measured baseline.
	switch rate, measured := get("rate"), get("measured_rate"); {
	case rate != "":
		if c.rate, err = pos("rate", rate); err != nil {
			return err
		}
		c.source = "recorded"
	case measured != "":
		if c.rate, err = pos("measured_rate", measured); err != nil {
			return err
		}
		c.source = "this_run"
	default:
		return errors.New("no mode: inflight (closed loop), or rate or measured_rate with max_inflight (open loop)")
	}
	c.factor = 1
	if raw := get("rate_factor"); raw != "" {
		if c.factor, err = pos("rate_factor", raw); err != nil {
			return err
		}
	}
	c.maxInflight, err = count("max_inflight")
	return err
}

func v3SnapshotChurn(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, errors.New("v3_snapshot_churn: no history (typed operations run only with a run bundle)")
	}
	cfg, err := churnParse(act)
	if err != nil {
		return nil, fmt.Errorf("v3_snapshot_churn: %w", err)
	}
	for _, v := range cfg.vols {
		if _, err := loadVolume(actx, v); err != nil {
			return nil, fmt.Errorf("v3_snapshot_churn: %w", err)
		}
	}
	create, del := churnHandler("v3_op_snapshot"), churnLoadDelete
	if cfg.drain {
		del = churnHandler("v3_op_snapshot_delete")
	}
	if create == nil || del == nil {
		return nil, errors.New("v3_snapshot_churn: no handler for v3_op_snapshot or v3_op_snapshot_delete")
	}
	if cfg.drain {
		return churnDrain(ctx, actx, act.Node, cfg, create, del)
	}
	tag := actx.Vars["run_tag"]
	if tag == "" {
		tag = strings.ReplaceAll(actx.Vars["run_id"], "-", "")
	}
	if tag == "" {
		tag = "run"
	}
	prefix := fmt.Sprintf("churn-%s-%s-%d", tag, cfg.step, actx.History.NextSeq())
	log, err := newChurnLog(actx.History.Path(), prefix)
	if err != nil {
		return nil, fmt.Errorf("v3_snapshot_churn: %w", err)
	}
	c := &churner{actx: actx, node: act.Node, create: create, del: del, log: log, prefix: prefix}
	c.fail = make(chan struct{})
	for _, v := range cfg.vols {
		c.vols = append(c.vols, &churnVol{name: v})
	}
	c.run(ctx, cfg, cfg.duration, func() func(context.Context) {
		op := c.next()
		return func(octx context.Context) { c.do(octx, op) }
	})

	ops, lerr := log.ops()
	res := churnSummary(cfg, prefix, churnLogicalOps(ops))
	if cfg.snapshotOnly {
		res["load"] = "snapshot"
	}
	res["shed"] = c.shed.Load()
	res["delete_budget_spent"] = c.spent.Load()
	if len(c.errs) > 0 || lerr != nil {
		errs := slices.Clone(c.errs)
		if lerr != nil {
			errs = append(errs, "history read: "+lerr.Error())
		}
		sort.Strings(errs)
		res["errors"] = errs
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "load_summary", Result: res}); err != nil {
		return nil, fmt.Errorf("v3_snapshot_churn: %w", err)
	}
	if errs, ok := res["errors"].([]string); ok {
		return nil, fmt.Errorf("v3_snapshot_churn: %s", strings.Join(errs, "; "))
	}
	achieved := strconv.FormatFloat(res["achieved_rate"].(float64), 'f', 6, 64)
	actx.Log("  v3_snapshot_churn: %s %v started, %v completed, achieved %s/s, shed %v", cfg.step, res["started"], res["completed"], achieved, res["shed"])
	return map[string]string{"value": achieved}, nil
}

// loadRun is a load's pacing (v3_snapshot_churn and v3_capacity_load):
// the closed or the open loop over a window, the slots shed, and the
// runner errors (the first one stops new starts).
type loadRun struct {
	shed atomic.Int64
	// hold, when set, is asked before each start: true holds it (a declared
	// fault window open, or an unknown answer being resolved after one).
	// slot true is an open-loop slot: hold books it as its own shed (never
	// in shed). nil: nothing holds.
	hold func(slot bool) bool

	errMu  sync.Mutex
	errs   []string
	closed bool
	fail   chan struct{} // closed at the first runner error (made by the load)
}

func (l *loadRun) failed() bool {
	select {
	case <-l.fail:
		return true
	default:
		return false
	}
}

// runnerError books a runner error (never a product answer) and stops new
// starts.
func (l *loadRun) runnerError(msg string) {
	l.errMu.Lock()
	defer l.errMu.Unlock()
	l.errs = append(l.errs, msg)
	if !l.closed {
		l.closed = true
		close(l.fail)
	}
}

// run runs the load from now for window: the closed loop (cfg.inflight
// workers, each issuing its next operation as soon as its last one
// answered) or the open loop (openLoop). next chooses the next operation
// when called and returns its run. The window ends early when ctx ends or
// at the first runner error; run returns once every operation started has
// answered (each runs to its own runner deadline).
func (l *loadRun) run(ctx context.Context, cfg churnConfig, window time.Duration, next func() func(context.Context)) {
	octx := context.WithoutCancel(ctx) // an operation runs to its own runner deadline
	start := time.Now()
	end := start.Add(window)
	var wg sync.WaitGroup
	if cfg.inflight > 0 {
		for i := 0; i < cfg.inflight; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for time.Now().Before(end) && ctx.Err() == nil && !l.failed() {
					if l.hold != nil && l.hold(false) {
						t := time.NewTimer(capacityPoll)
						select {
						case <-t.C:
						case <-ctx.Done():
						case <-l.fail:
						}
						t.Stop()
						continue
					}
					next()(octx)
				}
			}()
		}
	} else {
		l.openLoop(ctx, octx, cfg, window, start, &wg, next)
	}
	// The window is its whole length, however fast the operations.
	if wait := time.Until(end); wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-ctx.Done():
		case <-l.fail:
		}
		t.Stop()
	}
	wg.Wait()
}

// openLoopAdmitHook, nil outside tests, runs between the scheduler's first
// cancellation check and its slot check: a test holds it there to force an
// operation's cancel and slot release into that gap.
var openLoopAdmitHook func(inflight *atomic.Int64)

// openLoop starts slot k at start + k / target for every slot inside the
// window, each in its own goroutine while fewer than max_inflight are in
// flight, shed otherwise. Slots missed by a late tick are taken in the next
// one (started or shed by the same rule): none is silently dropped.
func (l *loadRun) openLoop(ctx, octx context.Context, cfg churnConfig, window time.Duration, start time.Time, wg *sync.WaitGroup, next func() func(context.Context)) {
	target := cfg.target()
	slots := int64(math.Ceil(window.Seconds() * target))
	period := time.Duration(float64(time.Second) / target)
	if period < churnMinPeriod {
		period = churnMinPeriod
	}
	tick := time.NewTicker(period)
	defer tick.Stop()
	var inflight atomic.Int64
	for k := int64(0); k < slots; {
		due := int64(time.Since(start).Seconds()*target) + 1
		if due > slots {
			due = slots
		}
		for ; k < due; k++ {
			// An operation that ended the window (its answer cancels ctx
			// before it frees its slot) leaves no start after it, even
			// within one tick's slots.
			if ctx.Err() != nil || l.failed() {
				return
			}
			if l.hold != nil && l.hold(true) {
				continue
			}
			if openLoopAdmitHook != nil {
				openLoopAdmitHook(&inflight)
			}
			if inflight.Load() >= int64(cfg.maxInflight) {
				l.shed.Add(1)
				continue
			}
			// Look again once the slot is seen free: an operation cancels
			// ctx before its deferred decrement frees the slot, so a slot
			// freed by the operation that ended the window is seen with ctx
			// already cancelled here.
			if ctx.Err() != nil || l.failed() {
				return
			}
			inflight.Add(1)
			wg.Add(1)
			op := next()
			go func() {
				defer wg.Done()
				defer inflight.Add(-1)
				op(octx)
			}()
		}
		if k >= slots {
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		case <-l.fail:
			return
		}
	}
}

// churner is one churn's state shared by its operations.
type churner struct {
	actx   *tr.ActionContext
	node   string
	create tr.ActionHandlerFunc
	del    tr.ActionHandlerFunc
	log    *churnLog
	prefix string
	loadRun

	spent atomic.Int64

	mu   sync.Mutex
	vols []*churnVol
	turn int
	n    int
}

type churnVol struct {
	name     string
	toDelete []churnSnap // oldest first; a busy re-issue goes first
	deleting bool        // a delete in flight: one per volume
}

type churnSnap struct {
	name string
	busy int // busy answers so far
}

type churnOp struct {
	vol    *churnVol
	delete bool
	snap   churnSnap
}

// next is the next operation: the next volume in turn, its oldest snapshot
// to delete when no delete of it is in flight, else a create of a new one.
func (c *churner) next() churnOp {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := c.vols[c.turn%len(c.vols)]
	c.turn++
	if !v.deleting && len(v.toDelete) > 0 {
		s := v.toDelete[0]
		v.toDelete = v.toDelete[1:]
		v.deleting = true
		return churnOp{vol: v, delete: true, snap: s}
	}
	c.n++
	return churnOp{vol: v, snap: churnSnap{name: fmt.Sprintf("%s-%d", c.prefix, c.n)}}
}

// do runs one operation with its own copy of the run's vars (the volume
// state an operation updates stays the churn's own) and books its answer.
func (c *churner) do(ctx context.Context, op churnOp) {
	local := *c.actx
	c.mu.Lock()
	local.Vars = make(map[string]string, len(c.actx.Vars))
	for k, v := range c.actx.Vars {
		local.Vars[k] = v
	}
	c.mu.Unlock()
	h, action, verb := c.create, "v3_op_snapshot", "snapshot"
	if op.delete {
		h, action, verb = c.del, "v3_op_snapshot_delete", "snapshot_delete"
	}
	out, err := h(ctx, &local, tr.Action{Action: action, Node: c.node, Params: map[string]string{"volume": op.vol.name, "name": op.snap.name}})
	code := ""
	if err == nil && out["value"] != tr.OutcomeOK && out["outcome"] != "not_sent" && op.delete {
		code, err = c.log.code(verb, op.snap.name)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if op.delete {
		op.vol.deleting = false
	}
	if err != nil {
		c.runnerError(fmt.Sprintf("%s %s %s: %v", action, op.vol.name, op.snap.name, err))
		return
	}
	switch {
	case !op.delete && out["value"] == tr.OutcomeOK:
		op.vol.toDelete = append(op.vol.toDelete, op.snap)
	case op.delete && slices.Contains(churnBusyCodes, code):
		op.snap.busy++
		if op.snap.busy < churnBusyBudget {
			op.vol.toDelete = append([]churnSnap{op.snap}, op.vol.toDelete...)
		} else {
			c.spent.Add(1)
		}
	}
}

// churnOpRec is one operation of this churn as the history holds it.
type churnOpRec struct {
	verb, volume, name string
	request            string
	attempt            int
	invNs, compNs      int64
	done               bool
	outcome, code      string
}

// churnLog reads this churn's operations from the history file as it
// grows: invokes of snapshot and snapshot_delete naming a snapshot with
// the churn's prefix, and their completes.
type churnLog struct {
	mu sync.Mutex
	historyTail
	prefix string
	recs   map[uint64]*churnOpRec
	order  []uint64
	latest map[string]uint64 // verb+" "+name -> its latest invoke's seq
}

func newChurnLog(path, prefix string) (*churnLog, error) {
	t, err := newHistoryTail(path)
	if err != nil {
		return nil, err
	}
	return &churnLog{historyTail: t, prefix: prefix + "-", recs: map[uint64]*churnOpRec{}, latest: map[string]uint64{}}, nil
}

// historyTail reads a history file's whole lines as it grows.
type historyTail struct {
	path string
	off  int64
	skip bool // the first line read may be cut: dropped
}

// newHistoryTail tails path from now: from the byte before the file's end,
// so through the first newline is a line written before (or the newline
// ending the last one), never a later one.
func newHistoryTail(path string) (historyTail, error) {
	st, err := os.Stat(path)
	if err != nil {
		return historyTail{}, err
	}
	t := historyTail{path: path}
	if st.Size() > 0 {
		t.off, t.skip = st.Size()-1, true
	}
	return t, nil
}

// lines is every whole line appended since the last read.
func (t *historyTail) lines() ([][]byte, error) {
	f, err := os.Open(t.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(t.off, io.SeekStart); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	last := bytes.LastIndexByte(b, '\n')
	if last < 0 {
		return nil, nil
	}
	b = b[:last+1]
	t.off += int64(len(b))
	if t.skip {
		i := bytes.IndexByte(b, '\n')
		b, t.skip = b[i+1:], false
	}
	var out [][]byte
	for _, line := range bytes.Split(bytes.TrimSuffix(b, []byte("\n")), []byte("\n")) {
		if len(line) > 0 {
			out = append(out, line)
		}
	}
	return out, nil
}

// catchUp reads every whole line appended since the last read.
func (l *churnLog) catchUp() error {
	lines, err := l.lines()
	if err != nil {
		return err
	}
	for _, line := range lines {
		if !bytes.Contains(line, []byte(`"kind":"complete"`)) && !bytes.Contains(line, []byte(l.prefix)) {
			continue
		}
		var r tr.HistoryRecord
		if err := json.Unmarshal(line, &r); err != nil {
			return fmt.Errorf("history line before %d: %w", l.off, err)
		}
		switch r.Kind {
		case tr.HistoryInvoke:
			name, _ := r.Args["name"].(string)
			if (r.Verb != "snapshot" && r.Verb != "snapshot_delete") || !strings.HasPrefix(name, l.prefix) {
				continue
			}
			request, _ := r.Args["request"].(string)
			attempt, _ := r.Args[declared.AttemptParam].(float64)
			l.recs[r.Seq] = &churnOpRec{verb: r.Verb, volume: r.Volume, name: name, request: request, attempt: int(attempt), invNs: r.MonoNs}
			l.order = append(l.order, r.Seq)
			l.latest[r.Verb+" "+name] = r.Seq
		case tr.HistoryComplete:
			if o, ok := l.recs[r.Of]; ok {
				o.done, o.compNs, o.outcome = true, r.MonoNs, r.Outcome
				o.code, _ = r.Result["code"].(string)
			}
		}
	}
	return nil
}

// code is the code of the latest completed operation of verb on name.
func (l *churnLog) code(verb, name string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.catchUp(); err != nil {
		return "", err
	}
	seq, ok := l.latest[verb+" "+name]
	if !ok || !l.recs[seq].done {
		return "", fmt.Errorf("no completed %s of %s in the history", verb, name)
	}
	return l.recs[seq].code, nil
}

// ops is every operation of this churn, in invoke order.
func (l *churnLog) ops() ([]churnOpRec, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.catchUp()
	out := make([]churnOpRec, 0, len(l.order))
	for _, s := range l.order {
		out = append(out, *l.recs[s])
	}
	return out, err
}

// churnLogicalOps counts a replay as part of its original load slot. The
// history still has every attempt, and the drain still reads those records.
func churnLogicalOps(attempts []churnOpRec) []churnOpRec {
	type snapshotKey struct{ volume, name, request string }
	open := make(map[snapshotKey]int)
	logical := make([]churnOpRec, 0, len(attempts))
	for _, op := range attempts {
		if op.verb == "snapshot" && op.request != "" {
			key := snapshotKey{op.volume, op.name, op.request}
			if i, ok := open[key]; ok && logical[i].attempt+1 == op.attempt && logical[i].done &&
				logical[i].outcome == tr.OutcomeUnknown && logical[i].code == churnSnapshotNoProgress &&
				logical[i].compNs <= op.invNs {
				op.invNs = logical[i].invNs
				logical[i] = op
				continue
			}
			open[key] = len(logical)
		}
		logical = append(logical, op)
	}
	return logical
}

// churnSummary is the load_summary's fields from the churn's operations.
func churnSummary(cfg churnConfig, prefix string, ops []churnOpRec) map[string]any {
	res := map[string]any{"step": cfg.step, "volumes": cfg.vols, "duration_seconds": cfg.duration.Seconds(), "name_prefix": prefix}
	if cfg.inflight > 0 {
		res["mode"], res["inflight"], res["target_rate"] = "inflight", cfg.inflight, nil
	} else {
		res["mode"], res["rate"], res["rate_factor"], res["max_inflight"], res["target_rate"] = "rate", cfg.rate, cfg.factor, cfg.maxInflight, cfg.target()
		res["rate_source"], res["base_rate"] = cfg.source, cfg.rate
	}
	by := map[string]map[string]int{}
	completed := 0
	for _, o := range ops {
		if !o.done {
			continue
		}
		completed++
		k := o.outcome
		if o.code != "" {
			k += "/" + o.code
		}
		if by[o.verb] == nil {
			by[o.verb] = map[string]int{}
		}
		by[o.verb][k]++
	}
	res["started"], res["completed"], res["by_outcome"] = len(ops), completed, by
	res["achieved_rate"] = float64(completed) / cfg.duration.Seconds()
	res["busy_clear_s_max"] = churnBusyClear(ops)
	return res
}

// churnBusyClear is the longest run of busy answers of one volume, s: ops
// in invoke order (as given), a run from its first busy answer's invoke to
// its last busy answer's completion, any other answer ending it.
func churnBusyClear(ops []churnOpRec) float64 {
	var worst int64
	start := map[string]int64{}
	in := map[string]bool{}
	for _, o := range ops {
		if !o.done || !slices.Contains(churnBusyCodes, o.code) {
			in[o.volume] = false
			continue
		}
		if !in[o.volume] {
			start[o.volume], in[o.volume] = o.invNs, true
		}
		if d := o.compNs - start[o.volume]; d > worst {
			worst = d
		}
	}
	return float64(worst) / 1e9
}
