package v3block

import (
	"context"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// The block product's net_cut event: the cut and the uncut drive the same
// typed actions a scenario drives (v3_op_fault_apply_net and
// v3_op_fault_restore_net), the cut's bounds from the product's facts: the
// span bound is the documented guest connect's ctrl_loss_tmo (180 s)
// minus the heal's wait (checks.json recovery regrant 65 + start_wait 30),
// the barrier the regrant, the fail-safe above both (m0-own.sh cut).
func TestBlockNetCutDrivesTheCutActions(t *testing.T) {
	m := &blockModel{}
	span, ok := m.NetCutSpan()
	if !ok || span != 85 {
		t.Fatalf("span bound %d %v, want 85", span, ok)
	}
	cut := m.Fault(randomrun.FaultEvent{AfterOp: 3, Action: randomrun.FaultNetCut, Target: "host0", Variant: randomrun.NetCutHeal})
	if cut.Action != "v3_op_fault_apply_net" || cut.Params["max_cut_seconds"] != "85" || cut.Params["barrier_seconds"] != "65" || cut.Params["failsafe_seconds"] != "210" {
		t.Fatalf("cut %+v", cut)
	}
	if uncut := m.Fault(randomrun.FaultEvent{AfterOp: 5, Action: randomrun.FaultNetUncut, Target: "host0"}); uncut.Action != "v3_op_fault_restore_net" {
		t.Fatalf("uncut %+v", uncut)
	}
	r := tr.NewRegistry()
	actions.RegisterSystemActions(r)
	RegisterPack(r)
	if !r.Has(cut.Action) || !r.Has("v3_op_fault_restore_net") {
		t.Fatal("the cut actions are not registered")
	}
	// A kill is unchanged.
	if k := m.Fault(randomrun.FaultEvent{AfterOp: 1, Action: FaultKill, Process: "blockvolume:0"}); k.Action != "v3_op_kill" || k.Params["process"] != "blockvolume:0" {
		t.Fatalf("kill %+v", k)
	}
}

// A block run's config turns net cuts on (fault_net_cut, fault_net_cut_host);
// the generated schedule holds heal cuts of that host and keeps
// CheckFaultSchedule's rules beside the kills; the header records both.
func TestBlockScheduleWithNetCuts(t *testing.T) {
	get := map[string]string{"seed": "4", "ops": "80", "pool": "g1 g2 g3", "blocks": "8", "faults": "0.1",
		"fault_processes": "blockvolume:0 blockvolume:1", "fault_restart_within": "3", "fault_net_cut": "0.2", "fault_net_cut_host": "host0"}
	c, err := randomrun.ParseConfig("t", func(k string) string { return get[k] })
	if err != nil || c.NetCut != 0.2 || c.NetCutHost != "host0" {
		t.Fatalf("config %+v %v", c, err)
	}
	g, err := NewGenerator(GenConfig{Seed: 4, Ops: 80, Pool: pool(3), Blocks: 8, Faults: 0.1, FaultProcesses: []string{"blockvolume:0", "blockvolume:1"},
		RestartWithin: 3, NetCut: 0.2, NetCutHost: "host0", NetCutVolumes: []string{"g1"}})
	if err != nil {
		t.Fatal(err)
	}
	s := g.Schedule()
	if err := randomrun.CheckFaultSchedule(s.Events, 80, 3, ValidFaultProcess); err != nil {
		t.Fatal(err)
	}
	cuts := 0
	for _, e := range s.Events {
		if e.Action == randomrun.FaultNetCut {
			cuts++
		}
	}
	if cuts == 0 {
		t.Fatalf("no cut in %+v", s.Events)
	}
	h := g.Header()
	if h["fault_net_cut"] != 0.2 || h["fault_net_cut_host"] != "host0" {
		t.Fatalf("header %v", h)
	}
}

// runWithCuts drives a generator with net cuts the way the run does: each
// scheduled cut and uncut is told to the model (FaultRan) after its
// operation (a cut with nothing to probe skipped, with its uncut, as the
// run skips it), and returns, per proposal, whether a cut was open at it.
func runWithCuts(t *testing.T, cfg GenConfig) ([]GenOp, []bool) {
	t.Helper()
	g, err := NewGenerator(cfg)
	if err != nil {
		t.Fatal(err)
	}
	events := g.Schedule().Events
	var ops []GenOp
	var during []bool
	open, skipping, next := false, false, 0
	for {
		o, ok := g.Next()
		if !ok {
			break
		}
		ops, during = append(ops, o), append(during, open)
		g.Learn(o, answer(o))
		if o.Action == "v3_op_observe" {
			g.m.Observed(leaseRec(o.Volume, "expired"))
		}
		for next < len(events) && events[next].AfterOp <= o.No {
			e := events[next]
			switch {
			case e.Action == randomrun.FaultNetCut && !g.m.CanProbe():
				skipping = true // the run skips a cut with nothing to probe, and its uncut
			case e.Action == randomrun.FaultNetCut:
				open = true
				g.m.FaultRan(e.Action, e.Target, tr.OutcomeOK)
			case e.Action == randomrun.FaultNetUncut && skipping:
				skipping = false
			case e.Action == randomrun.FaultNetUncut:
				open = false
				g.m.FaultRan(e.Action, e.Target, tr.OutcomeOK)
			}
			next++
		}
	}
	return ops, during
}

// While a cut is open the cut host's volumes (cut_volumes) are fenced to
// the generator: no read and no other non-write operation is proposed on
// them (a read past the fence has nothing to resolve it, and not_ok is
// never generated); writes are still proposed as fence probes, and they
// are all that runs: the other host's volumes wait for the uncut too;
// reads of the cut volumes resume after.
func TestCutVolumesTakeOnlyWritesDuringACut(t *testing.T) {
	cutVol := map[string]bool{"g1": true}
	writes, otherOps, cutReadsAfter, cuts := 0, 0, 0, 0
	for seed := uint64(1); seed <= 25; seed++ {
		ops, during := runWithCuts(t, GenConfig{Seed: seed, Ops: 150, Pool: pool(4), Blocks: 8, Negative: 0.1,
			RestartWithin: 6, NetCut: 0.08, NetCutHost: "host0", NetCutVolumes: []string{"g1"}})
		for i, o := range ops {
			involves := cutVol[o.Volume] || cutVol[o.Params["target_volume"]]
			switch {
			case during[i] && involves && (o.Action != "v3_op_write" || o.Negative != ""):
				t.Fatalf("seed %d op %d: %s %v (forced %q) proposed on a cut volume during the cut", seed, o.No, o.Action, o.Params, o.Forced)
			case during[i] && involves:
				if o.Params["io_seconds"] != strconv.Itoa(cutProbeIOSeconds) {
					t.Fatalf("seed %d op %d: a fence probe without the short I/O bound: %v", seed, o.No, o.Params)
				}
				writes++
			case during[i]:
				otherOps++
				t.Errorf("seed %d op %d: %s %s (forced %q) proposed during the cut: only fence probes run inside it", seed, o.No, o.Action, o.Volume, o.Forced)
			case !during[i] && involves && o.Action == "v3_op_read" && i > 0 && slices.Contains(during[:i], true):
				cutReadsAfter++
			}
			if i > 0 && during[i] && !during[i-1] {
				cuts++
			}
		}
	}
	if cuts == 0 || writes == 0 || otherOps != 0 || cutReadsAfter == 0 {
		t.Fatalf("cuts %d, writes on cut volumes during cuts %d, other operations during cuts %d, reads of cut volumes after a cut %d",
			cuts, writes, otherOps, cutReadsAfter)
	}
	// Net cuts need the cut volumes, each in the pool.
	for _, vs := range [][]string{nil, {"g9"}} {
		if _, err := NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(2), Blocks: 8, NetCut: 0.1, NetCutHost: "host0", NetCutVolumes: vs}); err == nil {
			t.Errorf("net cuts with cut volumes %v accepted", vs)
		}
	}
}

// The model ends a cut only on a proven uncut: an uncut answered unknown
// or refused keeps the cut volumes fenced (only writes proposed).
func TestModelKeepsTheCutOnAnUnprovenUncut(t *testing.T) {
	for _, out := range []string{tr.OutcomeUnknown, tr.OutcomeRefused} {
		m := &blockModel{cutVols: map[string]bool{"g1": true}}
		m.FaultRan(randomrun.FaultNetCut, "host0", tr.OutcomeOK)
		m.FaultRan(randomrun.FaultNetUncut, "host0", out)
		if !m.cutOpen || !m.cutBlocks(op("v3_op_read", "g1", "lbas", "1")) {
			t.Errorf("an uncut answered %s ended the cut for the model", out)
		}
		m.FaultRan(randomrun.FaultNetUncut, "host0", tr.OutcomeOK)
		if m.cutOpen {
			t.Errorf("a proven uncut after %s did not end it", out)
		}
	}
}

// OpBound, from the description: a fence probe (one lba, io_seconds 10)
// is bounded at 40 s (the write's 150 s less the 110 s the I/O is
// shortened), so with the uncut's 10 s it fits a cut up to 35 s in; a
// write per lba adds up; a read's each list multiplies; a healthy point's
// wait adds to its deadline; an alias list or an unknown action states no
// bound.
func TestBlockOpBound(t *testing.T) {
	m := &blockModel{}
	for _, c := range []struct {
		o    GenOp
		want time.Duration
		ok   bool
	}{
		{op("v3_op_write", "g1", "lbas", "3", "round", "r", "io_seconds", "10"), 40 * time.Second, true},
		{op("v3_op_write", "g1", "lbas", "1 2 3", "round", "r"), 450 * time.Second, true},
		{withRow(op("v3_op_write", "g1", "lbas", "3", "round", "r"), "fault.inop_write"), 0, false},
		{op("v3_op_read", "g1", "lbas", "1 2"), 300 * time.Second, true},
		{GenOp{Action: "v3_op_fault_restore_net", Params: map[string]string{}}, 10 * time.Second, true},
		{GenOp{Action: "v3_op_healthy", Params: map[string]string{"wait_seconds": "95"}}, 155 * time.Second, true},
		{op("v3_op_read", "g1", "lbas", "written"), 0, false},
		{GenOp{Action: "v3_op_nothing", Params: map[string]string{}}, 0, false},
	} {
		if d, ok := m.OpBound(c.o); d != c.want || ok != c.ok {
			t.Errorf("%s %v: %v %v, want %v %v", c.o.Action, c.o.Params, d, ok, c.want, c.ok)
		}
	}
	if !m.NeverRefused("v3_op_write") || m.NeverRefused("v3_op_create") || m.MaxAttempts("v3_op_write") != 1 || m.MaxAttempts("v3_op_delete") < 2 {
		t.Fatalf("never refused: write %v create %v; attempts: write %d delete %d", m.NeverRefused("v3_op_write"), m.NeverRefused("v3_op_create"),
			m.MaxAttempts("v3_op_write"), m.MaxAttempts("v3_op_delete"))
	}
	span, _ := m.NetCutSpan()
	probe, _ := m.OpBound(op("v3_op_write", "g1", "lbas", "3", "round", "r", "io_seconds", strconv.Itoa(cutProbeIOSeconds)))
	reserve, _ := m.OpBound(m.Fault(randomrun.FaultEvent{Action: randomrun.FaultNetUncut, Target: "host0"}))
	// Past the fence (checks.json partition serve bound 20 s) a probe must
	// still fit.
	if room := time.Duration(span)*time.Second - probe - reserve; room <= 20*time.Second {
		t.Fatalf("a fence probe fits only %v into a cut: none past the 20 s fence", room)
	}
}

// The random run's fault path reaches the real registered actions: every
// operation the block driver returns for a fault event (a kill, a restart,
// a cut, an uncut, a store pause and its continue) and for its healthy
// point, look and observation has a handler in the run's own table
// (genHandlers), and executing a cut and an uncut through the run's real
// Runner (no fake handler) never answers "no handler".
func TestGenRunFaultPathHasEveryHandler(t *testing.T) {
	m := &blockModel{}
	ops := []GenOp{
		m.Fault(randomrun.FaultEvent{Action: FaultKill, Process: "blockvolume:0"}),
		m.Fault(randomrun.FaultEvent{Action: FaultRestart, Process: "blockvolume:0"}),
		m.Fault(randomrun.FaultEvent{Action: randomrun.FaultNetCut, Target: "host0", Variant: randomrun.NetCutHeal}),
		m.Fault(randomrun.FaultEvent{Action: randomrun.FaultNetUncut, Target: "host0"}),
		m.Healthy("95"), m.Look(), m.Observe("v1"),
	}
	if o, _ := m.CutLook("host0"); true {
		ops = append(ops, o)
	}
	for _, o := range ops {
		if genHandlers[o.Action] == nil {
			t.Errorf("the random run has no handler for %s", o.Action)
		}
	}
	r := genRunner("v3_gen_run", "host", m)
	actx := &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
	for _, o := range ops[2:4] {
		if _, err := r.Exec(t.Context(), actx, o); err != nil && strings.Contains(err.Error(), "no handler") {
			t.Errorf("%s through the real runner: %v", o.Action, err)
		}
	}
}

// netCutProduct is the gen run's product with a fake clock: every call
// takes a second; a cut and an uncut are the net actions; a fence probe (a
// write on a cut volume with the probe's io_seconds) answers ok before the
// fence (the cut + the serving bound) and, past it, hangs to its I/O bound
// and answers unknown; a healthy point is healthy. It records every call
// with its time and whether a cut was open.
type netCutProduct struct {
	now   time.Time
	cutAt time.Time
	cut   bool
	calls []netCall
	// refuse: an action answered refused (the cut volume's attach, to leave
	// a run nothing to probe).
	refuse string
}

type netCall struct {
	action string
	params map[string]string
	at     time.Duration // since the cut, while one is open
	cut    bool
	out    string
}

func (p *netCutProduct) install(t *testing.T, fence time.Duration) {
	old, oldNow, oldSleep := genHandlers, genNow, genSleep
	t.Cleanup(func() { genHandlers, genNow, genSleep = old, oldNow, oldSleep })
	p.now = time.Unix(1000, 0)
	genNow = func() time.Time { return p.now }
	genSleep = func(_ context.Context, d time.Duration) error { p.now = p.now.Add(d); return nil }
	genHandlers = map[string]tr.ActionHandlerFunc{}
	for name := range old {
		name := name
		genHandlers[name] = func(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			p.now = p.now.Add(time.Second)
			out := tr.OutcomeOK
			if act.Params["expect"] == tr.OutcomeRefused || name == p.refuse {
				out = tr.OutcomeRefused
			}
			switch name {
			case "v3_op_fault_apply_net":
				p.cut, p.cutAt = true, p.now
			case "v3_op_fault_restore_net":
				p.cut = false
			case "v3_op_write":
				if p.cut && act.Params["io_seconds"] != "" && p.now.Sub(p.cutAt) >= fence {
					n, _ := strconv.Atoi(act.Params["io_seconds"])
					p.now = p.now.Add(time.Duration(n) * time.Second)
					out = tr.OutcomeUnknown
				}
			case "v3_op_healthy":
				_ = actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "healthy", Result: map[string]any{"healthy": true}})
				return map[string]string{"value": "observed", randomrun.HealthyKey: randomrun.HealthyTrue}, nil
			case "v3_op_cut_look":
				// host 1's volume, serving through the cut
				_ = actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: servingVerb, Volume: "g2",
					Result: map[string]any{"host": "host1", "serving": true, "pid": 4343, "start": "300"}})
				p.calls = append(p.calls, netCall{action: name, params: act.Params, at: p.now.Sub(p.cutAt), cut: p.cut})
				return map[string]string{"value": "observed"}, nil
			case "v3_op_observe":
				_ = actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Verb: "observe", Volume: act.Params["volume"],
					Result: map[string]any{"workspace": map[string]any{"exit": 0, "text": []any{"lease state: expired"}}}})
				p.calls = append(p.calls, netCall{action: name, params: act.Params, at: p.now.Sub(p.cutAt), cut: p.cut})
				return map[string]string{"value": "observed"}, nil
			}
			p.calls = append(p.calls, netCall{action: name, params: act.Params, at: p.now.Sub(p.cutAt), cut: p.cut, out: out})
			seq, _ := actx.History.Invoke(tr.HistoryRecord{Op: "X." + name, Verb: strings.TrimPrefix(name, "v3_op_"), Volume: act.Params["volume"]})
			_ = actx.History.Complete(seq, out, nil)
			return map[string]string{"value": out}, nil
		}
	}
}

// Every random cut exercises NH: while a cut is open only fence probes on
// the cut volumes run (reads and other operations on them, and other
// volumes' operations, wait), the first probe held until the cut + the
// serving bound (20 s, checks.json net_cut); so over the seeds each cut
// that ran has at least one probe invoked past the fence, and none of
// those answers ok on this product; the first probe is invoked at or past
// the fence, and before it, inside the hold, one look at the hosts the cut
// leaves (v3_op_cut_look, an observation). A cut with nothing to probe would be
// skipped (recorded), not run; the run's opening brings a cut volume to
// serve before the first cut and the last one serving is kept serving, so
// on this product no cut is skipped.
func TestEveryNetCutProbesPastTheFence(t *testing.T) {
	fence := time.Duration(genNetCut.servingSeconds) * time.Second
	if fence != 20*time.Second {
		t.Fatalf("the serving bound %v, checks.json net_cut says 20 s", fence)
	}
	cuts, skipped := 0, 0
	for seed := 1; seed <= 12; seed++ {
		p := &netCutProduct{}
		p.install(t, fence)
		actx, hist := genRunCtx(t)
		actx.Vars[cutSpecVar] = "cut-x"
		act := tr.Action{Action: "v3_gen_run", Node: "host", Params: map[string]string{"seed": strconv.Itoa(seed), "ops": "80", "blocks": "8",
			"pool": "g1 g2 g3 g4 g5 g6", "fault_net_cut": "0.05", "fault_net_cut_host": "host0", "cut_volumes": "g1", "fault_restart_within": "4"}}
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		_ = actx.History.Close()
		for _, r := range records(t, hist) {
			if r.Verb == "net_cut_skipped" {
				skipped++
			}
		}
		late, looks, probes := -1, 0, 0 // late -1: no cut open
		for _, c := range p.calls {
			switch {
			case c.action == "v3_op_fault_apply_net":
				cuts++
				late, looks, probes = 0, 0, 0
			case c.action == "v3_op_fault_restore_net":
				if late == 0 {
					t.Fatalf("seed %d: a cut without a fence probe past the fence", seed)
				}
				if looks != 1 {
					t.Fatalf("seed %d: %d look(s) at host 1 inside the cut, want one", seed, looks)
				}
				late = -1
			case c.cut && c.action == "v3_op_cut_look":
				// An observation, inside the hold: before the first probe, of
				// the hosts the cut leaves.
				if probes != 0 || c.params["cut_host"] != "host0" {
					t.Fatalf("seed %d: the cut look %v after %d probe(s)", seed, c.params, probes)
				}
				looks++
			case c.cut && c.action == "v3_op_write" && c.params["volume"] == "g1" && c.params["io_seconds"] != "":
				if probes == 0 && c.at < fence+time.Second { // the call's own second counted
					t.Fatalf("seed %d: the first fence probe invoked %v after the cut, before the fence", seed, c.at-time.Second)
				}
				probes++
				if c.at >= fence+time.Second {
					late++
					if c.out == tr.OutcomeOK {
						t.Fatalf("seed %d: a fence probe past the fence answered ok", seed)
					}
				}
			case c.cut && c.action != "v3_op_healthy":
				t.Fatalf("seed %d: %s %v during a cut (only fence probes run inside it)", seed, c.action, c.params)
			}
		}
	}
	if cuts == 0 || skipped != 0 {
		t.Fatalf("%d cuts ran over the seeds, %d skipped (nothing to probe)", cuts, skipped)
	}
	t.Logf("%d cuts ran, %d skipped (nothing to probe)", cuts, skipped)
}

// A net-cut run opens by bringing a cut volume to serve (the creates up to
// the pool's first cut volume, then its attach; nothing else, no negative),
// and its schedule places no cut before that opening; then the last
// serving cut volume is never stopped, moved or deleted, so every cut
// finds a volume to probe. Outcomes all ok.
func TestNetCutRunOpensOnTheCutVolume(t *testing.T) {
	for _, cv := range []string{"g1", "g2"} {
		for seed := uint64(1); seed <= 8; seed++ {
			g, err := NewGenerator(GenConfig{Seed: seed, Ops: 80, Pool: pool(6), Blocks: 8, NetCut: 0.1, NetCutHost: "host0", NetCutVolumes: []string{cv}})
			if err != nil {
				t.Fatal(err)
			}
			opening := g.m.NetCutOpening(pool(6))
			if want := slices.Index(pool(6), cv) + 2; opening != want {
				t.Fatalf("%s: opening %d, want %d", cv, opening, want)
			}
			for _, e := range g.Schedule().Events {
				if e.Action == randomrun.FaultNetCut && e.AfterOp < opening {
					t.Fatalf("%s seed %d: a cut after operation %d, before the opening (%d)", cv, seed, e.AfterOp, opening)
				}
			}
			for i := 1; ; i++ {
				o, ok := g.Next()
				if !ok {
					break
				}
				switch {
				case i < opening && (o.Action != "v3_op_create" || o.Negative != ""):
					t.Fatalf("%s seed %d: opening operation %d is %s %s (%q)", cv, seed, i, o.Action, o.Volume, o.Negative)
				case i == opening && (o.Action != "v3_op_attach" || o.Volume != cv):
					t.Fatalf("%s seed %d: the opening ends with %s %s, want the attach of %s", cv, seed, o.Action, o.Volume, cv)
				case i > opening && o.Volume == cv && o.Negative == "" && (o.Action == "v3_op_stop" || o.Action == "v3_op_move" || o.Action == "v3_op_delete") && o.Forced != "tail":
					t.Fatalf("%s seed %d: operation %d %s of the only cut volume", cv, seed, i, o.Action)
				}
				g.Learn(o, tr.OutcomeOK)
			}
		}
	}
}

// A cut with nothing to probe is skipped, live: the cut volume's attach
// refused (the opening over, the volume never serving), every scheduled cut
// is recorded net_cut_skipped, neither it nor its uncut runs, and the run's
// coverage names the cut cell never reached.
func TestNetCutWithNothingToProbeIsSkipped(t *testing.T) {
	p := &netCutProduct{refuse: "v3_op_attach"}
	p.install(t, time.Duration(genNetCut.servingSeconds)*time.Second)
	actx, hist := genRunCtx(t)
	actx.Vars[cutSpecVar] = "cut-x"
	act := tr.Action{Action: "v3_gen_run", Node: "host", Params: map[string]string{"seed": "3", "ops": "40", "blocks": "8",
		"pool": "g1 g2 g3", "fault_net_cut": "0.2", "fault_net_cut_host": "host0", "cut_volumes": "g1", "fault_restart_within": "3"}}
	if _, err := v3GenRun(context.Background(), actx, act); err != nil {
		t.Fatal(err)
	}
	_ = actx.History.Close()
	scheduled, skipped := 0, 0
	var cov map[string]any
	for _, r := range records(t, hist) {
		switch r.Verb {
		case "fault_schedule":
			for _, e := range r.Result["events"].([]any) {
				if e.(map[string]any)["action"] == randomrun.FaultNetCut {
					scheduled++
				}
			}
		case "net_cut_skipped":
			skipped++
		case "gen_coverage":
			cov = r.Result
		}
	}
	if scheduled == 0 || skipped != scheduled {
		t.Fatalf("%d cuts scheduled, %d skipped", scheduled, skipped)
	}
	for _, c := range p.calls {
		if c.action == "v3_op_fault_apply_net" || c.action == "v3_op_fault_restore_net" {
			t.Fatalf("%s ran in a run with nothing to probe", c.action)
		}
	}
	missed, _ := cov["cells_never_reached"].([]any)
	if !slices.Contains(missed, any(randomrun.FaultNetCut+"|host0")) {
		t.Fatalf("the cut cell is not named never reached: %v", missed)
	}
}

// An uncut that is never proven stops the whole run: the random run returns
// the unresolved cut, and after the uncut's last attempt nothing runs (no
// operation, no healthy point, no later cut, no sweep, no coverage) and
// nothing more is recorded after the net_cut_uncut_unproven record but the
// history's end.
func TestUnprovenUncutStopsTheRun(t *testing.T) {
	p := &netCutProduct{refuse: "v3_op_fault_restore_net"}
	p.install(t, time.Duration(genNetCut.servingSeconds)*time.Second)
	actx, hist := genRunCtx(t)
	actx.Vars[cutSpecVar] = "cut-x"
	act := tr.Action{Action: "v3_gen_run", Node: "host", Params: map[string]string{"seed": "3", "ops": "60", "blocks": "8",
		"pool": "g1 g2 g3", "fault_net_cut": "0.2", "fault_net_cut_host": "host0", "cut_volumes": "g1", "fault_restart_within": "3"}}
	_, err := v3GenRun(context.Background(), actx, act)
	if err == nil || !strings.Contains(err.Error(), "network cut not proven uncut") {
		t.Fatalf("the run did not stop on the unproven uncut: %v", err)
	}
	_ = actx.History.Close()
	last := -1
	for i, c := range p.calls {
		if c.action == "v3_op_fault_restore_net" {
			last = i
		}
	}
	if last < 0 {
		t.Fatal("no uncut ran")
	}
	if after := p.calls[last+1:]; len(after) != 0 {
		t.Fatalf("%d call(s) after the unproven uncut, the first %s %v", len(after), after[0].action, after[0].params)
	}
	cuts := 0
	for _, c := range p.calls {
		if c.action == "v3_op_fault_apply_net" {
			cuts++
		}
	}
	rs := records(t, hist)
	at := slices.IndexFunc(rs, func(r tr.HistoryRecord) bool { return r.Verb == "net_cut_uncut_unproven" })
	// After it only the history's own end record (its close).
	if cuts != 1 || at < 0 || at != len(rs)-2 || rs[len(rs)-1].Kind != tr.HistoryEnd {
		var tail []string
		for _, r := range rs[max(at, 0):] {
			tail = append(tail, r.Kind+" "+r.Verb)
		}
		t.Fatalf("cuts %d; the unproven record at %d of %d records (want the last before the end): %v", cuts, at, len(rs), tail)
	}
}

// Within one cut, every fence probe writes a block no earlier probe of the
// same cut wrote: two unknown probes of one block cannot both be resolved
// after the heal (a read sees only the later one; G9, netcut-a run-10:
// probes g21 and g22 both wrote v01 lba 5, and C0 failed the first). Red
// control: over the same schedule as TestEveryNetCutProbesPastTheFence (12
// seeds), no cut's probes write one block twice.
func TestNetCutProbesWriteDistinctBlocks(t *testing.T) {
	fence := time.Duration(genNetCut.servingSeconds) * time.Second
	cuts, multi := 0, 0
	for seed := 1; seed <= 12; seed++ {
		p := &netCutProduct{}
		p.install(t, fence)
		actx, _ := genRunCtx(t)
		actx.Vars[cutSpecVar] = "cut-x"
		act := tr.Action{Action: "v3_gen_run", Node: "host", Params: map[string]string{"seed": strconv.Itoa(seed), "ops": "80", "blocks": "8",
			"pool": "g1 g2 g3 g4 g5 g6", "fault_net_cut": "0.05", "fault_net_cut_host": "host0", "cut_volumes": "g1", "fault_restart_within": "4"}}
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		_ = actx.History.Close()
		var seen map[string]bool
		for _, c := range p.calls {
			switch {
			case c.action == "v3_op_fault_apply_net":
				cuts++
				seen = map[string]bool{}
			case c.action == "v3_op_fault_restore_net":
				if len(seen) > 1 {
					multi++
				}
				seen = nil
			case seen != nil && c.cut && c.action == "v3_op_write" && c.params["io_seconds"] != "":
				lbas := strings.Fields(c.params["lbas"])
				if len(lbas) != 1 {
					t.Fatalf("seed %d: a fence probe of %d blocks: %v", seed, len(lbas), c.params)
				}
				k := c.params["volume"] + " " + lbas[0]
				if seen[k] {
					t.Fatalf("seed %d: two fence probes of %s in one cut", seed, k)
				}
				seen[k] = true
			}
		}
	}
	if cuts == 0 || multi == 0 {
		t.Fatalf("%d cuts, %d with more than one probe: the schedule does not exercise the rule", cuts, multi)
	}
}

// With every block of the cut volume probed in a cut, the cut still runs
// only fence probes: the model's ordinary candidates are the probes-only
// list even when it is empty, so nothing else is drawn and dispatched
// before the uncut (a fresh draw is dispatched directly; only queued
// operations are withheld). Red control: before the fix the empty probe
// list fell through to every candidate, other volumes' operations among
// them. Over the schedule (one block), every cut also runs nothing else.
func TestNetCutExhaustedProbesRunNothingElse(t *testing.T) {
	g, err := NewGenerator(GenConfig{Seed: 1, Ops: 10, Pool: pool(3), Blocks: 1, NetCut: 0.1, NetCutHost: "host0", NetCutVolumes: []string{"g1"}})
	if err != nil {
		t.Fatal(err)
	}
	m := g.m
	for _, n := range []string{"g1", "g2"} {
		v := m.vols[n]
		v.state, v.attached, v.held = stServing, true, [2]bool{true, false}
	}
	m.cutOpened = true
	m.FaultRan(randomrun.FaultNetCut, "host0", tr.OutcomeOK)
	r := rand.New(rand.NewPCG(1, 2))
	cs := m.Ordinary(r, 1)
	if len(cs) != 1 || !m.FenceProbe(cs[0]) || cs[0].Params["lbas"] != "0" {
		t.Fatalf("the cut's first candidates %v: want the one probe of g1's one block", cs)
	}
	m.Learn(cs[0], tr.OutcomeUnknown)
	if cs := m.Ordinary(r, 2); len(cs) != 0 {
		t.Fatalf("every block probed: candidates %v inside the cut, want none", cs)
	}
	// After the proven uncut, the ordinary candidates are back.
	m.FaultRan(randomrun.FaultNetUncut, "host0", tr.OutcomeOK)
	if cs := m.Ordinary(r, 3); len(cs) == 0 {
		t.Fatal("no candidates after the uncut")
	}
	// The schedule with one block: every cut runs only its probe.
	fence := time.Duration(genNetCut.servingSeconds) * time.Second
	for seed := 1; seed <= 12; seed++ {
		p := &netCutProduct{}
		p.install(t, fence)
		actx, _ := genRunCtx(t)
		actx.Vars[cutSpecVar] = "cut-x"
		act := tr.Action{Action: "v3_gen_run", Node: "host", Params: map[string]string{"seed": strconv.Itoa(seed), "ops": "80", "blocks": "1",
			"pool": "g1 g2 g3 g4 g5 g6", "fault_net_cut": "0.05", "fault_net_cut_host": "host0", "cut_volumes": "g1", "fault_restart_within": "4"}}
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		_ = actx.History.Close()
		for _, c := range p.calls {
			if c.cut && c.action != "v3_op_healthy" && c.action != "v3_op_cut_look" && !strings.HasPrefix(c.action, "v3_op_fault_") && !(c.action == "v3_op_write" && c.params["io_seconds"] != "") {
				t.Fatalf("seed %d: %s %v ran during a cut", seed, c.action, c.params)
			}
		}
	}
}
