package v3block

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// soakTeardown is the soak's teardown phase.
func soakTeardown(t *testing.T) tr.Phase {
	t.Helper()
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range s.Phases {
		if p.Name == "teardown" {
			return p
		}
	}
	t.Fatal("the soak has no teardown phase")
	return tr.Phase{}
}

// The soak's teardown unmounts the session's filesystem through the bounded
// script (scenarios/v3block/soak-umount.sh: the holders found, stopped by
// their pids, a lazy unmount at the bound), then runs the ownership
// teardown (m0-own.sh: the NVMe subsystems and the run's processes). A
// failed unmount does not keep the ownership teardown from running, and
// the run still FAILs: the phase is settle-all and an ignored cleanup
// failure qualifies nothing. Red control: the plain "umount" step of the
// first soak, which failed "target is busy".
func TestSoakTeardownRunsTheOwnershipTeardownAfterAFailedUnmount(t *testing.T) {
	td := soakTeardown(t)
	if !td.Always || len(td.Actions) < 2 {
		t.Fatalf("teardown: always %v, %d steps", td.Always, len(td.Actions))
	}
	um, own := td.Actions[0], td.Actions[1]
	if um.Action != "exec" || !strings.Contains(um.Params["cmd"], `bash "$UMOUNT" "$WORK" "$TOK" "$MNT"`) ||
		um.Params["env.UMOUNT"] != "{{ runner_src }}/scenarios/v3block/soak-umount.sh" || um.Params["env.MNT"] != "{{ work }}/mnt" ||
		um.Params["env.TOK"] != "{{ owner }}" || !um.IgnoreError {
		t.Fatalf("the unmount step: %+v (ignore_error %v)", um.Params, um.IgnoreError)
	}
	if own.Action != "exec" || !strings.Contains(own.Params["cmd"], `bash "$OWN" teardown`) {
		t.Fatalf("the ownership teardown is not the step after the unmount: %+v", own.Params)
	}
	// The phase run by the engine, the unmount failing.
	var ran []string
	r := tr.NewRegistry()
	r.RegisterFunc("exec", tr.TierCore, func(_ context.Context, _ *tr.ActionContext, act tr.Action) (map[string]string, error) {
		switch cmd := act.Params["cmd"]; {
		case strings.Contains(cmd, `"$UMOUNT"`):
			ran = append(ran, "umount")
			return nil, fmt.Errorf("exit 1: soak-umount: still busy after the bound: lazy unmount done")
		case strings.Contains(cmd, `"$OWN" teardown`):
			ran = append(ran, "m0-own teardown")
		default:
			ran = append(ran, "other")
		}
		return map[string]string{"value": ""}, nil
	})
	sc := &tr.Scenario{Name: "teardown", Phases: []tr.Phase{td}}
	res := tr.NewEngine(r, nil).Run(context.Background(), sc, &tr.ActionContext{Vars: map[string]string{}, Log: func(string, ...interface{}) {}})
	if strings.Join(ran, ",") != "umount,m0-own teardown" {
		t.Fatalf("steps run: %v", ran)
	}
	if res.Status != tr.StatusFail {
		t.Fatalf("a failed unmount qualified the run: %s", res.Status)
	}
}
