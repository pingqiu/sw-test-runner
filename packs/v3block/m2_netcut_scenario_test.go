package v3block

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// m2-netcut: the random run over T8's topology with net cuts on. Its order
// (the plan, the guard, the claim, the preflights around netns-up, the
// build, the store, the spec placing host 0, blockmaster with the relay,
// v3_gen_run, the teardown, the judge with the run header's deviation, the
// checkers and the span check), its gates, the params reaching v3_gen_run,
// and the default seed's cut count (1..2); every action registered.
func TestM2NetCutScenario(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/m2-netcut.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	actions.RegisterSystemActions(r)
	RegisterPack(r)
	var order []string
	var gen, spec tr.Action
	var guard, guardExcl, judge string
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if !r.Has(a.Action) {
				t.Errorf("phase %s: action %s is not registered", p.Name, a.Action)
			}
			cmd := a.Params["cmd"]
			for k, v := range a.Params {
				if strings.HasPrefix(k, "env.") {
					cmd += "\n" + v
				}
			}
			step := a.Action
			switch {
			case a.Action == "exec" && strings.Contains(cmd, "without cut_volumes"):
				step, guard, guardExcl = "guard", a.Params["cmd"], a.Params["env.EXCL"]
			case a.Action == "exec":
				step = ""
				for _, k := range [][2]string{{" claim ", "claim"}, {" preflight ", "preflight"}, {" netns-up ", "netns-up"}, {"go build", "build"},
					{"weed-master", "store"}, {`spawn "$WORK" "$TOK" blockmaster`, "blockmaster"}, {"relay-master", "relay"}, {" teardown ", "teardown"},
					{"history_check.py", "judge"}} {
					if strings.Contains(cmd, k[0]) {
						step += k[1]
					}
				}
				if strings.Contains(cmd, "history_check.py") {
					judge = cmd
				}
			case a.Action == "v3_gen_run":
				gen = a
			case a.Action == "v3_op_spec":
				spec = a
			}
			if step != "" && step != "collect_path" {
				order = append(order, step)
			}
		}
	}
	want := "v3_run_plan guard claim preflight netns-up preflight build v3_census_check store v3_op_spec blockmasterrelay v3_gen_run teardown v3_run_header v3_history_end judge"
	if got := strings.Join(order, " "); got != want {
		t.Fatalf("order\n got %s\nwant %s", got, want)
	}
	if guardExcl != "{{ exclusive }}" {
		t.Errorf("the guard does not read exclusive: %q", guardExcl)
	}
	if s.Env["checkers"] != "C0,C1,C6,NH" || s.Env["exclusive"] != "true" {
		t.Errorf("checkers %q, exclusive %q", s.Env["checkers"], s.Env["exclusive"])
	}
	for k, v := range map[string]string{"fault_net_cut": "{{ fault_net_cut }}", "fault_net_cut_host": "{{ fault_net_cut_host }}", "cut_volumes": "{{ cut_volumes }}",
		"fault_restart_within": "{{ fault_restart_within }}", "fault_healthy_wait": "{{ fault_healthy_wait }}", "checkers": "{{ checkers }}"} {
		if gen.Params[k] != v {
			t.Errorf("v3_gen_run %s %q, want %q", k, gen.Params[k], v)
		}
	}
	if spec.Params["cut_volumes"] != "{{ cut_volumes }}" || spec.Params["cut_master"] != "{{ cut_master }}" || spec.Params["cut_netns"] != "{{ netns_name }}" {
		t.Errorf("v3_op_spec %v", spec.Params)
	}
	if s.Env["fault_net_cut_host"] != "host0" || s.Env["deviation"] != "the holder-host identity check (INV-AUTH-HOLDER-IDENTITY-001) is not exercised; host 0 is registered with the relay's address too" {
		t.Errorf("host %q, deviation %q", s.Env["fault_net_cut_host"], s.Env["deviation"])
	}
	if !strings.Contains(judge, "cut-span-check.py") || s.Env["fault_healthy_wait"] != "95" {
		t.Errorf("the judge runs no span check with the heal's wait: %q", judge)
	}
	// The default seed draws one or two cuts.
	atoi := func(k string) int { n, _ := strconv.Atoi(s.Env[k]); return n }
	seed, _ := strconv.ParseUint(s.Env["gen_seed"], 10, 64)
	rate, _ := strconv.ParseFloat(s.Env["fault_net_cut"], 64)
	g, err := NewGenerator(GenConfig{Seed: seed, Ops: atoi("gen_ops"), Pool: strings.Fields(s.Env["gen_pool"]), Blocks: atoi("gen_blocks"),
		RestartWithin: atoi("fault_restart_within"), NetCut: rate, NetCutHost: "host0", NetCutVolumes: strings.Fields(s.Env["cut_volumes"])})
	if err != nil {
		t.Fatal(err)
	}
	cuts := 0
	for _, e := range g.Schedule().Events {
		if e.Action == randomrun.FaultNetCut {
			cuts++
		}
	}
	if cuts < 1 || cuts > 2 {
		t.Fatalf("the default seed draws %d cuts", cuts)
	}

	// The guard: net cuts without cut_volumes or without the topology are
	// refused (exit 2); without net cuts, or with both, it passes.
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash: the guard's controls not run")
	}
	for _, c := range []struct {
		nc, cv, ra, host, excl string
		code                   int
	}{
		{"0.03", "v01", "10.88.21.1", "host0", "true", 0},
		{"off", "", "", "", "true", 0},
		{"0.03", "", "10.88.21.1", "host0", "true", 2},
		{"0.03", "v01", "{{ cut_root_addr }}", "host0", "true", 2},
		{"0.03", "v01", "", "host0", "true", 2},
		{"0.03", "v01", "10.88.21.1", "host1", "true", 2},
		// The exclusive override is refused: the scenario's timing and
		// topology need the host alone.
		{"0.03", "v01", "10.88.21.1", "host0", "false", 2},
		{"off", "", "", "", "false", 2},
		{"0.03", "v01", "10.88.21.1", "host0", "", 2},
	} {
		cmd := exec.Command(bash, "-c", guard)
		cmd.Env = append(cmd.Environ(), "NC="+c.nc, "CV="+c.cv, "RA="+c.ra, "HOST="+c.host, "EXCL="+c.excl)
		code := 0
		if err := cmd.Run(); err != nil {
			e, ok := err.(*exec.ExitError)
			if !ok {
				t.Fatal(err)
			}
			code = e.ExitCode()
		}
		if code != c.code {
			t.Errorf("guard %+v: exit %d", c, code)
		}
	}
}

// v3_gen_run refuses net cuts without the T8 topology (v3_op_spec placed no
// host in a namespace) or with another cut host, before it runs anything.
func TestGenRunRefusesNetCutsWithoutTheTopology(t *testing.T) {
	act := tr.Action{Action: "v3_gen_run", Params: map[string]string{"seed": "2", "ops": "10", "pool": "v01 v02", "blocks": "8",
		"fault_net_cut": "0.1", "fault_net_cut_host": "host0", "cut_volumes": "v01", "fault_restart_within": "4"}}
	h, err := tr.OpenHistory(t.TempDir() + "/h.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	run := func(vars map[string]string, host string) error {
		a := act
		a.Params = map[string]string{}
		for k, v := range act.Params {
			a.Params[k] = v
		}
		a.Params["fault_net_cut_host"] = host
		_, err := v3GenRun(t.Context(), &tr.ActionContext{History: h, Vars: vars, Log: func(string, ...interface{}) {}}, a)
		return err
	}
	if err := run(map[string]string{}, "host0"); err == nil || !strings.Contains(err.Error(), "without the T8 topology") {
		t.Errorf("no topology: %v", err)
	}
	if err := run(map[string]string{cutSpecVar: "cut-x"}, "host1"); err == nil || !strings.Contains(err.Error(), "cut host is host0") {
		t.Errorf("another cut host: %v", err)
	}
}
