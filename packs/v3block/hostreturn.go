package v3block

// v3_op_host_return (T8 G3b, F4): host 0 after the forced move of its
// volume. Its holder is never expected to serve again: it is refused and
// exits 78 reason=moved (docs/volume-lifecycle.md:157, :185-187, :221 at the
// runner's pin). This action produces FM's record of that exit.
//
// The holder it watches: the one the move left on host 0 (the force move
// keeps its pid, start, command line and exit file) when it still runs (the
// no-kill draw: the holder that fenced, exited 75 and was restarted by the
// runner as its unit, waiting); otherwise (the kill draw) host 0's holder is
// started again with that same recorded command line (its old binary and
// state) inside host 0's namespace, through the run's ledger first
// (ownedLaunch: owned before its pid is seen, never untracked; no readiness
// required of a holder expected to refuse and exit). Either way it
// waits until that process is certified gone (wait_seconds, default 120) and records
// one observe "holder_exit" of the volume: {volume, host (FM's host label),
// pid, start, launched, exit_status (the wrapper's file), reason (the
// holder's final "blockvolume: exiting status=N reason=R" line,
// cmd/blockvolume/process_exit.go:128-130)}. A holder still running at the
// bound is recorded without an exit but with still_running and its /status
// there (serving, not-ready reason, the master-wait reason and detail:
// core/host/volume/status_server.go:193-238), a product candidate FM names;
// one whose state cannot be read, with state_unreadable (coverage). An
// unreadable state before the relaunch decision starts nothing (two
// holders on host 0 would be the runner's doing).

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
)

var exitingLineRE = regexp.MustCompile(`blockvolume: exiting status=(\d+) reason=(\S+)`)

// lastExitingLine is the holder log's last "exiting" line: its status and
// reason, or ok false.
func lastExitingLine(log string) (int, string, bool) {
	m := exitingLineRE.FindAllStringSubmatch(log, -1)
	if len(m) == 0 {
		return 0, "", false
	}
	last := m[len(m)-1]
	n, err := strconv.Atoi(last[1])
	if err != nil {
		return 0, "", false
	}
	return n, last[2], true
}

func v3OpHostReturn(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, e, err := opConfig(actx, act, "v3_op_host_return")
	if err != nil {
		return nil, err
	}
	name := optionalParam(act, "volume")
	wait := time.Duration(actions.ParseInt(optionalParam(act, "wait_seconds"), 120)) * time.Second
	v, err := loadVolume(actx, name)
	if err != nil {
		return nil, fmt.Errorf("v3_op_host_return: %w", err)
	}
	idx, ierr := strconv.Atoi(v.Extra["moved_from_host"])
	if ierr != nil || idx < 0 || idx >= len(v.Hosts) {
		return nil, fmt.Errorf("v3_op_host_return: volume %s was not moved by v3_op_force_move (no moved_from_host)", name)
	}
	h := v.Hosts[idx]
	hnode := hostNode(actx, node, h)
	from := *v
	from.Cur = idx
	label := hostLabel(actx, &from)
	pid, start, exitFile, logFile := v.Extra["moved_from_pid"], v.Extra["moved_from_start"], v.Extra["moved_from_exit_file"], ""
	res := map[string]any{"volume": name, "host": label}
	launched := false
	state := procGone
	if pid != "" {
		state = procState(ctx, hnode, pid, start)
	}
	if state != procRunning && state != procGone {
		return nil, fmt.Errorf("v3_op_host_return: host 0's holder (pid %s) state unreadable (%s): no relaunch", pid, state)
	}
	if state == procGone {
		var argv []string
		if json.Unmarshal([]byte(v.Extra["moved_from_argv"]), &argv) != nil || len(argv) == 0 {
			return nil, fmt.Errorf("v3_op_host_return: host 0's command line was not recorded at the move")
		}
		logPath := fmt.Sprintf("%s/%s.%d.log", e.root, h.Server, time.Now().UnixNano())
		p, st, pstate, xf, why := e.ownedLaunch(hnode, "blockvolume-"+h.Server, argv, logPath)
		if why != "" && p == "" {
			return nil, fmt.Errorf("v3_op_host_return: the relaunch of host 0's holder: %s", why)
		}
		pid, start, exitFile, logFile, launched = p, st, xf, logPath, true
		if why != "" {
			res["pid"], res["launched"], res["detail"] = pid, true, why
			if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "holder_exit", Volume: name, Result: res}); err != nil {
				return nil, err
			}
			return map[string]string{"value": tr.OutcomeUnknown}, nil
		}
		state = pstate
	}
	res["pid"], res["start"], res["launched"] = pid, start, launched
	if !launched {
		// The holder's log, while it still runs: its stdout (a holder the
		// declared launcher started logs under the volume root, its exit
		// file is in WORK/log, and its log path is not recorded).
		// Kept only when the recorded identity still holds after the read
		// (a reused pid's stdout is another process's file).
		if out, _, c, err := hnode.Run(ctx, "readlink /proc/"+pid+"/fd/1"); err == nil && c == 0 && strings.HasPrefix(strings.TrimSpace(out), "/") &&
			procState(ctx, hnode, pid, start) == procRunning {
			logFile = strings.TrimSpace(out)
		}
	}
	if state == procGone && launched {
		// it exited before its identity was read: its exit file and log are final
	} else if why := declared.WaitGone(ctx, hnode, pid, start, wait); why != "" {
		res["detail"] = "host 0's holder: " + why + ": no exit observed"
		if procState(ctx, hnode, pid, start) == procRunning {
			// Running at the bound with the master reachable again: a product
			// candidate (it should have been refused moved), never "not
			// observed". Its status there says what it is doing.
			res["still_running"] = true
			res["status"] = holderStatusAt(ctx, hnode, h.Status, name)
		} else {
			res["state_unreadable"] = true
		}
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "holder_exit", Volume: name, Result: res}); err != nil {
			return nil, err
		}
		return map[string]string{"value": tr.OutcomeUnknown}, nil
	}
	if exitFile == "" {
		res["detail"] = "no exit file recorded for host 0's holder"
	} else {
		// The waiter writes the exit file right after the child exits.
		status, why := 0, ""
		for end := time.Now().Add(5 * time.Second); ; {
			if status, _, why = readExit(ctx, hnode, exitFile); why == "" || time.Now().After(end) || !declared.Pause(ctx, 250*time.Millisecond) {
				break
			}
		}
		if why != "" {
			res["detail"] = why
		} else {
			res["exit_status"] = status
		}
	}
	if logFile == "" {
		logFile = strings.TrimSuffix(exitFile, ".exit")
	}
	logOut, _, code, err := hnode.Run(ctx, "tail -n 200 "+shellQuote(logFile))
	if err == nil && code == 0 {
		if st, reason, ok := lastExitingLine(logOut); ok {
			res["reason"] = reason
			if es, have := res["exit_status"].(int); have && es != st {
				res["detail"] = fmt.Sprintf("the exit file says %d, the final log line %d", es, st)
			}
		}
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "holder_exit", Volume: name, Result: res}); err != nil {
		return nil, err
	}
	actx.Log("  host_return(%s): pid %s launched=%v exit %v reason %v", name, pid, launched, res["exit_status"], res["reason"])
	return map[string]string{"value": tr.OutcomeOK}, nil
}

// holderStatusAt is a holder's /status of vol at one look: whether it
// serves, why not (NotReadyReason), and its master wait (Reason, Detail,
// SinceMs), or read false.
func holderStatusAt(ctx context.Context, node runner, statusAddr, vol string) map[string]any {
	stdout, _, code, err := node.Run(ctx, "curl -s -m 2 "+shellQuote("http://"+statusAddr+"/status?volume="+vol))
	var st struct {
		vsStatus
		NotReadyReason string
		MasterWait     *struct {
			Reason  string
			Detail  string
			SinceMs int64
		}
	}
	if err != nil || code != 0 || json.Unmarshal([]byte(stdout), &st) != nil {
		return map[string]any{"read": false}
	}
	out := map[string]any{"read": true, "serving": st.serving(vol), "epoch": st.Epoch, "authority_role": st.AuthorityRole, "not_ready_reason": st.NotReadyReason}
	if st.MasterWait != nil {
		out["master_wait"] = map[string]any{"reason": st.MasterWait.Reason, "detail": st.MasterWait.Detail, "since_ms": st.MasterWait.SinceMs}
	}
	return out
}
