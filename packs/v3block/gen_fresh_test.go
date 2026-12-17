package v3block

// Fresh names: a committed delete is a permanent tombstone in the product
// (core/lifecycle/deletion_reservations.go:22-23: "committed: a delete
// passed its irreversible boundary. Permanent: the id is never created,
// placed, bound or assigned again"), so a fixed pool runs dry and a long
// run ends "pool exhausted" long before its budget. With spares (names the
// cluster spec declares up front, after the pool), the generator takes the
// next spare whenever a name leaves the run for good, so the names in play
// never shrink below the pool's size, and the run reaches its budget.

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// spareNames is n spare names in the run plan's form.
func spareNames(n int) []string {
	var out []string
	for i := 1; i <= n; i++ {
		out = append(out, fmt.Sprintf("f%03d", i))
	}
	return out
}

// lastCoverage is the run's gen_coverage record.
func lastCoverage(t *testing.T, recs []tr.HistoryRecord) tr.HistoryRecord {
	t.Helper()
	for i := len(recs) - 1; i >= 0; i-- {
		if recs[i].Verb == "gen_coverage" {
			return recs[i]
		}
	}
	t.Fatal("no gen_coverage record")
	return tr.HistoryRecord{}
}

// The red control and its green: a seeded run of 32 names, long enough to
// burn every one, ends "pool exhausted" with no spares; the same run with
// spares runs to its budget, takes spares only for names out of the run,
// and still probes "create a deleted name".
func TestGenRunWithSparesRunsToItsBudget(t *testing.T) {
	const ops = 3000
	t.Run("no spares: pool exhausted", func(t *testing.T) {
		f := &fakeProduct{}
		f.install(t)
		actx, p := genRunCtx(t)
		act := genAct(fmt.Sprint(ops))
		act.Params["pool"] = strings.Join(pool(32), " ")
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		cov := lastCoverage(t, records(t, p))
		if cov.Result["ended"] != "pool exhausted" || cov.Result["drawn"] == float64(ops) {
			t.Fatalf("ended %v after %v drawn: the control must exhaust 32 names before %d", cov.Result["ended"], cov.Result["drawn"], ops)
		}
	})
	t.Run("spares: the budget", func(t *testing.T) {
		f := &fakeProduct{}
		f.install(t)
		actx, p := genRunCtx(t)
		act := genAct(fmt.Sprint(ops))
		act.Params["pool"] = strings.Join(pool(32), " ")
		act.Params["spares"] = strings.Join(spareNames(400), " ")
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		recs := records(t, p)
		cov := lastCoverage(t, recs)
		if cov.Result["ended"] != "ops" || cov.Result["drawn"] != float64(ops) {
			t.Fatalf("ended %v after %v drawn, want ops after %d", cov.Result["ended"], cov.Result["drawn"], ops)
		}
		hs, _ := recs[0].Result["spares"].([]any)
		if recs[0].Verb != "gen_header" || len(hs) != 400 || hs[0] != "f001" {
			t.Fatalf("the header does not record the spares: %v", recs[0].Result["spares"])
		}
		// A spare is used, and "create a deleted name" is still probed
		// after the first spare came into play.
		firstSpare, probed := -1, false
		for i, r := range recs {
			if r.Kind == tr.HistoryInvoke && r.Verb == "create" && strings.HasPrefix(r.Volume, "f") && firstSpare < 0 {
				firstSpare = i
			}
			if firstSpare >= 0 && r.Verb == "gen_step" && r.Result["negative"] == limCreateDeleted {
				probed = true
			}
		}
		if firstSpare < 0 || !probed {
			t.Fatalf("first spare created at record %d; create-a-deleted-name probed after it: %v", firstSpare, probed)
		}
	})
}

// The spares' holders are named by their place in the cluster spec
// ("blockvolume:<k>"), so the spec must list the pool, then the spares, in
// order; a run whose spec says otherwise is refused before any operation.
func TestGenRunRefusesASpecOutOfThePoolAndSparesOrder(t *testing.T) {
	for _, order := range []string{"g2 g1 f001 f002 sv", "g1 g2 sv f001 f002", "g1 g2 f002 f001", "g1 g2 f001"} {
		f := &fakeProduct{}
		f.install(t)
		actx, _ := genRunCtx(t)
		actx.Vars[specOrderVar] = order
		act := genAct("20")
		act.Params["pool"], act.Params["spares"] = "g1 g2", "f001 f002"
		if _, err := v3GenRun(context.Background(), actx, act); err == nil || !strings.Contains(err.Error(), "cluster spec") {
			t.Errorf("spec %q: err %v, want a refusal naming the cluster spec", order, err)
		}
		if len(f.calls) != 0 {
			t.Errorf("spec %q: %d operations ran", order, len(f.calls))
		}
	}
	f := &fakeProduct{}
	f.install(t)
	actx, _ := genRunCtx(t)
	actx.Vars[specOrderVar] = "g1 g2 f001 f002 sv"
	act := genAct("20")
	act.Params["pool"], act.Params["spares"] = "g1 g2", "f001 f002"
	if _, err := v3GenRun(context.Background(), actx, act); err != nil {
		t.Fatalf("the pool, the spares, then the session's volume: %v", err)
	}
}

// v3_run_plan declares the spares: spares (a count) names spare_volumes
// f001.. (three digits), sizes the block and the listeners for the volumes
// and the spares together, and refuses a spare that is already a volume
// and a count the block cannot hold.
func TestRunPlanDeclaresSpares(t *testing.T) {
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	act := tr.Action{Action: "v3_run_plan", Params: map[string]string{"port_base": "21000", "run_tag": "s1", "volumes": "v01 v02 sv", "spares": "3"}}
	if _, err := v3RunPlan(context.Background(), actx, act); err != nil {
		t.Fatal(err)
	}
	if actx.Vars["spare_volumes"] != "f001 f002 f003" {
		t.Fatalf("spare_volumes %q", actx.Vars["spare_volumes"])
	}
	if n := len(strings.Fields(actx.Vars["listeners"])); n != 7+6*8 {
		t.Fatalf("%d listeners, want %d (3 volumes and 3 spares)", n, 7+6*8)
	}
	vs, err := specVolumes(strings.Fields("v01 v02 "+actx.Vars["spare_volumes"]+" sv"), 21000, actx.Vars["nqn_prefix"])
	if err != nil {
		t.Fatal(err)
	}
	ls := strings.Fields(actx.Vars["listeners"])
	for _, v := range vs {
		for _, h := range v.Hosts {
			for _, a := range []string{h.Data, h.Ctrl, h.Status, h.NVMe} {
				if !slices.Contains(ls, "-/127.0.0.1/"+portOf(a)) {
					t.Fatalf("%s's %s is not a listener", v.Name, a)
				}
			}
		}
	}
	for _, bad := range []map[string]string{
		{"volumes": "v01 f002", "spares": "3"},
		{"volumes": "v01 sv", "spares": "998"},
		{"volumes": "v01 sv", "spares": "-1"},
		{"volumes": "v01 sv", "spares": "x"},
	} {
		actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		act := tr.Action{Action: "v3_run_plan", Params: map[string]string{"port_base": "21000", "run_tag": "s1", "volumes": bad["volumes"], "spares": bad["spares"]}}
		if _, err := v3RunPlan(context.Background(), actx, act); err == nil {
			t.Errorf("%v: accepted", bad)
		}
	}
	// No spares: no var, the plan as before.
	actx = &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	act.Params["spares"] = ""
	if _, err := v3RunPlan(context.Background(), actx, act); err != nil || actx.Vars["spare_volumes"] != "" {
		t.Fatalf("no spares: err %v, spare_volumes %q", err, actx.Vars["spare_volumes"])
	}
}

// The soak declares its spares in the run plan and the cluster spec (after
// the pool, before the session's volume), hands them to the generator, and
// keeps the sampler on the pool and the session's volume; the plan holds
// the pool, the spares and the session's volume.
func TestSoak24hDeclaresItsSpares(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]tr.Action{}
	var preflight tr.Action
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action != "exec" {
				by[a.Action] = a
			} else if strings.Contains(a.Params["cmd"], " preflight ") {
				preflight = a
			}
		}
	}
	for _, c := range []struct{ action, param, want string }{
		{"v3_run_plan", "volumes", "{{ gen_pool }} {{ session_volume }} {{ load_volume }}"},
		{"v3_run_plan", "spares", "{{ gen_spares }}"},
		{"v3_op_spec", "volumes", "{{ gen_pool }} {{ spare_volumes }} {{ session_volume }} {{ load_volume }}"},
		{"v3_gen_run", "pool", "{{ gen_pool }}"},
		{"v3_gen_run", "spares", "{{ spare_volumes }}"},
		{"v3_sample_resources", "volumes", "{{ gen_pool }} {{ session_volume }} {{ load_volume }}"},
	} {
		if got := by[c.action].Params[c.param]; got != c.want {
			t.Errorf("%s %s = %q, want %q", c.action, c.param, got, c.want)
		}
	}
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	vols := s.Env["gen_pool"] + " " + s.Env["session_volume"] + " " + s.Env["load_volume"]
	act := tr.Action{Action: "v3_run_plan", Params: map[string]string{"port_base": s.Env["port_base"], "run_tag": "s1", "volumes": vols, "spares": s.Env["gen_spares"]}}
	if _, err := v3RunPlan(context.Background(), actx, act); err != nil {
		t.Fatalf("the soak's plan: %v", err)
	}
	// The declared set stays small: a blockmaster restart reads every
	// declared volume before it serves (about 34 ms each), so the cluster
	// spec (v3_op_spec: the pool, the spares, the session's and the load's
	// volumes) holds at most 153: with the gen_spares spares the names
	// budget needs once a dependent snapshot delete's unknown answer takes
	// its volume out (119), about 5.2 s a restart.
	spares := len(strings.Fields(actx.Vars["spare_volumes"]))
	if want := soakSpares(t); spares != want {
		t.Errorf("the plan made %d spares, want gen_spares %d", spares, want)
	}
	if n := len(strings.Fields(vols)) + spares; n > 153 || spares < 100 {
		t.Errorf("%d declared volumes (%d spares): want at most 153, with at least 100 spares", n, spares)
	}
	// One bind test per listener (8 a volume and the run's 7).
	if d, err := time.ParseDuration(preflight.Timeout); err != nil || d < 5*time.Minute {
		t.Errorf("preflight timeout %q for %d listeners", preflight.Timeout, len(strings.Fields(actx.Vars["listeners"])))
	}
}

// runSpares drives a generator with spares against the product of run
// (gen_test.go) and returns the proposals and, for each, the names in play
// after it was learnt (not out of the run for good) and the order's length.
func runSpares(t *testing.T, cfg GenConfig) ([]GenOp, []int, []int, *Generator) {
	t.Helper()
	g, err := NewGenerator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var ops []GenOp
	var live, order []int
	for {
		o, ok := g.Next()
		if !ok {
			break
		}
		ops = append(ops, o)
		g.Learn(o, answer(o))
		if o.Action == "v3_op_observe" {
			g.m.Observed(leaseRec(o.Volume, "expired"))
		}
		n := 0
		for _, name := range g.m.order {
			if !outForGood(g.m.vols[name].state) {
				n++
			}
		}
		live, order = append(live, n), append(order, len(g.m.order))
	}
	return ops, live, order, g
}

// The model's side: the same seed replays the same run; a spare comes in
// only when a name leaves the run for good, in the spares' order, last in
// the order (its place in the cluster spec); the names in play never fall
// below the pool's size while a spare is left; and everything before the
// first name leaves is the run without spares (refill draws nothing).
func TestFreshNamesKeepThePoolAndTheSeed(t *testing.T) {
	cfg := GenConfig{Seed: 7, Ops: 4000, Pool: pool(32), Blocks: 16, Spares: spareNames(300)}
	ops, live, order, g := runSpares(t, cfg)
	again, _, _, _ := runSpares(t, cfg)
	if !reflect.DeepEqual(ops, again) {
		t.Fatal("the same seed and spares proposed another run")
	}
	if g.Ended() != "ops" {
		t.Fatalf("ended %q after %d proposals", g.Ended(), len(ops))
	}
	if want := append(pool(32), spareNames(300)[:g.m.nextSpare]...); !slices.Equal(g.m.order, want) {
		t.Fatalf("order %v, want the pool then the spares taken", g.m.order)
	}
	if g.m.nextSpare < 50 {
		t.Fatalf("%d spares taken: the run does not exercise them", g.m.nextSpare)
	}
	for i, n := range live {
		if n < 32 && order[i]-32 < 300 {
			t.Fatalf("after proposal %d: %d names in play with spares left", i, n)
		}
	}
	base := cfg
	base.Spares = nil
	plain, _, _, _ := runSpares(t, base)
	first := slices.IndexFunc(order, func(n int) bool { return n > 32 })
	if first < 0 || !reflect.DeepEqual(plain[:first+1], ops[:first+1]) {
		t.Fatalf("the run differs from the run without spares before its first spare (proposal %d)", first)
	}
	// Spares taken are counted in coverage.
	notes := g.m.Notes()
	if len(notes) == 0 || notes[len(notes)-1] != fmt.Sprintf("fresh names: %d of 300 spares taken, for names out of the run for good", g.m.nextSpare) {
		t.Fatalf("notes %v", notes)
	}
	// Without spares the model notes nothing of them.
	if _, g := run(t, base); slices.ContainsFunc(g.m.Notes(), func(s string) bool { return strings.HasPrefix(s, "fresh names") }) {
		t.Fatal("a run without spares notes fresh names")
	}
}

// "create a deleted name" stays a negative on purpose, but with spares only
// on the pool's size of names deleted last: one per deleted name would
// crowd out every other limit as the names deleted grow.
func TestCreateDeletedProbesOnlyTheLatestDeleted(t *testing.T) {
	cfg := GenConfig{Seed: 7, Ops: 4000, Pool: pool(4), Blocks: 16, Spares: spareNames(600)}
	g, err := NewGenerator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	maxOffered, probes := 0, 0
	for {
		o, ok := g.Next()
		if !ok {
			break
		}
		if o.Negative == limCreateDeleted {
			probes++
			if !slices.Contains(g.m.deleted[max(0, len(g.m.deleted)-4):], o.Volume) {
				t.Fatalf("create of %s, not one of the 4 deleted last %v", o.Volume, g.m.deleted[max(0, len(g.m.deleted)-4):])
			}
		}
		g.Learn(o, answer(o))
		if o.Action == "v3_op_observe" {
			g.m.Observed(leaseRec(o.Volume, "expired"))
		}
		n := 0
		for _, c := range g.m.Negatives() {
			n += btoi(c.Negative == limCreateDeleted)
		}
		maxOffered = max(maxOffered, n)
	}
	if len(g.m.deleted) <= 8 || probes == 0 || maxOffered > 4 {
		t.Fatalf("%d deleted, %d probes, at most %d offered at once (want at most 4)", len(g.m.deleted), probes, maxOffered)
	}
}

// A fault run with spares draws its schedule as before (the schedule
// record is the run without spares'), and its holder faults name the
// spares by their place in the spec.
func TestFreshNamesKeepTheFaultSchedule(t *testing.T) {
	sched := func(spares string) (map[string]any, []tr.HistoryRecord) {
		f := &faultFake{settle: "not_held"} // a product whose observations place an unsettled volume
		f.install(t)
		actx, p := genRunCtx(t)
		act := faultAct("600", "0.05")
		act.Params["pool"] = strings.Join(pool(8), " ")
		act.Params["spares"] = spares
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		recs := records(t, p)
		if recs[1].Verb != "fault_schedule" {
			t.Fatalf("record 1 %s", recs[1].Verb)
		}
		return recs[1].Result, recs
	}
	plain, _ := sched("")
	with, recs := sched(strings.Join(spareNames(300), " "))
	if !reflect.DeepEqual(plain, with) {
		t.Fatal("the spares changed the fault schedule")
	}
	if cov := lastCoverage(t, recs); cov.Result["ended"] != "ops" {
		t.Fatalf("the fault run with spares ended %v", cov.Result["ended"])
	}
	// A holder fault names the k-th spec volume; the spec lists the pool,
	// then the spares, and so does the model's order (the test above), so
	// a kill of a spare's holder names its place among the spares.
	for _, r := range recs {
		if p, ok := r.Result["process"].(string); ok && strings.HasPrefix(p, "blockvolume:") {
			k, err := strconv.Atoi(strings.TrimPrefix(p, "blockvolume:"))
			if err != nil || k < 0 || k >= 8+300 {
				t.Fatalf("holder %s outside the pool and the spares", p)
			}
		}
	}
}

// A spare that is not a volume name, repeated, or a pool name is refused.
func TestGeneratorRefusesBadSpares(t *testing.T) {
	for name, spares := range map[string][]string{
		"a pool name": {"f001", "g2"},
		"repeated":    {"f001", "f001"},
		"not a name":  {"F001"},
		"empty":       {""},
	} {
		if _, err := NewGenerator(GenConfig{Ops: 5, Pool: pool(2), Blocks: 4, Spares: spares}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The generator records which name holds which pool slot (gen_slot): one
// per pool name before the first operation, then one each time a spare
// takes a slot, before the first operation on that spare, naming the
// occupant it replaces (out of the run for good by then). The sampler's
// reading of them (slotMap) gives each slot one current occupant. A run
// without spares records none.
func TestGenRunRecordsWhichNameHoldsEachSlot(t *testing.T) {
	run := func(spares string) string {
		f := &fakeProduct{}
		f.install(t)
		actx, p := genRunCtx(t)
		act := genAct("1500")
		act.Params["pool"] = strings.Join(pool(8), " ")
		act.Params["spares"] = spares
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		return p
	}
	p := run(strings.Join(spareNames(300), " "))
	recs := records(t, p)
	occupant := map[int]string{}
	firstStep := map[string]int{}
	slotAt := map[string]int{}
	gone := map[string]bool{}
	for i, r := range recs {
		switch r.Verb {
		case "gen_step":
			if _, ok := firstStep[r.Volume]; !ok {
				firstStep[r.Volume] = i
			}
		case "gen_slot":
			k, name := int(r.Result["slot"].(float64)), r.Result["name"].(string)
			slotAt[name] = i
			if rep, ok := r.Result["replaces"].(string); ok {
				if occupant[k] != rep || gone[rep] {
					t.Fatalf("record %d: %s replaces %s in slot %d, held by %s", i, name, rep, k, occupant[k])
				}
				if s := r.Result["replaced_state"]; !outForGood(fmt.Sprint(s)) {
					t.Fatalf("record %d: %s replaced while %v", i, rep, s)
				}
				gone[rep] = true
			} else if _, seen := occupant[k]; seen || len(firstStep) > 0 {
				t.Fatalf("record %d: a start record for slot %d after the run began", i, k)
			}
			occupant[k] = name
		}
	}
	if len(slotAt) < 8+20 {
		t.Fatalf("%d names held a slot: the run took few spares", len(slotAt))
	}
	for name, at := range slotAt {
		if fs, ok := firstStep[name]; ok && fs < at {
			t.Fatalf("%s's first gen_step (record %d) precedes its gen_slot (record %d)", name, fs, at)
		}
	}
	for n := range firstStep {
		if _, ok := slotAt[n]; !ok && n != "" {
			t.Fatalf("an operation on %s, which never held a slot", n)
		}
	}
	m := newSlotMap()
	if err := m.poll(p); err != nil {
		t.Fatal(err)
	}
	cur, slotOf := m.current(pool(8))
	if len(cur) != 8 || len(slotOf) != 8 {
		t.Fatalf("the sampler's reading: %v %v", cur, slotOf)
	}
	for k, n := range occupant {
		if slotOf[n] != k {
			t.Fatalf("slot %d: the sampler reads %v, the records %s", k, cur, n)
		}
	}
	if strings.Contains(fmt.Sprint(records(t, run(""))), "gen_slot") {
		t.Fatal("a run without spares records gen_slot")
	}
}

// rc4cOpsPerHour is the real speed the rc4c soak run showed on the default
// mix: 1679 operations in 47 minutes.
const rc4cOpsPerHour = 1679 * 60.0 / 47

// The soak's predicted spare use over its whole envelope: whatever the
// speed, the run proposes at most gen_ops drawn operations, and by then it
// loses at most 75% of the spares, for each of five seeds (a seeded dry run
// of the soak's generator from soak-24h.yaml, no faults, the fake product
// of run); the spares last to gen_ops. gen_ops is at least 1.25 times the
// count of 24 h at the speed soak 2 measured (ops_per_hour), so the
// planned duration (the session's 24 h) ends the generator at that speed;
// at the faster rc4c speed the count ends it first (the yaml says when).
// The fake loses names faster than the product did, so this is a bound
// from above.
func TestSoak24hPredictedSpareUse(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	var gen tr.Action
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action == "v3_gen_run" {
				gen = a
			}
		}
	}
	env := func(v string) string {
		if k, ok := strings.CutPrefix(v, "{{ "); ok {
			return s.Env[strings.TrimSuffix(k, " }}")]
		}
		return v
	}
	c, err := randomrun.ParseConfig("v3_gen_run", func(k string) string { return env(gen.Params[k]) })
	if err != nil {
		t.Fatal(err)
	}
	blocks, _ := strconv.Atoi(env(gen.Params["blocks"]))
	spares, _ := strconv.Atoi(s.Env["gen_spares"])
	limit := spares * 3 / 4
	if gen.Params["gen_seconds"] != "{{ gen_seconds }}" || s.Env["gen_seconds"] != s.Env["plan_seconds"] {
		t.Errorf("v3_gen_run gen_seconds %q (env %q), want {{ gen_seconds }} = plan_seconds %q", gen.Params["gen_seconds"], s.Env["gen_seconds"], s.Env["plan_seconds"])
	}
	measured, _ := strconv.ParseFloat(s.Env["ops_per_hour"], 64)
	day := measured * float64(c.PlanSeconds) / 3600
	t.Logf("24 h at the measured %g an hour: %.0f operations; gen_ops %d", measured, day, c.Ops)
	if float64(c.Ops) < 1.25*day {
		t.Errorf("gen_ops %d: below 1.25 x the 24 h count at the measured speed (%.0f): the count would end the generator first", c.Ops, day)
	}
	for seed := uint64(1); seed <= 5; seed++ {
		_, _, _, g := runSpares(t, GenConfig{Seed: seed, Ops: c.Ops, Pool: c.Pool, Blocks: blocks, Negative: c.Negative, Weights: c.Weights,
			Spares: spareNames(spares)})
		lost := len(g.m.gone)
		t.Logf("seed %d: %d names lost by gen_ops (%d spares taken), ended %q", seed, lost, g.m.nextSpare, g.Ended())
		if lost > limit {
			t.Errorf("seed %d: %d names lost by gen_ops (limit %d, 75%% of %d spares)", seed, lost, limit, spares)
		}
		if g.Ended() != "ops" || g.m.nextSpare >= spares {
			t.Errorf("seed %d: the spares ran out before gen_ops (%d of %d taken, ended %q)", seed, g.m.nextSpare, spares, g.Ended())
		}
	}
}

// rateRun is a dry run of the generator with mix w (no faults, the fake
// product of run, spares enough never to run out) until its operations'
// costs sum to hours modeled hours: the drawn operations and the moves
// (drawn or forced, not negative) per modeled hour, and the names lost.
func rateRun(t *testing.T, seed uint64, w map[string]int, hours float64) (opsPerH, movesPerH float64, lost int) {
	t.Helper()
	cost := map[string]float64{}
	for _, o := range genTable.Operations {
		cost[o.Action] = o.Cost
	}
	g, err := NewGenerator(GenConfig{Seed: seed, Ops: 1 << 30, Pool: pool(32), Blocks: 16, Weights: w, Spares: spareNames(999 - 33)})
	if err != nil {
		t.Fatal(err)
	}
	spent, moves := 0.0, 0
	for spent < hours*3600 {
		o, ok := g.Next()
		if !ok {
			t.Fatalf("seed %d: ended %q after %.1f modeled hours", seed, g.Ended(), spent/3600)
		}
		spent += cost[o.Action]
		if o.Action == "v3_op_move" && o.Negative == "" {
			moves++
		}
		g.Learn(o, answer(o))
		if o.Action == "v3_op_observe" {
			g.m.Observed(leaseRec(o.Volume, "expired"))
		}
	}
	h := spent / 3600
	return float64(g.Coverage()["drawn"].(int)) / h, float64(moves) / h, len(g.m.gone)
}

// soakOpsPerHour is the speed soak 2 measured on the soak's mix
// (soak-24h.yaml ops_per_hour).
func soakOpsPerHour(t *testing.T) float64 {
	t.Helper()
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	v, err := strconv.ParseFloat(s.Env["ops_per_hour"], 64)
	if err != nil || v <= 0 {
		t.Fatalf("ops_per_hour %q", s.Env["ops_per_hour"])
	}
	return v
}

// soakGenRunConfig is the soak's v3_gen_run config, from soak-24h.yaml.
func soakGenRunConfig(t *testing.T) randomrun.Config {
	t.Helper()
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	var gen tr.Action
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if a.Action == "v3_gen_run" {
				gen = a
			}
		}
	}
	c, err := randomrun.ParseConfig("v3_gen_run", func(k string) string {
		v := gen.Params[k]
		if n, ok := strings.CutPrefix(v, "{{ "); ok {
			return s.Env[strings.TrimSuffix(n, " }}")]
		}
		return v
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// soakSpares is the soak's gen_spares: the spare names its run plan makes.
func soakSpares(t *testing.T) int {
	t.Helper()
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(s.Env["gen_spares"])
	if err != nil || n <= 0 {
		t.Fatalf("soak gen_spares %q", s.Env["gen_spares"])
	}
	return n
}

// faultLoad is a fault run's schedule played over a dry run's operation
// stream: the generator with its fault config (NewGenerator draws the
// schedule as the run does: kills with their restart intervals, no kill
// inside one, master outages outside every kill's interval, in-operation
// faults first), its proposals (drawn and forced: a scheduled event fires
// after the proposal its after_op names) learnt from the fake product of
// run, each taking its cost as modeled time, until hours modeled hours.
// A scheduled kill counts when it has a target then (KillTarget: a
// holder serving), a master outage when a volume serves (the run skips it
// otherwise). The kills do not change the dry run's stream.
type faultLoadResult struct {
	hours           float64 // modeled hours run
	drawn           int
	kills, outages  int
	lastHour        int // kills and outages in the last modeled hour of the window
	proposals       int // the last proposal's number
	scheduleReaches int // the last scheduled ordinary kill's or outage's after_op
}

func faultLoad(t *testing.T, cfg GenConfig, hours float64, maxProposals ...int) faultLoadResult {
	t.Helper()
	cost := map[string]float64{}
	for _, o := range genTable.Operations {
		cost[o.Action] = o.Cost
	}
	g, err := NewGenerator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ev := g.Schedule().Events
	var r faultLoadResult
	for _, e := range ev {
		if e.Action == randomrun.FaultKill || e.Action == randomrun.FaultMasterOutage {
			r.scheduleReaches = max(r.scheduleReaches, e.AfterOp)
		}
	}
	spent, i := 0.0, 0
	for spent < hours*3600 {
		o, ok := g.Next()
		if !ok || (len(maxProposals) > 0 && o.No > maxProposals[0]) {
			break
		}
		spent += cost[o.Action]
		r.drawn += btoi(o.Forced == "")
		r.proposals = o.No
		g.Learn(o, answer(o))
		if o.Action == "v3_op_observe" {
			g.m.Observed(leaseRec(o.Volume, "expired"))
		}
		for ; i < len(ev) && ev[i].AfterOp <= o.No; i++ {
			fired := false
			switch ev[i].Action {
			case randomrun.FaultKill:
				_, fired = g.m.KillTarget(ev[i].Process)
				r.kills += btoi(fired)
			case randomrun.FaultMasterOutage:
				for _, v := range g.m.vols {
					fired = fired || v.state == stServing
				}
				r.outages += btoi(fired)
			}
			if fired && (spent >= (hours-1)*3600 || (len(maxProposals) > 0 && o.No > maxProposals[0]-maxProposals[0]/24)) {
				r.lastHour++ // in the last modeled hour, or the last 24th of a window of proposals
			}
		}
	}
	r.hours = spent / 3600
	return r
}

// The soak's fault load per hour stays the rc4c run's (the default mix,
// faults 0.05, fault_master_outage 0.02, gen_ops 41000), measured on the
// real schedule (review round 2 P2-5): faultLoad for three seeds, the
// default mix over its run, the soak's (its pool, spares, count, mix and
// fault config from soak-24h.yaml) over the operations 24 h makes at the
// speed soak 2 measured (ops_per_hour). Holder kills and master outages
// per modeled hour within 0.9 to 1.1 of the default's; the soak's schedule
// reaches the end of those 24 h, with faults in their last 24th; moves per
// hour at least 0.6 of the default's (rateRun).
func TestSoak24hKeepsTheFaultLoadPerHour(t *testing.T) {
	c := soakGenRunConfig(t)
	conf := func(seed uint64, w map[string]int, faults, outage float64, ops, spares int) GenConfig {
		return GenConfig{Seed: seed, Ops: ops, Pool: c.Pool, Blocks: 16, Negative: c.Negative, Weights: w, Spares: spareNames(spares),
			Faults: faults, FaultProcesses: c.FaultProcesses, RestartWithin: c.RestartWithin, MasterOutage: outage, InOp: c.InOp, StoreBound: c.StoreBound}
	}
	var dK, dO, sK, sO, dMoves, sMoves, scale float64
	for seed := uint64(1); seed <= 3; seed++ {
		d := faultLoad(t, conf(seed, nil, 0.05, 0.02, 41000, 999-33), 1e9)
		// 24 h at the rc4c run's speed, in this seed's modeled hours.
		// 24 h at the speed soak 2 measured on this mix, in modeled hours:
		// the operations it makes of 24 h at this seed's modeled rate.
		s := faultLoad(t, conf(seed, c.Weights, c.Faults, c.MasterOutage, c.Ops, soakSpares(t)), 1e9, int(soakOpsPerHour(t)*24))
		day := s.hours
		t.Logf("seed %d: default %.1f modeled h: kills %.2f, outages %.2f an hour; soak %.1f modeled h (24 h at the measured speed): kills %.2f, outages %.2f an hour, %d in its last hour; proposals %d, schedule to %d",
			seed, d.hours, float64(d.kills)/d.hours, float64(d.outages)/d.hours, s.hours, float64(s.kills)/s.hours, float64(s.outages)/s.hours, s.lastHour, s.proposals, s.scheduleReaches)
		if s.scheduleReaches < s.proposals || s.lastHour == 0 {
			t.Errorf("seed %d: the soak's schedule has no runway through 24 h: %.1f of %.1f modeled hours, schedule to %d, proposals %d, %d faults in the last hour",
				seed, s.hours, day, s.scheduleReaches, s.proposals, s.lastHour)
		}
		scale += rc4cOpsPerHour / (float64(d.drawn) / d.hours) / 3 // modeled hours per real hour at the rc4c speed
		dK, dO = dK+float64(d.kills)/d.hours/3, dO+float64(d.outages)/d.hours/3
		sK, sO = sK+float64(s.kills)/s.hours/3, sO+float64(s.outages)/s.hours/3
		_, m, _ := rateRun(t, seed, nil, 20)
		dMoves += m / 3
		_, m, _ = rateRun(t, seed, c.Weights, 62)
		sMoves += m / 3
	}
	t.Logf("per modeled hour: kills %.2f -> %.2f (%.2f), outages %.2f -> %.2f (%.2f), moves %.2f -> %.2f; per real hour at the rc4c speed (x%.2f): kills %.0f -> %.0f, outages %.0f -> %.0f",
		dK, sK, sK/dK, dO, sO, sO/dO, dMoves, sMoves, scale, dK*scale, sK*scale, dO*scale, sO*scale)
	for _, x := range []struct {
		what      string
		def, soak float64
	}{{"holder kills", dK, sK}, {"master outages", dO, sO}} {
		if r := x.soak / x.def; r < 0.9 || r > 1.1 {
			t.Errorf("%s per hour on the real schedule: %.2f of the default mix's (want 0.9 to 1.1)", x.what, r)
		}
	}
	if r := sMoves / dMoves; r < 0.6 {
		t.Errorf("moves per hour: %.2f of the default mix's (want at least 0.6)", r)
	}
}
