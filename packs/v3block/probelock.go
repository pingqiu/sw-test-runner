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

	tr "github.com/pingqiu/sw-test-runner"
)

// probeLock takes the probe token of vol in history h (the history's own:
// History.Token, so it ends with the history) and returns its release. A
// wait the context ends returns the context's error and takes nothing.
func probeLock(ctx context.Context, h *tr.History, vol string) (unlock func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	tok := h.Token("v3block probe " + vol)
	select {
	case tok <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		<-tok
		return nil, err
	}
	return func() { <-tok }, nil
}

// probeSerial runs f under the probe lock of its volume when the step is a
// probe (probe true); any other step runs f at once. The volume is the one
// the handler works: the param, else the run's var (the declared volume
// param of v3_op_read and v3_op_write reads vars). A wait its context ends
// returns that error without running f.
func probeSerial(f tr.ActionHandlerFunc) tr.ActionHandlerFunc {
	return func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		if optionalParam(act, "probe") != "true" || actx == nil || actx.History == nil {
			return f(ctx, actx, act)
		}
		unlock, err := probeLock(ctx, actx.History, requireParam(act, actx, "volume"))
		if err != nil {
			return nil, err
		}
		defer unlock()
		return f(ctx, actx, act)
	}
}
