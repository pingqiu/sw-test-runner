//go:build linux

package v3block

import (
	"context"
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

// exitedTwoOnly is the refusal witness: the child's only error is its own
// exit status 2 (no watchdog expiry, no kill or settlement error joined).
func exitedTwoOnly(err error) bool {
	j, ok := err.(interface{ Unwrap() []error })
	if !ok || len(j.Unwrap()) != 1 {
		return false
	}
	var ee *exec.ExitError
	return errors.As(j.Unwrap()[0], &ee) && ee.ExitCode() == 2
}

// The product_contains probe, run under bash against real checkouts and
// binaries built by the scenario's pinned build script: it answers for the
// build's commit ($WORK/product.sha, matched by each binary's clean vcs
// stamp), not the checkout's HEAD; a full-history blobless clone answers; a
// dirty build, a stamp that is not product.sha, a shallow clone (the
// candidate commit present), a commit the checkout does not know, and a
// build whose Go configuration is missing or not the pinned one each refuse
// with exit 2 alone and leave no $WORK/product-contains. The pinned script
// ignores an inherited -overlay (GOFLAGS, a go env file) and workspace: the
// same overlay, inherited by a plain go build, gives a clean stamp on code
// the tree does not hold, and that build does not count.
func TestProductContainsReadsTheBuild(t *testing.T) {
	bash := serveWaitBash(t)
	fx := testkit.NewFixture(t)
	goBin := filepath.Join(runtime.GOROOT(), "bin")
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	goEnv := []string{"PATH=" + goBin + ":" + os.Getenv("PATH"), "GOCACHE=" + filepath.Join(cache, "go-build"), "GOTOOLCHAIN=local", "GOFLAGS=", "GOPATH=" + filepath.Join(fx.Dir(), "gopath")}
	repo := filepath.Join(fx.Dir(), "repo")
	sub := filepath.Join(repo, "sub") // the product module is a subdirectory of the checkout
	put := func(path, body string) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	g := func(dir string, args ...string) string {
		return gitIn(t, fx, dir, append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
	}
	put(filepath.Join(repo, ".keep"), "")
	g(repo, "init", "-q", "-b", "main")
	g(repo, "config", "uploadpack.allowFilter", "true")
	put(filepath.Join(sub, "go.mod"), "module example.com/p\n\ngo 1.21\n")
	for _, b := range []string{"blockmaster", "blockvolume", "sw-block"} {
		put(filepath.Join(sub, "cmd", b, "main.go"), "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"tree\") }\n")
	}
	commit := func(msg string) string {
		put(filepath.Join(sub, "f"), msg)
		g(repo, "add", "-A")
		g(repo, "commit", "-q", "-m", msg)
		return g(repo, "rev-parse", "HEAD")
	}
	in := commit("one")
	g(repo, "checkout", "-q", "-b", "side")
	side := commit("side")
	g(repo, "checkout", "-q", "main")
	built := commit("two")

	// A hostile inherited Go configuration: an overlay replacing the
	// holder's main (GOFLAGS, and again through a go env file) and a
	// workspace file that does not exist.
	overlaid := filepath.Join(fx.Dir(), "overlay-main.go")
	put(overlaid, "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println(\"overlay\") }\n")
	overlay := filepath.Join(fx.Dir(), "overlay.json")
	put(overlay, `{"Replace": {"`+filepath.Join(sub, "cmd", "blockvolume", "main.go")+`": "`+overlaid+`"}}`)
	goenvFile := filepath.Join(fx.Dir(), "go.env")
	put(goenvFile, "GOFLAGS=-overlay="+overlay+"\n")
	hostile := append(append([]string{}, goEnv...), "GOFLAGS=-overlay="+overlay, "GOENV="+goenvFile, "GOWORK="+filepath.Join(fx.Dir(), "missing.go.work"))

	work := filepath.Join(fx.Dir(), "work")
	if err := os.MkdirAll(filepath.Join(work, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join("..", "..", "scenarios", "v3block", "build-product-clean.sh")
	if script, err = filepath.Abs(script); err != nil {
		t.Fatal(err)
	}
	cleanBuild := func() {
		t.Helper()
		proof := runChild(t, fx, bash, []string{"-c", productBuildLine}, append([]string{"PRODUCT_BUILD=" + script, "SRC=" + sub, "WORK=" + work}, hostile...))
		raw, err := os.ReadFile(filepath.Join(work, "product.go-env"))
		if err != nil || strings.TrimSpace(string(raw)) != pinnedGoEnv {
			t.Fatalf("the pinned build's proof %q %v (output %q), want %q", raw, err, proof, pinnedGoEnv)
		}
		if got := strings.TrimSpace(runChild(t, fx, filepath.Join(work, "bin", "blockvolume"), nil, nil)); got != "tree" {
			t.Fatalf("the pinned build's holder prints %q: the inherited overlay was applied", got)
		}
	}
	setSHA := func(sha string) {
		put(filepath.Join(work, "product.sha"), sha+"\n")
	}
	cleanBuild()
	setSHA(built)
	out := filepath.Join(work, "product-contains")
	probe := func(src, commits string) (string, error) {
		return runChildErr(t, fx, bash, []string{"-c", productContainsCmd}, append([]string{"SRC=" + src, "WORK=" + work, "COMMITS=" + commits}, goEnv...))
	}
	answers := func(what, src, commits, want string) {
		t.Helper()
		got, err := probe(src, commits)
		raw, rerr := os.ReadFile(out)
		if err != nil || rerr != nil || strings.TrimSpace(string(raw)) != want {
			t.Fatalf("%s: %q %v; file %q %v; want %q", what, got, err, raw, rerr, want)
		}
	}
	refuses := func(what, src, commits, why string) {
		t.Helper()
		got, err := probe(src, commits)
		if !exitedTwoOnly(err) || !strings.Contains(got, why) {
			t.Fatalf("%s: %q %v, want exit 2 alone naming %q", what, got, err, why)
		}
		if _, serr := os.Stat(out); !errors.Is(serr, os.ErrNotExist) {
			t.Fatalf("%s: refused but %s is there (%v)", what, out, serr)
		}
	}

	answers("the build", sub, in+" "+side+" "+built, in+" "+built)
	answers("side only", sub, side, "")
	// The checkout moves after the build: the answer stays the build's.
	g(repo, "checkout", "-q", "side")
	answers("after the checkout moved to side", sub, side, "")
	g(repo, "checkout", "-q", "main")

	blobless := filepath.Join(fx.Dir(), "blobless")
	g(fx.Dir(), "clone", "-q", "--filter=blob:none", "file://"+repo, blobless)
	answers("a blobless full-history clone", filepath.Join(blobless, "sub"), in+" "+side, in)

	shallow := filepath.Join(fx.Dir(), "shallow")
	g(fx.Dir(), "clone", "-q", "--depth", "2", "file://"+repo, shallow)
	if got := g(shallow, "cat-file", "-t", in); got != "commit" {
		t.Fatalf("the shallow clone lacks the candidate: %q", got)
	}
	refuses("a shallow clone", filepath.Join(shallow, "sub"), in, "a shallow history")

	refuses("a commit unknown to the checkout", sub, "0123456789abcdef0123456789abcdef01234567", "git merge-base exit")

	setSHA(in)
	refuses("a stamp that is not product.sha", sub, in, "is not the build's")
	setSHA("main")
	refuses("product.sha not a commit id", sub, in, "is not a commit id")
	setSHA(built)

	// The escape the pin closes: the overlay inherited by a plain build runs
	// code the tree does not hold under a clean stamp of the build's commit.
	runChild(t, fx, filepath.Join(goBin, "go"), []string{"-C", sub, "build", "-o", filepath.Join(work, "bin", "blockvolume"), "./cmd/blockvolume"}, hostile[:len(hostile)-2])
	if got := strings.TrimSpace(runChild(t, fx, filepath.Join(work, "bin", "blockvolume"), nil, nil)); got != "overlay" {
		t.Fatalf("the inherited overlay was not applied (%q): the control proves nothing", got)
	}
	if m := runChild(t, fx, filepath.Join(goBin, "go"), []string{"version", "-m", filepath.Join(work, "bin", "blockvolume")}, goEnv); !strings.Contains(m, "vcs.revision="+built) || !strings.Contains(m, "vcs.modified=false") {
		t.Fatalf("the overlaid build's stamp is not clean, the control proves nothing: %s", m)
	}
	if err := os.Remove(filepath.Join(work, "product.go-env")); err != nil {
		t.Fatal(err)
	}
	refuses("an overlaid build with a clean stamp and no Go configuration proof", sub, in, "no product.go-env")
	put(filepath.Join(work, "product.go-env"), "GOFLAGS=-overlay="+overlay+" GOENV=off GOWORK=off\n")
	refuses("a Go configuration that is not the pinned one", sub, in, "is not the pinned one")

	cleanBuild()
	answers("the pinned rebuild", sub, in, in)
	put(filepath.Join(sub, "f"), "dirty")
	cleanBuild()
	refuses("a dirty build", sub, in, "vcs.modified 'true'")
}
