package v3block

// The pending-intent snapshot delete (row snapdel.intent_pending): a
// snapshot delete answered ok leaves a delete intent that cleaning settles
// later, and the volume has one pending list slot (a second intent while
// the first is pending is refused queue_full or layout_busy, retryable).
// The generator labels the snapshot delete proposed right after an ok
// snapshot delete on the same volume (no drawn operation between) with
// that row; a busy answer (unknown) keeps the volume and owes the same
// delete again, forced, after one cleaning pass the holder reports, until
// the row's bound: busy after three passes, or the window after the first
// busy answer.

import (
	"path/filepath"
	"slices"
	"testing"
	"time"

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

// settled is answer with every negative refused (the table's typed
// refusals, eleventh snapshot included): no unknown takes a volume out
// while a test watches its intent retry.
func settled(o GenOp) string {
	if o.Negative != "" {
		return tr.OutcomeRefused
	}
	return "ok"
}

// nextOp answers every other operation (settled) until an
// operation of o's action on o's volume (and o's name, when it has one)
// comes, or fails after 50.
func nextOp(t *testing.T, g *Generator, o GenOp) (GenOp, bool) {
	t.Helper()
	for i := 0; i < 50; i++ {
		n, ok := g.Next()
		if !ok {
			return GenOp{}, false
		}
		if n.Action == o.Action && n.Volume == o.Volume && n.Params["name"] == o.Params["name"] {
			return n, true
		}
		g.Learn(n, settled(n))
	}
	return GenOp{}, false
}

// nextRetry is the next re-issue of the delete o.
func nextRetry(t *testing.T, g *Generator, o GenOp) (GenOp, bool) {
	t.Helper()
	return nextOp(t, g, o)
}

// busy makes every completion's code c (the history's result.code).
func busy(g *Generator, c string) {
	g.m.answerCode = func(int, string, string) string { return c }
}

// fakeClock sets the model's clock to a time the test moves.
type fakeClock struct{ t time.Time }

func (c *fakeClock) set(g *Generator)        { g.m.now = func() time.Time { return c.t } }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newClock(g *Generator) *fakeClock {
	c := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	c.set(g)
	return c
}

// look runs the next owed look at vol's holder (intent-pass, row
// observe.intent_pass) and feeds its record with passesOk n (present
// false when n < 0); it fails when no look comes.
func look(t *testing.T, g *Generator, vol string, n int) {
	t.Helper()
	l, ok := nextOp(t, g, GenOp{Action: "v3_op_maintenance", Volume: vol})
	if !ok || l.Forced != "intent-pass" || l.Params[declared.ExpectRowParam] != "observe.intent_pass" {
		t.Fatalf("no look at %s's cleaning passes: %+v (found %v)", vol, l, ok)
	}
	g.Learn(l, "ok")
	mt := map[string]any{"present": n >= 0}
	if n >= 0 {
		mt["passesOk"] = float64(n)
	}
	g.m.Observed(tr.HistoryRecord{Kind: tr.HistoryObserve, Verb: "maintenance", Volume: vol, Result: map[string]any{"maintenance": mt}})
}

// noRetryYet: up to 20 operations, no re-issue of o comes (the looks are
// answered with passesOk n, no pass).
func noRetryYet(t *testing.T, g *Generator, o GenOp, n int) {
	t.Helper()
	for i := 0; i < 20; i++ {
		x, ok := g.Next()
		if !ok {
			return
		}
		if x.Action == o.Action && x.Volume == o.Volume && x.Params["name"] == o.Params["name"] {
			t.Fatalf("re-issued before a cleaning pass: %+v", x)
		}
		if x.Forced == "intent-pass" && x.Volume == o.Volume {
			g.Learn(x, "ok")
			g.m.Observed(tr.HistoryRecord{Kind: tr.HistoryObserve, Verb: "maintenance", Volume: o.Volume,
				Result: map[string]any{"maintenance": map[string]any{"present": true, "passesOk": float64(n)}}})
			continue
		}
		g.Learn(x, settled(x))
	}
}

// A busy answer (unknown, code queue_full or layout_busy) keeps the volume
// and owes the same delete again, forced, under the same row, but only
// after one cleaning pass the holder reports after the answer: first a
// look at its passes (the base), then looks until the count moves. An ok
// re-issue deletes the snapshot.
func TestIntentPendingRetry(t *testing.T) {
	t.Run("busy, one pass, then ok", func(t *testing.T) {
		g, o := intentStart(t)
		clk := newClock(g)
		busy(g, "queue_full")
		g.Learn(o, "unknown")
		if s := g.m.State(o.Volume); s != stServing {
			t.Fatalf("after a busy answer %s is %s, want serving", o.Volume, s)
		}
		look(t, g, o.Volume, 7)
		clk.advance(intentPassLookEvery)
		noRetryYet(t, g, o, 7)
		clk.advance(intentPassLookEvery)
		look(t, g, o.Volume, 8)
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
		if v.intentBusy != 0 || v.intentAwait {
			t.Fatalf("the intent retry is not cleared after the ok: busy %d await %v", v.intentBusy, v.intentAwait)
		}
	})
	// The architect's control: busy answers that come faster than the
	// cleaning (the clock moves less than one pass between them) are not a
	// stuck intent. Three busy answers within 12 s, each re-issue after one
	// pass (two passes counted), leave the volume in the run: the old
	// bound of three busy answers took it out here.
	t.Run("three busy answers inside two passes: not stuck", func(t *testing.T) {
		g, o := intentStart(t)
		clk := newClock(g)
		busy(g, "layout_busy")
		g.Learn(o, "unknown")
		for i, pass := range []int{0, 1} {
			look(t, g, o.Volume, pass)
			clk.advance(intentPassLookEvery)
			look(t, g, o.Volume, pass+1)
			clk.advance(time.Second)
			r, ok := nextRetry(t, g, o)
			if !ok || r.Forced != "intent-retry" {
				t.Fatalf("busy answer %d: no re-issue (%+v)", i+1, r)
			}
			g.Learn(r, "unknown")
		}
		if s := g.m.State(o.Volume); s != stServing {
			t.Fatalf("three busy answers within 12 s and 2 passes took %s out (%s): ordinary cleaning latency is not a stuck intent", o.Volume, s)
		}
		look(t, g, o.Volume, 2)
	})
	t.Run("busy after three passes: stuck", func(t *testing.T) {
		g, o := intentStart(t)
		clk := newClock(g)
		busy(g, "layout_busy")
		g.Learn(o, "unknown")
		for i := 0; i < intentPassBound; i++ {
			look(t, g, o.Volume, 10*i)
			clk.advance(intentPassLookEvery)
			look(t, g, o.Volume, 10*i+1)
			clk.advance(time.Second)
			r, ok := nextRetry(t, g, o)
			if !ok || r.Forced != "intent-retry" {
				t.Fatalf("pass %d: no re-issue (%+v)", i+1, r)
			}
			g.Learn(r, "unknown")
		}
		if s := g.m.State(o.Volume); s != stUnknown {
			t.Fatalf("busy after %d passes: %s is %s, want unknown (a stuck intent)", intentPassBound, o.Volume, s)
		}
		if r, ok := nextRetry(t, g, o); ok && r.Forced == "intent-retry" {
			t.Fatalf("re-issued past the bound: %+v", r)
		}
	})
	t.Run("no pass inside the window: stuck", func(t *testing.T) {
		g, o := intentStart(t)
		clk := newClock(g)
		busy(g, "queue_full")
		g.Learn(o, "unknown")
		look(t, g, o.Volume, 4)
		clk.advance(defaultIntentWindow / 2)
		look(t, g, o.Volume, 4)
		if s := g.m.State(o.Volume); s != stServing {
			t.Fatalf("inside the window %s is %s, want serving", o.Volume, s)
		}
		clk.advance(defaultIntentWindow / 2)
		look(t, g, o.Volume, 4)
		if s := g.m.State(o.Volume); s != stUnknown {
			t.Fatalf("no pass in %v: %s is %s, want unknown", defaultIntentWindow, o.Volume, s)
		}
	})
	t.Run("a holder that reports no maintenance: stuck at the window", func(t *testing.T) {
		g, o := intentStart(t)
		clk := newClock(g)
		busy(g, "queue_full")
		g.Learn(o, "unknown")
		look(t, g, o.Volume, -1)
		clk.advance(intentPassLookEvery)
		look(t, g, o.Volume, -1)
		if s := g.m.State(o.Volume); s != stServing {
			t.Fatalf("inside the window %s is %s, want serving", o.Volume, s)
		}
		clk.advance(defaultIntentWindow)
		look(t, g, o.Volume, -1)
		if s := g.m.State(o.Volume); s != stUnknown {
			t.Fatalf("past the window %s is %s, want unknown", o.Volume, s)
		}
	})
	t.Run("the looks are paced", func(t *testing.T) {
		g, o := intentStart(t)
		clk := newClock(g)
		busy(g, "queue_full")
		g.Learn(o, "unknown")
		look(t, g, o.Volume, 3)
		for i := 0; i < 20; i++ {
			x, ok := g.Next()
			if !ok {
				break
			}
			if x.Forced == "intent-pass" {
				t.Fatalf("a look with the clock unmoved, want none before %v", intentPassLookEvery)
			}
			g.Learn(x, settled(x))
		}
		clk.advance(intentPassLookEvery)
		look(t, g, o.Volume, 3)
	})
	t.Run("a look with no record: looks go on", func(t *testing.T) {
		g, o := intentStart(t)
		newClock(g)
		busy(g, "queue_full")
		g.Learn(o, "unknown")
		l, ok := nextOp(t, g, GenOp{Action: "v3_op_maintenance", Volume: o.Volume})
		if !ok {
			t.Fatal("no look")
		}
		g.Learn(l, "unknown") // the step wrote no record
		if !g.m.vols[o.Volume].intentAwait {
			t.Fatal("the retry was dropped")
		}
		g.m.Due()
		if !slices.ContainsFunc(g.m.due, func(d GenOp) bool { return d.Forced == "intent-pass" && d.Volume == o.Volume }) {
			t.Fatal("no further look owed after a look with no record")
		}
	})
	t.Run("no stop, move or other snapshot delete of the volume while it waits", func(t *testing.T) {
		g, o := intentStart(t)
		newClock(g)
		busy(g, "queue_full")
		g.Learn(o, "unknown")
		for _, c := range g.Candidates(false) {
			if c.Op.Volume == o.Volume && (c.Op.Action == "v3_op_stop" || c.Op.Action == "v3_op_move" || c.Op.Action == "v3_op_snapshot_delete") {
				t.Errorf("proposed %s %v while the intent retry waits", c.Op.Action, c.Op.Params)
			}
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
}
