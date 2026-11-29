package v3block

// v3_op_kill_starting (T5 K1, K3): a process the runner stopped is started
// again with its recorded command line and SIGKILLed while it starts,
// before it can answer. It lands by construction, not by a race: the
// process is launched (through the ownership script's spawn, its pid owned)
// as a shell that stops itself (SIGSTOP) before it execs the recorded
// command line, so the kill falls inside the start: the unit has started the
// process and it has not run the binary, so it cannot have bound its port
// or answered a call. Before the kill both are observed, never timed: the
// pid is stopped (state T) with the start time the spawn owns, and the port
// it serves on (the blockmaster's listen port, a holder's NVMe/TCP port) is
// not held. A start that fails either check is a miss: it is killed too and
// started again, up to attempts times. Recorded as the kill it is (verb
// kill, Env.Kill, args signal KILL, during start): ok when one attempt hit,
// with the pid, its start time, the port, the attempt and
// stopped_before_exec; unknown with not_exercised when every attempt missed
// (the cell not exercised: C0 reads it as coverage, not as an unresolved
// outcome), refused when nothing was started. Afterwards the process is the runner's killed one, so
// v3_op_swap / v3_op_restart_holder start it again (the page's "If a step
// is interrupted": start it again).
//
// Params: process (blockmaster or blockvolume:<i>), attempts (5).

import (
	"context"
	"fmt"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

// killStartPort is the port p serves on: the blockmaster's listen port, a
// holder's NVMe/TCP port (it listens there once it serves the guest).
func killStartPort(p *faultProc, e opEnv) string {
	if p.vol == nil {
		return portOf(e.master)
	}
	if p.vol.Cur < 0 || p.vol.Cur >= len(p.vol.Hosts) {
		return ""
	}
	return portOf(p.vol.Hosts[p.vol.Cur].NVMe)
}

// portHeld reads whether anything listens on port: (held, why); why is
// set when the listeners could not be read.
func portHeld(ctx context.Context, node runner, port string) (bool, string) {
	out, stderr, code, err := node.Run(ctx, fmt.Sprintf("ss -Hltn %s", shellQuote("sport = :"+port)))
	if err != nil || code != 0 {
		return false, fmt.Sprintf("the listeners of port %s are unreadable (exit %d): %s", port, code, firstLine(stderr))
	}
	return strings.TrimSpace(out) != "", ""
}

// killStartStop is the launched shell: it stops itself, and only a SIGCONT
// (never sent) would let it exec the command line ($0 is the launch name).
const killStartStop = `kill -STOP $$; exec "$@"`

// killStartStopBound bounds the wait to see the launched shell stopped (a
// test shortens it).
var killStartStopBound = 10 * time.Second

// waitStopped waits until the process (pid, start) is stopped (state T),
// observed from its /proc stat, within bound: the state it last read, and
// why when the stat was unreadable or the pid another process.
func waitStopped(ctx context.Context, node runner, pid, start string, bound time.Duration) (string, string) {
	cmd := fmt.Sprintf(`state_at_start=$(cat /proc/%s/stat 2>/dev/null) || { echo absent; exit 0; }; s=${state_at_start##*) }; set -- $s; echo "$1 ${20}"`, pid)
	state, why := "", ""
	for end := time.Now().Add(bound); ; {
		out, stderr, code, err := node.Run(ctx, cmd)
		f := strings.Fields(strings.TrimSpace(out))
		switch {
		case err != nil || code != 0:
			state, why = "", fmt.Sprintf("stat unreadable (exit %d): %s", code, firstLine(stderr))
		case len(f) == 1 && f[0] == "absent":
			return "", "the pid is gone"
		case len(f) != 2:
			state, why = "", fmt.Sprintf("stat unparsed: %q", out)
		case f[1] != start:
			return "", "the pid is another process now"
		default:
			state, why = f[0], ""
			if state == "T" {
				return state, ""
			}
		}
		if time.Now().After(end) || !pause(ctx, 50*time.Millisecond) {
			return state, why
		}
	}
}

func v3OpKillStarting(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_kill_starting")
	if err != nil {
		return nil, err
	}
	process := optionalParam(act, "process")
	attempts := actions.ParseInt(optionalParam(act, "attempts"), 5)
	p, why := resolveProc(ctx, actx, node, e, process)
	args := p.args(process)
	args["signal"], args["during"] = "KILL", "start"
	return recordBounded(ctx, actx, e, "kill", "", args, func(ctx context.Context) (string, map[string]any) {
		port := ""
		switch {
		case why != "":
			return tr.OutcomeRefused, map[string]any{"detail": why}
		case p.PID == "" || p.KilledPID != p.PID:
			return tr.OutcomeRefused, map[string]any{"detail": process + " was not stopped by the runner: nothing started"}
		case len(p.Argv) == 0:
			return tr.OutcomeRefused, map[string]any{"detail": "the stopped process's command line is unknown: nothing started"}
		case e.ownScript == "" || e.work == "" || e.owner == "":
			return tr.OutcomeRefused, map[string]any{"detail": "no ownership script, work directory or owner configured: nothing started"}
		case attempts < 1:
			return tr.OutcomeRefused, map[string]any{"detail": "attempts must be at least 1: nothing started"}
		}
		if port = killStartPort(p, e); port == "" {
			return tr.OutcomeRefused, map[string]any{"detail": "no port known for " + process + ": nothing started"}
		}
		base := "blockmaster"
		if p.vol != nil {
			base = "blockvolume-" + p.vol.Name
		}
		res := map[string]any{"port": port}
		var misses []string
		for n := 1; n <= attempts; n++ {
			if held, why := portHeld(ctx, node, port); why != "" || held {
				res["detail"] = fmt.Sprintf("port %s is held before the start (%s): nothing started", port, why)
				if n == 1 {
					return tr.OutcomeRefused, res
				}
				res["misses"] = misses
				return tr.OutcomeUnknown, res
			}
			name := fmt.Sprintf("%s-killstart%d", base, n)
			// No port after --: the spawn returns as soon as the process runs.
			// The process stops itself before it execs the command line.
			stdout, stderr, code, err := node.Run(ctx, fmt.Sprintf("bash %s spawn %s %s %s -- sh -c %s %s %s", shellQuote(e.ownScript), shellQuote(e.work), shellQuote(e.owner),
				name, shellQuote(killStartStop), name, strings.Join(quoteAll(p.Argv), " ")))
			pid := strings.TrimSpace(stdout)
			if err != nil || code != 0 || !digits.MatchString(pid) {
				res["detail"] = fmt.Sprintf("spawn exit %d: %s", code, firstLine(stderr))
				res["misses"] = misses
				if n == 1 {
					return tr.OutcomeRefused, res
				}
				return tr.OutcomeUnknown, res
			}
			start, st := procStart(ctx, node, pid)
			stopped, swhy := "", ""
			if st == procRunning {
				stopped, swhy = waitStopped(ctx, node, pid, start, killStartStopBound)
			}
			held, hwhy := portHeld(ctx, node, port)
			running := st == procRunning && alive(ctx, node, pid, start)
			out, _, kcode, kerr := node.Run(ctx, killCmd("/proc", pid, start))
			sent := kerr == nil && kcode == 0 && strings.HasPrefix(strings.TrimSpace(out), "sent ")
			gone := waitGone(ctx, node, pid, start, 10*time.Second)
			p.PID, p.Start, p.KilledPID = pid, start, pid
			p.save(actx)
			res["pid"], res["pid_start"], res["attempt"] = pid, start, n
			switch {
			case !sent || gone != "":
				res["detail"] = fmt.Sprintf("attempt %d: SIGKILL of pid %s not certain (sent %v, %s)", n, pid, sent, gone)
				res["misses"] = misses
				return tr.OutcomeUnknown, res
			case hwhy != "" || st == procUnreadable:
				misses = append(misses, fmt.Sprintf("attempt %d: state unreadable: %s (pid %s: %s)", n, hwhy, pid, st))
			case !running:
				misses = append(misses, fmt.Sprintf("attempt %d: pid %s had exited before the kill", n, pid))
			case stopped != "T":
				misses = append(misses, fmt.Sprintf("attempt %d: pid %s was not seen stopped before its exec (state %q) %s", n, pid, stopped, swhy))
			case held:
				misses = append(misses, fmt.Sprintf("attempt %d: pid %s already held port %s", n, pid, port))
			default:
				res["port_held"], res["stopped_before_exec"], res["misses"] = false, true, misses
				return tr.OutcomeOK, res
			}
		}
		res["detail"] = fmt.Sprintf("no attempt of %d caught %s stopped before its exec with port %s free: the cell not exercised", attempts, process, port)
		res["misses"], res["not_exercised"] = misses, true
		return tr.OutcomeUnknown, res
	})
}
