//go:build linux

package v3block

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tr "github.com/pingqiu/sw-test-runner"
	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

func TestSoakBuildRecordsTheExecutableLaunchedByThePinnedBuilder(t *testing.T) {
	for _, name := range []string{"bash", "git", "python3"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("requires %s", name)
		}
	}
	fixture := testkit.NewFixture(t)
	repo := filepath.Join(fixture.Dir(), "product checkout")
	write := func(file, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const main = `package main
import ("fmt"; "os"; "time")
func main() {
	if os.Args[1] == "-version" { fmt.Println("fixture version"); return }
	if err := os.WriteFile(os.Args[1], []byte("tree"), 0600); err != nil { panic(err) }
	time.Sleep(time.Minute)
}
`
	write(filepath.Join(repo, "go.mod"), "module example.com/holder\ngo 1.23\n")
	holderSource := filepath.Join(repo, "cmd", "blockvolume", "main.go")
	for _, name := range []string{"blockmaster", "blockvolume", "sw-block"} {
		write(filepath.Join(repo, "cmd", name, "main.go"), main)
	}
	gitIn(t, fixture, repo, "init", "-q")
	gitIn(t, fixture, repo, "add", "-A")
	gitIn(t, fixture, repo, "-c", "user.name=test", "-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false", "commit", "-qm", "holder")
	commit := gitIn(t, fixture, repo, "rev-parse", "HEAD")
	goBin := filepath.Join(runtime.GOROOT(), "bin")
	goEnv := []string{"PATH=" + goBin + ":" + os.Getenv("PATH"), "GOTOOLCHAIN=local", "GOENV=off", "GOFLAGS=", "GOWORK=off"}
	overlaySource := filepath.Join(fixture.Dir(), "overlay.go")
	write(overlaySource, strings.Replace(main, `[]byte("tree")`, `[]byte("overlay")`, 1))
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{holderSource: overlaySource}})
	if err != nil {
		t.Fatal(err)
	}
	overlayFile := filepath.Join(fixture.Dir(), "overlay.json")
	write(overlayFile, string(overlay))
	hostile := append(append([]string(nil), goEnv...), "GOFLAGS=-overlay="+overlayFile)

	scenario, err := tr.ParseFile(soak24hScenario)
	if err != nil {
		t.Fatal(err)
	}
	var build, header tr.Action
	for _, phase := range scenario.Phases {
		for _, action := range phase.Actions {
			if strings.Contains(action.Params["cmd"], "bash \"$BINS\"") {
				build = action
			}
			if action.Action == "v3_run_header" {
				header = action
			}
		}
	}
	if build.Params["cmd"] == "" || header.Params["product_build_dir"] == "" {
		t.Fatal("soak scenario did not wire its pinned builder and build header")
	}
	fakeRunner := filepath.Join(fixture.Dir(), "runner")
	scriptDir := filepath.Join(fakeRunner, "scenarios", "v3block")
	script := func(name string) string {
		t.Helper()
		p, err := filepath.Abs(filepath.Join(filepath.Dir(soak24hScenario), name))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	argv := filepath.Join(fixture.Dir(), "builder.argv")
	write(filepath.Join(scriptDir, "build-product-clean.sh"), `set -eu; printf '%s\n' "$@" > "$ARGV"; exec bash "$REAL_BUILD" "$@"`)
	if err := os.Symlink(script("build-bins.sh"), filepath.Join(scriptDir, "build-bins.sh")); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(fakeRunner, "packs", "v3block", "v3ctl", "main.go"), "//go:build ignored\n\npackage main\nfunc main() {}\n")
	work := filepath.Join(fixture.Dir(), "run work")
	template := strings.NewReplacer("{{ runner_src }}", fakeRunner, "{{ product_src }}", repo, "{{ work }}", work, "{{ prebuilt_bin }}", "")
	buildEnv := append(append([]string(nil), hostile...), "REAL_BUILD="+script("build-product-clean.sh"), "ARGV="+argv)
	for name, value := range build.Params {
		if key, ok := strings.CutPrefix(name, "env."); ok {
			buildEnv = append(buildEnv, key+"="+template.Replace(value))
		}
	}
	runChild(t, fixture, "bash", []string{"-c", build.Params["cmd"]}, buildEnv)
	gotArgv, err := os.ReadFile(argv)
	if err != nil || string(gotArgv) != repo+"\n"+filepath.Join(work, "bin")+"\n" {
		t.Fatalf("launched clean builder argv %q: %v", gotArgv, err)
	}
	actx, history := genRunCtx(t)
	if _, err := v3RunHeader(t.Context(), actx, tr.Action{Params: map[string]string{
		"product_loop_interval": "", "product_build_dir": template.Replace(header.Params["product_build_dir"]),
	}}); err != nil {
		t.Fatal(err)
	}
	if err := actx.History.Close(); err != nil {
		t.Fatal(err)
	}
	var recorded recordedProductBuild
	for _, record := range records(t, history) {
		if record.Verb == "run_header" {
			raw, err := json.Marshal(record.Result[productBuildHeader])
			if err != nil || json.Unmarshal(raw, &recorded) != nil {
				t.Fatalf("bad header %s: %v", raw, err)
			}
		}
	}
	if recorded.Commit != commit || recorded.GoEnv != pinnedProductGoEnv || len(recorded.SHA256) != 4 {
		t.Fatalf("build header: %+v", recorded)
	}
	pinned := filepath.Join(work, "bin", "blockvolume")
	overlaid := filepath.Join(fixture.Dir(), "overlaid")
	runChild(t, fixture, filepath.Join(goBin, "go"), []string{"build", "-C", repo, "-buildvcs=true", "-o", overlaid, "./cmd/blockvolume"}, hostile)
	meta := runChild(t, fixture, filepath.Join(goBin, "go"), []string{"version", "-m", overlaid}, goEnv)
	if !strings.Contains(meta, "vcs.revision="+commit) || !strings.Contains(meta, "vcs.modified=false") {
		t.Fatalf("overlay counterexample lost its clean stamp: %s", meta)
	}
	const sample = `
set -eu
"$1" "$2" &
pid=$!
for ((i=0; i<250; i++)); do
    [ -s "$2" ] && break
    sleep .02
done
test -s "$2"
proc=/proc/$pid/stat
tick=$(awk '{print $22}' "$proc")
python3 -I -c "$3" process "$proc" "$tick" "$4"
`
	for _, tc := range []struct {
		name, bin, output string
		matched           bool
	}{{"pinned", pinned, "tree", true}, {"overlaid with same clean stamp", overlaid, "overlay", false}} {
		t.Run(tc.name, func(t *testing.T) {
			out := runChild(t, fixture, "bash", []string{"-c", sample, "sample", tc.bin, tc.bin + ".ready",
				exitEvidenceLookup, filepath.Join(fixture.Dir(), "missing.json")}, goEnv)
			boot, evidence := splitExitEvidence(out)
			lines := strings.Split(evidence, "\n")
			payload, err := os.ReadFile(tc.bin + ".ready")
			if err != nil || string(payload) != tc.output {
				t.Fatalf("running bytes returned %q: %v", payload, err)
			}
			if boot == "" || len(lines) < 4 || !strings.HasPrefix(lines[0], "start ") {
				t.Fatalf("bad live sample %q", out)
			}
			digest, _ := strings.CutPrefix(lines[2], "sha256 ")
			if !executableSHA256.MatchString(digest) || (digest == recorded.SHA256["blockvolume"]) != tc.matched {
				t.Fatalf("live digest %q, build header digest %q, expected match %v", digest, recorded.SHA256["blockvolume"], tc.matched)
			}
		})
	}
}

func TestExitEvidenceLookupDistinguishesAbsenceFromAccessFailure(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("requires python3")
	}
	fixture := testkit.NewFixture(t)
	dir := fixture.Dir()
	blocked := filepath.Join(dir, "blocked")
	if err := os.Mkdir(blocked, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"stat", "record"} {
		if err := os.WriteFile(filepath.Join(blocked, name), []byte("test file"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(blocked, 0000); err != nil {
		t.Fatal(err)
	}
	fixture.Cleanup(func() {
		if err := os.Chmod(blocked, 0700); err != nil {
			t.Error(err)
		}
	})
	for _, tc := range []struct {
		name, mode, file, result string
		denied                   bool
	}{
		{"missing stat", "process", filepath.Join(dir, "stat"), "absent", false},
		{"missing record", "sidecar", filepath.Join(dir, "record"), "missing", false},
		{"unreadable stat", "process", filepath.Join(blocked, "stat"), "", true},
		{"unreadable record", "sidecar", filepath.Join(blocked, "record"), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.denied && os.Geteuid() == 0 {
				t.Skip("requires an unprivileged user")
			}
			args := []string{"-I", "-c", exitEvidenceLookup, tc.mode, tc.file}
			if tc.mode == "process" {
				args = append(args, "100", "")
			}
			var out bytes.Buffer
			ctx, cancel := testkit.Deadline(t, t.Context(), 3*time.Second)
			defer cancel()
			child, err := testkit.StartChild(fixture, ctx, time.Second, testkit.Command{
				Name: python, Args: args, Stdout: &out, Stderr: &out,
				Env: append(os.Environ(), "LC_ALL=C"),
			})
			if err != nil {
				t.Fatal(err)
			}
			join, cancelJoin := testkit.Deadline(t, t.Context(), 5*time.Second)
			defer cancelJoin()
			err = child.Join(join)
			if tc.denied {
				var x *exec.ExitError
				if !errors.As(err, &x) || x.ExitCode() != 3 || !strings.Contains(out.String(), "Permission denied") {
					t.Fatalf("lookup did not report EACCES: %q, %v", out.String(), err)
				}
				return
			}
			boot, result := splitExitEvidence(out.String())
			if err != nil || boot == "" || strings.TrimSpace(result) != tc.result {
				t.Fatalf("lookup = %q, %v", out.String(), err)
			}
		})
	}
}
