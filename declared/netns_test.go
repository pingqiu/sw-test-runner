package declared

import (
	"context"
	"strings"
	"testing"
)

type recordRunner struct{ cmds []string }

func (r *recordRunner) Run(_ context.Context, cmd string) (string, string, int, error) {
	r.cmds = append(r.cmds, cmd)
	return "", "", 0, nil
}

func (r *recordRunner) RunRoot(_ context.Context, cmd string) (string, string, int, error) {
	r.cmds = append(r.cmds, "ROOT "+cmd)
	return "", "", 0, nil
}

// A step's commands run inside its namespace as one sh -c word, quoted so
// the command reaches the shell inside whole; no namespace runs it as it is;
// a name `ip netns` would not take is refused, never run.
func TestNetnsRunnerWrapsEachCommand(t *testing.T) {
	rec := &recordRunner{}
	n, err := InNetns(rec, "cut-t8a")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	n.Run(ctx, `curl -s 'http://127.0.0.1:20012/status?volume=v1'`)
	n.RunRoot(ctx, `printf '%s' x > /dev/nvme-fabrics`)
	want := []string{
		`ip netns exec cut-t8a sh -c 'curl -s '\''http://127.0.0.1:20012/status?volume=v1'\'''`,
		`ROOT ip netns exec cut-t8a sh -c 'printf '\''%s'\'' x > /dev/nvme-fabrics'`,
	}
	if strings.Join(rec.cmds, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(rec.cmds, "\n"), strings.Join(want, "\n"))
	}
	if same, _ := InNetns(rec, ""); same != Runner(rec) {
		t.Fatal("an empty namespace changes the runner")
	}
	for _, bad := range []string{"a b", "x;rm", "-n", "$(id)", strings.Repeat("a", 65)} {
		if _, err := InNetns(rec, bad); err == nil {
			t.Errorf("namespace %q accepted", bad)
		}
	}
}

// The simulated host reads a NetnsCommand back exactly (a test sees which
// command ran inside which namespace).
func TestUnwrapNetnsInvertsNetnsCommand(t *testing.T) {
	for _, cmd := range []string{`echo hi`, `curl -s 'http://127.0.0.1:1/x?y=z'`, `a 'b'\''c' "d"`, `: runner-io launch /d YWJj; true`} {
		ns, inner, ok := unwrapNetns(NetnsCommand("cut-x", cmd))
		if !ok || ns != "cut-x" || inner != cmd {
			t.Errorf("%q: %v %q %q", cmd, ok, ns, inner)
		}
	}
	if _, _, ok := unwrapNetns("echo hi"); ok {
		t.Error("a plain command unwrapped")
	}
}
