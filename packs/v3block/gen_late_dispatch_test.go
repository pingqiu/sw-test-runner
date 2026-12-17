package v3block

// A dry run of the soak's generator through the real run path: v3GenRun
// (randomrun.Runner.Run: the drawn operations, the ones queued or observed
// before, the Due and forced ones, the coverage Tail and the end Sweep)
// against the generator tests' fake product, its clock driven by the
// operations' costs, its history judged by the checkers. rgDryRun
// (gen_late_test.go) walks Next by hand and so misses every operation the
// Runner adds around the drawn ones; this run has them all.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// rgDispatchCfg is rgDispatchRun's options.
type rgDispatchCfg struct {
	faults bool
}

type rgDispatchOpt func(*rgDispatchCfg)

// rgDispatchFaults turns the soak's fault config on (its kills, restarts,
// healthy points, master outages, in-operation and store faults), played by
// faultFake.
func rgDispatchFaults() rgDispatchOpt { return func(c *rgDispatchCfg) { c.faults = true } }

// dispatchCall is one handler call on the modeled clock: the history seqs
// it wrote [s0, s1), the modeled times it started and ended, and the params
// the typed action was given.
type dispatchCall struct {
	s0, s1 uint64
	t0, t1 time.Duration
	params map[string]string
}

// dispatchMark is the modeled clock from a seq on (until the next mark).
type dispatchMark struct {
	seq uint64
	t   time.Duration
}

// soakGenAct is the soak's v3_gen_run step (soak-24h.yaml), its params
// resolved from the scenario's env, at seed; spares the run plan's names.
func soakGenAct(t *testing.T, seed uint64, faults bool) tr.Action {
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
	get := func(k string) string {
		v := gen.Params[k]
		if n, ok := strings.CutPrefix(v, "{{ "); ok {
			return s.Env[strings.TrimSuffix(n, " }}")]
		}
		return v
	}
	keep := []string{"ops", "gen_seconds", "weights", "blocks", "pool", "checkers"}
	if faults {
		keep = append(keep, "faults", "fault_processes", "fault_restart_within", "fault_healthy_wait", "fault_master_outage",
			"fault_during", "fault_store", "fault_store_action", "fault_store_bound")
	}
	p := map[string]string{"seed": strconv.FormatUint(seed, 10)}
	for _, k := range keep {
		p[k] = get(k)
	}
	n, err := strconv.Atoi(s.Env["gen_spares"])
	if err != nil {
		t.Fatalf("gen_spares %q", s.Env["gen_spares"])
	}
	p["spares"] = strings.Join(spareNames(n), " ")
	// The same config the other dry runs read.
	c := soakGenRunConfig(t)
	if strings.Join(c.Pool, " ") != p["pool"] || strconv.Itoa(c.PlanSeconds) != p["gen_seconds"] {
		t.Fatalf("the soak's v3_gen_run params differ from soakGenRunConfig: pool %q, gen_seconds %q", p["pool"], p["gen_seconds"])
	}
	return tr.Action{Action: "v3_gen_run", Node: "host", Params: p}
}

// rgDispatchRun is the soak's v3_gen_run (soakGenAct: its pool, spares, mix,
// blocks and planned 24 h; no faults unless rgDispatchFaults) run by
// v3GenRun against fakeProduct (dependents on, content kept so the data
// checkers can judge), every handler call taking its action's cost
// (genTable) divided by speed as time on a modeled clock, which the run
// reads (genNow) and sleeps on (genSleep: a sleep advances it by its
// duration). The history stamps the wall clock, so it is re-timed
// afterwards from the marks taken around each call, each invoke's args are
// completed from the params its typed action was given, and one resource
// sample is added every interval of the soak's sampler (soak-24h.yaml
// sample_interval_seconds) for each volume whose store exists (an ok
// create, or an ok restore's target, until an ok delete), its objects flat,
// inside one sampler start and end record. As the soak's sampler
// (v3_sample_resources until "gen_coverage session_end": a sample, then the
// look for its until verbs, each tick), the last sample is the first tick
// at or after gen_coverage: the coverage tail and the end sweep fall inside
// every late window that reaches the end. It returns the re-timed history,
// in a fresh directory.
func rgDispatchRun(t *testing.T, seed uint64, speed float64, opts ...rgDispatchOpt) string {
	t.Helper()
	var cfg rgDispatchCfg
	for _, o := range opts {
		o(&cfg)
	}
	act := soakGenAct(t, seed, cfg.faults)
	dir := t.TempDir()
	if d := os.Getenv("RG_DRY_KEEP"); d != "" {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		if dir, err = os.MkdirTemp(d, fmt.Sprintf("%d-x%.4g-", seed, speed)); err != nil {
			t.Fatal(err)
		}
	}
	raw := filepath.Join(dir, "raw-history.jsonl")
	// The history is stamped by the modeled clock (mtNow, kept beside mt
	// without its lock: the history stamps under its own), so the gen_step
	// stamps the model counts are the times the history keeps (a record
	// between calls takes the modeled clock at its seq, as retime gives it).
	var mtNow atomic.Int64
	h, err := tr.OpenHistoryClock(raw, mtNow.Load)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	pol, err := parseUnit(testUnit)
	if err != nil {
		t.Fatal(err)
	}
	pb, _ := json.Marshal(pol)
	actx := &tr.ActionContext{History: h, Bundle: &tr.RunBundle{Dir: dir}, Vars: map[string]string{unitPolicyVar: string(pb)},
		Log: func(string, ...interface{}) {}}

	if cfg.faults {
		f := &faultFake{pool: strings.Fields(act.Params["pool"])}
		f.dependents, f.content = true, newBlockStore()
		f.install(t)
	} else {
		f := &fakeProduct{dependents: true, content: newBlockStore()}
		f.install(t)
	}

	// The modeled clock.
	cost := genTable.Costs()
	var (
		mu    sync.Mutex
		mt    time.Duration
		calls []dispatchCall
		marks = []dispatchMark{{0, 0}}
	)
	base := time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	oldNow, oldSleep := genNow, genSleep
	t.Cleanup(func() { genNow, genSleep = oldNow, oldSleep })
	genNow = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return base.Add(mt)
	}
	genSleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		mu.Lock()
		defer mu.Unlock()
		if d > 0 {
			mt += d
			mtNow.Store(int64(mt))
			marks = append(marks, dispatchMark{h.NextSeq(), mt})
		}
		return nil
	}
	inner := genHandlers
	t.Cleanup(func() { genHandlers = inner })
	genHandlers = map[string]tr.ActionHandlerFunc{}
	for name, hf := range inner {
		name, hf := name, hf
		c, ok := cost[name]
		if !ok {
			c = 1 // the fault actions: a second each
		}
		genHandlers[name] = func(ctx context.Context, actx *tr.ActionContext, a tr.Action) (map[string]string, error) {
			mu.Lock()
			s0, t0 := actx.History.NextSeq(), mt
			mu.Unlock()
			out, err := hf(ctx, actx, a)
			mu.Lock()
			mt += time.Duration(c / speed * float64(time.Second))
			mtNow.Store(int64(mt))
			s1 := actx.History.NextSeq()
			params := map[string]string{}
			for k, v := range a.Params {
				params[k] = v
			}
			calls = append(calls, dispatchCall{s0, s1, t0, mt, params})
			marks = append(marks, dispatchMark{s1, mt})
			mu.Unlock()
			return out, err
		}
	}

	start := time.Now()
	out, err := v3GenRun(context.Background(), actx, act)
	if err != nil {
		t.Fatalf("seed %d x%.4g: %v", seed, speed, err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("seed %d x%.4g: v3_gen_run ended %q after %s proposed, %.2f modeled h, %d handler calls, in %s",
		seed, speed, out["value"], out["proposed"], mt.Hours(), len(calls), time.Since(start).Round(time.Second))
	p := filepath.Join(dir, "history.jsonl")
	retime(t, raw, p, calls, marks, soakSampleInterval(t))
	return p
}

// soakSampleInterval is the soak's sampler interval (soak-24h.yaml
// sample_interval_seconds).
func soakSampleInterval(t *testing.T) time.Duration {
	t.Helper()
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	n, err := strconv.Atoi(s.Env["sample_interval_seconds"])
	if err != nil || n <= 0 {
		t.Fatalf("sample_interval_seconds %q", s.Env["sample_interval_seconds"])
	}
	return time.Duration(n) * time.Second
}

// retime writes the history raw re-timed to dst: records a handler call
// wrote take its start, its j-th completion of k the time j/k of the way to
// its end (the last its end), a record between two completions the earlier
// one's; a record outside every call the modeled clock's at its seq (its
// latest mark). Times stay monotonic and records in seq order. Each invoke
// a call wrote gets the params its typed action was given as args (those
// the record does not already carry: a read's lbas are its lba, the
// subject its volume, an attach's host its server; the driver's attempt an
// int). Resource samples every tick, and the sampler's start and end, are
// added, the last sample the first tick at or after gen_coverage (the
// sampler's until); seqs are renumbered and each completion's link with
// them.
func retime(t *testing.T, raw, dst string, calls []dispatchCall, marks []dispatchMark, tick time.Duration) {
	t.Helper()
	b, err := os.ReadFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	var recs []map[string]any
	for _, line := range bytes.Split(bytes.TrimRight(b, "\n"), []byte("\n")) {
		d := json.NewDecoder(bytes.NewReader(line))
		d.UseNumber()
		var r map[string]any
		if err := d.Decode(&r); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, r)
	}
	seqOf := func(r map[string]any, k string) uint64 {
		switch n := r[k].(type) {
		case uint64:
			return n
		case json.Number:
			v, _ := strconv.ParseUint(n.String(), 10, 64)
			return v
		}
		return 0
	}
	sort.Slice(marks, func(i, j int) bool { return marks[i].seq < marks[j].seq })
	ci, mi := 0, 0
	times := make([]time.Duration, len(recs))
	for i := 0; i < len(recs); {
		s := seqOf(recs[i], "seq")
		for ci < len(calls) && calls[ci].s1 <= s {
			ci++
		}
		if ci < len(calls) && calls[ci].s0 <= s {
			c := calls[ci]
			j := i
			for j < len(recs) && seqOf(recs[j], "seq") < c.s1 {
				j++
			}
			k := 0
			for _, r := range recs[i:j] {
				if r["kind"] == tr.HistoryComplete {
					k++
				}
			}
			at, n := c.t0, 0
			for x := i; x < j; x++ {
				if recs[x]["kind"] == tr.HistoryComplete {
					n++
					at = c.t0 + (c.t1-c.t0)*time.Duration(n)/time.Duration(k)
				}
				times[x] = at
				if recs[x]["kind"] == tr.HistoryInvoke {
					args, _ := recs[x]["args"].(map[string]any)
					if args == nil {
						args = map[string]any{}
					}
					for pk, pv := range c.params {
						if _, has := args[pk]; has || pk == "volume" || pk == "lbas" || pk == "host" {
							continue
						}
						if pk == "attempt" { // the driver's attempt number, recorded as an int
							if n, err := strconv.Atoi(pv); err == nil {
								args[pk] = n
								continue
							}
						}
						args[pk] = pv
					}
					recs[x]["args"] = args
				}
			}
			i = j
			continue
		}
		for mi+1 < len(marks) && marks[mi+1].seq <= s {
			mi++
		}
		times[i] = marks[mi].t
		i++
	}
	for i := 1; i < len(times); i++ {
		times[i] = max(times[i], times[i-1])
	}

	f, err := os.Create(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	seq := uint64(0)
	renum := map[uint64]uint64{}
	emit := func(r map[string]any, at time.Duration) {
		seq++
		r["seq"], r["mono_ns"] = seq, int64(at)
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(append(line, '\n'))
	}
	invoked := map[uint64]map[string]any{}
	exists := map[string]bool{}
	var next time.Duration
	started := false
	var coverage time.Duration = -1
	samples := func(upto time.Duration) {
		for ; next <= upto; next += tick {
			names := make([]string, 0, len(exists))
			for n, ok := range exists {
				if ok {
					names = append(names, n)
				}
			}
			sort.Strings(names)
			for _, n := range names {
				emit(map[string]any{"kind": "observe", "client": "sampler", "verb": "resource_sample", "volume": n,
					"result": map[string]any{"kind": "volume", "volume": n, "objects": 10, "state": "active", "store_dir": n + "-0123abcd", "absent": map[string]any{}}}, next)
			}
		}
	}
	for i, r := range recs {
		at := times[i]
		if r["kind"] == tr.HistoryEnd {
			samples(at)
			if coverage >= 0 && next-tick < coverage {
				samples(next) // the sampler's first tick at or after gen_coverage
			}
			at = max(at, next-tick)
			emit(map[string]any{"kind": "observe", "client": "sampler", "verb": "resource_sampling_end",
				"result": map[string]any{"start_token": "dry", "stopped_by": "until", "until": []any{}}}, at)
		} else {
			samples(at)
		}
		old := seqOf(r, "seq")
		if r["kind"] == tr.HistoryComplete {
			if of := seqOf(r, "of"); of != 0 {
				r["of"] = renum[of]
			}
		}
		emit(r, at)
		renum[old] = seq
		if r["verb"] == "gen_coverage" {
			coverage = at
		}
		if !started && r["verb"] == "gen_header" {
			started = true
			emit(map[string]any{"kind": "observe", "client": "sampler", "verb": "resource_sampling_start",
				"result": map[string]any{"start_token": "dry", "until": []any{}}}, at)
		}
		switch r["kind"] {
		case tr.HistoryInvoke:
			invoked[seq] = r
		case tr.HistoryComplete:
			inv := invoked[seqOf(r, "of")]
			if inv == nil || r["outcome"] != tr.OutcomeOK {
				continue
			}
			vol, _ := inv["volume"].(string)
			switch inv["verb"] {
			case "create", "restore": // a restore's record names its target (content: as the typed action)
				exists[vol] = true
			case "delete":
				exists[vol] = false
			}
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
}

// dispatchVerdict is the checkers' judgment of a dispatch run's history.
type dispatchVerdict struct {
	verdicts map[string]string
	first    map[string][]string // each checker's first findings
	rg       rgObjects
	why      map[string]string   // a not-judged owner's RG finding
	breakers map[string][]string // a not-judged owner's records in its late window
}

// rgDispatchCheckers is the soak's checker set.
const rgDispatchCheckers = "C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG"

// judgeDispatch runs the checkers on history (bounded: 60 min, or
// RG_DISPATCH_CHECKER_MIN minutes, or the test's deadline less
// checkerMargin), its result in the history's own directory.
func judgeDispatch(t *testing.T, history string) dispatchVerdict {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python: the checkers cannot judge the dry run")
		}
	}
	out := filepath.Join(filepath.Dir(history), "checks.json")
	if _, err := os.Stat(out); err == nil {
		t.Fatalf("%s exists: a checks.json is never reused", out)
	}
	bound := 60 * time.Minute
	if m, err := strconv.Atoi(os.Getenv("RG_DISPATCH_CHECKER_MIN")); err == nil && m > 0 {
		bound = time.Duration(m) * time.Minute
	}
	end := time.Now().Add(bound)
	if d, ok := t.Deadline(); ok && d.Add(-checkerMargin).Before(end) {
		end = d.Add(-checkerMargin)
		if !end.After(time.Now()) {
			t.Fatalf("checker not started: less than %v left before the test's deadline", checkerMargin)
		}
	}
	start := time.Now()
	b, err := runBounded(end, py, "-I", filepath.Join("..", "..", "checkers", "history_check.py"), history, "--json", out, "--checkers", rgDispatchCheckers)
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("checker: killed at its bound\n%s", tail(b))
	}
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatalf("checker: %v\n%s", err, tail(b))
		}
	}
	jb, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("checker wrote no result (%v)\n%s", err, tail(b))
	}
	t.Logf("checkers: %s", time.Since(start).Round(time.Second))
	var all map[string]struct {
		Verdict  string          `json:"verdict"`
		Findings []any           `json:"findings"`
		Coverage json.RawMessage `json:"coverage"`
	}
	if err := json.Unmarshal(jb, &all); err != nil {
		t.Fatal(err)
	}
	v := dispatchVerdict{verdicts: map[string]string{}, first: map[string][]string{}, why: map[string]string{}, breakers: map[string][]string{}}
	for _, c := range strings.Split(rgDispatchCheckers, ",") {
		r, ok := all[c]
		if !ok {
			t.Fatalf("checker %s: no result\n%s", c, tail(b))
		}
		v.verdicts[c] = r.Verdict
		for _, f := range r.Findings {
			if len(v.first[c]) == 3 {
				break
			}
			v.first[c] = append(v.first[c], fmt.Sprint(f))
		}
	}
	// RG's objects series, as judgeRGObjects classifies them.
	var cov struct {
		Objects struct {
			NotJudged int                       `json:"not_judged"`
			Excluded  *int                      `json:"excluded_late_delete"`
			Load      map[string]map[string]any `json:"load"`
		} `json:"objects"`
	}
	if err := json.Unmarshal(all["RG"].Coverage, &cov); err != nil {
		t.Fatal(err)
	}
	v.rg.short = cov.Objects.NotJudged
	if cov.Objects.Excluded == nil {
		t.Fatalf("RG reports no excluded_late_delete count")
	}
	v.rg.excluded = *cov.Objects.Excluded
	for owner, det := range cov.Objects.Load {
		switch {
		case det["comparable"] == true:
			v.rg.comparable++
		case det["idle"] != nil:
			v.rg.idle++
		default:
			v.rg.notJudged = append(v.rg.notJudged, owner)
		}
	}
	sort.Strings(v.rg.notJudged)
	for _, f := range all["RG"].Findings {
		s := fmt.Sprint(f)
		for _, o := range v.rg.notJudged {
			if strings.Contains(s, "objects "+o+":") && (v.why[o] == "" || strings.Contains(s, "not judged")) {
				v.why[o] = s
			}
		}
		if strings.HasPrefix(s, "IDLE GROWTH") || strings.HasPrefix(s, "UNBOUNDED") {
			t.Errorf("a flat series failed: %s", s)
		}
	}
	v.breakers = lateBreakers(t, history, v.rg.notJudged)
	return v
}

// tail is the last lines of a checker's output.
func tail(b []byte) string {
	l := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(l) > 20 {
		l = l[len(l)-20:]
	}
	return strings.Join(l, "\n")
}

// lateBreakers lists, for each owner, the records inside its objects
// series' late window (RG's: from its last sample less 8 h, but not before
// its first sample plus the 1 h warm-up, to its last sample) that name its
// volume and are not reads (RESOURCE_IDLE), an invoke also when it started
// before the window and completed in it: grouped by kind, verb and what
// put them there (drawn, a gen_step's forced reason or negative, the sweep,
// or none), with the first one's time.
func lateBreakers(t *testing.T, history string, owners []string) map[string][]string {
	t.Helper()
	if len(owners) == 0 {
		return nil
	}
	want := map[string]bool{}
	for _, o := range owners {
		want[o] = true
	}
	f, err := os.Open(history)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	type rec struct {
		Kind    string         `json:"kind"`
		Verb    string         `json:"verb"`
		Volume  string         `json:"volume"`
		Seq     uint64         `json:"seq"`
		Of      uint64         `json:"of"`
		MonoNs  int64          `json:"mono_ns"`
		Outcome string         `json:"outcome"`
		Result  map[string]any `json:"result"`
	}
	type item struct {
		r     rec
		why   string
		endNs int64
	}
	first, last := map[string]int64{}, map[string]int64{}
	var items []item
	inv := map[uint64]int{}
	why := "before the first step"
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 1<<20), 64<<20)
	for s.Scan() {
		var r rec
		if err := json.Unmarshal(s.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		switch {
		case r.Verb == "gen_step":
			why = "drawn"
			if r.Result["forced"] != nil {
				why = "forced " + fmt.Sprint(r.Result["forced"])
			} else if r.Result["negative"] != nil {
				why = "negative " + fmt.Sprint(r.Result["negative"])
			}
		case r.Verb == "gen_sweep":
			why = "sweep"
		case r.Verb == "gen_coverage":
			why = "after the coverage"
		}
		if r.Kind == tr.HistoryComplete {
			if i, ok := inv[r.Of]; ok {
				items[i].endNs = r.MonoNs
			}
			continue
		}
		if !want[r.Volume] {
			continue
		}
		if r.Verb == "resource_sample" {
			if _, ok := first[r.Volume]; !ok {
				first[r.Volume] = r.MonoNs
			}
			last[r.Volume] = r.MonoNs
			continue
		}
		if r.Kind == tr.HistoryObserve && (r.Verb == "gen_step" || r.Verb == "observe") {
			continue
		}
		items = append(items, item{r, why, r.MonoNs})
		if r.Kind == tr.HistoryInvoke {
			inv[r.Seq] = len(items) - 1
			items[len(items)-1].endNs = 1 << 62
		}
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, o := range owners {
		t0, t1 := first[o], last[o]
		lw := max(t1-int64(rgLateWindow), t0+int64(time.Hour))
		type group struct {
			n     int
			first int64
		}
		groups := map[string]*group{}
		var keys []string
		for _, it := range items {
			if it.r.Volume != o || it.r.MonoNs > t1 || it.endNs < lw {
				continue
			}
			k := fmt.Sprintf("%s %s (%s)", it.r.Kind, it.r.Verb, it.why)
			g := groups[k]
			if g == nil {
				g = &group{first: it.r.MonoNs}
				groups[k] = g
				keys = append(keys, k)
			}
			g.n++
		}
		h := func(ns int64) string { return fmt.Sprintf("%.2f h", float64(ns)/3.6e12) }
		out[o] = append(out[o], fmt.Sprintf("series %s to %s, late window from %s", h(t0), h(t1), h(lw)))
		for _, k := range keys {
			out[o] = append(out[o], fmt.Sprintf("%d x %s, first at %s", groups[k].n, k, h(groups[k].first)))
		}
	}
	return out
}

// The soak's generator through the real run path keeps RG reachable: in a
// dry run of v3_gen_run at the soak's settings (no faults), every pool
// volume's objects series long enough to judge has a late window either
// comparable to its early hours or free of operations (RG-IDLE), so RG
// judges each one. The other checkers' verdicts on the same history are
// logged, not yet asserted. Slow (a full 24 modeled hours per run, the
// checkers on each): run with RG_DISPATCH=1 and a long -timeout.
// RG_DISPATCH_FAULTS=1 adds the soak's faults; RG_DISPATCH_SEEDS (a
// comma-separated list) and RG_DISPATCH_SPEEDS narrow the runs.
func TestSoak24hDispatchEveryObjectsSeriesIsJudged(t *testing.T) {
	if os.Getenv("RG_DISPATCH") != "1" {
		t.Skip("slow: set RG_DISPATCH=1 (and a long -timeout) to run the soak generator's dispatch dry runs")
	}
	seeds := []uint64{1, 2, 20261216}
	if s := os.Getenv("RG_DISPATCH_SEEDS"); s != "" {
		seeds = nil
		for _, f := range strings.Split(s, ",") {
			n, err := strconv.ParseUint(strings.TrimSpace(f), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			seeds = append(seeds, n)
		}
	}
	speeds := []float64{1, 34.0 / 24}
	if s := os.Getenv("RG_DISPATCH_SPEEDS"); s != "" {
		speeds = nil
		for _, f := range strings.Split(s, ",") {
			n, err := strconv.ParseFloat(strings.TrimSpace(f), 64)
			if err != nil {
				t.Fatal(err)
			}
			speeds = append(speeds, n)
		}
	}
	var opts []rgDispatchOpt
	if os.Getenv("RG_DISPATCH_FAULTS") == "1" {
		opts = append(opts, rgDispatchFaults())
	}
	for _, speed := range speeds {
		for _, seed := range seeds {
			t.Run(fmt.Sprintf("seed%d-x%.2f", seed, speed), func(t *testing.T) {
				start := time.Now()
				h := rgDispatchRun(t, seed, speed, opts...)
				v := judgeDispatch(t, h)
				lf := judgeLateReceipt(t, h)
				t.Logf("seed %d x%.2f: late-window oracle %v", seed, speed, lf)
				if len(lf) != 0 {
					t.Errorf("seed %d x%.2f: the late window's receipt fails the oracle: %v", seed, speed, lf)
				}
				r := v.rg
				t.Logf("seed %d x%.2f: objects series judged comparable %d, idle %d; too short %d; excluded (late delete) %d; not judged %d %v",
					seed, speed, r.comparable, r.idle, r.short, r.excluded, len(r.notJudged), r.notJudged)
				for _, o := range r.notJudged {
					t.Logf("  not judged %s: %s", o, v.why[o])
					for _, l := range v.breakers[o] {
						t.Logf("    %s", l)
					}
				}
				for _, c := range strings.Split(rgDispatchCheckers, ",") {
					t.Logf("  %s %s", c, v.verdicts[c])
					for _, f := range v.first[c] {
						if len(f) > 400 {
							f = f[:400] + "..."
						}
						t.Logf("    %s", f)
					}
				}
				t.Logf("seed %d x%.2f: %s in all", seed, speed, time.Since(start).Round(time.Second))
				if len(r.notJudged) != 0 || r.comparable == 0 || r.excluded != 0 {
					t.Errorf("seed %d x%.2f: %d objects series not judged (late window neither comparable nor idle): %v; comparable %d; excluded (late delete) %d",
						seed, speed, len(r.notJudged), r.notJudged, r.comparable, r.excluded)
				}
			})
		}
	}
}
