package declared

// Bounded commands. A run that cannot end is the runner's defect, whatever
// the product does, so no command may hold the runner past its deadline:
//
//   - Call runs a short command in process and stops waiting at the
//     context's end (the command's own goroutine is left to finish).
//   - RunDetached runs a command DETACHED on the node, in its own session,
//     with its output and exit code in files the runner polls. The runner
//     never holds a pipe to it, so a child in uninterruptible sleep (dd on
//     a dead device) cannot block it. At the deadline the session is
//     killed; whatever survives the kill is abandoned, and its pid and
//     start time are returned so the history and the teardown know of it.
//
// In a cgroup run every runner call is born in a tool leaf that ends when
// the call returns, so a detached command's waiter must leave it first:
// SetOpLeaves names the maker of an operation leaf per command; the waiter
// moves itself into it before it starts the command and says so (in-leaf,
// or rc 97 with the reason), and the launch answers only after that word.
// The leaf is ended at the command's rc (its End, "rc") or at the deadline
// (End "deadline", after the session's kill), never by the launch call.
//
// Every protocol command starts with a no-op marker (": runner-io <verb>
// <dir> ..."); the launch's marker carries the command in base64, which
// SimHost reads to stand in for a host in tests.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Proc names a process by pid and start time (field 22 of /proc/PID/stat).
type Proc struct {
	PID   string `json:"pid"`
	Start string `json:"start"`
}

// ProtocolCallBound bounds each protocol command (launch, poll, kill).
var ProtocolCallBound = 20 * time.Second

// Call runs cmd through run and returns at the context's end at the latest:
// then the error says no answer came, and the command is left to finish.
func Call(ctx context.Context, run func(context.Context, string) (string, string, int, error), cmd string) (string, string, int, error) {
	if err := ctx.Err(); err != nil {
		return "", "", -1, fmt.Errorf("not run: %w", err)
	}
	type answer struct {
		out, errOut string
		code        int
		err         error
	}
	ch := make(chan answer, 1)
	go func() {
		o, e, c, err := run(ctx, cmd)
		ch <- answer{o, e, c, err}
	}()
	select {
	case a := <-ch:
		return a.out, a.errOut, a.code, a.err
	case <-ctx.Done():
		return "", "", -1, fmt.Errorf("no answer: %w", ctx.Err())
	}
}

// Detached is the outcome of one detached command that did not answer in
// time: Abandoned lists what survived the kill.
type Detached struct {
	Deadline  time.Duration
	Abandoned []Proc
	// Dir is the command's exchange directory on the node, which keeps
	// its rc (written when the command's process is reaped) and cpid.
	Dir string
}

func (d *Detached) Error() string {
	return fmt.Sprintf("timeout after %ds", int(d.Deadline/time.Second))
}

var seq atomic.Uint64

// OpLeaf is one detached command's operation leaf: Dir, the cgroup the
// waiter moves itself into, and End, which ends it once: at "rc" (the exit
// code read), "deadline" (after the session's kill) or "launch" (the
// launch failed). End never blocks the command's answer at "rc".
type OpLeaf struct {
	Dir string
	End func(at string)
}

// opLeaves is the maker of operation leaves, set in a cgroup run only.
var opLeaves atomic.Pointer[func(launch string, reconnectWindow time.Duration) (OpLeaf, error)]

// SetOpLeaves sets the maker of operation leaves (nil clears it): every
// later detached command's waiter is placed in a leaf of its own.
func SetOpLeaves(f func(launch string, reconnectWindow time.Duration) (OpLeaf, error)) {
	if f == nil {
		opLeaves.Store(nil)
		return
	}
	opLeaves.Store(&f)
}

// OpMoveRC is the exit code a waiter writes when it cannot move itself
// into its operation leaf: the command did not run.
const OpMoveRC = 97

// opInLeafPolls bounds the launch's wait for the waiter's in-leaf word
// (polls 20 ms apart: about 10 s).
const opInLeafPolls = 500

// procStartShell prints "<prefix> <pid> <start>" for pid variable p.
func procStartShell(prefix, p string) string {
	return fmt.Sprintf(`s=$(cat /proc/%[2]s/stat 2>/dev/null); s=${s##*) }; set -- $s; echo "%[1]s %[2]s ${20}"`, prefix, p)
}

// RunTime is a detached command's own run time on its node: the waiter's
// wall clock (date +%s%N) from just before it starts the command's session
// to just after it reaps the command, so it holds the session's start
// (setsid, bash) and the command, and none of the runner's launch or
// polling. Ns is valid only when Why is empty: Why says why the node did
// not report it (a waiter from before the timing, a date without %N). It is
// the node's wall clock, not the runner's monotonic one: a step of the
// node's clock while the command runs is not detected, and Ns is not
// guaranteed to lie within the runner's own wait for the command.
type RunTime struct {
	Ns  int64
	Why string
	// The runner's wait split (io_wait's parts), each measured whatever
	// Why says: the launch call's time and the polls' count and slowest
	// call (runner's monotonic clock). On the node's one wall clock, when
	// both readings are there and in order (Clock empty): StartDelay, the
	// waiter's t0 after the launch's reading; SeenDelay, the reading of the
	// poll that saw rc after the waiter's t1. Clock says why not.
	LaunchNs, SlowestPollNs int64
	Polls                   int
	StartDelayNs            int64
	SeenDelayNs             int64
	Clock                   string
}

// RunDetached runs cmd detached under dir on node (as root with asRoot) and
// waits for it until deadline, polling every poll. It answers as Run does;
// at the deadline (or the context's end) it kills the command's session and
// returns a *Detached error naming what was abandoned. A launch that fails
// returns its error: the command did not run.
func RunDetached(ctx context.Context, node Runner, asRoot bool, dir, cmd string, deadline, poll time.Duration) (string, string, int, error) {
	stdout, stderr, code, _, err := RunDetachedTimed(ctx, node, asRoot, dir, cmd, deadline, poll)
	return stdout, stderr, code, err
}

// RunDetachedTimed is RunDetached that also answers the command's own run
// time on the node (RunTime), read with its exit code.
func RunDetachedTimed(ctx context.Context, node Runner, asRoot bool, dir, cmd string, deadline, poll time.Duration) (string, string, int, RunTime, error) {
	return runDetachedTimed(ctx, node, asRoot, dir, cmd, deadline, poll, 0)
}

func runDetachedTimed(ctx context.Context, node Runner, asRoot bool, dir, cmd string, deadline, poll, reconnectWindow time.Duration) (string, string, int, RunTime, error) {
	run := node.Run
	if asRoot {
		run = node.RunRoot
	}
	short := func(c string) (string, string, int, error) {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ProtocolCallBound)
		defer cancel()
		return Call(cctx, run, c)
	}
	d := fmt.Sprintf("%s/%d-%d", strings.TrimRight(dir, "/"), time.Now().UnixNano(), seq.Add(1))
	var leaf *OpLeaf
	if mk := opLeaves.Load(); mk != nil {
		l, err := (*mk)(d, reconnectWindow)
		if err != nil {
			return "", "", -1, RunTime{Why: "the command did not run"}, fmt.Errorf("the operation's leaf: %w: nothing launched", err)
		}
		leaf = &l
	}
	end := time.Now().Add(deadline)
	q := ShellQuote
	// In a cgroup run the waiter's first act is its move into the operation
	// leaf (SWT_TEST_OP_MOVE_DELAY, a test's control, delays it): then
	// in-leaf, or rc OpMoveRC with the move's error and nothing run. The
	// launch waits for one of the two before it answers, so the waiter has
	// left the launch call's tool leaf before that leaf ends.
	move, waitMove, after := "", "", ""
	if leaf != nil {
		// SWT_TEST_OP_EXIT_DELAY, a test's control, holds the waiter a
		// moment after its rc: the leaf's end at rc must wait for it.
		after = `; [ -z "${SWT_TEST_OP_EXIT_DELAY:-}" ] || sleep "$SWT_TEST_OP_EXIT_DELAY"`
		move = fmt.Sprintf(`[ -z "${SWT_TEST_OP_MOVE_DELAY:-}" ] || sleep "$SWT_TEST_OP_MOVE_DELAY"; : >%[1]s; if ! { echo $$ >%[2]s; } 2>%[3]s; then echo %[4]d >%[5]s; mv %[5]s %[6]s; exit %[4]d; fi; : >%[7]s; `,
			q(d+"/out"), q(leaf.Dir+"/cgroup.procs"), q(d+"/err"), OpMoveRC, q(d+"/rc.tmp"), q(d+"/rc"), q(d+"/in-leaf"))
		waitMove = fmt.Sprintf(`i=0; while [ ! -e %[1]s ] && [ ! -e %[2]s ]; do i=$((i+1)); [ $i -le %[3]d ] || { echo "the waiter did not report itself in its operation leaf" >&2; exit 5; }; sleep 0.02; done; `,
			q(d+"/in-leaf"), q(d+"/rc"), opInLeafPolls)
	}
	ended := func(at string) {
		if leaf != nil {
			leaf.End(at)
		}
	}
	// The waiter (this session) starts the command in a session of its own
	// and waits for it: a kill at the deadline ends the command's session
	// only, so the waiter lives on and writes the exit status of the
	// command's process (cpid) to rc when it is reaped, however late. The
	// abandoned-child watcher reads it. Before rc it writes ns: its clock
	// just before the start and just after the reaping (RunTime), raw, so
	// no arithmetic can fail in the waiter.
	inner := fmt.Sprintf("%st0=$(date +%%s%%N); (exec setsid bash -c %s >%s 2>%s </dev/null) & c=$!; echo $c >%s; wait $c; r=$?; t1=$(date +%%s%%N); echo \"$t0 $t1\" >%s; echo $r >%s; mv %s %s%s",
		move, q(cmd), q(d+"/out"), q(d+"/err"), q(d+"/cpid"), q(d+"/ns"), q(d+"/rc.tmp"), q(d+"/rc.tmp"), q(d+"/rc"), after)
	launch := fmt.Sprintf(": runner-io launch %s %s; mkdir -p %s || exit 1; w=$(date +%%s%%N); setsid bash -c %s >/dev/null 2>&1 </dev/null & p=$!; %s%s; echo \"wall $w\"",
		q(d), base64.StdEncoding.EncodeToString([]byte(cmd)), q(d), q(inner), waitMove, procStartShell("launched", "$p"))
	none := RunTime{Why: "the command did not complete"}
	tl := time.Now()
	out, errOut, code, err := short(launch)
	none.LaunchNs = time.Since(tl).Nanoseconds()
	if err != nil {
		// The command did not run: the launch's own answer.
		ended("launch")
		return out, errOut, code, none, err
	}
	f := strings.Fields(strings.TrimSpace(out))
	if code != 0 || len(f) < 2 || f[0] != "launched" {
		ended("launch")
		return "", "", -1, none, fmt.Errorf("launch exit %d: %s", code, FirstLine(out+" "+errOut))
	}
	pid := f[1]
	if _, err := strconv.Atoi(pid); err != nil {
		ended("launch")
		return "", "", -1, none, fmt.Errorf("launch answered pid %q", pid)
	}
	fetch := fmt.Sprintf(": runner-io poll %s; if [ -e %s ]; then echo done; cat %s; base64 -w0 %s; echo; base64 -w0 %s; echo; cat %s 2>/dev/null || echo -; date +%%s%%N; rm -f %s %s %s %s %s %s; rmdir %s 2>/dev/null; exit 0; else echo running; fi",
		q(d), q(d+"/rc"), q(d+"/rc"), q(d+"/out"), q(d+"/err"), q(d+"/ns"), q(d+"/rc"), q(d+"/out"), q(d+"/err"), q(d+"/cpid"), q(d+"/ns"), q(d+"/in-leaf"), q(d))
	launchWall := wallOf(f)
	polled := func() (string, int, error) {
		tp := time.Now()
		o, _, c, err := short(fetch)
		none.Polls++
		none.SlowestPollNs = max(none.SlowestPollNs, time.Since(tp).Nanoseconds())
		return o, c, err
	}
	for {
		if o, c, err := polled(); err == nil && c == 0 {
			if done, so, se, rc, ok := parseFetch(o); ok && done {
				ended("rc")
				return so, se, rc, timedRun(o, none, launchWall), nil
			}
		}
		if time.Now().After(end) || ctx.Err() != nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(min(poll, time.Until(end)+time.Millisecond)):
		}
	}
	// The deadline: kill the session unless it finished meanwhile; what
	// survives the kill is abandoned.
	// The kill ends the command's own session (cpid; the waiter's, when
	// the waiter has not started it yet) and lists what survives it.
	kill := fmt.Sprintf(": runner-io kill %s %s; if [ -e %s ]; then echo done; exit 0; fi; c=$(cat %s 2>/dev/null); [ -n \"$c\" ] || c=%s; env kill -KILL -- -$c 2>/dev/null; sleep 1; for q in $(pgrep -s $c 2>/dev/null); do %s; done; echo killed",
		q(d), pid, q(d+"/rc"), q(d+"/cpid"), pid, procStartShell("left", "$q"))
	o, _, _, kerr := short(kill)
	if kerr == nil && strings.TrimSpace(o) == "done" {
		if fo, c, err := polled(); err == nil && c == 0 {
			if done, so, se, rc, ok := parseFetch(fo); ok && done {
				ended("rc")
				return so, se, rc, timedRun(fo, none, launchWall), nil
			}
		}
	}
	// The session's kill, then the leaf's: whatever the kill left in the
	// operation leaf ends with it (End "deadline", which counts it).
	defer ended("deadline")
	t := &Detached{Deadline: deadline, Dir: d}
	killed := false
	for _, l := range strings.Split(o, "\n") {
		lf := strings.Fields(l)
		switch {
		case len(lf) >= 2 && lf[0] == "left":
			p := Proc{PID: lf[1]}
			if len(lf) > 2 {
				p.Start = lf[2]
			}
			t.Abandoned = append(t.Abandoned, p)
		case len(lf) == 1 && lf[0] == "killed":
			killed = true
		}
	}
	if kerr != nil || !killed {
		// The kill's answer is unknown: the whole session may survive.
		t.Abandoned = append(t.Abandoned, Proc{PID: pid, Start: f2(f)})
	}
	return "", "", -1, none, t
}

// wallOf reads the launch's "wall <ns>" (the node's clock just before the
// waiter's start), or 0.
func wallOf(f []string) int64 {
	for i := 0; i+1 < len(f); i++ {
		if f[i] == "wall" {
			if n, err := strconv.ParseInt(f[i+1], 10, 64); err == nil && n > 0 {
				return n
			}
		}
	}
	return 0
}

// timedRun is the done poll's RunTime with the wait's parts so far (w) and
// the two node-clock delays: the waiter's t0 after the launch's reading,
// and the poll's reading (its sixth line) after the waiter's t1.
func timedRun(o string, w RunTime, launchWall int64) RunTime {
	rt := parseRunTime(o)
	rt.LaunchNs, rt.Polls, rt.SlowestPollNs = w.LaunchNs, w.Polls, w.SlowestPollNs
	lines := strings.Split(o, "\n")
	var t0, t1, seen int64
	if len(lines) > 5 {
		if f := strings.Fields(lines[4]); len(f) == 2 {
			t0, _ = strconv.ParseInt(f[0], 10, 64)
			t1, _ = strconv.ParseInt(f[1], 10, 64)
		}
		seen, _ = strconv.ParseInt(strings.TrimSpace(lines[5]), 10, 64)
	}
	switch {
	case launchWall <= 0 || t0 <= 0 || t1 <= 0 || seen <= 0:
		rt.Clock = "the node did not report its clock at the launch, the waiter's start and end, and the poll"
	case t0 < launchWall || seen < t1 || t1 < t0:
		rt.Clock = fmt.Sprintf("the node's readings are not in order (launch %d, waiter %d %d, poll %d)", launchWall, t0, t1, seen)
	default:
		rt.StartDelayNs, rt.SeenDelayNs = t0-launchWall, seen-t1
	}
	return rt
}

func f2(f []string) string {
	if len(f) > 2 {
		return f[2]
	}
	return ""
}

// parseFetch reads a poll's answer: "running", or "done", the exit code and
// the two base64 bodies.
func parseFetch(o string) (done bool, stdout, stderr string, code int, ok bool) {
	lines := strings.Split(o, "\n")
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "running" {
		return false, "", "", 0, true
	}
	if len(lines) < 4 || strings.TrimSpace(lines[0]) != "done" {
		return false, "", "", 0, false
	}
	rc, err := strconv.Atoi(strings.TrimSpace(lines[1]))
	if err != nil {
		return false, "", "", 0, false
	}
	so, err1 := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[2]))
	se, err2 := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[3]))
	if err1 != nil || err2 != nil {
		return false, "", "", 0, false
	}
	return true, string(so), string(se), rc, true
}

// parseRunTime reads a done poll's fifth line, the waiter's "t0 t1" (ns,
// its wall clock around the command): their difference, or why there is
// none (no line: a waiter from before the timing; not two counts in order).
func parseRunTime(o string) RunTime {
	lines := strings.Split(o, "\n")
	if len(lines) < 5 || strings.TrimSpace(lines[4]) == "" {
		return RunTime{Why: "the node did not report the command's run time"}
	}
	f := strings.Fields(lines[4])
	if len(f) == 2 {
		t0, e0 := strconv.ParseInt(f[0], 10, 64)
		t1, e1 := strconv.ParseInt(f[1], 10, 64)
		if e0 == nil && e1 == nil && t0 > 0 && t1 >= t0 {
			return RunTime{Ns: t1 - t0}
		}
	}
	return RunTime{Why: fmt.Sprintf("the node's run time %q is not two clock readings in order", strings.TrimSpace(lines[4]))}
}

// AsDetached reports whether err is a detached command's timeout.
func AsDetached(err error) (*Detached, bool) {
	var d *Detached
	ok := errors.As(err, &d)
	return d, ok
}
