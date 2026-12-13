package declared

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// A stable read (stable_read): an observation whose bracketed read (HEAD) must be taken with no counted
// write across it re-runs the counters read before it, the read and a counters read right after it, until
// the two counter reads agree on the compared keys, at most max_attempts times; the record keeps the
// fields of the agreeing attempt (or of the last), the attempt count in `into` ({"attempts": n}, with
// "unstable": true when no attempt agreed), and drops the after read's own field. Pure reads, repeated.
const stableDesc = head + `
 "actions": [
  {"action": "o", "verb": "observe", "kind": "observe", "runs_on": "step_node", "params": [{"name": "volume", "kind": "subject"}],
   "record": {"volume": "{{volume.name}}"},
   "steps": [
     {"name": "pre", "command": ["counters"], "runner_deadline_seconds": 2, "cite": "x.go:1",
      "read": {"kind": "json_object", "schema": {"P": "string", "W": "object"}, "fields": {"pre": {"object": {"process_id": {"value": "P"}, "head_writes": {"value": "W"}}}},
        "on_unreadable": {"pre_error": "unreadable"}, "failure_body": {}, "on_failure": {"pre_error": "exit {{exit}}"}, "on_not_run": {"pre_error": "{{error}}"}, "error_into": "pre_error"}},
     {"name": "head", "command": ["show"], "runner_deadline_seconds": 3, "cite": "x.go:2", "read": {"kind": "lines", "into": "head", "lines": 1}},
     {"name": "check", "command": ["counters"], "runner_deadline_seconds": 2, "cite": "x.go:1",
      "read": {"kind": "json_object", "schema": {"P": "string", "W": "object"}, "fields": {"check": {"object": {"process_id": {"value": "P"}, "head_writes": {"value": "W"}}}},
        "on_unreadable": {"check_error": "unreadable"}, "failure_body": {}, "on_failure": {"check_error": "exit {{exit}}"}, "on_not_run": {"check_error": "{{error}}"}, "error_into": "check_error"}},
     {"name": "later", "command": ["later"], "runner_deadline_seconds": 1, "cite": "x.go:3", "read": {"kind": "lines", "into": "later", "lines": 1}}
   ],
   "stable_read": {"before": "pre", "read": ["head"], "after": "check", "before_field": "pre", "after_field": "check",
     "compare": ["process_id", "head_writes"], "max_attempts": 3, "into": "head_read", "cite": "x.go:4", "why": "no counted write across the read"}}
 ],
 "exceptions": []}`

func counters(n int) answer {
	return answer{out: `{"P": "p1", "W": {"clean-begin": ` + string(rune('0'+n)) + `}}`}
}

func runStable(t *testing.T, answers []answer) (*node, map[string]any) {
	t.Helper()
	f, err := Parse([]byte(stableDesc))
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "h.jsonl")
	h, err := tr.OpenHistory(p)
	if err != nil {
		t.Fatal(err)
	}
	n := &node{answers: answers}
	sub := &subject{f: map[string]string{}}
	x := &Executor{File: f, Lookup: lookup,
		Node:    func(*tr.ActionContext, string) (Runner, error) { return &SimHost{Inner: n}, nil },
		Subject: func(_ *tr.ActionContext, name string) (Subject, error) { sub.f["name"] = name; return sub, nil }}
	actx := &tr.ActionContext{History: h, Vars: map[string]string{"bin": "/b"}, Log: func(string, ...interface{}) {}}
	if _, err := x.Handler("o")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1"}}); err != nil {
		t.Fatal(err)
	}
	h.Close()
	rs := readRecords(t, p)
	return n, rs[0].Result
}

func headText(res map[string]any) string {
	h, _ := res["head"].(map[string]any)
	l, _ := h["text"].([]any)
	if len(l) == 0 {
		return ""
	}
	s, _ := l[0].(string)
	return s
}

func cmds(n *node) string {
	var out []string
	for _, c := range n.calls {
		f := strings.Fields(c)
		out = append(out, f[len(f)-1])
	}
	return strings.Join(out, " ")
}

func TestStableReadAtOnce(t *testing.T) {
	n, res := runStable(t, []answer{counters(5), {out: "gen 20"}, counters(5), {out: "x"}})
	if cmds(n) != "counters show counters later" {
		t.Fatalf("calls %q", cmds(n))
	}
	hr, _ := res["head_read"].(map[string]any)
	if headText(res) != "gen 20" || hr["attempts"] != float64(1) || hr["unstable"] != nil {
		t.Fatalf("result %v", res)
	}
	if _, kept := res["check"]; kept {
		t.Fatalf("the after read's field is kept: %v", res)
	}
	if pre, _ := res["pre"].(map[string]any); pre["process_id"] != "p1" {
		t.Fatalf("pre %v", res["pre"])
	}
}

func TestStableReadSecondAttempt(t *testing.T) {
	// a write counted during the first read: attempt 2 agrees; HEAD and the before read are attempt 2's
	n, res := runStable(t, []answer{counters(5), {out: "gen 20"}, counters(9), counters(9), {out: "gen 28"}, counters(9), {out: "x"}})
	if cmds(n) != "counters show counters counters show counters later" {
		t.Fatalf("calls %q", cmds(n))
	}
	hr, _ := res["head_read"].(map[string]any)
	pre, _ := res["pre"].(map[string]any)
	w, _ := pre["head_writes"].(map[string]any)
	if headText(res) != "gen 28" || hr["attempts"] != float64(2) || hr["unstable"] != nil || w["clean-begin"] != float64(9) {
		t.Fatalf("result %v", res)
	}
}

func TestStableReadNeverStable(t *testing.T) {
	n, res := runStable(t, []answer{counters(1), {out: "gen 1"}, counters(2), counters(3), {out: "gen 2"}, counters(4),
		counters(5), {out: "gen 3"}, counters(6), {out: "x"}})
	if cmds(n) != "counters show counters counters show counters counters show counters later" {
		t.Fatalf("calls %q: at most 3 attempts", cmds(n))
	}
	hr, _ := res["head_read"].(map[string]any)
	if headText(res) != "gen 3" || hr["attempts"] != float64(3) || hr["unstable"] != true {
		t.Fatalf("result %v", res)
	}
}

func TestStableReadUncomparableRecordsNoAttempts(t *testing.T) {
	// the after read fails: nothing to compare, one attempt, no head_read field (no evidence either way)
	n, res := runStable(t, []answer{counters(5), {out: "gen 20"}, {code: 7}, {out: "x"}})
	if cmds(n) != "counters show counters later" {
		t.Fatalf("calls %q", cmds(n))
	}
	if _, has := res["head_read"]; has {
		t.Fatalf("result %v", res)
	}
}

func TestStableReadParseRedControls(t *testing.T) {
	for name, edit := range map[string][2]string{
		"an unknown step":    {`"after": "check"`, `"after": "nope"`},
		"steps out of order": {`"before": "pre", "read": ["head"], "after": "check"`, `"before": "check", "read": ["head"], "after": "pre"`},
		"not contiguous":     {`"read": ["head"]`, `"read": []`},
		"too many attempts":  {`"max_attempts": 3`, `"max_attempts": 4`},
		"no attempts":        {`"max_attempts": 3`, `"max_attempts": 0`},
		"nothing compared":   {`"compare": ["process_id", "head_writes"]`, `"compare": []`},
		"no cite":            {`"cite": "x.go:4"`, `"cite": ""`},
		"no into":            {`"into": "head_read"`, `"into": ""`},
	} {
		if _, err := Parse([]byte(strings.Replace(stableDesc, edit[0], edit[1], 1))); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
	if _, err := Parse([]byte(stableDesc)); err != nil {
		t.Fatalf("green: %v", err)
	}
}

func TestStableReadBound(t *testing.T) {
	f, err := Parse([]byte(stableDesc))
	if err != nil {
		t.Fatal(err)
	}
	a := &f.Actions[0]
	runs := map[string]int{}
	for _, st := range a.Steps {
		runs[st.Name] = a.StepRuns(st.Name)
	}
	if runs["pre"] != 3 || runs["head"] != 3 || runs["check"] != 3 || runs["later"] != 1 {
		t.Fatalf("step runs %v", runs)
	}
}
