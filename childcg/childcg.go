// Package childcg places each child process the runner starts in a cgroup
// v2 leaf of its own while a run's cgroup subtree is live (the run's start
// check sets the leaf maker): the command is born in a fresh leaf, and
// once its leader exits that leaf is ended (every member killed, the leaf
// seen empty and removed), so the runner's own cgroup holds the runner
// alone and nothing a command left behind outlives it. On Linux the
// leader's exit is seen without reaping it, the leaf is ended (which also
// closes the output pipes a descendant kept), and only then is the
// command waited (reaped, its output copies joined). Before a run sets a
// maker, and on systems without cgroup v2, children start where the
// runner is and are waited plainly.
package childcg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"
	"time"
)

// Leaf is one command's own leaf: the held directory fd it is born in
// (CLONE_INTO_CGROUP), and End, which ends the leaf (its members killed,
// the leaf removed) and closes the fd; End's error is a run stop.
type Leaf struct {
	FD  int
	End func() error
}

// EndError is a command's leaf end that failed (a run stop): kept apart
// so that a caller whose context ended never drops it (EndFailed).
type EndError struct{ Err error }

func (e *EndError) Error() string { return "the command's leaf end: " + e.Err.Error() }
func (e *EndError) Unwrap() error { return e.Err }

// EndFailed says err holds a failed leaf end.
func EndFailed(err error) bool {
	var e *EndError
	return errors.As(err, &e)
}

// waitDelay bounds the wait for the output copies after the leaf's end
// (cmd.WaitDelay, when the caller set none): a backstop; once it fires the
// output is incomplete, an error.
const waitDelay = 10 * time.Second

var (
	mu sync.Mutex
	mk func() (*Leaf, error)
)

// Set makes every later child start in a fresh leaf from m.
func Set(m func() (*Leaf, error)) {
	mu.Lock()
	defer mu.Unlock()
	mk = m
}

// Clear makes later children start where the runner is.
func Clear() { Set(nil) }

func maker() func() (*Leaf, error) {
	mu.Lock()
	defer mu.Unlock()
	return mk
}

// Cmd is an exec.Cmd born in a leaf of its own (when a maker is set):
// Start makes the leaf and starts the command in it; Wait (and Run,
// Output, CombinedOutput) ends the leaf once the leader has exited, then
// reaps it. Never start or wait the embedded exec.Cmd directly.
type Cmd struct {
	*exec.Cmd
	mu   sync.Mutex
	leaf *Leaf
	err  error // the leaf's end, once ended
	done bool
}

// Command is exec.Command born in a leaf of its own.
func Command(name string, arg ...string) *Cmd {
	return &Cmd{Cmd: exec.Command(name, arg...)}
}

// CommandContext is exec.CommandContext born in a leaf of its own.
func CommandContext(ctx context.Context, name string, arg ...string) *Cmd {
	return &Cmd{Cmd: exec.CommandContext(ctx, name, arg...)}
}

// place makes the command's leaf (when a maker is set) and places the
// command in it. A leaf that cannot be made starts nothing.
func (c *Cmd) place() error {
	m := maker()
	if m == nil {
		return nil
	}
	l, err := m()
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.leaf = l
	c.mu.Unlock()
	apply(c.Cmd, l.FD)
	if c.Cmd.WaitDelay == 0 {
		c.Cmd.WaitDelay = waitDelay
	}
	return nil
}

func (c *Cmd) hasLeaf() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.leaf != nil
}

// endLeaf ends the command's leaf once (none: nothing) and answers its
// end's failure (an EndError), if any.
func (c *Cmd) endLeaf() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.leaf != nil && !c.done {
		c.done = true
		if err := c.leaf.End(); err != nil {
			c.err = &EndError{Err: err}
		}
	}
	return c.err
}

// end ends the leaf (once) and joins its failure to err.
func (c *Cmd) end(err error) error {
	e := c.endLeaf()
	if e == nil {
		return err
	}
	if err == nil {
		return e
	}
	return errors.Join(err, e)
}

// Start makes the command's leaf and starts the command born in it; when
// the start fails the leaf is ended at once.
func (c *Cmd) Start() error {
	if err := c.place(); err != nil {
		return err
	}
	if err := c.Cmd.Start(); err != nil {
		return c.end(err)
	}
	return nil
}

// Wait waits for the command and ends its leaf: with a leaf on Linux, the
// leader's exit (or its kill by the context) first, unreaped, then the
// leaf's end, then the reaping wait. A wait whose output copies were cut
// by the wait delay is an error: its output is incomplete.
func (c *Cmd) Wait() error {
	var pre error
	if c.hasLeaf() && earlyEnd {
		pre = exited(c.Cmd)
		c.endLeaf()
	}
	err := c.Cmd.Wait()
	if errors.Is(err, exec.ErrWaitDelay) {
		err = fmt.Errorf("its output is incomplete: %w", err)
	}
	if pre != nil {
		err = errors.Join(err, pre)
	}
	return c.end(err)
}

// Run starts the command in its leaf, waits, and ends the leaf.
func (c *Cmd) Run() error {
	if err := c.Start(); err != nil {
		return err
	}
	return c.Wait()
}

// Output is exec.Cmd.Output through this Cmd's Run: its standard output,
// and its standard error in an ExitError when the caller set none.
func (c *Cmd) Output() ([]byte, error) {
	if c.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	var out bytes.Buffer
	c.Stdout = &out
	var errb *bytes.Buffer
	if c.Stderr == nil {
		errb = &bytes.Buffer{}
		c.Stderr = errb
	}
	err := c.Run()
	if errb != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			ee.Stderr = errb.Bytes()
		}
	}
	return out.Bytes(), err
}

// CombinedOutput is exec.Cmd.CombinedOutput through this Cmd's Run.
func (c *Cmd) CombinedOutput() ([]byte, error) {
	if c.Stdout != nil {
		return nil, errors.New("exec: Stdout already set")
	}
	if c.Stderr != nil {
		return nil, errors.New("exec: Stderr already set")
	}
	var b bytes.Buffer
	c.Stdout, c.Stderr = &b, &b
	err := c.Run()
	return b.Bytes(), err
}
