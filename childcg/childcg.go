// Package childcg places the runner's child processes in a cgroup v2 leaf
// while a run's cgroup subtree is live (the run's tools leaf, adopted by
// the run's start check): the runner's own cgroup then holds the runner
// alone, and every process it starts is a member of a leaf the run
// created. Before a run adopts a leaf, and on systems without cgroup v2,
// children start where the runner is.
package childcg

import (
	"context"
	"os/exec"
	"sync"
)

var (
	mu sync.Mutex
	fd = -1
)

// Set makes every later child start in the cgroup whose directory fd is
// f (held open by the caller for as long as children may start).
func Set(f int) {
	mu.Lock()
	defer mu.Unlock()
	fd = f
}

// Clear makes later children start where the runner is.
func Clear() { Set(-1) }

func current() int {
	mu.Lock()
	defer mu.Unlock()
	return fd
}

// Command is exec.Command placed in the adopted leaf (Apply).
func Command(name string, arg ...string) *exec.Cmd {
	c := exec.Command(name, arg...)
	Apply(c)
	return c
}

// CommandContext is exec.CommandContext placed in the adopted leaf (Apply).
func CommandContext(ctx context.Context, name string, arg ...string) *exec.Cmd {
	c := exec.CommandContext(ctx, name, arg...)
	Apply(c)
	return c
}
