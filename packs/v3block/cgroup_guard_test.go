package v3block

import (
	"encoding/json"
	"fmt"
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
