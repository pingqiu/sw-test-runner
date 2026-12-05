package v3block

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// The guest's session leader must not hold the runner's output pipes: the
// runner (exec with a context) kills only the shell it started when the
// step is cancelled, then waits for EOF on that shell's stdout and stderr.
// The leader's input, output and error are its own (/dev/null in, the
// run's .out file out).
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

// The leader is the ownership anchor: it records its pid AND start time
// before the command starts, runs the command as its child, writes the
// command's status, and holds until the step disarms it; the wrapper
// answers the command's status without waiting for the leader. Nothing in
// the wrapper lists or signals processes (the shell-side pgrep and pgid
// lookup are gone: the settlement does it, by the live anchor).
func TestSessionLeaderIsTheAnchorAndHolds(t *testing.T) {
	cmd := sessionGroupCmd("/w/log/groups/0001-build", "true")
	for _, want := range []string{`echo "$$ $s" >`, ".disarm", ".rc", "while [ ! -e"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("the wrapper has no %q: %s", want, cmd)
		}
	}
	for _, never := range []string{"pgrep", "kill -TERM", "kill -KILL", "ps -o pgid"} {
		if strings.Contains(cmd, never) {
			t.Errorf("the wrapper signals or looks up processes (%q): %s", never, cmd)
		}
	}
}

// The members are the session's by session id, outside the anchor's own
// group, whatever their group: timeout(1) (without --foreground) moves
// itself and its command into a group of its own inside the session.
func TestSessionMembersAreTheSessionsInAnyGroup(t *testing.T) {
	ps := " 4242 4242 4242\n 4243 4242 4242\n 4300 4300 4242\n 4301 4300 4242\n 5000 4242 5000\n 999 999 1\n 7 1 4242\n garbage\n"
	members, groups := sessionMembers(ps, 4242)
	if fmt.Sprint(members) != "[4300 4301 7]" || fmt.Sprint(groups) != "[4300]" {
		t.Fatalf("members %v groups %v", members, groups)
	}
}

// settleNode is a fake host for the settlement: a process table, the
// anchor's live start, and the guest's own command answering on cancel or
// with an exit status. Signals remove the members of the groups signalled
// (an immortal pid survives); the anchor's own KILL ends it.
type settleNode struct {
	mu        sync.Mutex
	cmds      []string
	receipt   string         // the receipt's first line ("" none)
	anchor    int            // the leader's pid
	start     string         // the anchor's start as read live ("gone" once ended)
	procs     map[int][2]int // pid -> pgid, sid
	immortal  map[int]bool   // pids no signal ends
	psFails   bool           // the process table cannot be read
	replaceAt string         // "signal": the anchor is replaced right before the first signal command
	block     bool           // the guest command answers only when its context ends
	exit      int            // the guest command's status otherwise
	sigs      []string       // the signal commands' effects, in order
	onSignal  func(n *settleNode)
}

var killRe = regexp.MustCompile(`kill -(TERM|KILL) -- -(\d+)`)

func (n *settleNode) Run(ctx context.Context, cmd string) (string, string, int, error) {
	n.mu.Lock()
	n.cmds = append(n.cmds, cmd)
	n.mu.Unlock()
	switch {
	case strings.Contains(cmd, "setsid sh -c "):
		if n.block {
			<-ctx.Done()
			return "", "", -1, ctx.Err()
		}
		return "", "", n.exit, nil
	case strings.Contains(cmd, "echo receipt"):
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.receipt == "" {
			return "receipt none\n", "", 0, nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "receipt %s\nlive %s\n", n.receipt, n.start)
		if n.psFails {
			b.WriteString("table unreadable\n")
		} else {
			pids := make([]int, 0, len(n.procs))
			for p := range n.procs {
				pids = append(pids, p)
			}
			sort.Ints(pids)
			for _, p := range pids {
				fmt.Fprintf(&b, " %d %d %d\n", p, n.procs[p][0], n.procs[p][1])
			}
		}
		fmt.Fprintf(&b, "live2 %s\n", n.start)
		return b.String(), "", 0, nil
	case strings.Contains(cmd, "echo signalled"):
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.replaceAt == "signal" {
			n.start, n.replaceAt = "77777", ""
		}
		if n.start != strings.Fields(n.receipt)[1] { // the command's own check of the anchor, on the host
			return "anchor lost\n", "", 0, nil
		}
		for _, m := range killRe.FindAllStringSubmatch(cmd, -1) {
			g, _ := strconv.Atoi(m[2])
			n.sigs = append(n.sigs, m[1]+" -"+m[2])
			for p, pg := range n.procs {
				if pg[0] == g && !n.immortal[p] {
					delete(n.procs, p)
				}
			}
			if g == n.anchor && !n.immortal[n.anchor] {
				n.start = "gone"
			}
		}
		return "signalled\n", "", 0, nil
	case strings.HasPrefix(cmd, "echo ended >>"):
		return "", "", 0, nil
	}
	return "", "unexpected command", 2, nil
}
func (n *settleNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}

// guestOn runs one guest command of a session on node, cancelled after
// cancelAfter (0: never), and answers its outcome, its error and the
// session_step record.
func guestOn(t *testing.T, node runner, cancelAfter time.Duration) (string, error, map[string]any) {
	t.Helper()
	d := t.TempDir()
	h, err := tr.OpenHistory(filepath.Join(d, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	s := &sessionRun{c: sessionConfig{volume: "sv", mount: "/mnt", workspace: "repo", logDir: "/w/log", client: "c1"},
		actx: &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}, node: node}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if cancelAfter > 0 {
		time.AfterFunc(cancelAfter, cancel)
	}
	done := make(chan struct{})
	var o string
	var gerr error
	go func() {
		defer close(done)
		o, gerr = s.guest(ctx, "round", "build", 1, []string{"sleep", "300"}, 60*time.Second, nil)
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("guest did not return within 60 s")
	}
	h.Close()
	var step map[string]any
	for _, r := range records(t, filepath.Join(d, "history.jsonl")) {
		if r.Verb == "session_step" {
			step = r.Result
		}
	}
	return o, gerr, step
}

func newSettleNode() *settleNode {
	return &settleNode{receipt: "4242 1000", anchor: 4242, start: "1000",
		procs: map[int][2]int{4242: {4242, 4242}, 999: {999, 1}}, immortal: map[int]bool{}}
}

func (n *settleNode) signalCmds() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []string
	for _, c := range n.cmds {
		if strings.Contains(c, "echo signalled") {
			out = append(out, c)
		}
	}
	return out
}

func isRunStop(err error) bool {
	var stop *tr.RunStopError
	return errors.As(err, &stop)
}

// A command that ended and left nothing: the anchor alone is ended (its
// group, disarmed, KILL), last, and the session is settled; the command's
// outcome stands.
func TestSessionSettleAfterAnOrdinaryExit(t *testing.T) {
	n := newSettleNode()
	o, err, step := guestOn(t, n, 0)
	if err != nil || o != tr.OutcomeOK {
		t.Fatalf("outcome %s, error %v, step %v", o, err, step)
	}
	if fmt.Sprint(n.sigs) != "[KILL -4242]" {
		t.Fatalf("signals %v: only the anchor's group, last", n.sigs)
	}
	if last := n.cmds[len(n.cmds)-1]; !strings.HasPrefix(last, "echo ended >>") {
		t.Fatalf("the end is not recorded: %q", last)
	}
}

// A cancelled step: the members outside the anchor's group (timeout(1)'s
// group 4300) TERM by their group id, never the other session's (999),
// then the anchor last; settled, recorded with its counts.
func TestSessionGuestCancelEndsTheGroupByItsReceipt(t *testing.T) {
	n := newSettleNode()
	n.block = true
	n.procs[4300], n.procs[4301] = [2]int{4300, 4242}, [2]int{4300, 4242}
	start := time.Now()
	o, err, step := guestOn(t, n, 200*time.Millisecond)
	if err != nil || o != tr.OutcomeUnknown || time.Since(start) > 10*time.Second {
		t.Fatalf("outcome %s, error %v after %v", o, err, time.Since(start))
	}
	if fmt.Sprint(n.sigs) != "[TERM -4300 KILL -4242]" {
		t.Fatalf("signals %v", n.sigs)
	}
	g, _ := step["group"].(map[string]any)
	if g["state"] != "settled" || g["signaled"] != float64(2) || g["left_after_kill"] != float64(0) || g["pgid"] != float64(4242) {
		t.Fatalf("group %v", g)
	}
	if !strings.Contains(n.cmds[1], "/w/log/groups/0001-build.cancel") {
		t.Fatalf("the census does not set the cancel marker first: %q", n.cmds[1])
	}
}

// Red controls: a receipt whose anchor is not live by its start time (a
// stale receipt, the id reused by another process), and an anchor
// replaced between the census and the signal: nothing signalled, the
// residue unknown, and the run stops.
func TestSessionSettleNeverSignalsWithoutTheLiveAnchor(t *testing.T) {
	n := newSettleNode()
	n.start = "2000" // the id is another process's now
	n.procs[4300] = [2]int{4300, 4242}
	o, err, step := guestOn(t, n, 0)
	if !isRunStop(err) || len(n.signalCmds()) != 0 || o == tr.OutcomeOK {
		t.Fatalf("stale receipt: outcome %s, error %v, signal commands %d", o, err, len(n.signalCmds()))
	}
	if g, _ := step["group"].(map[string]any); g["state"] != "anchor_lost" {
		t.Fatalf("stale receipt: group %v", step["group"])
	}
	n = newSettleNode()
	n.procs[4300] = [2]int{4300, 4242}
	n.replaceAt = "signal"
	o, err, step = guestOn(t, n, 0)
	if !isRunStop(err) || len(n.sigs) != 0 || len(n.signalCmds()) != 1 || o == tr.OutcomeOK {
		t.Fatalf("replaced before the signal: outcome %s, error %v, signals %v, signal commands %d", o, err, n.sigs, len(n.signalCmds()))
	}
	if g, _ := step["group"].(map[string]any); g["state"] != "anchor_lost" {
		t.Fatalf("replaced: group %v", step["group"])
	}
}

// Red controls of the verdict: a process table that cannot be read, a
// member left after KILL, and a command that exited 0 with such a member:
// each stops the run (a tr.RunStopError, whatever the step's ignore_error),
// never an ok outcome.
func TestSessionSettleFailureStopsTheRun(t *testing.T) {
	n := newSettleNode()
	n.psFails = true
	if o, err, _ := guestOn(t, n, 0); !isRunStop(err) || o == tr.OutcomeOK || len(n.sigs) != 0 {
		t.Fatalf("table unreadable: outcome %s, error %v, signals %v", o, err, n.sigs)
	}
	n = newSettleNode()
	n.procs[4300] = [2]int{4300, 4242}
	n.immortal[4300] = true
	o, err, step := guestOn(t, n, 0)
	if !isRunStop(err) || o == tr.OutcomeOK || fmt.Sprint(n.sigs) != "[TERM -4300 KILL -4300]" {
		t.Fatalf("exit 0 with a survivor: outcome %s, error %v, signals %v", o, err, n.sigs)
	}
	if g, _ := step["group"].(map[string]any); g["state"] != "residue" || g["left_after_kill"] != float64(1) || step["outcome"] != tr.OutcomeUnknown {
		t.Fatalf("exit 0 with a survivor: step %v", step)
	}
	// The run stop is kept over an earlier, ordinary failure.
	s := &sessionRun{}
	s.fail(errors.New("an ordinary failure"))
	s.fail(err)
	if !isRunStop(s.failed()) {
		t.Fatalf("the run stop was hidden: %v", s.failed())
	}
}
