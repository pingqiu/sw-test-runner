package declared

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// marksDesc is one error_body action whose decoding records the word after a
// marker on each stderr line: the line a product CLI prints about itself
// (its guard, say) is a typed field of the operation's record, decoded where
// the answer is decoded, never grepped from a log by a checker.
const marksDesc = head + `
 "actions": [
  {"action": "p_del", "verb": "del", "op": "Store.Del", "runs_on": "step_node",
   "params": [{"name": "volume", "kind": "subject", "vars": true}],
   "record": {"volume": "{{volume.name}}", "args": {}},
   "variants": [{"command": ["{{config.bin}}/del", "{{volume.name}}"], "runner_deadline_seconds": 5, "cite": "x.go:1",
     "decode": {"kind": "error_body", "path": "del", "stderr_marks": {"guards": "metadata change guard: "}}}]}
 ],
 "exceptions": []}`

func marksRecord(t *testing.T, errOut string, code int, stdout string) (string, map[string]any) {
	t.Helper()
	f, err := Parse([]byte(marksDesc))
	if err != nil {
		t.Fatal(err)
	}
	n := &node{answers: []answer{{out: stdout, errOut: errOut, code: code}}}
	x, actx := setup(t, n, &subject{f: map[string]string{}})
	x.File = f
	out, err := x.Handler("p_del")(context.Background(), actx, tr.Action{Params: map[string]string{"volume": "v1"}})
	if err != nil {
		t.Fatal(err)
	}
	actx.History.Close()
	b, _ := os.ReadFile(actx.History.Path())
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r map[string]any
		if json.Unmarshal([]byte(l), &r) == nil && r["kind"] == "complete" {
			res, _ := r["result"].(map[string]any)
			return out["value"], res
		}
	}
	t.Fatalf("no complete record in %s", b)
	return "", nil
}

func TestStderrMarksAreTypedFieldsOfTheAnswer(t *testing.T) {
	// Every line carrying the marker, in order, the word after it; the
	// timestamp the product's log prefix adds before it is not read.
	out, res := marksRecord(t, "2026/12/06 10:00:00 chunkstore: metadata change guard: filer_chunk_condition\nother line\n"+
		"2026/12/06 10:00:01 chunkstore: WARNING probe: no answer; metadata change guard: page_reread_only\n", 0, "{}")
	if out != tr.OutcomeOK {
		t.Fatalf("outcome %s", out)
	}
	got, _ := json.Marshal(res["guards"])
	if string(got) != `["filer_chunk_condition","page_reread_only"]` {
		t.Fatalf("guards %s, want both words in order (result %v)", got, res)
	}
	// A failed answer keeps its marks beside its code: the outcome is the
	// error body's, the marks are what the command said about itself.
	out, res = marksRecord(t, "x metadata change guard: filer_chunk_condition\n", 1, `{"code":"no_progress","message":"m"}`)
	if out != tr.OutcomeUnknown || res["code"] != "no_progress" {
		t.Fatalf("failed answer: %s %v", out, res)
	}
	if got, _ := json.Marshal(res["guards"]); string(got) != `["filer_chunk_condition"]` {
		t.Fatalf("failed answer: guards %s", got)
	}
	// Red control: a command that printed no such line records an empty
	// list, present: it ran and said nothing, which is not a value.
	_, res = marksRecord(t, "nothing here\n", 0, "{}")
	g, present := res["guards"]
	if b, _ := json.Marshal(g); !present || string(b) != `[]` {
		t.Fatalf("no marker line: guards %s (present %v), want an empty list", b, present)
	}
}

func TestStderrMarksRedControls(t *testing.T) {
	for name, c := range map[string][2]string{
		"an empty marker":          {`"metadata change guard: "`, `" "`},
		"a reserved field":         {`"guards": "metadata`, `"code": "metadata`},
		"marks on a self report":   {`"kind": "error_body", "path": "del", "stderr_marks"`, `"kind": "self_reported", "fields": {"outcome": "string"}, "outcome_field": "outcome", "exits": {"ok": 0}, "stderr_marks"`},
		"a field of the ok answer": {`"stderr_marks"`, `"result_ok": {"guards": "a.b"}, "stderr_marks"`},
	} {
		seeded := strings.Replace(marksDesc, c[0], c[1], 1)
		if seeded == marksDesc {
			t.Fatalf("%s: the seed did not apply", name)
		}
		if _, err := Parse([]byte(seeded)); err == nil {
			t.Errorf("red control %s: loaded", name)
		}
	}
	if _, err := Parse([]byte(marksDesc)); err != nil {
		t.Fatalf("the description itself: %v", err)
	}
}
