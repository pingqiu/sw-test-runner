package v3block

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

// slowCut is the node under a real v3_op_cut: its cut command runs for
// real, past the cut's runner deadline when real is longer, and at its own
// end records cut_real_end in the history (the moment the command's
// physical work stopped). Any other command has no rule.
type slowCut struct {
	real time.Duration
	h    *tr.History
	done chan struct{}
	once sync.Once
}

func (s *slowCut) Run(_ context.Context, cmd string) (string, string, int, error) {
	if !strings.Contains(cmd, "ops chunk cut") {
		return "", "no rule", 127, nil
	}
	time.Sleep(s.real)
	_ = s.h.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "test", Verb: "cut_real_end"})
	s.once.Do(func() { close(s.done) })
	return `{"volumeID":"v1","cutLSN":1,"headGen":1,"noop":false,"fullHash":false}`, "", 0, nil
}

func (s *slowCut) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return s.Run(ctx, cmd)
}

// settleRun runs the load as the soak does (open loop, max_inflight 1, one
// volume), its first operation a real v3_op_cut whose command runs for
// real; the writes are capFake's. The cut's runner deadline is deadline: a
// longer command times out through the declared executor's own deadline
// (the kill, a child that survives it abandoned), never a stub. window is
// the load's duration.
func settleRun(t *testing.T, real, deadline time.Duration, window string) (*tr.ActionContext, string, *slowCut, time.Time, map[string]string, error) {
	t.Helper()
	oldD, oldP := blockActions.Deadline, blockActions.Poll
	blockActions.Deadline, blockActions.Poll = func(time.Duration) time.Duration { return deadline }, 5*time.Millisecond
	t.Cleanup(func() { blockActions.Deadline, blockActions.Poll = oldD, oldP })
	sc := &slowCut{real: real, done: make(chan struct{})}
	actx, p := deadlineCtx(t, &declared.SimHost{Inner: sc, Unkillable: true})
	sc.h = actx.History
	actx.Vars["run_tag"] = "t1"
	f := &capFake{latency: map[string]time.Duration{"write": time.Millisecond}}
	old := churnHandler
	churnHandler = func(name string) tr.ActionHandlerFunc {
		if name == "v3_op_cut" {
			return blockActions.Handler("v3_op_cut")
		}
		return f.handler(name)
	}
	t.Cleanup(func() { churnHandler = old })
	out, err := capRun(t, actx, capParams(map[string]string{"volumes": "v1", "lbas": "0", "cut_every": "100000", "cut_first": "true",
		"duration": window, "rate": "20", "max_inflight": "1", "cut_timeout_seconds": "1", "settled_as": "ld_settled"}))
	returned := time.Now()
	select {
	case <-sc.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the cut's command never ended")
	}
	_ = actx.History.Close()
	return actx, p, sc, returned, out, err
}

// The overlap class a timed-out load operation leaves: its runner deadline
// completes it unknown and frees the slot, but its command (here a cut,
// abandoned alive by the kill) still runs and may still commit. One at a
// time is then true of the records only. The load admits no later
// operation while that one is unresolved, and its settled_as var tells the
// final readback whether it may run: "unresolved" whenever the load
// returned before the operation's real end.
func TestCapacityLoadTimedOutOpIsSettledBeforeTheNext(t *testing.T) {
	actx, p, _, returned, _, err := settleRun(t, 700*time.Millisecond, 150*time.Millisecond, "1200ms")
	if err != nil {
		t.Fatalf("an unknown answer is a product answer, not a runner error: %v", err)
	}
	rs := historyRecords(t, p)
	cutInv, cutComp, realEnd := -1, -1, -1
	for i, r := range rs {
		switch {
		case r.Kind == tr.HistoryInvoke && r.Verb == "cut" && cutInv < 0:
			cutInv = i
		case r.Kind == tr.HistoryComplete && cutInv >= 0 && r.Of == rs[cutInv].Seq:
			cutComp = i
		case r.Kind == tr.HistoryObserve && r.Verb == "cut_real_end":
			realEnd = i
		}
	}
	if cutInv < 0 || cutComp < 0 || realEnd < 0 {
		t.Fatalf("no cut, its complete or its real end in the history (%d %d %d)", cutInv, cutComp, realEnd)
	}
	// The timeout control: the cut went through the declared executor's
	// own deadline, unknown with the child that survived the kill named,
	// while its command still ran.
	c := rs[cutComp]
	if d, _ := c.Result["detail"].(string); c.Outcome != tr.OutcomeUnknown || !strings.HasPrefix(d, "timeout after ") || c.Result["abandoned"] == nil {
		t.Fatalf("the cut did not time out at its runner deadline with an abandoned child: %+v", c)
	}
	if realEnd < cutComp {
		t.Fatalf("the cut's command ended before its unknown complete: no unresolved window to test")
	}
	// The red: no load operation starts inside the unresolved one's real run.
	for _, r := range rs[cutComp+1 : realEnd] {
		if r.Kind == tr.HistoryInvoke && (r.Verb == "write" || r.Verb == "cut") {
			t.Errorf("seq %d (%s %s) was invoked while the timed-out cut (seq %d) still ran: the operations overlap on %s",
				r.Seq, r.Verb, r.Volume, rs[cutInv].Seq, r.Volume)
		}
	}
	// The final readback: the load returned before the cut's real end, so it
	// must not say settled.
	if got := actx.Vars["ld_settled"]; got != "unresolved" {
		t.Errorf("settled_as var %q after the load returned at %s with a timed-out cut still running, want unresolved", got, returned.Format(time.StampMilli))
	}
	sums := capSummaries(t, p)
	if len(sums) != 1 {
		t.Fatalf("%d capacity load_summary records, want 1", len(sums))
	}
	st, _ := sums[0]["stopped"].(map[string]any)
	if st["by"] != "unknown" || st["action"] != "v3_op_cut" || st["volume"] != "v1" {
		t.Errorf("load_summary stopped %v: want the unresolved cut named (by unknown, v3_op_cut, v1)", sums[0]["stopped"])
	}
}

// The control beside it: a cut that answers within its deadline settles
// itself; the load goes on after it and says settled. The window is long
// (6 s, 120 slots at 20/s) for the 10 writes it asks, and the cut's 10 ms
// command has a 3 s runner deadline: on a busy host every record's sync
// and every command launch slow down, and the claim is that a cut answered
// in time leaves the load going on and settled, not how fast.
func TestCapacityLoadAnsweredOpsLeaveTheLoadSettled(t *testing.T) {
	actx, p, _, _, _, err := settleRun(t, 10*time.Millisecond, 3*time.Second, "6s")
	if err != nil {
		t.Fatal(err)
	}
	writes := 0
	for _, o := range capOps(t, p) {
		if o.comp == nil || o.comp.Outcome != tr.OutcomeOK {
			t.Fatalf("seq %d %s: %+v", o.inv.Seq, o.inv.Verb, o.comp)
		}
		if o.inv.Verb == "write" {
			writes++
		}
	}
	if writes < 10 {
		t.Errorf("%d writes after an answered cut in 6 s at 20/s", writes)
	}
	if got := actx.Vars["ld_settled"]; got != "settled" {
		t.Errorf("settled_as var %q, want settled", got)
	}
	if s := capSummaries(t, p); len(s) != 1 || s[0]["stopped"] != nil {
		t.Errorf("load_summary stopped %v in a load with every operation answered", s)
	}
}
