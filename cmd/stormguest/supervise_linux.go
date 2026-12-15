//go:build linux

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/pingqiu/sw-test-runner/packs/v3block/stormguest"
)

var (
	// reapWait bounds the wait for a killed guest to be reaped.
	reapWait = 30 * time.Second
	// ioWait bounds each piece of the supervisor's own file system work.
	ioWait = 30 * time.Second
	// holdIO and killGroup are seams for tests: a test holds a phase of the
	// supervisor's file system work, or keeps the guest's group alive.
	holdIO    = func(phase string) {}
	killGroup = func(pgid int) { _ = syscall.Kill(-pgid, syscall.SIGKILL) }
)

// errNotReturned is file system work that did not return within ioWait.
var errNotReturned = errors.New("did not return")

// bounded runs fn, a piece of the supervisor's own file system work, within
// ioWait. Past it the work may still be pending (a call blocked in the
// kernel cannot be withdrawn): the supervisor then claims nothing terminal.
func bounded(phase string, fn func() error) error { return boundedFor(phase, ioWait, fn) }

// boundedFor is bounded with its own wait (the run's bound left, when that is
// shorter than ioWait).
func boundedFor(phase string, wait time.Duration, fn func() error) error {
	ch := make(chan error, 1)
	go func() {
		holdIO(phase)
		ch <- fn()
	}()
	if wait <= 0 {
		wait = 0
	}
	select {
	case err := <-ch:
		return err
	case <-time.After(wait):
		return fmt.Errorf("%s %w within %v", phase, errNotReturned, wait)
	}
}

// refusal is a check that refuses the run (exit 2), not one that failed.
type refusal struct{ error }

// separateFileSystems refuses a ledger inside the guest's directory, or on
// its file system (through any symlink): a rollback of the tested file system
// must not roll its evidence back with it.
func separateFileSystems(dir, ledger string) error {
	d, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("--dir: %w", err)
	}
	ld, err := filepath.EvalSymlinks(filepath.Dir(ledger))
	if err != nil {
		return fmt.Errorf("--ledger's directory: %w", err)
	}
	if rel, err := filepath.Rel(d, ld); err == nil && rel != ".." && !strings.HasPrefix(rel, "../") {
		return fmt.Errorf("the ledger %s is inside the guest's directory %s", ledger, dir)
	}
	var ds, ls syscall.Stat_t
	if err := syscall.Stat(d, &ds); err != nil {
		return err
	}
	if err := syscall.Stat(ld, &ls); err != nil {
		return err
	}
	if ds.Dev == ls.Dev {
		return fmt.Errorf("the ledger %s is on the guest's file system (device %d)", ledger, ds.Dev)
	}
	return nil
}

// prepare checks where the ledger goes and creates it, empty.
func prepare(f runFlags) error {
	if err := separateFileSystems(f.dir, f.ledger); err != nil {
		return refusal{err}
	}
	lf, err := os.OpenFile(f.ledger, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return refusal{err}
	}
	return lf.Close()
}

// supervise runs the guest as its own process group, bounded from the
// supervisor's start by the duration plus --stuck-after: past it the group is
// killed and reaped. Once the guest's process is reaped (no guest can append
// after it), the ledger gets its end record. Each piece of the supervisor's
// own file system work is bounded by ioWait; one that does not return, or a
// guest that is not reaped, ends the supervisor not terminal (exit 6).
func supervise(args []string) int {
	f, err := parseRun("run", args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: %v\n", err)
		return exitRefused
	}
	bound := f.cfg.Duration + f.stuckAfter // representable: both are capped
	runEnd := time.Now().Add(bound)
	deadline := time.NewTimer(bound) // from the supervisor's start: its checks and the guest's launch are inside it
	defer deadline.Stop()
	// Preparation waits at most ioWait, and never past the run's bound.
	if err := boundedFor("checks and ledger creation", min(ioWait, time.Until(runEnd)), func() error { return prepare(f) }); err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: %v\n", err)
		var r refusal
		switch {
		case errors.As(err, &r):
			return exitRefused
		case errors.Is(err, errNotReturned):
			return exitNotTerminal
		default:
			return exitFailed
		}
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: %v\n", err)
		return end(f.ledger, stormguest.EndExited, exitFailed) // no guest ran: the ledger is empty, and ends
	}
	if !time.Now().Before(runEnd) {
		fmt.Fprintf(os.Stderr, "stormguest run: the run's bound %v passed during preparation: no guest launched\n", bound)
		return exitFailed // the ledger is empty and nothing will write it: no final verify judges it
	}
	cmd := exec.Command(self, append([]string{"run-child"}, args...)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// The launch is inside the bound too: a start that has not returned by
	// the deadline ends the supervisor not terminal; one that completes later
	// has its group killed (as long as this process lives).
	started := make(chan error, 1)
	go func() {
		holdIO("guest start")
		err := cmd.Start()
		started <- err
	}()
	select {
	case err := <-started:
		if err != nil {
			fmt.Fprintf(os.Stderr, "stormguest run: %v\n", err)
			return end(f.ledger, stormguest.EndExited, exitFailed)
		}
	case <-deadline.C:
		go func() {
			if <-started == nil {
				killGroup(cmd.Process.Pid)
			}
		}()
		fmt.Fprintf(os.Stderr, "stormguest run: the guest's start did not return within the run's bound %v: not terminal\n", bound)
		return exitNotTerminal
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigs)
	for {
		select {
		case s := <-sigs:
			_ = syscall.Kill(-pgid, s.(syscall.Signal)) // the guest ends its run as interrupted
		case err := <-done:
			return end(f.ledger, stormguest.EndExited, childExit(err))
		case <-deadline.C:
			killGroup(pgid)
			select {
			case <-done:
			case <-time.After(reapWait):
				fmt.Fprintf(os.Stderr, "stormguest run: killed past %v and not reaped within %v: its ledger may still grow\n", bound, reapWait)
				return exitNotTerminal
			}
			fmt.Fprintf(os.Stderr, "stormguest run: killed past %v (an operation never returned)\n", bound)
			return end(f.ledger, stormguest.EndKilled, exitKilled)
		}
	}
}

// end writes the ledger's end record (the guest's process is reaped) and
// returns code, or exitNotTerminal when the end record was not written.
func end(ledger, how string, code int) int {
	err := bounded("the ledger's end record", func() error {
		return stormguest.EndLedger(ledger, how, time.Now().UnixNano())
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: the ledger's end record: %v (exit %d withheld: not terminal)\n", err, code)
		return exitNotTerminal
	}
	return code
}

// childExit is the supervisor's exit for the guest's own.
func childExit(err error) int {
	var ee *exec.ExitError
	switch {
	case err == nil:
		return exitOK
	case errors.As(err, &ee) && ee.Exited():
		return ee.ExitCode()
	default:
		fmt.Fprintf(os.Stderr, "stormguest run: the guest ended: %v\n", err)
		return exitFailed
	}
}
