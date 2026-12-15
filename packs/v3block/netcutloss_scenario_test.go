package v3block

import (
	"encoding/json"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/actions"
)

const lossScenario = "../../scenarios/v3block/t8-netcut-loss.yaml"

// runHeaders counts a scenario's v3_run_header steps.
func runHeaders(s *tr.Scenario) int {
	n := 0
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if a.Action == "v3_run_header" {
				n++
			}
		}
	}
	return n
}

func lossPhase(t *testing.T, s *tr.Scenario, name string) []tr.Action {
	t.Helper()
	for _, p := range s.Phases {
		if p.Name == name {
			return p.Actions
		}
	}
	t.Fatalf("no phase %s", name)
	return nil
}

// The loss scenario's steps, in FM's order: the cut, the kill only in the
// loss_kill draw (the one conditional step), a dry run before the barrier,
// the wait to its ceiling, a dry run and the move, host 1 attached and
// serving, the uncut, host 0's return, the read-back on host 1. Every action
// is registered; the run header records the deviation and the draw.
func TestT8LossScenarioSteps(t *testing.T) {
	s, err := tr.ParseFile(lossScenario)
	if err != nil {
		t.Fatal(err)
	}
	r := tr.NewRegistry()
	actions.RegisterSystemActions(r)
	RegisterPack(r)
	if n := runHeaders(s); n != 1 {
		t.Errorf("%d run headers, want exactly one", n)
	}
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if !r.Has(a.Action) {
				t.Errorf("phase %s: action %s is not registered", p.Name, a.Action)
			}
			if a.When != nil && !(a.Action == "v3_op_kill" && a.When.Var == "variant" && a.When.Equals == "loss_kill") {
				t.Errorf("phase %s: %s has a condition other than the kill draw: %+v", p.Name, a.Action, a.When)
			}
			if a.Action == "v3_run_header" && (a.Params["deviation"] != "{{ deviation }}" || a.Params["variant"] != "{{ variant }}" || a.Params["gen_seed"] != "{{ gen_seed }}") {
				t.Errorf("the run header does not record the deviation and the draw: %v", a.Params)
			}
		}
	}
	var got []string
	for _, a := range lossPhase(t, s, "sequence") {
		step := a.Action
		switch {
		case a.Action == "v3_op_force_move":
			step += ":dry=" + a.Params["dry_run"]
		case a.Action == "v3_op_kill" && a.When != nil:
			step += ":" + a.Params["process"] + ":when=" + a.When.Equals
		case a.Action == "v3_op_attach" && a.Params["host"] != "":
			step += ":host=" + a.Params["host"]
		case a.Action == "exec":
			step += ":" + a.Params["cmd"]
		case a.Action == "v3_op_read" || a.Action == "v3_op_host_return":
			step += ":" + a.Params["lbas"] + a.Params["wait_seconds"]
		}
		got = append(got, step)
	}
	want := []string{"v3_op_fault_apply_net", "v3_op_kill:blockvolume:0:when=loss_kill", "v3_op_force_move:dry=true",
		"exec:sleep {{ move_wait_seconds }}", "v3_op_force_move:dry=true", "v3_op_force_move:dry=false", "v3_op_guest_disconnect", "v3_op_attach:host=1",
		"v3_op_observe", "v3_op_read:written", "v3_op_write", "v3_op_fault_restore_net", "v3_op_host_return:{{ return_wait_seconds }}", "v3_op_read:written"}
	j := strings.Index(strings.Join(got, "\n"), "v3_op_fault_apply_net")
	if j < 0 || !strings.HasPrefix(strings.Join(got, "\n")[j:], strings.Join(want, "\n")) {
		t.Fatalf("sequence from the cut:\n%s\nwant it to start:\n%s", strings.Join(got, "\n")[max(j, 0):], strings.Join(want, "\n"))
	}
	// The relay's deviation, the architect's words kept, marked a smoke.
	if d := s.Env["deviation"]; !strings.HasPrefix(d, "harness smoke only, never a forced-move result: ") ||
		!strings.HasSuffix(d, "the holder-host identity check (INV-AUTH-HOLDER-IDENTITY-001) is not exercised; host 0 is registered with the relay's address too") {
		t.Errorf("deviation %q", d)
	}
	if s.Env["checkers"] != "C0,FM" {
		t.Errorf("checkers %q: C0 (the faults' records) and FM (the loss) gate it, C1 does not", s.Env["checkers"])
	}
}

// The loss scenario's bounds: regrant is checks.json's recovery row, the
// wait to the move passes that ceiling, and the fail-safe exceeds the
// longest cut plus the barrier (m0-own.sh cut).
func TestT8LossScenarioBounds(t *testing.T) {
	s, err := tr.ParseFile(lossScenario)
	if err != nil {
		t.Fatal(err)
	}
	var checks struct {
		Recovery []struct {
			Term    string `json:"term"`
			Seconds int    `json:"seconds"`
		} `json:"recovery"`
	}
	b, err := os.ReadFile("product/checks.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &checks); err != nil {
		t.Fatal(err)
	}
	regrant := -1
	for _, r := range checks.Recovery {
		if r.Term == "regrant" {
			regrant = r.Seconds
		}
	}
	n := func(k string) int {
		v, err := strconv.Atoi(s.Env[k])
		if err != nil {
			t.Fatalf("env %s %q", k, s.Env[k])
		}
		return v
	}
	if regrant < 0 || n("regrant_seconds") != regrant {
		t.Fatalf("regrant_seconds %s, checks.json regrant %d", s.Env["regrant_seconds"], regrant)
	}
	if n("move_wait_seconds") <= regrant {
		t.Fatalf("move_wait_seconds %d does not pass the barrier's ceiling (the cut + regrant %d)", n("move_wait_seconds"), regrant)
	}
	if n("cut_failsafe_seconds") <= n("cut_max_seconds")+regrant {
		t.Fatalf("the fail-safe %d s does not exceed the longest cut %d s plus the barrier %d s", n("cut_failsafe_seconds"), n("cut_max_seconds"), regrant)
	}
}

// The draw step: an explicit variant is kept, an empty one comes from the
// seed (odd loss_kill, even loss_live), anything else is refused.
func TestT8LossScenarioDraw(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	s, err := tr.ParseFile(lossScenario)
	if err != nil {
		t.Fatal(err)
	}
	draw := lossPhase(t, s, "build")[0]
	if draw.Action != "exec" || draw.SaveAs != "variant" {
		t.Fatalf("the build's first step is not the draw: %+v", draw)
	}
	for _, c := range []struct{ variant, seed, want string }{
		{"", "1", "loss_kill"}, {"", "8", "loss_live"}, {"loss_live", "1", "loss_live"}, {"loss_kill", "2", "loss_kill"},
		{"", "x", ""}, {"", "", ""}, {"heal", "1", ""},
	} {
		cmd := exec.Command(sh, "-c", draw.Params["cmd"])
		cmd.Env = append(os.Environ(), "V="+c.variant, "SEED="+c.seed)
		out, err := cmd.Output()
		if got := strings.TrimSpace(string(out)); (c.want == "") != (err != nil) || got != c.want {
			t.Errorf("variant %q seed %q: %q %v, want %q", c.variant, c.seed, got, err, c.want)
		}
	}
}
