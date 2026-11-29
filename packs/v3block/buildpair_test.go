package v3block

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fixtureCheckout is a git checkout holding go.mod with content, at one
// commit; its HEAD is returned.
func fixtureCheckout(t *testing.T, dir, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][]string{{"init", "-q"}, {"add", "go.mod"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, c...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", c, err, out)
		}
	}
	head, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(head))
}

// runPair runs build-pair.sh over a fixture runner tree (the two scripts and
// a v3ctl main.go), with the given checkouts and prebuilt directories.
func runPair(t *testing.T, old, new, oldPre, newPre string) (string, string, error) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("no bash")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("no sha256sum")
	}
	runner := filepath.Join(t.TempDir(), "runner")
	for _, f := range []string{"build-bins.sh", "build-pair.sh"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "scenarios", "v3block", f))
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(runner, "scenarios", "v3block", f)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	v := filepath.Join(runner, "packs", "v3block", "v3ctl")
	if err := os.MkdirAll(v, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(v, "main.go"), []byte("//\npackage main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(t.TempDir(), "work")
	cmd := exec.Command(bash, filepath.Join(runner, "scenarios", "v3block", "build-pair.sh"), runner, work, old, new, oldPre, newPre)
	out, err := cmd.CombinedOutput()
	return work, string(out), err
}

// R1: an upgrade run has two product builds, bin/old and bin/new, each with
// its own product.sha and SHA256SUMS, each prebuilt directory checked against
// its OWN checkout's commit. Red controls: a prebuilt new directory whose
// product.sha names the OLD commit is refused; so is an upgrade from a
// commit to itself; a prebuilt directory whose binary does not match its
// SHA256SUMS line is refused (the #194 check, per directory).
func TestUpgradeRunBuildsTwoProductsEachFromItsOwnCommit(t *testing.T) {
	t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
	t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
	root := t.TempDir()
	oldSrc, newSrc := filepath.Join(root, "old"), filepath.Join(root, "new")
	oldHead := fixtureCheckout(t, oldSrc, "module x // old\n")
	newHead := fixtureCheckout(t, newSrc, "module x // new\n")
	if oldHead == newHead {
		t.Fatal("fixture commits are equal")
	}
	// Green: both prebuilt, each from its own commit.
	work, out, err := runPair(t, oldSrc, newSrc, prebuiltDir(t, oldHead, ""), prebuiltDir(t, newHead, ""))
	if err != nil || !strings.Contains(out, "upgrade: old "+oldHead+" -> new "+newHead) {
		t.Fatalf("green: %v %s", err, out)
	}
	for dir, sha := range map[string]string{"old": oldHead, "new": newHead} {
		b, err := os.ReadFile(filepath.Join(work, "bin", dir, "product.sha"))
		if err != nil || strings.TrimSpace(string(b)) != sha {
			t.Fatalf("bin/%s/product.sha %q %v, want %s", dir, b, err, sha)
		}
		sums, err := os.ReadFile(filepath.Join(work, "bin", dir, "SHA256SUMS"))
		if err != nil || strings.Count(string(sums), "\n") != 4 {
			t.Fatalf("bin/%s/SHA256SUMS %q %v", dir, sums, err)
		}
	}
	// Red: the new directory carries the old commit's product.sha.
	if _, out, err := runPair(t, oldSrc, newSrc, prebuiltDir(t, oldHead, ""), prebuiltDir(t, oldHead, "")); err == nil ||
		!strings.Contains(out, "was built from "+oldHead+", its checkout "+newSrc+" is at "+newHead) {
		t.Fatalf("new dir from the old commit: %v %s", err, out)
	}
	// Red: an upgrade from a commit to itself.
	if _, out, err := runPair(t, oldSrc, oldSrc, prebuiltDir(t, oldHead, ""), prebuiltDir(t, oldHead, "")); err == nil ||
		!strings.Contains(out, "old and new are the same commit") {
		t.Fatalf("same commit: %v %s", err, out)
	}
	// Red: a binary of the new directory replaced after its manifest.
	d := prebuiltDir(t, newHead, "")
	if err := os.WriteFile(filepath.Join(d, "blockvolume"), []byte("#!/bin/sh\necho other\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, out, err := runPair(t, oldSrc, newSrc, prebuiltDir(t, oldHead, ""), d); err == nil || !strings.Contains(out, "blockvolume is ") {
		t.Fatalf("replaced binary: %v %s", err, out)
	}
	// Review P2: a source replaced BETWEEN its check and the copy. The
	// copied bytes are checked against the original manifest before
	// anything is published: refused, and the directory holds no
	// product.sha and no SHA256SUMS.
	nd := prebuiltDir(t, newHead, "")
	t.Setenv("BUILD_BINS_TEST_BETWEEN", `case "$1" in *`+filepath.Base(nd)+`) printf swapped > "$1/sw-block" ;; esac`)
	work, out, err = runPair(t, oldSrc, newSrc, prebuiltDir(t, oldHead, ""), nd)
	if err == nil || !strings.Contains(out, "the copy of sw-block in ") || !strings.Contains(out, "nothing published") {
		t.Fatalf("a source replaced after its check: %v %s", err, out)
	}
	for _, f := range []string{"product.sha", "SHA256SUMS"} {
		if _, err := os.Stat(filepath.Join(work, "bin", "new", f)); err == nil {
			t.Fatalf("bin/new/%s was published after a failed copy check", f)
		}
	}
}
