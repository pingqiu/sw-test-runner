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
		{"v3_run_plan", "volumes", "{{ gen_pool }} {{ session_volume }}"},
		{"v3_run_plan", "spares", "{{ gen_spares }}"},
		{"v3_op_spec", "volumes", "{{ gen_pool }} {{ spare_volumes }} {{ session_volume }}"},
		{"v3_gen_run", "pool", "{{ gen_pool }}"},
		{"v3_gen_run", "spares", "{{ spare_volumes }}"},
		{"v3_sample_resources", "volumes", "{{ gen_pool }} {{ session_volume }}"},
	} {
		if got := by[c.action].Params[c.param]; got != c.want {
			t.Errorf("%s %s = %q, want %q", c.action, c.param, got, c.want)
		}
	}
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	vols := s.Env["gen_pool"] + " " + s.Env["session_volume"]
	act := tr.Action{Action: "v3_run_plan", Params: map[string]string{"port_base": s.Env["port_base"], "run_tag": "s1", "volumes": vols, "spares": s.Env["gen_spares"]}}
	if _, err := v3RunPlan(context.Background(), actx, act); err != nil {
		t.Fatalf("the soak's plan: %v", err)
	}
	// The declared set stays small: a blockmaster restart reads every
	// declared volume before it serves (about 34 ms each), so the cluster
	// spec holds at most 150 (the pool, the spares, the session's volume).
	spares := len(strings.Fields(actx.Vars["spare_volumes"]))
	if n := len(strings.Fields(vols)) + spares; n > 150 || spares < 100 {
		t.Errorf("%d declared volumes (%d spares): want at most 150, with at least 100 spares", n, spares)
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

// The soak's predicted spare use at the product's real speed: the count
// the soak's mix reaches in 24 h at the rc4c run's speed (its drawn
// operations per modeled hour, times the real hours the rc4c run made of a
// modeled one on the default mix) loses at most 75% of the spares, for
// each of five seeds (a seeded dry run of the soak's generator from
// soak-24h.yaml, no faults, the fake product of run). gen_ops is at least
// 1.25 times that count, so the planned duration (the session's 24 h)
// ends the generator even at that speed, and the spares last to gen_ops.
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
	var dOps, sOps float64
	for seed := uint64(1); seed <= 3; seed++ {
		o, _, _ := rateRun(t, seed, nil, 20)
		dOps += o / 3
		o, _, _ = rateRun(t, seed, c.Weights, 62)
		sOps += o / 3
	}
	day := int(sOps * rc4cOpsPerHour / dOps * 24)
	t.Logf("the soak's mix at the rc4c speed: %.0f drawn an hour, %d in 24 h; gen_ops %d", sOps*rc4cOpsPerHour/dOps, day, c.Ops)
	if float64(c.Ops) < 1.25*float64(day) {
		t.Errorf("gen_ops %d: below 1.25 x the 24 h count at the rc4c speed (%d): the count would end the generator first", c.Ops, day)
	}
	for seed := uint64(1); seed <= 5; seed++ {
		g, err := NewGenerator(GenConfig{Seed: seed, Ops: c.Ops, Pool: c.Pool, Blocks: blocks, Negative: c.Negative, Weights: c.Weights,
			Spares: spareNames(spares)})
		if err != nil {
			t.Fatal(err)
		}
		atDay, drawn := -1, 0 // drawn: the drawn operations proposed so far
		for {
			o, ok := g.Next()
			if !ok {
				break
			}
			drawn += btoi(o.Forced == "")
			g.Learn(o, answer(o))
			if o.Action == "v3_op_observe" {
				g.m.Observed(leaseRec(o.Volume, "expired"))
			}
			if atDay < 0 && drawn >= day {
				atDay = len(g.m.gone)
			}
		}
		lost := len(g.m.gone)
		t.Logf("seed %d: %d names lost by hour 24 (%d drawn), %d by gen_ops (%d spares taken), ended %q", seed, atDay, day, lost, g.m.nextSpare, g.Ended())
		if atDay < 0 || atDay > limit {
			t.Errorf("seed %d: %d names lost by hour 24 (limit %d, 75%% of %d spares)", seed, atDay, limit, spares)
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

// The soak's fault load per hour stays as the default mix's (the rc4c
// run's mix): the holder kills and master outages are drawn per operation
// (faults, fault_master_outage), so a mix that draws more operations an
// hour scales those rates down by the same ratio, and the moves an hour
// stay near the default's. Measured in modeled hours (the operations'
// costs) by dry runs of three seeds: the default mix over 20 modeled
// hours, the soak's over 62 (the 24 h the rc4c run's speed makes of them).
func TestSoak24hKeepsTheFaultLoadPerHour(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	c, err := randomrun.ParseConfig("v3_gen_run", func(k string) string {
		for _, ph := range s.Phases {
			for _, a := range ph.Actions {
				if a.Action == "v3_gen_run" {
					v := a.Params[k]
					if n, ok := strings.CutPrefix(v, "{{ "); ok {
						return s.Env[strings.TrimSuffix(n, " }}")]
					}
					return v
				}
			}
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	var dOps, dMoves, sOps, sMoves float64
	for seed := uint64(1); seed <= 3; seed++ {
		o, m, _ := rateRun(t, seed, nil, 20)
		dOps, dMoves = dOps+o/3, dMoves+m/3
		o, m, _ = rateRun(t, seed, c.Weights, 62)
		sOps, sMoves = sOps+o/3, sMoves+m/3
	}
	t.Logf("drawn per modeled hour: default %.0f, soak %.0f; moves per modeled hour: default %.2f, soak %.2f; kills per modeled hour %.1f -> %.1f, outages %.1f -> %.1f",
		dOps, sOps, dMoves, sMoves, 0.05*dOps, c.Faults*sOps, 0.02*dOps, c.MasterOutage*sOps)
	for _, x := range []struct {
		what      string
		def, soak float64
	}{{"holder kills", 0.05 * dOps, c.Faults * sOps}, {"master outages", 0.02 * dOps, c.MasterOutage * sOps}} {
		if r := x.soak / x.def; r < 0.85 || r > 1.15 {
			t.Errorf("%s per hour: %.2f of the default mix's (want 0.85 to 1.15)", x.what, r)
		}
	}
	if r := sMoves / dMoves; r < 0.6 {
		t.Errorf("moves per hour: %.2f of the default mix's (want at least 0.6)", r)
	}
}
