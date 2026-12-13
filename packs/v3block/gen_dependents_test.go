package v3block

// The restore dependents (the RestoreTarget model: AddDep, OpTomb,
// OpRelease). A restore adds its target to the source snapshot's
// dependents; the product refuses the source's delete, and the delete of
// that snapshot, while one lives (snapshot_has_dependents); the target's
// delete releases the source only when the target's roots still name its
// chunks, so the generator may not count on it: a dependent goes with the
// release (v3_op_release) after the target's delete. Against a product
// that releases nothing at the target's delete, no operation the generator
// proposes as ordinary is refused (C0's "refusal not expected").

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

	tr "github.com/pingqiu/sw-test-runner"
)

// c0Findings are C0's findings on a history, as the checker
// (checkers/history_check.py) judges it.
func c0Findings(t *testing.T, history string) []string {
	t.Helper()
	py, err := exec.LookPath("python3")
	if err != nil {
		if py, err = exec.LookPath("python"); err != nil {
			t.Skip("no python: the checker cannot judge the fake run")
		}
	}
	out := filepath.Join(filepath.Dir(history), "checks.json")
	end, err := checkerEnd(t)
	if err != nil {
		t.Fatal(err)
	}
	b, err := runBounded(end, py, "-I", filepath.Join("..", "..", "checkers", "history_check.py"), history, "--json", out, "--checkers", "C0")
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("checker: killed at its bound\n%s", b)
	}
	b, err = os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]struct {
		Findings []any `json:"findings"`
	}
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	var f []string
	for _, x := range all["C0"].Findings {
		f = append(f, fmt.Sprint(x))
	}
	return f
}

// unexpectedRefusals are the operations answered refused that their
// proposal did not expect (a gen_step with no negative).
func unexpectedRefusals(recs []tr.HistoryRecord) []string {
	var out []string
	var step map[string]any
	for _, r := range recs {
		switch {
		case r.Verb == "gen_step":
			step = r.Result
		case r.Kind == tr.HistoryComplete && step != nil:
			if r.Outcome == tr.OutcomeRefused && step["negative"] == nil {
				out = append(out, fmt.Sprintf("op %v %v %v: %v", step["opno"], step["action"], step["params"], r.Result["detail"]))
			}
			step = nil
		}
	}
	return out
}

func TestGenRunTracksRestoreDependents(t *testing.T) {
	deletes, releases := 0, 0
	for seed := 1; seed <= 8; seed++ {
		f := &fakeProduct{dependents: true}
		f.install(t)
		actx, p := genRunCtx(t)
		act := genAct("1500")
		act.Params["seed"] = fmt.Sprint(seed)
		act.Params["pool"] = "g1 g2 g3 g4 g5 g6 g7 g8 g9 g10 g11 g12"
		if _, err := v3GenRun(context.Background(), actx, act); err != nil {
			t.Fatal(err)
		}
		_ = actx.History.Close()
		recs := records(t, p)
		if bad := unexpectedRefusals(recs); len(bad) > 0 {
			t.Fatalf("seed %d: %d operations proposed as ordinary were refused, first: %v", seed, len(bad), bad[0])
		}
		if seed <= 2 {
			for _, x := range c0Findings(t, p) {
				if strings.Contains(x, "refusal not expected") {
					t.Fatalf("seed %d: C0: %s", seed, x)
				}
			}
		}
		for _, r := range recs {
			if r.Verb == "gen_step" && r.Result["negative"] == nil {
				switch r.Result["action"] {
				case "v3_op_delete":
					deletes++
				case "v3_op_release":
					releases++
				}
			}
		}
	}
	// The runs exercise the case: targets deleted and their sources released.
	if releases == 0 || deletes == 0 {
		t.Fatalf("%d deletes, %d releases proposed: the dependents were never exercised", deletes, releases)
	}
}
