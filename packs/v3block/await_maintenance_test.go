package v3block

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// maintStatus is the holder's GET /status/durable answer for v1 with a maintenance object (the product's
// core/frontend/durable/maintenance_status.go shape); m nil: no maintenance object at all.
func maintStatus(process string, m map[string]any) fakeAnswer {
	chunk := map[string]any{}
	if m != nil {
		chunk["Maintenance"] = m
	}
	b, _ := json.Marshal(map[string]any{"ProcessID": process, "Volumes": []any{map[string]any{"VolumeID": "v1", "Chunk": chunk}}})
	return ok(string(b))
}

func lastPass(at int64, errText string) map[string]any {
	return map[string]any{"atNs": at, "planned": 4, "removed": 3, "plannedChunks": 2, "plannedRoots": 1, "plannedSegments": 1, "plannedLists": 0,
		"removedChunks": 2, "removedRoots": 1, "removedSegments": 0, "removedLists": 0, "error": errText, "headGen": 7}
}

// probeRun seeds a history (the observation of v1 before the delete, the delete's invoke and completion), runs
// v3_op_await_maintenance against node, and answers its record.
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
		seed = func(h *tr.History) {
			_ = h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "c1", Verb: "observe", Volume: "v1",
				Result: map[string]any{"holder": map[string]any{"process_id": "P1", "passes_ok": 3, "last_pass": lastPass(100, "")}}})
			seq, _ := h.Invoke(tr.HistoryRecord{Client: "c1", Op: "SnapshotRemoval.DeleteSnap", Verb: "snapshot_delete", Volume: "v1", Args: map[string]any{"name": "s1"}})
			_ = h.Complete(seq, tr.OutcomeOK, nil)
		}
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

func TestAwaitMaintenanceTimesAPassSeenRunning(t *testing.T) {
	n := (&fakeNode{}).on("status/durable",
		maintStatus("P1", map[string]any{"passesOk": 3, "inProgress": true, "currentStartNs": 1000, "lastPass": lastPass(100, "")}),
		maintStatus("P1", map[string]any{"passesOk": 3, "inProgress": true, "currentStartNs": 1000, "lastPass": lastPass(100, "")}),
		maintStatus("P1", map[string]any{"passesOk": 4, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(5000, "")}))
	out, r, err := probeRun(t, n, nil, nil)
	if err != nil || out["value"] != tr.OutcomeOK || r == nil {
		t.Fatalf("%v %v %v", out, err, r)
	}
	if !n.issued("curl -s -m 2 'http://127.0.0.1:21012/status/durable?volume=v1'") {
		t.Fatalf("not the holder's status read: %v", n.calls)
	}
	want := map[string]any{"outcome": "ok", "trigger": "snapshot_delete", "baseline_from": "observe before the trigger",
		"passes_ok_before": 3.0, "passes_ok_after": 4.0, "pass_at_ns": 5000.0, "pass_start_ns": 1000.0, "pass_ns": 4000.0,
		"error": "", "planned": 4.0, "removed": 3.0, "planned_chunks": 2.0, "removed_chunks": 2.0, "head_gen": 7.0, "polls": 3.0}
	for k, w := range want {
		if r[k] != w {
			t.Errorf("%s = %v, want %v (%v)", k, r[k], w, r)
		}
	}
	// the runner's upper bound: from the delete's invoke (the pass may start before its answer: the holder kicks
	// it inside the delete) to the poll that saw the pass, in the history's clock
	if r["trigger_mono_ns"] != r["_delete_invoke"] || r["delete_complete_mono_ns"] != r["_delete_complete"] {
		t.Errorf("trigger %v (delete invoke %v), complete %v (%v)", r["trigger_mono_ns"], r["_delete_invoke"], r["delete_complete_mono_ns"], r["_delete_complete"])
	}
	tr0, obs, el := r["trigger_mono_ns"].(float64), r["observed_mono_ns"].(float64), r["elapsed_ns"].(float64)
	if el != obs-tr0 || el <= 0 || obs > r["_mono_ns"].(float64) {
		t.Errorf("elapsed %v, observed %v, trigger %v, record %v", el, obs, tr0, r["_mono_ns"])
	}
	if r["every_ms"] != 1.0 || r["within_seconds"] != 2.0 {
		t.Errorf("resolution and bound not recorded: %v", r)
	}
}

func TestAwaitMaintenanceAPassThatEndedBeforeTheFirstPoll(t *testing.T) {
	// the pass ran between the delete and the first poll: counted against the observation before the delete, its
	// start not seen (no product duration), the runner's bound still recorded
	n := (&fakeNode{}).on("status/durable", maintStatus("P1", map[string]any{"passesOk": 4, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(900, "")}))
	out, r, err := probeRun(t, n, nil, nil)
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v %v", out, err, r)
	}
	if r["pass_start_ns"] != nil || r["pass_ns"] != nil || r["pass_at_ns"] != 900.0 || r["elapsed_ns"] == nil || r["polls"] != 1.0 {
		t.Errorf("%v", r)
	}
}

func TestAwaitMaintenanceAFailedPassIsSeenWithItsError(t *testing.T) {
	// a failed pass does not count in passesOk, but its lastPass ends with the error: a pass, its error as data
	n := (&fakeNode{}).on("status/durable", maintStatus("P1", map[string]any{"passesOk": 3, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(700, "busy: a cut session is open")}))
	out, r, _ := probeRun(t, n, nil, nil)
	if out["value"] != tr.OutcomeOK || r["error"] != "busy: a cut session is open" || r["passes_ok_after"] != 3.0 || r["pass_at_ns"] != 700.0 {
		t.Fatalf("%v %v", out, r)
	}
}

func TestAwaitMaintenanceNoPassWithinTheBoundIsUnknown(t *testing.T) {
	n := (&fakeNode{}).on("status/durable", maintStatus("P1", map[string]any{"passesOk": 3, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(100, "")}))
	out, r, err := probeRun(t, n, map[string]string{"within_seconds": "1"}, nil)
	if err != nil || out["value"] != tr.OutcomeUnknown || r["outcome"] != "unknown" {
		t.Fatalf("%v %v %v", out, err, r)
	}
	if r["pass_at_ns"] != nil || r["elapsed_ns"] != nil || !strings.Contains(r["why"].(string), "no new pass") || r["polls"].(float64) < 2 {
		t.Errorf("%v", r)
	}
}

func TestAwaitMaintenanceUnreadableOrReplacedHolderIsUnknown(t *testing.T) {
	cases := map[string]fakeAnswer{
		"no maintenance object":  maintStatus("P1", nil),
		"another holder process": maintStatus("P2", map[string]any{"passesOk": 1, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(5000, "")}),
		"not JSON":               ok("<html>"),
	}
	for name, a := range cases {
		t.Run(name, func(t *testing.T) {
			out, r, err := probeRun(t, (&fakeNode{}).on("status/durable", a), map[string]string{"within_seconds": "1"}, nil)
			if err != nil || out["value"] != tr.OutcomeUnknown || r["pass_at_ns"] != nil || r["why"] == nil {
				t.Fatalf("%v %v %v", out, err, r)
			}
		})
	}
}

func TestAwaitMaintenanceWithoutABaselineCountsFromTheFirstPoll(t *testing.T) {
	seed := func(h *tr.History) {
		seq, _ := h.Invoke(tr.HistoryRecord{Client: "c1", Op: "SnapshotRemoval.DeleteSnap", Verb: "snapshot_delete", Volume: "v1"})
		_ = h.Complete(seq, tr.OutcomeOK, nil)
	}
	n := (&fakeNode{}).on("status/durable",
		maintStatus("P1", map[string]any{"passesOk": 3, "inProgress": true, "currentStartNs": 1000, "lastPass": lastPass(100, "")}),
		maintStatus("P1", map[string]any{"passesOk": 4, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(5000, "")}))
	out, r, _ := probeRun(t, n, nil, seed)
	if out["value"] != tr.OutcomeOK || r["baseline_from"] != "first poll" || r["pass_ns"] != 4000.0 {
		t.Fatalf("%v %v", out, r)
	}
	// the first poll showed the pass running: the pass seen ending is that one, attributed to the delete
	if r["attributed"] != true || r["attribution_why"] != nil {
		t.Errorf("a pass running at the first poll is not attributed: %v", r)
	}
}

// With no observation before the trigger, the baseline is the first poll. When it shows no pass running, a pass the
// delete kicked that already ended is inside that baseline, and the pass the probe then sees may be the NEXT one: the
// record says unattributed (attributed false, with why), whatever it times.
func TestAwaitMaintenanceAFirstPollBaselineWithNoPassRunningIsUnattributed(t *testing.T) {
	seed := func(h *tr.History) {
		seq, _ := h.Invoke(tr.HistoryRecord{Client: "c1", Op: "SnapshotRemoval.DeleteSnap", Verb: "snapshot_delete", Volume: "v1"})
		_ = h.Complete(seq, tr.OutcomeOK, nil)
	}
	n := (&fakeNode{}).on("status/durable",
		maintStatus("P1", map[string]any{"passesOk": 4, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(900, "")}),
		maintStatus("P1", map[string]any{"passesOk": 5, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(9000, "")}))
	out, r, _ := probeRun(t, n, nil, seed)
	if out["value"] != tr.OutcomeOK || r["baseline_from"] != "first poll" || r["attributed"] != false {
		t.Fatalf("%v %v", out, r)
	}
	if why, _ := r["attribution_why"].(string); why == "" {
		t.Errorf("no attribution_why: %v", r)
	}
	// a baseline from the observation before the delete is attributed
	_, r, _ = probeRun(t, (&fakeNode{}).on("status/durable", maintStatus("P1", map[string]any{"passesOk": 4, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(900, "")})), nil, nil)
	if r["attributed"] != true {
		t.Errorf("an observation baseline is not attributed: %v", r)
	}
}

// A pass that ended on the product's own pass deadline (its error the context's deadline) is marked: its removed
// counts are what one bounded pass did, not the whole cleaning.
func TestAwaitMaintenanceAPassThatHitItsDeadlineIsMarked(t *testing.T) {
	for errText, want := range map[string]bool{"cleaning: context deadline exceeded": true, "": false, "busy: a cut session is open": false} {
		n := (&fakeNode{}).on("status/durable", maintStatus("P1", map[string]any{"passesOk": 3, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(700, errText)}))
		if errText == "" {
			n = (&fakeNode{}).on("status/durable", maintStatus("P1", map[string]any{"passesOk": 4, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(700, "")}))
		}
		_, r, _ := probeRun(t, n, nil, nil)
		if r["pass_deadline_hit"] != want {
			t.Errorf("error %q: pass_deadline_hit %v, want %v", errText, r["pass_deadline_hit"], want)
		}
	}
}

func TestAwaitMaintenanceSinceAndParams(t *testing.T) {
	n := (&fakeNode{}).on("status/durable", maintStatus("P1", map[string]any{"passesOk": 4, "inProgress": false, "currentStartNs": 0, "lastPass": lastPass(900, "")}))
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
