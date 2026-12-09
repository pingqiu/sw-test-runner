package v3block

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// v3_cgroup_start: the run's typed start check (cgroupStart, cgroup.go),
// the first step of a scenario whose guests run in cgroup leaves. It
// refuses the run (a run stop with its reason) without cgroup v2 at
// /sys/fs/cgroup, a delegated write in the runner's cgroup, a probe child
// born in a probe leaf and ended by its cgroup.kill (populated 0 within
// the bound, the leaf removed), the runner in D/supervisor with D holding
// no other process, or a readable holder census. One observe record
// cgroup_start when the run has a history. Its value is D.
func v3CgroupStart(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	d, err := cgroupStart(cgroupHost, cgroupKillBound)
	res := map[string]any{"outcome": tr.OutcomeOK, "subtree": d}
	if err != nil {
		res["outcome"], res["reason"] = tr.OutcomeRefused, err.Error()
	} else {
		// The run's daemon leaf: the soak verdict's V4 requires its end
		// (cgroup_daemons_end) once a start names one.
		res["daemon_leaf"] = cgroupDaemonPath()
		// Each operation leaf's end is one op_leaf_end record.
		cgroupOps.Lock()
		cgroupOps.record = nil
		if hist := actx.History; hist != nil {
			cgroupOps.record = func(r map[string]any) error {
				return hist.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "op_leaf_end", Result: r})
			}
		}
		cgroupOps.Unlock()
	}
	if actx.History != nil {
		if herr := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "cgroup_start", Result: res}); herr != nil {
			if err != nil {
				return nil, &tr.RunStopError{Err: errors.Join(err, fmt.Errorf("its cgroup_start record: %w", herr))}
			}
			return nil, herr
		}
	}
	if err != nil {
		return nil, err
	}
	return map[string]string{"value": d}, nil
}

// v3_cgroup_daemons_end: the always-run end of the run's daemon leaf (the
// leaf the ownership script starts the run's daemons in, cgroup.go), after
// the ownership teardown: seen empty within the bound, else its members
// named and ended by its cgroup.kill, a run stop; the leaf removed. No
// daemon leaf is a run stop. One observe record cgroup_daemons_end when
// the run has a history.
func v3CgroupDaemonsEnd(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	path := cgroupDaemonPath()
	left, e, err := cgroupDaemonsEnd(cgroupKillBound)
	res := map[string]any{"outcome": tr.OutcomeOK, "leaf": path, "left": left, "state": e.State}
	if err != nil {
		res["outcome"], res["reason"] = tr.OutcomeUnknown, err.Error()
	}
	if actx.History != nil {
		if herr := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "cgroup_daemons_end", Result: res}); herr != nil {
			if err != nil {
				return nil, &tr.RunStopError{Err: errors.Join(err, fmt.Errorf("its cgroup_daemons_end record: %w", herr))}
			}
			return nil, herr
		}
	}
	if err != nil {
		return nil, err
	}
	return map[string]string{"value": tr.OutcomeOK}, nil
}

// v3_cgroup_end: the always-run end of the run's guest leaves, before the
// teardown. It opens nothing for effects: a leaf is ended only by the step
// that created it and holds it by fd. What is left is a run stop naming
// each, for a human: every receipt in log_dir/groups not marked ended (or
// that cannot be read, or is malformed), and every live leaf of this
// runner process, guest or tool. Then the escape census over the run's
// subtree D (the runner in D/supervisor) and mount. A subtree that cannot
// be found (the runner's cgroup unreadable, or the runner not in a
// D/supervisor) skips those censuses: a run stop, never ok. A mount that
// is not an absolute path is refused (a run stop). One observe record
// cgroup_end when the run has a history.
func v3CgroupEnd(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	logDir, mount := act.Params["log_dir"], act.Params["mount"]
	if logDir == "" || mount == "" {
		return nil, errors.New("v3_cgroup_end: log_dir and mount are required")
	}
	h := cgroupHost
	var stops []error
	if !strings.HasPrefix(mount, "/") {
		stops = append(stops, &holderRefusal{mount, "not an absolute path"})
	}
	states := map[string]int{}
	receipts, err := h.Receipts(logDir + "/groups")
	if err != nil {
		stops = append(stops, fmt.Errorf("the receipts in %s/groups cannot be listed: %v", logDir, err))
	}
	for _, r := range receipts {
		e, err := cgroupLeftover(h, r)
		states[e.State]++
		if err != nil {
			stops = append(stops, err)
		}
	}
	// Every operation leaf's end at rc runs after its operation's answer:
	// wait for those still pending, then account for them.
	opsMade, opsEnded, opStops := cgroupOpsSettled(cgroupKillBound + cgroupOpSettle + time.Second)
	stops = append(stops, opStops...)
	d, derr := cgroupRunD(h)
	var left []string
	opLeft := []string{}
	if derr == nil {
		dl := cgroupDaemonPath()
		for _, l := range cgroupLiveBelow(d) {
			if l == dl {
				continue // the daemon leaf: ended after the teardown (v3_cgroup_daemons_end)
			}
			if cgroupIsOpLeaf(l) {
				opLeft = append(opLeft, l)
			}
			left = append(left, l)
			stops = append(stops, fmt.Errorf("the leaf %s is still live at the run's end: left for a human, never opened by the run's end", l))
		}
		if err := cgroupEscapes(h, d, []string{mount}); err != nil {
			stops = append(stops, err)
		}
	} else {
		stops = append(stops, fmt.Errorf("the run's subtree cannot be found (%v): its live leaves and its escape and holder censuses are unknown", derr))
	}
	res := map[string]any{"receipts": len(receipts), "states": states, "live_leaves": left, "outcome": tr.OutcomeOK}
	res["op_leaves"], res["op_leaf_ends"] = opsMade, opsEnded
	if derr == nil {
		res["subtree"] = d
		// The operation leaves still held at the end (the soak verdict's V4
		// requires the field, and it empty, under the live-soak flag).
		res["op_leaves_left"] = opLeft
	} else {
		res["subtree_unknown"] = derr.Error()
	}
	var stop error
	if len(stops) > 0 {
		var why []string
		for _, e := range stops {
			why = append(why, e.Error())
		}
		res["outcome"], res["reason"] = tr.OutcomeUnknown, strings.Join(why, "; ")
		stop = &tr.RunStopError{Err: fmt.Errorf("v3_cgroup_end: %w", errors.Join(stops...))}
	}
	if actx.History != nil {
		if herr := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "cgroup_end", Result: res}); herr != nil {
			if stop != nil {
				return nil, &tr.RunStopError{Err: errors.Join(stop, fmt.Errorf("its cgroup_end record: %w", herr))}
			}
			return nil, herr
		}
	}
	if stop != nil {
		return nil, stop
	}
	return map[string]string{"value": tr.OutcomeOK}, nil
}
