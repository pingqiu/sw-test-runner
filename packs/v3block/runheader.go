package v3block

import (
	"context"
	"fmt"

	tr "github.com/pingqiu/sw-test-runner"
)

// runHeaderFields are the run settings v3_run_header records, each a step
// param (empty allowed) a checker reads and no other step records.
var runHeaderFields = []string{"product_loop_interval"}

// runHeaderOptional are the settings recorded only when a step gives them:
// deviation, the scenario's declared departure from the product's normal
// setup that a reader of the result must see (T8's single-host relay: the
// holder-host identity check not exercised); variant and gen_seed, a T8
// loss run's draw (loss_kill or loss_live) and the seed it came from;
// tls_fingerprints, the sha256 fingerprints of a mutual-TLS run's
// certificates (never a key).
var runHeaderOptional = []string{"deviation", "variant", "gen_seed", "tls_fingerprints"}

// v3RunHeader writes one observe record run_header: the run's settings a
// checker reads from the history alone. product_loop_interval is the
// master's --lifecycle-product-loop-interval, empty when the loop is off
// (the v1.0.0 standalone default); the unknown-cut placement reads it to
// tell the product moving a volume itself (loop on) from a holder changed
// unasked (loop off). It calls no product command. Each field is a
// required param: a step that leaves one out is refused, not defaulted.
func v3RunHeader(_ context.Context, actx *tr.ActionContext, act tr.Action) (map[string]string, error) {
	if actx.History == nil {
		return nil, fmt.Errorf("v3_run_header: no history (a run bundle is needed)")
	}
	res := map[string]any{}
	for _, k := range runHeaderFields {
		v, ok := act.Params[k]
		if !ok {
			return nil, fmt.Errorf("v3_run_header: param %s is required (empty: off)", k)
		}
		res[k] = v
	}
	for _, k := range runHeaderOptional {
		if v := act.Params[k]; v != "" {
			res[k] = v
		}
	}
	if err := actx.History.Observe(tr.HistoryObserve, tr.HistoryRecord{Client: "runner", Verb: "run_header", Result: res}); err != nil {
		return nil, err
	}
	return nil, nil
}
