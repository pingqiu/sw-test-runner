package v3block

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// v3_op_format_level reads the cluster's store format level with the product's command (`sw-block cluster
// format-level --master ADDR`, which prints "format level N" and exits 0, and exits nonzero when it cannot answer)
// and maps the answer: ok with format_level only on exit 0 and exactly the line "format level N"; anything else is
// unknown, never a level. It never reads a log.
func TestReadFormatLevel(t *testing.T) {
	e := opEnv{bin: "/b", master: "127.0.0.1:19600"}
	for _, c := range []struct {
		name   string
		answer fakeAnswer
		want   string
		level  any // nil: no format_level recorded
	}{
		{"level 1", ok("format level 1\n"), tr.OutcomeOK, 1},
		{"level 0", ok("format level 0\n"), tr.OutcomeOK, 0},
		{"a bare number is not the product's line", ok("1\n"), tr.OutcomeUnknown, nil},
		{"a second line", ok("format level 1\nformat level 0\n"), tr.OutcomeUnknown, nil},
		{"not a number", ok("format level one\n"), tr.OutcomeUnknown, nil},
		{"a leading zero", ok("format level 01\n"), tr.OutcomeUnknown, nil},
		{"empty", ok(""), tr.OutcomeUnknown, nil},
		{"master unreachable (exit 1)", fakeAnswer{out: "", errOut: "sw-block: cluster format-level: unavailable", code: 1}, tr.OutcomeUnknown, nil},
		{"usage (exit 2)", fakeAnswer{errOut: "usage", code: 2}, tr.OutcomeUnknown, nil},
		{"a level printed on a failing exit", fakeAnswer{out: "format level 1\n", code: 1}, tr.OutcomeUnknown, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := (&fakeNode{}).on("cluster format-level", c.answer)
			res := readFormatLevel(context.Background(), n, e, "start")
			if !n.issued("/b/sw-block cluster format-level --master 127.0.0.1:19600") {
				t.Fatalf("not the product's command with the run's master: %v", n.calls)
			}
			if res["answer"] != c.want || res["at"] != "start" || res["exit"] != c.answer.code {
				t.Fatalf("answer %v at %v exit %v, want %s start %d: %v", res["answer"], res["at"], res["exit"], c.want, c.answer.code, res)
			}
			lv, has := res["format_level"]
			if c.level == nil {
				if has {
					t.Fatalf("a level recorded from an answer that is no level: %v", res)
				}
				if res["detail"] == "" || res["detail"] == nil {
					t.Fatalf("an unknown answer without its detail: %v", res)
				}
				return
			}
			if lv != c.level {
				t.Fatalf("format_level %v (%T), want %v", lv, lv, c.level)
			}
		})
	}
}

// The reading is an observation of the history (verb format_level, no volume), with its point in the run.
func TestFormatLevelIsAnObservation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	h, err := tr.OpenHistory(path)
	if err != nil {
		t.Fatal(err)
	}
	actx := &tr.ActionContext{History: h, Log: func(string, ...interface{}) {}}
	n := (&fakeNode{}).on("cluster format-level", ok("format level 1\n"))
	out, err := observeFormatLevel(context.Background(), actx, n, opEnv{bin: "/b", master: "m:1", client: "c1"}, "end")
	if err != nil || out["value"] != tr.OutcomeOK {
		t.Fatalf("%v %v", out, err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	var r tr.HistoryRecord
	if err := json.Unmarshal([]byte(strings.SplitN(string(b), "\n", 2)[0]), &r); err != nil {
		t.Fatal(err)
	}
	// an observation of the model's state FormatGate.level, not an action: no op, the state named as observed
	if r.Kind != tr.HistoryObserve || r.Verb != "format_level" || r.Volume != "" || r.Op != "" || r.Result["observes"] != "FormatGate.level" ||
		r.Result["at"] != "end" || r.Result["answer"] != tr.OutcomeOK || r.Result["format_level"] != float64(1) {
		t.Fatalf("record %+v", r)
	}
	// the point in the run is required: a reading names where it was taken
	for _, at := range []string{"", "middle"} {
		if _, err := observeFormatLevel(context.Background(), actx, n, opEnv{bin: "/b", master: "m:1"}, at); err == nil {
			t.Errorf("at %q accepted", at)
		}
	}
}
