package v3block

import (
	"context"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

// The typed write and read carry the probe series' flag: with probe true
// their invoke args say "probe": true (the overload judge's probe series)
// beside their own lba; without it the record is today's, no probe key.
// The command is the same either way.
func TestWriteAndReadRecordTheProbeFlag(t *testing.T) {
	gen := fakeAnswer{out: blockSHAFrozen("v1|p1|1000|") + "\n"}
	sha := ok("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n")
	for _, probe := range []string{"", "false", "true"} {
		w := map[string]string{"volume": "v1", "round": "p1", "lbas": "1000"}
		r := map[string]string{"volume": "v1", "lbas": "1000"}
		if probe != "" {
			w["probe"], r["probe"] = probe, probe
		}
		f := (&fakeNode{}).on("python3 -c", gen).on("subsysnqn", ok(oneDevice)).on("dd if=", ok(""))
		out, rs := deviceRun(t, "v3_op_write", f, w)
		if out["value"] != tr.OutcomeOK || rs[0].Verb != "write" || rs[0].Args["lba"] != float64(1000) {
			t.Fatalf("probe %q: write %v %+v", probe, out, rs)
		}
		if !f.issued("dd if=/w/root/.block-v1-1000 of=/dev/nvme3n1 bs=4096 seek=1000 count=1 oflag=direct conv=fsync,notrunc status=none") {
			t.Errorf("probe %q: the write's command changed: %q", probe, f.calls)
		}
		g := (&fakeNode{}).on("subsysnqn", ok(oneDevice)).on("dd if=", sha)
		out, rr := deviceRun(t, "v3_op_read", g, r)
		if out["value"] != tr.OutcomeOK || rr[0].Verb != "read" || rr[0].Args["lba"] != float64(1000) {
			t.Fatalf("probe %q: read %v %+v", probe, out, rr)
		}
		for _, rec := range []tr.HistoryRecord{rs[0], rr[0]} {
			v, has := rec.Args["probe"]
			if probe == "true" && v != true {
				t.Errorf("probe %q: %s args %v: no probe true", probe, rec.Verb, rec.Args)
			}
			if probe != "true" && has {
				t.Errorf("probe %q: %s args %v: a probe key on a load operation", probe, rec.Verb, rec.Args)
			}
		}
	}
	f := (&fakeNode{}).on("subsysnqn", ok(oneDevice)).on("dd if=", sha)
	actx, _ := deadlineCtx(t, &declared.SimHost{Inner: f})
	defer actx.History.Close()
	if _, err := blockActions.Handler("v3_op_read")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1", "lbas": "1000", "probe": "yes"}}); err == nil {
		t.Error("probe yes: accepted (true or false only)")
	}
}
