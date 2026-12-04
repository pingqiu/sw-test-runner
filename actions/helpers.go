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

// withinContext is withinParam with no default, as a context: within when
// it is set, the step's ctx otherwise.
func withinContext(ctx context.Context, action string, act tr.Action) (context.Context, context.CancelFunc, time.Duration, error) {
	d, err := withinParam(action, act, 0)
	if err != nil || d == 0 {
		return ctx, func() {}, 0, err
	}
	wctx, cancel := context.WithTimeout(ctx, d)
	return wctx, cancel, d, nil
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

// probeWithin runs one blocking probe under a wait handler's within
// context w. Its answer counts only when it came while w was live; a probe
// still running when w ends is abandoned (whatever it does with its
// context) and errWithinEnded is the answer.
func probeWithin[T any](w context.Context, f func(context.Context) (T, error)) (T, error) {
	type answer struct {
		v   T
		err error
	}
	ch := make(chan answer, 1)
	go func() {
		v, err := f(w)
		ch <- answer{v, err}
	}()
	var zero T
	select {
	case a := <-ch:
		if w.Err() != nil {
			return zero, errWithinEnded
		}
		return a.v, a.err
	case <-w.Done():
		return zero, errWithinEnded
	}
}

// runWithin is probeWithin for a command on a node: exit -1 and
// errWithinEnded when within ended first.
func runWithin(w context.Context, n probeRunner, cmd string) (string, string, int, error) {
	type out struct {
		stdout, stderr string
		code           int
	}
	o, err := probeWithin(w, func(c context.Context) (out, error) {
		so, se, code, err := n.Run(c, cmd)
		return out{so, se, code}, err
	})
	if errors.Is(err, errWithinEnded) {
		return "", "", -1, err
	}
	return o.stdout, o.stderr, o.code, err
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
