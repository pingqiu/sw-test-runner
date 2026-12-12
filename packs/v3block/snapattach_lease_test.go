package v3block

import (
	"strings"
	"testing"
	"time"
)

// The product refuses to delete a volume whose lease is still live, even
// after its holder stopped; its procedure for a holder stopped by a signal is
// to keep it stopped and rerun the same request id at or after the time the
// refusal prints (docs/volume-lifecycle.md). The answers below are the
// product's, as it printed them for the runner's own sequence.
func reserveAt(t time.Time) string {
	return `{"code":"not_admitted","message":"stop the volume first: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = reserve volume deletion: workspace: deletion refused before persistence: workspace delete: live until ` +
		t.UTC().Format(time.RFC3339Nano) + `: workspace forced move lease expiry plus clock-skew margin has not passed"}`
}

func barrierAt(t time.Time) string {
	return `{"code":"not_admitted","retryable":true,"message":"retry the same --request-id after ` + t.UTC().Format(time.RFC3339Nano) + `"}`
}

const deletedAnswer = `{"volume":"vr001-0b","state":"deleted"}`

// leaseNode answers volume-delete from answers in turn (the last repeats),
// each computed when the delete runs; the dependent's release succeeds.
func leaseNode(answers ...func() (string, int)) *routeNode {
	i := 0
	return &routeNode{routes: []route{
		{" ops chunk volume-delete ", func(string) (string, int) {
			a := answers[min(i, len(answers)-1)]
			i++
			return a()
		}},
		{" ops chunk release ", func(string) (string, int) { return `{"state":"released"}`, 0 }},
	}}
}

func say(out string, code int) func() (string, int) { return func() (string, int) { return out, code } }

func in(d time.Duration, form func(time.Time) string, code int) func() (string, int) {
	return func() (string, int) { return form(time.Now().Add(d)), code }
}

func shortLease(t *testing.T, margin, bound time.Duration) {
	m, b := sdLeaseMargin, sdLeaseWaitBound
	sdLeaseMargin, sdLeaseWaitBound = margin, bound
	t.Cleanup(func() { sdLeaseMargin, sdLeaseWaitBound = m, b })
}

func deletes(n *routeNode) []string {
	var out []string
	for _, c := range n.cmds {
		if strings.Contains(c, " ops chunk volume-delete ") {
			out = append(out, c)
		}
	}
	return out
}

func TestSnapattachReleaseWaitsOutTheLease(t *testing.T) {
	shortLease(t, 10*time.Millisecond, 5*time.Second)
	// the first answer takes 200 ms: the wait is measured from the stop, not from it
	slow := func() (string, int) {
		time.Sleep(200 * time.Millisecond)
		return reserveAt(time.Now().Add(150 * time.Millisecond)), 1
	}
	n := leaseNode(slow, in(100*time.Millisecond, reserveAt, 1), in(100*time.Millisecond, barrierAt, 75), say(deletedAnswer, 0))
	r := headroomRun(n)
	start := time.Now()
	if err := r.releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001"}); err != nil {
		t.Fatalf("release while the lease runs out: %v", err)
	}
	took := time.Since(start)
	d := deletes(n)
	if len(d) != 4 {
		t.Fatalf("volume-delete issued %d times, want 4 (two Reserve refusals, one final barrier, then deleted)", len(d))
	}
	for i, c := range d {
		if !strings.Contains(c, "--request-id "+shellQuote("delete-vr001")) {
			t.Errorf("attempt %d does not reuse the request id delete-vr001: %s", i+1, c)
		}
	}
	// the first answer's 200 ms, then each rerun at its printed time: 150 + 100 + 100 ms plus margins
	if took < 550*time.Millisecond {
		t.Errorf("released after %s; the reruns did not wait for the printed times (>= 550 ms)", took)
	}
	if r.st.LeaseWaits != 1 || r.st.LeaseWaitMaxMs < 550 || r.st.LeaseWaitMaxMs > ms(took)+1 {
		t.Errorf("lease waits %d, max %.0f ms; want 1 and the stop-to-deleted wait (>= 550 ms, <= %.0f ms)", r.st.LeaseWaits, r.st.LeaseWaitMaxMs, ms(took))
	}
	if !strings.Contains(n.cmds[len(n.cmds)-1], " ops chunk release ") {
		t.Errorf("the last command is not the release of the dependent: %s", n.cmds[len(n.cmds)-1])
	}
}

func TestSnapattachReleaseDoesNotRerunBeforeThePrintedTime(t *testing.T) {
	shortLease(t, 0, 5*time.Second)
	var at time.Time
	var rerun time.Time
	i := 0
	n := &routeNode{routes: []route{
		{" ops chunk volume-delete ", func(string) (string, int) {
			i++
			if i == 1 {
				at = time.Now().Add(300 * time.Millisecond)
				return reserveAt(at), 1
			}
			rerun = time.Now()
			return deletedAnswer, 0
		}},
		{" ops chunk release ", func(string) (string, int) { return `{"state":"released"}`, 0 }},
	}}
	if err := headroomRun(n).releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001"}); err != nil {
		t.Fatal(err)
	}
	if rerun.Before(at) {
		t.Errorf("the rerun ran %s before the printed time", at.Sub(rerun))
	}
}

func TestSnapattachReleaseLeaseWaitIsBounded(t *testing.T) {
	// a printed time beyond the bound fails at once, naming it
	shortLease(t, time.Millisecond, 200*time.Millisecond)
	far := time.Now().Add(time.Hour)
	n := leaseNode(say(reserveAt(far), 1))
	done := make(chan error, 1)
	go func() { done <- headroomRun(n).releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001"}) }()
	var err error
	select {
	case err = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a time an hour away: the release waited instead of failing at once")
	}
	if err == nil || !strings.Contains(err.Error(), far.UTC().Format(time.RFC3339Nano)) || !strings.Contains(err.Error(), "bound") {
		t.Fatalf("a time an hour away: %v, want an error naming the bound and the time", err)
	}
	if d := len(deletes(n)); d != 1 {
		t.Errorf("volume-delete issued %d times for a time beyond the bound, want 1", d)
	}
	// a lease that never ends: the reruns stop at the bound
	n = leaseNode(in(20*time.Millisecond, reserveAt, 1))
	done = make(chan error, 1)
	go func() { done <- headroomRun(n).releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001"}) }()
	select {
	case err = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a lease that never ends: the reruns did not stop at sdLeaseWaitBound (200 ms here)")
	}
	if err == nil || !strings.Contains(err.Error(), "live until") || !strings.Contains(err.Error(), "bound") {
		t.Fatalf("a lease that never ends: %v, want an error naming the bound and the refusal's time", err)
	}
	if d := len(deletes(n)); d < 2 {
		t.Errorf("volume-delete issued %d times; a refusal within the bound is rerun", d)
	}
	for _, c := range n.cmds {
		if strings.Contains(c, " ops chunk release ") {
			t.Fatalf("the dependent was released although the volume was never deleted")
		}
	}
}

func TestSnapattachReleaseReissuesOnlyTheDocumentedRefusals(t *testing.T) {
	shortLease(t, time.Millisecond, 5*time.Second)
	soon := time.Now().Add(10 * time.Millisecond).UTC().Format(time.RFC3339Nano)
	reserve := func(tail string) string {
		return `{"code":"not_admitted"` + tail + `}`
	}
	msg := func(m string) string { return `,"message":"` + m + `"` }
	stop := "stop the volume first: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = reserve volume deletion: workspace: deletion refused before persistence: "
	for name, a := range map[string]func() (string, int){
		"reserve, no time":             say(reserve(msg(stop+"workspace delete: lease live")), 1),
		"reserve, time unparseable":    say(reserve(msg(stop+"workspace delete: live until soon: lease live")), 1),
		"reserve, no reason":           say(reserve(msg(stop+"workspace delete: live until "+soon+": ")), 1),
		"reserve, retryable":           say(reserve(`,"retryable":true`+msg(stop+"workspace delete: live until "+soon+": lease live")), 1),
		"reserve, exit 75":             say(reserve(msg(stop+"workspace delete: live until "+soon+": lease live")), 75),
		"reserve, other cause":         say(reserve(msg("stop the volume first: volume is serving")), 1),
		"records skipped in recovery":  say(reserve(msg(stop+"workspace delete: authority records were skipped during recovery; lease absence is unknown")), 1),
		"lease persistence uncertain":  say(reserve(msg(stop+"workspace delete: lease persistence uncertain; restart required")), 1),
		"barrier, not retryable":       say(reserve(`,"retryable":false`+msg("retry the same --request-id after "+soon)), 75),
		"barrier, no time":             say(reserve(`,"retryable":true`+msg("retry the same --request-id later")), 75),
		"barrier, exit 1":              say(reserve(`,"retryable":true`+msg("retry the same --request-id after "+soon)), 1),
		"barrier, text after the time": say(reserve(`,"retryable":true`+msg("retry the same --request-id after "+soon+" or later")), 75),
		"exit 75, other code":          say(`{"code":"remote_unavailable","retryable":true}`, 75),
		"conflict":                     say(`{"code":"conflict","retryable":true}`, 1),
		"has dependents":               say(`{"code":"snapshot_has_dependents","message":"snapshot \"s1\" has 1"}`, 1),
		"no answer":                    say("", 1),
	} {
		n := leaseNode(a, say(deletedAnswer, 0))
		r := headroomRun(n)
		if err := r.releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001"}); err == nil {
			t.Errorf("%s: release succeeded after rerunning an answer the procedure does not say to rerun", name)
		}
		if d := len(deletes(n)); d != 1 {
			t.Errorf("%s: volume-delete issued %d times, want 1", name, d)
		}
		if r.st.LeaseWaits != 0 {
			t.Errorf("%s: a lease wait counted without one", name)
		}
	}
}

func TestSnapattachReleaseCountsAWaitOnlyWhenDeleted(t *testing.T) {
	shortLease(t, time.Millisecond, 5*time.Second)
	for name, end := range map[string]func() (string, int){
		"not deleted": say(`{"volume":"vr001-0b","state":"pending"}`, 0),
		"refused":     say(`{"code":"conflict","retryable":true}`, 1),
	} {
		n := leaseNode(in(10*time.Millisecond, reserveAt, 1), end)
		r := headroomRun(n)
		if err := r.releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001"}); err == nil {
			t.Errorf("%s: release succeeded", name)
		}
		if r.st.LeaseWaits != 0 || r.st.LeaseWaitMaxMs != 0 {
			t.Errorf("%s: lease waits %d, max %.0f ms counted for a delete never admitted", name, r.st.LeaseWaits, r.st.LeaseWaitMaxMs)
		}
	}
}

func TestSnapattachDeleteSnapshotNeedsItsDeletedAnswer(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		ok   bool
	}{
		"deleted":    {`{"volumeID":"v1","name":"s1","state":"deleted"}`, true},
		"other name": {`{"volumeID":"v1","name":"s2","state":"deleted"}`, false},
		"no state":   {`{"volumeID":"v1","name":"s1"}`, false},
		"empty":      {`{}`, false},
		"not json":   {`ok`, false},
	} {
		n := &routeNode{routes: []route{{"/chunk/snapshot/delete", func(string) (string, int) { return c.body + "\n200 0.001", 0 }}}}
		err := headroomRun(n).deleteSnapshot("s1")
		if (err == nil) != c.ok {
			t.Errorf("%s: %v, want ok=%v", name, err, c.ok)
		}
	}

}

// The product's own wire text (its error-family test, the committed
// reservation's final barrier and the Reserve refusal): the advice carries
// the cause after the time.
func TestSnapattachLeaseRefusalReadsTheProductsText(t *testing.T) {
	const cause = "chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = workspace delete: live until 2026-12-03T13:00:00Z: lease expiry plus clock-skew margin has not elapsed"
	at := time.Date(2026, 12, 3, 13, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name, out, kind string
		code            int
	}{
		{"final barrier", `{"code":"not_admitted","retryable":true,"message":"retry the same --request-id after 2026-12-03T13:00:00Z: ` + cause + `"}`, "final barrier", 75},
		{"Reserve", `{"code":"not_admitted","message":"stop the volume first: ` + strings.Replace(cause, "chunkstore: volume delete not admitted", "chunkstore: volume delete not admitted: deletion refused before persistence", 1) + `"}`, "Reserve", 1},
	} {
		kind, until, ok := leaseRefusal(c.code, c.out)
		if !ok || kind != c.kind || !until.Equal(at) {
			t.Errorf("%s: %q %v %v; want %s at %v", c.name, kind, until, ok, c.kind, at)
		}
	}
	for name, msg := range map[string]string{
		"barrier, empty cause":      "retry the same --request-id after 2026-12-03T13:00:00Z: ",
		"barrier, undated cause":    "retry the same --request-id after soon: " + cause,
		"barrier, words after time": "retry the same --request-id after 2026-12-03T13:00:00Z or later",
	} {
		if kind, _, ok := leaseRefusal(75, `{"code":"not_admitted","retryable":true,"message":"`+msg+`"}`); ok {
			t.Errorf("%s: read as %s", name, kind)
		}
	}
}
