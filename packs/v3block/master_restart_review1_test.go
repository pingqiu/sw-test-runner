package v3block

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// Controls of the await's exact observation references and its return
// window (master restart at scale, review round 1).

// readyObs records one readiness observation of v1: ready "true" or
// "false", or "unreadable" (the step's error, no status part).
func readyObs(actx *tr.ActionContext, v string) error {
	res := map[string]any{"status": map[string]any{"answered": true, "ready": v == "true"}}
	if v == "unreadable" {
		res = map[string]any{"status_error": "holder status: exit 1: boom"}
	}
	return actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "ready", Volume: "v1", Result: res})
}

// awaitScripted runs v3_op_await (observe v3_op_ready, field status.ready,
// start last after one ready true observation) over a fake whose i-th try
// runs tries[i] (the last one repeats).
func awaitScripted(t *testing.T, tries []func(*tr.ActionContext) error, params map[string]string) (map[string]string, map[string]any, []tr.HistoryRecord) {
	t.Helper()
	defer func(f func(string) tr.ActionHandlerFunc) { awaitObserve = f }(awaitObserve)
	i := 0
	awaitObserve = func(string) tr.ActionHandlerFunc {
		return func(_ context.Context, actx *tr.ActionContext, _ tr.Action) (map[string]string, error) {
			f := tries[min(i, len(tries)-1)]
			i++
			return map[string]string{"value": "observed"}, f(actx)
		}
	}
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	if err := readyObs(actx, "true"); err != nil {
		t.Fatal(err)
	}
	ps := map[string]string{"volume": "v1", "observe": "v3_op_ready", "field": "status.ready", "start": "last", "within_seconds": "2", "every_seconds": "0"}
	for k, v := range params {
		ps[k] = v
	}
	out, rerr := v3OpAwait(context.Background(), actx, tr.Action{Params: ps})
	if rerr != nil {
		t.Fatal(rerr)
	}
	h.Close()
	recs := records(t, p)
	return out, awaitRecord(t, recs), recs
}

func readyTry(v string) func(*tr.ActionContext) error {
	return func(actx *tr.ActionContext) error { return readyObs(actx, v) }
}

func refSeq(m map[string]any, path ...string) any {
	var cur any = m
	for _, k := range path {
		x, _ := cur.(map[string]any)
		cur = x[k]
	}
	return cur
}

// seqsOf are the seqs of the ready observations in recs reading v ("" any).
func seqsOf(recs []tr.HistoryRecord, v string) []float64 {
	var out []float64
	for _, r := range recs {
		if r.Verb != "ready" {
			continue
		}
		st, _ := r.Result["status"].(map[string]any)
		switch {
		case v == "unreadable" && st == nil, v == "", st != nil && fmt.Sprint(st["ready"]) == v:
			out = append(out, float64(r.Seq))
		}
	}
	return out
}

// An unreadable poll after the move is not the return's lower witness:
// back.last_before is the last poll that READ a value other than the start
// (false), never an unreadable one, so the return interval still holds the
// return. Red control: the poll order false, unreadable, true.
func TestAwaitBackLowerWitnessIsTheLastReadablePoll(t *testing.T) {
	out, rec, recs := awaitScripted(t, []func(*tr.ActionContext) error{readyTry("false"), readyTry("false"), readyTry("unreadable"), readyTry("true")},
		map[string]string{"back": "true", "back_within_seconds": "2"})
	falses, unread := seqsOf(recs, "false"), seqsOf(recs, "unreadable")
	if out["back"] != tr.OutcomeOK || len(falses) != 2 || len(unread) != 1 {
		t.Fatalf("back %v, false %v, unreadable %v", out["back"], falses, unread)
	}
	if got := refSeq(rec, "back", "last_before", "seq"); got != falses[1] {
		t.Fatalf("back.last_before %v: want the last false read %v, not the unreadable %v", got, falses[1], unread[0])
	}
}

// The return window is anchored to the move's observation, not to the
// moment the step enters its return wait: a pause between the two (here the
// moving try's handler holds 1.5 s after its observation is recorded)
// shortens the window, it does not extend it. The holder reads true again
// 2.5 s after the move: outside a 2 s window from the move. Red control: a
// fresh window from the return wait's start (1.5 s late) would admit it.
func TestAwaitBackWindowIsAnchoredToTheMove(t *testing.T) {
	var moveMono int64
	moving := func(actx *tr.ActionContext) error {
		if err := readyObs(actx, "false"); err != nil {
			return err
		}
		moveMono = actx.History.Now()
		time.Sleep(1500 * time.Millisecond)
		return nil
	}
	after := func(actx *tr.ActionContext) error {
		if actx.History.Now()-moveMono > int64(2500*time.Millisecond) {
			return readyObs(actx, "true")
		}
		return readyObs(actx, "false")
	}
	out, rec, _ := awaitScripted(t, []func(*tr.ActionContext) error{moving, after},
		map[string]string{"within_seconds": "5", "back": "true", "back_within_seconds": "2", "every_seconds": "0"})
	if out["value"] != tr.OutcomeOK || out["back"] != tr.OutcomeUnknown {
		t.Fatalf("a return 2.5 s after the move is outside a 2 s window: %v %v", out, rec["back"])
	}
}

// The change references name THIS poll's own observation: a poll during
// which another observation of the same volume was recorded (a concurrent
// observer) is ambiguous and not read, never the globally latest record of
// the volume. Here try 2 records its own false and a concurrent true: the
// move is found at try 3 (its single false), and change.first is that
// observation. Red control: taking the latest record reads try 2 as true
// (no move), then moves at try 3 with last_before the concurrent record.
func TestAwaitChangeReferencesAreThePollsOwnObservation(t *testing.T) {
	ambiguous := func(actx *tr.ActionContext) error {
		if err := readyObs(actx, "false"); err != nil {
			return err
		}
		return readyObs(actx, "true") // another observer of v1, meanwhile
	}
	_, rec, recs := awaitScripted(t, []func(*tr.ActionContext) error{readyTry("true"), ambiguous, readyTry("false")}, nil)
	all := seqsOf(recs, "")
	// before (true), try 1 (true), try 2 (false, concurrent true), try 3 (false)
	if len(all) != 5 {
		t.Fatalf("ready records %v", all)
	}
	if got := refSeq(rec, "change", "first", "seq"); got != all[4] {
		t.Fatalf("change.first %v, want try 3's own observation %v", got, all[4])
	}
	if got := refSeq(rec, "change", "last_before", "seq"); got != all[1] {
		t.Fatalf("change.last_before %v, want try 1's own observation %v (not try 2's concurrent one)", got, all[1])
	}
	if rec["ambiguous"] != float64(1) || rec["readable"] != float64(2) {
		t.Fatalf("ambiguous %v readable %v, want 1 and 2", rec["ambiguous"], rec["readable"])
	}
}

// Every poll unreadable is no evidence, not "stayed": the record counts the
// readable tries (0) and its why says none read the field. Red control: a
// start value of true and only unreadable polls read as "stayed true".
func TestAwaitAllPollsUnreadableIsNoEvidence(t *testing.T) {
	out, rec, _ := awaitScripted(t, []func(*tr.ActionContext) error{readyTry("unreadable")}, map[string]string{"within_seconds": "1"})
	if out["value"] != tr.OutcomeUnknown || rec["readable"] != float64(0) || !strings.Contains(fmt.Sprint(rec["why"]), "no try read") {
		t.Fatalf("all unreadable: %v readable %v why %v", out["value"], rec["readable"], rec["why"])
	}
	_, rec, _ = awaitScripted(t, []func(*tr.ActionContext) error{readyTry("true")}, map[string]string{"within_seconds": "1"})
	if !strings.Contains(fmt.Sprint(rec["why"]), "stayed true") || rec["readable"].(float64) < 1 {
		t.Fatalf("all true: readable %v why %v", rec["readable"], rec["why"])
	}
}
