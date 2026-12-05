package v3block

import (
	"context"
	"fmt"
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

// The session's members are its own by session id, whatever their group:
// timeout(1) (without --foreground) moves itself and its command into a
// group of its own inside the session, and the pack's control found that
// command alive after a group-scoped end. Red control: a selection by the
// leader's group would miss the members of group 4300.
func TestSessionMembersAreTheSessionsInAnyGroup(t *testing.T) {
	ps := " 4242 4242 4242\n 4300 4300 4242\n 4301 4300 4242\n 5000 4242 5000\n 999 999 1\n 7 1 4242\n garbage\n"
	members, groups := sessionMembers(ps, 4242)
	if fmt.Sprint(members) != "[4242 4300 4301 7]" || fmt.Sprint(groups) != "[4242 4300]" {
		t.Fatalf("members %v groups %v", members, groups)
	}
	// The wrapper's own cleanup lists by session, not by session and group.
	c := sessionCleanupShell("$p", 10)
	if !strings.Contains(c, "pgrep -s $p)") || strings.Contains(c, " -g ") || !strings.Contains(c, "kill -TERM -- -$g") {
		t.Fatalf("the cleanup: %q", c)
	}
	if !strings.Contains(sessionGroupCmd("/w/b", "true"), "pgrep -s $p)") || strings.Contains(sessionGroupCmd("/w/b", "true"), "pgrep -s $p -g $p") {
		t.Fatal("the wrapper does not end the session's members by session")
	}
}

// cancelNode answers the guest's command only when its context ends (as a
// runner whose command was killed), and records every command. The
// process table holds the leader (4242), timeout(1) and its command in a
// group of their own (4300) in the same session, and a process of another
// session (999); the TERM ends the session's.
type cancelNode struct {
	mu     sync.Mutex
	cmds   []string
	termed bool
}

const cancelPS = " 4242 4242 4242\n 4300 4300 4242\n 4301 4300 4242\n 999 999 1\n"

func (n *cancelNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	n.mu.Lock()
	n.cmds = append(n.cmds, cmd)
	n.mu.Unlock()
	switch {
	case strings.Contains(cmd, "setsid sh -c "):
		<-ctx.Done()
		return "", "", -1, ctx.Err()
	case strings.Contains(cmd, ".cancel"):
		return "4242\n" + cancelPS, "", 0, nil // the receipt's id, then the process table
	case strings.HasPrefix(cmd, "kill -TERM"):
		n.mu.Lock()
		n.termed = true
		n.mu.Unlock()
	case cmd == "ps -e -o pid=,pgid=,sid=":
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.termed {
			return " 999 999 1\n", "", 0, nil
		}
		return cancelPS, "", 0, nil
	}
	return "", "", 0, nil
}
func (n *cancelNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

// A step cancelled while its guest runs ends the guest's session by its
// receipt (the .cancel marker first, then the .pgid read) right after the
// runner answers, on a context of its own: every group of the session
// (timeout(1)'s too) signalled by id, never another session's, the end
// joined and recorded.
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
	if len(node.cmds) < 4 || !strings.Contains(node.cmds[1], "/w/log/groups/0001-build.cancel") || !strings.Contains(node.cmds[1], "/w/log/groups/0001-build.pgid") {
		t.Fatalf("commands after the cancel: %q", node.cmds)
	}
	if node.cmds[2] != "kill -TERM -- -4242 -4300 2>/dev/null; true" {
		t.Fatalf("the TERM: %q", node.cmds[2])
	}
	if last := node.cmds[len(node.cmds)-1]; !strings.HasPrefix(last, "echo ended >>") {
		t.Fatalf("the end is not recorded: %q", node.cmds)
	}
	recs := records(t, filepath.Join(d, "history.jsonl"))
	var step map[string]any
	for _, r := range recs {
		if r.Verb == "session_step" {
			step = r.Result
		}
	}
	g, _ := step["group"].(map[string]any)
	if step["outcome"] != tr.OutcomeUnknown || g == nil || g["pgid"] != float64(4242) || g["state"] != "signaled" ||
		g["signaled"] != float64(3) || g["left_after_kill"] != float64(0) {
		t.Fatalf("session_step %v", step)
	}
}
