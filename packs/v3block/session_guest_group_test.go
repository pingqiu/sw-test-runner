package v3block

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// The guest's group must not hold the runner's output pipes: the runner
// (exec with a context) kills only the shell it started when the step is
// cancelled, then waits for EOF on the command's stdout and stderr. A
// group leader that inherited them keeps them open until the guest ends by
// itself (its own bound), so the cancelled step could not return, nor end
// the group, before then: the pack's control returned after 60 s. The
// leader's input, output and error are its own (/dev/null in, the run's
// .out file out), so the runner's wait ends when the shell dies.
func TestSessionGroupLeaderHoldsNoRunnerPipe(t *testing.T) {
	cmd := sessionGroupCmd("/w/log/groups/0001-build", "cd /mnt && timeout -k 10s 60s true > /w/log/0001-build.log 2>&1")
	i := strings.Index(cmd, "setsid sh -c ")
	j := strings.Index(cmd, " & p=$!")
	if i < 0 || j < i {
		t.Fatalf("no background setsid leader in %q", cmd)
	}
	launch := cmd[i:j]
	if want := " </dev/null >" + shellQuote("/w/log/groups/0001-build.out") + " 2>&1"; !strings.HasSuffix(launch, want) {
		t.Fatalf("the leader's redirections: %q, want the suffix %q", launch[strings.LastIndex(launch, "' ")+1:], want)
	}
}

// cancelNode answers the guest's command only when its context ends (as a
// runner whose command was killed), and records every command.
type cancelNode struct {
	mu   sync.Mutex
	cmds []string
}

func (n *cancelNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	n.mu.Lock()
	n.cmds = append(n.cmds, cmd)
	n.mu.Unlock()
	if strings.Contains(cmd, "setsid sh -c ") {
		<-ctx.Done()
		return "", "", -1, ctx.Err()
	}
	if strings.Contains(cmd, ".cancel") {
		return "4242 1 0\n", "", 0, nil // the group end's answer: pgid, members found, left after KILL
	}
	return "", "", 0, nil
}
func (n *cancelNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

// A step cancelled while its guest runs ends the guest's group by its
// receipt (the .cancel marker first, then the .pgid read) right after the
// runner answers, on a context of its own, and records it: the cancel
// path, not only the step's own bound.
func TestSessionGuestCancelEndsTheGroupByItsReceipt(t *testing.T) {
	d := t.TempDir()
	h, err := tr.OpenHistory(filepath.Join(d, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	node := &cancelNode{}
	s := &sessionRun{c: sessionConfig{volume: "sv", mount: "/mnt", workspace: "repo", logDir: "/w/log", client: "c1"},
		actx: &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}, node: node}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	if _, err := s.guest(ctx, "round", "build", 1, []string{"sleep", "300"}, 60*time.Second, nil); err != nil {
		t.Fatal(err)
	}
	if el := time.Since(start); el > 10*time.Second {
		t.Fatalf("the cancelled step returned after %v", el)
	}
	node.mu.Lock()
	defer node.mu.Unlock()
	if len(node.cmds) != 2 || !strings.Contains(node.cmds[1], "/w/log/groups/0001-build.cancel") || !strings.Contains(node.cmds[1], "/w/log/groups/0001-build.pgid") {
		t.Fatalf("commands after the cancel: %q", node.cmds)
	}
	recs := records(t, filepath.Join(d, "history.jsonl"))
	var step map[string]any
	for _, r := range recs {
		if r.Verb == "session_step" {
			step = r.Result
		}
	}
	g, _ := step["group"].(map[string]any)
	if step["outcome"] != tr.OutcomeUnknown || g == nil || g["pgid"] != float64(4242) || g["state"] != "signaled" {
		t.Fatalf("session_step %v", step)
	}
}
