package v3block

// v3_op_kill_starting (T5 K1, K3): a process the runner stopped is started
// again with its recorded command line and SIGKILLed while it starts,
// before it can answer. "While it starts" is observed, never timed: right
// after the start, the port it serves on (the blockmaster's listen port, a
// holder's NVMe/TCP port: the frontend it serves the guest on) is read; the process is killed only while it runs
// and that port is not yet held, so it cannot have answered a call. A start
// that already holds its port is a miss: it is killed too and started
// again, up to attempts times. Recorded as the kill it is (verb kill,
// Env.Kill, args signal KILL, during start): ok when one attempt hit, with
// the pid, its start time, the port and the attempt; unknown when every
// attempt missed (the cell not exercised), refused when nothing was
// started. Afterwards the process is the runner's killed one, so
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
			stdout, stderr, code, err := node.Run(ctx, fmt.Sprintf("bash %s spawn %s %s %s -- %s", shellQuote(e.ownScript), shellQuote(e.work), shellQuote(e.owner),
				name, strings.Join(quoteAll(p.Argv), " ")))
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
			case held:
				misses = append(misses, fmt.Sprintf("attempt %d: pid %s already held port %s", n, pid, port))
			default:
				res["port_held"], res["misses"] = false, misses
				return tr.OutcomeOK, res
			}
		}
		res["detail"] = fmt.Sprintf("no attempt of %d caught %s before it held port %s", attempts, process, port)
		res["misses"] = misses
		return tr.OutcomeUnknown, res
	})
}
