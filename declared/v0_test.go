package declared

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
)

// The V0 scale rehearsal's executor features: a variant's deadline grown by
// a step param (plus_param), an error_body's ok answer recorded (result_ok),
// an observation step skipped by several conditions (when_all), and a lines
// read's fields beside its text.

const v0Desc = head + `
 "actions": [
  {"action": "p_cut", "verb": "cut", "op": "Store.Cut", "runs_on": "step_node",
   "params": [{"name": "volume", "kind": "subject", "vars": true}, {"name": "t", "kind": "int", "default": "60"}],
   "record": {"volume": "{{volume.name}}", "args": {"t": {"template": "{{t}}", "type": "int"}}},
   "variants": [{"command": ["{{config.bin}}/cut", "--timeout", "{{t}}s"], "runner_deadline_seconds": 30, "plus_param": {"name": "t", "default": 60}, "cite": "x.go:1",
     "decode": {"kind": "error_body", "path": "cut", "result_ok": {"stats": "stats", "noop": "noop", "gen": "headGen", "cands": "stats.candidateChunks"}}}]},
  {"action": "p_look", "verb": "look", "kind": "observe", "runs_on": "step_node",
   "params": [{"name": "volume", "kind": "subject", "vars": true}, {"name": "files", "kind": "enum", "values": ["listed", "skipped"], "default": "listed"},
     {"name": "depth", "kind": "enum", "values": ["data", "meta"], "default": "data"}],
   "record": {"volume": "{{volume.name}}"},
   "steps": [
     {"name": "verify", "command": ["verify", "--depth", "{{depth}}"], "runner_deadline_seconds": 1, "cite": "x.go:2",
      "read": {"kind": "lines", "into": "verify", "lines": 5, "fields": {"verify_depth": "{{depth}}"}}},
     {"name": "files", "when": {"field": "volume.id", "not_equals": ""}, "when_all": [{"field": "files", "equals": "listed"}],
      "command": ["list", "{{volume.name}}"], "runner_deadline_seconds": 1, "cite": "x.go:3",
      "read": {"kind": "json_strings", "into": "files", "error_into": "files_error", "error": "listing: {{stderr_first_line}}"}}
   ]}
 ],
 "exceptions": []}`

func v0Setup(t *testing.T, n Runner, sub *subject, deadline func(time.Duration) time.Duration) (*Executor, *tr.ActionContext, *tr.History) {
	t.Helper()
	f, err := Parse([]byte(v0Desc))
	if err != nil {
		t.Fatal(err)
	}
	h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "h.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	x := &Executor{File: f, Lookup: lookup, Deadline: deadline,
		Node:    func(*tr.ActionContext, string) (Runner, error) { return &SimHost{Inner: n}, nil },
		Subject: func(_ *tr.ActionContext, name string) (Subject, error) { sub.f["name"] = name; return sub, nil }}
	return x, &tr.ActionContext{History: h, Vars: map[string]string{"bin": "/b"}, Log: func(string, ...interface{}) {}}, h
}

// v0Records closes h and reads its records back.
func v0Records(t *testing.T, h *tr.History) []tr.HistoryRecord {
	t.Helper()
	h.Close()
	b, err := os.ReadFile(h.Path())
	if err != nil {
		t.Fatal(err)
	}
	var out []tr.HistoryRecord
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r tr.HistoryRecord
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("%q: %v", l, err)
		}
		out = append(out, r)
	}
	return out
}

// A variant's runner deadline is its declared seconds plus the step's int
// param (its default when the step gives none), so a command whose own
// --timeout is that param is never ended by the runner first.
func TestVariantPlusParamGrowsTheDeadline(t *testing.T) {
	for _, c := range []struct {
		t    string
		want time.Duration
	}{{"", 90 * time.Second}, {"600", 630 * time.Second}, {"x", 90 * time.Second}} {
		var got time.Duration
		n := &node{answers: []answer{{out: `{}`}}}
		x, actx, _ := v0Setup(t, n, &subject{f: map[string]string{}}, func(d time.Duration) time.Duration { got = d; return d })
		p := map[string]string{"volume": "v1"}
		if c.t != "" {
			p["t"] = c.t
		}
		if _, err := x.Handler("p_cut")(context.Background(), actx, tr.Action{Params: p}); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("t=%q: the deadline was %s, want %s", c.t, got, c.want)
		}
		if want := "--timeout " + map[string]string{"": "60", "600": "600", "x": "60"}[c.t] + "s"; !strings.HasSuffix(n.calls[0], want) {
			t.Errorf("t=%q: command %q, want it to end %q", c.t, n.calls[0], want)
		}
	}
	f, _ := Parse([]byte(v0Desc))
	if d := f.Actions[0].Variants[0].Deadline(map[string]string{"t": "300"}); d != 330*time.Second {
		t.Errorf("Deadline: %s", d)
	}
}

// An ok error_body answer records the typed fields the description names,
// as the product sent them; a field the body lacks is left out (never 0),
// a body that is not JSON says so, and none of it changes the outcome.
func TestErrorBodyRecordsTheOKAnswer(t *testing.T) {
	run := func(a answer) (string, map[string]any) {
		n := &node{answers: []answer{a}}
		x, actx, h := v0Setup(t, n, &subject{f: map[string]string{}}, nil)
		out, err := x.Handler("p_cut")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1"}})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range v0Records(t, h) {
			if r.Kind == tr.HistoryComplete {
				return out["value"], r.Result
			}
		}
		t.Fatal("no complete record")
		return "", nil
	}
	out, res := run(answer{out: `{"headGen":5,"noop":false,"stats":{"candidateChunks":3,"uploadedChunks":0,"barrierPauseNs":1200}}`})
	stats, _ := res["stats"].(map[string]any)
	if out != tr.OutcomeOK || res["gen"] != float64(5) || res["noop"] != false || res["cands"] != float64(3) ||
		stats["candidateChunks"] != float64(3) || stats["uploadedChunks"] != float64(0) || stats["barrierPauseNs"] != float64(1200) {
		t.Fatalf("full answer: %s %v", out, res)
	}
	// Red: a body without stats records no stats and no candidates, never 0.
	out, res = run(answer{out: `{"headGen":5}`})
	if _, has := res["stats"]; has || out != tr.OutcomeOK {
		t.Fatalf("stats invented: %s %v", out, res)
	}
	if _, has := res["cands"]; has {
		t.Fatalf("candidates invented: %v", res)
	}
	if _, has := res["noop"]; has {
		t.Fatalf("noop invented: %v", res)
	}
	// A body that is not a JSON object: still ok (exit 0 decided), and why.
	out, res = run(answer{out: "cut done"})
	if out != tr.OutcomeOK || !strings.HasPrefix(res["ok_body_unread"].(string), "the ok answer is not a JSON object") || len(res) != 1 {
		t.Fatalf("unreadable body: %s %v", out, res)
	}
	// A refusal records its detail and the body's typed code (what a checker
	// reads, never the detail's text): no ok fields from an error body.
	out, res = run(answer{out: `{"code":"nope","message":"m","stats":{"candidateChunks":1}}`, code: 1})
	if out != tr.OutcomeRefused || len(res) != 2 || res["detail"] != "nope: m" || res["code"] != "nope" {
		t.Fatalf("refusal: %s %v", out, res)
	}
	// An unknown answer's code is recorded too (in_progress has no row).
	if out, res = run(answer{out: `{"code":"in_progress","message":"upgrade_compare compared 3 of 16 chunks","retryable":true}`, code: 1}); out != tr.OutcomeUnknown || res["code"] != "in_progress" {
		t.Fatalf("unknown code: %s %v", out, res)
	}
	// No body, no code.
	if out, res = run(answer{out: "boom", code: 1}); out != tr.OutcomeUnknown || res["code"] != nil {
		t.Fatalf("no body: %s %v", out, res)
	}
}

// An observation step runs only when its when and every when_all hold; a
// lines read records its fields beside the text.
func TestObservationWhenAllAndLinesFields(t *testing.T) {
	look := func(params map[string]string, id string) ([]string, map[string]any) {
		n := &node{answers: []answer{{out: "{\"Roots\":1}\n"}, {out: `["HEAD"]`}}}
		x, actx, h := v0Setup(t, n, &subject{f: map[string]string{"id": id}}, nil)
		params["volume"] = "v1"
		if _, err := x.Handler("p_look")(context.Background(), actx, tr.Action{Params: params}); err != nil {
			t.Fatal(err)
		}
		for _, r := range v0Records(t, h) {
			if r.Kind == tr.HistoryObserve {
				return n.calls, r.Result
			}
		}
		t.Fatal("no observe record")
		return nil, nil
	}
	calls, res := look(map[string]string{}, "abc")
	v, _ := res["verify"].(map[string]any)
	if len(calls) != 2 || calls[0] != "verify --depth data" || res["verify_depth"] != "data" || v["exit"] != float64(0) || res["files"] == nil {
		t.Fatalf("default: %q %v", calls, res)
	}
	calls, res = look(map[string]string{"files": "skipped", "depth": "meta"}, "abc")
	if len(calls) != 1 || calls[0] != "verify --depth meta" || res["verify_depth"] != "meta" {
		t.Fatalf("skipped: %q %v", calls, res)
	}
	if _, has := res["files"]; has {
		t.Fatalf("a skipped listing recorded files: %v", res)
	}
	// The when alone still skips it (no layout id).
	if calls, _ = look(map[string]string{}, ""); len(calls) != 1 {
		t.Fatalf("when not held: %q", calls)
	}
}

// Red controls of the new declarations: each seeded defect is refused.
func TestParseV0RedControls(t *testing.T) {
	if _, err := Parse([]byte(v0Desc)); err != nil {
		t.Fatalf("green twin: %v", err)
	}
	for name, bad := range map[string][2]string{
		"plus_param on no param":       {`"plus_param": {"name": "t", "default": 60}`, `"plus_param": {"name": "u", "default": 60}`},
		"plus_param on a string param": {`{"name": "t", "kind": "int", "default": "60"}`, `{"name": "t", "default": "60"}`},
		"plus_param below zero":        {`"plus_param": {"name": "t", "default": 60}`, `"plus_param": {"name": "t", "default": -1}`},
		"result_ok into detail":        {`"result_ok": {"stats": "stats",`, `"result_ok": {"detail": "stats",`},
		"result_ok with no path":       {`"noop": "noop"`, `"noop": ""`},
		"result_ok with a bad path":    {`"gen": "headGen"`, `"gen": "head..Gen"`},
		"result on an error body":      {`"path": "cut", "result_ok"`, `"path": "cut", "result": {"x": "y"}, "result_ok"`},
		"when_all on no name":          {`"when_all": [{"field": "files"`, `"when_all": [{"field": "filez"`},
		"a lines field not a template": {`"fields": {"verify_depth": "{{depth}}"}`, `"fields": {"verify_depth": {"value": "x"}}`},
		"a lines field over its into":  {`"fields": {"verify_depth": "{{depth}}"}`, `"fields": {"verify": "{{depth}}"}`},
		"a lines field on no name":     {`"fields": {"verify_depth": "{{depth}}"}`, `"fields": {"verify_depth": "{{width}}"}`},
	} {
		if !strings.Contains(v0Desc, bad[0]) {
			t.Fatalf("%s: seed %q not in the green twin", name, bad[0])
		}
		if _, err := Parse([]byte(strings.Replace(v0Desc, bad[0], bad[1], 1))); err == nil {
			t.Errorf("%s: not refused", name)
		}
	}
}

// An observation step's plus_param grows its runner deadline by an int
// param in units (minutes here), so its command's own --timeout stays below
// the deadline; an int param's min and max refuse an out-of-range or
// non-int value before any command runs.
const verifyDesc = head + `
 "actions": [
  {"action": "p_verify", "verb": "verify", "kind": "observe", "runs_on": "step_node",
   "params": [{"name": "volume", "kind": "subject", "vars": true}, {"name": "m", "kind": "int", "default": "30", "min": 1, "max": 600}],
   "record": {"volume": "{{volume.name}}"},
   "steps": [{"name": "verify", "command": ["verify", "--timeout", "{{m}}m"], "runner_deadline_seconds": 100,
     "plus_param": {"name": "m", "default": 30, "unit_seconds": 60}, "cite": "x.go:1",
     "read": {"kind": "lines", "into": "verify", "lines": 5}}]}
 ],
 "exceptions": []}`

func TestStepPlusParamAndIntBounds(t *testing.T) {
	f, err := Parse([]byte(verifyDesc))
	if err != nil {
		t.Fatal(err)
	}
	run := func(m string) (time.Duration, []string, error) {
		var got time.Duration
		n := &node{answers: []answer{{out: "{}"}}}
		h, err := tr.OpenHistory(filepath.Join(t.TempDir(), "h.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		defer h.Close()
		sub := &subject{f: map[string]string{}}
		x := &Executor{File: f, Lookup: lookup, Deadline: func(d time.Duration) time.Duration { got = d; return d },
			Node:    func(*tr.ActionContext, string) (Runner, error) { return &SimHost{Inner: n}, nil },
			Subject: func(_ *tr.ActionContext, name string) (Subject, error) { sub.f["name"] = name; return sub, nil }}
		p := map[string]string{"volume": "v1"}
		if m != "" {
			p["m"] = m
		}
		_, rerr := x.Handler("p_verify")(context.Background(), &tr.ActionContext{History: h, Vars: map[string]string{"bin": "/b"}, Log: func(string, ...interface{}) {}}, tr.Action{Params: p})
		return got, n.calls, rerr
	}
	for m, want := range map[string]struct {
		d   time.Duration
		cmd string
	}{"": {1900 * time.Second, "verify --timeout 30m"}, "60": {3700 * time.Second, "verify --timeout 60m"}, "600": {36100 * time.Second, "verify --timeout 600m"}, "1": {160 * time.Second, "verify --timeout 1m"}} {
		d, calls, err := run(m)
		if err != nil || len(calls) != 1 || calls[0] != want.cmd || d != want.d {
			t.Errorf("m=%q: %v %q deadline %s, want %q %s", m, err, calls, d, want.cmd, want.d)
		}
	}
	if d := f.Actions[0].Steps[0].Deadline(map[string]string{"m": "90"}); d != 5500*time.Second {
		t.Errorf("Deadline: %s", d)
	}
	// The declared default and the computed default deadline agree: base
	// 100 s plus the param's default of 30 minutes.
	if d := f.Actions[0].Steps[0].Deadline(map[string]string{}); d != (100+30*60)*time.Second {
		t.Errorf("default deadline %s", d)
	}
	// Red, at run time: a value whose deadline overflows (a description the
	// parser never accepted, built here) is refused with no command run.
	big, max0, unit0 := 1000000000000, f.Actions[0].Params[1].Max, f.Actions[0].Steps[0].PlusParam.UnitSeconds
	f.Actions[0].Params[1].Max = &big
	f.Actions[0].Steps[0].PlusParam.UnitSeconds = 1000000000
	if _, err := f.Actions[0].Steps[0].DeadlineChecked(map[string]string{"m": "10"}); err == nil {
		t.Error("10 x 1e9 s did not overflow")
	}
	if _, calls, err := run("10"); err == nil || !strings.Contains(err.Error(), "overflows") || len(calls) != 0 {
		t.Errorf("an overflowing deadline: %v, %d commands", err, len(calls))
	}
	f.Actions[0].Params[1].Max, f.Actions[0].Steps[0].PlusParam.UnitSeconds = max0, unit0
	// Red: out of range, or not an int, is the runner's error before any command.
	for _, m := range []string{"0", "601", "-5", "x", "30.5"} {
		if _, calls, err := run(m); err == nil || len(calls) != 0 {
			t.Errorf("m=%q: %v, %d commands", m, err, len(calls))
		}
	}
	// Red controls of the declarations.
	for name, bad := range map[string][2]string{
		"plus_param on no param":       {`"plus_param": {"name": "m"`, `"plus_param": {"name": "n"`},
		"plus_param without its unit":  {`, "unit_seconds": 60}`, `}`},
		"a default outside its bounds": {`"default": "30", "min": 1`, `"default": "0", "min": 1`},
		"min above max":                {`"min": 1, "max": 600`, `"min": 601, "max": 600`},
		"bounds on a string param":     {`{"name": "volume", "kind": "subject", "vars": true}`, `{"name": "volume", "kind": "subject", "vars": true, "min": 1}`},
		// Checked arithmetic: every value the bounds allow must fit a
		// time.Duration (10 units of 1e9 s overflow), the param is bounded,
		// and the declared default is the param's own.
		"max x unit overflows (10 x 1e9 s)":    {`"default": 30, "unit_seconds": 60}`, `"default": 30, "unit_seconds": 1000000000}`},
		"an unbounded plus_param":              {`"min": 1, "max": 600`, `"min": 1`},
		"a plus_param default not the param's": {`"plus_param": {"name": "m", "default": 30`, `"plus_param": {"name": "m", "default": 31`},
	} {
		if !strings.Contains(verifyDesc, bad[0]) {
			t.Fatalf("%s: seed not in the green twin", name)
		}
		if _, err := Parse([]byte(strings.Replace(verifyDesc, bad[0], bad[1], 1))); err == nil {
			t.Errorf("%s: not refused", name)
		}
	}
}
