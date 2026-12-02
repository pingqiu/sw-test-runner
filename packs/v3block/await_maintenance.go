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
// trigger_mono_ns, delete_*, observed_mono_ns, elapsed_ns, every_ms,
// within_seconds, polls, baseline_from, passes_ok_before, passes_ok_after,
// pass_at_ns, pass_start_ns, pass_ns, error, planned/removed counts,
// head_gen, why}:
//   - trigger_mono_ns: the snapshot delete's INVOKE (the pass may start
//     before the delete answers), or the since param, in the history's clock;
//   - observed_mono_ns: the history's clock when the poll that saw the new
//     pass answered; elapsed_ns = observed - trigger, an UPPER bound on the
//     pass's duration, every_ms (plus one status read) its resolution;
//   - pass_start_ns, pass_ns: when a poll saw the pass running
//     (inProgress, its currentStartNs) and the pass it then saw end is the
//     only one in between (passesOk rose by at most one), the product's own
//     start and its end - start; null otherwise (a pass that began and ended
//     between two polls is timed by elapsed_ns alone).
// The baseline is the holder part of the volume's last observation recorded
// before the trigger (passes_ok, last_pass.atNs, process_id), so a pass
// that ends before the first poll still counts; with none, the first poll,
// and then the record says attributed false (with attribution_why) unless
// that poll showed a pass running: a kicked pass that already ended is inside
// such a baseline, and the pass seen may be the next one. pass_deadline_hit:
// the pass seen ended on the product's own pass deadline (boundedPass's
// context, provider_chunk.go:1491-1512 at the pin), its removed counts one
// bounded pass's, not the whole cleaning (the next pass comes an interval
// later, :1475-1483, so the probe does not wait for it).
// Outcome ok when a new pass is seen; unknown at the bound with none, or at
// once when the status has no maintenance object, does not read, or names
// another holder process than the baseline's (its passesOk is another
// process's count). It reads no log and changes nothing: an observation.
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
	// awaitMaintEveryMS is the default poll interval (param every_ms): the resolution of elapsed_ns, one status read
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
		if last, isMap := h["last_pass"].(map[string]any); isMap {
			b.atNs, b.hasAt = jsonInt(last["atNs"])
		}
		t.base = b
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
	if base != nil {
		rec["baseline_from"] = "observe before the trigger"
	} else {
		rec["baseline_from"] = "first poll"
	}
	var startSeen int64
	// attribution: a baseline from the observation before the trigger holds no pass the trigger kicked; a
	// baseline from the first poll does unless that poll shows a pass running (the kicked one, still going)
	attributed, attributionWhy := trig.base != nil, ""
	var seen *maintPoll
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
		if p.inProgress && p.start > 0 && startSeen == 0 {
			startSeen = p.start
		}
		switch {
		case base == nil:
			base = &p
			if p.inProgress && p.start > 0 {
				attributed = true
			} else {
				attributionWhy = "the baseline is the first poll (no observation of the volume before the trigger), which showed no pass running: a pass the trigger kicked that already ended is inside the baseline, so the pass seen may be the next one"
			}
		case base.process != "" && p.process != base.process:
			why = fmt.Sprintf("the holder's process is %q, not the baseline's %q: its passesOk is another process's count", p.process, base.process)
		case p.passes > base.passes || p.hasAt && (!base.hasAt || p.atNs != base.atNs):
			seen, observed = &p, actx.History.Now()
		}
		if why != "" || seen != nil {
			break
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
		rec["passes_ok_after"] = seen.passes
		rec["observed_mono_ns"], rec["elapsed_ns"] = observed, observed-trig.triggerMono
		rec["pass_at_ns"] = seen.atNs
		rec["attributed"] = attributed
		if !attributed {
			rec["attribution_why"] = attributionWhy
		}
		// the product bounds each pass (boundedPass, context.WithTimeout): a pass that ended on that deadline did
		// part of the cleaning, its removed counts one bounded pass's
		errText, _ := seen.last["error"].(string)
		rec["pass_deadline_hit"] = strings.Contains(errText, context.DeadlineExceeded.Error())
		rec["pass_start_ns"], rec["pass_ns"] = nil, nil
		if startSeen > 0 && seen.hasAt && seen.atNs > startSeen && seen.passes-base.passes <= 1 {
			rec["pass_start_ns"], rec["pass_ns"] = startSeen, seen.atNs-startSeen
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
	actx.Log("  v3_op_await_maintenance(%s): %s after %d polls %v", vol, outcome, polls, rec["elapsed_ns"])
	return map[string]string{"value": outcome}, nil
}
