package actions

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// withinActions are the handlers whose own wait is the within param: each
// gives up by it with its own outcome. A step's timeout is the engine's cap
// alone, longer than within, and never reaches a handler.
var withinActions = map[string]bool{
	"wait_role": true, "wait_lsn": true, "wait_cluster_ready": true, "wait_block_servers": true, "wait_block_primary": true,
	"wait_volume_healthy": true, "kubectl_wait_condition": true, "kubectl_rollout_status": true, "measure_recovery": true,
	"poll_shipper_state": true, "measure_rebuild": true,
}

// No handler reads the step's timeout key as its own wait: that key is the
// engine's cap, and a handler that waited by it too would race the cap.
func TestNoHandlerReadsTheStepTimeoutKey(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		isTimeout := func(e ast.Expr) bool {
			lit, ok := e.(*ast.BasicLit)
			return ok && lit.Kind == token.STRING && lit.Value == `"timeout"`
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.IndexExpr:
				if sel, ok := x.X.(*ast.SelectorExpr); ok && sel.Sel.Name == "Params" && isTimeout(x.Index) {
					bad = append(bad, fset.Position(x.Pos()).String())
				}
			case *ast.CallExpr:
				for _, a := range x.Args {
					if isTimeout(a) {
						bad = append(bad, fset.Position(x.Pos()).String())
					}
				}
			}
			return true
		})
	}
	if len(bad) != 0 {
		t.Fatalf("a handler reads the step's timeout key as its own wait (%d): %s", len(bad), strings.Join(bad, ", "))
	}
}

// A handler's own give-up (within) that comes before the step's cap ends
// the step with the handler's own outcome: not Capped; under ignore_error
// the run PASSes.
func TestWithinGivesUpBeforeTheStepCap(t *testing.T) {
	for _, ignore := range []bool{true, false} {
		src := `name: within
timeout: 30s
env:
  master_url: "http://127.0.0.1:1"
phases:
  - name: wait
    actions:
      - action: wait_block_primary
        name: v1
        not: "old:1"
        within: 300ms
        timeout: 3s
        ignore_error: ` + strconv.FormatBool(ignore) + "\n"
		s, err := tr.Parse([]byte(src))
		if err != nil {
			t.Fatal(err)
		}
		registry := tr.NewRegistry()
		RegisterDevOpsActions(registry)
		began := time.Now()
		result := tr.NewEngine(registry, nil).Run(context.Background(), s, &tr.ActionContext{Scenario: s, Vars: map[string]string{}, Log: func(string, ...interface{}) {}})
		a := result.Phases[0].Actions[0]
		if result.Capped || a.Capped || strings.Contains(result.Error, "capped") {
			t.Errorf("ignore_error %v: capped (%v %v %q): the handler's own give-up came first", ignore, result.Capped, a.Capped, result.Error)
		}
		if !strings.Contains(a.Error, "300ms") {
			t.Errorf("ignore_error %v: the step's error %q does not name its own give-up (within 300ms)", ignore, a.Error)
		}
		if want := map[bool]tr.ResultStatus{true: tr.StatusPass, false: tr.StatusFail}[ignore]; result.Status != want {
			t.Errorf("ignore_error %v: status %s, want %s", ignore, result.Status, want)
		}
		if took := time.Since(began); took > 2*time.Second {
			t.Errorf("ignore_error %v: took %s: the give-up is within, not the cap", ignore, took)
		}
	}
}

// The step's timeout never reaches a handler: a scenario's timeout key is
// the step's cap (Action.Timeout), never a param, and a step built with a
// timeout param is refused, naming within.
func TestStepTimeoutNeverReachesAHandler(t *testing.T) {
	s, err := tr.Parse([]byte("name: p\nphases:\n  - name: a\n    actions:\n      - action: wait_role\n        within: 5s\n        timeout: 8s\n"))
	if err != nil {
		t.Fatal(err)
	}
	a := s.Phases[0].Actions[0]
	if _, ok := a.Params["timeout"]; ok || a.Timeout != "8s" || a.Params["within"] != "5s" {
		t.Fatalf("parsed: timeout %q params %v", a.Timeout, a.Params)
	}
	registry := tr.NewRegistry()
	RegisterDevOpsActions(registry)
	built := &tr.Scenario{Name: "built", Phases: []tr.Phase{{Name: "a", Actions: []tr.Action{{Action: "wait_block_primary",
		Params: map[string]string{"name": "v1", "not": "old:1", "master_url": "http://127.0.0.1:1", "timeout": "300ms"}}}}}}
	result := tr.NewEngine(registry, nil).Run(context.Background(), built, &tr.ActionContext{Scenario: built, Vars: map[string]string{}, Log: func(string, ...interface{}) {}})
	if result.Status != tr.StatusFail || !strings.Contains(result.Phases[0].Actions[0].Error, "within") {
		t.Fatalf("a timeout param: status %s error %q: refused, naming within", result.Status, result.Phases[0].Actions[0].Error)
	}
}

// Every scenario step of a within handler with a cap gives up by within
// first: within is set and shorter than the step's timeout.
func TestWithinScenariosCapAboveTheirGiveUp(t *testing.T) {
	var bad []string
	steps := 0
	for _, root := range []string{"../scenarios", "../examples"} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".yaml") {
				return err
			}
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			s, err := tr.Parse(data)
			if err != nil {
				return nil // not a scenario (a suite, an include)
			}
			for _, ph := range s.Phases {
				for _, a := range ph.Actions {
					if !withinActions[a.Action] || a.Timeout == "" {
						continue
					}
					steps++
					cap, err1 := time.ParseDuration(a.Timeout)
					within, err2 := time.ParseDuration(a.Params["within"])
					if err1 != nil || err2 != nil || within >= cap {
						bad = append(bad, p+": "+a.Action+" within "+a.Params["within"]+" timeout "+a.Timeout)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if steps == 0 {
		t.Fatal("no step of a within handler found: the walk read nothing")
	}
	if len(bad) != 0 {
		t.Fatalf("%d of %d step(s) whose cap is not above their own give-up (within):\n%s", len(bad), steps, strings.Join(bad, "\n"))
	}
}
