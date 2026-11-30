package v3block

import (
	tr "github.com/pingqiu/sw-test-runner"
	"testing"
	"time"
)

func TestG5SoakCountedInputs(t *testing.T) {
	s, err := tr.ParseFile("../../scenarios/v3block/g5-soak.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"size_bytes": "536870912", "durable_blocks": "131072", "loop_duration": "12h30m", "faults": "0", "checkers": "C0,C1", "exclusive": "true", "port_base": "20000", "loop_iterations": "1000000000"} {
		if s.Env[key] != want {
			t.Fatalf("%s=%q want %q", key, s.Env[key], want)
		}
	}
	if s.Timeout.Duration != 14*time.Hour || s.AlwaysTimeout.Duration < 25*time.Minute {
		t.Fatal("G5 work/cleanup budgets are too short")
	}
	found := false
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if a.Action == "v3_loop_run" {
				if found {
					t.Fatal("multiple loops")
				}
				found = true
				if a.Params["duration"] != "{{ loop_duration }}" {
					t.Fatal("duration not wired")
				}
			}
		}
	}
	if !found {
		t.Fatal("missing workload loop")
	}
}
