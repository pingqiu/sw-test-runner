//go:build linux

package testkit

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

func TestProcessStatReadErrors(t *testing.T) {
	const pid = 123
	path := filepath.Join("/proc", strconv.Itoa(pid), "stat")
	for _, tc := range []struct {
		name    string
		readErr error
		wantErr error
	}{
		{"gone before open", syscall.ENOENT, nil},
		{"gone during read", syscall.ESRCH, nil},
		{"permission denied", syscall.EACCES, syscall.EACCES},
	} {
		t.Run(tc.name, func(t *testing.T) {
			alive, group, err := processStatWithReader(pid, func(name string) ([]byte, error) {
				if name != path {
					t.Fatalf("read %q, want %q", name, path)
				}
				return nil, &os.PathError{Op: "read", Path: name, Err: tc.readErr}
			})
			if alive || group != 0 || !errors.Is(err, tc.wantErr) {
				t.Fatalf("processStat = (%t, %d, %v), want (false, 0, %v)", alive, group, err, tc.wantErr)
			}
		})
	}
}

func TestWatchdogKillsWholeGroupAtDeadline(t *testing.T) {
	f := NewFixture(t)
	ctx, cancel := Deadline(t, context.Background(), time.Second)
	defer cancel()
	pidfile := filepath.Join(f.Dir(), "child.pid")
	// Keep the leader and descendant alive until the watchdog fires.
	child, err := StartChild(f, ctx, time.Second, Command{Name: "sh", Args: []string{"-c", "sleep 60 </dev/null >/dev/null 2>&1 & echo $! > \"$1\"; wait", "sh", pidfile}})
	if err != nil {
		t.Fatal(err)
	}
	probeCtx, stop := Deadline(t, context.Background(), time.Second)
	defer stop()
	var pid int
	if err := Poll(probeCtx, time.Millisecond, func(context.Context) (bool, error) {
		b, err := os.ReadFile(pidfile)
		if errors.Is(err, os.ErrNotExist) || err == nil && len(b) == 0 {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		pid, err = strconv.Atoi(string(b[:len(b)-1]))
		return err == nil, err
	}); err != nil {
		t.Fatal(err)
	}
	if err := Poll(probeCtx, time.Millisecond, func(context.Context) (bool, error) { return ProcessAlive(pid) }); err != nil {
		t.Fatalf("could not observe live descendant: %v", err)
	}
	ended, stopWait := Deadline(t, context.Background(), 3*time.Second)
	defer stopWait()
	if err := Poll(ended, time.Millisecond, func(context.Context) (bool, error) {
		alive, err := ProcessAlive(pid)
		return !alive, err
	}); err != nil {
		t.Fatalf("watchdog left descendant live: %v", err)
	}
	if err := child.Stop(); err != nil {
		t.Fatal(err)
	}
}

func TestChildCompletionReportsExit(t *testing.T) {
	f := NewFixture(t)
	ctx, cancel := Deadline(t, context.Background(), time.Second)
	defer cancel()
	child, err := StartChild(f, ctx, time.Second, Command{Name: "sh", Args: []string{"-c", "exit 7"}})
	if err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := child.Join(ctx); !errors.As(err, &exit) || exit.ExitCode() != 7 {
		t.Fatalf("expected exit 7, got %v", err)
	}
}

// The watchdog cannot rely on the timer goroutine having delivered Done
// when the zero-exit leader is observed after the deadline.
type undeliveredDeadline struct {
	context.Context
	at time.Time
}

func (c undeliveredDeadline) Deadline() (time.Time, bool) { return c.at, true }

func TestLateZeroExitReportsWatchdogDeadline(t *testing.T) {
	f := NewFixture(t)
	release := filepath.Join(f.Dir(), "release")
	watchdog := undeliveredDeadline{Context: context.Background(), at: time.Now().Add(100 * time.Millisecond)}
	child, err := StartChild(f, watchdog, time.Second, Command{Name: "sh", Args: []string{"-c", "while [ ! -e \"$1\" ]; do sleep .01; done; exit 0", "sh", release}})
	if err != nil {
		t.Fatal(err)
	}
	join, stop := Deadline(t, context.Background(), 2*time.Second)
	defer stop()
	if err := Poll(join, time.Millisecond, func(context.Context) (bool, error) { return time.Now().After(watchdog.at), nil }); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := child.Join(join); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("late exit 0 returned %v", err)
	}
}
