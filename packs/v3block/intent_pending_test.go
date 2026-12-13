package v3block

// The pending-intent snapshot delete (row snapdel.intent_pending): a
// snapshot delete answered ok leaves a delete intent that cleaning settles
// later, and the volume has one pending list slot (a second intent while
// the first is pending is refused queue_full or layout_busy, retryable).
// The generator labels the snapshot delete proposed right after an ok
// snapshot delete on the same volume (no drawn operation between) with
// that row. On the operation path (a version-1 HEAD) a busy answer
// (unknown) keeps the volume and owes the same delete again, forced, at
// once, within the runner's retry budget of three busy answers
// (intentBusyBound, not the row's stuck-intent bound): each answer comes
// after the holder's own resume of the operation with maintenance kicked
// through it, but the passes it completed are not recorded. On a version-0 HEAD, or with no HEAD version seen, a
// busy answer takes the volume out as any unknown.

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
	g.m.answerCode = func(int, string, string) string { return c }
}

// headSeen feeds an observation of vol whose HEAD has version ver (the
// observation the generator takes before a snapshot delete).
func headSeen(g *Generator, vol string, ver int) {
	g.m.Observed(tr.HistoryRecord{Kind: tr.HistoryObserve, Verb: "observe", Volume: vol, Result: map[string]any{"head_version": float64(ver)}})
}

// A busy answer (unknown, code queue_full or layout_busy) keeps the volume and owes the same delete again,
// forced, under the same row; the third busy answer is the bound: nothing
// more is re-issued, and the volume stays in the run. An ok re-issue deletes
// the snapshot.
func TestIntentPendingRetry(t *testing.T) {
	t.Run("busy then ok", func(t *testing.T) {
		g, o := intentStart(t)
		headSeen(g, o.Volume, 1)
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
		headSeen(g, o.Volume, 1)
		busy(g, "layout_busy")
		g.Learn(o, "unknown")
		for i := 2; i <= intentBusyBound; i++ {
			// At once: the next operation is the re-issue, no look between.
			r, ok := g.Next()
			if !ok || r.Forced != "intent-retry" || r.Action != o.Action || r.Params["name"] != o.Params["name"] {
				t.Fatalf("busy answer %d: the next operation is %+v, want the re-issue at once", i, r)
			}
			g.Learn(r, "unknown")
		}
		// The bound ends the re-issues; the volume stays (a typed busy
		// answer took no effect: TestBusySnapshotDeleteKeepsTheVolume).
		if s := g.m.State(o.Volume); s != stServing {
			t.Fatalf("after %d busy answers %s is %s, want serving", intentBusyBound, o.Volume, s)
		}
		if r, ok := nextRetry(t, g, o); ok && r.Forced == "intent-retry" {
			t.Fatalf("re-issued past the bound: %+v", r)
		}
	})
}

// The v10 path (a version-0 HEAD: chunkstore.SnapshotDeleteByNameIsV10)
// deletes by name with no resumed operation, so its busy answer does not
// span the holder's cleaning; it is not re-issued, and with no HEAD
// version seen the generator cannot tell the paths apart.
func TestIntentPendingBusyOffTheOperationPathTakesTheVolumeOut(t *testing.T) {
	for name, seen := range map[string]func(*Generator, string){
		"version 0":  func(g *Generator, v string) { headSeen(g, v, 0) },
		"no version": func(*Generator, string) {},
	} {
		t.Run(name, func(t *testing.T) {
			g, o := intentStart(t)
			seen(g, o.Volume)
			busy(g, "queue_full")
			g.Learn(o, "unknown")
			if s := g.m.State(o.Volume); s != stUnknown {
				t.Fatalf("a busy answer off the operation path: %s is %s, want unknown", o.Volume, s)
			}
			if r, ok := nextRetry(t, g, o); ok && r.Forced == "intent-retry" {
				t.Fatalf("re-issued off the operation path: %+v", r)
			}
		})
	}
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

// v3_gen_run's code reader: operation opno's own answer, the completion of
// the last invoke of the verb on the volume after the op's gen_step record,
// its result.code, from the history; a concurrent operation of the same
// verb on the same volume is not read for it.
func TestLastAnswerCodeReadsTheOpsOwnCompletion(t *testing.T) {
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "h.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	step := func(opno int) {
		if err := h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "gen", Verb: "gen_step", Result: map[string]any{"opno": opno}}); err != nil {
			t.Fatal(err)
		}
	}
	invoke := func(verb, vol string) uint64 {
		seq, err := h.Invoke(tr.HistoryRecord{Client: "c", Op: "SnapshotRemoval.DeleteSnap", Verb: verb, Volume: vol})
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	complete := func(seq uint64, res map[string]any) {
		if err := h.Complete(seq, tr.OutcomeUnknown, res); err != nil {
			t.Fatal(err)
		}
	}
	if c := lastAnswerCode(h, 1, "snapshot_delete", "v1"); c != "" {
		t.Fatalf("no completion: code %q", c)
	}
	step(1)
	a := invoke("snapshot_delete", "v1")
	step(2)
	b := invoke("snapshot_delete", "v1") // a concurrent op, same verb and volume
	complete(b, map[string]any{"code": "internal"})
	complete(a, map[string]any{"code": "queue_full"})
	step(3)
	c := invoke("snapshot", "v1")
	complete(c, map[string]any{"code": "layout_busy"})
	if got := lastAnswerCode(h, 1, "snapshot_delete", "v1"); got != "queue_full" {
		t.Errorf("op 1: code %q, want its own queue_full", got)
	}
	if got := lastAnswerCode(h, 2, "snapshot_delete", "v1"); got != "internal" {
		t.Errorf("op 2: code %q, want its own internal", got)
	}
	if got := lastAnswerCode(h, 3, "snapshot_delete", "v1"); got != "" {
		t.Errorf("op 3 (a snapshot): code %q, want none for snapshot_delete", got)
	}
	step(4)
	d := invoke("snapshot_delete", "v1")
	complete(d, map[string]any{"detail": "holder not answering"})
	if got := lastAnswerCode(h, 4, "snapshot_delete", "v1"); got != "" {
		t.Errorf("op 4, a transport failure: code %q, want none", got)
	}
	// A competing invoke of the same verb on the same volume inside the
	// op's own window, in either order, makes the op's answer ambiguous: no
	// code (the volume then leaves the run), never the competitor's busy code.
	step(5)
	own := invoke("snapshot_delete", "v1")
	other := invoke("snapshot_delete", "v1")
	complete(other, map[string]any{"code": "queue_full"})
	complete(own, map[string]any{"detail": "holder not answering"})
	if got := lastAnswerCode(h, 5, "snapshot_delete", "v1"); got != "" {
		t.Errorf("op 5, a competitor after its invoke: code %q, want none", got)
	}
	step(6)
	other = invoke("snapshot_delete", "v1")
	own = invoke("snapshot_delete", "v1")
	complete(own, map[string]any{"detail": "holder not answering"})
	complete(other, map[string]any{"code": "queue_full"})
	if got := lastAnswerCode(h, 6, "snapshot_delete", "v1"); got != "" {
		t.Errorf("op 6, a competitor before its invoke: code %q, want none", got)
	}
	// A later run repeats op numbers; only the latest window of the op
	// counts. A clean latest window gives its code, after an earlier clean
	// window and after an earlier ambiguous one alike.
	step(1)
	e := invoke("snapshot_delete", "v1")
	complete(e, map[string]any{"code": "layout_busy"})
	if got := lastAnswerCode(h, 1, "snapshot_delete", "v1"); got != "layout_busy" {
		t.Errorf("op 1 repeated, a clean latest window: code %q, want layout_busy", got)
	}
	step(5)
	e = invoke("snapshot_delete", "v1")
	complete(e, map[string]any{"code": "queue_full"})
	if got := lastAnswerCode(h, 5, "snapshot_delete", "v1"); got != "queue_full" {
		t.Errorf("op 5 repeated, earlier ambiguous, latest clean: code %q, want queue_full", got)
	}
}
