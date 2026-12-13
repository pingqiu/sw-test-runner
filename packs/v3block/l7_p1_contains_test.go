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
// exec (env COMMITS the judge's P1_MERGE_COMMIT) writes $WORK/product-contains,
// the commits that are ancestors of the build's own commit ($WORK/product.sha,
// each product binary's clean vcs stamp equal to it), never the checkout's
// live HEAD; the judge phase's run header reads that file (product_contains_file)
// before the history closes. No step takes product_contains as a param, so
// no -env can declare it.
func TestL7RecordsTheBuildsContents(t *testing.T) {
	s, err := tr.ParseFile(l7Scenario)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.Env["p1_merge_commit"], p1MergeCommit(t); got != want {
		t.Fatalf("env p1_merge_commit %q, want the judge's %q", got, want)
	}
	if _, ok := s.Env["product_contains"]; ok {
		t.Errorf("env product_contains is declared: a -env could assert the build's contents")
	}
	var built, probed, header, end int = -1, -1, -1, -1
	var probe tr.Action
	headers, i := 0, 0
	for _, p := range s.Phases {
		for _, a := range p.Actions {
			if _, ok := a.Params["product_contains"]; ok {
				t.Errorf("phase %s action %d (%s) takes product_contains as a param", p.Name, i, a.Action)
			}
			switch {
			case p.Name == "build" && strings.Contains(a.Params["cmd"], productBuildLine):
				built = i
				if a.Params["env.PRODUCT_BUILD"] != "{{ runner_src }}/scenarios/v3block/build-product-clean.sh" {
					t.Errorf("the product build's env.PRODUCT_BUILD %q, want the pinned build script", a.Params["env.PRODUCT_BUILD"])
				}
				if strings.Contains(a.Params["cmd"], "./cmd/$b") {
					t.Errorf("the product binaries are also built outside the pinned script: %s", a.Params["cmd"])
				}
			case p.Name == "build" && a.Params["env.COMMITS"] != "":
				probed, probe = i, a
			case p.Name == "judge" && a.Action == "v3_run_header":
				header, headers = i, headers+1
				if a.Params["product_contains_file"] != "{{ work }}/product-contains" || a.Params["product_go_env_file"] != "{{ work }}/product.go-env" {
					t.Errorf("run header product_contains_file %q product_go_env_file %q, want the probe's and the build's files", a.Params["product_contains_file"], a.Params["product_go_env_file"])
				}
			case p.Name == "judge" && a.Action == "v3_history_end":
				end = i
			}
			i++
		}
	}
	if built < 0 || probed < built || header < 0 || end < header || headers != 1 {
		t.Fatalf("build %d, probe %d, run header %d (%d of them), history end %d: want the product built, then probed, and one header before the history ends", built, probed, header, headers, end)
	}
	if probe.Params["env.SRC"] != "{{ product_src }}" || probe.Params["env.WORK"] != "{{ work }}" || probe.Params["env.COMMITS"] != "{{ p1_merge_commit }}" || strings.TrimSpace(probe.Params["cmd"]) != productContainsCmd {
		t.Fatalf("the product_contains probe: %+v", probe.Params)
	}
}

// productBuildLine builds the product binaries the run serves through the
// pinned script (GOFLAGS= GOENV=off GOWORK=off: no inherited overlay,
// modfile, go env file or workspace) and keeps the configuration it prints.
const productBuildLine = `bash "$PRODUCT_BUILD" "$SRC" "$WORK/bin" > "$WORK/product.go-env"`

// pinnedGoEnv is the Go configuration of a build of record, runner #326's
// string exactly.
const pinnedGoEnv = "GOFLAGS= GOENV=off GOWORK=off"

// productContainsCmd writes $WORK/product-contains, the commits of $COMMITS
// that are ancestors of the build's commit: $WORK/product.sha (a full commit
// id), which each product binary's vcs stamp must equal with vcs.modified
// false (a dirty tree's build contains no named commit), built under the
// pinned Go configuration ($WORK/product.go-env: an inherited -overlay
// leaves a clean stamp on code the tree does not hold). The checkout must
// hold full history (a shallow one can answer "not an ancestor" for a
// truncated path). git merge-base --is-ancestor: 0 in, 1 not in. Anything
// else refuses the run with exit 2 and no file: the build's contents cannot
// be told, which the header records as not probed, never as none in.
const productContainsCmd = `set -u
refuse() { echo "the build's contents cannot be told: $*" >&2; exit 2; }
out="$WORK/product-contains"
rm -f "$out" "$out.tmp"
built=$(cat "$WORK/product.sha") || refuse "no product.sha"
printf '%s\n' "$built" | grep -Eqx '[0-9a-f]{40}' || refuse "product.sha '$built' is not a commit id"
goenv=$(cat "$WORK/product.go-env") || refuse "no product.go-env: the build's Go configuration is unknown"
[ "$goenv" = "GOFLAGS= GOENV=off GOWORK=off" ] || refuse "the build's Go configuration '$goenv' is not the pinned one"
for b in blockmaster blockvolume sw-block; do
  m=$(go version -m "$WORK/bin/$b" 2>&1) || refuse "go version -m $b: $m"
  rev=$(printf '%s\n' "$m" | awk '$1 == "build" && $2 ~ /^vcs[.]revision=/ { sub(/^vcs[.]revision=/, "", $2); print $2 }')
  mod=$(printf '%s\n' "$m" | awk '$1 == "build" && $2 ~ /^vcs[.]modified=/ { sub(/^vcs[.]modified=/, "", $2); print $2 }')
  [ "$rev" = "$built" ] || refuse "$b vcs.revision '$rev' is not the build's $built"
  [ "$mod" = false ] || refuse "$b vcs.modified '$mod': not a clean build of $built"
done
shallow=$(git -C "$SRC" rev-parse --is-shallow-repository 2>&1) || refuse "git rev-parse: $shallow"
[ "$shallow" = false ] || refuse "a shallow history ($shallow): ancestry cannot be read"
ids=""
for c in $COMMITS; do
  git -C "$SRC" merge-base --is-ancestor "$c" "$built"; rc=$?
  case $rc in
    0) ids="$ids $c" ;;
    1) ;;
    *) refuse "commit $c: git merge-base exit $rc" ;;
  esac
done
printf '%s\n' "${ids# }" > "$out.tmp" && mv "$out.tmp" "$out" || refuse "cannot write $out"
cat "$out"`

// The run header's product_contains, read from product_contains_file (the
// probe's output): its commit ids, space separated, recorded as a list (an
// empty file: an empty list, verified none in); no file: the field absent
// (not probed); a word that is not a commit id, or a file that cannot be
// read, refuses the step with nothing recorded.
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
	file := func(body string) string {
		f := filepath.Join(t.TempDir(), "product-contains")
		if err := os.WriteFile(f, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return f
	}
	recs, err := run(map[string]string{"product_contains_file": file("3fe7854066236441f5c720d9922743585a5a172d abcdef1\n")})
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	got, _ := recs[0].Result["product_contains"].([]any)
	if len(got) != 2 || got[0] != "3fe7854066236441f5c720d9922743585a5a172d" || got[1] != "abcdef1" {
		t.Fatalf("product_contains %#v", recs[0].Result["product_contains"])
	}
	recs, err = run(map[string]string{"product_contains_file": file("\n")})
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	if got, ok := recs[0].Result["product_contains"].([]any); !ok || len(got) != 0 {
		t.Fatalf("an empty file: %#v, want an empty list (verified none in)", recs[0].Result["product_contains"])
	}
	recs, err = run(map[string]string{"product_contains_file": filepath.Join(t.TempDir(), "absent")})
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	if v, ok := recs[0].Result["product_contains"]; ok {
		t.Fatalf("no file (not probed) recorded product_contains %#v, want the field absent", v)
	}
	for _, bad := range []string{file("{{ product_contains }}"), file("3fe78540 main"), file("XYZ1234"), t.TempDir()} {
		if recs, err := run(map[string]string{"product_contains_file": bad}); err == nil || len(recs) != 0 {
			t.Errorf("product_contains_file %q accepted: %+v", bad, recs)
		}
	}
	if recs, err := run(map[string]string{"product_contains": "3fe7854066236441f5c720d9922743585a5a172d"}); err == nil || len(recs) != 0 {
		t.Errorf("product_contains as a param accepted: %+v", recs)
	}

	// The build's Go configuration: the pinned string recorded as
	// product_go_env; no file, the field absent; any other content refused.
	recs, err = run(map[string]string{"product_go_env_file": file(pinnedGoEnv + "\n")})
	if err != nil || len(recs) != 1 || recs[0].Result["product_go_env"] != pinnedGoEnv {
		t.Fatalf("pinned go env: %+v %v", recs, err)
	}
	recs, err = run(map[string]string{"product_go_env_file": filepath.Join(t.TempDir(), "absent")})
	if err != nil || len(recs) != 1 {
		t.Fatalf("%+v %v", recs, err)
	}
	if v, ok := recs[0].Result["product_go_env"]; ok {
		t.Fatalf("no go env file recorded %#v, want the field absent", v)
	}
	for _, bad := range []string{file("GOFLAGS=-overlay=/tmp/o.json GOENV=off GOWORK=off\n"), file(""), file(pinnedGoEnv + "\nGOFLAGS=x\n"), t.TempDir()} {
		if recs, err := run(map[string]string{"product_go_env_file": bad}); err == nil || len(recs) != 0 {
			t.Errorf("product_go_env_file %q accepted: %+v", bad, recs)
		}
	}
	if recs, err := run(map[string]string{"product_go_env": pinnedGoEnv}); err == nil || len(recs) != 0 {
		t.Errorf("product_go_env as a param accepted: %+v", recs)
	}
}
