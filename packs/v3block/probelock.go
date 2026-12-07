package v3block

// The probe lock: one probe operation (probe true) at a time per volume of
// a history. The probe series (v3_probe_series, its read and write rounds)
// and a step end's probe read (a scripted v3_op_read with probe true) both
// work the probe lbas from the same client. Without the lock a step end's
// read could overlap the series' write of the same lba, and the overload
// judge's probe view (L1: C1 and DUR judge one-at-a-time histories only)
// would then be unjudgeable, though nothing was wrong. Operations without
// probe, and other volumes, never wait.

import (
	"context"
	"sync"

	tr "github.com/pingqiu/sw-test-runner"
)

type probeKey struct {
	h   *tr.History
	vol string
}

var (
	probeLocksMu sync.Mutex
	probeLocks   = map[probeKey]*sync.Mutex{}
)

// probeLock holds the probe lock of vol in history h until the returned
// unlock is called.
func probeLock(h *tr.History, vol string) (unlock func()) {
	probeLocksMu.Lock()
	m, ok := probeLocks[probeKey{h, vol}]
	if !ok {
		m = &sync.Mutex{}
		probeLocks[probeKey{h, vol}] = m
	}
	probeLocksMu.Unlock()
	m.Lock()
	return m.Unlock
}

// probeSerial runs f under the probe lock of its volume when the step is a
// probe (probe true); any other step runs f at once.
func probeSerial(f tr.ActionHandlerFunc) tr.ActionHandlerFunc {
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		if optionalParam(act, "probe") != "true" || actx == nil || actx.History == nil {
			return f(ctx, actx, act)
		}
		defer probeLock(actx.History, optionalParam(act, "volume"))()
		return f(ctx, actx, act)
	}
}
