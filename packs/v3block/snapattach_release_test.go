package v3block

import (
	"context"
	"strings"
	"testing"
)

// A restore's target depends on its source snapshot: the product refuses to
// delete a snapshot with dependents. So once a restore is verified, its target
// is released: its holder stopped, then the volume deleted through the
// product's own command (ops chunk volume-delete), and only an answer that it
// is deleted counts. A release that fails fails the trial; (e) then deletes
// the snapshot and counts orphans.
func TestSnapattachReleaseTargetDeletesTheVolume(t *testing.T) {
	newRun := func(n *deleteNode) (*sdRun, *vsVolume) {
		v := &vsVolume{Name: "v1"}
		tgt := &vsVolume{Name: "vr003", NQN: "nqn.test:vr003"}
		return &sdRun{ctx: context.Background(), node: n, s: &vsSet{Bin: "/w/bin", Master: "localhost:19400", Filer: "localhost:29388"}, v: v}, tgt
	}
	n := &deleteNode{out: `{"volume":"vr003-1a2b3c4d","state":"deleted"}` + "\n"}
	r, tgt := newRun(n)
	if err := r.releaseTarget(tgt); err != nil {
		t.Fatalf("a deleted answer: %v", err)
	}
	var del string
	for _, c := range n.cmds {
		if strings.Contains(c, " ops chunk volume-delete ") {
			del = c
		}
	}
	if del == "" {
		t.Fatalf("no volume-delete among %q", n.cmds)
	}
	for _, want := range []string{"/w/bin/sw-block", "--volume " + shellQuote("vr003"), "--master " + shellQuote("localhost:19400"),
		"--chunk-filer " + shellQuote("localhost:29388"), "--request-id ", "--timeout "} {
		if !strings.Contains(del, want) {
			t.Errorf("volume-delete lacks %q: %s", want, del)
		}
	}
	if !strings.Contains(n.cmds[0], "delete_controller") {
		t.Errorf("the target's NVMe controller is not disconnected first: %q", n.cmds)
	}
	for name, n := range map[string]*deleteNode{
		"refused":     {code: 1, out: `{"code":"layout_refused","message":"a live lease"}`},
		"not deleted": {out: `{"volume":"vr003-1a2b3c4d","state":"deleting"}`},
		"empty":       {out: ""},
	} {
		r, tgt := newRun(n)
		if err := r.releaseTarget(tgt); err == nil {
			t.Errorf("%s: released", name)
		}
	}
}

// deleteNode answers ops chunk volume-delete with out and code; every other
// command (the NVMe disconnect and its sysfs check) succeeds with no output,
// as on a host where the target's controller is gone.
type deleteNode struct {
	cmds []string
	out  string
	code int
}

func (n *deleteNode) Run(_ context.Context, cmd string) (string, string, int, error) {
	n.cmds = append(n.cmds, cmd)
	if strings.Contains(cmd, " ops chunk volume-delete ") {
		return n.out, "", n.code, nil
	}
	if strings.Contains(cmd, " ops chunk release ") {
		return `{"state":"released"}`, "", 0, nil
	}
	return "", "", 0, nil
}

func (n *deleteNode) RunRoot(ctx context.Context, cmd string) (string, string, int, error) {
	return n.Run(ctx, cmd)
}
