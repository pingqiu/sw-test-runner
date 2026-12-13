package v3block

import (
	"testing"
	"time"
)

// The runner's start guard takes the TM row from checks.json: the move and
// attach actions and the 30 s / 65 s bounds; a row without its cite, or
// whose bounds make no interval, gives no rule.
func TestStartTimingIsTheTMRow(t *testing.T) {
	after, then, within, notBefore, ok := (&blockModel{}).StartTiming()
	if !ok || after != "v3_op_move" || then != "v3_op_attach" || within != 30*time.Second || notBefore != 65*time.Second {
		t.Fatalf("start timing %q %q %v %v %v", after, then, within, notBefore, ok)
	}
	for _, bad := range []string{
		`{"start_after": [{"after": "move", "then": "attach", "within_seconds": 30, "else_not_before_seconds": 65}]}`,
		`{"start_after": [{"after": "move", "then": "attach", "within_seconds": 30, "else_not_before_seconds": 20, "cite": "x"}]}`,
		`{"start_after": []}`,
	} {
		if _, ok := readStartFacts([]byte(bad)); ok {
			t.Errorf("a rule from %s", bad)
		}
	}
}
