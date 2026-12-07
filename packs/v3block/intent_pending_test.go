package v3block

// The pending-intent snapshot delete (row snapdel.intent_pending): a
// snapshot delete answered ok leaves a delete intent that cleaning settles
// later, and the volume has one pending list slot (a second intent while
// the first is pending is refused queue_full or layout_busy, retryable).
// The generator labels the snapshot delete proposed right after an ok
// snapshot delete on the same volume (no drawn operation between) with
// that row; a busy answer (unknown) keeps the volume and owes the same
// delete again, forced, up to the row's bound of three busy answers.

import (
	"path/filepath"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"

	"github.com/pingqiu/sw-test-runner/declared"
)

const intentRow = "snapdel.intent_pending"

// A seed corpus reaches the row, and only right after an ok snapshot
// delete on the same volume.
func TestIntentPendingReached(t *testing.T) {
	cfgs := []GenConfig{
		{Seed: 1, Ops: 300, Pool: pool(8), Blocks: 8, Negative: 0.2},
		{Seed: 2, Ops: 300, Pool: pool(8), Blocks: 8, Negative: 0.2},
		{Seed: 1, Ops: 400, Pool: pool(4), Blocks: 8, Weights: map[string]int{"v3_op_create": 1, "v3_op_attach": 1,
			"v3_op_snapshot": 20, "v3_op_snapshot_delete": 20}},
	}
	reached := 0
	for i, cfg := range cfgs {
		ops, _ := run(t, cfg)
		var last GenOp // the last drawn (or intent-retry) operation
		for _, o := range ops {
			if o.Params[declared.ExpectRowParam] == intentRow {
				reached++
				if o.Action != "v3_op_snapshot_delete" || last.Action != "v3_op_snapshot_delete" || last.Volume != o.Volume || last.Negative != "" {
					t.Errorf("corpus %d op %d: %s %v under %s, after %s %s", i, o.No, o.Action, o.Params, intentRow, last.Action, last.Volume)
				}
			}
			if o.Forced == "" || o.Forced == "intent-retry" {
				last = o
			}
		}
	}
	if reached == 0 {
		t.Fatalf("no proposal of the corpus carries %s", intentRow)
	}
}

// intentStart drives a run (every answer as the pages say) up to its first
// snapdel.intent_pending proposal.
func intentStart(t *testing.T) (*Generator, GenOp) {
	t.Helper()
	g, err := NewGenerator(GenConfig{Seed: 1, Ops: 400, Pool: pool(4), Blocks: 8, Weights: map[string]int{"v3_op_create": 1,
		"v3_op_attach": 1, "v3_op_snapshot": 20, "v3_op_snapshot_delete": 20}})
	if err != nil {
		t.Fatal(err)
	}
	for {
		o, ok := g.Next()
		if !ok {
			t.Fatalf("no %s proposal", intentRow)
		}
		if o.Params[declared.ExpectRowParam] == intentRow {
			return g, o
		}
		g.Learn(o, answer(o))
	}
}

// nextRetry answers ok every other operation until the forced re-issue of
// o comes, or fails after 50.
func nextRetry(t *testing.T, g *Generator, o GenOp) (GenOp, bool) {
	t.Helper()
	for i := 0; i < 50; i++ {
		n, ok := g.Next()
		if !ok {
			return GenOp{}, false
		}
		if n.Action == o.Action && n.Volume == o.Volume && n.Params["name"] == o.Params["name"] {
			return n, true
		}
		g.Learn(n, answer(n))
	}
	return GenOp{}, false
}

// busy makes every completion's code c (the history's result.code).
func busy(g *Generator, c string) {
	g.m.answerCode = func(verb, volume string) string { return c }
}

// A busy answer (unknown, code queue_full or layout_busy) keeps the volume and owes the same delete again,
// forced, under the same row; the third busy answer is the bound: the
// volume leaves the run and nothing is re-issued. An ok re-issue deletes
// the snapshot.
func TestIntentPendingRetry(t *testing.T) {
	t.Run("busy then ok", func(t *testing.T) {
		g, o := intentStart(t)
		busy(g, "queue_full")
		g.Learn(o, "unknown")
		if s := g.m.State(o.Volume); s != stServing {
			t.Fatalf("after a busy answer %s is %s, want serving", o.Volume, s)
		}
		r, ok := nextRetry(t, g, o)
		if !ok || r.Forced != "intent-retry" || r.Params[declared.ExpectRowParam] != intentRow {
			t.Fatalf("re-issue %+v (found %v)", r, ok)
		}
		g.Learn(r, "ok")
		v := g.m.vols[o.Volume]
		for _, s := range v.snaps {
			if s == o.Params["name"] {
				t.Fatalf("snapshot %s still live after the ok re-issue", s)
			}
		}
	})
	t.Run("three busy answers: the bound", func(t *testing.T) {
		g, o := intentStart(t)
		busy(g, "layout_busy")
		g.Learn(o, "unknown")
		for i := 2; i <= intentBusyBound; i++ {
			r, ok := nextRetry(t, g, o)
			if !ok || r.Forced != "intent-retry" {
				t.Fatalf("busy answer %d: no re-issue (%+v)", i, r)
			}
			g.Learn(r, "unknown")
		}
		if s := g.m.State(o.Volume); s != stUnknown {
			t.Fatalf("after %d busy answers %s is %s, want unknown", intentBusyBound, o.Volume, s)
		}
		if r, ok := nextRetry(t, g, o); ok && r.Forced == "intent-retry" {
			t.Fatalf("re-issued past the bound: %+v", r)
		}
	})
}

// Only a busy answer is re-issued: an unknown with no busy code (a fault
// hit, a transport failure) may have interrupted the delete, and resuming
// one is not modelled (row snapdel.resume, not proposed): the volume leaves
// the run as for any unknown, with no forced re-issue.
func TestIntentPendingUnknownWithoutBusyCodeTakesTheVolumeOut(t *testing.T) {
	g, o := intentStart(t)
	g.Learn(o, "unknown")
	if s := g.m.State(o.Volume); s != stUnknown {
		t.Fatalf("after an unknown with no busy code %s is %s, want unknown", o.Volume, s)
	}
	if r, ok := nextRetry(t, g, o); ok && r.Forced == "intent-retry" {
		t.Fatalf("re-issued after an unknown with no busy code: %+v", r)
	}
}

// The same with another typed code: not busy, so not re-issued.
func TestIntentPendingUnknownWithAnotherCodeTakesTheVolumeOut(t *testing.T) {
	g, o := intentStart(t)
	busy(g, "internal")
	g.Learn(o, "unknown")
	if s := g.m.State(o.Volume); s != stUnknown {
		t.Fatalf("after an unknown with code internal %s is %s, want unknown", o.Volume, s)
	}
}

// v3_gen_run's code reader: the last completion of the verb on the volume,
// its result.code, from the history.
func TestLastAnswerCodeReadsTheCompletion(t *testing.T) {
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "h.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	done := func(verb, vol, outcome string, res map[string]any) {
		seq, err := h.Invoke(tr.HistoryRecord{Client: "c", Op: "SnapshotRemoval.DeleteSnap", Verb: verb, Volume: vol})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Complete(seq, outcome, res); err != nil {
			t.Fatal(err)
		}
	}
	if c := lastAnswerCode(h, "snapshot_delete", "v1"); c != "" {
		t.Fatalf("no completion: code %q", c)
	}
	done("snapshot_delete", "v1", tr.OutcomeUnknown, map[string]any{"code": "queue_full"})
	done("snapshot_delete", "v2", tr.OutcomeUnknown, map[string]any{"code": "layout_busy"})
	done("snapshot", "v1", tr.OutcomeUnknown, map[string]any{"code": "internal"})
	if c := lastAnswerCode(h, "snapshot_delete", "v1"); c != "queue_full" {
		t.Errorf("v1: code %q, want queue_full", c)
	}
	done("snapshot_delete", "v1", tr.OutcomeUnknown, map[string]any{"detail": "holder not answering"})
	if c := lastAnswerCode(h, "snapshot_delete", "v1"); c != "" {
		t.Errorf("v1 after a transport failure: code %q, want none", c)
	}
}
