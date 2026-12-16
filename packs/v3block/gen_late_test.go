package v3block

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// rgDryRun is a dry run of the soak's generator (its pool, spares, mix and
// planned duration from soak-24h.yaml, no faults) against the generator
// tests' fake product, each operation taking its cost as time on the run's
// clock (given to the model as a real run gives it: randomrun.Clocked),
// until the planned duration. speed is modeled seconds per second of the
// run's clock: 1, or faster as the real product ran (the soak's notes: about
// 34 modeled hours in 24 h). It writes the history RG reads: each
// operation's invoke and completion on its volume, each observation as a
// read, and every 5 minutes one resource sample of each volume whose store
// exists (created or restored ok, until deleted ok), its objects flat.
// Flat objects make each objects series PASS when RG judges it: what the
// run decides is whether RG can judge it, by its late window's load.
func rgDryRun(t *testing.T, seed uint64, speed float64) string {
	t.Helper()
	c := soakGenRunConfig(t)
	cost := map[string]float64{}
	for _, o := range genTable.Operations {
		cost[o.Action] = o.Cost
	}
	plan := time.Duration(c.PlanSeconds) * time.Second
	g, err := NewGenerator(GenConfig{Seed: seed, Ops: c.Ops, Pool: c.Pool, Blocks: 16, Negative: c.Negative, Weights: c.Weights,
		Spares: spareNames(117), PlanSeconds: c.PlanSeconds})
	if err != nil {
		t.Fatal(err)
	}
	spent := 0.0 // seconds on the run's clock
	clock := func() time.Duration { return time.Duration(spent * float64(time.Second)) }
	if m, ok := any(g.m).(randomrun.Clocked); ok {
		m.Clock(clock, plan)
	}
	dir := t.TempDir()
	if d := os.Getenv("RG_DRY_KEEP"); d != "" {
		dir = filepath.Join(d, fmt.Sprintf("%d-x%g", seed, speed))
		os.MkdirAll(dir, 0o755)
	}
	p := filepath.Join(dir, "history.jsonl")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	seq := 0
	emit := func(r map[string]any) int {
		seq++
		r["seq"] = seq
		b, _ := json.Marshal(r)
		f.Write(append(b, '\n'))
		return seq
	}
	ns := func() int64 { return int64(spent * 1e9) }
	exists := map[string]bool{}
	nextTick := 0.0
	for spent < plan.Seconds() {
		for ; nextTick <= spent; nextTick += 300 {
			for _, n := range g.m.order {
				if exists[n] {
					emit(map[string]any{"kind": "observe", "client": "c1", "verb": "resource_sample", "volume": n, "mono_ns": ns(),
						"result": map[string]any{"kind": "volume", "volume": n, "objects": 10, "state": "active", "store_dir": n + "-0123abcd", "absent": map[string]any{}}})
				}
			}
		}
		o, ok := g.Next()
		if !ok {
			t.Fatalf("seed %d: ended %q after %.1f h", seed, g.Ended(), spent/3600)
		}
		out := answer(o)
		if o.Action == "v3_op_observe" {
			emit(map[string]any{"kind": "observe", "client": "c1", "verb": "observe", "volume": o.Volume, "mono_ns": ns(), "result": map[string]any{}})
			spent += cost[o.Action] / speed
			g.Learn(o, out)
			g.m.Observed(leaseRec(o.Volume, "expired"))
			continue
		}
		// As the typed actions record them: the verb without its action
		// prefix, the operation's params as its args (a restore names its
		// source snapshot and its target).
		verb := strings.TrimPrefix(o.Action, "v3_op_")
		args := map[string]any{}
		for k, v := range o.Params {
			args[k] = v
		}
		inv := emit(map[string]any{"kind": "invoke", "client": "gen", "op": "Gen." + o.Action, "verb": verb, "volume": o.Volume, "mono_ns": ns(), "args": args})
		spent += cost[o.Action] / speed
		emit(map[string]any{"kind": "complete", "client": "gen", "op": "Gen." + o.Action, "verb": verb, "volume": o.Volume, "of": inv, "outcome": out, "mono_ns": ns(), "result": map[string]any{}})
		g.Learn(o, out)
		if out == tr.OutcomeOK {
			switch o.Action {
			case "v3_op_create":
				exists[o.Volume] = true
			case "v3_op_restore":
				exists[o.Params["target_volume"]] = true
			case "v3_op_delete":
				exists[o.Volume] = false
			}
		}
	}
	emit(map[string]any{"kind": "end", "mono_ns": ns() + 1, "result": map[string]any{"open_invocations": 0}})
	for _, n := range g.m.Notes() {
		if strings.HasPrefix(n, "RG ") {
			t.Logf("seed %d x%g: %s", seed, speed, n)
		}
	}
	return p
}

// rgObjects is RG's judgment of each objects series of a history: judged
// (comparable or idle) or not judged for its late window's load, and the
// series too short to judge.
type rgObjects struct {
	comparable, idle, short int
	excluded                int // RG's excluded: late delete (a delete in a judged series' late window)
	notJudged               []string
}

func judgeRGObjects(t *testing.T, history string) rgObjects {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python: the checker cannot judge the dry run")
		}
	}
	// A fresh result: one an earlier run left is removed first, so a
	// checker that writes none fails here instead of reading it.
	out := filepath.Join(filepath.Dir(history), "checks.json")
	if err := os.Remove(out); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	end, err := checkerEnd(t)
	if err != nil {
		t.Fatal(err)
	}
	b, err := runBounded(end, py, "-I", filepath.Join("..", "..", "checkers", "history_check.py"), history, "--json", out, "--checkers", "RG")
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("checker: killed at its bound\n%s", b)
	}
	if err != nil {
		if _, ok := err.(*exec.ExitError); !ok {
			t.Fatalf("checker: %v\n%s", err, b)
		}
	}
	if b, err = os.ReadFile(out); err != nil {
		t.Fatal(err)
	}
	var all map[string]struct {
		Findings []string `json:"findings"`
		Coverage struct {
			Objects struct {
				NotJudged int                       `json:"not_judged"`
				Excluded  *int                      `json:"excluded_late_delete"`
				Load      map[string]map[string]any `json:"load"`
			} `json:"objects"`
		} `json:"coverage"`
	}
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	rg := all["RG"]
	var r rgObjects
	r.short = rg.Coverage.Objects.NotJudged
	if rg.Coverage.Objects.Excluded == nil {
		t.Fatalf("RG reports no excluded_late_delete count")
	}
	r.excluded = *rg.Coverage.Objects.Excluded
	for owner, det := range rg.Coverage.Objects.Load {
		switch {
		case det["comparable"] == true:
			r.comparable++
		case det["idle"] != nil:
			r.idle++
		default:
			r.notJudged = append(r.notJudged, owner)
		}
	}
	for _, f := range rg.Findings {
		if (strings.HasPrefix(f, "objects ") && strings.Contains(f, "its bound not judged")) || strings.HasPrefix(f, "excluded: late delete") {
			t.Logf("%s", f)
		}
		if strings.HasPrefix(f, "IDLE GROWTH") || strings.HasPrefix(f, "UNBOUNDED") {
			t.Errorf("a flat series failed: %s", f)
		}
	}
	return r
}

// The soak's generator keeps RG reachable: in a dry run of its 24 h plan,
// every pool volume's objects series long enough to judge has a late window
// either comparable to its early hours or free of operations (RG-IDLE), so
// RG judges each one; none is left between the two. Red: the generator
// before the late window (random moves to the end, a delete whenever drawn)
// leaves series not judged.
func TestSoak24hEveryObjectsSeriesIsJudged(t *testing.T) {
	for _, speed := range []float64{1, 34.0 / 24} {
		for _, seed := range []uint64{1, 2, 20261216} {
			r := judgeRGObjects(t, rgDryRun(t, seed, speed))
			t.Logf("seed %d x%.2f: objects series judged comparable %d, idle %d; too short %d; excluded (late delete) %d; not judged %d %v",
				seed, speed, r.comparable, r.idle, r.short, r.excluded, len(r.notJudged), r.notJudged)
			if len(r.notJudged) != 0 || r.comparable == 0 || r.excluded != 0 {
				t.Errorf("seed %d x%.2f: %d objects series not judged (late window neither comparable nor idle): %v; comparable %d; excluded (late delete) %d",
					seed, speed, len(r.notJudged), r.notJudged, r.comparable, r.excluded)
			}
		}
	}
}
