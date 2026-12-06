package v3block

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"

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

// v3_cgroup_end: the always-run end of the run's guest leaves, first in
// the teardown. Every receipt in log_dir/groups whose leaf is not marked
// ended (the session step did not settle it: it was ended abnormally) is
// settled by path plus id (cgroupSettleReceipt: the opened leaf's id must
// be the receipt's, then its cgroup.kill, populated 0 within the bound,
// the leaf removed); then the escape census over the run's subtree (the
// runner's D, and the parent of every receipt's leaf) and mount. Any
// failure is a run stop naming what is left; nothing is signalled but a
// receipt's own leaf. One observe record cgroup_end when the run has a
// history.
func v3CgroupEnd(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	logDir, mount := act.Params["log_dir"], act.Params["mount"]
	if logDir == "" || mount == "" {
		return nil, errors.New("v3_cgroup_end: log_dir and mount are required")
	}
	h := cgroupHost
	var stops []error
	states := map[string]int{}
	ds := map[string]bool{}
	if d, err := cgroupRunD(h); err == nil {
		ds[d] = true
	}
	receipts, err := h.Receipts(logDir + "/groups")
	if err != nil {
		stops = append(stops, fmt.Errorf("the receipts in %s/groups cannot be listed: %v", logDir, err))
	}
	for _, r := range receipts {
		e, err := cgroupSettleReceipt(h, r, cgroupKillBound)
		states[e.State]++
		if e.Leaf != "" {
			ds[path.Dir(e.Leaf)] = true
		}
		if err != nil {
			stops = append(stops, err)
		}
	}
	var subtrees []string
	for d := range ds {
		subtrees = append(subtrees, d)
	}
	sort.Strings(subtrees)
	for _, d := range subtrees {
		if err := cgroupEscapes(h, d, []string{mount}); err != nil {
			stops = append(stops, err)
		}
	}
	res := map[string]any{"receipts": len(receipts), "states": states, "subtrees": subtrees, "outcome": tr.OutcomeOK}
	var stop error
	if len(stops) > 0 {
		var why []string
		for _, e := range stops {
			why = append(why, e.Error())
		}
		res["outcome"], res["reason"] = "stopped", strings.Join(why, "; ")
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
