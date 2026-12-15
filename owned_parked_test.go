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
// blocked in a select outside Enroll is not counted. Every wait is bounded
// locally, and the Enroll is cancelled and joined on every path.
func TestEnrollParkedSeesTheSlotWait(t *testing.T) {
	// Every wait here has a local bound, well below the test timeout.
	local := time.Now().Add(30 * time.Second)
	if d, ok := t.Deadline(); ok && d.Add(-10*time.Second).Before(local) {
		local = d.Add(-10 * time.Second)
	}
	b := &SSHJobs{Nodes: map[string]*infra.Node{"local": {IsNative: true}}, Runner: "/nonexistent", slots: make(chan struct{}, 1)}
	b.slots <- struct{}{}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := b.Enroll(ctx, "run/x", testAdmission(), JobSpec{Node: "local"})
		done <- err
	}()
	// On every path the Enroll's context is cancelled and its goroutine
	// joined, so a failed detection never leaves it parked.
	var result error
	joined := false
	join := func() error {
		if !joined {
			cancel()
			select {
			case result = <-done:
				joined = true
			case <-time.After(time.Until(local)):
				return errors.New("the cancelled Enroll did not return within the local bound")
			}
		}
		return result
	}
	defer func() {
		if !joined {
			if err := join(); err != nil && !joined {
				t.Error(err)
			}
		}
	}()
	for enrollParked() != 1 {
		if time.Now().After(local) {
			t.Fatalf("the Enroll was not seen parked at the slot within the local bound")
		}
		select {
		case err := <-done:
			joined, result = true, err
			t.Fatalf("returned without waiting: %v", err)
		case <-time.After(5 * time.Millisecond):
		}
	}
	err := join()
	if !joined {
		t.Fatal(err)
	}
	if !errors.Is(err, ErrJobNotStarted) || !errors.Is(err, context.Canceled) {
		t.Fatalf("after its context ended: %v", err)
	}
	if n := enrollParked(); n != 0 {
		t.Fatalf("still seen parked: %d", n)
	}
	// Red: a goroutine blocked in a select elsewhere is not counted. It is
	// released and joined on every path.
	stop, other, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-stop:
		case <-other:
		}
	}()
	defer func() {
		close(stop)
		select {
		case <-exited:
		case <-time.After(time.Until(local)):
			t.Error("the red control's goroutine did not exit within the local bound")
		}
	}()
	time.Sleep(10 * time.Millisecond)
	if n := enrollParked(); n != 0 {
		t.Fatalf("a select outside Enroll counted: %d", n)
	}
}
