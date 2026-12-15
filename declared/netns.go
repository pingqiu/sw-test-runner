package declared

import (
	"context"
	"fmt"
	"regexp"
)

// A step may run inside a network namespace: its "netns" template, when it
// expands to a name, runs each of the step's commands as
//
//	ip netns exec <name> sh -c '<command>'
//
// on the step's node (a holder that lives in a namespace, and the guest and
// the runner's reads of it, which must not cross the namespace's link). An
// empty expansion runs the command as it is. The process table and /proc are
// the machine's, so a pid read inside is the pid outside.

// netnsRe is a namespace name as `ip netns` takes it.
var netnsRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// NetnsRunner runs every command of Inner inside namespace NS.
type NetnsRunner struct {
	Inner Runner
	NS    string
}

// NetnsCommand is cmd run inside namespace ns.
func NetnsCommand(ns, cmd string) string {
	return "ip netns exec " + ShellQuote(ns) + " sh -c " + ShellQuote(cmd)
}

func (r NetnsRunner) Run(ctx context.Context, cmd string) (string, string, int, error) {
	return r.Inner.Run(ctx, NetnsCommand(r.NS, cmd))
}

func (r NetnsRunner) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return r.Inner.RunRoot(ctx, NetnsCommand(r.NS, cmd))
}

// InNetns is node inside namespace ns, or node itself when ns is empty; a
// name `ip netns` would not take is an error.
func InNetns(node Runner, ns string) (Runner, error) {
	if ns == "" {
		return node, nil
	}
	if !netnsRe.MatchString(ns) {
		return nil, fmt.Errorf("network namespace %q", ns)
	}
	return NetnsRunner{Inner: node, NS: ns}, nil
}

// nodeIn is the scope's node inside the namespace the template names.
func (s *scope) nodeIn(tmpl string) (Runner, error) {
	if tmpl == "" {
		return s.node, nil
	}
	ns, err := s.expand(tmpl)
	if err != nil {
		return nil, err
	}
	return InNetns(s.node, ns)
}
