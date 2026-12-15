package v3block

import (
	"sort"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// Every typed operation the pack registers is either declared in
// product/actions.json or listed there as an exception with its reason;
// a declared action records the op id the model-to-code trace names
// (opIDs, operations.json); every error-body decoding names a path the
// outcome table has rows for; every variant cites the product.
func TestActionsDescription(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	declaredNames := map[string]bool{}
	for _, a := range blockActions.File.Actions {
		declaredNames[a.Action] = true
	}
	excepted := map[string]bool{}
	for _, x := range blockActions.File.Exceptions {
		excepted[x.Action] = true
	}
	setup := map[string]bool{}
	for _, x := range blockActions.File.RunnerSetup {
		setup[x.Action] = true
		if !r.Has(x.Action) {
			t.Errorf("runner setup %s is not registered", x.Action)
		}
	}
	var missing []string
	for _, name := range r.List() {
		typed := strings.HasPrefix(name, "v3_op_") || name == "v3_run_plan" || name == "v3_history_end"
		if typed && !declaredNames[name] && !excepted[name] && !setup[name] {
			missing = append(missing, name)
		}
	}
	for name := range declaredNames {
		if !r.Has(name) {
			missing = append(missing, name+" (declared, not registered)")
		}
	}
	for name := range excepted {
		if !r.Has(name) {
			missing = append(missing, name+" (an exception, not registered)")
		}
	}
	sort.Strings(missing)
	if len(missing) != 0 {
		t.Fatalf("neither declared nor an exception, or not registered: %v", missing)
	}

	ops := map[string]string{}
	for _, o := range genTable.Operations {
		ops[o.Action] = o.Op
	}
	paths := map[[2]string]bool{}
	for _, row := range outcomes.Rows {
		paths[[2]string{row.Action, row.Path}] = true
	}
	for _, a := range blockActions.File.Actions {
		// The action is v3_op_<verb>, or v3_op_<verb>_<case> for a declared
		// case of an action a Go handler keeps (v3_op_restart_holder).
		if a.Action != "v3_op_"+a.Verb && !strings.HasPrefix(a.Action, "v3_op_"+a.Verb+"_") {
			t.Errorf("%s: verb %q does not name the action", a.Action, a.Verb)
		}
		want := opIDs[a.Verb]
		if op, ok := actionOps[a.Action]; ok {
			want = op // a fault sharing its verb with another (faults.go actionOps)
		}
		if a.Op != want || (ops[a.Action] != "" && ops[a.Action] != a.Op) {
			t.Errorf("%s: op %q; want %q, operations.json %q", a.Action, a.Op, want, ops[a.Action])
		}
		for _, st := range a.Steps {
			if !strings.Contains(st.Cite, ".go:") {
				t.Errorf("%s: step %q cites no source line: %q", a.Action, st.Name, st.Cite)
			}
		}
		for _, v := range a.Variants {
			if !strings.Contains(v.Cite, ".go:") {
				t.Errorf("%s: variant %q cites no source line: %q", a.Action, v.Name, v.Cite)
			}
			if v.Decode.Kind != "error_body" {
				continue
			}
			action := v.Decode.Action
			if action == "" {
				action = a.Verb
			}
			if !paths[[2]string{action, v.Decode.Path}] {
				t.Errorf("%s: outcomes.json has no row for (%s, %q)", a.Action, action, v.Decode.Path)
			}
		}
	}
}
