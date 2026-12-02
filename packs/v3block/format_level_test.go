package v3block

import (
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// The cluster's format level, read from the master as typed evidence: the
// runner's lease rows differ between level 0 (v1.0's horizon rules) and
// level 1, and a fresh cluster at the pin starts at level 1
// (core/host/master/host.go:308-321). v3_op_format_level is one
// `sw-block cluster format-level --master <master>` (its only answer is the
// line "format level N", exit 0; exit 1 when the master does not answer,
// exit 2 on usage: cmd/sw-block/cluster_format.go:64-84), recorded as one
// observe record format_level {cluster_format_level: {exit, text}}; the
// checkers read the level only from an exit 0 whose whole answer is that
// line (checkers/product_block.py master_format_level).

func TestDeclaredFormatLevelObservation(t *testing.T) {
	for _, c := range []struct {
		out  string
		code int
		exit float64
		text string
	}{{"format level 1\n", 0, 0, "format level 1"}, {"format level 0\n", 0, 0, "format level 0"}, {"", 1, 1, ""}} {
		rules := []eqRule{{"cluster format-level", []eqAnswer{{out: c.out, code: c.code}}}}
		r := runEq(t, blockActions.Handler("v3_op_format_level"), eqCase{name: "format level", params: map[string]string{}, rules: rules}, true)
		if r.err != nil || len(r.calls) != 1 {
			t.Fatalf("%q: %v %q", c.out, r.err, r.calls)
		}
		if !strings.Contains(r.calls[0], "/sw-block cluster format-level --master 127.0.0.1:9333 --timeout 20s") {
			t.Errorf("command %q", r.calls[0])
		}
		var obs *tr.HistoryRecord
		for i := range r.records {
			if r.records[i].Kind == tr.HistoryObserve {
				obs = &r.records[i]
			}
		}
		if obs == nil || obs.Verb != "format_level" {
			t.Fatalf("%q: records %+v", c.out, r.records)
		}
		got, _ := obs.Result["cluster_format_level"].(map[string]any)
		text, _ := got["text"].([]any)
		first := ""
		if len(text) > 0 {
			first, _ = text[0].(string)
		}
		if got == nil || got["exit"] != c.exit || first != c.text {
			t.Errorf("%q: result %+v", c.out, obs.Result)
		}
	}
}

// The fresh-cluster scenarios read the master's level after it starts and
// before the first create: their histories carry the typed level, so no
// lease row falls back to an assumed one (and no level-0 rule is applied to
// a level-1 cluster).
func TestFreshScenariosReadTheClusterFormatLevel(t *testing.T) {
	for _, f := range []string{"../../scenarios/v3block/m0-sequence.yaml", "../../scenarios/v3block/t8-netcut.yaml"} {
		s, err := tr.ParseFile(f)
		if err != nil {
			t.Fatal(err)
		}
		read, create, n := -1, -1, 0
		for _, ph := range s.Phases {
			for _, a := range ph.Actions {
				if a.Action == "v3_op_format_level" && read < 0 {
					read = n
				}
				if a.Action == "v3_op_create" && create < 0 {
					create = n
				}
				n++
			}
		}
		if read < 0 || create < 0 || read > create {
			t.Errorf("%s: the cluster's format level is read at action %d, the first create is action %d: read it before any create", f, read, create)
		}
	}
}
