package v3block

import (
	"strings"
	"testing"
	"time"
)

// The product refuses to delete a volume whose lease is still live, even
// after its holder stopped: the delete is reissued with the same request id
// until the lease ends (docs/volume-lifecycle.md, "If you sealed and then
// stopped blockvolume with a signal").
const (
	reserveRefused = `{"code":"not_admitted","message":"stop the volume first: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = reserve volume deletion: workspace: deletion refused before persistence: workspace delete: live until 2026-12-11T17:26:07Z: lease live"}`
	barrierRefused = `{"code":"not_admitted","retryable":true,"message":"retry the same --request-id after 2026-12-11T17:26:07Z"}`
	deletedAnswer  = `{"volume":"vr001-0b","state":"deleted"}`
)

// leaseNode answers volume-delete from answers in turn (the last repeats);
// the release of the dependent always succeeds.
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

func shortLease(t *testing.T, every, bound time.Duration) {
	e, b := sdLeaseRetryEvery, sdLeaseWaitBound
	sdLeaseRetryEvery, sdLeaseWaitBound = every, bound
	t.Cleanup(func() { sdLeaseRetryEvery, sdLeaseWaitBound = e, b })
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
	shortLease(t, time.Millisecond, 5*time.Second)
	n := leaseNode(say(reserveRefused, 1), say(reserveRefused, 1), say(barrierRefused, 75), say(deletedAnswer, 0))
	if err := headroomRun(n).releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001"}); err != nil {
		t.Fatalf("release while the lease runs out: %v", err)
	}
	d := deletes(n)
	if len(d) != 4 {
		t.Fatalf("volume-delete issued %d times, want 4 (two Reserve refusals, one final barrier, then deleted)", len(d))
	}
	for i, c := range d {
		if !strings.Contains(c, "--request-id "+shellQuote("delete-vr001")) {
			t.Errorf("attempt %d does not reuse the request id delete-vr001: %s", i+1, c)
		}
	}
	if !strings.Contains(n.cmds[len(n.cmds)-1], " ops chunk release ") {
		t.Errorf("the last command is not the release of the dependent: %s", n.cmds[len(n.cmds)-1])
	}
}

func TestSnapattachReleaseLeaseWaitIsBounded(t *testing.T) {
	shortLease(t, time.Millisecond, 30*time.Millisecond)
	n := leaseNode(say(reserveRefused, 1))
	done := make(chan error, 1)
	go func() { done <- headroomRun(n).releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001"}) }()
	var err error
	select {
	case err = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a lease that never ends: the reruns did not stop at sdLeaseWaitBound (30 ms here)")
	}
	if err == nil || !strings.Contains(err.Error(), "live until 2026-12-11T17:26:07Z") || !strings.Contains(err.Error(), "bound") {
		t.Fatalf("a lease that never ends: %v, want an error naming the bound and the refusal's time", err)
	}
	if d := len(deletes(n)); d < 2 {
		t.Errorf("volume-delete issued %d times; a refusal within the bound is reissued", d)
	}
	for _, c := range n.cmds {
		if strings.Contains(c, " ops chunk release ") {
			t.Fatalf("the dependent was released although the volume was never deleted")
		}
	}
}

func TestSnapattachReleaseReissuesOnlyTheDocumentedRefusals(t *testing.T) {
	shortLease(t, time.Millisecond, 5*time.Second)
	for name, a := range map[string]func() (string, int){
		"not admitted, other cause": say(`{"code":"not_admitted","message":"stop the volume first: volume is serving"}`, 1),
		"exit 75, other code":       say(`{"code":"remote_unavailable","retryable":true}`, 75),
		"conflict":                  say(`{"code":"conflict","retryable":true}`, 1),
		"has dependents":            say(`{"code":"snapshot_has_dependents","message":"snapshot \"s1\" has 1"}`, 1),
		"no answer":                 say("", 1),
	} {
		n := leaseNode(a, say(deletedAnswer, 0))
		if err := headroomRun(n).releaseTarget(&vsVolume{Name: "vr001", NQN: "nqn.test:vr001"}); err == nil {
			t.Errorf("%s: release succeeded after reissuing an answer the procedure does not say to rerun", name)
		}
		if d := len(deletes(n)); d != 1 {
			t.Errorf("%s: volume-delete issued %d times, want 1", name, d)
		}
	}
}
