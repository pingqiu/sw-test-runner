package v3block

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The geometry S1's chunk count is computed with: the holder's block size
// (the attach's --durable-blocksize 4096, product/actions.json) and the
// product's chunk size (ChunkBytes 4 MiB).
const (
	t5BlockBytes = 4096
	t5ChunkBytes = 4 << 20
	// S1's floor: a cut that stages a few hundred chunks takes seconds.
	t5S1MinChunks = 300
	// S1's sampling: about every 5 ms.
	t5S1MaxSampleMS = 5
)

// t5Resolved runs s through the engine for one cell with every action
// stubbed and returns each step as its handler saw it (params resolved), in
// order.
func t5Resolved(t *testing.T, s *tr.Scenario, cell string) []tr.Action {
	t.Helper()
	s.Env["product_src_old"], s.Env["product_src_new"], s.Env["runner_src"], s.Env["weed"] = "/old", "/new", "/runner", "/bin/weed"
	s.Env["cell"] = cell
	s.Env["bundle_dir"], s.Env["artifacts_dir"], s.Env["run_id"] = "/bundle", "/bundle/artifacts", "run-1"
	var mu sync.Mutex
	var steps []tr.Action
	handler := func(_ context.Context, _ *tr.ActionContext, a tr.Action) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		steps = append(steps, a)
		return map[string]string{"value": "ok"}, nil
	}
	r := tr.NewRegistry()
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if !r.Has(a.Action) {
				r.RegisterFunc(a.Action, tr.TierCore, handler)
			}
		}
	}
	actx := &tr.ActionContext{Scenario: s, Vars: map[string]string{"work": "/w", "master_port": "1", "weed_filer_grpc_port": "2", "nqn_prefix": "nqn.x-", "holder_base_port": "3",
		"weed_master_port": "4", "weed_master_grpc_port": "5", "weed_volume_port": "6", "weed_volume_grpc_port": "7", "weed_filer_port": "8",
		"slots": "21 31", "listeners": "-/127.0.0.1/1", "netns_name": "cut-x"}, Log: func(string, ...interface{}) {}}
	if res := tr.NewEngine(r, nil).Run(context.Background(), s, actx); res.Status != tr.StatusPass {
		t.Fatalf("status %s error %q", res.Status, res.Error)
	}
	return steps
}

// t5S1CutProblems lists why s's S1 run does not give its counters trigger a
// cut long enough to sample in flight: exactly one cut kill; the volume of
// the holder it kills (blockvolume:<i> is volume i of v3_op_spec) created
// and attached with one geometry (size_bytes = durable_blocks x 4096) before
// it; written, after that volume's last cut and before the kill, in at least
// t5S1MinChunks distinct 4 MiB chunks, every lba inside the volume; the kill
// sampling every t5S1MaxSampleMS ms or less.
func t5S1CutProblems(t *testing.T, s *tr.Scenario) []string {
	t.Helper()
	steps := t5Resolved(t, s, "S1")
	var probs []string
	var names []string
	kill := -1
	for i, a := range steps {
		switch a.Action {
		case "v3_op_spec":
			names = strings.Fields(a.Params["volumes"])
		case "v3_op_kill_cut":
			if kill >= 0 {
				probs = append(probs, fmt.Sprintf("a second cut kill at step %d", i))
			}
			kill = i
		}
	}
	if kill < 0 {
		return append(probs, "no cut kill in the S1 run")
	}
	k := steps[kill]
	if ms, err := strconv.Atoi(k.Params["sample_ms"]); err != nil || ms < 1 || ms > t5S1MaxSampleMS {
		probs = append(probs, fmt.Sprintf("the cut kill samples at sample_ms %q, not 1..%d ms", k.Params["sample_ms"], t5S1MaxSampleMS))
	}
	if k.Params["trigger"] != "counters" {
		probs = append(probs, fmt.Sprintf("the cut kill's trigger is %q, not counters", k.Params["trigger"]))
	}
	i, err := strconv.Atoi(strings.TrimPrefix(k.Params["process"], "blockvolume:"))
	if err != nil || !strings.HasPrefix(k.Params["process"], "blockvolume:") || i < 0 || i >= len(names) {
		return append(probs, fmt.Sprintf("the cut kill's process %q is no holder of %q", k.Params["process"], names))
	}
	vol := names[i]
	var size, blocks uint64
	var lbas []string
	for _, a := range steps[:kill] {
		if a.Params["volume"] != vol {
			continue
		}
		switch a.Action {
		case "v3_op_create":
			size, _ = strconv.ParseUint(a.Params["size_bytes"], 10, 64)
		case "v3_op_attach":
			blocks, _ = strconv.ParseUint(a.Params["durable_blocks"], 10, 64)
		case "v3_op_cut":
			lbas = nil // the writes before a completed cut are no longer dirty
		case "v3_op_write":
			lbas = append(lbas, strings.Fields(a.Params["lbas"])...)
		}
	}
	if size == 0 || blocks == 0 || size != blocks*t5BlockBytes || size%t5ChunkBytes != 0 {
		probs = append(probs, fmt.Sprintf("%s: size_bytes %d and durable_blocks %d are not one geometry of whole 4 MiB chunks", vol, size, blocks))
	}
	chunks := map[uint64]bool{}
	for _, l := range lbas {
		n, err := strconv.ParseUint(l, 10, 64)
		if err != nil || n >= blocks {
			probs = append(probs, fmt.Sprintf("%s: lba %q is outside its %d blocks", vol, l, blocks))
			continue
		}
		chunks[n*t5BlockBytes/t5ChunkBytes] = true
	}
	if len(chunks) < t5S1MinChunks {
		probs = append(probs, fmt.Sprintf("%s: %d dirty chunks before the cut kill, want at least %d", vol, len(chunks), t5S1MinChunks))
	}
	return probs
}

// S1's counters trigger needs a cut that stages for seconds: on real
// hardware v1's cut of four dirty chunks staged in about 214 ms and 887
// status samples about 35 ms apart never saw it in flight. Coverage is still
// the kill's two typed HEAD reads; this only makes the cell exercisable.
//
// Red controls: the S1 kill on v1's holder (16 MiB, v1_lbas: 4 chunks), S1
// writing v1_lbas on its own volume, and the kill without sample_ms each
// fail. The scenario before this change failed the check as a whole.
func TestT5S1CutStagesLongEnough(t *testing.T) {
	parse := func() *tr.Scenario {
		s, err := tr.ParseFile(t5Scenario)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if probs := t5S1CutProblems(t, parse()); len(probs) != 0 {
		t.Fatalf("S1's cut is not long enough to sample: %q", probs)
	}
	steps := t5Resolved(t, parse(), "S1")
	n := 0
	for _, a := range steps {
		if a.Action == "v3_op_write" && a.Params["round"] == "s1" {
			n = len(strings.Fields(a.Params["lbas"]))
		}
	}
	t.Logf("S1 writes %d lbas", n)

	for name, c := range map[string]struct {
		edit func(s *tr.Scenario)
		want string
	}{
		"the kill on v1's holder": {func(s *tr.Scenario) { t5S1Kill(t, s).Params["process"] = "blockvolume:0" }, "v1: 4 dirty chunks"},
		"v1_lbas on S1's volume":  {func(s *tr.Scenario) { s.Env["s1_lbas"] = s.Env["v1_lbas"] }, "v4: 4 dirty chunks"},
		"no sample_ms":            {func(s *tr.Scenario) { delete(t5S1Kill(t, s).Params, "sample_ms") }, `sample_ms ""`},
		"sample_ms 20":            {func(s *tr.Scenario) { s.Env["s1_sample_ms"] = "20" }, `sample_ms "20"`},
		"an lba past the volume":  {func(s *tr.Scenario) { s.Env["s1_lbas"] += " 327680" }, `lba "327680" is outside`},
	} {
		s := parse()
		c.edit(s)
		if probs := t5S1CutProblems(t, s); !strings.Contains(strings.Join(probs, "\n"), c.want) {
			t.Errorf("red control %s: problems %q, want %q", name, probs, c.want)
		}
	}
}

// t5S1Kill is the S1 run's cut kill step of s, to edit.
func t5S1Kill(t *testing.T, s *tr.Scenario) *tr.Action {
	t.Helper()
	for pi := range s.Phases {
		for ai := range s.Phases[pi].Actions {
			if a := &s.Phases[pi].Actions[ai]; a.Action == "v3_op_kill_cut" && a.When != nil && a.When.Equals == "S1" {
				return a
			}
		}
	}
	t.Fatal("no S1 cut kill")
	return nil
}
