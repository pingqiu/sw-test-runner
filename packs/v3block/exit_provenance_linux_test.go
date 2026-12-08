//go:build linux

package v3block

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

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
