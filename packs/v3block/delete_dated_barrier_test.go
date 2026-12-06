package v3block

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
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
