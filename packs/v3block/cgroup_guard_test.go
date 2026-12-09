package v3block

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// In a cgroup run every runner call is born in a tool leaf that ends when
// the call returns. A declared command runs detached in an operation leaf
// ended at its rc, so nothing it starts may be needed after it: no command
// may detach a process itself, and a command that calls an ownership verb
// whose child outlives the call (pause, cut, spawn, claim) must be one
// whose child the script places in the daemon leaf, listed here. A later
// action cannot add either in silence.
func TestNoDeclaredCommandLeavesAProcessUnplaced(t *testing.T) {
	var f struct {
		Actions []map[string]any `json:"actions"`
	}
	if err := json.Unmarshal(actionsJSON, &f); err != nil {
		t.Fatal(err)
	}
	detach := regexp.MustCompile(`\bsetsid\b|\bnohup\b|\bdisown\b|\bdaemon(ize)?\b|(^|[^&>|0-9])&([^&>]|$)`)
	outliving := map[string]bool{"pause": true, "cut": true, "spawn": true, "claim": true}
	placed := map[string]string{"v3_op_fault_apply_store": "pause", "v3_op_fault_apply_net": "cut"}
	var words func(v any, out *[]string)
	words = func(v any, out *[]string) {
		switch x := v.(type) {
		case string:
			*out = append(*out, x)
		case []any:
			for _, e := range x {
				words(e, out)
			}
		case map[string]any:
			for _, e := range x {
				words(e, out)
			}
		}
	}
	seen := map[string]bool{}
	for _, a := range f.Actions {
		name, _ := a["action"].(string)
		vs, _ := a["variants"].([]any)
		for i, v := range vs {
			vm, _ := v.(map[string]any)
			var w []string
			words(vm["command"], &w)
			for j, s := range w {
				if detach.MatchString(s) {
					t.Errorf("%s variant %d: the command word %q detaches a process: in a cgroup run it ends with the operation's leaf", name, i, s)
				}
				if strings.Contains(s, "{{config.own_script}}") && j+1 < len(w) && outliving[w[j+1]] {
					seen[name] = true
					if placed[name] != w[j+1] {
						t.Errorf("%s variant %d: the ownership verb %q leaves a process past the call: the script must place it in the daemon leaf, then list it here", name, i, w[j+1])
					}
				}
			}
		}
	}
	if len(seen) != len(placed) {
		t.Errorf("%d actions with a placed ownership call found, %d listed: the list is stale", len(seen), len(placed))
	}
}

// A scenario that starts a cgroup run (v3_cgroup_start) and uses an action
// whose children would outlive their call without a place (the Go daemon
// starts, the volume set's holder starts and its host) is refused at load:
// in the run they would end with their call's tool leaf. Without the
// cgroup run the same actions load.
func TestACgroupRunWithAnUnplacedLaunchIsRefusedAtLoad(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	load := func(y string) []error {
		t.Helper()
		s, err := tr.Parse([]byte(y))
		if err != nil {
			t.Fatal(err)
		}
		return tr.ValidateVars(s, r)
	}
	refused := func(errs []error) bool {
		for _, e := range errs {
			if strings.Contains(e.Error(), "cgroup run") && strings.Contains(e.Error(), "outlive") {
				return true
			}
		}
		return false
	}
	const head = "name: %s\ntimeout: 1m\ntopology: {nodes: {host: {is_local: true}}}\nphases:\n  - name: p\n    actions:\n"
	cg := "      - {action: v3_cgroup_start, node: host}\n"
	for _, a := range []string{"v3_start_blockmaster", "v3_start_blockvolume", "v3_start_blockcsi", "v3_vs_attach", "v3_vs_restart", "v3_vs_move", "v3_vs_host"} {
		step := fmt.Sprintf("      - {action: %s, node: host}\n", a)
		if errs := load(fmt.Sprintf(head, "cg") + cg + step); !refused(errs) {
			t.Errorf("%s in a cgroup run: not refused at load (%v)", a, errs)
		}
		if errs := load(fmt.Sprintf(head, "plain") + step); refused(errs) {
			t.Errorf("%s without a cgroup run: refused (%v)", a, errs)
		}
	}
	if errs := load(fmt.Sprintf(head, "ok") + cg + "      - {action: v3_op_create, node: host, volume: v1}\n"); refused(errs) {
		t.Errorf("a typed operation in a cgroup run: refused (%v)", errs)
	}
}

// A cgroup run is launched under a delegated systemd scope, so every
// process it starts carries INVOCATION_ID, and blockvolume refuses
// --volume-lock-dir-test-only under systemd. A scenario that starts a cgroup
// run with lock_dirs_test_only "true" (its own env, or an -env override,
// applied before load) is refused at load: each holder start would exit 2.
// Without a cgroup run, or with "false", it loads. The shipped cgroup-run
// scenarios load as they are.
func TestACgroupRunWithTestOnlyLockDirsIsRefusedAtLoad(t *testing.T) {
	r := tr.NewRegistry()
	RegisterPack(r)
	load := func(s *tr.Scenario) []error {
		t.Helper()
		return tr.ValidateVars(s, r)
	}
	parse := func(y string) *tr.Scenario {
		t.Helper()
		s, err := tr.Parse([]byte(y))
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	refused := func(errs []error) bool {
		for _, e := range errs {
			if strings.Contains(e.Error(), "lock_dirs_test_only") && strings.Contains(e.Error(), "INVOCATION_ID") {
				return true
			}
		}
		return false
	}
	const head = "name: %s\ntimeout: 1m\ntopology: {nodes: {host: {is_local: true}}}\nenv:\n  lock_dirs_test_only: %q\nphases:\n  - name: p\n    actions:\n"
	cg := "      - {action: v3_cgroup_start, node: host}\n"
	op := "      - {action: v3_op_create, node: host, volume: v1}\n"
	for _, c := range []struct {
		name, lock, steps string
		want              bool
	}{
		{"cgroup run, test-only lock dirs", "true", cg + op, true},
		{"cgroup run, the host's lock dir", "false", cg + op, false},
		{"no cgroup run, test-only lock dirs", "true", op, false},
	} {
		if got := refused(load(parse(fmt.Sprintf(head, "x", c.lock) + c.steps))); got != c.want {
			t.Errorf("%s: refused %v, want %v", c.name, got, c.want)
		}
	}
	// The operator's -env override is applied to the scenario's env before
	// load: an override to "true" is refused, one to "false" loads.
	s := parse(fmt.Sprintf(head, "x", "false") + cg + op)
	s.Env["lock_dirs_test_only"] = "true"
	if !refused(load(s)) {
		t.Error("an -env override to \"true\" in a cgroup run: not refused")
	}
	for _, f := range []string{"soak-24h.yaml", "bench-coding-session.yaml"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "scenarios", "v3block", f))
		if err != nil {
			t.Fatal(err)
		}
		if errs := load(parse(string(b))); refused(errs) {
			t.Errorf("%s as shipped: refused (%v)", f, errs)
		}
	}
}
