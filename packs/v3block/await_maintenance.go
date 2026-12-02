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
// trigger_mono_ns, trigger_wall_ns, delete_*, observed_mono_ns,
// invoke_to_end_observed_ns, every_ms, within_seconds, polls, baseline_from,
// process_id, passes_ok_before, passes_ok_after, pass_at_ns, pass_start_ns,
// pass_ns, paired, pairing_why, attributed, attribution_why,
// pass_deadline_hit, error, planned/removed counts, head_gen, why}:
//   - trigger_mono_ns: the snapshot delete's INVOKE (the pass may start
//     before the delete answers), or the since param, in the history's clock;
//     trigger_wall_ns the same instant in the wall clock (one host: the
//     product's clock too);
//   - invoke_to_end_observed_ns = observed - trigger: from the delete's invoke
//     to the poll that saw a pass END. Its own quantity, NOT the pass's
//     duration: a pass may have been running before the delete, or the
//     delete may kick a later pass while the probe sees an earlier one end;
//   - pass_start_ns, pass_ns, paired: the product's own start (currentStartNs
//     of the last poll that saw the pass running) and end - start, only when
//     the observations bind both to ONE attempt: the end's poll sees no pass
//     running, and the counters moved by exactly one attempt (a clean
//     lastPass and passesOk +1, or a failed one and passesOk unchanged; the
//     product counts only successes, but replaces lastPass on a failure too).
//     Otherwise pass_ns null, paired false, pairing_why. The status records
//     no pass start: two attempts inside one poll gap whose counters look like
//     one are not told apart (every_ms bounds that gap);
//   - attributed: true only when the evidence says the pass seen is the
//     delete's kick: a baseline from the observation before the delete and,
//     after the delete, a poll with no pass running and nothing ended, or a
//     pass seen running that started after the delete's invoke; otherwise
//     null (unknown) with attribution_why (a pass already running before the
//     delete, a pass that ended before the first poll, a first-poll baseline);
//   - process_id: the holder's ProcessID, required non-empty on every poll and
//     on the baseline observation (else that observation is no baseline).
// The baseline is the holder part of the volume's last observation recorded
// before the trigger (passes_ok, last_pass.atNs, process_id), so a pass that
// ends before the first poll still counts; with none, the first poll.
// pass_deadline_hit: the pass seen ended on the product's own pass deadline
// (boundedPass's context, provider_chunk.go:1491-1512 at the pin), its removed
// counts one bounded pass's, not the whole cleaning (the next pass comes an
// interval later, :1475-1483, so the probe does not wait for it).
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

// maintPoll is one read of the holder's maintenance status.
type maintPoll struct {
	process    string
	passes     int64
	inProgress bool
	start      int64
	atNs       int64
	hasAt      bool
	last       map[string]any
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
	p.inProgress, _ = m["inProgress"].(bool)
	p.start, _ = jsonInt(m["currentStartNs"])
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
	node = hostNode(node, h)

	rec := map[string]any{"volume": vol, "every_ms": every, "within_seconds": within, "trigger_mono_ns": trig.triggerMono}
	if useSince {
		rec["trigger"] = "since"
	} else {
		rec["trigger"], rec["delete_seq"], rec["delete_complete_mono_ns"], rec["delete_outcome"] = "snapshot_delete", trig.deleteSeq, trig.completeMono, trig.deleteOutcome
	}
	base := trig.base
	fromObserve := base != nil
	if fromObserve {
		rec["baseline_from"] = "observe before the trigger"
	} else {
		rec["baseline_from"] = "first poll"
		if trig.baseNote != "" {
			rec["baseline_note"] = trig.baseNote
		}
	}
	// the trigger in the product's wall clock (one host: the runner's clock is the holder's), to tell a pass that
	// started after the delete from one already running
	triggerWall := nowFn().UnixNano() - (actx.History.Now() - trig.triggerMono)
	rec["trigger_wall_ns"] = triggerWall
	// evidence gathered before the end is seen: a poll with no pass running and nothing ended (idleAfter), a pass
	// seen running that started at or after the trigger (startAfter) or before it (startBefore), and the last poll
	// that saw a pass running (lastRun)
	var idleAfter, startAfter, startBefore bool
	var lastRun, seen *maintPoll
	var observed int64
	why, polls := "", 0
	end := nowFn().Add(time.Duration(within) * time.Second)
	for {
		p, bad := readMaint(ctx, node, h.Status, vol)
		polls++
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
		if p.inProgress && p.start > 0 {
			run := p
			lastRun = &run
			if p.start >= triggerWall {
				startAfter = true
			} else {
				startBefore = true
			}
		} else if base != &p {
			idleAfter = true
		}
		left := end.Sub(nowFn())
		if left <= 0 {
			why = fmt.Sprintf("no new pass within %ds (passesOk %d, lastPass.atNs %d at the baseline)", within, base.passes, base.atNs)
			break
		}
		if !declared.Pause(ctx, min(time.Duration(every)*time.Millisecond, left)) {
			why = "the step was cancelled before a new pass was seen"
			break
		}
	}
	rec["polls"] = polls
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
		rec["pass_at_ns"] = seen.atNs
		errText, _ := seen.last["error"].(string)
		// the product bounds each pass (boundedPass, context.WithTimeout): a pass that ended on that deadline did
		// part of the cleaning, its removed counts one bounded pass's
		rec["pass_deadline_hit"] = strings.Contains(errText, context.DeadlineExceeded.Error())
		// pairing: the start seen running and the end seen are ONE attempt only when the observations allow no
		// other: the last poll before the end saw the pass running from S, the end's poll sees no pass running, and
		// the counters moved by exactly one attempt (a clean lastPass and passesOk +1, or a failed one and passesOk
		// unchanged). The status records no pass start, so two attempts inside one poll gap whose counters look like
		// one attempt are not told apart: every_ms bounds that gap
		rec["pass_start_ns"], rec["pass_ns"], rec["paired"] = nil, nil, false
		switch d := seen.passes - lastRunPasses(lastRun); {
		case lastRun == nil:
			rec["pairing_why"] = "no poll saw the pass running: its start is not observed"
		case seen.inProgress:
			rec["pairing_why"] = "a pass was running when the end was seen: the end may be another attempt's than the start seen"
		case !seen.hasAt || seen.atNs <= lastRun.start:
			rec["pairing_why"] = "the end seen does not follow the start seen"
		case errText == "" && d != 1 || errText != "" && d != 0:
			rec["pairing_why"] = fmt.Sprintf("passesOk rose %d with the last pass %s: not exactly one attempt since the start seen", d,
				map[bool]string{true: "clean", false: "failed"}[errText == ""])
		default:
			rec["pass_start_ns"], rec["pass_ns"], rec["paired"] = lastRun.start, seen.atNs-lastRun.start, true
		}
		// attribution: the pass seen is the delete's kick only on evidence, from a baseline before the delete
		switch {
		case !fromObserve:
			rec["attributed"], rec["attribution_why"] = nil, "the baseline is the first poll (no observation of the volume with its holder process before the trigger): a pass the trigger kicked may already have ended inside it, so the pass seen may be the next one"
		case idleAfter || startAfter:
			rec["attributed"] = true
		case startBefore:
			rec["attributed"], rec["attribution_why"] = nil, "the pass seen running began before the delete's invoke (a pass already running): the pass seen ending may not be the delete's kick"
		default:
			rec["attributed"], rec["attribution_why"] = nil, "no poll after the delete saw the holder idle or a pass start before the end: the pass that ended may not be the delete's kick"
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
	}
	rec["outcome"] = outcome
	if why != "" {
		rec["why"] = why
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "await_maintenance", Volume: vol, Result: rec}); err != nil {
		return nil, err
	}
	actx.Log("  v3_op_await_maintenance(%s): %s after %d polls, paired %v, attributed %v", vol, outcome, polls, rec["paired"], rec["attributed"])
	return map[string]string{"value": outcome}, nil
}

// lastRunPasses is the passesOk of the last poll that saw a pass running (0 when none did).
func lastRunPasses(p *maintPoll) int64 {
	if p == nil {
		return 0
	}
	return p.passes
}
