package v3block

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/randomrun"
)

// The product's committed-reservation delete barrier answers not_admitted,
// retryable, exit 75, with the cure "retry the same --request-id after <T>"
// (core/rpc/answer/policy.go:195; docs/volume-lifecycle.md: volume-delete final
// barrier). The page says to repeat the same request id after the printed
// horizon, so the declared delete reruns through it with the same request id,
// each attempt recorded refused, and the last answer stands. A not_admitted
// with neither the dated cure nor the reservation sentinel stays unknown and is
// one call.
func TestDeclaredDeleteRerunsThroughTheDatedBarrier(t *testing.T) {
	defer func(p func(time.Duration) time.Duration) { blockActions.Pause = p }(blockActions.Pause)
	blockActions.Pause = func(time.Duration) time.Duration { return 5 * time.Millisecond }
	dated := func() eqAnswer {
		b, _ := json.Marshal(map[string]any{"code": "not_admitted", "retryable": true,
			"message": "retry the same --request-id after 2026-12-06T17:45:58.067578462Z: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = workspace delete: live until 2026-12-06T17:45:58.067578462Z: lease expiry plus clock-skew margin has not elapsed"})
		return eqAnswer{out: string(b) + "\n", code: 75}
	}
	h := reissued("v3_op_delete")
	r := runEq(t, h, eqCase{params: map[string]string{"volume": "v1"}, rules: []eqRule{{"volume-delete", []eqAnswer{dated(), dated(), {out: "{}"}}}}}, true)
	var outcomes []string
	for _, rec := range r.records {
		if rec.Kind == tr.HistoryComplete {
			outcomes = append(outcomes, rec.Outcome)
		}
	}
	if len(r.calls) != 3 || strings.Join(outcomes, ",") != "refused,refused,ok" {
		t.Fatalf("dated barrier twice then deleted: %d calls, outcomes %v, records %+v", len(r.calls), outcomes, r.records)
	}
	for i, c := range r.calls {
		if !strings.Contains(c, "--request-id") || !strings.Contains(c, "delete-v1") {
			t.Errorf("attempt %d does not repeat the same request id: %s", i+1, c)
		}
	}

	other := chunkErr("not_admitted", "layout: a holder is acting on the volume")
	r = runEq(t, h, eqCase{params: map[string]string{"volume": "v1"}, rules: []eqRule{{"volume-delete", []eqAnswer{other, {out: "{}"}}}}}, true)
	if len(r.calls) != 1 || r.ret["value"] != tr.OutcomeUnknown {
		t.Fatalf("a not_admitted without the page's text: %d calls, %v", len(r.calls), r.ret)
	}
}

// The dated barrier's answer is the same for a Reserve refused before
// persisting and for the final barrier after a committed reservation, so the
// answer alone does not say whether the volume is reserved. Each attempt is
// refused (that attempt changed nothing), but when the reruns end without an
// ok the delete's outcome is unknown: the reservation state stays open
// ({none, committed}) until a delete of the same request id settles it.
// The older reservation sentinel (before persistence) still ends refused.
func TestDeclaredDeleteDatedBarrierUnsettledIsUnknown(t *testing.T) {
	defer func(p func(time.Duration) time.Duration) { blockActions.Pause = p }(blockActions.Pause)
	blockActions.Pause = func(time.Duration) time.Duration { return time.Millisecond }
	dated := func() eqAnswer {
		b, _ := json.Marshal(map[string]any{"code": "not_admitted", "retryable": true,
			"message": "retry the same --request-id after 2026-12-06T17:45:58Z: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = workspace delete: live until 2026-12-06T17:45:58Z: lease expiry plus clock-skew margin has not elapsed"})
		return eqAnswer{out: string(b) + "\n", code: 75}
	}
	h := reissued("v3_op_delete")
	r := runEq(t, h, eqCase{params: map[string]string{"volume": "v1"}, rules: []eqRule{{"volume-delete", []eqAnswer{dated()}}}}, true)
	if len(r.calls) != 41 || r.ret["value"] != tr.OutcomeUnknown || !strings.Contains(r.ret["detail"], "retry the same --request-id after") {
		t.Fatalf("dated barrier to the last attempt: %d calls, %v", len(r.calls), r.ret)
	}
	if !strings.Contains(r.ret["detail"], "reservation state open") {
		t.Errorf("the unknown does not say why: %q", r.ret["detail"])
	}
	sentinel := chunkErr("not_admitted", "layout: delete reservation: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = reserve volume deletion: workspace: deletion refused before persistence: workspace delete: live until T")
	r = runEq(t, h, eqCase{params: map[string]string{"volume": "v1"}, rules: []eqRule{{"volume-delete", []eqAnswer{sentinel}}}}, true)
	if len(r.calls) != 41 || r.ret["value"] != tr.OutcomeRefused {
		t.Fatalf("the sentinel to the last attempt: %d calls, %v", len(r.calls), r.ret)
	}
}

// A cancellation that wins the pause before the next attempt is an exit
// without a settling answer like the count or the guard: after the dated
// answer the delete's outcome is unknown, the state open. The older
// sentinel's twin still ends refused.
func TestDeclaredDeleteDatedBarrierCancelledInThePauseIsUnknown(t *testing.T) {
	defer func(p func(time.Duration) time.Duration) { blockActions.Pause = p }(blockActions.Pause)
	blockActions.Pause = func(time.Duration) time.Duration { return 10 * time.Second }
	dated := func() eqAnswer {
		b, _ := json.Marshal(map[string]any{"code": "not_admitted", "retryable": true,
			"message": "retry the same --request-id after 2026-12-06T17:45:58Z: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = workspace delete: live until 2026-12-06T17:45:58Z: lease expiry plus clock-skew margin has not elapsed"})
		return eqAnswer{out: string(b) + "\n", code: 75}
	}
	sentinel := chunkErr("not_admitted", "layout: delete reservation: chunkstore: volume delete not admitted: rpc error: code = FailedPrecondition desc = reserve volume deletion: workspace: deletion refused before persistence: workspace delete: live until T")
	cancelling := func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		inner := blockActions.Handler("v3_op_delete")
		once := func(ctx context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
			defer cancel() // the first answer arrives, then the run is cancelled in the pause
			return inner(ctx, actx, act)
		}
		act.Action = "v3_op_delete"
		out, _, err := randomrun.Attempts(ctx, actx, once, act, &blockModel{}, act.Params["volume"], nil)
		return out, err
	}
	start := time.Now()
	r := runEq(t, cancelling, eqCase{params: map[string]string{"volume": "v1"}, rules: []eqRule{{"volume-delete", []eqAnswer{dated()}}}}, true)
	if len(r.calls) != 1 || r.ret["value"] != tr.OutcomeUnknown || !strings.Contains(r.ret["detail"], "state open") {
		t.Fatalf("dated, cancelled in the pause: %d calls, %v", len(r.calls), r.ret)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("the cancellation did not end the pause (%s)", time.Since(start))
	}
	r = runEq(t, cancelling, eqCase{params: map[string]string{"volume": "v1"}, rules: []eqRule{{"volume-delete", []eqAnswer{sentinel}}}}, true)
	if len(r.calls) != 1 || r.ret["value"] != tr.OutcomeRefused {
		t.Fatalf("sentinel, cancelled in the pause: %d calls, %v", len(r.calls), r.ret)
	}
}

// Every dated attempt is recorded refused with effect_maybe: the answer does
// not say whether this attempt committed the reservation (a stage-1 delete
// reserves, then meets the final barrier, with the same answer), so after it
// the workspace is either unchanged or reserved for deletion. The sentinel
// (refused before persistence) carries no maybe.
func TestDeclaredDeleteDatedAttemptCarriesTheReservationMaybe(t *testing.T) {
	defer func(p func(time.Duration) time.Duration) { blockActions.Pause = p }(blockActions.Pause)
	blockActions.Pause = func(time.Duration) time.Duration { return time.Millisecond }
	b, _ := json.Marshal(map[string]any{"code": "not_admitted", "retryable": true,
		"message": "retry the same --request-id after 2026-12-06T17:45:58Z: chunkstore: volume delete not admitted"})
	dated := eqAnswer{out: string(b) + "\n", code: 75}
	r := runEq(t, reissued("v3_op_delete"), eqCase{params: map[string]string{"volume": "v1"}, rules: []eqRule{{"volume-delete", []eqAnswer{dated, {out: "{}\n"}}}}}, true)
	var maybes int
	for _, rec := range r.records {
		if rec.Kind != "complete" || rec.Verb != "delete" || rec.Outcome != tr.OutcomeRefused {
			continue
		}
		m, _ := rec.Result["effect_maybe"].(map[string]any)
		to, _ := m["to"].(map[string]any)
		if m["part"] != "workspace" || to["stderr_contains"] != "workspace: volume is being deleted" || m["cite"] == nil {
			t.Fatalf("the dated refusal carries no reservation maybe: %v", rec.Result)
		}
		maybes++
	}
	if maybes != 1 {
		t.Fatalf("%d dated refusals with the maybe, want 1: %v", maybes, r.records)
	}
}
