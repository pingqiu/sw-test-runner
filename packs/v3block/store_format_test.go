package v3block

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// build-bins.sh STORE_FORMAT: the store format a run is for is checked
// against each daemon's -version markers before anything is published, and
// a lab cap build must say its format. Red controls: a v1.1 run whose
// daemons lack the swblock_v11_format marker (a recipe that forgot the tag:
// it would run the v1.0 store path at a lifted size), a lab build that says
// no format, a v1.0 run of a v1.1 build, a v1.1 build with one daemon left
// out, and a format that is not one.
func TestV0BuildStoreFormat(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	for _, tool := range []string{"git", "sha256sum"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("no " + tool)
		}
	}
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	src := filepath.Join(t.TempDir(), "src")
	head := fixtureCheckout(t, src, "module x\n")
	runner := filepath.Join(t.TempDir(), "runner")
	b, err := os.ReadFile(filepath.Join("..", "..", "scenarios", "v3block", "build-bins.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(runner, "scenarios", "v3block", "build-bins.sh")
	v := filepath.Join(runner, "packs", "v3block", "v3ctl")
	for _, d := range []string{filepath.Dir(script), v} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(script, b, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v, "main.go"), []byte("//\npackage main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	const (
		capMark = "LAB BUILD(swblock_lab_bigvol)"
		fmtMark = "LAB BUILD(swblock_v11_format)"
	)
	// run builds from prebuilt stand-ins whose -version line carries marks;
	// odd names the one daemon whose line leaves out the format mark.
	run := func(tags, format, marks, odd string) (string, string, error) {
		pre := prebuiltDir(t, head, "")
		for _, d := range []string{"blockmaster", "blockvolume", "sw-block"} {
			line := d + " revision=1 modified=false " + marks
			if d == odd {
				line = strings.ReplaceAll(line, fmtMark, "")
			}
			if err := os.WriteFile(filepath.Join(pre, d), []byte("#!/bin/sh\necho \""+line+"\"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		var sums strings.Builder
		for _, d := range []string{"blockmaster", "blockvolume", "sw-block", "v3ctl"} {
			data, err := os.ReadFile(filepath.Join(pre, d))
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), d)
		}
		if err := os.WriteFile(filepath.Join(pre, "SHA256SUMS"), []byte(sums.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		if tags != "" {
			if err := os.WriteFile(filepath.Join(pre, "build.tags"), []byte(tags+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		out := filepath.Join(t.TempDir(), "bin")
		cmd := exec.Command(bash, script, src, runner, out, pre, tags)
		cmd.Env = append(os.Environ(), "STORE_FORMAT="+format)
		o, err := cmd.CombinedOutput()
		return out, string(o), err
	}
	const both = "swblock_lab_bigvol,swblock_v11_format"
	out, o, err := run(both, "v1.1", capMark+" "+fmtMark, "")
	if err != nil {
		t.Fatalf("green, v1.1: %v %s", err, o)
	}
	if got, err := os.ReadFile(filepath.Join(out, "store.format")); err != nil || strings.TrimSpace(string(got)) != "v1.1" {
		t.Fatalf("store.format %q %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(out, "build.version")); err != nil || strings.Count(string(got), fmtMark) != 3 {
		t.Fatalf("build.version does not record the three daemons' markers: %q %v", got, err)
	}
	if _, o, err := run("swblock_lab_bigvol", "v1.0", capMark, ""); err != nil {
		t.Fatalf("green, a lab build of the v1.0 format: %v %s", err, o)
	}
	if _, o, err := run("", "", "", ""); err != nil {
		t.Fatalf("green, a release build: %v %s", err, o)
	}
	for name, c := range map[string][4]string{
		"v1.1 asked, the format tag forgotten":    {"swblock_lab_bigvol", "v1.1", capMark, ""},
		"a lab build that says no format":         {"swblock_lab_bigvol", "", capMark, ""},
		"a lab marker with no tag, and no format": {"", "", capMark, ""},
		"v1.0 asked of a v1.1 build":              {both, "v1.0", capMark + " " + fmtMark, ""},
		"one daemon not built for v1.1":           {both, "v1.1", capMark + " " + fmtMark, "blockvolume"},
		"not a format":                            {"", "v2", "", ""},
	} {
		out, o, err := run(c[0], c[1], c[2], c[3])
		if err == nil {
			t.Errorf("%s: not refused: %s", name, o)
		}
		if _, err := os.Stat(filepath.Join(out, "product.sha")); err == nil {
			t.Errorf("%s: published", name)
		}
	}
}
