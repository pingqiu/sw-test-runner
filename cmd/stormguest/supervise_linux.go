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

// reapWait bounds the wait for a killed guest to be reaped.
var reapWait = 30 * time.Second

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

// supervise runs the guest as its own process group, bounded by the
// duration plus --stuck-after: past it the group is killed and reaped, and
// only then is the kill recorded (no guest can append after the reap).
func supervise(args []string) int {
	f, err := parseRun("run", args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: %v\n", err)
		return exitRefused
	}
	if err := separateFileSystems(f.dir, f.ledger); err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: %v\n", err)
		return exitRefused
	}
	lf, err := os.OpenFile(f.ledger, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: %v\n", err)
		return exitRefused
	}
	lf.Close()
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: %v\n", err)
		return exitFailed
	}
	cmd := exec.Command(self, append([]string{"run-child"}, args...)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(os.Stderr, "stormguest run: %v\n", err)
		return exitFailed
	}
	pgid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigs)
	deadline := time.After(f.cfg.Duration + f.stuckAfter)
	for {
		select {
		case s := <-sigs:
			_ = syscall.Kill(-pgid, s.(syscall.Signal)) // the guest ends its run as interrupted
		case err := <-done:
			return childExit(err)
		case <-deadline:
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
			select {
			case <-done:
			case <-time.After(reapWait):
				fmt.Fprintf(os.Stderr, "stormguest run: killed past %v and not reaped within %v: its ledger may still grow\n", f.cfg.Duration+f.stuckAfter, reapWait)
				return exitUnreaped
			}
			led, err := stormguest.OpenLedger(f.ledger)
			if err == nil {
				err = led.Append(stormguest.Record{Kind: stormguest.KindKilled, Start: time.Now().UnixNano()})
				if cerr := led.Close(); err == nil {
					err = cerr
				}
			}
			fmt.Fprintf(os.Stderr, "stormguest run: killed past %v (an operation never returned); record: %v\n", f.cfg.Duration+f.stuckAfter, err)
			return exitKilled
		}
	}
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
