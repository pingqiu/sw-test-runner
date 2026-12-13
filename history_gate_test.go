package testrunner

import (
	"path/filepath"
	"testing"
	"time"
)

// The invocation gate decides on the stamp the invocation record takes: a
// gate that admits only stamps at least 50 ms after the latest ok "move"
// completion of the volume holds the invocation, its note recorded first,
// and the record carries a stamp the gate admitted. lastOK names ok
// completions only, by (volume, verb); a gate set to nil gates nothing.
func TestInvokeGateDecidesOnTheRecordedStamp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := OpenHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	const hold = 50 * time.Millisecond
	asked := 0
	var refusedSeen bool
	h.SetInvokeGate(func(r HistoryRecord, stamp int64, lastOK func(volume, verb string) (int64, bool)) (time.Duration, *HistoryRecord) {
		if _, ok := lastOK("v2", "move"); ok {
			refusedSeen = true
		}
		if r.Verb != "attach" {
			return 0, nil
		}
		asked++
		t0, ok := lastOK(r.Volume, "move")
		if !ok || time.Duration(stamp-t0) >= hold {
			return 0, nil
		}
		return hold - time.Duration(stamp-t0), &HistoryRecord{Client: "gen", Verb: "start_wait", Volume: r.Volume}
	})
	m, _ := h.Invoke(HistoryRecord{Op: "X.move", Verb: "move", Volume: "v1"})
	if err := h.Complete(m, OutcomeOK, nil); err != nil {
		t.Fatal(err)
	}
	m2, _ := h.Invoke(HistoryRecord{Op: "X.move", Verb: "move", Volume: "v2"})
	if err := h.Complete(m2, OutcomeRefused, nil); err != nil {
		t.Fatal(err)
	}
	a, err := h.Invoke(HistoryRecord{Op: "X.attach", Verb: "attach", Volume: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Complete(a, OutcomeOK, nil)
	h.SetInvokeGate(nil)
	b, _ := h.Invoke(HistoryRecord{Op: "X.attach", Verb: "attach", Volume: "v1"})
	_ = h.Complete(b, OutcomeOK, nil)
	h.Close()
	if refusedSeen {
		t.Error("lastOK named a refused completion")
	}
	if asked != 2 {
		t.Errorf("the gate was asked %d times for the held invocation, want 2 (held, then admitted)", asked)
	}
	var moved, invoked int64 = -1, -1
	noteBefore := false
	for _, r := range readHistory(t, path) {
		switch {
		case r.Kind == HistoryComplete && r.Verb == "move" && r.Volume == "v1":
			moved = r.MonoNs
		case r.Kind == HistoryObserve && r.Verb == "start_wait":
			noteBefore = invoked < 0
		case r.Kind == HistoryInvoke && r.Verb == "attach" && invoked < 0:
			invoked = r.MonoNs
		}
	}
	if !noteBefore {
		t.Error("the gate's note is not recorded before the held invocation")
	}
	if gap := time.Duration(invoked - moved); gap < hold {
		t.Errorf("the held invocation is stamped %v after the completion, want at least %v", gap, hold)
	}
}
