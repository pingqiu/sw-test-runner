package v3block

// v3_snapshot_churn mode drain: L4's "no intent left" (checkers/
// overload_judge.py) needs each volume's next snapshot delete after the
// step's stop record. Run right after that record, with step and volumes
// (no load param), it reads the history: the step's churn is the last
// load_summary of that step (its name_prefix), and a volume's leftovers
// are the snapshots of that prefix created ok on it and not deleted ok, in
// creation order. Per volume (all at once, one delete in flight on each),
// each leftover is deleted through the typed handler, a busy answer
// (churnBusyCodes) re-issued under the same name until ok or
// churnBusyBudget busy answers (then counted budget_spent and the next
// leftover taken); any other answer moves on. A volume with nothing left
// gets one create (a name of the same prefix, unique per drain) and, when
// it answers ok, that snapshot's delete under the same rule, so every
// volume has a delete after the anchor. A step with no load_summary is
// refused before anything is issued.
//
// One observe record drain_summary: step, name_prefix, volumes,
// per_volume {volume: {leftovers, deletes {outcome[/code]: count},
// budget_spent, created_for_check, check_create (its outcome[/code], when
// created)}}, budget_spent (all volumes), created_for_check (the volumes,
// in the order given). The action answers the count of deletes answered
// ok. A runner error stops that volume; the summary is written, then the
// error answered.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"

	tr "github.com/pingqiu/sw-test-runner"
)

// churnLastSummary is the name_prefix of the last load_summary of step in
// the history ("" when there is none).
func churnLastSummary(path, step string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	prefix := ""
	for sc.Scan() {
		line := sc.Bytes()
		if !strings.Contains(string(line), `"verb":"load_summary"`) {
			continue
		}
		var r tr.HistoryRecord
		if err := json.Unmarshal(line, &r); err != nil {
			return "", err
		}
		if r.Kind == tr.HistoryObserve && r.Result["step"] == step {
			prefix, _ = r.Result["name_prefix"].(string)
		}
	}
	return prefix, sc.Err()
}

type drainVol struct {
	leftovers int
	deletes   map[string]int
	spent     int
	check     bool
	checkAns  string
	okDeletes int
	err       error
}

func churnDrain(ctx context.Context, actx *tr.ActionContext, node string, cfg churnConfig, create, del tr.ActionHandlerFunc) (map[string]string, error) {
	path := actx.History.Path()
	prefix, err := churnLastSummary(path, cfg.step)
	if err != nil {
		return nil, fmt.Errorf("v3_snapshot_churn: drain: history read: %w", err)
	}
	if prefix == "" {
		return nil, fmt.Errorf("v3_snapshot_churn: drain: no load_summary of step %s in the history: no churn to drain", cfg.step)
	}
	// Every operation of the step's churn (and of earlier drains of it).
	past := &churnLog{path: path, prefix: prefix + "-", recs: map[uint64]*churnOpRec{}, latest: map[string]uint64{}}
	ops, err := past.ops()
	if err != nil {
		return nil, fmt.Errorf("v3_snapshot_churn: drain: history read: %w", err)
	}
	created := map[string][]string{} // volume -> names created ok, in order
	deleted := map[string]bool{}
	for _, o := range ops {
		if !o.done || o.outcome != tr.OutcomeOK {
			continue
		}
		if o.verb == "snapshot" {
			created[o.volume] = append(created[o.volume], o.name)
		} else {
			deleted[o.name] = true
		}
	}
	checkPrefix := fmt.Sprintf("%s-c%d", prefix, actx.History.NextSeq())
	live, err := newChurnLog(path, prefix)
	if err != nil {
		return nil, fmt.Errorf("v3_snapshot_churn: drain: %w", err)
	}
	octx := context.WithoutCancel(ctx) // an operation runs to its own runner deadline
	per := make([]*drainVol, len(cfg.vols))
	var wg sync.WaitGroup
	for i, vol := range cfg.vols {
		var left []string
		for _, n := range created[vol] {
			if !deleted[n] {
				left = append(left, n)
			}
		}
		dv := &drainVol{leftovers: len(left), deletes: map[string]int{}}
		per[i] = dv
		wg.Add(1)
		go func(vol string) {
			defer wg.Done()
			dv.err = drainVolume(octx, actx, node, vol, left, checkPrefix+"-"+vol, create, del, live, dv)
		}(vol)
	}
	wg.Wait()

	perRes := map[string]any{}
	checked := []string{}
	spent, okDeletes := 0, 0
	var errs []string
	for i, vol := range cfg.vols {
		dv := per[i]
		r := map[string]any{"leftovers": dv.leftovers, "deletes": dv.deletes, "budget_spent": dv.spent, "created_for_check": dv.check}
		if dv.check {
			r["check_create"] = dv.checkAns
			checked = append(checked, vol)
		}
		perRes[vol] = r
		spent += dv.spent
		okDeletes += dv.okDeletes
		if dv.err != nil {
			errs = append(errs, dv.err.Error())
		}
	}
	res := map[string]any{"step": cfg.step, "name_prefix": prefix, "volumes": cfg.vols, "per_volume": perRes, "budget_spent": spent, "created_for_check": checked}
	if len(errs) > 0 {
		sort.Strings(errs)
		res["errors"] = errs
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "drain_summary", Result: res}); err != nil {
		return nil, fmt.Errorf("v3_snapshot_churn: %w", err)
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("v3_snapshot_churn: drain: %s", strings.Join(errs, "; "))
	}
	actx.Log("  v3_snapshot_churn: drain %s: %d deletes ok, %d budgets spent, checks on %v", cfg.step, okDeletes, spent, checked)
	return map[string]string{"value": strconv.Itoa(okDeletes)}, nil
}

// drainVolume deletes vol's leftovers one at a time (a busy delete
// re-issued first), or, with none, creates checkName and deletes it.
func drainVolume(ctx context.Context, actx *tr.ActionContext, node, vol string, left []string, checkName string, create, del tr.ActionHandlerFunc, live *churnLog, dv *drainVol) error {
	local := *actx
	local.Vars = make(map[string]string, len(actx.Vars))
	for k, v := range actx.Vars {
		local.Vars[k] = v
	}
	answer := func(verb, name, outcome string) (string, string, error) {
		code, err := live.code(verb, name)
		if err != nil {
			return "", "", err
		}
		if code != "" {
			return outcome + "/" + code, code, nil
		}
		return outcome, "", nil
	}
	if len(left) == 0 {
		dv.check = true
		out, err := create(ctx, &local, tr.Action{Action: "v3_op_snapshot", Node: node, Params: map[string]string{"volume": vol, "name": checkName}})
		if err != nil {
			return fmt.Errorf("v3_op_snapshot %s %s: %w", vol, checkName, err)
		}
		if dv.checkAns, _, err = answer("snapshot", checkName, out["value"]); err != nil {
			return err
		}
		if out["value"] == tr.OutcomeOK {
			left = []string{checkName}
		}
	}
	for _, name := range left {
		for busy := 0; ; {
			out, err := del(ctx, &local, tr.Action{Action: "v3_op_snapshot_delete", Node: node, Params: map[string]string{"volume": vol, "name": name}})
			if err != nil {
				return fmt.Errorf("v3_op_snapshot_delete %s %s: %w", vol, name, err)
			}
			key, code, err := answer("snapshot_delete", name, out["value"])
			if err != nil {
				return err
			}
			dv.deletes[key]++
			if out["value"] == tr.OutcomeOK {
				dv.okDeletes++
				break
			}
			if !isBusy(code) {
				break
			}
			if busy++; busy >= churnBusyBudget {
				dv.spent++
				break
			}
		}
	}
	return nil
}

func isBusy(code string) bool {
	for _, c := range churnBusyCodes {
		if c == code {
			return true
		}
	}
	return false
}
