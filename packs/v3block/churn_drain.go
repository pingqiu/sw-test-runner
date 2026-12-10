package v3block

// v3_snapshot_churn mode drain: L4's "no intent left" (checkers/
// overload_judge.py) needs each volume's next snapshot delete after the
// step's stop record. Run right after that record, with step and volumes
// (no load param), it reads the history: the step's churn is the last
// load_summary of that step (its name_prefix). With source snapshot, the
// load tags its summary and the drain requires one matching tagged summary
// and records a drain_start marker. A volume's leftovers
// are the snapshots of that prefix created ok on it and not deleted ok, in
// creation order, and a name is settled once a delete of it answered ok
// or not_found. Two kinds of leftover: known (the create answered ok) and
// unknown (the create answered unknown or never completed: the snapshot
// may exist, its slot reserved until a same-name request settles it).
// Per volume (all at once, one delete in flight on each), the known
// leftovers are deleted first, then the unknown ones by name, through the
// typed handler. A busy answer (churnBusyCodes) is re-issued under the
// same name after retry_interval (default 1 s, at least 1 s: the holder's
// cleaning runs between re-issues, never three busy answers within
// milliseconds) until ok or churnBusyBudget busy answers (then counted
// budget_spent and the next leftover taken); not_found settles the name;
// any other answer moves on. A volume with no known leftover first gets
// one create (a name of the same prefix, unique per drain) and, when it
// answers ok, that snapshot's delete under the same rule. So each volume's
// first delete after the anchor names a snapshot known to exist: the
// overload judge's L4 reads a first delete answering not_found as
// "neither ok nor busy", UNKNOWN, and a not_found never stands there. A
// step with no load_summary is refused before anything is issued.
//
// One observe record drain_summary: step, name_prefix, volumes,
// retry_interval_seconds, per_volume {volume: {leftovers (known),
// unknown_creates, deletes {outcome[/code]: count}, budget_spent,
// created_for_check, check_create (its outcome[/code], when created)}},
// budget_spent (all volumes), created_for_check (the volumes, in the
// order given). The action answers the count of deletes answered ok. A
// runner error stops that volume; the summary is written, then the error
// answered.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// churnLastSummary is the name_prefix of the last load_summary of step in
// the history ("" when there is none). Snapshot-only drains select a single
// snapshot churn summary and reject ambiguity.
func churnLastSummary(path, step string, snapshotOnly bool) (string, error) {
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
		if r.Kind != tr.HistoryObserve || r.Verb != "load_summary" || r.Result["step"] != step {
			continue
		}
		name, _ := r.Result["name_prefix"].(string)
		if snapshotOnly {
			if r.Result["load"] != "snapshot" || name == "" {
				continue
			}
			if prefix != "" {
				return "", fmt.Errorf("multiple snapshot churn summaries for step %s", step)
			}
		}
		prefix = name
	}
	return prefix, sc.Err()
}

const (
	// churnRetryMin is the shortest wait before a busy delete's re-issue:
	// the holder kicks its cleaning every 100 ms inside a 30 s resume
	// window, so a wait of a second lets passes run between busy answers.
	churnRetryMin = time.Second
	// churnRetryDefault is retry_interval's default.
	churnRetryDefault = churnRetryMin
	// churnRetryMax caps retry_interval: three busy answers stay inside the
	// holder's resume window.
	churnRetryMax = 10 * time.Second
)

const churnNotFound = "not_found"
const churnSnapshotLimit = "snapshot_limit"

type drainVol struct {
	leftovers int
	unknown   int
	deletes   map[string]int
	spent     int
	check     bool
	checkAns  string
	okDeletes int
	err       error
}

func churnDrain(ctx context.Context, actx *tr.ActionContext, node string, cfg churnConfig, create, del tr.ActionHandlerFunc) (map[string]string, error) {
	path := actx.History.Path()
	prefix, err := churnLastSummary(path, cfg.step, cfg.snapshotOnly)
	if err != nil {
		return nil, fmt.Errorf("v3_snapshot_churn: drain: history read: %w", err)
	}
	if prefix == "" {
		return nil, fmt.Errorf("v3_snapshot_churn: drain: no load_summary of step %s in the history: no churn to drain", cfg.step)
	}
	// Every operation of the step's churn (and of earlier drains of it).
	past := &churnLog{historyTail: historyTail{path: path}, prefix: prefix + "-", recs: map[uint64]*churnOpRec{}, latest: map[string]uint64{}}
	ops, err := past.ops()
	if err != nil {
		return nil, fmt.Errorf("v3_snapshot_churn: drain: history read: %w", err)
	}
	created := map[string][]string{} // volume -> names created ok, in order
	maybe := map[string][]string{}   // volume -> names whose create answered unknown or never completed
	settled := map[string]bool{}
	checkAbsent := map[string]map[string]bool{} // volume -> names a fresh listing can settle
	for _, o := range ops {
		if checkAbsent[o.volume] == nil {
			checkAbsent[o.volume] = map[string]bool{}
		}
		candidates := checkAbsent[o.volume]
		switch {
		case o.verb == "snapshot" && o.done && o.outcome == tr.OutcomeOK:
			created[o.volume] = append(created[o.volume], o.name)
			delete(candidates, o.name)
		case o.verb == "snapshot" && (!o.done || o.outcome == tr.OutcomeUnknown):
			if !slices.Contains(maybe[o.volume], o.name) && !slices.Contains(created[o.volume], o.name) {
				maybe[o.volume] = append(maybe[o.volume], o.name)
			}
			// snapshot_limit can follow an unnamed cut but leaves no
			// pending named snapshot (the typed terminal answer).
			candidates[o.name] = o.done && o.code == churnSnapshotLimit
		case o.verb == "snapshot_delete" && o.done && (o.outcome == tr.OutcomeOK || (o.outcome == tr.OutcomeRefused && o.code == churnNotFound)):
			settled[o.name] = true
		case o.verb == "snapshot_delete" && o.done && o.outcome == tr.OutcomeUnknown && o.code == churnNotFound:
			candidates[o.name] = true
		}
	}
	checkPrefix := fmt.Sprintf("%s-c%d", prefix, actx.History.NextSeq())
	live, err := newChurnLog(path, prefix)
	if err != nil {
		return nil, fmt.Errorf("v3_snapshot_churn: drain: %w", err)
	}
	if cfg.snapshotOnly {
		res := map[string]any{"step": cfg.step, "name_prefix": prefix, "volumes": cfg.vols}
		if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "drain_start", Result: res}); err != nil {
			return nil, fmt.Errorf("v3_snapshot_churn: %w", err)
		}
	}
	octx := context.WithoutCancel(ctx) // an operation runs to its own runner deadline
	per := make([]*drainVol, len(cfg.vols))
	var wg sync.WaitGroup
	for i, vol := range cfg.vols {
		var left, unknown []string
		for _, n := range created[vol] {
			if !settled[n] {
				left = append(left, n)
			}
		}
		for _, n := range maybe[vol] {
			if !settled[n] && !slices.Contains(created[vol], n) {
				unknown = append(unknown, n)
			}
		}
		dv := &drainVol{leftovers: len(left), unknown: len(unknown), deletes: map[string]int{}}
		per[i] = dv
		wg.Add(1)
		go func(vol string) {
			defer wg.Done()
			dv.err = drainVolume(octx, actx, node, vol, left, unknown, checkAbsent[vol], checkPrefix+"-"+vol, cfg.retry, create, del, live, dv)
		}(vol)
	}
	wg.Wait()

	perRes := map[string]any{}
	checked := []string{}
	spent, okDeletes := 0, 0
	var errs []string
	for i, vol := range cfg.vols {
		dv := per[i]
		r := map[string]any{"leftovers": dv.leftovers, "unknown_creates": dv.unknown, "deletes": dv.deletes, "budget_spent": dv.spent, "created_for_check": dv.check}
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
	res := map[string]any{"step": cfg.step, "name_prefix": prefix, "volumes": cfg.vols, "retry_interval_seconds": cfg.retry.Seconds(), "per_volume": perRes, "budget_spent": spent, "created_for_check": checked}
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

// drainVolume deletes vol's known leftovers, or with none the check
// snapshot it creates first, then its unknown ones, one delete at a time,
// a busy delete re-issued after retry.
func drainVolume(ctx context.Context, actx *tr.ActionContext, node, vol string, left, unknown []string, checkAbsent map[string]bool, checkName string, retry time.Duration, create, del tr.ActionHandlerFunc, live *churnLog, dv *drainVol) error {
	local := *actx
	local.Vars = make(map[string]string, len(actx.Vars))
	for k, v := range actx.Vars {
		local.Vars[k] = v
	}
	if slices.ContainsFunc(left, func(name string) bool { return checkAbsent[name] }) ||
		slices.ContainsFunc(unknown, func(name string) bool { return checkAbsent[name] }) {
		names, readable, err := drainSnapshotListing(ctx, &local, node, vol)
		if err != nil {
			return err
		}
		if readable {
			absent := func(name string) bool {
				if !checkAbsent[name] || slices.Contains(names, name) {
					return false
				}
				dv.deletes["settled_absent"]++
				return true
			}
			left, unknown = slices.DeleteFunc(left, absent), slices.DeleteFunc(unknown, absent)
		}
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
	for _, name := range append(left, unknown...) {
		for busy := 0; ; {
			if busy > 0 {
				time.Sleep(retry) // the holder's cleaning runs before the re-issue
			}
			out, err := del(ctx, &local, tr.Action{Action: "v3_op_snapshot_delete", Node: node, Params: map[string]string{"volume": vol, "name": name}})
			if err != nil {
				return fmt.Errorf("v3_op_snapshot_delete %s %s: %w", vol, name, err)
			}
			if out["outcome"] == "not_sent" {
				dv.deletes["not_sent"]++
				break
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
			if out["value"] == tr.OutcomeUnknown && code == churnNotFound {
				names, readable, err := drainSnapshotListing(ctx, &local, node, vol)
				if err != nil {
					return err
				}
				if !readable {
					break
				}
				if !slices.Contains(names, name) {
					dv.deletes["settled_absent"]++
					break
				}
			} else if !isBusy(code) {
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

func drainSnapshotListing(ctx context.Context, actx *tr.ActionContext, node, volume string) ([]string, bool, error) {
	act := tr.Action{Action: "v3_op_observe", Node: node, Params: map[string]string{"volume": volume}}
	out, err := churnHandler(act.Action)(ctx, actx, act)
	if err != nil {
		return nil, false, fmt.Errorf("observe %s during snapshot drain: %w", volume, err)
	}
	names, problem := deleteBaseline(actx.History, volume)
	return names, out["value"] == "observed" && problem == "", nil
}

func isBusy(code string) bool {
	for _, c := range churnBusyCodes {
		if c == code {
			return true
		}
	}
	return false
}
