//go:build linux

package testkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Child owns a process group. The watchdog kills descendants on deadline,
// explicit stop or leader exit, while the leader PID is still reserved.
type Child struct {
	cleanupOnce sync.Once
	cleanupErr  error
	fixture     *Fixture
	pgid        int
	grace       time.Duration
	done        chan struct{}
	stop        chan struct{}

	waitErr error
	killErr error
}

// Command describes a child without requiring tests to construct raw exec commands.
type Command struct {
	Name           string
	Args           []string
	Dir            string
	Env            []string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// StartChild launches a process group with a deadline-backed watchdog.
// Call Join for the leader's status and Stop to kill and join the group early.
func StartChild(f *Fixture, ctx context.Context, grace time.Duration, command Command) (*Child, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, errUnbounded
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !time.Now().Before(deadline) {
		return nil, context.DeadlineExceeded
	}
	if grace <= 0 {
		return nil, errors.New("testkit: child cleanup grace must be positive")
	}
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		return nil, fmt.Errorf("testkit: procfs required: %w", err)
	}
	cmd := exec.Command(command.Name, command.Args...)
	cmd.Dir, cmd.Env = command.Dir, command.Env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = command.Stdin, command.Stdout, command.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = grace
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &Child{fixture: f, pgid: cmd.Process.Pid, grace: grace, done: make(chan struct{}), stop: make(chan struct{})}
	// Observe exit without reaping. Keeping the leader PID reserved lets the
	// watchdog signal its group before Wait can release the numeric group ID.
	leader := make(chan error, 1)
	go func() {
		for {
			var info unix.Siginfo
			err := unix.Waitid(unix.P_PID, c.pgid, &info, unix.WEXITED|unix.WNOWAIT, nil)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			leader <- err
			return
		}
	}()
	go func() {
		defer close(c.done)
		var observation error
		observed := false
		select {
		case observation = <-leader:
			observed = true
		case <-ctx.Done():
		case <-c.stop:
		}
		// A ready leader and an expired deadline can race in the select.
		// The clock also covers a deadline whose context timer has not run.
		watchdogErr := ctx.Err()
		if !time.Now().Before(deadline) {
			watchdogErr = context.DeadlineExceeded
		}
		if watchdogErr != nil {
			watchdogErr = fmt.Errorf("child watchdog: %w", watchdogErr)
		}
		if observation == nil {
			if err := syscall.Kill(-c.pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
				c.killErr = err
			}
		}
		if observation != nil {
			c.killErr = observation
		}
		if c.killErr == nil {
			cleanup, cancel := Deadline(f.t, context.Background(), grace)
			c.killErr = Poll(cleanup, 5*time.Millisecond, func(context.Context) (bool, error) {
				alive, err := groupAlive(c.pgid)
				return !alive, err
			})
			cancel()
		}
		if c.killErr != nil {
			f.stuck.Store(true)
		}
		if !observed {
			observation = <-leader
		}
		c.waitErr = errors.Join(watchdogErr, observation, c.killErr, cmd.Wait())
	}()

	f.t.Cleanup(func() {
		if err := c.Stop(); err != nil {
			f.t.Errorf("stop child group %d: %v", c.pgid, err)
		}
	})
	return c, nil
}

// Pgid is the child's process group: the leader's PID.
func (c *Child) Pgid() int { return c.pgid }

// Join reports watchdog expiry even if the leader exited successfully.
// Otherwise it returns the leader exit and group cleanup results.
func (c *Child) Join(ctx context.Context) error {
	if err := c.fixture.Join(ctx, c.done); err != nil {
		return err
	}
	return c.waitErr
}

// Stop proves the leader and all in-group descendants have stopped within
// one budget. If proof fails, the fixture is retained.
func (c *Child) Stop() error {
	c.cleanupOnce.Do(func() { c.cleanupErr = c.stopGroup() })
	return c.cleanupErr
}

func (c *Child) stopGroup() error {
	close(c.stop)
	ctx, cancel := Deadline(c.fixture.t, context.Background(), c.grace)
	defer cancel()
	if err := c.fixture.Join(ctx, c.done); err != nil {
		return err
	}
	if c.killErr != nil {
		c.fixture.stuck.Store(true)
		return c.killErr
	}
	return nil
}

// ProcessAlive reports whether a PID is running. Zombies and dead processes
// can still have a procfs entry and respond successfully to signal zero.
func ProcessAlive(pid int) (bool, error) {
	alive, _, err := processStat(pid)
	return alive, err
}

// ProcStat is one process's procfs state: alive (not a zombie or dead),
// its process group and its start time (clock ticks after boot, field 22
// of /proc/PID/stat): a PID reused by another process has another start.
type ProcStat struct {
	Alive bool
	Group int
	Start string
}

// ReadProcStat reads pid's procfs state. It fails closed: exists is false
// only when /proc/PID/stat does not exist; any other read or parse failure
// is an error, never "gone".
func ReadProcStat(pid int) (st ProcStat, exists bool, err error) {
	if pid <= 0 {
		return ProcStat{}, false, errors.New("testkit: invalid PID")
	}
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if errors.Is(err, os.ErrNotExist) {
		return ProcStat{}, false, nil
	}
	if err != nil {
		return ProcStat{}, true, err
	}
	s := string(raw)
	end := strings.LastIndexByte(s, ')')
	if end < 0 {
		return ProcStat{}, true, fmt.Errorf("testkit: malformed proc stat for PID %d", pid)
	}
	fields := strings.Fields(s[end+1:]) // fields[0] is field 3: field N is fields[N-3]
	if len(fields) < 20 {
		return ProcStat{}, true, fmt.Errorf("testkit: incomplete proc stat for PID %d", pid)
	}
	group, err := strconv.Atoi(fields[2])
	if err != nil {
		return ProcStat{}, true, fmt.Errorf("testkit: proc stat group for PID %d: %w", pid, err)
	}
	if _, err := strconv.ParseUint(fields[19], 10, 64); err != nil {
		return ProcStat{}, true, fmt.Errorf("testkit: proc stat start for PID %d: %w", pid, err)
	}
	return ProcStat{Alive: fields[0] != "Z" && fields[0] != "X" && fields[0] != "x", Group: group, Start: fields[19]}, true, nil
}

func processStat(pid int) (bool, int, error) {
	if pid <= 0 {
		return false, 0, errors.New("testkit: invalid PID")
	}
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if errors.Is(err, os.ErrNotExist) {
		return false, 0, nil
	}
	if err != nil {
		return false, 0, err
	}
	s := string(raw)
	end := strings.LastIndexByte(s, ')')
	if end < 0 {
		return false, 0, fmt.Errorf("testkit: malformed proc stat for PID %d", pid)
	}
	fields := strings.Fields(s[end+1:])
	if len(fields) < 3 {
		return false, 0, fmt.Errorf("testkit: incomplete proc stat for PID %d", pid)
	}
	group, err := strconv.Atoi(fields[2])
	return fields[0] != "Z" && fields[0] != "X" && fields[0] != "x", group, err
}

// GroupAlive reports whether any live process (not a zombie) is a member of
// process group pgid, by procfs: for a group a test owns but did not start
// with StartChild (one a child put its descendants in).
func GroupAlive(pgid int) (bool, error) {
	if pgid <= 0 {
		return false, errors.New("testkit: invalid process group")
	}
	return groupAlive(pgid)
}

func groupAlive(pgid int) (bool, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		alive, group, err := processStat(pid)
		if err != nil {
			return false, err
		}
		if alive && group == pgid {
			return true, nil
		}
	}
	return false, nil
}
