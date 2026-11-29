package v3block

// v3_census_check (F4): the HEAD-write causes FM reads (checks.json net_cut
// write_causes and attach_causes) against the census of the product UNDER
// TEST, before a run that uses them starts. FM refuses a counted cause it
// does not know as UNKNOWN, so a list older than the product would turn
// every write of a new cause into "a cause off the census"; this step makes
// such a run fail its build phase instead, naming each cause that is new or
// gone.
//
// Params: product_src (required), the product checkout the run builds. The
// step reads, from that tree as built, the census rows (head-write-census.json,
// in table order) and the cause strings head_cause.go declares. It changes
// nothing and records nothing in the history; any difference, or a file it
// cannot read, fails the step.

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	tr "github.com/pingqiu/sw-test-runner"
)

const (
	censusPath    = "core/frontend/chunkstore/layout/head-write-census.json"
	headCausePath = "core/frontend/chunkstore/layout/head_cause.go"
)

var headCauseConst = regexp.MustCompile(`(?m)^\s*Cause\w+\s+HeadWriteCause\s*=\s*"([^"]+)"`)

// netCutCauses are checks.json net_cut's cause lists and where they were read.
type netCutCauses struct {
	Write  []string `json:"write_causes"`
	Attach []string `json:"attach_causes"`
	ReadAt string   `json:"causes_read_at"`
}

func readNetCutCauses(b []byte) (netCutCauses, error) {
	var d struct {
		NetCut netCutCauses `json:"net_cut"`
	}
	if err := json.Unmarshal(b, &d); err != nil {
		return netCutCauses{}, err
	}
	if len(d.NetCut.Write) == 0 || len(d.NetCut.Attach) == 0 {
		return netCutCauses{}, fmt.Errorf("checks.json net_cut names no write_causes or attach_causes")
	}
	return d.NetCut, nil
}

// censusCauses reads the census rows' causes, in table order.
func censusCauses(raw []byte) ([]string, error) {
	var c struct {
		Rows []struct {
			Cause string `json:"cause"`
		} `json:"rows"`
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(c.Rows))
	for _, r := range c.Rows {
		out = append(out, r.Cause)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the census has no rows")
	}
	return out, nil
}

// declaredCauses reads the cause strings head_cause.go declares.
func declaredCauses(src string) []string {
	var out []string
	for _, m := range headCauseConst.FindAllStringSubmatch(src, -1) {
		out = append(out, m[1])
	}
	return out
}

// minus is a's members not in b, sorted.
func minus(a, b []string) []string {
	in := map[string]bool{}
	for _, x := range b {
		in[x] = true
	}
	var out []string
	for _, x := range a {
		if !in[x] {
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}

// causeDrift lists every difference between the product's causes (the
// census rows in order, the set head_cause.go declares) and net_cut's,
// naming each cause that is new or gone.
func causeDrift(census, declared []string, nc netCutCauses) []string {
	var bad []string
	if n := minus(census, nc.Write); len(n) > 0 {
		bad = append(bad, fmt.Sprintf("cause(s) new in the census, not in write_causes: %s", strings.Join(n, ", ")))
	}
	if g := minus(nc.Write, census); len(g) > 0 {
		bad = append(bad, fmt.Sprintf("cause(s) in write_causes, gone from the census: %s", strings.Join(g, ", ")))
	}
	if len(bad) == 0 && strings.Join(census, ",") != strings.Join(nc.Write, ",") {
		bad = append(bad, fmt.Sprintf("write_causes %v are not the census rows' order %v", nc.Write, census))
	}
	if n := minus(declared, census); len(n) > 0 {
		bad = append(bad, fmt.Sprintf("cause(s) %s declares and the census rows do not: %s", headCausePath, strings.Join(n, ", ")))
	}
	if g := minus(census, declared); len(g) > 0 {
		bad = append(bad, fmt.Sprintf("cause(s) in the census rows that %s does not declare: %s", headCausePath, strings.Join(g, ", ")))
	}
	if a := minus(nc.Attach, census); len(a) > 0 {
		bad = append(bad, fmt.Sprintf("attach cause(s) not in the census: %s", strings.Join(a, ", ")))
	}
	return bad
}

func v3CensusCheck(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	src := strings.TrimSpace(act.Params["product_src"])
	if src == "" {
		return nil, fmt.Errorf("v3_census_check: product_src is required")
	}
	nc, err := readNetCutCauses(checksJSON)
	if err != nil {
		return nil, fmt.Errorf("v3_census_check: %w", err)
	}
	node, err := opNode(actx, act.Node)
	if err != nil {
		return nil, fmt.Errorf("v3_census_check: %w", err)
	}
	read := func(path string) (string, error) {
		out, stderr, code, err := node.Run(ctx, "cat -- "+shellQuote(strings.TrimRight(src, "/")+"/"+path))
		if err != nil || code != 0 {
			return "", fmt.Errorf("%s under product_src %s: exit %d %v %s", path, src, code, err, strings.TrimSpace(stderr))
		}
		return out, nil
	}
	raw, err := read(censusPath)
	if err != nil {
		return nil, fmt.Errorf("v3_census_check: %w", err)
	}
	census, err := censusCauses([]byte(raw))
	if err != nil {
		return nil, fmt.Errorf("v3_census_check: %s: %w", censusPath, err)
	}
	decl, err := read(headCausePath)
	if err != nil {
		return nil, fmt.Errorf("v3_census_check: %w", err)
	}
	if bad := causeDrift(census, declaredCauses(decl), nc); len(bad) > 0 {
		return nil, fmt.Errorf("v3_census_check: checks.json net_cut's HEAD-write causes (read at %s) are stale for the product under test (%s): %s",
			nc.ReadAt, src, strings.Join(bad, "; "))
	}
	actx.Log("  v3_census_check: %d census causes and %d attach causes match the product under test", len(census), len(nc.Attach))
	return map[string]string{"value": fmt.Sprint(len(census))}, nil
}

// netCutFaultActions are the steps that apply a net_cut fault directly; a
// generated run applies them when its fault_net_cut param is above 0.
var netCutFaultActions = map[string]bool{"v3_op_fault_apply_net": true}

// netCutNeedsCensus refuses, at load, a scenario that uses a net_cut fault
// with no v3_census_check step before its first use: FM's HEAD-write causes
// would then not be checked against the product under test. It is a
// whole-scenario rule (Registry.AddScenarioCheck), so every scenario,
// present and future, is held to it. Only a census step whose failure
// stops the run before the cut counts: one the engine may skip (when),
// whose failure it ignores (ignore_error), that races the steps of a
// parallel phase (the cut among them, or not), or that sits in an always
// phase (whose steps run on after a failure) does not, and a cut after it
// is refused, naming it. A net_cut use in an always phase is refused
// whatever comes before it: the engine runs always phases after a failed
// phase, so no census step gates it.
func netCutNeedsCensus(s *tr.Scenario) []error {
	census := false
	var ungated []string // census steps that do not gate the cut, and why
	for _, ph := range s.Phases {
		for i, act := range ph.Actions {
			if act.Action == "v3_census_check" {
				if why := censusUngated(ph, act); why != "" {
					ungated = append(ungated, fmt.Sprintf("phase %q action %d %s", ph.Name, i, why))
					continue
				}
				census = true
				continue
			}
			uses := netCutFaultActions[act.Action]
			if v, ok := act.Params["fault_net_cut"]; ok {
				v = strings.TrimSpace(v)
				if m := regexp.MustCompile(`^\{\{\s*(\w+)\s*\}\}$`).FindStringSubmatch(v); m != nil {
					v = strings.TrimSpace(s.Env[m[1]])
				}
				// No cuts: empty, "off" (the generated run's own word,
				// randomrun reads fault_net_cut "" or "off" as none) or 0.
				// Any other value is a use: it is not parsed as a number here.
				uses = uses || !(v == "" || strings.EqualFold(v, "off") || v == "0")
			}
			if uses && ph.Always {
				// The engine runs an always phase after a failed phase, the
				// census step's included: no census before it gates it.
				return []error{fmt.Errorf("scenario %q: phase %q, action %d (%s) uses a net_cut fault in an always phase: the engine runs it after a failed phase, "+
					"a failed v3_census_check included, so FM's HEAD-write causes may not have been checked against the product under test "+
					"(apply net cuts only in ordinary phases after the census)", s.Name, ph.Name, i, act.Action)}
			}
			if uses && !census {
				aside := ""
				if len(ungated) > 0 {
					aside = " (a census step that does not gate it: " + strings.Join(ungated, "; ") + ")"
				}
				return []error{fmt.Errorf("scenario %q: phase %q, action %d (%s) uses a net_cut fault and no v3_census_check step comes before it%s: "+
					"FM's HEAD-write causes would not be checked against the product under test (add v3_census_check with product_src to the build phase, "+
					"in a sequential phase, with no when and no ignore_error)",
					s.Name, ph.Name, i, act.Action, aside)}
			}
		}
	}
	return nil
}

// censusUngated says why a v3_census_check step would not stop the run
// before a later step on failure ("" when it would): the engine skips a
// step whose when does not hold, passes a step with ignore_error, runs a
// parallel phase's steps at once, and runs an always phase's steps on
// after a failure.
func censusUngated(ph tr.Phase, act tr.Action) string {
	switch {
	case act.When != nil:
		return fmt.Sprintf("carries when (%s = %q): the engine may skip it", act.When.Var, act.When.Equals)
	case act.IgnoreError:
		return "carries ignore_error: its failure would not stop the run"
	case ph.Parallel:
		return "sits in a parallel phase: it races the phase's other steps"
	case ph.Always:
		return "sits in an always phase: the steps after it run on after its failure"
	}
	return ""
}
