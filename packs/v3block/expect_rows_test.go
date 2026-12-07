package v3block

// The expected-outcome rows (product/expectations.json): every operation the
// random run proposes carries Params["expect_row"], the id of the product
// rule row that gives its expected outcome class, set when it is proposed;
// the expect param (refused) is derived from the row, never set by hand; each
// row's refusal codes are outcomes.json rows; and the row reaches the invoke
// args in the history, where the verdict reads it. These tests read the table
// with their own decoder, not the generator's.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

type xRow struct {
	ID         string   `json:"id"`
	Action     []string `json:"action"`
	Situation  string   `json:"situation"`
	Expect     string   `json:"expect"`
	Codes      []string `json:"codes"`
	Env        []string `json:"env"`
	Bound      string   `json:"bound"`
	Facts      []string `json:"facts"`
	Rule       string   `json:"rule"`
	OutcomeRow []string `json:"outcome_row"`
	Proposed   *bool    `json:"proposed"`
	Why        string   `json:"why"`
}

func (r xRow) proposed() bool { return r.Proposed == nil || *r.Proposed }

func xRows(t *testing.T) map[string]xRow {
	t.Helper()
	b, err := os.ReadFile("product/expectations.json")
	if err != nil {
		// Still judge what is proposed: every proposal is then off the table.
		t.Errorf("the expectation table: %v", err)
		return map[string]xRow{}
	}
	var f struct {
		Rows []xRow `json:"rows"`
	}
	if err := json.Unmarshal(b, &f); err != nil {
		t.Fatalf("product/expectations.json: %v", err)
	}
	out := map[string]xRow{}
	for _, r := range f.Rows {
		if _, dup := out[r.ID]; dup || r.ID == "" {
			t.Fatalf("row id %q empty or repeated", r.ID)
		}
		out[r.ID] = r
	}
	return out
}

// xExpectParam is the expect param a row gives a proposal: refused for a
// refusal class (with or without a documented effect), none otherwise (a
// random run never declares not_ok).
func xExpectParam(r xRow) string {
	if r.Expect == "refused" || r.Expect == "refused_effect" {
		return tr.OutcomeRefused
	}
	return ""
}

// xFaultAction: the runner's own fault actions carry no row.
func xFaultAction(action string) bool {
	a := strings.TrimPrefix(action, "v3_op_")
	return a == "kill" || a == "restart" || strings.HasPrefix(a, "fault_apply_") || strings.HasPrefix(a, "fault_restore_")
}

var xRequired = []string{
	"create.fresh", "attach.created", "attach.moved", "delete.free", "delete.rerun", "write.attached", "write.fence_probe",
	"read.attached", "snapshot.under_cap", "snapdel.free", "snapdel.intent_pending", "restore.fresh", "stop.clean", "move.free",
	"neg.create_deleted", "neg.delete_attached", "neg.eleventh_snapshot", "neg.fifth_restore", "neg.restore_existing",
	"neg.restore_from_target", "neg.delete_source", "neg.snapdel_dependent", "neg.release_live",
	"forced.release_owed", "forced.pair_attach", "forced.read_inherited", "forced.read_check",
	"pair.io", "probe.stop", "probe.delete_source", "tail.delete", "tail.create_deleted",
	"fault.inop_write", "fault.outage_write", "fault.after_store_pause",
}

var xExpects = map[string]bool{"ok": true, "refused": true, "refused_effect": true, "observe": true, "ok|unknown": true, "ok|not_ok": true,
	"layout_busy|queue_full then ok": true}

var xEnv = map[string]bool{"layout_busy": true, "queue_full": true, "remote_full": true, "remote_unavailable": true, "cut_stalled": true}

// xCite: a product doc or code line, a model operation, or a named table.
var xCite = regexp.MustCompile(`[A-Za-z0-9_]:\d+|\.(go|md|json)\b|\b[A-Z][A-Za-z]+\.[A-Z][A-Za-z]+\b`)

// (b) Every row cites its rule; every refusal code is an outcomes.json row of
// the row's action whose outcome is the row's class; every env class is a
// typed retryable class; a row not proposed says why.
func TestExpectRowsCiteARuleAndMatchOutcomes(t *testing.T) {
	rows := xRows(t)
	for _, id := range xRequired {
		if _, ok := rows[id]; !ok {
			t.Errorf("no row %s", id)
		}
	}
	observeRows := 0
	outRows := map[string]outcomeRow{}
	for _, o := range outcomes.Rows {
		outRows[o.Action+"|"+o.Path+"|"+o.Code] = o
	}
	for _, id := range slices.Sorted(maps.Keys(rows)) {
		r := rows[id]
		if strings.HasPrefix(id, "observe.") {
			observeRows++
		}
		if !r.proposed() {
			if r.Why == "" {
				t.Errorf("%s: not proposed, without why", id)
			}
		}
		if len(r.Action) == 0 || r.Situation == "" || !xExpects[r.Expect] {
			t.Errorf("%s: action %v, situation %q, expect %q", id, r.Action, r.Situation, r.Expect)
		}
		if !xCite.MatchString(r.Rule) {
			t.Errorf("%s: rule %q is not a cite", id, r.Rule)
		}
		for _, e := range r.Env {
			if !xEnv[e] {
				t.Errorf("%s: env %q is not a typed retryable class", id, e)
			}
		}
		if len(r.Env) > 0 && r.Bound == "" {
			t.Errorf("%s: env %v without its bound", id, r.Env)
		}
		refusal := xExpectParam(r) != ""
		if refusal && r.proposed() && len(r.Codes) == 0 {
			t.Errorf("%s: a refusal row without codes", id)
		}
		if !refusal && len(r.Codes) > 0 {
			t.Errorf("%s: codes %v on a row whose class is %q", id, r.Codes, r.Expect)
		}
		covered := map[string]bool{}
		for _, k := range r.OutcomeRow {
			o, ok := outRows[k]
			if !ok {
				t.Errorf("%s: outcome_row %q names no outcomes.json row (action|path|code)", id, k)
				continue
			}
			if !slices.Contains(r.Codes, o.Code) || (!slices.Contains(r.Action, o.Action) && o.Action != "*") {
				t.Errorf("%s: outcome_row %q: code or action not the row's (%v %v)", id, k, r.Codes, r.Action)
			}
			if o.Outcome != r.Expect {
				t.Errorf("%s: outcome_row %q decides %s, the row expects %s", id, k, o.Outcome, r.Expect)
			}
			covered[o.Code] = true
		}
		for _, c := range r.Codes {
			if !covered[c] {
				t.Errorf("%s: code %q has no outcome_row", id, c)
			}
		}
	}
	if observeRows == 0 {
		t.Error("no observe.* rows")
	}
}

// xCheckOp checks one proposal (or one handler call) against the table:
// (a) it carries a proposed row of its action; (c) its expect param is the
// one the row gives, and a negative's row is a refusal.
func xCheckOp(rows map[string]xRow, where, action string, params map[string]string, negative string, seen map[string]int) error {
	if xFaultAction(action) {
		if params["expect_row"] != "" {
			return fmt.Errorf("%s: fault action %s carries row %q", where, action, params["expect_row"])
		}
		return nil
	}
	id := params["expect_row"]
	r, ok := rows[id]
	if !ok || !r.proposed() {
		return fmt.Errorf("%s: %s %v: expect_row %q names no proposed row", where, action, params, id)
	}
	seen[id]++
	if verb := strings.TrimPrefix(action, "v3_op_"); !slices.Contains(r.Action, verb) {
		return fmt.Errorf("%s: %s under row %s of %v", where, action, id, r.Action)
	}
	if params["expect"] != xExpectParam(r) {
		return fmt.Errorf("%s: %s %v: expect %q, row %s (%s) gives %q", where, action, params, params["expect"], id, r.Expect, xExpectParam(r))
	}
	if negative != "" && xExpectParam(r) == "" {
		return fmt.Errorf("%s: negative %q under row %s (%s)", where, negative, id, r.Expect)
	}
	return nil
}

// (a)+(c) over a small corpus: the generator driven against a product that
// follows its pages (seeds 1..4, and a run with spares), and full random
// runs over the fakes (a plain run, a fault run with in-operation faults and
// a store pause, a run with master outages), every handler call checked.
func TestExpectRowOnEveryProposal(t *testing.T) {
	rows := xRows(t)
	seen := map[string]int{}
	var errs []string
	add := func(err error) {
		if err != nil && len(errs) < 20 {
			errs = append(errs, err.Error())
		}
	}
	for seed := uint64(1); seed <= 4; seed++ {
		ops, g := run(t, GenConfig{Seed: seed, Ops: 300, Pool: pool(8), Blocks: 8, Negative: 0.2})
		for _, o := range ops {
			add(xCheckOp(rows, fmt.Sprintf("seed %d op %d", seed, o.No), o.Action, o.Params, o.Negative, seen))
		}
		for _, o := range g.m.Sweep() {
			add(xCheckOp(rows, fmt.Sprintf("seed %d sweep", seed), o.Action, o.Params, o.Negative, seen))
		}
	}
	ops, _ := run(t, GenConfig{Seed: 3, Ops: 300, Pool: pool(4), Spares: spareNames(40), Blocks: 8})
	for _, o := range ops {
		add(xCheckOp(rows, fmt.Sprintf("spares op %d", o.No), o.Action, o.Params, o.Negative, seen))
	}
	// Every limit: a run with a high negative share, and one that mostly
	// takes snapshots (ten live snapshots); and one that mostly takes and
	// deletes snapshots.
	for i, cfg := range []GenConfig{{Seed: 1, Ops: 4000, Pool: pool(120), Blocks: 8, Negative: 0.3},
		{Seed: 1, Ops: 400, Pool: pool(4), Blocks: 8, Negative: 0.3, Weights: map[string]int{"v3_op_create": 1, "v3_op_attach": 1, "v3_op_snapshot": 40}},
		// Snapshot deletes back to back: the pending-intent row.
		{Seed: 1, Ops: 400, Pool: pool(4), Blocks: 8, Weights: map[string]int{"v3_op_create": 1, "v3_op_attach": 1, "v3_op_snapshot": 20, "v3_op_snapshot_delete": 20}}} {
		ops, _ = run(t, cfg)
		for _, o := range ops {
			add(xCheckOp(rows, fmt.Sprintf("negatives %d op %d", i, o.No), o.Action, o.Params, o.Negative, seen))
		}
	}
	// A busy pending-intent delete (the history's code queue_full): its
	// looks at the holder's cleaning passes and its paced re-issue.
	{
		g, o := intentStart(t)
		clk := newClock(g)
		busy(g, "queue_full")
		add(xCheckOp(rows, "intent busy", o.Action, o.Params, o.Negative, seen))
		g.Learn(o, "unknown")
		passes := 0
		for i := 0; i < 60; i++ {
			x, ok := g.Next()
			if !ok {
				break
			}
			add(xCheckOp(rows, fmt.Sprintf("intent busy op %d", x.No), x.Action, x.Params, x.Negative, seen))
			g.Learn(x, settled(x))
			if x.Forced == "intent-pass" {
				passes++
				g.m.Observed(tr.HistoryRecord{Kind: tr.HistoryObserve, Verb: "maintenance", Volume: x.Volume,
					Result: map[string]any{"maintenance": map[string]any{"present": true, "passesOk": float64(passes)}}})
			}
			clk.advance(intentPassLookEvery)
		}
		if seen["observe.intent_pass"] == 0 {
			t.Error("the busy drive owed no look at the holder's cleaning passes")
		}
	}
	// Every handler call of a full run, the runner's own observations,
	// looks, sweeps and fault follow-ups included.
	calls := func(name string, install func(*testing.T), act tr.Action, vars ...string) {
		install(t)
		for n, inner := range genHandlers {
			n, inner := n, inner
			genHandlers[n] = func(ctx context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
				add(xCheckOp(rows, name, n, a.Params, "", seen))
				return inner(ctx, actx, a)
			}
		}
		actx, _ := genRunCtx(t)
		for i := 0; i+1 < len(vars); i += 2 {
			actx.Vars[vars[i]] = vars[i+1]
		}
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
	}
	plain := genAct("200")
	calls("run", func(t *testing.T) { (&fakeProduct{}).install(t) }, plain)
	calls("in-op faults", func(t *testing.T) { (&faultFake{opDelay: fakeOpDelay}).install(t) }, inOpAct("2"))
	outage := outageAct("200")
	calls("master outage", func(t *testing.T) { (&faultFake{}).install(t) }, outage)
	deps := genAct("1500")
	deps.Params["pool"] = strings.Join(pool(12), " ")
	calls("dependents", func(t *testing.T) { (&fakeProduct{dependents: true}).install(t) }, deps)
	for _, seed := range []string{"1", "2"} {
		cut := tr.Action{Action: "v3_gen_run", Node: "host", Params: map[string]string{"seed": seed, "ops": "80", "blocks": "8",
			"pool": "g1 g2 g3 g4 g5 g6", "fault_net_cut": "0.05", "fault_net_cut_host": "host0", "cut_volumes": "g1", "fault_restart_within": "4"}}
		calls("net cut", func(t *testing.T) { (&netCutProduct{}).install(t, time.Duration(genNetCut.servingSeconds)*time.Second) }, cut, cutSpecVar, "cut-x")
	}
	if len(errs) > 0 {
		t.Fatalf("%d or more proposals off the table:\n%s", len(errs), strings.Join(errs, "\n"))
	}
	var never []string
	for id, r := range rows {
		if r.proposed() && seen[id] == 0 {
			never = append(never, id)
		}
	}
	sort.Strings(never)
	if len(never) > 0 {
		t.Errorf("proposed rows no path of the corpus reached (a row nothing proposes is stale): %v", never)
	}
}

// (d) The row reaches the invoke args, at each place expect does: a declared
// operation (create), a declared device operation (read), and the frozen
// handler's bounded record (ops.go recordBounded).
func TestExpectRowReachesTheInvokeArgs(t *testing.T) {
	invokeArgs := func(r eqRun) map[string]any {
		for _, rec := range r.records {
			if rec.Kind == tr.HistoryInvoke {
				return rec.Args
			}
		}
		return nil
	}
	created := runEq(t, blockActions.Handler("v3_op_create"), eqCase{name: "create", params: map[string]string{"volume": "tgt", "expect_row": "create.fresh"},
		rules: []eqRule{{"v3ctl", []eqAnswer{{out: `{"outcome":"ok","volume":"tgt","layout_id":"` + eqLayout + `","store_ready":true,"call_ns":1}`}}}}}, false)
	if a := invokeArgs(created); created.err != nil || a["expect_row"] != "create.fresh" {
		t.Errorf("declared create: err %v, invoke args %v", created.err, a)
	}
	scan := eqRule{"subsysnqn", []eqAnswer{{out: scanOne}}}
	ok := []eqRule{scan, {"skip=", []eqAnswer{{out: strings.Repeat("ab", 32) + "\n"}}}}
	c := devCase{eqCase: eqCase{name: "read", params: map[string]string{"volume": "v1", "lbas": "7", "expect_row": "read.attached"}, rules: ok}}
	for name, h := range map[string]tr.ActionHandlerFunc{"declared read": blockActions.Handler("v3_op_read"), "frozen read (recordBounded)": v3OpReadFrozen} {
		r := runDev(t, h, c)
		if a := invokeArgs(r); r.err != nil || a["expect_row"] != "read.attached" {
			t.Errorf("%s: err %v, invoke args %v", name, r.err, a)
		}
	}
	// With expect too, both are recorded.
	c.params = map[string]string{"volume": "v1", "lbas": "7", "expect_row": "read.attached", "expect": "refused"}
	r := runDev(t, blockActions.Handler("v3_op_read"), c)
	if a := invokeArgs(r); r.err != nil || a["expect_row"] != "read.attached" || a["expect"] != "refused" {
		t.Errorf("declared read with expect: err %v, invoke args %v", r.err, a)
	}
}
