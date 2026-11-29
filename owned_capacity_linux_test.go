//go:build linux

package testrunner

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/infra"
	"golang.org/x/sys/unix"
)

// Real owned-custodian/owned-exec children, not fabricated service receipts.
// Seventeen retained services plus one leaf is the EC stage's required shape.
func TestCustodyDeclaredServicesRemainLiveWhileLeafRuns(t *testing.T) {
	t.Setenv("S0A_TEST_CUSTODIAN", "")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	policy := ApprovedRunPolicy{Runner: exe, Jobs: map[string]JobPin{}}
	for n := 0; n < 18; n++ {
		policy.Jobs[fmt.Sprint(n)] = JobPin{}
	}
	runtime := approvedSSHRuntime(policy, nil, map[string]*infra.Node{"local": {IsNative: true}})
	a := testAdmission()
	a.OutputDir = t.TempDir()
	if err := os.Chmod(a.OutputDir, 0700); err != nil {
		t.Fatal(err)
	}
	a.WorkDeadline = time.Now().Add(8 * time.Second)
	a.HardDeadline = a.WorkDeadline.Add(2 * time.Second)
	s, err := NewRunScope(t.Context(), a, runtime.Jobs, func(context.Context, RunAdmission) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	spec := JobSpec{Node: "local", Executable: exe, SHA256: fmt.Sprintf("%x", sha256.Sum256(raw))}
	spec.Argv = []string{"s0a-empty-workload"}
	var services []JobHandle
	for n := 0; n < 17; n++ {
		h, err := s.Start(spec)
		if err != nil {
			t.Fatalf("background service %d cannot start with earlier services live: %v", n+1, err)
		}
		services = append(services, h)
	}
	leaf := spec
	leaf.Argv = []string{"s0a-profile-output"}
	h, err := s.Start(leaf)
	if err != nil {
		t.Fatal("leaf cannot run alongside the declared services:", err)
	}
	exit, err := s.Wait(t.Context(), h)
	if err != nil || !exit.Settled || exit.Code != 0 {
		t.Fatalf("leaf did not finish: %+v %v", exit, err)
	}
	for _, service := range services {
		fd, err := unix.PidfdOpen(service.job.identity.PID, 0)
		if err != nil {
			t.Fatal(err)
		}
		n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 0)
		unix.Close(fd)
		if err != nil || n != 0 {
			t.Fatalf("service stopped to make room for the leaf: %d %v", n, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, service := range services {
		fd, err := unix.PidfdOpen(service.job.identity.PID, 0)
		if fd >= 0 {
			unix.Close(fd)
		}
		if err != unix.ESRCH {
			t.Fatalf("settled service still exists: %v", err)
		}
	}
}

// testExpiry is a run context that reaches its deadline when the test says so:
// Err is DeadlineExceeded once expire is called, never because time passed.
type testExpiry struct {
	done chan struct{}
	once sync.Once
}

func newTestExpiry() *testExpiry { return &testExpiry{done: make(chan struct{})} }

func (e *testExpiry) expire()                   { e.once.Do(func() { close(e.done) }) }
func (*testExpiry) Deadline() (time.Time, bool) { return time.Time{}, false }
func (e *testExpiry) Done() <-chan struct{}     { return e.done }
func (*testExpiry) Value(any) any               { return nil }
func (e *testExpiry) Err() error {
	select {
	case <-e.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// capacityWaitsAndCancels runs eight real services and a ninth start on the
// native backend, its slots preset to preset when not 0, and returns what
// the control judges: the ninth must be seen blocked at the slot
// acquisition with every slot held, then end NOT_STARTED with
// DeadlineExceeded when the run context expires on the test's signal, and
// Close must succeed. No wall clock decides it: the work bound is the test
// binary's timeout less a margin to cancel, kill, join and settle (refused
// when less remains), so the eight real enrollments finish whenever load
// lets them.
func capacityWaitsAndCancels(t *testing.T, preset int) error {
	t.Helper()
	const margin = 60 * time.Second
	a, b, spec := nativeCustodyParts(t)
	a.CleanupReserve = time.Minute // The product's ceiling, for settling the real services.
	a.WorkDeadline = time.Now().Add(24 * time.Hour)
	if bound, ok := t.Deadline(); ok {
		a.WorkDeadline = bound.Add(-margin - a.CleanupReserve)
		if time.Until(a.WorkDeadline) < 30*time.Second {
			t.Fatalf("refused: %s left before the test timeout, below the %s margin plus the %s cleanup reserve plus 30 s of work", time.Until(bound).Round(time.Second), margin, a.CleanupReserve)
		}
	}
	a.HardDeadline = a.WorkDeadline.Add(a.CleanupReserve)
	if preset != 0 {
		b.slots = make(chan struct{}, preset)
	}
	run := newTestExpiry()
	t.Cleanup(run.expire)
	s, err := NewRunScope(run, a, b, func(context.Context, RunAdmission) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	spec.Argv = []string{"s0a-empty-workload"}
	for n := 0; n < 8; n++ {
		if _, err := s.Start(spec); err != nil {
			t.Fatal(err)
		}
	}
	if n := enrollParked(); n != 0 {
		t.Fatalf("%d enrollments already wait for a slot before the ninth", n)
	}
	ninth := make(chan error, 1)
	go func() {
		_, err := s.Start(spec)
		ninth <- err
	}()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for parked := false; !parked; {
		select {
		case err := <-ninth:
			run.expire()
			_ = s.Close()
			return fmt.Errorf("the ninth service returned without waiting for a slot (admitted when nil): %v", err)
		case <-tick.C:
			parked = enrollParked() == 1
		}
	}
	b.mu.Lock()
	slots := b.slots
	b.mu.Unlock()
	if cap(slots) != 8 || len(slots) != 8 {
		run.expire()
		<-ninth
		_ = s.Close()
		return fmt.Errorf("the default limit is not eight held slots: cap %d held %d", cap(slots), len(slots))
	}
	run.expire()
	if err := <-ninth; !errors.Is(err, ErrJobNotStarted) || !errors.Is(err, context.DeadlineExceeded) {
		_ = s.Close()
		return fmt.Errorf("default limit no longer bounds the ninth live service: %v", err)
	}
	if err := s.Close(); err != nil {
		return fmt.Errorf("close: %w", err)
	}
	return nil
}

// The default custody capacity bounds the ninth live service: it waits AT
// the slot acquisition (observed there, all eight slots held) and is
// cancelled when the run's context reaches its deadline.
func TestCustodyDefaultCapacityStillWaitsAndCancels(t *testing.T) {
	if err := capacityWaitsAndCancels(t, 0); err != nil {
		t.Fatal(err)
	}
}

// Red control of the test above: with nine slots the ninth service is
// admitted, so the control must fail, by the admission.
func TestCustodyCapacityControlFailsWhenANinthIsAdmitted(t *testing.T) {
	err := capacityWaitsAndCancels(t, 9)
	if err == nil || !strings.Contains(err.Error(), "returned without waiting for a slot (admitted when nil): <nil>") {
		t.Fatalf("with nine slots the control did not fail by the admission: %v", err)
	}
}
