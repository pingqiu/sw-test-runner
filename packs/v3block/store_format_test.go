package v3block

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// build-bins.sh STORE_FORMAT: the store format a run is for is checked
// against each daemon's -version markers before anything is published, and
// a lab build (either lab tag, or any LAB BUILD marker) must say its format.
// Each red asserts its diagnostic and that neither product.sha nor
// SHA256SUMS was written.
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
		both    = "swblock_lab_bigvol,swblock_v11_format"
	)
	daemons := []string{"blockmaster", "blockvolume", "sw-block"}
	type build struct {
		tags, format, marks string
		odd                 string // this daemon's line leaves out the format mark
		broken              string // this daemon's -version exits 3
		sw                  string // the runner's SW_STORE_FORMAT
	}
	run := func(c build) (string, string, error) {
		pre := prebuiltDir(t, head, "")
		for _, d := range daemons {
			line := d + " revision=1 modified=false " + c.marks
			if d == c.odd {
				line = strings.ReplaceAll(line, fmtMark, "")
			}
			body := "#!/bin/sh\necho \"" + line + "\"\n"
			if d == c.broken {
				body = "#!/bin/sh\necho broken >&2\nexit 3\n"
			}
			if err := os.WriteFile(filepath.Join(pre, d), []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		var sums strings.Builder
		for _, d := range append(daemons, "v3ctl") {
			data, err := os.ReadFile(filepath.Join(pre, d))
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&sums, "%x  %s\n", sha256.Sum256(data), d)
		}
		if err := os.WriteFile(filepath.Join(pre, "SHA256SUMS"), []byte(sums.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		if c.tags != "" {
			if err := os.WriteFile(filepath.Join(pre, "build.tags"), []byte(c.tags+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		out := filepath.Join(t.TempDir(), "bin")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, bash, script, src, runner, out, pre, c.tags)
		cmd.Env = append(os.Environ(), "STORE_FORMAT="+c.format, "SW_STORE_FORMAT="+c.sw)
		o, err := cmd.CombinedOutput()
		return out, string(o), err
	}

	// Greens.
	out, o, err := run(build{tags: both, format: "v1.1", marks: capMark + " " + fmtMark})
	if err != nil {
		t.Fatalf("green, v1.1: %v %s", err, o)
	}
	if got, err := os.ReadFile(filepath.Join(out, "store.format")); err != nil || strings.TrimSpace(string(got)) != "v1.1" {
		t.Fatalf("store.format %q %v", got, err)
	}
	recorded, err := os.ReadFile(filepath.Join(out, "build.version"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range daemons {
		want := d + ": " + d + " revision=1 modified=false " + capMark + " " + fmtMark
		if !strings.Contains(string(recorded), want+"\n") {
			t.Errorf("build.version lacks %q: %q", want, recorded)
		}
	}
	if !strings.Contains(o, "store format: v1.1") {
		t.Errorf("the run's output does not print the store format: %s", o)
	}
	for name, c := range map[string]build{
		"a format-only v1.1 build":                           {tags: "swblock_v11_format", format: "v1.1", marks: fmtMark},
		"a lab build of the v1.0 format":                     {tags: "swblock_lab_bigvol", format: "v1.0", marks: capMark},
		"a release build":                                    {},
		"the runner's SW_STORE_FORMAT fills an empty format": {tags: both, marks: capMark + " " + fmtMark, sw: "v1.1"},
	} {
		if _, o, err := run(c); err != nil {
			t.Errorf("green, %s: %v %s", name, err, o)
		}
	}

	// Reds: each refused with its diagnostic, nothing published.
	const noFormat, notBuilt, wrongV10, badFormat, versionFailed = "must say its store format", "is not built for it", "is built for the draft v1.1 format", "v1.1, v1.0 or empty", "-version failed"
	reds := map[string]struct {
		c    build
		diag string
	}{
		"v1.1 asked, the format tag forgotten":                 {build{tags: "swblock_lab_bigvol", format: "v1.1", marks: capMark}, notBuilt},
		"a cap-tagged build that says no format":               {build{tags: "swblock_lab_bigvol", marks: capMark}, noFormat},
		"a cap marker with no tag, and no format":              {build{marks: capMark}, noFormat},
		"a format-tagged build with no marker and no format":   {build{tags: "swblock_v11_format"}, noFormat},
		"a format marker with no tag, and no format (GOFLAGS)": {build{marks: fmtMark}, noFormat},
		"v1.0 asked of a v1.1 build":                           {build{tags: both, format: "v1.0", marks: capMark + " " + fmtMark}, wrongV10},
		"not a format":                                         {build{format: "v2"}, badFormat},
		"the scenario says v1.0, the runner v1.1":              {build{tags: both, format: "v1.0", marks: capMark + " " + fmtMark, sw: "v1.1"}, "disagrees"},
	}
	for _, d := range daemons {
		reds[d+" not built for v1.1"] = struct {
			c    build
			diag string
		}{build{tags: both, format: "v1.1", marks: capMark + " " + fmtMark, odd: d}, notBuilt}
		reds[d+" -version fails"] = struct {
			c    build
			diag string
		}{build{tags: both, format: "v1.1", marks: capMark + " " + fmtMark, broken: d}, versionFailed}
	}
	for name, r := range reds {
		out, o, err := run(r.c)
		if err == nil {
			t.Errorf("%s: not refused: %s", name, o)
			continue
		}
		if !strings.Contains(o, r.diag) {
			t.Errorf("%s: refused without %q: %s", name, r.diag, o)
		}
		for _, f := range []string{"product.sha", "SHA256SUMS"} {
			if _, err := os.Stat(filepath.Join(out, f)); err == nil {
				t.Errorf("%s: %s published", name, f)
			}
		}
	}
}
