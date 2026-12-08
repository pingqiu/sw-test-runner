package v3block

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	tr "github.com/pingqiu/sw-test-runner"
)

// p1MergeCommit is the overload judge's P1_MERGE_COMMIT, read from its
// source: the scenario must hand the judge the same commit.
func p1MergeCommit(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "checkers", "overload_judge.py"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^P1_MERGE_COMMIT = '([0-9a-f]{40})'$`).FindStringSubmatch(string(raw))
	if m == nil {
		t.Fatal("checkers/overload_judge.py names no P1_MERGE_COMMIT commit")
	}
	return m[1]
}

// L-7's build's contents, written on the box: after the product build, one
// exec saves product_contains, the judges' commits (env p1_merge_commit, the
// judge's P1_MERGE_COMMIT) that are ancestors of the built checkout's HEAD;
// the judge phase's run header records it before the history closes, and
// the capacity judge reads P1 in from it.
func TestL7RecordsTheBuildsContents(t *testing.T) {
	s, err := tr.ParseFile(l7Scenario)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.Env["p1_merge_commit"], p1MergeCommit(t); got != want {
		t.Fatalf("env p1_merge_commit %q, want the judge's %q", got, want)
	}
	var built, saved, header, end int = -1, -1, -1, -1
	var contains tr.Action
	i := 0
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			switch {
			case p.Name == "build" && strings.Contains(a.Params["cmd"], `go build -o "$WORK/bin/$b"`):
				built = i
			case p.Name == "build" && a.Params["save_as"] == "product_contains":
				saved, contains = i, a
			case p.Name == "judge" && a.Action == "v3_run_header":
				header = i
				if a.Params["product_contains"] != "{{ product_contains }}" {
					t.Errorf("run header product_contains %q, want {{ product_contains }}", a.Params["product_contains"])
				}
			case p.Name == "judge" && a.Action == "v3_history_end":
				end = i
			}
			i++
		}
	}
	if built < 0 || saved < built || header < 0 || end < header {
		t.Fatalf("build %d, product_contains %d, run header %d, history end %d: want the product built, then product_contains saved, and the header before the history ends", built, saved, header, end)
	}
	if contains.Params["env.SRC"] != "{{ product_src }}" || contains.Params["env.COMMITS"] != "{{ p1_merge_commit }}" || strings.TrimSpace(contains.Params["cmd"]) != productContainsCmd {
		t.Fatalf("the product_contains step: %+v", contains.Params)
	}
}

// productContainsCmd lists the commits of $COMMITS that are ancestors of
// the checkout's HEAD (git merge-base --is-ancestor: 0 in, 1 not in); any
// other answer (a commit unknown to the checkout) refuses the run: the
// build's contents cannot be told.
const productContainsCmd = `set -u
out=""
for c in $COMMITS; do
  git -C "$SRC" merge-base --is-ancestor "$c" HEAD; rc=$?
  case $rc in
    0) out="$out $c" ;;
    1) ;;
    *) echo "commit $c: git merge-base exit $rc: the build's contents cannot be told" >&2; exit 2 ;;
  esac
done
echo $out`

// The run header's product_contains: the commit ids given, space separated,
// recorded as a list whenever the param is given (empty: none in); a word
// that is not a commit id refuses the step with nothing recorded.
func TestRunHeaderRecordsTheBuildsContents(t *testing.T) {
	run := func(params map[string]string) ([]tr.HistoryRecord, error) {
		p := filepath.Join(t.TempDir(), "h.jsonl")
		h, err := tr.OpenHistory(p)
		if err != nil {
			t.Fatal(err)
		}
		actx := &tr.ActionContext{History: h, Vars: map[string]string{}, Log: func(string, ...interface{}) {}}
		params["product_loop_interval"] = ""
		_, rerr := v3RunHeader(context.Background(), actx, tr.Action{Params: params})
		h.Close()
		var obs []tr.HistoryRecord
		for _, r := range records(t, p) {
			if r.Kind == tr.HistoryObserve {
				obs = append(obs, r)
			}
		}
		return obs, rerr
	}
	recs, err := run(map[string]string{"product_contains": "3fe7854066236441f5c720d9922743585a5a172d abcdef1"})
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	got, _ := recs[0].Result["product_contains"].([]any)
	if len(got) != 2 || got[0] != "3fe7854066236441f5c720d9922743585a5a172d" || got[1] != "abcdef1" {
		t.Fatalf("product_contains %#v", recs[0].Result["product_contains"])
	}
	recs, err = run(map[string]string{"product_contains": ""})
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	if got, ok := recs[0].Result["product_contains"].([]any); !ok || len(got) != 0 {
		t.Fatalf("an empty product_contains: %#v, want an empty list (none in)", recs[0].Result["product_contains"])
	}
	for _, bad := range []string{"{{ product_contains }}", "3fe78540 main", "XYZ1234"} {
		if recs, err := run(map[string]string{"product_contains": bad}); err == nil || len(recs) != 0 {
			t.Errorf("product_contains %q accepted: %+v", bad, recs)
		}
	}
}
