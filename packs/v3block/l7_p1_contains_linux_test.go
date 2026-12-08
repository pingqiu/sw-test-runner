//go:build linux

package v3block

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pingqiu/sw-test-runner/internal/testkit"
)

// gitIn runs one git command in dir as a testkit child and returns its
// trimmed output.
func gitIn(t *testing.T, fx *testkit.Fixture, dir string, args ...string) string {
	t.Helper()
	out := runChild(t, fx, "git", append([]string{"-C", dir}, args...), nil)
	return strings.TrimSpace(out)
}

// runChild runs name args (env added) as a testkit child of fx, bounded,
// and returns its combined output; a failed child fails the test.
func runChild(t *testing.T, fx *testkit.Fixture, name string, args, env []string) string {
	t.Helper()
	out, err := runChildErr(t, fx, name, args, env)
	if err != nil {
		t.Fatalf("%s %q: %v: %s", name, args, err, out)
	}
	return out
}

func runChildErr(t *testing.T, fx *testkit.Fixture, name string, args, env []string) (string, error) {
	t.Helper()
	f, err := os.CreateTemp(fx.Dir(), "out-*")
	if err != nil {
		t.Fatal(err)
	}
	fx.Cleanup(func() { f.Close() })
	ctx, cancel := testkit.Deadline(t, context.Background(), 30*time.Second)
	defer cancel()
	c, err := testkit.StartChild(fx, ctx, childGrace, testkit.Command{
		Name: name, Args: args,
		Env:    append(append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "HOME="+fx.Dir()), env...),
		Stdout: f, Stderr: f,
	})
	if err != nil {
		t.Fatal(err)
	}
	jctx, jcancel := testkit.Deadline(t, context.Background(), 30*time.Second+2*childGrace)
	defer jcancel()
	jerr := c.Join(jctx)
	raw, _ := os.ReadFile(f.Name())
	return string(raw), jerr
}

// The product_contains step, run under bash against a real checkout: a
// commit that is an ancestor of HEAD is listed, one on another branch is
// not, and a commit the checkout does not know refuses the step.
func TestProductContainsReadsTheCheckout(t *testing.T) {
	bash := serveWaitBash(t)
	fx := testkit.NewFixture(t)
	repo := filepath.Join(fx.Dir(), "repo")
	if err := os.MkdirAll(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	g := func(args ...string) string {
		return gitIn(t, fx, repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	}
	g("init", "-q", "-b", "main")
	commit := func(msg string) string {
		if err := os.WriteFile(filepath.Join(repo, "sub", "f"), []byte(msg), 0o644); err != nil {
			t.Fatal(err)
		}
		g("add", "-A")
		g("commit", "-q", "-m", msg)
		return g("rev-parse", "HEAD")
	}
	in := commit("one")
	g("checkout", "-q", "-b", "side")
	side := commit("side")
	g("checkout", "-q", "main")
	head := commit("two")
	src := filepath.Join(repo, "sub") // the product module is a subdirectory of the checkout
	contains := func(commits string) (string, error) {
		return runChildErr(t, fx, bash, []string{"-c", productContainsCmd}, []string{"SRC=" + src, "COMMITS=" + commits})
	}
	if out, err := contains(in + " " + side + " " + head); err != nil || strings.TrimSpace(out) != in+" "+head {
		t.Fatalf("contains: %q %v, want %q (the side commit is not an ancestor)", out, err, in+" "+head)
	}
	if out, err := contains(side); err != nil || strings.TrimSpace(out) != "" {
		t.Fatalf("contains side only: %q %v, want empty", out, err)
	}
	if out, err := contains("0123456789abcdef0123456789abcdef01234567"); err == nil || !strings.Contains(out, "cannot be told") {
		t.Fatalf("an unknown commit: %q %v, want refused", out, err)
	}
}
