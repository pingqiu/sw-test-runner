package declared

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// lookNode answers the watcher's look: each pid in gone is gone with exit
// 0 (its own command's process), any other pid alive. It records the
// commands it ran.
type lookNode struct {
	mu   sync.Mutex
	gone map[string]bool
	cmds []string
}

func (n *lookNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	n.mu.Lock()
	n.cmds = append(n.cmds, cmd)
	n.mu.Unlock()
	var out strings.Builder
	for _, f := range strings.Fields(strings.TrimPrefix(strings.SplitN(cmd, ";", 2)[0], ": runner-io watch ")) {
		if n.gone[f] {
			fmt.Fprintf(&out, "gone %s 0 %s\n", f, f)
		} else {
			fmt.Fprintf(&out, "alive %s\n", f)
		}
	}
	return out.String(), "", 0, nil
}

func (n *lookNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

func (n *lookNode) ran() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.cmds)
}

// A child abandoned by an operation on one node is looked at on that node,
// whichever node the later check runs on; two hosts may reuse a pid, and
// each answer counts only for its own node's child.
func TestCheckLooksAtEachChildOnItsOwnNode(t *testing.T) {
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "h.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	// Host A: pid 500 still runs. Host B: pid 500 is gone (exit 0).
	a := &lookNode{gone: map[string]bool{}}
	b := &lookNode{gone: map[string]bool{"500": true}}
	Abandon(WithOp(context.Background(), OpRef{History: h, Seq: 1, Volume: "v1", Node: a}), &Detached{Abandoned: []Proc{{PID: "500", Start: "7"}}, Dir: "/x/a"})
	Abandon(WithOp(context.Background(), OpRef{History: h, Seq: 2, Volume: "v1", Node: b}), &Detached{Abandoned: []Proc{{PID: "500", Start: "7"}}, Dir: "/x/b"})
	if Watched(h) != 2 {
		t.Fatalf("watched %d", Watched(h))
	}
	// The check runs on host A's node (the current operation's).
	if err := Check(context.Background(), a, h, false); err != nil {
		t.Fatal(err)
	}
	if a.ran() != 1 || b.ran() != 1 {
		t.Fatalf("looks: host A %d, host B %d; want one each", a.ran(), b.ran())
	}
	// Only host B's child is gone; host A's is still watched.
	if Watched(h) != 1 {
		t.Fatalf("watched %d after the check, want 1 (host A's child is alive)", Watched(h))
	}
	l := listOf(h)
	l.mu.Lock()
	left := l.items[0]
	l.mu.Unlock()
	if left.ref.Node != Runner(a) || left.ref.Seq != 1 {
		t.Fatalf("the child left is seq %d, want host A's (seq 1)", left.ref.Seq)
	}
	if err := Check(context.Background(), b, h, true); err != nil {
		t.Fatal(err)
	}
}

// Without a node in the operation's ref the child is looked at on the
// node the check runs on, as before.
func TestCheckWithoutAnOpNodeLooksOnTheCallersNode(t *testing.T) {
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "h.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	n := &lookNode{gone: map[string]bool{"501": true, "502": true}}
	for i, pid := range []string{"501", "502"} {
		Abandon(WithOp(context.Background(), OpRef{History: h, Seq: uint64(i + 1), Volume: "v1"}), &Detached{Abandoned: []Proc{{PID: pid}}, Dir: "/x"})
	}
	if err := Check(context.Background(), n, h, false); err != nil {
		t.Fatal(err)
	}
	if n.ran() != 1 || Watched(h) != 0 {
		t.Fatalf("looks %d (want 1 for both), watched %d (want 0)", n.ran(), Watched(h))
	}
}
