package v3block

import (
	"context"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The guest's disconnect is ok only when a scan certifies no controller of
// the volume's NQN is left; a delete or scan that fails is unknown; a
// volume without state is refused with no command.
func TestGuestDisconnect(t *testing.T) {
	for _, c := range []struct {
		name  string
		node  *fakeNode
		value string
	}{
		{"none left", (&fakeNode{}).on("delete_controller", ok("deleted 1")).on("echo end", ok("end")), tr.OutcomeOK},
		{"delete failed", (&fakeNode{}).on("delete_controller", fakeAnswer{errOut: "sysfs", code: 4}).on("echo end", ok("end")), tr.OutcomeUnknown},
		{"one left", (&fakeNode{}).on("delete_controller", ok("deleted 1")).on("echo end", ok("ctrl nvme0\nend")), tr.OutcomeUnknown},
	} {
		actx, p := deadlineCtx(t, c.node)
		out, err := v3OpGuestDisconnect(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1"}})
		_ = actx.History.Close()
		if err != nil || out["value"] != c.value {
			t.Errorf("%s: %v %v %v", c.name, out, err, c.node.calls)
			continue
		}
		var obs []tr.HistoryRecord
		for _, r := range historyRecords(t, p) {
			if r.Kind == tr.HistoryObserve && r.Verb == "guest_disconnect" {
				obs = append(obs, r)
			}
		}
		if len(obs) != 1 || obs[0].Result["nqn"] == "" || (c.value == tr.OutcomeOK) != (obs[0].Result["detail"] == nil) {
			t.Errorf("%s: %+v", c.name, obs)
		}
	}
	node := &fakeNode{}
	actx, _ := deadlineCtx(t, node)
	defer actx.History.Close()
	if _, err := v3OpGuestDisconnect(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "nope"}}); err == nil || len(node.calls) != 0 {
		t.Fatalf("%v %v", err, node.calls)
	}
}
