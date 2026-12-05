package v3block

// v3_op_await (T5): an observation repeated until a named field of it
// changes, within a bound. Each try is the volume's ordinary observation
// (v3_op_observe, recorded as every observation is); the first one's value
// is the start, and the step ends at the first try whose value differs.
// One observe record "await" {volume, field, from, to, tries, outcome}
// says how it ended: ok when the field changed, unknown at the bound (the
// value stayed, or the field could not be read). It changes nothing and
// is no operation: an observation that waits (M1: the lease renewal of an
// old holder under the new master, the expiry moving later).
//
// The field is "<part>.<key>": the observation's result part, and in it the
// key of a map, or of a "key: value" line of its recorded text (the value
// up to the first ";"), as `ops workspace show` prints "lease expiry_ns:
// N; host validity_ns at query: M" (cmd/sw-block/workspace_show.go:60).
// Params: volume, field, within_seconds (60), every_seconds (2), and
// observe: the observation repeated, v3_op_observe (the default) or
// v3_op_maintenance (the holder's maintenance loop, T5 C1: field
// maintenance.passesOk, the count of completed passes); expect "later":
// the field must be a number that moved LATER (a lease expiry renewed), any
// other move answers unknown; hold: a field that must keep its first value
// at the try where the awaited one moved (the intended holder: a renewal by
// another holder is no renewal of this one). An observation whose part of
// field answers present: false ends the step at once, unknown, "field not
// present": waiting out the bound cannot make the product answer it.
//
// start "last" (V0: the cleaning pass a snapshot delete kicks): the start
// value is the field in the latest observation of the volume recorded
// BEFORE the step (the one before the operation awaited), not the first
// try's, so a change that lands before the first try still counts; no such
// observation, or no field in it, ends the step unknown. A param
// observe_<name> is passed to every try's observation as <name> (files:
// skipped, peaks: read).
//
// When the field moved, the record names where: change.first, the first
// observation that read the new value, and change.last_before, the last one
// that still read the start value (with start last, possibly the one before
// the step), each {seq, from_mono_ns, mono_ns} of that observe record: the
// move happened after last_before's reading began and before first's ended.
// back "true" (the master restart at scale: a holder fenced, then serving
// again) goes on after the move with the same observation until the field
// reads its start value again, within back_within_seconds (default
// within_seconds) of the move: record part back {outcome ok with first and
// last_before as above, or unknown with why at its bound; tries,
// within_seconds}; the step answers it as back. observe v3_op_ready repeats
// the holder's readiness observation (verb ready, field status.ready).
//
// Coverage: the record (and the back part) says how the wait ended
// (termination: moved or returned, elapsed, cancelled, field_absent,
// no_start), how many tries read the field (readable), read nothing
// (unreadable) or could not be told from another observer's (ambiguous);
// a try dispatched in the window that did not finish within it counts as a
// try that read nothing (late_tries: the window is not covered), and no try
// is dispatched when less of the window is left than twice the last probe
// took (not_dispatched: the boundary reached before a dispatch);
// the largest gap between readable readings over the window (max_gap_ms,
// against gap_bound_ms: max_gap_seconds, default every_seconds + 1) and the
// span they covered; coverage is complete only when the wait ran the whole
// window, every try was readable and no gap is above the bound. Only then
// is a whole-window answer given ("stayed X for W"; "did not come back
// within W"); a partial one says what it sampled ("sampled only: ..."), and
// none read ("no try read").

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// awaitObserves are the observations v3_op_await may repeat, by action,
// with the verb each records.
var awaitObserves = map[string]string{"v3_op_observe": randomrun.VerbObserve, "v3_op_maintenance": "maintenance", "v3_op_ready": "ready"}

// awaitObserve is the handler of the observation v3_op_await repeats (a
// test replaces it).
var awaitObserve = func(action string) tr.ActionHandlerFunc { return blockActions.Handler(action) }

// awaitField reads field ("<part>.<key>") of an observation's result.
func awaitField(res map[string]any, field string) (string, bool) {
	part, key, ok := strings.Cut(field, ".")
	if !ok || part == "" || key == "" {
		return "", false
	}
	v, ok := res[part].(map[string]any)
	if !ok {
		return "", false
	}
	if x, ok := v[key]; ok {
		return fmt.Sprint(x), true
	}
	var lines []string
	switch t := v["text"].(type) {
	case string:
		lines = strings.Split(t, "\n")
	case []any:
		for _, l := range t {
			lines = append(lines, fmt.Sprint(l))
		}
	}
	for _, l := range lines {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(l), key+": "); ok {
			val, _, _ := strings.Cut(rest, ";")
			return strings.TrimSpace(val), true
		}
	}
	return "", false
}

// awaitAbsent: the observation's part of field answers present: false, the
// product's own word that it has no such field (v3_op_maintenance records
// it when the status has no maintenance object, as before #737).
func awaitAbsent(res map[string]any, field string) bool {
	part, _, _ := strings.Cut(field, ".")
	v, ok := res[part].(map[string]any)
	if !ok {
		return false
	}
	present, ok := v["present"].(bool)
	return ok && !present
}

func v3OpAwait(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	vol, field := opParam(act, actx, "volume"), optionalParam(act, "field")
	if vol == "" || field == "" || !strings.Contains(field, ".") {
		return nil, fmt.Errorf("v3_op_await: volume and field (<part>.<key>) are required")
	}
	within := time.Duration(actions.ParseInt(optionalParam(act, "within_seconds"), 60)) * time.Second
	every := time.Duration(actions.ParseInt(optionalParam(act, "every_seconds"), 2)) * time.Second
	action := optionalParam(act, "observe")
	if action == "" {
		action = "v3_op_observe"
	}
	verb, ok := awaitObserves[action]
	if !ok {
		return nil, fmt.Errorf("v3_op_await: observe %q is not one of v3_op_observe, v3_op_maintenance, v3_op_ready", action)
	}
	expect, hold := optionalParam(act, "expect"), optionalParam(act, "hold")
	if expect != "" && expect != "later" {
		return nil, fmt.Errorf("v3_op_await: expect %q is not later", expect)
	}
	if hold != "" && !strings.Contains(hold, ".") {
		return nil, fmt.Errorf("v3_op_await: hold %q is not <part>.<key>", hold)
	}
	start := optionalParam(act, "start")
	if start != "" && start != "last" {
		return nil, fmt.Errorf("v3_op_await: start %q is not last", start)
	}
	back := false
	switch optionalParam(act, "back") {
	case "", "false":
	case "true":
		back = true
	default:
		return nil, fmt.Errorf("v3_op_await: back %q is not true or false", optionalParam(act, "back"))
	}
	if back && expect != "" {
		return nil, fmt.Errorf("v3_op_await: back and expect later together: a later number never comes back")
	}
	backWithin := time.Duration(actions.ParseInt(optionalParam(act, "back_within_seconds"), int(within/time.Second))) * time.Second
	// The largest gap between readable readings that still covers a window
	// (default every_seconds + 1).
	gapBound := every + time.Second
	if g := optionalParam(act, "max_gap_seconds"); g != "" {
		gapBound = time.Duration(actions.ParseInt(g, 0)) * time.Second
	}
	tryParams := map[string]string{"volume": vol}
	for k, v := range act.Params {
		if name, ok := strings.CutPrefix(k, "observe_"); ok && name != "" && name != "volume" {
			tryParams[name] = v
		}
	}
	observe := awaitObserve(action)
	// lastProbe is how long the last probe that finished took: a probe is
	// not dispatched when less than twice that (and 50 ms) is left of its
	// window, so the window ends at its boundary before a dispatch rather
	// than with a probe cut short (which is incomplete evidence).
	var lastProbe time.Duration
	canDispatch := func(end time.Time) bool {
		return end.Sub(nowFn()) > 2*lastProbe+50*time.Millisecond
	}
	// try runs one observation within end and reads back ITS record: the
	// one observe record of verb on the volume appended while the try ran
	// (the history's next seq read before and after it), stamped no later
	// than the bound and not begun before the try. nil with late set when it ended after end (not counted);
	// an empty record (nothing to read) with ambiguous true when another
	// observation of the volume was recorded meanwhile (a concurrent
	// observer: which one is this try's cannot be told), or none was.
	try := func(end time.Time, bound time.Duration, n int) (r *tr.HistoryRecord, ambiguous bool, late string, err error) {
		// The bound holds the observation too: it runs with the time left,
		// and an answer that comes after the bound is not counted.
		left := end.Sub(nowFn())
		startMono, startSeq := actx.History.Now(), actx.History.NextSeq()
		endMono := startMono + int64(left)
		octx, cancel := context.WithTimeout(ctx, max(left, time.Millisecond))
		began := nowFn()
		params := map[string]string{}
		for k, v := range tryParams {
			params[k] = v
		}
		_, err = observe(octx, actx, tr.Action{Action: action, Node: act.Node, Params: params})
		cut := octx.Err() != nil && ctx.Err() == nil
		cancel()
		afterSeq := actx.History.NextSeq()
		if err != nil && !cut {
			return nil, false, "", fmt.Errorf("v3_op_await: %w", err)
		}
		if cut || nowFn().After(end) {
			return nil, false, fmt.Sprintf("the observation of try %d ended after the bound of %s: it read nothing", n, bound), nil
		}
		lastProbe = nowFn().Sub(began)
		rs, err := randomrun.ObservedWithin(actx.History, verb, vol, startSeq, afterSeq)
		if err != nil {
			return nil, false, "", fmt.Errorf("v3_op_await: %w", err)
		}
		switch {
		case len(rs) > 1:
			return &tr.HistoryRecord{Result: map[string]any{}}, true, "", nil
		case len(rs) == 0:
			return &tr.HistoryRecord{Result: map[string]any{}}, false, "", nil
		}
		r = &rs[0]
		if r.MonoNs > endMono || (r.FromNs != 0 && r.FromNs < startMono) {
			return nil, false, fmt.Sprintf("the observation of try %d is stamped outside the try (from %d, at %d; the try ran from %d, its bound %d): not counted", n, r.FromNs, r.MonoNs, startMono, endMono), nil
		}
		if r.Result == nil {
			r.Result = map[string]any{}
		}
		return r, false, "", nil
	}
	var from, to, holdFrom, holdTo, why, late string
	var stayed, moved *tr.HistoryRecord // the last observation that read from; the first that read another value
	var backEnd time.Time               // the return window's end: backWithin after the move's observation
	known, holdKnown, tries, outcome := false, false, 0, tr.OutcomeUnknown
	termination := "" // how the wait ended: moved, elapsed, cancelled, field_absent, no_start
	lateTries := 0    // tries dispatched in the window that ended after its bound
	if start == "last" {
		r, err := randomrun.LastObservedRecord(actx.History, verb, vol)
		if err != nil {
			return nil, fmt.Errorf("v3_op_await: %w", err)
		}
		var res map[string]any
		if r != nil {
			res = r.Result
		}
		if v, ok := awaitField(res, field); ok {
			from, known, stayed = v, true, r
			if hold != "" {
				holdFrom, holdKnown = awaitField(res, hold)
			}
		} else {
			why = fmt.Sprintf("start last: no %s in an observation of %s before the step", field, vol)
			termination = "no_start"
		}
	}
	end := nowFn().Add(within)
	startMono := actx.History.Now()
	cov := &awaitCoverage{start: startMono, end: startMono + int64(within), prev: startMono}
	notDispatched := false
	for why == "" {
		if tries > 0 && !canDispatch(end) {
			// The boundary reached before a dispatch: nothing cut short; the
			// step still ends at the window's end.
			termination, notDispatched = "elapsed", end.Sub(nowFn()) > 0
			if left := end.Sub(nowFn()); left > 0 && !declared.Pause(ctx, left) {
				termination = "cancelled"
			}
			break
		}
		r, amb, l, err := try(end, within, tries+1)
		if err != nil {
			return nil, err
		}
		tries++
		if r == nil {
			// A try dispatched inside the window that did not finish within
			// it: it read nothing, and the window is not covered.
			late, termination = l, "elapsed"
			lateTries++
			cov.late++
			break
		}
		if amb {
			cov.ambiguous++
		}
		res := r.Result
		if awaitAbsent(res, field) {
			// The product answered that it has no such field: no later try
			// can show it move, so the step ends now, unknown.
			why = fmt.Sprintf("%s: field not present (the observation answers present: false)", field)
			termination = "field_absent"
			break
		}
		hv, hok := "", false
		if hold != "" {
			hv, hok = awaitField(res, hold)
		}
		v, ok := awaitField(res, field)
		if !ok && !amb {
			cov.unreadable++
		}
		if ok {
			cov.read(r)
			if !known {
				from, known, stayed = v, true, r
				holdFrom, holdKnown = hv, hok
			} else if v != from {
				to, holdTo, moved = v, hv, r
				// The return window runs from the move's observation, however
				// long the step takes to get to the return wait.
				backEnd = nowFn().Add(backWithin - time.Duration(actx.History.Now()-r.MonoNs))
				switch {
				case expect == "later" && !awaitLater(from, to):
					why = fmt.Sprintf("%s moved from %s to %s: not a later number", field, from, to)
				case hold != "" && (!holdKnown || !hok || hv != holdFrom):
					why = fmt.Sprintf("%s was %q at the start and %q when %s moved: not the intended holder", hold, holdFrom, hv, field)
				default:
					outcome = tr.OutcomeOK
				}
				termination = "moved"
				break
			} else {
				stayed = r
			}
		}
		left := end.Sub(nowFn())
		if left <= 0 {
			termination = "elapsed"
			break
		}
		if !declared.Pause(ctx, min(every, left)) {
			termination = "cancelled"
			break
		}
	}
	rec := map[string]any{"volume": vol, "field": field, "from": from, "tries": tries,
		"outcome": outcome, "within_seconds": int(within.Seconds()), "observe": action, "termination": termination, "late_tries": lateTries}
	if notDispatched {
		rec["not_dispatched"] = "the window's rest was shorter than a probe: no probe dispatched"
	}
	cov.into(rec, termination, gapBound)
	if start != "" {
		rec["start"] = start
	}
	if expect != "" {
		rec["expect"] = expect
	}
	if hold != "" {
		rec["hold"], rec["hold_from"] = hold, holdFrom
	}
	if to != "" {
		rec["to"] = to
		if hold != "" {
			rec["hold_to"] = holdTo
		}
	}
	if moved != nil {
		ch := map[string]any{"first": tryRef(moved)}
		if stayed != nil {
			ch["last_before"] = tryRef(stayed)
		}
		rec["change"] = ch
	}
	switch {
	case why != "":
	case outcome == tr.OutcomeOK:
	case !known:
		why = "the field could not be read from any observation"
	case cov.readable == 0:
		// No try read the field: no evidence either way, never "stayed".
		why = fmt.Sprintf("no try read %s within %s (start value %s)", field, within, from)
	case rec["coverage"] == "complete":
		why = fmt.Sprintf("%s stayed %s for %s", field, from, within)
	default:
		// Readable tries that did not cover the window: what they saw, never
		// a whole-window answer.
		why = cov.sampled(field, from, tries, within, termination, gapBound)
	}
	if late != "" {
		why = strings.TrimPrefix(why+"; "+late, "; ")
	}
	if why != "" {
		rec["why"] = why
	}
	ret := map[string]string{"value": outcome, "from": from, "to": to}
	// back: after the move, the same observation until the field reads its
	// start value again (a fenced holder serving again), within backWithin
	// of the move; its own record part, its own outcome.
	if back && outcome == tr.OutcomeOK {
		b, err := awaitBack(ctx, try, canDispatch, field, from, moved, backEnd, backWithin, every, gapBound)
		if err != nil {
			return nil, err
		}
		rec["back"] = b
		ret["back"] = fmt.Sprint(b["outcome"])
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "await", Volume: vol, Result: rec}); err != nil {
		return nil, err
	}
	return ret, nil
}

// tryRef names one observation of an await: its seq and its clocks (the
// reading lies between from_mono_ns and mono_ns, the history's clock).
func tryRef(r *tr.HistoryRecord) map[string]any {
	return map[string]any{"seq": r.Seq, "from_mono_ns": r.FromNs, "mono_ns": r.MonoNs}
}

// awaitBack repeats the observation after the move until field reads from
// again, until end (within after the move's observation): outcome ok with
// first (that observation) and last_before (the last one that READ another
// value: an observation that could not read the field, or whose own record
// could not be told, is no witness either way), or unknown. "did not come
// back within" is said only when readable polls covered the return window
// (coverage complete); otherwise the part says what was sampled, unknown.
func awaitBack(ctx context.Context, try func(time.Time, time.Duration, int) (*tr.HistoryRecord, bool, string, error), canDispatch func(time.Time) bool, field, from string, moved *tr.HistoryRecord, end time.Time, within, every, gapBound time.Duration) (map[string]any, error) {
	b := map[string]any{"outcome": tr.OutcomeUnknown, "within_seconds": int(within.Seconds())}
	last, tries, termination := moved, 0, ""
	cov := &awaitCoverage{start: moved.MonoNs, end: moved.MonoNs + int64(within), prev: moved.MonoNs}
	for {
		left := end.Sub(nowFn())
		if left <= 0 {
			termination = "elapsed"
			break
		}
		if !declared.Pause(ctx, min(every, left)) {
			termination = "cancelled"
			break
		}
		if !canDispatch(end) {
			// The boundary reached before a dispatch: nothing cut short; the
			// wait still ends at the window's end.
			b["not_dispatched"], termination = "the window's rest was shorter than a probe: no probe dispatched", "elapsed"
			if left := end.Sub(nowFn()); left > 0 && !declared.Pause(ctx, left) {
				termination = "cancelled"
			}
			break
		}
		r, amb, late, err := try(end, within, tries+1)
		if err != nil {
			return nil, err
		}
		tries++
		if r == nil {
			// A try dispatched inside the window that did not finish within
			// it: it read nothing, and the window is not covered.
			b["late"], b["late_tries"], termination = late, 1, "elapsed"
			cov.late++
			break
		}
		v, ok := awaitField(r.Result, field)
		if !ok {
			if amb {
				cov.ambiguous++
			} else {
				cov.unreadable++
			}
			continue
		}
		cov.read(r)
		if v == from {
			b["outcome"], b["first"], termination = tr.OutcomeOK, tryRef(r), "returned"
			break
		}
		last = r
	}
	b["tries"], b["last_before"], b["termination"] = tries, tryRef(last), termination
	cov.into(b, termination, gapBound)
	if b["outcome"] != tr.OutcomeOK {
		switch {
		case cov.readable == 0:
			b["why"] = fmt.Sprintf("no return poll read %s within %s of the move: unknown", field, within)
		case b["coverage"] == "complete":
			b["why"] = fmt.Sprintf("%s did not come back to %s within %s of the move", field, from, within)
		default:
			b["why"] = cov.sampled(field, "not "+from, tries, within, termination, gapBound)
		}
	}
	return b, nil
}

// awaitCoverage is how much of a window (start to end, the history's
// clock) readable readings covered: the gaps between them (from the
// window's start to the first reading's start, between one reading's end
// and the next one's start, from the last reading's end to the window's
// end) and the tries that read nothing (unreadable) or whose own record
// could not be told (ambiguous). A window is covered (complete) only when
// the wait did not end early (cancelled, field absent), every try was
// readable, and no gap is above the bound: then, and only then, a
// whole-window answer ("stayed", "did not come back within") is given.
type awaitCoverage struct {
	start, end, prev      int64
	first, last, maxGap   int64
	readable              int
	unreadable, ambiguous int
	late                  int // probes dispatched in the window that did not finish within it
}

func (c *awaitCoverage) read(r *tr.HistoryRecord) {
	from := r.FromNs
	if from == 0 || from > r.MonoNs {
		from = r.MonoNs
	}
	c.maxGap = max(c.maxGap, from-c.prev)
	if c.readable == 0 {
		c.first = from
	}
	c.readable++
	c.prev, c.last = r.MonoNs, r.MonoNs
}

// into closes the window and writes coverage (complete, partial, none),
// unreadable, max_gap_ms, gap_bound_ms and the covered span.
func (c *awaitCoverage) into(rec map[string]any, termination string, bound time.Duration) {
	gap := max(c.maxGap, c.end-c.prev)
	cov := "partial"
	switch {
	case c.readable == 0:
		cov = "none"
	case termination != "cancelled" && termination != "field_absent" && termination != "no_start" &&
		c.unreadable == 0 && c.ambiguous == 0 && c.late == 0 && gap <= int64(bound):
		cov = "complete"
	}
	// The one readable count: the record's and the coverage's are the same.
	rec["coverage"], rec["readable"], rec["unreadable"], rec["ambiguous"] = cov, c.readable, c.unreadable, c.ambiguous
	rec["max_gap_ms"], rec["gap_bound_ms"] = gap/int64(time.Millisecond), bound.Milliseconds()
	if c.readable > 0 {
		rec["covered_from_mono_ns"], rec["covered_to_mono_ns"] = c.first, c.last
	}
}

// sampled says what partial readings saw, never as a whole-window answer.
func (c *awaitCoverage) sampled(field, saw string, tries int, within time.Duration, termination string, bound time.Duration) string {
	gap := max(c.maxGap, c.end-c.prev)
	return fmt.Sprintf("sampled only: %d of %d tries read %s (%s; %d unreadable, %d ambiguous, %d cut at the bound), covering %.1f s to %.1f s of the %s window "+
		"(largest gap %.1f s, bound %s), ended %s: no whole-window answer",
		c.readable, tries, field, saw, c.unreadable, c.ambiguous, c.late, float64(c.first-c.start)/1e9, float64(c.last-c.start)/1e9, within,
		float64(gap)/1e9, bound, termination)
}

// awaitLater: both are integers and to is the larger.
func awaitLater(from, to string) bool {
	a, err1 := strconv.ParseInt(from, 10, 64)
	b, err2 := strconv.ParseInt(to, 10, 64)
	return err1 == nil && err2 == nil && b > a
}
