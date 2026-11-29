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
// state), through the unit wrapper, inside host 0's namespace. Either way it
// waits until that process is certified gone (wait_seconds, default 120) and records
// one observe "holder_exit" of the volume: {volume, host (FM's host label),
// pid, start, launched, exit_status (the wrapper's file), reason (the
// holder's final "blockvolume: exiting status=N reason=R" line,
// cmd/blockvolume/process_exit.go:128-130)}. A holder still running at the
// bound (or whose state cannot be read) is recorded as such, without an
// exit (FM: not observed); an unreadable state before the relaunch decision
// starts nothing (two holders on host 0 would be the runner's doing).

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
	hnode := hostNode(node, h)
	from := *v
	from.Cur = idx
	label := hostLabel(actx, &from)
	pid, start, exitFile := v.Extra["moved_from_pid"], v.Extra["moved_from_start"], v.Extra["moved_from_exit_file"]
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
		stdout, stderr, code, err := hnode.Run(ctx, holderLaunchCmd(argv, logPath))
		p := strings.TrimSpace(stdout)
		if err != nil || code != 0 || !digits.MatchString(p) {
			return nil, fmt.Errorf("v3_op_host_return: the relaunch of host 0's holder failed (exit %d): %s", code, firstLine(stderr))
		}
		st, _ := procStart(ctx, hnode, p)
		pid, start, exitFile, launched = p, st, logPath+".exit", true
		if why := e.recordOwned(ctx, hnode, "blockvolume-"+h.Server, pid); why != "" {
			return nil, fmt.Errorf("v3_op_host_return: %s", why)
		}
	}
	res["pid"], res["start"], res["launched"] = pid, start, launched
	if why := declared.WaitGone(ctx, hnode, pid, start, wait); why != "" {
		res["detail"] = "host 0's holder: " + why + ": no exit observed"
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "holder_exit", Volume: name, Result: res}); err != nil {
			return nil, err
		}
		return map[string]string{"value": tr.OutcomeUnknown}, nil
	}
	if exitFile == "" {
		res["detail"] = "no exit file recorded for host 0's holder"
	} else if status, _, why := readExit(ctx, hnode, exitFile); why != "" {
		res["detail"] = why
	} else {
		res["exit_status"] = status
	}
	logOut, _, code, err := hnode.Run(ctx, "tail -n 200 "+shellQuote(strings.TrimSuffix(exitFile, ".exit")))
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
