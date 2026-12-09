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
// script (scenarios/v3block/soak-umount.sh: ownership and the recorded
// mount identity checked, a bounded unmount, the holders listed and never
// signalled, a lazy unmount only while the identity holds), then runs the ownership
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
	if um.Action != "exec" || !strings.Contains(um.Params["cmd"], `bash "$UMOUNT" "$WORK" "$TOK" "$MNT" "$REC"`) ||
		um.Params["env.UMOUNT"] != "{{ runner_src }}/scenarios/v3block/soak-umount.sh" || um.Params["env.MNT"] != "{{ work }}/mnt" ||
		um.Params["env.REC"] != "{{ work }}/session-mount.record" || um.Params["env.TOK"] != "{{ owner }}" || !um.IgnoreError {
		t.Fatalf("the unmount step: %+v (ignore_error %v)", um.Params, um.IgnoreError)
	}
	// The run's own mount record: written right after the session's mount
	// (the source and major:minor findmnt reads at the mount point, raw: -r,
	// no column padding), the identity the teardown's unmount is held to.
	recorded := false
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			c := a.Params["cmd"]
			if strings.Contains(c, `mount "$DEV" "$MNT"`) && strings.Contains(c, `findmnt -rn -o SOURCE,MAJ:MIN --mountpoint "$MNT" > "$REC"`) &&
				a.Params["env.REC"] == "{{ work }}/session-mount.record" {
				recorded = true
				// The teardown's compare, run check-only right after the
				// record: a teardown that would refuse fails at minute 1.
				w, r := strings.Index(c, `> "$REC"`), strings.Index(c, `SOAK_UMOUNT_CHECK=1 bash "$UMOUNT" "$WORK" "$TOK" "$MNT" "$REC"`)
				if r < w || a.Params["env.UMOUNT"] != "{{ runner_src }}/scenarios/v3block/soak-umount.sh" ||
					a.Params["env.WORK"] != "{{ work }}" || a.Params["env.TOK"] != "{{ owner }}" {
					t.Fatalf("the session's mount step does not check its record against the teardown's compare: %+v", a.Params)
				}
			}
		}
	}
	if !recorded {
		t.Fatal("the session's mount step writes no mount record")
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

// Review round 3: the session's guests are born in cgroup v2 leaves of the
// run's subtree. Each scenario that runs v3_op_session begins with the
// phase cgroup, the typed start check alone (v3_cgroup_start: refuses the
// run without cgroup v2, cgroup.kill or a delegated subtree; moves the
// runner into D/supervisor before any daemon starts), and runs, right
// before its teardown, the always phase guest-leaves: v3_cgroup_end over
// the session's own receipts and mount (it opens nothing for effects: a
// leaf left is a run stop naming it; then the escape census;
// ignore_error, the run still FAILs), while the session's filesystem is
// still mounted.
func TestSessionScenariosRunGuestsInTheRunsCgroup(t *testing.T) {
	for _, file := range []string{soak24hScenario, "../../scenarios/v3block/bench-coding-session.yaml"} {
		s, err := tr.ParseFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var session *tr.Action
		end, td := -1, -1
		for i := range s.Phases {
			p := &s.Phases[i]
			switch p.Name {
			case "guest-leaves":
				end = i
			case "teardown":
				td = i
			}
			for j := range p.Actions {
				if p.Actions[j].Action == "v3_op_session" {
					session = &p.Actions[j]
				}
			}
		}
		if session == nil {
			t.Fatalf("%s: no session step", file)
		}
		if p := s.Phases[0]; p.Name != "cgroup" || len(p.Actions) != 1 || p.Actions[0].Action != "v3_cgroup_start" || p.Actions[0].Node != "host" {
			t.Errorf("%s: the first phase is not the cgroup start check alone: %s %+v", file, p.Name, p.Actions)
		}
		if end < 0 || td != end+1 || !s.Phases[end].Always || len(s.Phases[end].Actions) != 1 {
			t.Fatalf("%s: no always phase guest-leaves right before the teardown (at %d, teardown at %d)", file, end, td)
		}
		e := s.Phases[end].Actions[0]
		if e.Action != "v3_cgroup_end" || !e.IgnoreError || e.Params["log_dir"] != session.Params["log_dir"] || e.Params["mount"] != session.Params["mount"] {
			t.Errorf("%s: guest-leaves is not v3_cgroup_end over the session's log_dir and mount: %s %+v", file, e.Action, e.Params)
		}
		// The daemon leaf (the processes the ownership script starts to
		// outlive their step) is ended last in the teardown, right after
		// the ownership teardown that stops them; ignore_error, the run
		// still FAILs on a stop.
		tda := s.Phases[td].Actions
		if n := len(tda); n < 2 || tda[n-1].Action != "v3_cgroup_daemons_end" || !tda[n-1].IgnoreError || tda[n-1].Node != "host" ||
			tda[n-2].Action != "exec" || !strings.Contains(tda[n-2].Params["cmd"], `"$OWN" teardown`) {
			t.Errorf("%s: the teardown does not end with v3_cgroup_daemons_end (ignore_error) right after the ownership teardown", file)
		}
	}
}

// The live soak's verdict requires the daemon leaf's proof
// (--require-daemon-leaf): its runner makes one, so a history with no
// proof of it is never judged as a runner's before the daemon leaf.
func TestSoakVerdictRequiresTheDaemonLeaf(t *testing.T) {
	s, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if c := a.Params["cmd"]; strings.Contains(c, `"$VERDICT"`) {
				n++
				if !strings.Contains(c, "--require-daemon-leaf") {
					t.Errorf("the soak verdict step does not pass --require-daemon-leaf: %s", c)
				}
			}
		}
	}
	if n != 1 {
		t.Fatalf("%d soak verdict steps, want 1", n)
	}
}
