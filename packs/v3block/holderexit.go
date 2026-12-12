package v3block

// v3_op_holder_exit: the exit of a volume's current holder after a start,
// as the product reports it (the store-full cell's start half: a holder
// started under a full store either serves or exits; its exit code and
// reason are the product's typed answer). An observation: it starts,
// stops and signals nothing.
//
// The holder is the volume's recorded one (pid and start time, set by the
// last attach, restart or unit relaunch) on its current host. The action
// waits up to wait_seconds for it to be gone, then records one observe
// "holder_exit" of the volume, the record v3_op_host_return writes: {volume,
// host, pid, start, exit_status (the launch wrapper's exit file, the wait
// status), reason (the holder's final "blockvolume: exiting status=N
// reason=R" line, cmd/blockvolume/process_exit.go:131-133 at the pin, read
// from that launch's own log)}. The log is the one the history recorded for
// that launch (the result log of the attach or restart that started this
// pid); no log is searched for by name. A status the line disagrees with is
// kept, and the disagreement named in detail. A holder still running at the
// bound is recorded with still_running and its /status there (an
// observation, never a decision); one whose state cannot be read, with
// state_unreadable. No exit status recorded: no exit_status field.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/declared"
)

// holderExitWaitSeconds is the default bound on the wait for the holder to
// be gone (param wait_seconds); holderExitMaxSeconds the largest a step may
// give (the exception's runner deadline lies above it).
const (
	holderExitWaitSeconds = 30
	holderExitMaxSeconds  = 600
)

func v3OpHolderExit(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, fmt.Errorf("v3_op_holder_exit: no history (typed operations run only with a run bundle)")
	}
	node, _, err := opConfig(actx, act, "v3_op_holder_exit")
	if err != nil {
		return nil, err
	}
	name := optionalParam(act, "volume")
	secs := actions.ParseInt(optionalParam(act, "wait_seconds"), holderExitWaitSeconds)
	if secs < 0 || secs > holderExitMaxSeconds {
		return nil, fmt.Errorf("v3_op_holder_exit: wait_seconds %d: 0..%d", secs, holderExitMaxSeconds)
	}
	v, err := loadVolume(actx, name)
	if err != nil {
		return nil, fmt.Errorf("v3_op_holder_exit: %w", err)
	}
	h := v.Hosts[v.Cur]
	hnode := hostNode(actx, node, h)
	pid, start, exitFile := v.PID, v.PIDStart, v.Extra["exit_file"]
	res := map[string]any{"volume": name, "host": hostLabel(actx, v), "pid": pid, "start": start}
	record := func(outcome string) (map[string]string, error) {
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "holder_exit", Volume: name, Result: res}); err != nil {
			return nil, err
		}
		actx.Log("  holder_exit(%s): pid %s exit %v reason %v", name, pid, res["exit_status"], res["reason"])
		return map[string]string{"value": outcome}, nil
	}
	if pid == "" {
		res["detail"] = "no holder recorded for " + name
		return record(tr.OutcomeUnknown)
	}
	if why := declared.WaitGone(ctx, hnode, pid, start, time.Duration(secs)*time.Second); why != "" {
		res["detail"] = why + ": no exit observed"
		if procState(ctx, hnode, pid, start) == procRunning {
			res["still_running"] = true
			res["status"] = holderStatusAt(ctx, hnode, h.Status, name)
			return record(tr.OutcomeOK)
		}
		res["state_unreadable"] = true
		return record(tr.OutcomeUnknown)
	}
	if exitFile == "" {
		res["detail"] = "no exit file recorded for the holder"
	} else {
		// The wrapper writes the exit file right after the child exits.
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
	logFile, why := launchLog(actx.History.Path(), name, pid)
	if why != "" {
		res["log_detail"] = why
		return record(outcomeOf(res))
	}
	res["log"] = logFile
	out, _, code, err := hnode.Run(ctx, "tail -n 200 "+shellQuote(logFile))
	if err != nil || code != 0 {
		res["log_detail"] = fmt.Sprintf("the launch's log %s: exit %d %v", logFile, code, err)
		return record(outcomeOf(res))
	}
	if st, reason, ok := lastExitingLine(out); ok {
		res["reason"] = reason
		if es, have := res["exit_status"].(int); have && es != st {
			res["detail"] = fmt.Sprintf("the exit file says %d, the final log line %d", es, st)
		}
	} else {
		res["log_detail"] = "the launch's log holds no exiting line"
	}
	return record(outcomeOf(res))
}

// outcomeOf: ok once the exit status is recorded, unknown otherwise.
func outcomeOf(res map[string]any) string {
	if _, ok := res["exit_status"]; ok {
		return tr.OutcomeOK
	}
	return tr.OutcomeUnknown
}

// launchLog is the log the history recorded for the launch of pid for
// volume: the result log of the last complete attach or restart of that
// volume whose result pid is pid. why says what is missing.
func launchLog(path, volume, pid string) (string, string) {
	f, err := os.Open(path)
	if err != nil {
		return "", "the history is unreadable: " + err.Error()
	}
	defer f.Close()
	found := ""
	// A restart's records name the volume in the invocation's args (its
	// record volume is empty: a fault touches every volume).
	invoked := map[uint64]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), `"attach"`) && !strings.Contains(string(line), `"restart"`) {
			continue
		}
		var r tr.HistoryRecord
		if json.Unmarshal(line, &r) != nil || (r.Verb != "attach" && r.Verb != "restart") {
			continue
		}
		if r.Kind == tr.HistoryInvoke {
			vol := r.Volume
			if a, ok := r.Args["volume"].(string); ok && vol == "" {
				vol = a
			}
			invoked[r.Seq] = vol
			continue
		}
		if r.Kind != tr.HistoryComplete {
			continue
		}
		vol := r.Volume
		if vol == "" {
			vol = invoked[r.Of]
		}
		if vol != volume || fmt.Sprint(r.Result["pid"]) != pid {
			continue
		}
		if lg, ok := r.Result["log"].(string); ok && lg != "" {
			found = lg
		}
	}
	if err := sc.Err(); err != nil {
		return "", "the history could not be read whole: " + err.Error()
	}
	if found == "" {
		return "", "no attach or restart of " + volume + " in the history records a log for pid " + pid
	}
	return found, ""
}
