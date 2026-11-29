package testrunner

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/infra"
)

// enrollParked counts the goroutines blocked in a select whose innermost
// non-runtime frame is SSHJobs.Enroll itself: Enroll's one select is its
// slot acquisition (its later waits are in custodyChannel.call, its reply
// decoder is Enroll.func2), so this is a call waiting for a custody slot,
// read from the runtime's own goroutine states.
func enrollParked() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	parked := 0
	for _, g := range strings.Split(string(buf), "\n\n") {
		lines := strings.Split(g, "\n")
		if len(lines) < 2 || !strings.Contains(lines[0], "[select") {
			continue
		}
		for _, l := range lines[1:] {
			if l == "" || strings.HasPrefix(l, "\t") || strings.HasPrefix(l, "runtime.") {
				continue
			}
			if strings.HasPrefix(l, "github.com/pingqiu/sw-test-runner.(*SSHJobs).Enroll(") {
				parked++
			}
			break
		}
	}
	return parked
}

// The detector above is itself controlled: an SSHJobs.Enroll whose slots
// are all held is seen parked at the acquisition (no process is started:
// the select comes before the command), and once its context ends it
// returns NOT_STARTED and is no longer seen. Red control: a goroutine
// blocked in a select outside Enroll is not counted.
func TestEnrollParkedSeesTheSlotWait(t *testing.T) {
	b := &SSHJobs{Nodes: map[string]*infra.Node{"local": {IsNative: true}}, Runner: "/nonexistent", slots: make(chan struct{}, 1)}
	b.slots <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := b.Enroll(ctx, "run/x", testAdmission(), JobSpec{Node: "local"})
		done <- err
	}()
	for enrollParked() != 1 {
		select {
		case err := <-done:
			t.Fatalf("returned without waiting: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, ErrJobNotStarted) || !errors.Is(err, context.Canceled) {
		t.Fatalf("after its context ended: %v", err)
	}
	if n := enrollParked(); n != 0 {
		t.Fatalf("still seen parked: %d", n)
	}
	// Red: a goroutine blocked in a select elsewhere is not counted.
	stop, other := make(chan struct{}), make(chan struct{})
	go func() {
		select {
		case <-stop:
		case <-other:
		}
	}()
	defer close(stop)
	time.Sleep(10 * time.Millisecond)
	if n := enrollParked(); n != 0 {
		t.Fatalf("a select outside Enroll counted: %d", n)
	}
}
