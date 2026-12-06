package v3block

import (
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

func (s *scripted) run() (string, int, error) {
	a := s.answers[min(s.n, len(s.answers)-1)]
	s.n++
	return a.out, a.code, nil
}

// A snapshot whose answer is the CLI's lost-sight unknown is replayed with
// the same request id until another answer: here two replays, then the
// snapshot's result. The result carries the replays and their time.
func TestSnapshotReplaysTheLostSightUnknown(t *testing.T) {
	s := &scripted{answers: []fakeAnswer{{out: lostSight("src-s1"), code: 3}, {out: lostSight("src-s1"), code: 3}, ok(`{"name":"s1"}`)}}
	outcome, res := snapshotReplay(s.run, "src-s1", time.Minute, time.Millisecond)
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
	outcome, res := snapshotReplay(s.run, "src-s1", 30*time.Millisecond, 5*time.Millisecond)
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
		if _, res := snapshotReplay(s.run, "src-s1", c.bound, time.Millisecond); s.n != 1 || res["replays"] != nil {
			t.Errorf("%s: %d runs, %v", name, s.n, res)
		}
	}
}
