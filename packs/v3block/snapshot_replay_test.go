package v3block

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// lostSight is the CLI's answer when it loses sight of an admitted snapshot:
// a status read failed, so the outcome is unknown and the recovery is the same
// command with the same request id (cmd/sw-block/snapshot_operation.go).
func lostSight(id string) string {
	b, _ := json.Marshal(map[string]any{"code": "outcome_unknown", "retryable": true,
		"message": "snapshot operation " + id + ": status at http://127.0.0.1:21012/chunk/operations?request_id=" + id + "; retry with --request-id " + id + " against the original status address: context deadline exceeded; recover the same operation by its replay key or poll its existing handle; do not start another operation"})
	return string(b) + "\n"
}

type scripted struct {
	answers []fakeAnswer
	n       int
}

func (s *scripted) run(context.Context) (string, int, error) {
	a := s.answers[min(s.n, len(s.answers)-1)]
	s.n++
	return a.out, a.code, nil
}

// A snapshot whose answer is the CLI's lost-sight unknown is replayed with
// the same request id until another answer: here two replays, then the
// snapshot's result. The result carries the replays and their time.
func TestSnapshotReplaysTheLostSightUnknown(t *testing.T) {
	s := &scripted{answers: []fakeAnswer{{out: lostSight("src-s1"), code: 3}, {out: lostSight("src-s1"), code: 3}, ok(`{"name":"s1"}`)}}
	outcome, res := snapshotReplay(context.Background(), s.run, "src-s1", time.Minute, time.Millisecond)
	if outcome != tr.OutcomeOK || s.n != 3 {
		t.Fatalf("outcome %s after %d runs, want ok after 3: %v", outcome, s.n, res)
	}
	if res["replays"] != 2 || res["replay_ms"] == nil || !strings.Contains(res["first_unknown"].(string), "retry with --request-id src-s1") {
		t.Fatalf("the result does not record the replays: %v", res)
	}
}

// Replays end at the bound (the CLI's own --timeout): the answer stays unknown.
func TestSnapshotReplayEndsAtTheBound(t *testing.T) {
	s := &scripted{answers: []fakeAnswer{{out: lostSight("src-s1"), code: 3}}}
	outcome, res := snapshotReplay(context.Background(), s.run, "src-s1", 30*time.Millisecond, 5*time.Millisecond)
	if outcome != tr.OutcomeUnknown || s.n < 2 || s.n > 10 {
		t.Fatalf("outcome %s after %d runs: %v", outcome, s.n, res)
	}
	if res["replays"] == nil || !strings.Contains(res["detail"].(string), "replays ended at the bound") {
		t.Fatalf("the unknown does not say the replays ended: %v", res)
	}
}

// Only the lost-sight answer of this request id is replayed: another unknown,
// another request id's recovery, a refusal and a zero bound run once.
func TestSnapshotReplayOnlyTheLostSightUnknown(t *testing.T) {
	other, _ := json.Marshal(map[string]any{"code": "unavailable", "retryable": true, "message": "holder gone"})
	for name, c := range map[string]struct {
		a     fakeAnswer
		bound time.Duration
	}{
		"another unknown":     {fakeAnswer{out: string(other), code: 3}, time.Minute},
		"another request id":  {fakeAnswer{out: lostSight("src-s2"), code: 3}, time.Minute},
		"no bound":            {fakeAnswer{out: lostSight("src-s1"), code: 3}, 0},
		"exit without a body": {fakeAnswer{code: 3}, time.Minute},
	} {
		s := &scripted{answers: []fakeAnswer{c.a, ok(`{}`)}}
		if _, res := snapshotReplay(context.Background(), s.run, "src-s1", c.bound, time.Millisecond); s.n != 1 || res["replays"] != nil {
			t.Errorf("%s: %d runs, %v", name, s.n, res)
		}
	}
}

// A replay entered before the bound whose answer comes after it is not
// accepted, even when it is ok: here the clock passes the bound while the
// replay runs (review round 2).
func TestSnapshotReplayAnsweredAfterTheBoundStaysUnknown(t *testing.T) {
	clock := time.Unix(1_000_000, 0)
	snapshotReplayNow = func() time.Time { return clock }
	t.Cleanup(func() { snapshotReplayNow = time.Now })
	n := 0
	run := func(context.Context) (string, int, error) {
		n++
		if n == 1 {
			clock = clock.Add(35 * time.Second) // the first unknown comes 5 s before the bound
			return lostSight("src-s1"), 3, nil
		}
		clock = clock.Add(10 * time.Second) // the replay answers 5 s after it
		a := ok(`{"name":"s1"}`)
		return a.out, a.code, nil
	}
	outcome, res := snapshotReplay(context.Background(), run, "src-s1", 40*time.Second, time.Millisecond)
	if outcome != tr.OutcomeUnknown || n != 2 {
		t.Fatalf("outcome %s after %d runs, want unknown after 2: %v", outcome, n, res)
	}
	if d, _ := res["detail"].(string); !strings.HasPrefix(d, "replay answered after the bound 40s: ") {
		t.Fatalf("the unknown does not say the replay answered after the bound: %v", res)
	}
}

// A replay call runs under the shared deadline of the whole recovery window:
// a call that stalls until its context ends, then answers ok, stays unknown
// and returns at the bound, not when the stall ends (review round 2).
func TestSnapshotReplayStalledPastTheBoundStaysUnknown(t *testing.T) {
	n := 0
	run := func(ctx context.Context) (string, int, error) {
		n++
		if n == 1 {
			return lostSight("src-s1"), 3, nil
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
		a := ok(`{"name":"s1"}`)
		return a.out, a.code, nil
	}
	start := time.Now()
	outcome, res := snapshotReplay(context.Background(), run, "src-s1", 40*time.Millisecond, time.Millisecond)
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the stalled replay was not cut at the bound: %s", took)
	}
	if outcome != tr.OutcomeUnknown || n != 2 {
		t.Fatalf("outcome %s after %d runs, want unknown after 2: %v", outcome, n, res)
	}
	if d, _ := res["detail"].(string); !strings.HasPrefix(d, "replay answered after the bound 40ms: ") {
		t.Fatalf("the unknown does not say the replay answered after the bound: %v", res)
	}
}

// Cancellation during the pause before a replay ends the replays: no further
// run, the answer stays unknown and says why (review round 2).
func TestSnapshotReplayCancelledDuringThePause(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s := &scripted{answers: []fakeAnswer{{out: lostSight("src-s1"), code: 3}, ok(`{"name":"s1"}`)}}
	run := func(c context.Context) (string, int, error) {
		if s.n == 0 {
			time.AfterFunc(10*time.Millisecond, cancel)
		}
		return s.run(c)
	}
	start := time.Now()
	outcome, res := snapshotReplay(ctx, run, "src-s1", time.Minute, 500*time.Millisecond)
	if outcome != tr.OutcomeUnknown || s.n != 1 {
		t.Fatalf("outcome %s after %d runs, want unknown after 1: %v", outcome, s.n, res)
	}
	if took := time.Since(start); took > 400*time.Millisecond {
		t.Fatalf("the pause did not end at the cancellation: %s", took)
	}
	if d, _ := res["detail"].(string); !strings.HasPrefix(d, "replays cancelled: ") || !strings.Contains(d, "retry with --request-id src-s1") {
		t.Fatalf("the unknown does not say the replays were cancelled: %v", res)
	}
}

// An ok replay well before the bound is still ok (review round 2 control).
func TestSnapshotReplayOkBeforeTheBound(t *testing.T) {
	s := &scripted{answers: []fakeAnswer{{out: lostSight("src-s1"), code: 3}, ok(`{"name":"s1"}`)}}
	outcome, res := snapshotReplay(context.Background(), s.run, "src-s1", time.Minute, time.Millisecond)
	if outcome != tr.OutcomeOK || s.n != 2 || res["replays"] != 1 {
		t.Fatalf("outcome %s after %d runs, want ok after 2: %v", outcome, s.n, res)
	}
}
