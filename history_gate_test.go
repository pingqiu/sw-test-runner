package testrunner

import (
	"context"
	"errors"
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

// A held invocation ends with its caller's context: cancelled during the
// gate's wait, it answers the context's error and appends no invocation
// record (the gate's note, recorded when the hold began, stays: it records
// the hold), and the history goes on (a later invocation is recorded).
func TestAHeldInvocationEndsWithItsContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := OpenHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	ic, ok := any(h).(interface {
		InvokeCtx(context.Context, HistoryRecord) (uint64, error)
	})
	if !ok {
		h.Close()
		t.Fatal("the history has no context-aware invocation (InvokeCtx): a held invocation cannot end with its caller's context")
	}
	h.SetInvokeGate(func(r HistoryRecord, stamp int64, lastOK func(volume, verb string) (int64, bool)) (time.Duration, *HistoryRecord) {
		if r.Verb != "attach" {
			return 0, nil
		}
		return time.Minute, &HistoryRecord{Client: "gen", Verb: "start_wait", Volume: r.Volume}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	_, err = ic.InvokeCtx(ctx, HistoryRecord{Op: "X.attach", Verb: "attach", Volume: "v1"})
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(t0) > 10*time.Second {
		t.Fatalf("the held invocation answered %v after %v, want the context's deadline at once", err, time.Since(t0))
	}
	h.SetInvokeGate(nil)
	w, err := h.Invoke(HistoryRecord{Op: "X.write", Verb: "write", Volume: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	_ = h.Complete(w, OutcomeOK, nil)
	if h.Open() != 0 {
		t.Errorf("%d invocations left open", h.Open())
	}
	h.Close()
	held, abandoned := false, false
	for _, r := range readHistory(t, path) {
		if r.Kind == HistoryInvoke && r.Verb == "attach" {
			t.Fatalf("the cancelled invocation was recorded: %+v", r)
		}
		if r.Verb == "start_wait" {
			if r.Result["given_up"] == true {
				abandoned = held && r.Result["op"] == "X.attach"
			} else {
				held = true
			}
		}
	}
	if !held || !abandoned {
		t.Errorf("the hold (%v) and its abandonment (%v) are not both recorded, in that order", held, abandoned)
	}
}

// Close ends a held invocation: it answers an error and records nothing.
func TestCloseEndsAHeldInvocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := OpenHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	h.SetInvokeGate(func(r HistoryRecord, stamp int64, lastOK func(volume, verb string) (int64, bool)) (time.Duration, *HistoryRecord) {
		return time.Minute, nil
	})
	done := make(chan error, 1)
	go func() {
		_, err := h.Invoke(HistoryRecord{Op: "X.attach", Verb: "attach", Volume: "v1"})
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("the held invocation was recorded after Close")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Close did not end the held invocation")
	}
	for _, r := range readHistory(t, path) {
		if r.Kind == HistoryInvoke {
			t.Fatalf("an invocation recorded: %+v", r)
		}
	}
}

// A cancellation that lands after the hold's timer has fired, while the gate
// is asked again on the wake path, still ends the invocation: the context is
// read under the history's lock immediately before the append, so the
// invocation is not recorded and the caller gets the context's error.
func TestACancelOnTheWakePathRecordsNoInvocation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := OpenHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	h.SetInvokeGate(func(r HistoryRecord, stamp int64, lastOK func(volume, verb string) (int64, bool)) (time.Duration, *HistoryRecord) {
		if r.Verb != "attach" {
			return 0, nil
		}
		calls++
		if calls == 1 {
			return 10 * time.Millisecond, &HistoryRecord{Client: "gen", Verb: "start_wait", Volume: r.Volume}
		}
		cancel() // the timer won; the cancel lands as the gate admits
		return 0, nil
	})
	seq, err := h.InvokeCtx(ctx, HistoryRecord{Op: "X.attach", Verb: "attach", Volume: "v1"})
	h.SetInvokeGate(nil)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("the invocation cancelled on the wake path answered seq=%d err=%v, want the context's error", seq, err)
	}
	if h.Open() != 0 {
		t.Errorf("%d invocations left open", h.Open())
	}
	h.Close()
	given := false
	for _, r := range readHistory(t, path) {
		if r.Kind == HistoryInvoke && r.Verb == "attach" {
			t.Fatalf("the invocation cancelled on the wake path was recorded: %+v", r)
		}
		if r.Verb == "start_wait" && r.Result["given_up"] == true {
			given = true
		}
	}
	if !given {
		t.Errorf("the hold's abandonment is not recorded")
	}
}
