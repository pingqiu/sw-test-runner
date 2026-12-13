package v3block

import (
	"context"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

func weedAddParams(over map[string]string) map[string]string {
	p := map[string]string{"weed": "/w/bin/weed", "port": "19381", "grpc_port": "29381", "dir": "/w/weed/v2", "weed_master": "127.0.0.1:19333", "max": "64",
		"own_script": "/r/scenarios/v3block/m0-own.sh", "owner": "tok"}
	for k, v := range over {
		if v == "-" {
			delete(p, k)
		} else {
			p[k] = v
		}
	}
	return p
}

// weedAddNode answers the ledger count of the name (before, then after),
// the launcher and the ledger's start time of the pid.
func weedAddNode(countBefore, countAfter string, spawn fakeAnswer) *fakeNode {
	return (&fakeNode{}).
		on("c+0", ok(countBefore+"\n"), ok(countAfter+"\n")).
		on(" spawn ", spawn).
		on("{ s = $2 }", ok("777\n"))
}

// v3_op_weed_volume_add starts a second weed volume server through the
// run's ownership launcher (a ledgered process, torn down by its recorded
// name) and records it as the environment's operation store_add
// (Env.StoreAdd): ok when the launcher answers its pid holding both ports
// (pid and start time from the ledger in the result); refused when nothing
// of the name was recorded (the launcher refused: a port already listens);
// unknown when a process was recorded but the launch did not answer ok
// (the teardown stops it). Its ok record is L4's recovery anchor.
func TestWeedVolumeAddOutcomes(t *testing.T) {
	for _, c := range []struct {
		name          string
		before, after string
		spawn         fakeAnswer
		want          string
	}{
		{"started", "0", "1", ok("4321\n"), tr.OutcomeOK},
		{"port in use", "0", "0", fakeAnswer{errOut: "m0-own: port 19381 already listens (pids 99): weed-volume-2 not started", code: 1}, tr.OutcomeRefused},
		{"exited after the record", "0", "1", fakeAnswer{out: "4321\n", errOut: "m0-own: weed-volume-2 (pid 4321) exited before it listened", code: 1}, tr.OutcomeUnknown},
		{"ledger unreadable after", "0", "x", fakeAnswer{errOut: "boom", code: 1}, tr.OutcomeUnknown},
	} {
		f := weedAddNode(c.before, c.after, c.spawn)
		actx, p := deadlineCtx(t, f)
		out, err := v3OpWeedVolumeAdd(context.Background(), actx, tr.Action{Action: "v3_op_weed_volume_add", Params: weedAddParams(nil)})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		_ = actx.History.Close()
		rs := historyRecords(t, p)
		if out["value"] != c.want || len(rs) < 2 || rs[0].Kind != tr.HistoryInvoke || rs[1].Outcome != c.want {
			t.Fatalf("%s: %v %+v", c.name, out, rs)
		}
		inv, done := rs[0], rs[1]
		if inv.Verb != "store_add" || inv.Op != "Env.StoreAdd" || inv.Args["process"] != "weed-volume-2" || inv.Args["port"] != float64(19381) || inv.Volume != "" {
			t.Fatalf("%s: invoke %+v", c.name, inv)
		}
		if c.want == tr.OutcomeOK && (done.Result["pid"] != "4321" || done.Result["start"] != "777") {
			t.Fatalf("%s: result %v", c.name, done.Result)
		}
		if c.want != tr.OutcomeOK && done.Result["detail"] == nil {
			t.Fatalf("%s: no detail %v", c.name, done.Result)
		}
		if !f.issued("weed-volume-2 19381 29381 -- /w/bin/weed volume -ip=127.0.0.1 -port=19381 -port.grpc=29381 -dir=/w/weed/v2 -master=127.0.0.1:19333 -max=64") {
			t.Fatalf("%s: launcher command %q", c.name, f.calls)
		}
		if !f.issued("mkdir -p /w/weed/v2 ") {
			t.Fatalf("%s: no store directory made: %q", c.name, f.calls)
		}
	}
}

// Refused at once, nothing recorded: no weed binary, a port that is not a
// port, the two ports equal, a name not of a weed volume server, no run
// ledger, a ledger that cannot be read before the launch.
func TestWeedVolumeAddRefusesBadParams(t *testing.T) {
	for name, over := range map[string]map[string]string{
		"no weed":        {"weed": "-"},
		"bad port":       {"port": "99999"},
		"same ports":     {"grpc_port": "19381"},
		"bad name":       {"name": "blockmaster"},
		"no ledger":      {"owner": "-"},
		"relative dir":   {"dir": "weed/v2"},
		"no weed master": {"weed_master": "-"},
	} {
		f := weedAddNode("0", "1", ok("4321\n"))
		actx, p := deadlineCtx(t, f)
		if _, err := v3OpWeedVolumeAdd(context.Background(), actx, tr.Action{Params: weedAddParams(over)}); err == nil {
			t.Errorf("%s: accepted", name)
		}
		_ = actx.History.Close()
		for _, r := range historyRecords(t, p) {
			if r.Kind != tr.HistoryEnd {
				t.Fatalf("%s: recorded %+v", name, r)
			}
		}
		if f.issued(" spawn ") {
			t.Fatalf("%s: launched", name)
		}
	}
	f := weedAddNode("x", "x", ok("4321\n"))
	actx, _ := deadlineCtx(t, f)
	defer actx.History.Close()
	if _, err := v3OpWeedVolumeAdd(context.Background(), actx, tr.Action{Params: weedAddParams(nil)}); err == nil || !strings.Contains(err.Error(), "ledger") {
		t.Errorf("unreadable ledger before: %v", err)
	}
}
