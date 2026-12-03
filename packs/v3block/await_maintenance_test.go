package v3block

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// maintStatus is the holder's GET /status/durable answer for v1 with a maintenance object (the product's
// core/frontend/durable/maintenance_status.go shape); m nil: no maintenance object at all. process "-": no ProcessID
// key at all; "null": a JSON null.
func maintStatus(process string, m map[string]any) fakeAnswer {
	chunk := map[string]any{}
	if m != nil {
		chunk["Maintenance"] = m
	}
	b := map[string]any{"Volumes": []any{map[string]any{"VolumeID": "v1", "Chunk": chunk}}}
	switch process {
	case "-":
	case "null":
		b["ProcessID"] = nil
	default:
		b["ProcessID"] = process
	}
	out, _ := json.Marshal(b)
	return ok(string(out))
}

func lastPass(at int64, errText string) map[string]any {
	return map[string]any{"atNs": at, "planned": 4, "removed": 3, "plannedChunks": 2, "plannedRoots": 1, "plannedSegments": 1, "plannedLists": 0,
		"removedChunks": 2, "removedRoots": 1, "removedSegments": 0, "removedLists": 0, "error": errText, "headGen": 7}
}

// The product's wall clock in these controls: a pass that started after the delete's invoke (after) or long before it
// (before); old is a pass that ended before the run. A day apart from the package's start, so the order holds however
// late in a test run these controls run.
var (
	wallNow = time.Now().UnixNano()
	after   = wallNow + int64(24*time.Hour)
	before  = wallNow - int64(24*time.Hour)
	old     = wallNow - int64(48*time.Hour)
)

func idle(passes int64, at int64, errText string) map[string]any {
	return map[string]any{"passesOk": passes, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(at, errText)}
}

func maintRunning(passes int64, start int64, at int64, errText string) map[string]any {
	return map[string]any{"passesOk": passes, "inProgress": true, "currentStartNs": start, "lastPass": lastPass(at, errText)}
}

// observeV1 seeds the observation of v1 before the delete: the holder part the probe takes as its baseline.
func observeV1(process any) func(h *tr.History) {
	return func(h *tr.History) {
		holder := map[string]any{"passes_ok": 3, "last_pass": lastPass(old, "")}
		if process != nil {
			holder["process_id"] = process
		}
		_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "c1", Verb: "observe", Volume: "v1", Result: map[string]any{"holder": holder}})
	}
}

func deleteV1(h *tr.History) {
	seq, _ := h.Invoke(tr.HistoryRecord{Client: "c1", Op: "SnapshotRemoval.DeleteSnap", Verb: "snapshot_delete", Volume: "v1", Args: map[string]any{"name": "s1"}})
	_ = h.Complete(seq, tr.OutcomeOK, nil)
}

// probeRun seeds a history (by default the observation of v1 before the delete, then the delete's invoke and
// completion), runs v3_op_await_maintenance against node, and answers its record.
func probeRun(t *testing.T, node *fakeNode, params map[string]string, seed func(h *tr.History)) (map[string]string, map[string]any, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := tr.OpenHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	v, _, _ := testVolume()
	saveVolume(actx, v)
	if seed == nil {
		seed = func(h *tr.History) { observeV1("P1")(h); deleteV1(h) }
	}
	seed(h)
	old := opNode
	opNode = func(*tr.ActionContext, string) (runner, error) { return node, nil }
	defer func() { opNode = old }()
	p := map[string]string{"volume": "v1", "every_ms": "1", "within_seconds": "2"}
	for k, x := range params {
		p[k] = x
	}
	out, runErr := v3OpAwaitMaintenance(context.Background(), actx, tr.Action{Action: "v3_op_await_maintenance", Node: "host", Params: p})
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var rec map[string]any
	var trigger, done float64
	s := bufio.NewScanner(f)
	for s.Scan() {
		var r map[string]any
		_ = json.Unmarshal(s.Bytes(), &r)
		if r["verb"] == "snapshot_delete" && r["kind"] == "invoke" {
			trigger = r["mono_ns"].(float64)
		}
		if r["verb"] == "snapshot_delete" && r["kind"] == "complete" {
			done = r["mono_ns"].(float64)
		}
		if r["verb"] == "await_maintenance" {
			if r["kind"] != "observe" || r["volume"] != "v1" || r["op"] != nil {
				t.Fatalf("the probe's record is not an observation of v1 without an op: %v", r)
			}
			rec, _ = r["result"].(map[string]any)
			if rec != nil {
				rec["_mono_ns"] = r["mono_ns"]
				rec["_delete_invoke"], rec["_delete_complete"] = trigger, done
			}
		}
	}
	return out, rec, runErr
}

func ns64(n int64) float64 { return float64(n) }

// The observations, recorded under names that claim no single pass: the start a poll saw running, the end a poll
// saw (lastPass.atNs), their difference (from a start seen running to an end seen; it may span more than one attempt),
// the span from the delete's invoke to the poll that saw the end, and whether the pass that ended began after the
// invoke. No pass duration is ever claimed: the status records no pass start.
func TestAwaitMaintenanceRecordsTheObservations(t *testing.T) {
	n := (&fakeNode{}).on("status/durable",
		maintStatus("P1", idle(3, old, "")),
		maintStatus("P1", maintRunning(3, after, old, "")),
		maintStatus("P1", maintRunning(3, after, old, "")),
		maintStatus("P1", idle(4, after+4000, "")))
	out, r, err := probeRun(t, n, nil, nil)
	if err != nil || out["value"] != tr.OutcomeOK || r == nil {
		t.Fatalf("%v %v %v", out, err, r)
	}
	if !n.issued("curl -s -m 2 'http://127.0.0.1:21012/status/durable?volume=v1'") {
		t.Fatalf("not the holder's status read: %v", n.calls)
	}
	want := map[string]any{"outcome": "ok", "trigger": "snapshot_delete", "baseline_from": "observe before the trigger",
		"passes_ok_before": 3.0, "passes_ok_after": 4.0, "observed_start_ns": ns64(after), "observed_end_ns": ns64(after + 4000),
		"observed_start_to_end_ns": 4000.0, "pass_ns": nil, "paired": false, "started_after_invoke": true,
		"error": "", "planned": 4.0, "removed": 3.0, "planned_chunks": 2.0, "removed_chunks": 2.0, "head_gen": 7.0, "polls": 4.0, "process_id": "P1"}
	for k, w := range want {
		if r[k] != w {
			t.Errorf("%s = %v, want %v (%v)", k, r[k], w, r)
		}
	}
	for _, k := range []string{"elapsed_ns", "pass_start_ns", "pass_at_ns", "attributed", "attribution_why"} {
		if _, ok := r[k]; ok {
			t.Errorf("%s is recorded: it claims what the status cannot show (%v)", k, r)
		}
	}
	if why, _ := r["pairing_why"].(string); !strings.Contains(why, "records no pass start") {
		t.Errorf("pairing_why %q", r["pairing_why"])
	}
	if note, _ := r["observed_start_to_end_note"].(string); !strings.Contains(note, "may span more than one attempt") {
		t.Errorf("observed_start_to_end_note %q", r["observed_start_to_end_note"])
	}
	tr0, obs, span := r["trigger_mono_ns"].(float64), r["observed_mono_ns"].(float64), r["invoke_to_end_observed_ns"].(float64)
	if tr0 != r["_delete_invoke"] || r["delete_complete_mono_ns"] != r["_delete_complete"] || span != obs-tr0 || span <= 0 || obs > r["_mono_ns"].(float64) {
		t.Errorf("trigger %v (invoke %v), span %v, observed %v, record %v", tr0, r["_delete_invoke"], span, obs, r["_mono_ns"])
	}
	if tw, _ := r["trigger_wall_ns"].(float64); tw <= ns64(old) || tw > ns64(after) {
		t.Errorf("trigger_wall_ns %v", r["trigger_wall_ns"])
	}
}

// A fails and B runs wholly between two polls, B succeeding or failing: the status after them is the same as after
// one attempt's, so no observation shows a single pass: never a pass duration, the observations as they are.
func TestAwaitMaintenanceNeverClaimsOnePass(t *testing.T) {
	cases := map[string][]fakeAnswer{
		"one successful attempt (as it may look)":       {maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P1", idle(4, after+4000, ""))},
		"failed A, then successful B between the polls": {maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P1", idle(4, after+4000, ""))},
		"one failed attempt (as it may look)":           {maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P1", idle(3, after+4000, "busy: a cut session is open"))},
		"failed A, then failed B between the polls":     {maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P1", idle(3, after+4000, "busy: a cut session is open"))},
		"A running, then the end seen while B runs":     {maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P1", maintRunning(3, after+9000, after+5000, "busy"))},
		"counters of two attempts (clean, passesOk +2)": {maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P1", idle(5, after+4000, ""))},
	}
	for name, polls := range cases {
		t.Run(name, func(t *testing.T) {
			out, r, _ := probeRun(t, (&fakeNode{}).on("status/durable", polls...), nil, nil)
			if out["value"] != tr.OutcomeOK || r["pass_ns"] != nil || r["paired"] != false || r["observed_start_ns"] != ns64(after) {
				t.Fatalf("%v %v", out, r)
			}
		})
	}
}

// started_after_invoke is ORDER, not cause: whether the pass that ended began after the delete's invoke. True when a
// poll after the invoke saw the holder idle with nothing ended, or saw a pass running that started after it; false when
// the end seen is before the invoke; else null with why.
func TestAwaitMaintenanceStartedAfterInvoke(t *testing.T) {
	firstPoll := func(h *tr.History) { deleteV1(h) }
	for name, c := range map[string]struct {
		polls []fakeAnswer
		seed  func(*tr.History)
		want  any
	}{
		"idle after the invoke, then the end":   {[]fakeAnswer{maintStatus("P1", idle(3, old, "")), maintStatus("P1", idle(4, after+4000, ""))}, nil, true},
		"a pass started after the invoke":       {[]fakeAnswer{maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P1", idle(4, after+4000, ""))}, nil, true},
		"first-poll baseline idle, then an end": {[]fakeAnswer{maintStatus("P1", idle(4, old, "")), maintStatus("P1", idle(5, after+4000, ""))}, firstPoll, true},
		"first-poll baseline, a start after":    {[]fakeAnswer{maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P1", idle(4, after+4000, ""))}, firstPoll, true},
		"already running before the invoke":     {[]fakeAnswer{maintStatus("P1", maintRunning(3, before, old, "")), maintStatus("P1", idle(4, after, ""))}, nil, nil},
		"ended before the first poll":           {[]fakeAnswer{maintStatus("P1", idle(4, after, ""))}, nil, nil},
		"an end before the invoke":              {[]fakeAnswer{maintStatus("P1", idle(4, before, ""))}, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			out, r, _ := probeRun(t, (&fakeNode{}).on("status/durable", c.polls...), nil, c.seed)
			if out["value"] != tr.OutcomeOK || r["started_after_invoke"] != c.want {
				t.Fatalf("started_after_invoke %v, want %v: %v", r["started_after_invoke"], c.want, r)
			}
			if why, _ := r["started_after_invoke_why"].(string); why == "" {
				t.Errorf("no started_after_invoke_why: %v", r)
			}
		})
	}
}

// A periodic pass and a delete's kick that the polls see alike are recorded alike: the record claims no cause.
func TestAwaitMaintenanceAPeriodicPassTwinIsRecordedAlike(t *testing.T) {
	polls := func() *fakeNode {
		return (&fakeNode{}).on("status/durable", maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P1", idle(4, after+4000, "")))
	}
	_, kicked, _ := probeRun(t, polls(), nil, nil)   // the delete's kick, as the run would assume
	_, periodic, _ := probeRun(t, polls(), nil, nil) // the hourly timer's pass starting just after the delete
	for _, k := range []string{"observed_start_ns", "observed_end_ns", "observed_start_to_end_ns", "started_after_invoke", "paired", "pass_ns",
		"removed_chunks", "planned_chunks", "pass_deadline_hit"} {
		if kicked[k] != periodic[k] {
			t.Errorf("%s: %v and %v", k, kicked[k], periodic[k])
		}
	}
	if _, ok := kicked["attributed"]; ok {
		t.Errorf("a cause is claimed: %v", kicked)
	}
}

func TestAwaitMaintenanceAFailedPassIsSeenWithItsError(t *testing.T) {
	// a failed pass does not count in passesOk, but its lastPass ends with the error: a pass end, its error as data
	n := (&fakeNode{}).on("status/durable", maintStatus("P1", idle(3, after, "busy: a cut session is open")))
	out, r, _ := probeRun(t, n, nil, nil)
	if out["value"] != tr.OutcomeOK || r["error"] != "busy: a cut session is open" || r["passes_ok_after"] != 3.0 || r["observed_end_ns"] != ns64(after) {
		t.Fatalf("%v %v", out, r)
	}
}

// A pass that ended on the product's own pass deadline (its error the context's deadline) is marked.
func TestAwaitMaintenanceAPassThatHitItsDeadlineIsMarked(t *testing.T) {
	for errText, want := range map[string]bool{"cleaning: context deadline exceeded": true, "": false, "busy: a cut session is open": false} {
		passes := int64(3)
		if errText == "" {
			passes = 4
		}
		_, r, _ := probeRun(t, (&fakeNode{}).on("status/durable", maintStatus("P1", idle(passes, after, errText))), nil, nil)
		if r["pass_deadline_hit"] != want {
			t.Errorf("error %q: pass_deadline_hit %v, want %v", errText, r["pass_deadline_hit"], want)
		}
	}
}

func TestAwaitMaintenanceNoPassWithinTheBoundIsUnknown(t *testing.T) {
	out, r, err := probeRun(t, (&fakeNode{}).on("status/durable", maintStatus("P1", idle(3, old, ""))), map[string]string{"within_seconds": "1"}, nil)
	if err != nil || out["value"] != tr.OutcomeUnknown || r["outcome"] != "unknown" {
		t.Fatalf("%v %v %v", out, err, r)
	}
	if r["observed_end_ns"] != nil || r["invoke_to_end_observed_ns"] != nil || !strings.Contains(r["why"].(string), "no new pass") || r["polls"].(float64) < 2 {
		t.Errorf("%v", r)
	}
}

// The holder's identity is required, typed and non-empty, on every poll and on the baseline: without it passesOk is
// no count of a known process. A poll without it, or another process, is unknown; a baseline observation without it
// is no baseline (the first poll is, and attribution is then unknown).
func TestAwaitMaintenanceHolderIdentity(t *testing.T) {
	for name, a := range map[string]fakeAnswer{
		"no ProcessID":           maintStatus("-", idle(4, after, "")),
		"a null ProcessID":       maintStatus("null", idle(4, after, "")),
		"an empty ProcessID":     maintStatus("", idle(4, after, "")),
		"another holder process": maintStatus("P2", idle(1, after, "")),
		"no maintenance object":  maintStatus("P1", nil),
		"not JSON":               ok("<html>"),
	} {
		t.Run(name, func(t *testing.T) {
			out, r, err := probeRun(t, (&fakeNode{}).on("status/durable", a), map[string]string{"within_seconds": "1"}, nil)
			if err != nil || out["value"] != tr.OutcomeUnknown || r["observed_end_ns"] != nil || r["observed_start_to_end_ns"] != nil || r["why"] == nil {
				t.Fatalf("%v %v %v", out, err, r)
			}
		})
	}
	// with no baseline observation the first poll is the baseline: polls naming no process are still refused (else
	// the polls would agree with each other on an empty identity)
	for _, proc := range []string{"-", "null", ""} {
		n := (&fakeNode{}).on("status/durable", maintStatus(proc, maintRunning(3, after, old, "")), maintStatus(proc, idle(4, after+4000, "")))
		out, r, _ := probeRun(t, n, nil, func(h *tr.History) { deleteV1(h) })
		if out["value"] != tr.OutcomeUnknown || r["pass_ns"] != nil {
			t.Errorf("first-poll baseline, ProcessID %q: %v %v", proc, out, r)
		}
	}
	// a pass seen running, then the end, from a process that changes in between: unknown, no duration
	n := (&fakeNode{}).on("status/durable", maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P2", idle(1, after+4000, "")))
	out, r, _ := probeRun(t, n, nil, nil)
	if out["value"] != tr.OutcomeUnknown || r["pass_ns"] != nil {
		t.Fatalf("a replaced holder: %v %v", out, r)
	}
	// a baseline observation that names no process is not the baseline
	for _, proc := range []any{nil, "", 7} {
		seed := func(h *tr.History) { observeV1(proc)(h); deleteV1(h) }
		n := (&fakeNode{}).on("status/durable", maintStatus("P1", maintRunning(3, after, old, "")), maintStatus("P1", idle(4, after+4000, "")))
		out, r, _ := probeRun(t, n, nil, seed)
		if out["value"] != tr.OutcomeOK || r["baseline_from"] != "first poll" {
			t.Errorf("baseline process %v: %v %v", proc, out, r)
		}
	}
}

func TestAwaitMaintenanceSinceAndParams(t *testing.T) {
	// since names the trigger; the baseline is then the last observation at or before it, or (as here, the history's
	// observation being later than 5 ns) the first poll, after which a pass ends
	n := (&fakeNode{}).on("status/durable", maintStatus("P1", idle(4, old, "")), maintStatus("P1", idle(5, after, "")))
	out, r, err := probeRun(t, n, map[string]string{"since": "5"}, nil)
	if err != nil || out["value"] != tr.OutcomeOK || r["trigger"] != "since" || r["trigger_mono_ns"] != 5.0 {
		t.Fatalf("%v %v %v", out, err, r)
	}
	noDelete := func(h *tr.History) {}
	for name, c := range map[string]struct {
		params map[string]string
		seed   func(*tr.History)
	}{
		"no snapshot delete and no since": {nil, noDelete},
		"since not a number":              {map[string]string{"since": "x"}, nil},
		"every_ms zero":                   {map[string]string{"every_ms": "0"}, nil},
		"within over the bound":           {map[string]string{"within_seconds": "100000"}, nil},
		"no volume":                       {map[string]string{"volume": ""}, nil},
	} {
		if _, _, err := probeRun(t, (&fakeNode{}).on("status/durable", maintStatus("P1", nil)), c.params, c.seed); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
