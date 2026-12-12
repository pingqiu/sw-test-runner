package v3block

// v3_op_guest_disconnect (T8 G3b): after a forced move the guest still has
// its kernel controller of the volume's subsystem to host 0 (the cut drops
// no NVMe port, and the documented connect keeps a lost controller for
// ctrl_loss_tmo, 180 s). The kernel refuses a second connect to the same
// subsystem NQN while it exists (the attach on host 1 answered "nvme
// connect: printf: write error: Invalid argument"), so the guest drops that
// path first, as an operator does before connecting to the new host. It
// deletes every controller of the volume's NQN through sysfs and certifies
// the disconnect only from a successful scan that finds none (nvmeDisconnect).
// One observe "guest_disconnect" {volume, nqn, deleted, detail}; ok only when
// certified, unknown otherwise. Runs on the guest (the root namespace). It
// is no lifecycle operation of the volume.

import (
	"context"
	"fmt"

	tr "github.com/pingqiu/sw-test-runner"
)

func v3OpGuestDisconnect(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	node, _, err := opConfig(actx, act, "v3_op_guest_disconnect")
	if err != nil {
		return nil, err
	}
	name := optionalParam(act, "volume")
	v, err := loadVolume(actx, name)
	if err != nil {
		return nil, fmt.Errorf("v3_op_guest_disconnect: %w", err)
	}
	if v.NQN == "" {
		return nil, fmt.Errorf("v3_op_guest_disconnect: volume %s has no NQN", name)
	}
	n, why := nvmeDisconnectCount(ctx, node, v.NQN)
	res := map[string]any{"volume": name, "nqn": v.NQN, "deleted": n}
	value := tr.OutcomeOK
	if why != "" {
		res["detail"], value = why, tr.OutcomeUnknown
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "guest_disconnect", Volume: name, Result: res}); err != nil {
		return nil, err
	}
	actx.Log("  guest_disconnect(%s): %s deleted %d %s", name, value, n, why)
	return map[string]string{"value": value}, nil
}
