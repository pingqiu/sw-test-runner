package testrunner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

const whenScenario = `name: when
env:
  path: in_place
topology:
  nodes:
    host:
      is_local: true
phases:
  - name: p
    actions:
      - {action: a, node: host, when: {var: path, equals: in_place}}
      - {action: b, node: host, when: {var: path, equals: seal_return}}
      - {action: c, node: host}
`

// A step's when runs it only while a run var holds a value (a variant chosen
// by a run var), and a step it skips is recorded as skipped. Red controls:
// the other variant's step does not run; a when naming a var env does not
// declare does not load.
func TestStepWhenRunsOneVariantAndRecordsTheSkip(t *testing.T) {
	s, err := Parse([]byte(whenScenario))
	if err != nil {
		t.Fatal(err)
	}
	var ran []string
	r := NewRegistry()
	for _, n := range []string{"a", "b", "c"} {
		r.RegisterFunc(n, TierCore, func(_ context.Context, _ *ActionContext, a Action) (map[string]string, error) {
			ran = append(ran, a.Action)
			return map[string]string{"value": "ok"}, nil
		})
	}
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	actx := &ActionContext{Scenario: s, Vars: map[string]string{}, History: h, Log: func(string, ...interface{}) {}}
	res := NewEngine(r, nil).Run(context.Background(), s, actx)
	h.Close()
	if res.Status != StatusPass || strings.Join(ran, " ") != "a c" {
		t.Fatalf("status %s ran %v (%s)", res.Status, ran, res.Error)
	}
	recs := readRecords(t, p)
	skipped := 0
	for _, r := range recs {
		if r.Verb == "step_skipped" && r.Result["action"] == "b" && r.Result["when_var"] == "path" && r.Result["value"] == "in_place" {
			skipped++
		}
	}
	if skipped != 1 {
		t.Fatalf("skip records %d: %+v", skipped, recs)
	}
	if _, err := Parse([]byte(strings.Replace(whenScenario, "{var: path, equals: seal_return}", "{var: nope, equals: seal_return}", 1))); err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("an undeclared var loaded: %v", err)
	}
}
