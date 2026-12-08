package v3block

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// lateNode is a restart's fake host whose restarted master holds its port at
// once (spawn answers ready: the TCP accept is early) but answers the
// resolve RPC only from answerFrom on (before it, the transport failure
// v3ctl reports for a master that accepts and does not answer).
type lateNode struct {
	*fakeNode
	mu         sync.Mutex
	answerFrom time.Time // zero: never answers
}

func (n *lateNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	if strings.Contains(cmd, "v3ctl resolve") {
		n.fakeNode.mu.Lock()
		n.fakeNode.calls = append(n.fakeNode.calls, cmd)
		n.fakeNode.mu.Unlock()
		n.mu.Lock()
		from := n.answerFrom
		n.mu.Unlock()
		if from.IsZero() || time.Now().Before(from) {
			return `{"outcome":"unknown","volume":"v1"}`, "", 3, nil
		}
		return resolveRefused, "", 1, nil
	}
	return n.fakeNode.Run(ctx, cmd)
}

func (n *lateNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

func restartHost(answerFrom time.Time) *lateNode {
	return &lateNode{answerFrom: answerFrom, fakeNode: (&fakeNode{}).
		on("/proc/77", ok("absent\n")).
		on("cat /w/owned", ok(masterLedger), ok(masterLedger+"88 800 blockmaster-restart1\n")).
		on("/own.sh spawn", ok("88\n")).
		on("stall_absent", ok("stall_absent=1\n")).
		on("/proc/88", ok("start 800\n"))}
}

// masterKill records the kill the restart follows, as v3_op_kill records it
// (verb kill, process blockmaster); its invoke's mono_ns.
func masterKill(t *testing.T, actx *tr.ActionContext) int64 {
	t.Helper()
	at := actx.History.Now()
	seq, err := actx.History.Invoke(tr.HistoryRecord{Client: "c1", Op: opIDs["kill"], Verb: "kill", Args: map[string]any{"process": "blockmaster"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := actx.History.Complete(seq, tr.OutcomeOK, map[string]any{}); err != nil {
		t.Fatal(err)
	}
	return at
}

func answeringRecord(t *testing.T, recs []tr.HistoryRecord) tr.HistoryRecord {
	t.Helper()
	var got []tr.HistoryRecord
	for _, r := range recs {
		if r.Kind == tr.HistoryObserve && r.Verb == masterAnsweringVerb {
			got = append(got, r)
		}
	}
	if len(got) != 1 {
		t.Fatalf("%d %s records, want 1: %+v", len(got), masterAnsweringVerb, recs)
	}
	return got[0]
}

func withOutageMax(t *testing.T, secs int) {
	t.Helper()
	old := genOutage
	genOutage.maxSeconds = secs
	t.Cleanup(func() { genOutage = old })
}

// Red control (the readiness witness is the answered RPC): the restarted
// master accepts TCP at once but answers its first RPC only 4 s later.
// master_answering lands at or after that answer, never at the spawn's
// ready; the realized outage runs from the kill's invoke to it, inside the
// 10 s envelope here and outside a 2 s one.
func TestMasterAnsweringIsTheFirstAnsweredRPC(t *testing.T) {
	for _, tc := range []struct {
		max      int
		exceeded bool
	}{{10, false}, {2, true}} {
		actx, p, e := faultSetup(t)
		withOutageMax(t, tc.max)
		masterKilled(actx)
		kill := masterKill(t, actx)
		answerFrom := time.Now().Add(4 * time.Second)
		answerMono := actx.History.Now() + int64(4*time.Second)
		out, err := e.restart(context.Background(), actx, restartHost(answerFrom), "blockmaster", 10*time.Second)
		if err != nil || out["value"] != tr.OutcomeOK {
			t.Fatalf("max %d: %v %v", tc.max, out, err)
		}
		r := answeringRecord(t, closeRecords(t, actx, p))
		at, _ := r.Result["answering_mono_ns"].(float64)
		if r.Result["answering"] != true || int64(at) < answerMono {
			t.Errorf("max %d: answering %v at %v, want true at or after the first answer %d", tc.max, r.Result["answering"], r.Result["answering_mono_ns"], answerMono)
		}
		if int64(at) > answerMono+int64(time.Second) {
			t.Errorf("max %d: answering at %v, more than 1 s after the first answer %d", tc.max, int64(at), answerMono)
		}
		if k, _ := r.Result["kill_invoke_mono_ns"].(float64); int64(k) != kill {
			t.Errorf("max %d: kill invoke %v, want %d", tc.max, r.Result["kill_invoke_mono_ns"], kill)
		}
		if got, _ := r.Result["realized_outage_seconds"].(float64); got < 4 || got != float64(int64(at)-kill)/1e9 {
			t.Errorf("max %d: realized outage %v, want (answering - kill) >= 4 s", tc.max, r.Result["realized_outage_seconds"])
		}
		if r.Result["max_seconds"] != float64(tc.max) || r.Result["exceeded_envelope"] != tc.exceeded {
			t.Errorf("max %d: max %v exceeded %v, want %v", tc.max, r.Result["max_seconds"], r.Result["exceeded_envelope"], tc.exceeded)
		}
	}
}

// Red control: a master that holds its port and never answers. The wait is
// bounded (the restart's ready bound): the restart is unknown as before, and
// master_answering records the typed refusal, no answering time, and the
// outage so far as a lower bound.
func TestMasterNeverAnsweringIsABoundedTypedRefusal(t *testing.T) {
	actx, p, e := faultSetup(t)
	withOutageMax(t, 10)
	masterKilled(actx)
	masterKill(t, actx)
	start := time.Now()
	out, _ := e.restart(context.Background(), actx, restartHost(time.Time{}), "blockmaster", time.Second)
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("the wait took %v, bound 1 s", took)
	}
	if out["value"] != tr.OutcomeUnknown {
		t.Fatalf("restart %v, want unknown", out)
	}
	r := answeringRecord(t, closeRecords(t, actx, p))
	if r.Result["answering"] != false || r.Result["answering_mono_ns"] != nil || r.Result["realized_outage_seconds"] != nil {
		t.Errorf("answering %v at %v realized %v, want false with neither", r.Result["answering"], r.Result["answering_mono_ns"], r.Result["realized_outage_seconds"])
	}
	if r.Result["refusal"] != "not_answering_within_bound" || !strings.Contains(r.Result["detail"].(string), "does not answer within 1s") {
		t.Errorf("refusal %v detail %v", r.Result["refusal"], r.Result["detail"])
	}
	if least, _ := r.Result["outage_at_least_seconds"].(float64); least < 1 {
		t.Errorf("outage at least %v, want >= 1 s", r.Result["outage_at_least_seconds"])
	}
	if r.Result["exceeded_envelope"] != nil {
		t.Errorf("exceeded %v: under the 10 s envelope so far, not known", r.Result["exceeded_envelope"])
	}
}

// The wait is clamped to the runner's deadline: a ready bound past it ends
// at the deadline, typed as the runner deadline.
func TestMasterAnsweringWaitIsDeadlineClamped(t *testing.T) {
	actx, p, e := faultSetup(t)
	masterKilled(actx)
	masterKill(t, actx)
	e.deadline = 1500 * time.Millisecond
	start := time.Now()
	out, _ := e.restart(context.Background(), actx, restartHost(time.Time{}), "blockmaster", 30*time.Second)
	if took := time.Since(start); took > 4*time.Second {
		t.Errorf("the wait took %v, runner deadline 1.5 s", took)
	}
	if out["value"] != tr.OutcomeUnknown {
		t.Fatalf("restart %v", out)
	}
	if r := answeringRecord(t, closeRecords(t, actx, p)); r.Result["refusal"] != "runner_deadline" {
		t.Errorf("refusal %v, want runner_deadline", r.Result["refusal"])
	}
}

// No kill of the master in the history (a restart after a graceful stop
// recorded elsewhere, or a history that lost it): the answering time is
// recorded, the outage is not invented.
func TestMasterAnsweringWithoutAKillRecordsNoOutage(t *testing.T) {
	actx, p, e := faultSetup(t)
	masterKilled(actx)
	out, err := e.restart(context.Background(), actx, restartHost(time.Now()), "blockmaster", 5*time.Second)
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	r := answeringRecord(t, closeRecords(t, actx, p))
	if r.Result["answering"] != true || r.Result["kill_invoke_mono_ns"] != nil || r.Result["realized_outage_seconds"] != nil || r.Result["exceeded_envelope"] != nil {
		t.Errorf("record %+v", r.Result)
	}
}
