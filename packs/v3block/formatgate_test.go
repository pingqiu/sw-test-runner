package v3block

import (
	"reflect"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The finalize's typed answers (product #939, cmd/sw-block/cluster_format.go
// runClusterFinalizeFormat: exit 0 finalized or already, 2 refused, 75
// unavailable, 1 any other failure; one --json shape {result, reason,
// hosts [{server, reported}], format_level, message}). Only the exit code
// and the typed fields decide; the message is recorded, never matched. Red
// controls: an exit 0 whose JSON does not decode, or names another result,
// is unknown; exit 75 and a failed write (exit 1) are unknown, never
// refused; a usage failure (exit 1, reason usage: nothing sent) is refused
// locally.
func TestFinalizeFormatOutcomeMapsTheProductsAnswers(t *testing.T) {
	const refusedJSON = `{"result":"refused","reason":"FORMAT_HOSTS_TOO_OLD","hosts":[{"server":"a-v1","reported":"process 127.0.0.1:21021 of v1 (reads level 0)"},{"server":"b-v1","reported":"no report"}],"format_level":0,"message":"format finalize refused: hosts with a volume or a report do not read format level 1: a-v1 (...), b-v1 (no report); upgrade each one, or retire it (sw-block cluster retire-host)"}` + "\n"
	for name, c := range map[string]struct {
		exit           int
		stdout, stderr string
		want           string
		res            map[string]any
	}{
		"raised": {0, `{"result":"finalized","reason":"","hosts":[],"format_level":1,"message":"v1.0.x binaries now refuse this cluster's stores"}` + "\n", "", tr.OutcomeOK,
			map[string]any{"exit": 0, "result": "finalized", "format_level": 1, "already": false}},
		"already": {0, `{"result":"already","reason":"","hosts":[],"format_level":1,"message":"already finalized; nothing written"}` + "\n", "", tr.OutcomeOK,
			map[string]any{"exit": 0, "result": "already", "format_level": 1, "already": true}},
		"hosts too old": {2, refusedJSON, "sw-block: cluster finalize-format: format finalize refused: ...\n", tr.OutcomeRefused,
			map[string]any{"exit": 2, "result": "refused", "typed_reason": "FORMAT_HOSTS_TOO_OLD", "reason": "hosts_too_old", "hosts_too_old": []string{"a-v1", "b-v1"},
				"hosts_reported": map[string]string{"a-v1": "process 127.0.0.1:21021 of v1 (reads level 0)", "b-v1": "no report"},
				"detail":         "format finalize refused: hosts with a volume or a report do not read format level 1: a-v1 (...), b-v1 (no report); upgrade each one, or retire it (sw-block cluster retire-host)"}},
		"unavailable": {75, `{"result":"unavailable","reason":"Unavailable","hosts":[],"format_level":0,"message":"dial m:1: connection refused"}` + "\n", "sw-block: cluster finalize-format: dial\n", tr.OutcomeUnknown,
			map[string]any{"exit": 75, "result": "unavailable", "typed_reason": "Unavailable", "detail": "dial m:1: connection refused"}},
		"write failed": {1, `{"result":"failed","reason":"Internal","hosts":[],"format_level":0,"message":"format finalize: attestation: disk full"}` + "\n", "", tr.OutcomeUnknown,
			map[string]any{"exit": 1, "result": "failed", "typed_reason": "Internal", "detail": "format finalize: attestation: disk full"}},
		"usage": {1, `{"result":"failed","reason":"usage","hosts":[],"format_level":0,"message":"--master is required"}` + "\n", "usage: ...\n", tr.OutcomeRefused,
			map[string]any{"exit": 1, "result": "failed", "typed_reason": "usage", "reason": "refused_locally", "detail": "--master is required"}},
		"ok, no JSON":        {0, "format level 1 finalized: v1.0.x binaries now refuse this cluster's stores\n", "", tr.OutcomeUnknown, nil},
		"ok, another result": {0, `{"result":"refused","reason":"","hosts":[],"format_level":1,"message":""}` + "\n", "", tr.OutcomeUnknown, nil},
		"ok, no level":       {0, `{"result":"finalized","reason":"","hosts":[]}` + "\n", "", tr.OutcomeUnknown, nil},
		"refused, no JSON": {2, "", "sw-block: cluster finalize-format: refused\n", tr.OutcomeRefused,
			map[string]any{"exit": 2, "reason": "refused", "detail": "sw-block: cluster finalize-format: refused"}},
		"other exit": {3, "", "boom\n", tr.OutcomeUnknown, map[string]any{"exit": 3, "detail": "boom"}},
	} {
		out, res := finalizeFormatOutcome(c.exit, c.stdout, c.stderr)
		if out != c.want {
			t.Errorf("%s: outcome %s, want %s (%v)", name, out, c.want, res)
			continue
		}
		if c.res != nil && !reflect.DeepEqual(res, c.res) {
			t.Errorf("%s: result\n %#v\nwant\n %#v", name, res, c.res)
		}
	}
}

// A change of the product's message text changes no outcome and no typed
// field: the same answers with every message rewritten map to the same
// outcome, reason and hosts.
func TestFinalizeFormatOutcomeIgnoresTheMessageText(t *testing.T) {
	for _, exit := range []int{0, 1, 2, 75} {
		for _, body := range []string{
			`{"result":"finalized","reason":"","hosts":[],"format_level":1,"message":"%s"}`,
			`{"result":"refused","reason":"FORMAT_HOSTS_TOO_OLD","hosts":[{"server":"b-v1","reported":"x"}],"format_level":0,"message":"%s"}`,
			`{"result":"failed","reason":"usage","hosts":[],"format_level":0,"message":"%s"}`,
		} {
			a1, r1 := finalizeFormatOutcome(exit, strings.Replace(body, "%s", "format finalize refused: registered hosts do not read format level 1", 1)+"\n", "one text\n")
			a2, r2 := finalizeFormatOutcome(exit, strings.Replace(body, "%s", "completely different words", 1)+"\n", "another text\n")
			delete(r1, "detail")
			delete(r2, "detail")
			if a1 != a2 || !reflect.DeepEqual(r1, r2) {
				t.Errorf("exit %d %s: %s %v vs %s %v", exit, body, a1, r1, a2, r2)
			}
		}
	}
}

// The retire's typed answers (cmd/sw-block/cluster_format.go
// runClusterRetireHost at seaweed-block main 00916176: exit 0 retired, 2
// refused, 75 unavailable, 1 any other failure, usage included; one --json
// shape {result, reason, server, volumes, message}). Only the exit code and
// the typed fields decide; the message is recorded, never matched. Red
// controls: an exit 0 without the retired answer naming this server is
// unknown; exit 75 and a failure are unknown; a usage failure is refused
// locally.
func TestRetireHostOutcomeMapsTheProductsAnswers(t *testing.T) {
	for name, c := range map[string]struct {
		exit   int
		stdout string
		want   string
		res    map[string]any
	}{
		"retired": {0, `{"result":"retired","reason":"","server":"b-v1","volumes":[],"message":"host retired from the node inventory"}`, tr.OutcomeOK,
			map[string]any{"exit": 0, "result": "retired"}},
		"retired, another server": {0, `{"result":"retired","reason":"","server":"b-v2","volumes":[],"message":""}`, tr.OutcomeUnknown, nil},
		"ok, no JSON":             {0, "host b-v1 retired\n", tr.OutcomeUnknown, nil},
		"holds work": {2, `{"result":"refused","reason":"HOST_HOLDS_WORK","server":"b-v1","volumes":["v1","v2"],"message":"retire refused: host \"b-v1\" holds a lease or an assignment for volumes v1, v2; move them first"}`, tr.OutcomeRefused,
			map[string]any{"exit": 2, "result": "refused", "typed_reason": "HOST_HOLDS_WORK", "reason": "holds_work", "volumes": []string{"v1", "v2"},
				"detail": "retire refused: host \"b-v1\" holds a lease or an assignment for volumes v1, v2; move them first"}},
		"refused, another reason": {2, `{"result":"refused","reason":"FailedPrecondition","server":"b-v1","volumes":[],"message":"retire refused: host \"b-v1\" is not registered"}`, tr.OutcomeRefused,
			map[string]any{"exit": 2, "result": "refused", "typed_reason": "FailedPrecondition", "reason": "refused", "detail": "retire refused: host \"b-v1\" is not registered"}},
		"unavailable": {75, `{"result":"unavailable","reason":"Unavailable","server":"b-v1","volumes":[],"message":"dial m:1: refused"}`, tr.OutcomeUnknown,
			map[string]any{"exit": 75, "result": "unavailable", "typed_reason": "Unavailable", "detail": "dial m:1: refused"}},
		"failed": {1, `{"result":"failed","reason":"Internal","server":"b-v1","volumes":[],"message":"retire: write: disk full"}`, tr.OutcomeUnknown,
			map[string]any{"exit": 1, "result": "failed", "typed_reason": "Internal", "detail": "retire: write: disk full"}},
		"usage": {1, `{"result":"failed","reason":"usage","server":"","volumes":[],"message":"--master, --server and --confirm are required"}`, tr.OutcomeRefused,
			map[string]any{"exit": 1, "result": "failed", "typed_reason": "usage", "reason": "refused_locally", "detail": "--master, --server and --confirm are required"}},
		"refused, no JSON": {2, "", tr.OutcomeRefused, map[string]any{"exit": 2, "reason": "refused"}},
		"another exit":     {3, "", tr.OutcomeUnknown, map[string]any{"exit": 3}},
	} {
		out, res := retireHostOutcome("b-v1", c.exit, c.stdout, "")
		if out != c.want {
			t.Errorf("%s: outcome %s, want %s (%v)", name, out, c.want, res)
			continue
		}
		if c.res != nil && !reflect.DeepEqual(res, c.res) {
			t.Errorf("%s: result\n %#v\nwant\n %#v", name, res, c.res)
		}
	}
	// The message text decides nothing.
	_, r1 := retireHostOutcome("b-v1", 2, `{"result":"refused","reason":"HOST_HOLDS_WORK","server":"b-v1","volumes":["v1"],"message":"one text"}`, "x")
	_, r2 := retireHostOutcome("b-v1", 2, `{"result":"refused","reason":"HOST_HOLDS_WORK","server":"b-v1","volumes":["v1"],"message":"other words"}`, "y")
	delete(r1, "detail")
	delete(r2, "detail")
	if !reflect.DeepEqual(r1, r2) {
		t.Errorf("the message changed the fields: %v vs %v", r1, r2)
	}
}

// The typed preview (force-move --dry-run --json, product #939): admitted
// ok; not admitted refused, the barrier from the typed until, the master's
// typed reason recorded when the answer carries one (typed_reason); the
// preview's reason text is never read. A failed preview call is judged by
// its exit code. And the typed move records the master's reason the same
// way (typed_reason BINARY_TOO_OLD on a refused move).
func TestForceMoveTypedPreviewAndReason(t *testing.T) {
	for name, c := range map[string]struct {
		exit   int
		stdout string
		want   string
		res    map[string]any
	}{
		"admitted":     {0, `{"admitted":true,"until":"","code":""}`, tr.OutcomeOK, map[string]any{"exit": 0, "answer": "json", "code": ""}},
		"barrier":      {0, `{"admitted":false,"until":"2026-12-01T00:00:00Z","code":"FailedPrecondition"}`, tr.OutcomeRefused, map[string]any{"exit": 0, "answer": "json", "code": "FailedPrecondition", "reason": "barrier", "admissible_at_ns": int64(1796083200000000000)}},
		"not admitted": {0, `{"admitted":false,"until":"","code":"FailedPrecondition"}`, tr.OutcomeRefused, map[string]any{"exit": 0, "answer": "json", "code": "FailedPrecondition", "reason": "refused"}},
		"typed reason": {0, `{"admitted":false,"until":"","code":"FailedPrecondition","reason":"BINARY_TOO_OLD"}`, tr.OutcomeRefused, map[string]any{"exit": 0, "answer": "json", "code": "FailedPrecondition", "reason": "refused", "typed_reason": "BINARY_TOO_OLD"}},
		"call refused": {1, `{"admitted":false,"until":"","code":"FailedPrecondition","reason":"BINARY_TOO_OLD"}`, tr.OutcomeRefused, map[string]any{"exit": 1, "answer": "json", "code": "FailedPrecondition", "reason": "refused", "typed_reason": "BINARY_TOO_OLD", "detail": ""}},
		"no JSON":      {0, "forced move not admitted: move target node \"a-v1\" reads format level 0 (binary_too_old)", tr.OutcomeUnknown, nil},
		"unknown":      {3, `{"admitted":false,"code":"Unavailable"}`, tr.OutcomeUnknown, nil},
	} {
		out, res := forcePreviewTypedOutcome(c.exit, c.stdout, "")
		if out != c.want {
			t.Errorf("%s: outcome %s, want %s (%v)", name, out, c.want, res)
			continue
		}
		if c.res != nil && !reflect.DeepEqual(res, c.res) {
			t.Errorf("%s: result\n %#v\nwant\n %#v", name, res, c.res)
		}
	}
	out, res := forceMoveTypedOutcome("v1-force-3", 1, `{"admitted":false,"until":"","code":"FailedPrecondition","reason":"BINARY_TOO_OLD"}`, "sw-block ops workspace force-move: refused by the master (nothing moved): any words\n")
	if out != tr.OutcomeRefused || res["typed_reason"] != "BINARY_TOO_OLD" {
		t.Errorf("a refused typed move: %s %v", out, res)
	}
	_, res2 := forceMoveTypedOutcome("v1-force-3", 1, `{"admitted":false,"until":"","code":"FailedPrecondition","reason":"BINARY_TOO_OLD"}`, "sw-block ops workspace force-move: other words entirely\n")
	if res2["typed_reason"] != res["typed_reason"] || res2["reason"] != res["reason"] {
		t.Errorf("the message text changed the typed fields: %v vs %v", res, res2)
	}
}

// The format gate's operations carry the model's action names (FormatGate
// Finalize and Retire: the product's invariant table, docs/design/
// invariants.md INV-FMT-RETIRE-001 "FormatGate Retire"): one vocabulary for
// models, code and runner.
func TestFormatGateOpIDsAreTheModelsActions(t *testing.T) {
	for verb, want := range map[string]string{"finalize_format": "FormatGate.Finalize", "retire_host": "FormatGate.Retire"} {
		if opIDs[verb] != want {
			t.Errorf("verb %s: op id %q, want %q", verb, opIDs[verb], want)
		}
	}
}

// A typed preview needs its admission field: exit 0 with JSON that decodes
// but carries no boolean admitted ({}, null, an unrelated object, a wrong
// type, null admitted) is unknown, never a refusal.
func TestForcePreviewTypedNeedsABooleanAdmission(t *testing.T) {
	for _, body := range []string{`{}`, `null`, `{"code":"FailedPrecondition"}`, `{"admitted":"false","code":"FailedPrecondition"}`,
		`{"admitted":null,"code":"FailedPrecondition"}`, `{"admitted":0}`, `[]`, `"x"`} {
		if out, res := forcePreviewTypedOutcome(0, body, ""); out != tr.OutcomeUnknown {
			t.Errorf("%s: %s %v, want unknown", body, out, res)
		}
	}
	if out, _ := forcePreviewTypedOutcome(0, `{"admitted":false}`, ""); out != tr.OutcomeRefused {
		t.Errorf("admitted false: %s, want refused", out)
	}
}

// typed_answer all takes no barrier evidence from text: a refused move
// whose typed until is absent or invalid records no barrier, whatever the
// "admissible at" sentence says, and a rewritten barrier sentence changes
// neither outcome nor fields (detail aside). A valid typed until is the
// barrier. The legacy typed_answer true keeps its text fallback.
func TestForceMoveTypedAllTakesNoBarrierFromText(t *testing.T) {
	const body = `{"admitted":false,"until":"","code":"FailedPrecondition"}`
	errs := []string{
		"sw-block ops workspace force-move: refused by the master (nothing moved): lease\nsw-block ops workspace force-move: admissible at 2026-12-01T00:00:00Z, master clock (the lease horizon plus clock skew); wait, there is no bypass\n",
		"sw-block ops workspace force-move: refused by the master (nothing moved): lease\nsw-block ops workspace force-move: admissible at 2027-01-01T09:30:00.5Z, master clock\n",
		"sw-block ops workspace force-move: refused\nadmissible at not-a-time, master clock\n",
		"sw-block ops workspace force-move: refused\n",
	}
	var first map[string]any
	for i, e := range errs {
		for _, body := range []string{body, `{"admitted":false,"until":"garbage","code":"FailedPrecondition"}`} {
			out, res := forceMoveTypedOnly("v1-force-3", 1, body, e)
			if out != tr.OutcomeRefused {
				t.Fatalf("case %d: %s %v", i, out, res)
			}
			if _, ok := res["admissible_at_ns"]; ok || res["reason"] != "refused" {
				t.Errorf("case %d %s: barrier evidence from text in typed mode: %v", i, body, res)
			}
			delete(res, "detail")
			if first == nil {
				first = res
			} else if !reflect.DeepEqual(first, res) {
				t.Errorf("case %d: the barrier sentence changed the fields: %v vs %v", i, first, res)
			}
		}
	}
	_, res := forceMoveTypedOnly("v1-force-3", 1, `{"admitted":false,"until":"2026-12-01T00:00:00Z","code":"FailedPrecondition"}`, errs[1])
	if res["reason"] != "barrier" || res["admissible_at_ns"] != int64(1796083200000000000) {
		t.Errorf("a valid typed until: %v", res)
	}
	_, legacy := forceMoveTypedOutcome("v1-force-3", 1, body, errs[0])
	if legacy["reason"] != "barrier" {
		t.Errorf("the legacy typed mode lost its text fallback: %v", legacy)
	}
}
