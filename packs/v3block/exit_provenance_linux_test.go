//go:build linux

package v3block

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

func TestExitLiveSampleReadsTheExecutableRevision(t *testing.T) {
	for _, name := range []string{"bash", "git", "python3"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("requires %s", name)
		}
	}
	fixture := testkit.NewFixture(t)
	repo := filepath.Join(fixture.Dir(), "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const main = `package main
import ("os"; "time")
func main() {
	if err := os.WriteFile(os.Args[1], nil, 0600); err != nil { panic(err) }
	time.Sleep(time.Minute)
}
`
	write("go.mod", "module example.com/holder\ngo 1.23\n")
	write("main.go", main)
	gitIn(t, fixture, repo, "init", "-q")
	gitIn(t, fixture, repo, "add", "go.mod", "main.go")
	gitIn(t, fixture, repo, "-c", "user.name=test", "-c", "user.email=test@example.com",
		"-c", "commit.gpgsign=false", "commit", "-qm", "holder")
	commit := gitIn(t, fixture, repo, "rev-parse", "HEAD")
	goBin := filepath.Join(runtime.GOROOT(), "bin")
	goEnv := []string{"PATH=" + goBin + ":" + os.Getenv("PATH"), "GOTOOLCHAIN=local", "GOENV=off", "GOFLAGS=", "GOWORK=off"}
	const sample = `
set -eu
"$1" "$2" &
pid=$!
for ((i=0; i<250; i++)); do
    [ -e "$2" ] && break
    sleep .02
done
test -e "$2"
proc=/proc/$pid/stat
tick=$(awk '{print $22}' "$proc")
python3 -I -c "$3" process "$proc" "$tick" "$4"
`
	for _, tc := range []struct{ name, revision string }{{"clean", commit}, {"dirty", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "dirty" {
				write("main.go", main+"\n// locally edited\n")
			}
			bin := filepath.Join(fixture.Dir(), "holder-"+tc.name)
			runChild(t, fixture, filepath.Join(goBin, "go"), []string{"build", "-C", repo, "-buildvcs=true", "-o", bin, "."}, goEnv)
			out := runChild(t, fixture, "bash", []string{"-c", sample, "sample", bin, bin + ".ready",
				exitEvidenceLookup, filepath.Join(fixture.Dir(), "missing.json")}, goEnv)
			boot, evidence := splitExitEvidence(out)
			if boot == "" || !strings.HasPrefix(evidence, "start ") ||
				!strings.Contains(evidence, "\nrevision "+tc.revision+"\nmissing\n") {
				t.Fatalf("live sample %q, want revision %q", out, tc.revision)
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
