package actions

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/infra"
)

// getNode retrieves the infra.Node for the named node from the action context.
func GetNode(actx *tr.ActionContext, name string) (*infra.Node, error) {
	if name == "" {
		// Try to get the first available node.
		for _, n := range actx.Nodes {
			if nn, ok := n.(*infra.Node); ok {
				return nn, nil
			}
		}
		return nil, fmt.Errorf("no nodes available")
	}
	n, ok := actx.Nodes[name]
	if !ok {
		return nil, fmt.Errorf("node %q not found", name)
	}
	nn, ok := n.(*infra.Node)
	if !ok {
		return nil, fmt.Errorf("node %q is not an infra.Node", name)
	}
	return nn, nil
}

// getTargetNode retrieves the node associated with a target.
func GetTargetNode(actx *tr.ActionContext, targetName string) (*infra.Node, error) {
	spec, ok := actx.Scenario.Targets[targetName]
	if !ok {
		return nil, fmt.Errorf("target %q not in scenario", targetName)
	}
	return GetNode(actx, spec.Node)
}

// getTargetHost returns the host address for a target's node.
func GetTargetHost(actx *tr.ActionContext, targetName string) (string, error) {
	spec, ok := actx.Scenario.Targets[targetName]
	if !ok {
		return "", fmt.Errorf("target %q not in scenario", targetName)
	}
	nodeSpec, ok := actx.Scenario.Topology.Nodes[spec.Node]
	if !ok {
		return "", fmt.Errorf("node %q not in topology", spec.Node)
	}
	if nodeSpec.IsLocal {
		return "127.0.0.1", nil
	}
	return nodeSpec.Host, nil
}

func ParseDuration(s string) (time.Duration, error) {
	return time.ParseDuration(s)
}

// probeRunner is what a wait handler's probe runs a command on (a node).
type probeRunner interface {
	Run(ctx context.Context, cmd string) (stdout, stderr string, exitCode int, err error)
}

// probeNode is the node a wait handler's probes run on: the named node
// (GetNode); tests stand in a runner of their own.
var probeNode = func(actx *tr.ActionContext, name string) (probeRunner, error) {
	n, err := GetNode(actx, name)
	if err != nil {
		return nil, err
	}
	return n, nil
}

// withinParam is a migrated wait handler's own give-up, the same rule for
// every one: the step's within param, a positive duration, or the
// handler's stated default def when it is omitted or empty (0: none).
// Anything else (malformed, zero, negative) is refused at the step, before
// any probe: never a silent default, never an unbounded wait. The step's
// timeout is the engine's cap alone and never a handler's wait: within
// sits below it.
func withinParam(action string, act tr.Action, def time.Duration) (time.Duration, error) {
	d := def
	if raw := act.Params["within"]; raw != "" {
		v, err := ParseDuration(raw)
		if err != nil || v <= 0 {
			return 0, fmt.Errorf("within %q: a positive duration is required", raw)
		}
		d = v
	}
	if withinSet != nil {
		withinSet(action, d)
	}
	return d, nil
}

// withinSet, nil but in tests, is told each migrated handler's within as
// it chose it (0: none).
var withinSet func(action string, d time.Duration)

// probeJoinGrace bounds how long a wait handler waits at its teardown for
// a probe its within ended, once released, to return.
var probeJoinGrace = 2 * time.Second

// errWithinEnded is a probe's answer when the handler's within ended
// before the probe answered: the probe is abandoned, its answer (if it ever
// comes) never accepted.
var errWithinEnded = errors.New("its within ended before the probe answered")

// prober owns a wait handler's probes. Every probe runs under its within
// context (ctx: the step's when the handler has no within), at most one at
// a time (single-flight), none dispatched once that context is done. A
// probe still running when within ends is abandoned for the moment (its
// answer never accepted) but stays owned: at the handler's teardown
// (finish) the prober releases it (cancels its context) and joins it, up
// to probeJoinGrace; one that does not return by then fails the handler
// stop, named, rather than being left behind silently.
type prober struct {
	ctx    context.Context
	cancel context.CancelFunc
	busy   chan struct{} // closed when the abandoned probe returns; nil when none
}

// newProber starts a handler's within clock: within 0 is none (the step's
// context alone).
func newProber(ctx context.Context, within time.Duration) *prober {
	p := &prober{}
	if within > 0 {
		p.ctx, p.cancel = context.WithTimeout(ctx, within)
	} else {
		p.ctx, p.cancel = context.WithCancel(ctx)
	}
	return p
}

// probeWithin runs one blocking probe for p. Its answer counts only when it
// came while p's context was live; otherwise errWithinEnded.
func probeWithin[T any](p *prober, f func(context.Context) (T, error)) (T, error) {
	var zero T
	if p.busy != nil || p.ctx.Err() != nil {
		return zero, errWithinEnded
	}
	type answer struct {
		v   T
		err error
	}
	ch := make(chan answer, 1)
	busy := make(chan struct{})
	go func() {
		defer close(busy)
		v, err := f(p.ctx)
		ch <- answer{v, err}
	}()
	select {
	case a := <-ch:
		<-busy
		if p.ctx.Err() != nil {
			return zero, errWithinEnded
		}
		return a.v, a.err
	case <-p.ctx.Done():
		p.busy = busy
		return zero, errWithinEnded
	}
}

// runWithin is probeWithin for a command on a node: exit -1 and
// errWithinEnded when within ended first.
func runWithin(p *prober, n probeRunner, cmd string) (string, string, int, error) {
	type out struct {
		stdout, stderr string
		code           int
	}
	o, err := probeWithin(p, func(c context.Context) (out, error) {
		so, se, code, err := n.Run(c, cmd)
		return out{so, se, code}, err
	})
	if errors.Is(err, errWithinEnded) {
		return "", "", -1, err
	}
	return o.stdout, o.stderr, o.code, err
}

// close releases p's probe (its context ends) and joins it, bounded by
// probeJoinGrace.
func (p *prober) close() error {
	p.cancel()
	if p.busy == nil {
		return nil
	}
	select {
	case <-p.busy:
		p.busy = nil
		return nil
	case <-time.After(probeJoinGrace):
		return fmt.Errorf("a probe outlived its within by %s after its release and was not joined", probeJoinGrace)
	}
}

// finish is a handler's deferred teardown: close p, and a probe it could
// not join fails the handler stop (no answer, the reason named) and stops
// the run (tr.RunStopError).
func (p *prober) finish(action string, res *map[string]string, err *error) {
	cerr := p.close()
	if cerr == nil {
		return
	}
	// An unjoined probe is a fault of the runner, not a step outcome: it
	// stops the run whatever the step's ignore_error (tr.RunStopError), so
	// no later action adds another unjoined probe.
	*res = nil
	stop := &tr.RunStopError{Err: cerr}
	if *err == nil {
		*err = fmt.Errorf("%s: %w", action, stop)
	} else {
		*err = fmt.Errorf("%w; %w", *err, stop)
	}
}

// gaveUp names a wait's own give-up: err when the within context ended
// while the step's own context had not.
func gaveUp(action string, step, wctx context.Context, within time.Duration, err error) error {
	if err != nil && within > 0 && wctx.Err() != nil && step.Err() == nil {
		return fmt.Errorf("%s: gave up after %s (within): %w", action, within, err)
	}
	return err
}

func ParseDurationMs(s string) (uint32, error) {
	d, err := time.ParseDuration(s)
	if err != nil {
		// Try parsing as plain number (milliseconds).
		ms, err2 := strconv.ParseUint(s, 10, 32)
		if err2 != nil {
			return 0, err
		}
		return uint32(ms), nil
	}
	return uint32(d.Milliseconds()), nil
}

func ParseInt(s string, def int) int {
	if s == "" {
		return def
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return v
}

// parseSizeBytes converts a human-readable size string (e.g. "50M", "1G", "104857600") to bytes.
func ParseSizeBytes(s string) (uint64, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty size string")
	}
	upper := strings.ToUpper(s)
	var multiplier uint64 = 1
	switch {
	case strings.HasSuffix(upper, "G"):
		multiplier = 1024 * 1024 * 1024
		s = strings.TrimSuffix(upper, "G")
	case strings.HasSuffix(upper, "M"):
		multiplier = 1024 * 1024
		s = strings.TrimSuffix(upper, "M")
	case strings.HasSuffix(upper, "K"):
		multiplier = 1024
		s = strings.TrimSuffix(upper, "K")
	default:
		s = upper
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse size %q: %w", s, err)
	}
	return v * multiplier, nil
}

func ParseIntSlice(s string) []int {
	var result []int
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if v, err := strconv.Atoi(part); err == nil {
			result = append(result, v)
		}
	}
	return result
}
