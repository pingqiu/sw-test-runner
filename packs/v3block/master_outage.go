package v3block

import (
	"context"
	"fmt"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/declared"
)

func (p *faultProc) markMasterKill(ctx context.Context) {
	if p.Name != "blockmaster" {
		return
	}
	p.KillSeq, p.KillMonoNs = 0, 0
	if op, ok := declared.OpOf(ctx); ok {
		if stamp, open := op.History.InvocationStamp(op.Seq); open {
			p.KillSeq, p.KillMonoNs = op.Seq, stamp
		}
	}
}

type masterAnswer struct {
	started, answered int64
}

// Like the startup serving wait, resolve must obtain an answer. Each call
// uses at most ten seconds and is capped by the remaining readiness bound.
func waitMasterServing(ctx context.Context, node runner, e opEnv, p *faultProc, volume string, bound time.Duration, now func() int64) (masterAnswer, string) {
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	deadline, _ := ctx.Deadline()
	for ctx.Err() == nil {
		if !alive(ctx, node, p.PID, p.Start) {
			if ctx.Err() != nil {
				break
			}
			return masterAnswer{}, "the restarted blockmaster is not running"
		}
		call := min(10*time.Second, time.Until(deadline))
		if call <= 0 {
			break
		}
		probe, done := context.WithTimeout(ctx, call)
		probeDeadline, _ := probe.Deadline()
		start := now()
		answered := masterResolveAnswers(probe, node, e, volume, call)
		stamp := now()
		within := probe.Err() == nil && time.Now().Before(probeDeadline)
		done()
		if answered && within {
			// A new process can claim the listen address while the resolve
			// call is in flight. A reply alone cannot prove the launched
			// process answered if its PID/start identity changed.
			if !alive(ctx, node, p.PID, p.Start) || ctx.Err() != nil {
				return masterAnswer{}, "the restarted blockmaster's identity was not confirmed after the reply"
			}
			return masterAnswer{started: start, answered: stamp}, ""
		}
		if !pause(ctx, 500*time.Millisecond) {
			break
		}
	}
	return masterAnswer{}, fmt.Sprintf("the master did not answer within its readiness bound (%s)", bound)
}

func recordMasterOutage(ctx context.Context, history *tr.History, killSeq uint64, killMonoNs int64, answer masterAnswer, outcome string, restart map[string]any) error {
	stamp := history.Now()
	op, _ := declared.OpOf(ctx)
	if outcome == tr.OutcomeOK {
		stamp = answer.answered
		serving := map[string]any{
			"process": "blockmaster", "restart_seq": op.Seq,
			"answering_mono_ns": stamp, "probe_start_mono_ns": answer.started, "witness": "v3ctl resolve",
			"pid": restart["pid"], "pid_start": restart["pid_start"],
		}
		if killSeq != 0 {
			serving["kill_seq"] = killSeq
		}
		if err := history.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "master_answering", Result: serving}); err != nil {
			return err
		}
	}
	if killSeq == 0 {
		return nil
	}

	result := map[string]any{
		"process": "blockmaster", "kill_seq": killSeq, "kill_mono_ns": killMonoNs, "restart_seq": op.Seq,
	}
	elapsed := stamp - killMonoNs
	if genOutageOK {
		result["max_seconds"] = genOutage.maxSeconds
	}
	if outcome == tr.OutcomeOK {
		result["status"], result["answering_mono_ns"], result["duration_ns"] = "observed", stamp, elapsed
		if genOutageOK {
			result["exceeds_max_seconds"] = elapsed > int64(time.Duration(genOutage.maxSeconds)*time.Second)
		}
	} else {
		result["status"], result["elapsed_without_witness_ns"] = "unknown", elapsed
		result["reason"] = "master_answering_unconfirmed"
	}
	return history.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "realized_outage", Result: result})
}
