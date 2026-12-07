package v3block

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// A probe operation (probe true) on a volume waits while another probe
// operation of the same history holds that volume: the probe series' round
// and a step end's probe read never overlap on the probe lbas, so the
// overload judge's probe view stays one-at-a-time (L1). This holds for the
// series' handlers (genHandlers) and for a scripted step's (the registry).
// Another volume, and an operation without probe, do not wait.
func TestProbeOperationsOfAVolumeNeverOverlap(t *testing.T) {
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	reg := tr.NewRegistry()
	RegisterPack(reg)
	scripted := func(name string) tr.ActionHandlerFunc {
		f, err := reg.Get(name)
		if err != nil {
			t.Fatal(err)
		}
		return f.Execute
	}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...any) {}}
	run := func(f tr.ActionHandlerFunc, name, vol, probe string) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			params := map[string]string{"volume": vol, "lbas": "3000", "client": "probe"}
			if probe != "" {
				params["probe"] = probe
			}
			_, _ = f(context.Background(), actx, tr.Action{Action: name, Node: "nowhere", Params: params})
		}()
		return done
	}
	for _, c := range []struct {
		via  string
		f    func(string) tr.ActionHandlerFunc
		name string
	}{
		{"series", func(n string) tr.ActionHandlerFunc { return genHandlers[n] }, "v3_op_write"},
		{"series", func(n string) tr.ActionHandlerFunc { return genHandlers[n] }, "v3_op_read"},
		{"scripted", scripted, "v3_op_read"},
		{"scripted", scripted, "v3_op_write"},
	} {
		unlock, err := probeLock(context.Background(), h, "v002")
		if err != nil {
			t.Fatal(err)
		}
		held := run(c.f(c.name), c.name, "v002", "true")
		select {
		case <-held:
			t.Errorf("%s %s probe on v002 ran while v002's probe lock was held", c.via, c.name)
		case <-time.After(300 * time.Millisecond):
		}
		other := run(c.f(c.name), c.name, "v001", "true")
		plain := run(c.f(c.name), c.name, "v002", "")
		for what, ch := range map[string]<-chan struct{}{"a probe on another volume": other, "an operation without probe": plain} {
			select {
			case <-ch:
			case <-time.After(10 * time.Second):
				t.Errorf("%s %s: %s waited on v002's probe lock", c.via, c.name, what)
			}
		}
		unlock()
		select {
		case <-held:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s %s probe on v002 never ran after the unlock", c.via, c.name)
		}
	}
}
