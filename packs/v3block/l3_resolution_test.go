package v3block

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var oneVar = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_]+)\s*\}\}`)

// resolveOnce is the engine's substitution (engine.go resolveVars): one
// pass, an unknown name left as written.
func resolveOnce(s string, vars map[string]string) string {
	return oneVar.ReplaceAllStringFunc(s, func(m string) string {
		if v, ok := vars[oneVar.FindStringSubmatch(m)[1]]; ok {
			return v
		}
		return m
	})
}

// l3Scenario is the scenario's env (raw, as the engine seeds it) and its
// actions with their params.
func l3Scenario(t *testing.T) (map[string]string, []map[string]any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scenarios", "v3block", "l3-renewal-load.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var sc struct {
		Env    map[string]string `yaml:"env"`
		Phases []struct {
			Actions []map[string]any `yaml:"actions"`
		} `yaml:"phases"`
	}
	if err := yaml.Unmarshal(raw, &sc); err != nil {
		t.Fatal(err)
	}
	var acts []map[string]any
	for _, p := range sc.Phases {
		acts = append(acts, p.Actions...)
	}
	return sc.Env, acts
}

// reservedActionField are the Action struct's own fields (types.go); every
// other key of an action is a param (Params, yaml inline), the only values
// engine.resolveAction substitutes. This helper models that substitution of
// params alone: it does not prove how timeouts resolve, nor the order in
// which save_as values are produced (checked in the scenario's own order).
var reservedActionField = map[string]bool{
	"action": true, "target": true, "replica": true, "node": true, "save_as": true,
	"ignore_error": true, "retry": true, "timeout": true, "when": true,
}

// unresolvedAfterOnePass lists the params of the given actions that still
// name a variable after the engine's one pass, with vars = the raw env, the
// run plan's and the runner's variables, and every save_as, each concrete.
func unresolvedAfterOnePass(env map[string]string, acts []map[string]any, kinds map[string]bool) []string {
	vars := map[string]string{}
	for k, v := range env {
		vars[k] = v
	}
	for _, k := range []string{"work", "master_port", "weed_master_port", "weed_volume_port", "weed_filer_port", "weed_master_grpc_port",
		"weed_volume_grpc_port", "weed_filer_grpc_port", "holder_base_port", "listeners", "slots", "subnet", "netns_name", "nft_table",
		"nqn_prefix", "artifacts_dir", "bundle_dir"} {
		vars[k] = "/concrete/" + k
	}
	vars["run_tag"], vars["host_addr"], vars["loader_host"], vars["loader_addr"] = "l3t", "10.0.0.1", "10.0.0.2", "10.0.0.2"
	for _, a := range acts {
		if s, ok := a["save_as"].(string); ok {
			vars[s] = "/concrete/saved/" + s
		}
	}
	var bad []string
	for i, a := range acts {
		kind, _ := a["action"].(string)
		if !kinds[kind] {
			continue
		}
		for k, v := range a {
			sv, ok := v.(string)
			if !ok || reservedActionField[k] {
				continue
			}
			if r := resolveOnce(sv, vars); strings.Contains(r, "{{") {
				bad = append(bad, fmt.Sprintf("action %d %s %s = %q resolves to %q", i, kind, k, sv, r))
			}
		}
	}
	sort.Strings(bad)
	return bad
}

// Every exec env value, every transfer path and the renewer's volumes-file
// path resolve to concrete values in the engine's single pass: the TLS
// directories on both hosts, the loader's run directory and the master
// address the loader dials. The same check flags the shape it replaced (an
// env alias naming another variable, which reached the exec literally).
func TestL3ParamsResolveInTheEnginesOnePass(t *testing.T) {
	env, acts := l3Scenario(t)
	kinds := map[string]bool{"exec": true, "collect_path": true, "upload_path": true, "v3_renew_volumes": true}
	if bad := unresolvedAfterOnePass(env, acts, kinds); len(bad) > 0 {
		t.Fatalf("params left unresolved by the engine's one pass:\n  %s", strings.Join(bad, "\n  "))
	}
	// The consumers: the loader's TLS directory reaches the key generation,
	// the transfers and the renewer as one concrete path.
	seen := map[string]int{}
	for _, a := range acts {
		for k, v := range a {
			if sv, ok := v.(string); ok && strings.Contains(sv, "{{ loader_dir }}/tls") {
				seen[a["action"].(string)+" "+k]++
			}
		}
	}
	for _, want := range []string{"exec env.LTLS", "collect_path path", "upload_path dest"} {
		if seen[want] == 0 {
			t.Errorf("no %s names {{ loader_dir }}/tls (seen %v)", want, seen)
		}
	}
	old := map[string]string{"loader_work": "/root/l3-load-{{ run_tag }}", "loader_tls_dir": "{{ loader_work }}/tls"}
	refused := unresolvedAfterOnePass(old, []map[string]any{{"action": "exec", "env.LTLS": "{{ loader_tls_dir }}"}}, kinds)
	if len(refused) != 1 {
		t.Fatalf("the replaced shape (env.LTLS naming an alias of an alias): %v; want it flagged", refused)
	}
}
