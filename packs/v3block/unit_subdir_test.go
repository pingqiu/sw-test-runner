package v3block

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The product may live in a subdirectory of its repository (a monorepo):
// product_src is then that subdirectory, and the unit file's path in
// product/checks.json is relative to it, not to the repository's root.
// The unit is read from product_src at the commit under test in both
// layouts.
func TestUnitPolicyReadFromAProductSubdirectory(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not found")
	}
	for _, layout := range []string{"", "seaweed-block"} {
		repo := t.TempDir()
		src := filepath.Join(repo, layout)
		unitPath, err := unitFile()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(src, filepath.Dir(unitPath)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, unitPath), []byte(testUnit), 0o644); err != nil {
			t.Fatal(err)
		}
		git := func(args ...string) string {
			out, err := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
			if err != nil {
				t.Fatalf("git %v: %v %s", args, err, out)
			}
			return strings.TrimSpace(string(out))
		}
		git("init", "-q")
		git("add", "-A")
		git("commit", "-q", "-m", "product")
		sha := git("rev-parse", "HEAD")
		work := t.TempDir()
		if err := os.WriteFile(filepath.Join(work, "product.sha"), []byte(sha+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		p, err := readUnitPolicy(context.Background(), bashNode{}, filepath.ToSlash(src), filepath.ToSlash(work))
		if err != nil {
			t.Fatalf("layout %q: %v", layout, err)
		}
		if p.File != unitPath || p.Commit != sha || p.RestartSec != 5 {
			t.Errorf("layout %q: %+v", layout, p)
		}
	}
}
