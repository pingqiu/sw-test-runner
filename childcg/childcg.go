// Package childcg places each child process the runner starts in a cgroup
// v2 leaf of its own while a run's cgroup subtree is live (the run's start
// check sets the leaf maker): the command is born in a fresh leaf, and
// when its wait returns that leaf is ended (every member killed, the leaf
// seen empty and removed), so the runner's own cgroup holds the runner
// alone and nothing a command left behind outlives it. Before a run sets
// a maker, and on systems without cgroup v2, children start where the
// runner is.
package childcg

import (
	"context"
	"errors"
	"os/exec"
	"sync"
)

// Leaf is one command's own leaf: the held directory fd it is born in
// (CLONE_INTO_CGROUP), and End, which ends the leaf (its members killed,
// the leaf removed) and closes the fd; End's error is a run stop.
type Leaf struct {
	FD  int
	End func() error
}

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
// Start makes the leaf and starts the command in it; Wait, Run, Output and
// CombinedOutput end the leaf once the command's wait returns. Never start
// or wait the embedded exec.Cmd directly.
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
	return nil
}

// end ends the command's leaf once (none: nothing), joined with err.
func (c *Cmd) end(err error) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.leaf != nil && !c.done {
		c.done = true
		c.err = c.leaf.End()
	}
	if c.err == nil {
		return err
	}
	if err == nil {
		return c.err
	}
	return errors.Join(err, c.err)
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

// Wait waits for the command, then ends its leaf.
func (c *Cmd) Wait() error { return c.end(c.Cmd.Wait()) }

// Run starts the command in its leaf, waits, and ends the leaf.
func (c *Cmd) Run() error {
	if err := c.Start(); err != nil {
		return err
	}
	return c.Wait()
}

// Output is exec.Cmd.Output born in a leaf, ended after its wait.
func (c *Cmd) Output() ([]byte, error) {
	if err := c.place(); err != nil {
		return nil, err
	}
	out, err := c.Cmd.Output()
	return out, c.end(err)
}

// CombinedOutput is exec.Cmd.CombinedOutput born in a leaf, ended after its wait.
func (c *Cmd) CombinedOutput() ([]byte, error) {
	if err := c.place(); err != nil {
		return nil, err
	}
	out, err := c.Cmd.CombinedOutput()
	return out, c.end(err)
}
