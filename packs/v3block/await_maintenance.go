package v3block

// v3_op_await_maintenance (V0, F12): the runner's timing of ONE holder
// maintenance pass. The product records no pass duration and has no
// on-demand pass; a snapshot delete through the holder kicks one
// (core/host/volume/chunk_control.go:799 at the pinned product, KickMaintenance
// inside the delete, before its answer; product main also kicks while a delete
// operation resumes). The step polls the holder's GET
// /status/durable?volume=V, Chunk.Maintenance
// (core/frontend/durable/maintenance_status.go:13-35), every every_ms until
// a new pass is seen: passesOk above the baseline, or lastPass.atNs moved (a
// failed pass ends too, uncounted, its error recorded as data). lastPass.atNs
// is the unix ns when the pass ENDED (maintenance_status.go:23, set in end()
// at :64); currentStartNs is the running pass's start (:16, set in begin() at
// :58), zero when idle. Lines at the pinned product (actions.json read_at).
//
// Its one observe record await_maintenance {volume, outcome, trigger,
// trigger_mono_ns, trigger_runner_wall_ns, delete_*, observed_mono_ns,
// invoke_to_end_observed_ns, every_ms, within_seconds, polls, baseline_from,
// process_id, passes_ok_before, passes_ok_after, observed_start_ns,
// observed_end_ns, observed_start_to_end_ns, observed_start_to_end_note,
// pass_ns (always null), paired (always false), pairing_why,
// started_after_invoke, started_after_invoke_why, polls_without_state,
// pass_error_names_deadline, pass_values_why, error,
// planned/removed counts, head_gen, why}. It claims no single pass and no
// cause, only observations and their order:
//   - trigger_mono_ns: the snapshot delete's INVOKE, or the since param, in the
//     history's clock; trigger_runner_wall_ns the same instant in the RUNNER's
//     wall clock (never the holder's: the holder may run on another node, and
//     no common clock is proven);
//   - invoke_to_end_observed_ns = observed - trigger: from the delete's invoke
//     to the poll that saw a pass END;
//   - observed_start_ns (the currentStartNs a poll saw running),
//     observed_end_ns (lastPass.atNs, when the pass ENDED) and
//     observed_start_to_end_ns: from a start seen running to an end seen. It
//     may span more than one attempt: the status records no pass start
//     (lastPass has none), so a failed attempt and another wholly between two
//     polls look like one, and a start seen may belong to an earlier attempt.
//     No pass duration is ever claimed (pass_ns null, paired false);
//   - started_after_invoke: ORDER, not cause, on runner order only: true when a
//     poll after the invoke saw the holder idle (inProgress false,
//     currentStartNs 0) and none ended, and a later poll saw the end; null
//     otherwise, with its why. The holder's start and end times are in its
//     own clock, not proven common with the runner's, so they decide no order
//     against the invoke (never true or false from them alone). A poll is an
//     idle witness only with a boolean inProgress false and currentStartNs 0,
//     a running witness (its start seen) only with inProgress true and a
//     positive currentStartNs; any other poll is neither (polls_without_state).
//     A periodic pass may start after the invoke too, and the delete may kick
//     a later pass or coalesce with a running one, so neither the counts nor
//     the spans are the delete's;
//   - process_id: the holder's ProcessID, required non-empty on every poll and
//     on the baseline observation (else that observation is no baseline).
// The baseline is the holder part of the volume's last observation recorded
// before the trigger (passes_ok, last_pass.atNs, process_id), so a pass that
// ends before the first poll still counts; with none, the first poll.
// pass_error_names_deadline: the error of the pass seen names a deadline (the
// context's "deadline exceeded"): the product's pass bound (boundedPass's
// context, provider_chunk.go:1491-1512 at the pin) or a per-call deadline
// inside the pass, which the text cannot tell apart; no claim that the pass
// bound was hit. A pass that ended early did part of the cleaning (the next
// pass comes an interval later, :1475-1483, so the probe does not wait for it).
// The pass's values (its counts, error, head_gen, pass_error_names_deadline,
// invoke_to_end_observed_ns and the observed start, end and span) are reported
// only when started_after_invoke is true; otherwise they are null with
// pass_values_why: a periodic pass that ended between the baseline observation
// and the delete is new at the first poll, and its values are not the delete's.
// Every status read is bounded by the time left to within_seconds, and an
// answer read at or after the bound is not accepted.
// Outcome ok when a new pass is seen; unknown at the bound with none, or at
// once when the status has no maintenance object, does not read, names no
// holder process, or names another than the baseline's (its passesOk is
// another process's count). It reads no log and changes nothing.
// Params: volume, since (a mono ns; default the volume's last snapshot
// delete), every_ms (100), within_seconds (180, at most 3600).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

const (
	// awaitMaintEveryMS is the default poll interval (param every_ms): the resolution of every observation, one status read
	// per poll.
	awaitMaintEveryMS = 100
	// awaitMaintWithinSeconds is the default bound on the wait for the pass (param within_seconds; v0-scale passes
	// its cleaning_wait): above the product's fixed 1 min pass bound (the time-bound census, F12) plus the 30 s a
	// kicked pass that found a cut session open waits to try again (core/frontend/durable/provider_chunk.go:1271,
	// maintenanceKickRetry), twice over.
	awaitMaintWithinSeconds = 180
	// awaitMaintMaxSeconds is the largest bound a step may set (the probe is not the hourly timer's wait).
	awaitMaintMaxSeconds = 3600
)

// maintPassValues are the record's values of the pass seen: reported only when started_after_invoke is true.
var maintPassValues = []string{"error", "planned", "removed", "planned_chunks", "planned_roots", "planned_segments", "planned_lists",
	"removed_chunks", "removed_roots", "removed_segments", "removed_lists", "head_gen", "pass_error_names_deadline",
	"invoke_to_end_observed_ns", "observed_start_ns", "observed_end_ns", "observed_start_to_end_ns"}

// maintState is what one poll says of the running pass, when its fields are valid.
type maintState int

const (
	maintStateNone    maintState = iota // no valid inProgress / currentStartNs: no witness
	maintStateIdle                      // inProgress false, currentStartNs 0
	maintStateRunning                   // inProgress true, currentStartNs positive
)

// maintPoll is one read of the holder's maintenance status.
type maintPoll struct {
	process  string
	passes   int64
	state    maintState
	stateWhy string
	start    int64
	atNs     int64
	hasAt    bool
	last     map[string]any
}

// readMaint reads the holder's maintenance object for vol; why is set when it cannot.
func readMaint(ctx context.Context, node runner, statusAddr, vol string) (maintPoll, string) {
	stdout, _, code, err := node.Run(ctx, fmt.Sprintf("curl -s -m 2 %s", shellQuote("http://"+statusAddr+"/status/durable?volume="+vol)))
	if err != nil || code != 0 {
		return maintPoll{}, fmt.Sprintf("the holder's status did not answer (exit %d %v)", code, err)
	}
	d := json.NewDecoder(bytes.NewReader([]byte(stdout)))
	d.UseNumber()
	var b struct {
		ProcessID string `json:"ProcessID"`
		Volumes   []struct {
			VolumeID string
			Chunk    struct {
				Maintenance map[string]any
			}
		}
	}
	if d.Decode(&b) != nil {
		return maintPoll{}, "the holder's status is not JSON"
	}
	var m map[string]any
	n := 0
	for _, v := range b.Volumes {
		if v.VolumeID == vol {
			n++
			m = v.Chunk.Maintenance
		}
	}
	if n != 1 {
		return maintPoll{}, fmt.Sprintf("the holder's status has %d entries for %s", n, vol)
	}
	if m == nil {
		return maintPoll{}, "the holder's status has no maintenance object"
	}
	if b.ProcessID == "" {
		return maintPoll{}, "the holder's status names no process (ProcessID absent, null or empty): its passesOk is no known process's count"
	}
	p := maintPoll{process: b.ProcessID}
	var ok bool
	if p.passes, ok = jsonInt(m["passesOk"]); !ok {
		return maintPoll{}, "the maintenance object has no passesOk"
	}
	// the running pass, only from valid fields (maintenance_status.go:15-16: inProgress a boolean, currentStartNs the
	// running pass's unix ns start, zero when idle)
	inProgress, isBool := m["inProgress"].(bool)
	start, startOK := jsonInt(m["currentStartNs"])
	switch {
	case !isBool:
		p.stateWhy = "inProgress is not a boolean"
	case inProgress && startOK && start > 0:
		p.state, p.start = maintStateRunning, start
	case inProgress:
		p.stateWhy = "inProgress true without a positive currentStartNs"
	case startOK && start == 0:
		p.state = maintStateIdle
	default:
		p.stateWhy = "inProgress false with currentStartNs not 0"
	}
	if last, isMap := m["lastPass"].(map[string]any); isMap {
		p.last = last
		p.atNs, p.hasAt = jsonInt(last["atNs"])
	}
	return p, ""
}

// jsonInt is v as an int64 when it is a JSON integer (json.Number or an integral float64).
func jsonInt(v any) (int64, bool) {
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	case float64:
		if x == float64(int64(x)) {
			return int64(x), true
		}
	}
	return 0, false
}

// maintTrigger is what the history says of the step's start: the trigger and the baseline before it.
type maintTrigger struct {
	triggerMono, deleteSeq, completeMono int64
	deleteOutcome                        string
	base                                 *maintPoll
	baseNote                             string
}

// readMaintTrigger finds the volume's last snapshot delete (unless since is set) and the holder part of the
// volume's last observation recorded before the trigger.
func readMaintTrigger(path, vol string, since int64, useSince bool) (maintTrigger, error) {
	f, err := os.Open(path)
	if err != nil {
		return maintTrigger{}, err
	}
	defer f.Close()
	type rec struct {
		Seq     int64          `json:"seq"`
		Kind    string         `json:"kind"`
		Of      int64          `json:"of"`
		Verb    string         `json:"verb"`
		Volume  string         `json:"volume"`
		MonoNs  int64          `json:"mono_ns"`
		Outcome string         `json:"outcome"`
		Result  map[string]any `json:"result"`
	}
	var recs []rec
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 1<<20), 64<<20)
	for s.Scan() {
		d := json.NewDecoder(bytes.NewReader(s.Bytes()))
		d.UseNumber()
		var r rec
		if d.Decode(&r) == nil {
			recs = append(recs, r)
		}
	}
	if err := s.Err(); err != nil {
		return maintTrigger{}, err
	}
	t := maintTrigger{triggerMono: since}
	limitSeq := int64(1 << 62)
	if !useSince {
		for _, r := range recs {
			if r.Kind == tr.HistoryInvoke && r.Verb == "snapshot_delete" && r.Volume == vol {
				t.triggerMono, t.deleteSeq = r.MonoNs, r.Seq
			}
		}
		if t.deleteSeq == 0 {
			return maintTrigger{}, fmt.Errorf("no snapshot delete of %s in the history before the step (or set since)", vol)
		}
		limitSeq = t.deleteSeq
		for _, r := range recs {
			if r.Kind == tr.HistoryComplete && r.Of == t.deleteSeq {
				t.completeMono, t.deleteOutcome = r.MonoNs, r.Outcome
			}
		}
	}
	for _, r := range recs {
		if r.Kind != tr.HistoryObserve || r.Verb != "observe" || r.Volume != vol || r.Seq >= limitSeq || (useSince && r.MonoNs > since) {
			continue
		}
		h, _ := r.Result["holder"].(map[string]any)
		passes, ok := jsonInt(h["passes_ok"])
		if !ok {
			continue
		}
		b := &maintPoll{passes: passes}
		b.process, _ = h["process_id"].(string)
		if b.process == "" {
			// no typed holder identity: its passes_ok is no known process's count, so it is no baseline
			t.base, t.baseNote = nil, fmt.Sprintf("the observation before the trigger (seq %d) names no holder process: not the baseline", r.Seq)
			continue
		}
		if last, isMap := h["last_pass"].(map[string]any); isMap {
			b.atNs, b.hasAt = jsonInt(last["atNs"])
		}
		t.base, t.baseNote = b, ""
	}
	return t, nil
}

func v3OpAwaitMaintenance(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, errors.New("v3_op_await_maintenance: no history (typed operations run only with a run bundle)")
	}
	vol := opParam(act, actx, "volume")
	if vol == "" {
		return nil, errors.New("v3_op_await_maintenance: volume is required")
	}
	every := awaitMaintEveryMS
	if s := optionalParam(act, "every_ms"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > 10000 {
			return nil, fmt.Errorf("v3_op_await_maintenance: every_ms %q (1 to 10000)", s)
		}
		every = n
	}
	within := awaitMaintWithinSeconds
	if s := optionalParam(act, "within_seconds"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > awaitMaintMaxSeconds {
			return nil, fmt.Errorf("v3_op_await_maintenance: within_seconds %q (1 to %d)", s, awaitMaintMaxSeconds)
		}
		within = n
	}
	var since int64
	useSince := optionalParam(act, "since") != ""
	if useSince {
		n, err := strconv.ParseInt(optionalParam(act, "since"), 10, 64)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("v3_op_await_maintenance: since %q is not a mono ns", optionalParam(act, "since"))
		}
		since = n
	}
	v, err := loadVolume(actx, vol)
	if err != nil {
		return nil, fmt.Errorf("v3_op_await_maintenance: %w", err)
	}
	if v.Cur < 0 || v.Cur >= len(v.Hosts) {
		return nil, fmt.Errorf("v3_op_await_maintenance: volume %s has no current host", vol)
	}
	trig, err := readMaintTrigger(actx.History.Path(), vol, since, useSince)
	if err != nil {
		return nil, fmt.Errorf("v3_op_await_maintenance: %w", err)
	}
	node, err := opNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_op_await_maintenance: %w", err)
	}
	h := v.Hosts[v.Cur]
	node = hostNode(actx, node, h)

	rec := map[string]any{"volume": vol, "every_ms": every, "within_seconds": within, "trigger_mono_ns": trig.triggerMono}
	if useSince {
		rec["trigger"] = "since"
	} else {
		rec["trigger"], rec["delete_seq"], rec["delete_complete_mono_ns"], rec["delete_outcome"] = "snapshot_delete", trig.deleteSeq, trig.completeMono, trig.deleteOutcome
	}
	base := trig.base
	if base != nil {
		rec["baseline_from"] = "observe before the trigger"
	} else {
		rec["baseline_from"] = "first poll"
		if trig.baseNote != "" {
			rec["baseline_note"] = trig.baseNote
		}
	}
	// the trigger in the RUNNER's wall clock, as data only: the holder may run on another node and no common clock is
	// proven, so it is never compared with the holder's start or end times
	rec["trigger_runner_wall_ns"] = nowFn().UnixNano() - (actx.History.Now() - trig.triggerMono)
	// evidence gathered before the end is seen, in runner order only: a poll with the holder idle and nothing ended
	// (idleAfter), the last poll that saw a pass running (lastRun, its start the holder's clock), and the polls whose
	// fields name no valid state (noState)
	var idleAfter bool
	var lastRun, seen *maintPoll
	var observed int64
	why, polls, noState, stateWhy := "", 0, 0, ""
	end := nowFn().Add(time.Duration(within) * time.Second)
	noPass := func() string {
		if base == nil {
			return fmt.Sprintf("no new pass within %ds (no baseline read)", within)
		}
		return fmt.Sprintf("no new pass within %ds (passesOk %d, lastPass.atNs %d at the baseline)", within, base.passes, base.atNs)
	}
	// every read gets the time left to the bound
	pctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	for {
		p, bad := readMaint(pctx, node, h.Status, vol)
		polls++
		// an answer read at or after the bound (or on a cancelled step) is not accepted: a late positive stays unknown
		if ctx.Err() != nil {
			why = "the step was cancelled before a new pass was seen"
			break
		}
		if pctx.Err() != nil || !nowFn().Before(end) {
			why = noPass() + ": a read that answered at or after the bound is not accepted"
			break
		}
		if bad != "" {
			why = bad
			break
		}
		ended := false
		switch {
		case base == nil:
			base = &p
		case p.process != base.process:
			why = fmt.Sprintf("the holder's process is %q, not the baseline's %q: its passesOk is another process's count", p.process, base.process)
		case p.passes > base.passes || p.hasAt && (!base.hasAt || p.atNs != base.atNs):
			ended, seen, observed = true, &p, actx.History.Now()
		}
		if why != "" || ended {
			break
		}
		switch p.state {
		case maintStateRunning:
			run := p
			lastRun = &run
		case maintStateIdle:
			// every poll is after the invoke (runner order): one with no pass running (the baseline poll included)
			// means the pass that ends later began after it
			idleAfter = true
		default:
			noState, stateWhy = noState+1, p.stateWhy
		}
		left := end.Sub(nowFn())
		if left <= 0 {
			why = noPass()
			break
		}
		if !declared.Pause(ctx, min(time.Duration(every)*time.Millisecond, left)) {
			why = "the step was cancelled before a new pass was seen"
			break
		}
	}
	rec["polls"], rec["polls_without_state"] = polls, noState
	if base != nil {
		rec["passes_ok_before"] = base.passes
	}
	outcome := tr.OutcomeUnknown
	if seen != nil {
		outcome = tr.OutcomeOK
		rec["process_id"] = seen.process
		rec["passes_ok_after"] = seen.passes
		// the runner's span from the delete's invoke to the poll that saw a pass end: not the pass's duration (a pass
		// may have been running before the delete, or the delete may kick a later one)
		rec["observed_mono_ns"], rec["invoke_to_end_observed_ns"] = observed, observed-trig.triggerMono
		errText, _ := seen.last["error"].(string)
		// the pass's error names a deadline: the product's pass bound (boundedPass, context.WithTimeout) or a per-call
		// deadline inside the pass, which the text cannot tell apart, so no claim that the pass bound was hit
		rec["pass_error_names_deadline"] = strings.Contains(errText, context.DeadlineExceeded.Error())
		// the observations, under names that claim no single pass: the start a poll saw running, the end a poll saw
		// (lastPass.atNs), and their difference
		rec["observed_start_ns"], rec["observed_end_ns"], rec["observed_start_to_end_ns"] = nil, nil, nil
		if seen.hasAt {
			rec["observed_end_ns"] = seen.atNs
		}
		if lastRun != nil {
			rec["observed_start_ns"] = lastRun.start
			if seen.hasAt && seen.atNs > lastRun.start {
				rec["observed_start_to_end_ns"] = seen.atNs - lastRun.start
			}
		}
		rec["observed_start_to_end_note"] = "from a start seen running to an end seen; may span more than one attempt (never a pass's duration)"
		// no pass duration, ever: the status records no pass start, so a failed attempt and another wholly between
		// two polls look like one, and a start seen may belong to an earlier attempt
		rec["pass_ns"], rec["paired"] = nil, false
		rec["pairing_why"] = "the status records no pass start (lastPass has none): a failed attempt and another wholly between two polls look like one, and a start seen may belong to an earlier attempt, so no observation here is one pass's duration"
		// order, not cause: whether the pass that ended began after the delete's invoke (a periodic pass may start
		// after it too, and the delete may kick a later pass or coalesce with a running one), on runner order only
		if idleAfter {
			rec["started_after_invoke"], rec["started_after_invoke_why"] = true, "a poll after the invoke saw the holder idle and none ended, then a later poll saw the end (runner order): the pass that ended began after the invoke"
		} else {
			w := "no poll after the invoke saw the holder idle before the end; the holder's start and end times are in its own clock, not proven common with the runner's (the holder may run on another node), so their order against the invoke is not known"
			if noState > 0 {
				w += fmt.Sprintf("; %d poll(s) had no valid inProgress/currentStartNs and witness nothing (the last: %s)", noState, stateWhy)
			}
			rec["started_after_invoke"], rec["started_after_invoke_why"] = nil, w
		}
		for k, src := range map[string]string{"error": "error", "planned": "planned", "removed": "removed", "planned_chunks": "plannedChunks",
			"planned_roots": "plannedRoots", "planned_segments": "plannedSegments", "planned_lists": "plannedLists", "removed_chunks": "removedChunks",
			"removed_roots": "removedRoots", "removed_segments": "removedSegments", "removed_lists": "removedLists", "head_gen": "headGen"} {
			if x, ok := seen.last[src]; ok {
				if n, isInt := jsonInt(x); isInt {
					rec[k] = n
				} else {
					rec[k] = x
				}
			}
		}
		// the pass's values only with runner evidence that it began after the invoke: a periodic pass that ended
		// between the baseline observation and the delete is new at the first poll, and its values are not the
		// delete's pass's (F12 compares two passes, each with its own kick)
		if !idleAfter {
			for _, k := range maintPassValues {
				rec[k] = nil
			}
			rec["pass_values_why"] = "no runner evidence the pass started after the invoke (started_after_invoke not true): the pass seen may have ended before the delete"
		}
	}
	rec["outcome"] = outcome
	if why != "" {
		rec["why"] = why
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "await_maintenance", Volume: vol, Result: rec}); err != nil {
		return nil, err
	}
	actx.Log("  v3_op_await_maintenance(%s): %s after %d polls, started_after_invoke %v", vol, outcome, polls, rec["started_after_invoke"])
	return map[string]string{"value": outcome}, nil
}
