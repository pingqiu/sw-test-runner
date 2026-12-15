package v3block

// The block's timing rule for a start (checks.json start_after, the TM
// row): after a clean move answered ok, the volume's next attach comes
// within within_seconds of the move's completion, or not before
// else_not_before_seconds after it (docs/volume-lifecycle.md:307-313). The
// generator owes the start at once (moveStart), but a scheduled fault, its
// healthy wait or the end of a fault run may come between: the runner
// guards the dispatch on its clock (randomrun.StartTimer), from this row.

import (
	"encoding/json"
	"time"

	"github.com/pingqiu/sw-test-runner/randomrun"
)

// startFacts is the TM row as the runner's guard takes it: the typed
// actions of its verbs and its two bounds.
type startFacts struct {
	after, then         string // the typed actions
	afterVerb, thenVerb string // the verbs their records carry (the row's)
	within, notBefore   time.Duration
}

// readStartFacts reads the start_after row of a clean move then an attach
// (the one row the generator's moves meet); false when there is none or
// its bounds do not make an interval.
func readStartFacts(b []byte) (startFacts, bool) {
	var c struct {
		StartAfter []struct {
			After     string  `json:"after"`
			Then      string  `json:"then"`
			Within    float64 `json:"within_seconds"`
			NotBefore float64 `json:"else_not_before_seconds"`
			Cite      string  `json:"cite"`
		} `json:"start_after"`
	}
	if json.Unmarshal(b, &c) != nil {
		return startFacts{}, false
	}
	for _, r := range c.StartAfter {
		if r.After == "move" && r.Then == "attach" && r.Cite != "" && r.Within > 0 && r.NotBefore > r.Within {
			return startFacts{after: "v3_op_" + r.After, then: "v3_op_" + r.Then, afterVerb: r.After, thenVerb: r.Then,
				within: time.Duration(r.Within * float64(time.Second)), notBefore: time.Duration(r.NotBefore * float64(time.Second))}, true
		}
	}
	return startFacts{}, false
}

var genStart, genStartOK = readStartFacts(checksJSON)

// StartRule is the TM row for the runner's start guards: the typed
// actions (dispatch) and the verbs their records carry (invocation).
func (m *blockModel) StartRule() (randomrun.StartRule, bool) {
	return randomrun.StartRule{AfterAction: genStart.after, ThenAction: genStart.then,
		AfterVerb: genStart.afterVerb, ThenVerb: genStart.thenVerb, Within: genStart.within, NotBefore: genStart.notBefore}, genStartOK
}

var _ randomrun.StartTimer = (*blockModel)(nil)
