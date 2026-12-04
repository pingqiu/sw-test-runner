package v3block

import (
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

const soak24hScenario = "../../scenarios/v3block/soak-24h.yaml"

// The 24 h soak loads with its seeded generator, its coding session and its
// resource sampler in ONE parallel phase (the engine runs a phase's actions
// at once and waits for all), the session on its own volume outside the
// generator's pool and fault targets, the sampler ending when both write
// their end records (bounded by its duration), and the judge naming the
// deciding checkers and RG.
func TestSoak24hLoadsWithItsThreeActionsInOneParallelPhase(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	RegisterPack(r)
	if p := tr.ValidateVars(s, r); len(p) != 0 {
		t.Fatalf("refused at load: %v", p)
	}
	if s.Timeout.Duration != 28*time.Hour {
		t.Errorf("timeout %v, want 28h", s.Timeout.Duration)
	}
	for k, want := range map[string]string{"gen_ops": "135000", "gen_seconds": "86400", "faults": "0.024", "fault_master_outage": "0.0096", "fault_during": "v3_op_write v3_op_snapshot",
		"fault_store": "weed-filer", "checkers": "C0,C1,C2,C3,C5,C6,C7,DUR,MO,RG", "exclusive": "true", "commit": "97657445e888403b358df98025b940e16b27cfe9",
		"edit_file": "src/shared/util.js", "checkpoint": "every", "interval_seconds": "30", "keep_last": "8", "sample_interval_seconds": "60",
		"plan_seconds": "86400", "session_seconds": "94800"} {
		if s.Env[k] != want {
			t.Errorf("env %s = %q, want %q", k, s.Env[k], want)
		}
	}
	var soak *tr.Phase
	for i := range s.Phases {
		if s.Phases[i].Name == "soak" {
			soak = &s.Phases[i]
		}
	}
	if soak == nil || !soak.Parallel {
		t.Fatalf("no parallel phase soak: %+v", soak)
	}
	got := map[string]tr.Action{}
	for _, a := range soak.Actions {
		got[a.Action] = a
	}
	if len(soak.Actions) != 3 || got["v3_gen_run"].Action == "" || got["v3_op_session"].Action == "" || got["v3_sample_resources"].Action == "" {
		t.Fatalf("phase soak runs %v, want v3_gen_run, v3_op_session and v3_sample_resources", soak.Actions)
	}
	gen, ses, smp := got["v3_gen_run"], got["v3_op_session"], got["v3_sample_resources"]
	if strings.Contains(" "+s.Env["gen_pool"]+" ", " "+ses.Params["volume"]+" ") || ses.Params["volume"] == "" {
		t.Errorf("the session's volume %q is in the generator's pool", ses.Params["volume"])
	}
	for _, p := range strings.Fields(s.Env["fault_processes"]) {
		if p == "blockvolume:"+ses.Params["volume"] {
			t.Errorf("the session's holder is a fault target: %s", p)
		}
	}
	for k, want := range map[string]string{"seed": "{{ gen_seed }}", "ops": "{{ gen_ops }}", "fault_master_outage": "{{ fault_master_outage }}", "checkers": "{{ checkers }}"} {
		if gen.Params[k] != want {
			t.Errorf("v3_gen_run %s = %q, want %q", k, gen.Params[k], want)
		}
	}
	for k, want := range map[string]string{"checkpoint": "{{ checkpoint }}", "interval_seconds": "{{ interval_seconds }}", "keep_last": "{{ keep_last }}",
		"commit": "{{ commit }}", "npm_cache": "{{ npm_cache }}", "env.HUSKY": "0", "env.EDIT_FILE": "{{ edit_file }}",
		"plan_seconds": "{{ plan_seconds }}", "session_seconds": "{{ session_seconds }}"} {
		if ses.Params[k] != want {
			t.Errorf("v3_op_session %s = %q, want %q", k, ses.Params[k], want)
		}
	}
	if smp.Params["until"] != "gen_coverage session_end" || smp.Params["interval_seconds"] != "{{ sample_interval_seconds }}" || smp.Params["duration_seconds"] == "" {
		t.Errorf("v3_sample_resources %v", smp.Params)
	}
	judged := false
	for _, ph := range s.Phases {
		for _, a := range ph.Actions {
			if strings.HasSuffix(a.Params["env.CHECK"], "/checkers/history_check.py") && strings.Contains(a.Params["cmd"], `--checkers "{{ checkers }}"`) {
				judged = true
			}
		}
	}
	if !judged {
		t.Error("no judge step passing --checkers from the env")
	}
}
